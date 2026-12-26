# ADR-016：删除隔离暂存回滚与转存/多 artifact 入库原子幂等

- 状态：Accepted
- 日期：2026-12-26
- 关联：ADR-007、ADR-014、ADR-015；评审 R-M12（政策 G-08 / 技术 M-07）

## 背景

评审 R-M12 指出三处「外部副作用先于 DB 记账，失败不可回滚且不幂等」：

1. `library.DeleteItem` 先删除磁盘目录/文件/sidecar，再提交 `deleteItemsTx`；DB 提交失败时文件已不可逆丢失但库里仍显示可播。
2. `submitCandidateTransfer` / `submitEpisodeTransfer` 先调外部 `SubmitTransfer` 再 INSERT `acquisition_tasks`；INSERT 失败产生远端孤儿任务与重试重复提交。
3. `completeAcquisitionArtifacts` 逐个 move/复制入库中途失败不记录已完成子项；重试时前项源已被移走，`IntakeLocalFile` 对源 `os.Stat` 永久失败，任务死锁。

## 决策

### 1. DeleteItem：同盘隔离暂存 → DB 提交 → 异步清理，失败回滚

- 先做纯校验规划（保留既有根目录/监控目录保护、共享目录保护、`EvalSymlinks` 越界与符号链接检查、非 Series 的 `tvshow.nfo` 保护），不触碰磁盘。
- 将待删目录/文件/字幕/同名 sidecar 按所属媒体库根 `cleanRoot` 原子 `os.Rename` 移入同文件系统的隐藏目录 `<cleanRoot>/.yijie-trash/<batchID>/`（扫描器忽略 `.` 开头目录；同盘 rename 不走跨设备复制）。
- 首次 rename 前写入 `manifest.json`（含全部预分配 `{orig, staged}` 映射、`committed=false`），保证进程中途崩溃也可恢复。
- 调用 `deleteItemsTx`：
  - 失败则逆序 `os.Rename` 移回原位，仅删除空暂存目录（绝不 `RemoveAll` 删除未能恢复的原文件），返回原始 DB 错误并记录 `item_delete_rollback` 事件；若回滚遇到目标路径被占用等异常，保留 `.yijie-trash` 现场并在错误中显式提示。
  - 成功则移除 manifest（标记已提交）、清理内部缩略图缓存，并异步删除各 `.yijie-trash/<batchID>` 目录；`DeletedFiles`/`DeletedFolders` 语义不变（对应原路径均已移走）。
- `sweepDeleteQuarantine` 在后续删除时清理超过 5 分钟的遗留批次：有未提交 manifest 的先按 manifest 恢复文件，已提交或无 manifest 的直接清理。

### 2. 转存：先落 `pending` 任务与幂等键，外部成功后绑定 `external_task_id`

- 预生成 `taskID` 作为 `idempotency_key`，先 INSERT `acquisition_tasks`（`state='pending'`、`external_task_id=''`，复用既有 CHECK 约束内状态，无需重建表）。
- 调用外部 `SubmitTransfer` 时通过 `Options["idempotency_key"] = taskID` 传递幂等键（经 `TransferSubmitterAdapter` 原样透传到 `pluginv2.SubmitTransferRequest.Options`，插件 SHOULD 按此键去重）。
- 外部提交失败：更新该行为 `failed` 并记录原因（限流仍按原逻辑将 intent 退回 `wanted`），不留 `pending` 僵尸行。
- 外部成功但 UPDATE 绑定 `external_task_id` 失败：用独立超时 `context`（`context.WithoutCancel` + 15s）补偿调用 `CancelTransfer` 撤销远端孤儿任务，并尽力标记本地任务 `failed`。
- `PollAcquisition` 对 `external_task_id` 为空的行直接返回（不查询空外部 ID），避免在途预插入行被调度器误轮询。

### 3. 多 artifact 入库：逐条持久化子状态 + 两阶段断点续传

- 迁移 `025` 为 `acquisition_tasks` 新增 `idempotency_key` 与 `artifact_progress_json` 列。
- `completeAcquisitionArtifacts` 以 `ref`（`RemoteRef` 或 `LocalPath`）为键维护子项进度并在每个子项阶段完成后立即落库：
  - 入库完成（含 move 后新路径 `FinalPath`/`RootPath`/`LibraryID`/`TargetWorkID`，`SourceID` 暂空）→ 立即保存，防止「已 move 未挂载」窗口重试时重找源文件。
  - `MountSource` 完成 → 写入 `SourceID` 并保存。
- 重试时：有 `SourceID` 的子项直接 `GetSource` 复用挂载结果；仅有入库路径的子项跳过 `IntakeLocalFile` 直接 `MountSource`。`MountSource` 自身按 `(provider_id, remote_ref)` 去重，避免重复挂载。

## 后果

- DB 瞬时故障不再造成不可逆原始文件丢失；远端孤儿转存与重试重复提交显著收敛；多 artifact 部分入库失败后可正常续传完成。
- 删除在 `.yijie-trash` 中短暂保留（毫秒级），由异步 goroutine 物理清除；进程崩溃遗留由 5 分钟后的下次删除触发恢复清理。
