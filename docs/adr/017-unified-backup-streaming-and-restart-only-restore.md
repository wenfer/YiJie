# ADR-017：统一备份流式容量契约与「仅暂存-重启替换」恢复模型

- 状态：Accepted
- 日期：2026-12-26
- 关联：ADR-007、ADR-015、ADR-016；评审 R-M19（经济 M-03 + 政策 O-2，B1-7 / B3-4）

## 背景

评审 R-M19 指出统一备份四处契约断裂：

1. 导出无体积上限且整库 `os.ReadFile` 入内存、落盘 `bytes.Buffer`；恢复却在压缩包 >256MB 或解压累计 >256MB 硬拒——十万级片库（DB 0.7~1.5GB）导出必成、恢复必败。
2. HTTP 预检/恢复仅收 JSON `archive_base64`，无 `http.MaxBytesReader`，恢复链对同一快照跑两遍全量解压，峰值内存可达包体 4–6 倍；同一快照从预检、恢复到重启替换累计执行 **5 次**全库 `PRAGMA integrity_check`。
3. 恢复在安排重启替换前先在线 `s.Import` 并提示「已实时生效」，导致重启时旧快照覆盖 `[T_import, T_restart]` 窗口内新增业务数据，且用户被误导延迟重启。
4. 导出落盘的 `yijie-unified-*.tar.gz` 不匹配 `ListBackups` 的 `.db` 过滤，列表不可见且无保留清理。

## 决策

1. **统一流式容量契约**：
   - 导出新增 `WriteUnifiedBackup(ctx, dst)`：`VACUUM INTO` 临时快照（导出时做一次完整性校验）→ 流式计算 SHA-256/大小 → tar.gz 直接流式写入 `dst`（HTTP 下载用 `io.MultiWriter(ResponseWriter, 备份文件)` 边下边存，内存仅数百 KB 缓冲），取消 256MB 硬上限。旧 `ExportUnifiedBackup` 保留为兼容包装并落盘受管 `.tar.gz`。
   - 解包改为 `extractUnifiedArchiveToDir` 流式写磁盘暂存目录（`O_EXCL`、拒绝非普通文件与链接、拒绝任何含路径分隔符/`..` 的条目名并额外校验 manifest 声明的文件名为扁平安全名），写入时同步计算条目 SHA-256，无需二次读取哈希；排干 gzip 流以校验尾部 CRC32/ISIZE（测试已验证翻转尾字节必拒）。
2. **HTTP 上传与 token 绑定**：
   - 预检/恢复统一套 `http.MaxBytesReader`（20 GiB HTTP 防护上限，替代 256MB 业务硬限）。multipart 使用 `r.MultipartReader()` 逐 part 直写磁盘临时文件，不经 `ParseMultipartForm` 产生内存或 `/tmp` 中转副本；兼容原始 gzip body 与旧 JSON `archive_base64`（base64 解码流式落盘）。预检/导出操作前端超时调整为 30 分钟。
   - `PreflightUnifiedBackupFile` 解包至 `backups_dir/.unified-staging/<token>/`（token 为 16 字节随机 hex，有效期 24h 自动清理），仅在此处执行一次 `PRAGMA integrity_check`，结果与 `{archive_sha256, db_sha256, db_size}` 写入 `receipt.json`，返回 `preflight_token` 给前端。
   - 恢复优先消费 `preflight_token`（JSON 小请求，不重复上传文件）：核对请求 `archive_sha256`（若提供）及当前暂存 DB 的 SHA-256/大小与回执一致（防预检后篡改），复用预检完整性结论不再跑 `integrity_check`。未先预检的单步上传则走「预检一次 + 消费 token」内部串联。
3. **去除在线 `s.Import`，单一路径重启生效 + 重启后一次性回填**：
   - 恢复只生成 `pre-restore-<ts>.db` 安全快照、将暂存快照原子移动到 `staged-restore-<ts>.db`，写入 `0600` 的 `<base>.bundle.json` 与 `<base>.opts.json`（refills）sidecar，并以 `SchedulePendingRestoreWithDigest(..., skipIntegrityCheck=true)` 写 `.pending-restore` 与 `.pending-restore-verify.json`（含 DB SHA-256）。
   - 全程不调用在线 `s.Import`、不改在线 `config.json`；返回消息明确「未在线修改，请重启生效」，绝不出现「实时生效」。
   - 启动 `db.OpenWithBackupDir` → `ApplyPendingRestore`：优先按 `.pending-restore-verify.json` 的 SHA-256 校验暂存文件（哈希而非全库 `integrity_check`），替换前只跑一次安全校验（未走摘要绑定的传统恢复也统一跳过 `restoreFromBackup` 内第二次重复校验），替换后写 `.pending-post-restore.json` 标记。
   - `main.go` 在服务监听前调用 `cfgPkgSvc.ApplyPendingPostRestore(ctx)`：在刚换入的新快照库上一次性执行 `s.Import` 应用配置包与 refills（此后再无任何快照覆盖，消除窗口互覆），成功后删除 marker 与含凭据的 sidecar；失败保留标记供下次重启重试。
4. **备份列表与保留**：`ListBackups` 同时列出 `.db`（`kind=sqlite`）与 `.tar.gz`（`kind=unified`，仅做 gzip 头快检，不送入 SQLite 校验器），`PruneUnifiedBackups` 默认保留最新 10 份受管 `yijie-unified-*.tar.gz`（不触碰其他 `.db` 或非受管文件）。

## 后果

- 十万级片库（>256MB，实测 288MiB 不可压缩 DB）导出、上传、预检与恢复全链路可用，导出与恢复内存驻留不随库体积线性膨胀。
- 统一恢复链路的 `PRAGMA integrity_check` 次数由 5 次降为 **1 次**（重启替换仅做 SHA-256 摘要核验；传统未摘要绑定恢复也至多 1 次），满足 ≤2 次目标。
- 消除 `[T_import, T_restart]` 在线导入数据被旧快照覆盖的窗口；refills 以 `0600` sidecar 短暂落盘并在应用后立即删除，Web 端与 API 调用者均收到明确的「重启生效」语义（破坏性交互变更，前端已同步调整）。
