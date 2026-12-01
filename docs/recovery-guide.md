# yijie 备份、升级保护与恢复操作指南（FR-55 / DEC-07 / D18 / D27）

> **V0.2 已上线**：`yijie` 在版本升级执行待定数据库迁移（`ApplyMigrations`）前，会自动生成并校验在线一致性备份；若备份失败则阻止升级，若迁移 SQL 失败则自动回滚旧库且不置服务就绪。按 **DEC-07** 原则，容器内不默认映射 Docker socket，旧版镜像回退由外部运维/编排工具执行。

---

## 1. V0.2 升级前自动备份与失败保护机制

1. **自动备份目录与命名**：
   - 默认路径：`<data_dir>/backups/`（容器内默认 `/data/backups/`）。
   - 命名格式：`pre-upgrade-v<旧版本>-to-v<新版本>-<UTC时间戳>.db`（例如 `pre-upgrade-v2-to-v3-20261201T085000Z.db`）。
   - 备份方式：通过 SQLite 在线 `VACUUM INTO` 生成完整单文件副本，并在任何 schema 变更前执行 `PRAGMA integrity_check` 验证。
2. **故障阻塞与自动回滚规则（FR-55）**：
   - **备份或校验失败**：立即中止本次升级并报错退出，数据库保持原版本不被修改。
   - **迁移 SQL 执行失败**：回滚当前事务，自动清理 `-wal` / `-shm` 并用校验通过的 `pre-upgrade-*.db` 原子还原 `<data_dir>/yijie.db`，同时服务报错退出、不对外置为就绪。
3. **手动触发与检查**：
   - Web 管理端「系统设置 -> 升级前自动备份与恢复指引」可查看 `<data_dir>/backups/` 中全部备份文件名、大小及 `integrity_check` 状态，或点击「执行数据库一致性备份」手动触发。
   - 同时建议定期离线异地同步 `<config_dir>` 中的关键文件（**切勿丢失 `.master.key`**）：
     - `<config_dir>/config.json`
     - `<config_dir>/.master.key`（权限必须保持 `0600`）
     - `<config_dir>/plugins/`

---

## 2. 停服备份校验与手动恢复步骤（EX-15）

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
   > 依据 SEC-01，若丢失 `.master.key` 且系统已初始化，`yijie` 将拒绝静默覆盖生成新密钥并报错退出，请同步从备份恢复 `.master.key`。
5. **启动服务并验证**：登录 Web 管理端核查媒体库、播放记录、用户权限及插件加密凭据可正常解密。

---

## 3. 版本升级失败后的外部镜像回退流程（DEC-07）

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

## 4. 部署安全边界与客户端连接声明（DEC-09 / DEC-18）

- **客户端连接类型（DEC-18）**：客户端（VidHub / SenPlayer / Infuse / Fileball）添加服务器时请务必选择 **Jellyfin 服务器类型**；`/emby/*` 仅作为兜底别名，不承诺 Emby 协议兼容。
- **UDP 局域网发现（DEC-18）**：如需客户端通过 `7359/udp` 局域网广播自动发现服务器，Docker 容器必须使用 `network_mode: host`（bridge 网络会隔离二层广播）；否则请在客户端手动输入服务器地址。
- **媒体目录写权限等同服务器受信边界（DEC-09）**：部署 `yijie` 容器或裸机服务时，凡被赋予读写权限（RW）的宿主媒体目录与监控目录，均属于服务端受信操作边界。请勿将系统敏感目录（如 `/etc`、`/root`、`/var/run/docker.sock`、宿主机根目录 `/`）挂载或配置为监控/媒体目录；仅对专用影音目录授权最小必要读写权限（非必需写权限的纯播放目录建议在 Docker 中以 `:ro` 只读挂载）。
