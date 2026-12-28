# YiJie 备份、升级保护与恢复指南

> YiJie 在版本升级执行待定数据库迁移（`ApplyMigrations`）前，会自动生成并校验在线一致性备份；若备份失败则阻止升级，若迁移 SQL 失败则自动回滚旧库且不置服务就绪。容器内不默认映射 Docker socket，旧版镜像回退由外部运维/编排工具执行。

---

## 1. 升级前自动备份与失败保护机制

1. **自动备份目录与命名**：
   - 默认路径：`<data_dir>/backups/`（容器内默认 `/data/backups/`）。
   - 命名格式：`pre-upgrade-v<旧版本>-to-v<新版本>-<UTC时间戳>.db`（例如 `pre-upgrade-v2-to-v3-20261201T085000Z.db`）。
   - 备份方式：通过 SQLite 在线 `VACUUM INTO` 生成完整单文件副本，并在任何 schema 变更前执行 `PRAGMA integrity_check` 验证；备份与校验共用 `backup_timeout_sec`（默认 600 秒，可配 10～7200）。
2. **故障阻塞与自动回滚规则**：
   - **备份或校验失败**：立即中止本次升级并报错退出，数据库保持原版本不被修改。
   - **迁移 SQL 执行失败**：回滚当前事务，自动清理 `-wal` / `-shm` 并用校验通过的 `pre-upgrade-*.db` 原子还原 `<data_dir>/yijie.db`，同时写入升级熔断标记 `<data_dir>/yijie.db.migration-fuse.json` 并退出。
   - **升级熔断（防重启循环）**：容器 `restart: unless-stopped` 再次启动时，若待迁移目标版本不高于熔断记录版本，启动直接拒绝自动重试（不会重复备份/回滚）；升级到修复后的更高目标版本构建可尝试一次，成功后自动清除标记。管理员确认可重试时，先按第 2 节修复/还原数据库，再删除该熔断标记。
3. **定时在线备份与异盘导出**：
   - 默认每 `backup_interval_hours`（24 小时，`0` 关闭）执行一次在线 `VACUUM INTO` 定时备份，写入 `<data_dir>/backups/scheduled-backup-<UTC时间>.db`，校验通过后保留最新 `backup_retention_count`（默认 7）份。
   - 配置 `backup_export_dir` 可指定另一块磁盘/挂载目录，每次定时备份完成后原子镜像一份到该目录并按同样保留数清理，用于抵御主数据盘损坏。
4. **手动触发、配置迁移包（v2.0）与检查**：
   - Web 控制台「系统设置 -> 备份与恢复」可查看 `<data_dir>/backups/` 中全部备份文件名与大小；**列表默认不执行全库 `integrity_check`**（避免打开页面卡死 IO），需要校验时调用 `GET /api/v1/system/backups?verify=1` 或对单个文件手动 `sqlite3 ... "PRAGMA integrity_check;"`。手动「执行数据库一致性备份」同样使用 `backup_timeout_sec` 超时。
   - **配置迁移包（`yijie.config.bundle` v2.0，兼容 v1.0 导入）**：支持导出与预检导入系统设置、媒体库（含定时扫描间隔）、监控整理目录、画质策略（`quality_profiles`）、云端挂载配置（`virtual_mounts`；本地 `.strm` 镜像目录不随配置包导出，恢复后同步即可重建）、直播源与非敏感插件配置。遵循零信任原则，TMDB API Key、豆瓣 Cookie、插件密钥与事件通知渠道（`notification_channels`）的推送地址及签名密钥**绝不随导出包明文或密文输出**，导入预检会提示管理员在目标实例中重新填写。
   - **统一备份包（Unified Backup，`yijie.unified.backup`）**：打包经 `VACUUM INTO` 与一次 `integrity_check` 校验的 SQLite 快照、脱敏配置包及 SHA-256 清单为 `.tar.gz`。
     - **流式导出与磁盘暂存**：导出走流式 tar.gz 管道（HTTP 下载直接流式写响应并同步保存至 `backups_dir/yijie-unified-*.tar.gz`），不在内存中驻留整库；取消原 256MB 硬上限（HTTP 上传保留 20GiB `http.MaxBytesReader` 磁盘保护阈值）。
     - **预检与恢复流程（仅「暂存 → 重启原子替换」一条路径）**：
       1. Web 端选择 `.tar.gz` 文件后以 `multipart/form-data` 流式上传至 `/api/v1/system/unified-backup/preflight`（同时兼容原始 gzip body 与旧 JSON `archive_base64`），服务端解包到 `backups_dir/.unified-staging/<token>/`，对暂存 DB 执行**唯一一次** `PRAGMA integrity_check` 并落盘 `receipt.json`，返回 `preflight_token` 与 `archive_sha256`。
       2. 管理员点击「确认恢复（需重启生效）」仅需提交 `{preflight_token, archive_sha256, validate_dirs, refills}`（无需重复上传文件）；服务端核对暂存 DB 的 SHA-256 与预检回执完全一致（防篡改，免重复全库 `integrity_check`），生成 `pre-restore-*.db` 安全快照、对当前库执行在线 `VACUUM INTO` 生成 `pre-swap-*.db` 一致性快照（失败即中止恢复），移动暂存快照为 `staged-restore-*.db` 并写 `.pending-restore` 标记与 SHA-256 校验 sidecar，同时将配置包和 refills 写入 `0600` sidecar 文件。
       3. **恢复不会在线执行配置/库导入，也不会实时修改 `config.json`**；返回提示明确要求重启。下次重启进程时，在打开 SQLite 前原子替换数据库（按 SHA-256 核验跳过重复 `integrity_check`），随后在服务监听前自动一次性应用延后的配置与凭据回填并删除含敏感信息的 sidecar。
     - **列表与保留**：`GET /api/v1/system/backups` 同时返回 `.db`（`kind=sqlite`）与 `.tar.gz`（`kind=unified`）备份；托管的 `yijie-unified-*.tar.gz` 自动保留最新 10 份，`.unified-staging` 预检暂存超过 24 小时自动清理。
     - **密钥提醒**：数据库快照与脱敏配置包不含 `.master.key` 明文；跨机器恢复若需解密源库内加密字段，仍须确保 `.master.key` 已离线妥善备份（参见下文）。
   - 同时建议定期离线异地同步 `<config_dir>` 中的关键文件（**切勿丢失 `.master.key`**）：
     - `<config_dir>/config.json`
     - `<config_dir>/.master.key`（权限必须保持 `0600`）
     - `<config_dir>/plugins/`

---

## 2. 停服备份校验与手动恢复步骤

1. **停止 `yijie` 服务**：
   ```bash
   docker compose stop yijie   # 裸机环境：systemctl stop yijie
   ```
2. **校验备份数据库完整性**：
   ```bash
   sqlite3 /data/backups/<目标备份>.db "PRAGMA integrity_check;"
   ```
   输出必须为 `ok`。
3. **清理旧 WAL/SHM 并原子还原数据库**：
   ```bash
   rm -f /data/yijie.db-wal /data/yijie.db-shm
   cp /data/backups/<目标备份>.db /data/yijie.db
   ```
4. **确认 `.master.key` 存在且权限为 `0600`**：
   ```bash
   chmod 600 /config/.master.key
   ```
   > 若丢失 `.master.key` 且系统已初始化，`yijie` 将拒绝静默覆盖生成新密钥并报错退出，请同步从备份恢复 `.master.key`。
5. **启动服务并验证**：登录 Web 控制台核查媒体库、播放记录、用户权限及插件加密凭据可正常解密。

---

## 3. 版本升级失败后的外部镜像回退流程

当升级新版镜像出现启动异常或业务不兼容，需要回退至上一版本时：

1. **禁止旧版镜像直接打开已升至新版 schema 的数据库**，必须先确认旧版本镜像与目标数据库 schema 匹配。
2. **停止新版本容器**：
   ```bash
   docker compose down
   ```
3. **检查或还原升级前备份**（若新版本已在升级时触发 SQL 失败自动回滚，`yijie.db` 已回到旧版本；若新版已完成迁移后再人工降级，须按第 2 节从 `<data_dir>/backups/pre-upgrade-*.db` 覆盖还原）：
   ```bash
   ls -lht /data/backups/pre-upgrade-*.db
   sqlite3 /data/backups/<pre-upgrade-file>.db "PRAGMA integrity_check;"
   rm -f /data/yijie.db-wal /data/yijie.db-shm
   cp /data/backups/<pre-upgrade-file>.db /data/yijie.db
   ```
4. **切回上一版本镜像标签（或摘要）并启动**：
   - 修改 `deploy/docker-compose.yml` 中的 `image:` 为上一稳定版本 tag/digest。
   - 执行：
   ```bash
   docker compose up -d
   ```
5. **验收回退状态**：核对 `/System/Ping`、管理员登录及播放与插件状态恢复正常。

---

## 4. 部署安全边界与客户端连接声明

- **客户端连接类型**：客户端（VidHub / SenPlayer / Infuse / Fileball）添加服务器时请务必选择 **Jellyfin 服务器类型**；`/emby/*` 仅作为兜底别名，不承诺 Emby 协议兼容。
- **UDP 局域网发现**：如需客户端通过 `7359/udp` 局域网广播自动发现服务器，Docker 容器必须使用 `network_mode: host`（bridge 网络会隔离二层广播）；否则请在客户端手动输入服务器地址。
- **媒体目录写权限等同服务器受信边界**：部署 `yijie` 容器或裸机服务时，凡被赋予读写权限（RW）的宿主媒体目录与监控目录，均属于服务端受信操作边界。请勿将系统敏感目录（如 `/etc`、`/root`、`/var/run/docker.sock`、宿主机根目录 `/`）挂载或配置为监控/媒体目录；仅对专用影音目录授权最小必要读写权限（非必需写权限的纯播放目录建议在 Docker 中以 `:ro` 只读挂载）。

---

## 5. 季度恢复演练 Checklist（R-O5）

每季度（或每次大版本发布前）在**隔离临时目录**执行一次完整恢复演练，**禁止直接对着生产数据目录操作**。演练目标：把「备份工具跑通」升级为「用户真能恢复」。

| # | 步骤 | 操作 / 判据 | 结果 |
|---|---|---|---|
| 1 | 准备演练沙箱 | `mkdir -p /tmp/yijie-drill/{config,data,media}`，使用当前正式版本镜像（与备份同版本或更新版本） | ☐ |
| 2 | 取集素材 | 从生产拷贝或从异地同步最新 `backups/scheduled-backup-*.db`（或 `yijie-unified-*.tar.gz`）、`config.json`、`.master.key`（保持 `0600`）、`plugins/` 到演练 `config/`、`data/backups/` | ☐ |
| 3 | 数据库完整性 | `sqlite3 /tmp/yijie-drill/data/backups/<备份>.db "PRAGMA integrity_check;"` 输出 `ok`；记录文件大小与生成时间 | ☐ |
| 4 | 隔离启动 | 映射 `-p 18096:8096`、独立 volume 路径启动容器（设置 `YIJIE_CONFIG_DIR=/config`、`YIJIE_DATA_DIR=/data`），不挂载任何生产目录；等待日志出现 `yijie server started` | ☐ |
| 5 | 服务就绪与数据一致 | `curl -sf http://127.0.0.1:18096/health/deep` 返回 200；登录管理员，核对媒体库数量、用户数、最近播放进度与收藏条目与备份时刻一致 | ☐ |
| 6 | 插件凭据可解密 | 在插件页确认已启用插件状态正常、已保存的网盘/Cookie 等加密字段可解密加载（不出现密钥解密失败/请重新配置错误）；抽查一次外部源列表或播放解析 | ☐ |
| 7 | `.master.key` 异地副本核对 | 确认离线/异盘保存的 `.master.key` 与演练使用的密钥 SHA-256 一致（`sha256sum`），并记录最近一次更新时间；缺异地副本即列为高优整改项 | ☐ |
| 8 | 统一备份包（可选但推荐） | 演练一次统一备份导出 → 另一临时目录执行 `/api/v1/system/unified-backup/preflight` → 重启替换恢复，核对 SHA-256 回执与数据一致 | ☐ |
| 9 | 清理与留痕 | `docker compose -f <drill compose> down`，删除 `/tmp/yijie-drill` 中含 `.master.key` 的临时文件；把演练日期、镜像 tag、耗时、异常项写入本节表格 | ☐ |

**演练记录**

| 日期 | 镜像版本 / tag | 素材来源（scheduled / pre-upgrade / unified） | 耗时 | 结论 / 异常项 |
|---|---|---|---|---|
| （待填写） |  |  |  |  |

> 安全提示：演练临时目录包含数据库与 `.master.key`，演练结束后必须彻底删除，不得上传到公开位置或提交进 Git。

---

## 6. 发版质量指标公示（R-O5）

每次推送 `vYY.WW.N` 标签发布正式镜像时，在发布说明（Release Notes）中附以下质量门禁记录，引用 GitHub Actions `quality-gate`（调用 `ci.yml`）的实际运行结果，禁止以「本地已跑过」替代：

| 门禁项 | 命令 / 来源 | 状态 |
|---|---|---|
| Go 静态检查 | `go vet ./...` | ☐ 通过 |
| 核心并发包竞态测试 | `go test -race -count=1 ./internal/kernel ./internal/organize ./internal/library ./internal/transcode ./internal/sandbox` | ☐ 通过 |
| 全量功能与集成测试 | `go test -count=1 -skip TestScale100kItemsAnd1000ProgressUpdates ./...` | ☐ 通过 |
| Jellyfin 契约门禁 | `go run -race ./cmd/yijie contract-test` | ☐ 通过 |
| 交叉编译 | Linux amd64 + arm64（yijie 与 example-v2-plugin） | ☐ 通过 |
| 恢复演练状态 | 最近一次第 5 节演练日期与结论（未做过须标注） |  |

**记录模板**

```text
Version: vYY.WW.N (commit <sha>)
CI run: <actions run URL>
vet: pass | core -race: pass | full tests: pass | contract-test: pass | cross-compile: pass
Last restore drill: <YYYY-MM-DD> <result>
Known issues: <none / list with links>
```
