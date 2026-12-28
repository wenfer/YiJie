# ADR-026 资源稳定性与同步/契约收口（R-G15 / R-G16 / R-G05 / R-G09）

- 状态：已接受（2026-12-28）
- 范围：`internal/db`、`internal/config`、`internal/kernel`、`internal/strm`、`internal/pluginmgr`、`cmd/yijie`、`internal/adminapi`、`proto/yijie/plugin/v2`、`sdk/pluginv2`

## 背景

评审整改剩余的一般问题集中在资源稳定性与协议一致性：

- **R-G15**：无定时在线备份；`pre-upgrade` VACUUM INTO 硬编码 30s 超时且 `pre-swap` 为裸文件拷贝；迁移失败回滚后容器 `restart: unless-stopped` 会反复重试坏迁移；备份列表默认对每个 `.db` 跑全库 `integrity_check`。
- **R-G16**：EventBus 核心订阅缓冲过小（Reconciler 64 / Scheduler 16），满即静默丢弃且监控不可见。
- **R-G05**：失败同步也推进 `last_sync_at` 架空 `next_retry_at`；手动同步在 HTTP 请求内等待冷却（最长 24h）；风控判断用 `"403"`/`"验证"` 子串误判；`seen` 少量非零时仍可清理大量本地 `.strm`；冲突文件名跨轮漂移。
- **R-G09**：未知外部 ID 被同时写入 TMDB/Douban/Bangumi 槽位；未知转存状态被当作 running 无限轮询；`plugin.proto` 与手写 SDK struct 无自动比对，已存在字段漂移（`user_agent`、`storage_kind`、`local_path`）。

## 决策

1. **R-G15 备份与升级熔断**
   - 新增 `scheduled_backup` 调度任务（10 分钟检查一次实际周期），按 `backup_interval_hours`（默认 24，0 关闭）执行在线 `VACUUM INTO`，校验完整性后按 `backup_retention_count`（默认 7）清理；可选 `backup_export_dir` 异盘原子镜像。
   - 备份/校验超时统一可配 `backup_timeout_sec`（默认 600s，10s～7200s），升级前备份与校验均受其约束。
   - 待恢复替换前的 `pre-swap-*.db` 改用在线 `VACUUM INTO`，失败即中止恢复。
   - 迁移失败回滚后写入 `<data_dir>/yijie.db.migration-fuse.json`；同一或更低目标版本的重启直接拒绝自动重试，更高目标版本（修复版）允许尝试一次，成功即清除标记。
   - `GET /api/v1/system/backups` 默认不跑全库校验，`?verify=1` 显式开启。
2. **R-G16 事件总线可观测与补偿**
   - 核心订阅缓冲统一提升至 `kernel.CoreSubscriberBuffer = 1024`。
   - EventBus 新增 per-topic 丢弃计数、`DroppedByTopic()` 与 `SetDropObserver`；`/metrics` 导出 `yijie_eventbus_dropped_total{topic=...}`。
   - 生产入口注册观察者：限频写 `system_alerts(EVENTBUS_DROPPED)` 并触发一次基于持久化状态的 `ReconcileDueSubscriptions` / `PollActiveAcquisitions` 补偿对账。
3. **R-G05 虚拟同步状态机**
   - 迁移 030 为 `virtual_mounts` 增加 `last_attempt_at`；仅成功（`completed`）推进 `last_sync_at`，失败/限流/暂停/取消只更新 `last_attempt_at`。
   - 手动同步在冷却期内直接返回 `RetryCooldownError`，HTTP 层映射 `409 + retry_after` 与 `Retry-After` 头，不再在请求内阻塞等待。
   - `pluginmgr` 统一 `sanitizeRPCError` 保留 `kernel.ErrRateLimited` 哨兵；风控判定改为结构化信号（哨兵 + gRPC `ResourceExhausted` + 明确 token），移除 `"403"`/`"405"`/`"验证"` 等宽泛子串。
   - `.strm` 清理增加比例保护：本地归属文件 ≥5 时，本轮 `seen < 上一轮本地数 × 80%` 则整轮不清理并告警。
   - 同名冲突改用基于 `remoteRef` 的稳定 hash 后缀，并在全量爬取时预加载本地已有映射，避免跨轮文件名漂移。
4. **R-G09 适配层与契约漂移**
   - `canonicalKeysFromExternalID` 对未知/无前缀 ID 只写入 `Extra["external_id"]`，不再猜测站点 ID。
   - 未知转存状态映射为诊断失败（`AcqStateFailed` + `unknown transfer state` 详情 + 告警日志），不再当 running。
   - `plugin.proto` 补齐 `ResolveStreamRequest.user_agent`、`BoundArtifact.storage_kind/local_path`、`GetTransferStatusResponse.storage_kind/local_path`；新增 `sdk/pluginv2/proto_consistency_test.go` 在 CI 中对比 proto 字段与 SDK JSON tag 集合；文档明确线编解码为 JSON Codec。

## 影响与兼容性

- 现有配置缺少新字段时沿用默认值（定时备份默认启用）；旧 `config.json` 无需手工迁移。
- 迁移 030 仅新增可空列并回填历史 `last_sync_at`，向后兼容。
- `.strm` 冲突命名规则变化仅影响首次遇到同名冲突的条目；已存在目录会预加载映射保持稳定。
- 发布前仍需在具备 Go 环境的 CI 上通过 `build` 门禁；本轮新增红绿测试覆盖四类问题。
