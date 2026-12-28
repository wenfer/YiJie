# ADR-029：删除隔离回滚、损坏库灾难恢复降级、原子备份与迁移父记录门禁

- 状态：Accepted
- 日期：2026-12-28
- 关联：ADR-016、ADR-017、ADR-019、ADR-020、ADR-026

## 背景

安全与数据一致性深度评审发现多处高危数据损坏与恢复死锁隐患：

1. **删除隔离回滚/清扫（`internal/library/delete_quarantine.go`）**：`rollbackBatches` 在还原失败时仍删除 `manifest.json`；`finalizeCommittedBatches` 仅删除 `manifest.json` 而未原子落盘 `Committed: true`，进程崩溃时可能幽灵复活已删文件；`sweepDeleteQuarantine` 在存在未还原文件或缺少有效 manifest 时仍无条件 `os.RemoveAll`，永久销毁用户原片；且缺乏进程启动主动清扫入口。
2. **灾难恢复死锁（`internal/db/db.go` `ApplyPendingRestore`）**：对损坏现网库执行 `VACUUM INTO` 必败并直接中止恢复，导致反复重启死循环；同时忽略 `backupTimeout` 且失败未清理半成品 `pre-swap` 文件。
3. **迁移 027 / 028 缺父记录校验**：存量孤儿 `parent_work_id` 在 027 中导致 `NOT NULL constraint failed`；`NOT LIKE '%:S__E__'` 不兼容 ≥100 的三位集号；存量孤儿 `media_items.work_id` 在 028 中触发 `FOREIGN KEY constraint failed`。
4. **统一备份炸弹、暂存泄漏与原子落盘**：解压缺少 tar 条目数、累计落盘字节数与尾部 gzip 排空上限；导出 `VACUUM INTO` 落盘 `/tmp` 而非 `BackupsDir()` 隐藏目录；定时/手动/升级前备份直写最终文件名且失败不删（污染 `ModTime` 造成 24h 误跳过）；恢复暂存失败泄漏明文 `.opts.json`；`ApplyPendingRestore` 吞掉 `writePostRestoreConfigMarker` 错误；`validateDedicatedFolder` 查库出错时 Fail-Open。

## 决策

1. **删除隔离严格状态机**：
   - `rollbackBatches` 任一项还原失败或批次目录仍有未还原条目时，严禁删除 `manifest.json` 或批次目录。
   - `finalizeCommittedBatches` 先通过 `writeJSONAtomic`（临时文件 + `fsync` + `rename`）将 `Committed: true` 持久化，再异步 `RemoveAll`。
   - `sweepDeleteQuarantine` 仅清理明确 `Committed: true` 或已搬空且无残留条目的批次目录；仍有未还原文件或 manifest 缺失/损坏且目录非空时严禁 `RemoveAll`。提供 `Service.SweepDeleteQuarantine(ctx)` 供进程启动时以 `minAge=0` 主动清扫一次。
   - `validateDedicatedFolder` 与 `loadProtectedRoots` 全面改 Fail-Closed，查库/扫描/遍历出错一律拒绝整目录删除。
2. **灾难恢复降级留证与标记一致性**：
   - 新增 `ApplyPendingRestoreWithTimeout` 并由 `OpenWithBackupTimeout` 透传 `backupTimeout`。
   - `pre-swap` 快照写隐藏 `.tmp` 后原子重命名；当 `VACUUM INTO` 失败时删除 `.tmp` 半成品并降级为物理移存原库及 `-wal`/`-shm` 为 `corrupt-pre-swap-<ts>.db*` 留证，继续完成已校验备份替换。
   - `ApplyPendingRestore` 检查并传播 `writePostRestoreConfigMarker` 错误，失败时保留 `.pending-restore` 标记避免静默丢配置；`RestoreUnifiedBackupFromStaged` 在任一步失败时通过 `defer` 回滚清理明文 `.opts.json`、`.bundle.json`、`staged-restore-*.db` 与 `pre-restore-*.db`。
3. **原子备份与统一归档炸弹上限**：
   - 新增 `db.ConsistentBackupSQLDBVerified` / `ConsistentBackupVerified`：统一写隐藏 `.tmp` → `VerifyBackupIntegrity` → `0600` → 原子 `rename`，失败即删，覆写定时、手动与升级前备份。
   - 统一备份导出 `VACUUM INTO` 落盘 `BackupsDir()/.unified-export-tmp/`，失败自动清理；解压实施三道上限（tar 条目数默认 32、累计落盘默认 20 GiB、尾部 gzip 排空默认 1 MiB）。
4. **迁移 027 / 028 幂等与父记录门禁**：
   - 027 第一条 `UPDATE` 增加 `EXISTS (SELECT 1 FROM media_works p WHERE p.id = media_works.parent_work_id)`，并将匹配模式改为 `NOT LIKE ('%:S' || printf('%02d', COALESCE(season_number, 0)) || 'E' || printf('%02d', COALESCE(episode_number, 0)))`，兼容 ≥100 三位集号。
   - 028 增加 `JOIN media_works mw ON mw.id = m.work_id` 与 `JOIN users usr ON usr.id = u.user_id`。

## 后果

- 损坏现网库可通过重启恢复机制直接完成替换并保留原始损坏文件供事后排查，消除恢复死锁。
- 删除隔离在任何回滚/崩溃/重启路径下均不会误删未还原用户文件或幽灵复活已提交删除。
- 备份失败不再残留污染文件或触发 24h 误跳过；恢复暂存失败不泄漏明文凭据 sidecar。
- `Service.SweepDeleteQuarantine` 需在进程启动路径（`cmd/yijie/main.go` 或 `internal/library/library.go`）中调用一次以激活启动主动清扫。
