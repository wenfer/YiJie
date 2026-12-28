# ADR-010: 云端本地 `.strm` 镜像同步、风控保护与通知聚合

## 状态
已采纳

## 背景
在挂载 115 网盘等实施严格接口频控与风控策略的云盘插件时，原有实现暴露了三个核心问题：
1. **高频扫库触发风控**：`KernelScheduler` 每 15 秒触发一次 `SyncDueVirtualMounts`，且实现未校验同步周期或冷却退避；在游标为空或 `WatchChanges` 报错时直接退化为从根目录全量 BFS `ListDir`，中途被限流后 15 秒又重头扫描；目录递归也未透传子目录 `RemoteRef` (cid) 且未接入 `RateBudget`。
2. **入库通知雪崩**：`WorkGraph.MountSource` 与 `SyncItemToWorkGraph` 在存量更新和刮削回写时均会重复广播 `TopicSourceMounted`，`notify` 与 `bot` 又逐条实时发送，导致单次导入触发上千条推送。
3. **纯虚拟路径无法落盘刮削资产**：`virtual://` 路径无法作为本地目录写入 `.nfo`、海报和剧照，`scraper.persistToDisk` 直接失败返回 `partial_failed`。

## 决策

### 1. 统一演化 `virtual_mounts`，支持 `sync_mode = 'strm' | 'virtual'`
- 通过增量迁移 `023_cloud_strm_sync.sql` 为 `virtual_mounts` 新增 `sync_mode`、`local_strm_dir`、`sync_interval_mins`、`last_full_sync_at`、`next_retry_at`、`consecutive_errors`、`sync_checkpoint_json`、`initial_sync_completed`。
- 存量挂载保留 `sync_mode = 'virtual'` 默认值以确保向后兼容；**新建挂载默认 `sync_mode = 'strm'`**（推荐用于 115 等风控严格网盘）。
- `.strm` 默认托管在 `data/strm/<library_id>/<mount_id>/`，也支持挂载时指定自定义本地可写目录。
- `.strm` 文件采用去视频后缀命名（冲突时保留原后缀）并附带可选元数据注释行：
  ```text
  plugin://<plugin_id>/<remote_ref>
  # yijie-meta: container=<ext> size=<bytes> mtime=<unix>
  ```
- 仅对符合视频特征且达到最小体积阈值（默认 10MB，`SizeBytes == 0` 时不拦截）的条目生成 `.strm`，默认**零下载网盘内海报/NFO/字幕**；元数据与图片一律通过本地刮削落盘至 `.strm` 同级目录。

### 2. 风控预算、串行抖动、熔断退避与 BFS 断点续扫
- `SyncDueVirtualMounts` 严格遵守 `sync_interval_mins > 0`（新建默认 `0`，即首次同步后仅手动触发）、`last_sync_at + interval`、`next_retry_at` 与 `RateBudget` 退避状态。
- 解耦「扫描本地库」与「同步网盘」：`handleScanLibrary` 只扫描本地路径（含托管 `.strm` 目录），不再顺带调用网盘插件。
- `internal/strm` 对同一 `plugin_id` 强制串行加锁，接入共享 `RateBudget.WaitWithJitter`（内核通过 `ConservativeProviderBudgetConfig()` 为云盘提供方统一默认 `0.6 req/s`、`burst=1`、`15m → 1h → 4h → 16h → 24h（上限）` 退避，不硬编码特定网盘名称），`ListDir` 透传子目录 `RemoteRef` 且单页 `PageSize=500`。
- 收敛遗留双轨 `.strm` 调度：移除 `/api/v1/strm/tasks` 与 `RunScheduledTasks`，统一走 `virtual_mounts`；配置包导入历史 `strm_tasks` 时自动转换为 `virtual_mounts(sync_mode='strm')`。
- 检测到 `429`/`403`/`405`/`ResourceExhausted`/风控关键词时立即熔断中止遍历，持久化 `next_retry_at` 与 BFS 队列断点 `sync_checkpoint_json`，发送去重告警与 `provider.rate_limited` 事件，并严禁在报错或空结果时删除任何本地 `.strm` 文件。

### 3. 源头去重与统一通知聚合器
- `SourceMountedEvent` 增量扩展 `UpdatedOnly`、`InitialSync`、`Trigger`、`BatchID`、`WorkKind`、`Title`、`SeriesTitle`、`SeasonNumber`、`EpisodeNumber`。
- 存量更新、刮削回写（`SyncItemMetadataToWorkGraph`）不再广播新增挂载事件。
- 新增 `internal/notify/coalescer.go` 统一聚合 `source.mounted` 事件（`notify` 与 `bot` 共用）：按 `(library_id, provider_id)` 分桶做 `15s` 防抖 / `60s` 最长等待合并，并在 `sync.batch_finished` 到达时立即刷新；自动折叠同剧多集与大批量/首次导入摘要，确保 1,000 集导入只发 1 条汇总通知。
- Jellyfin WebSocket `NotifyLibraryChanged` 增加 3 秒防抖批量推送。

### 4. 遗留虚拟源元数据缓存兜底
- 对于 `virtual://` 等非本地文件路径的存量源，`scraper.persistToDisk` 回退写入 `data/metadata/<item_id>/`，避免持续产生 `partial_failed`。

## 影响与不变量
- **单一事实来源**：本地 `.strm` 仅为云端目录与本地刮削资产容器，入库后仍收敛于 `media_works` 与 `media_sources`（`source_kind='virtual'`、`kind='virtual_strm'`）。
- **单一交付底座**：所有播放仍 100% 走 `Delivery Engine`（302 / 代理 / 403 自动刷新降级 / `delivery_traces`）。
- **网盘零转码**：云端/虚拟片源（`source_kind='virtual'`、`virtual_strm`、`http_strm`）在 Web 与 Jellyfin 播放链路中一律禁止软/硬转码与远程 FFprobe/内封字幕提取，仅走原画直放或原生代理。
- **单一调度与限流**：全部后台同步走 `KernelScheduler` 与共享 `RateBudget`，跳过 `.strm` 的 `ffprobe`。
- **数据可逆与防误删**：迁移 `023` 仅做增量 `ALTER TABLE`；风控熔断、网络异常、禁用挂载或空目录均不删除本地 `.strm` 与用户手改 `.nfo`。
