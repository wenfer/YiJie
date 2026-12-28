# yijie 内核架构

本文档说明如何将 [CONSTITUTION.md](CONSTITUTION.md) 的产品定位与领域公理落实为三层内核架构、核心数据模型、`yijie.plugin.v2` 四槽插件契约与交付体系。

---

## 1. 三层声明式内核总览

```mermaid
flowchart TD
  subgraph L1["L1 接入与四槽沙箱扩展层"]
    S["StoragePlugin (115 / OpenList / WebDAV)"]
    C["CatalogPlugin (TMDB / Douban / Bangumi)"]
    R["ResolverPlugin (外部资源解析)"]
    T["TransferPlugin (转存 / 离线 / 下载桥接)"]
    Local["Local Storage & Intake (硬链 / 整理 / 回滚)"]
    Live["Live Stream Source (M3U / TXT 无限流)"]
  end

  subgraph L2["L2 核心领域与声明式状态机层"]
    WorkGraph["Work Graph (Canonical Work + Multi-Source)"]
    Reconciler["Intent Reconciler (自动追更 / 手动选源)"]
    Profile["Quality Profile (画质 / 编码 / 字幕选优)"]
    Bus["Unified Event Bus & Progressive Pipeline"]
    Budget["Rate Budget & Backoff (网盘风控预算)"]
  end

  subgraph L3["L3 统一交付与双面接口层"]
    Delivery["Unified Delivery Engine (302 / Proxy / Transcode / Trace)"]
    JF["Jellyfin 12.4.0 API (Infuse / VidHub / 官方端)"]
    Cinema["Web Cinema API (发现 / 影院 / 播放器)"]
    Console["Web Console API (存储 / 插件 / 任务 / 诊断)"]
  end

  S & Local & Live --> WorkGraph
  C --> WorkGraph
  C --> Reconciler
  R & T --> Reconciler
  Reconciler <--> Profile
  Reconciler --> Bus
  WorkGraph <--> Bus
  Bus --> Budget
  WorkGraph --> Delivery
  Live --> Delivery
  Delivery --> JF & Cinema
  Bus & Delivery --> Console
```

---

## 2. 核心领域模型（SQLite Schema）

围绕「作品中心」与「声明式调谐」建立最小正交核心表，消除文件驱动模型下的状态割裂：

| 表名 | 核心职责 | 关键字段与约束 |
|---|---|---|
| `media_works` | 逻辑作品第一公民 | `id`, `kind` (`movie\|series\|season\|episode\|video`), `parent_work_id`, `canonical_keys_json` (`tmdb`/`imdb`/`douban`/`bangumi`), `title`, `metadata_json`, `locked_fields_json`, `enrichment_state` |
| `media_sources` | 挂载在作品下的具体片源 | `id`, `work_id`, `provider_id`, `source_kind` (`local\|virtual\|live`), `remote_ref`, `tech_profile_json` (分辨率/编码/HDR/音轨/外挂字幕), `priority`, `health_state`, `missing`；同 `work_id` 支持多源并存与优先级切换 |
| `work_intents` | 用户的「想看 / 追更」期望状态 | `id`, `user_id`, `work_id`, `intent_type` (`want\|subscribe`), `autonomy_mode` (`auto\|manual`), `quality_profile_id`, `state` (`wanted\|resolving\|awaiting_confirm\|acquiring\|fulfilled\|failed`), `last_reason` |
| `acquisition_tasks` | 一次具体入库执行的追踪记录 | `id`, `intent_id`, `work_id`, `resolver_plugin_id`, `transfer_plugin_id`, `candidate_json`, `target_provider_id`, `state`, `progress_pct`, `bound_source_id`, `error_detail` |
| `user_work_state` | 跨端统一的消费与个人喜好状态 | `user_id`, `work_id`, `position_ticks`, `played`, `play_count`, `is_favorite`, `last_played_at`；完全与物理文件路径解耦 |
| `quality_profiles` | 画质、编码、字幕与置信度评分策略 | `id`, `name`, `rules_json`, `is_default`；内置预设并与 `work_intents` 关联校验 |
| `virtual_mounts` | 云端挂载配置（支持本地 `.strm` 镜像与纯虚拟直入） | `id`, `name`, `plugin_id`, `remote_path`, `target_library_id`, `sync_mode` (`strm\|virtual`), `local_strm_dir`, `sync_interval_mins`, `sync_cursor`, `next_retry_at`, `sync_checkpoint_json`, `enabled`；统一汇入 `media_sources` |
| `delivery_traces` | 结构化取流路由与排障轨迹 | `id`, `work_id`, `source_id`, `client_name`, `decision` (`direct\|redirect_302\|proxy\|transcode`), `fallback_reason`, `upstream_status`, `latency_ms`, `created_at`；自动截断保留最新 5 条（`DefaultMaxDeliveryTraces = 5`） |
| `notification_channels` | 加密的事件通知推送渠道 | `id`, `name`, `kind` (`webhook\|telegram\|feishu\|wecom\|dingtalk`), `endpoint_enc`, `secret_enc`, `events_json`, `enabled`, `last_sent_at`, `last_error` |
| `im_bots` | 通讯机器人配置（仅私聊交互） | `id`, `name`, `platform` (`telegram\|feishu\|dingtalk\|wecom`), `transport` (`long_poll\|stream\|webhook`), `credentials_enc`, `settings_json`, `enabled`, `status`, `last_error` |
| `im_user_bindings` | 外部 IM 账号与家庭成员绑定映射 | `id`, `bot_id`, `platform`, `external_user_id`, `external_chat_id`, `external_name`, `yijie_user_id`, `created_at` |

---

## 3. v2 四槽正交插件契约（`yijie.plugin.v2`）

插件通过 UDS + gRPC 与内核通信，**线编解码为 JSON Codec**（而非生成的 Protobuf 二进制）：`proto/yijie/plugin/v2/plugin.proto` 是字段命名契约，`sdk/pluginv2/types.go` 中手写 struct 的 JSON tag 是运行时事实来源，二者字段集合由 `sdk/pluginv2/proto_consistency_test.go` 在 CI 中自动比对防漂移（R-G09）。在 `Handshake` 阶段声明所实现的能力槽位集合（单个插件可同时实现多个槽位）及最小权限清单（出站域名白名单、内存/CPU 配额、配置 Schema），由内核强制套用 Linux 5 层 OS 沙箱执行。

| 能力槽位 | 核心 RPC 接口 | 语义与职责边界 |
|---|---|---|
| **CatalogPlugin** | `SearchCatalog` / `GetWorkDetail` / `ListFeed` | 提供片单、榜单与权威元数据，输出带标准外部 ID 的 `WorkCandidate` |
| **StoragePlugin** | `ListDir` / `WatchChanges` / `ResolveStream` | 同步云端目录增量变更直接入库；按 `remote_ref` 返回直链 URL、过期时间、请求头及推荐交付模式（`redirect` 或 `proxy`） |
| **ResolverPlugin** | `ResolveCandidates` | 接收标准 `Work` 身份与季集范围，返回结构化候选资源列表（标题、分辨率、编码、HDR、体积、字幕标签、置信度、资源令牌） |
| **TransferPlugin** | `SubmitTransfer` / `GetTransferStatus` / `CancelTransfer` | 接收候选令牌、目标存储与 `work_id` 执行转存或下载桥接；完成后返回目标存储 `remote_ref` 或本地产物路径（`storage_kind="local"` + `local_path`），经本地入库适配器整理后零误差绑定为 `media_sources` |

**主仓与生态仓分工**：`pan115`、`openlist` 等官方插件独立维护于外部插件仓（`wenfer/YiJie-plugins`），严格遵循 `yijie.plugin.v2` 契约构建与沙箱打包，主仓不耦合任何具体网盘私有逻辑。

---

## 4. 统一交付引擎与双面架构

### 4.1 Unified Delivery Engine
将本地文件直放、虚拟网盘直链（singleflight 缓存、过期前主动刷新、403 自动降级为服务端中转）、LiveTV 无限流转流与 FFmpeg 自适应硬件转码（VAAPI / QSV / NVENC / RKMPP，提供 `4K / 1080p / 720p / 480p` 画质阶梯）收敛于同一条交付管线：
- **统一安全边界**：全系统共用唯一一套 SSRF / 私网拦截、出站代理与 URL 脱敏日志底座，禁止任何模块私自实现平行 HTTP 代理。
- **403 降级语义（R-G06）**：服务端中转路径的上游 403 由引擎自动刷新直链并重试（服务端闭环）；302 直链路径的上游失败由**客户端重入 `?force_proxy=1`** 触发服务端中转（客户端闭环）——两种闭环均有效，不再宣称 302 直链可被服务端静默降级。
- **白盒诊断能力**：每次起播决策与异常降级写入 `delivery_traces`（保留最新 100 条，防止运维库膨胀；strm 条目 ID 与 LiveTV 频道 ID 记录于 `target_ref` 列而非混入 `work_id`），控制台可还原最近取流「选了哪条源 → 为何直链或降级中转 → 耗时与上游状态码」。

### 4.2 Local Intake（本地整理适配器）
本地目录监控与整理（硬链、移动、inode 级可逆回滚）作为本地存储的 Intake 适配器接入统一事件总线，整理完成后直接触发 `Work Graph` 挂载或更新 `media_sources`。

### 4.3 Web 双面分层架构
Web 应用在路由、导航、样式与权限边界上拆分为两个职责纯净的表面，共享同一内核状态：
- **观影面（Cinema Surface，默认入口 `/libraries`）**：覆盖片库（`/libraries`、`/libraries/items/:id`）、发现（`/discover`）、收藏（`/favorites`）与电视直播（`/tv`），支持影院深色与日间画廊浅色双主题、全局快搜、多源版本切换、字幕切换及选集连播；播放、进度与收藏统一走核心交付接口与 `user_work_state`，并严格按用户可见媒体库权限过滤。
- **运维面（Console Surface，`/admin/*`）**：聚焦仪表盘、入库任务与待人工确认队列、监控整理、媒体库管理、网盘挂载、电视直播源、刮削配置、v2 插件与沙箱等级、取流链路诊断、硬解探测、用户与媒体库授权及备份恢复，受 RBAC 权限严格隔离。

---

## 5. 内核模块目录映射

| 目录 | 职责说明 |
|---|---|
| `internal/kernel` | `WorkGraph`、意图调谐器（含剧集补齐）、`EventBus`、`KernelScheduler`、渐进式 `EnrichmentPipeline`、`SmartCollections` 与 `RateBudget` |
| `internal/library` / `internal/organize` / `internal/tasks` | 媒体库、扫描与条目模型、本地目录监控整理（稳定性检测/硬链搬家/回滚）与异步任务面 |
| `internal/strm` / `internal/livetv` | 云端 `.strm` 镜像同步（断点续传、风控节流）、虚拟挂载与 Live TV 频道流转发 |
| `internal/delivery` | 统一交付引擎、SSRF 与出站安全边界、302/中转缓存及 `delivery_traces` 轨迹存储（默认保留 100 条） |
| `internal/thumbs` / `internal/telemetry` / `internal/scraper` 内字幕 | 缩略图缓存、播放/告警事件存储与字幕搜索下载（写媒体目录旁原子落盘） |
| `internal/notify` | 复用统一 SSRF 防护与主密钥加密的事件通知分发（Webhook / Telegram / 飞书 / 企微 / 钉钉） |
| `internal/bot` | 通讯软件私聊机器人底座与四平台适配（Telegram / 飞书 / 钉钉 / 企微），复用 `discover`、`Reconciler` 与 `EventBus` |
| `internal/pluginmgr` / `internal/sandbox` | `yijie.plugin.v2` 宿主管理、Linux 5 层 OS 沙箱执行器与 UDS 出站域名白名单代理 |
| `internal/jellyfin` / `internal/contract` | Jellyfin 12.4.0 协议兼容层（含 `BoxSet` 智能合集与 Live TV）及 P0/P1/P2 契约回归测试 |
| `internal/transcode` / `internal/probe` | FFmpeg/FFprobe 媒体流探测、自适应清晰度阶梯、中文字幕烧录与多硬件加速管线 |
| `internal/mediautil` / `internal/scraper` / `internal/discover` | 文件名清洗解析、TMDB/豆瓣元数据刮削与发现页多源聚合 |
| `internal/adminapi` / `internal/auth` | Web 前后台接口（`/api/v1/*`）、会话鉴权与家庭多用户 RBAC / 媒体库可见性隔离 |
| `internal/db` / `internal/crypto` / `internal/cfgpkg` | SQLite 迁移与 `VACUUM INTO` 升级保护、主密钥 AES-GCM 加密及 `v2.0` 配置/统一备份包 |
| `sdk/pluginv2` | `yijie.plugin.v2` 跨平台 Go SDK（Manifest 校验、UDS gRPC 服务端与出站代理 HTTP 客户端） |
| `web/` | 内嵌预压缩 React 单页应用，隔离观影面（`.app-cinema`）与控制台（`/admin/*`） |

---

## 6. 架构决策记录（ADR）

所有改变核心数据模型、插件协议、安全边界或外部协议契约的决策，均须在 `docs/adr/NNN-title.md` 新增记录说明背景、方案与不变量影响：

- [ADR-001：核心领域模型与事件驱动调谐器](adr/001-kernel-domain-model.md)
- [ADR-002：`yijie.plugin.v2` 四槽正交插件契约与沙箱边界](adr/002-plugin-v2-four-slot-contract.md)
- [ADR-003：统一交付引擎（`internal/delivery`）](adr/003-unified-delivery-engine.md)
- [ADR-004：统一调度器、剧集自动补齐与智能合集](adr/004-m2-scheduler-series-collections.md)
- [ADR-005：渐进式富化管线、加密事件通知与发现聚合](adr/005-m3-enrichment-notifications-profiles.md)
- [ADR-006：通讯软件通知扩展与私聊交互式机器人](adr/006-im-notifications-and-bots.md)
- [ADR-007：下载器转存与本地 Intake 入库](adr/007-downloader-transfer-local-intake.md)
- [ADR-008：显式硬件解码选择与播放链路诊断增强](adr/008-hw-decode-selection-and-trace-diagnostics.md)（后端范围经 ADR-013 收窄为 4 个）
- [ADR-009：转码会话保留与诊断](adr/009-transcode-session-retention-and-diagnostics.md)
- [ADR-010：云端本地 `.strm` 镜像同步、风控保护与通知聚合](adr/010-cloud-local-strm-sync-and-notify-batching.md)
- [ADR-011：Jellyfin 对外协议基线固定为 12.4.0 与兼容边界](adr/011-jellyfin-12-baseline.md)
- [ADR-012：品牌唯一写法小写 `yijie` 与外部技术标识冻结边界](adr/012-brand-lowercase-yijie.md)
- [ADR-013：硬件解码后端收敛为 QSV/VAAPI/NVENC/RKMPP（移除 V4L2 与 OMX）](adr/013-hw-backend-four-scope.md)
- [ADR-014：1–5 人家庭 RBAC 信任模型与文件安全边界](adr/014-household-rbac-trust-model.md)
- [ADR-015：B1 第一批安全止血策略（插件降级、Intake 防覆盖与播放状态归属）](adr/015-b1-security-stopgap-policy.md)
- [ADR-016：删除隔离暂存回滚与转存/多 artifact 入库原子幂等](adr/016-atomic-delete-transfer-and-artifact-intake.md)
- [ADR-017：统一备份流式容量契约与「仅暂存-重启替换」恢复模型](adr/017-unified-backup-streaming-and-restart-only-restore.md)
- [ADR-018：HTTP 代理 SSRF 盲区收敛、凭据头同源转发与 IM 回调防重放](adr/018-ssrf-proxy-origin-headers-and-im-replay-guard.md)
- [ADR-019：B2 内核剧集身份与投影一致性](adr/019-b2-kernel-episode-identity-and-projection.md)
- [ADR-020：用户观看状态单一权威](adr/020-user-work-state-single-source.md)
- [ADR-021：插件市场签名信任链](adr/021-plugin-marketplace-signature-trust-chain.md)
- [ADR-022：调度防抖、限速收口、RPC 超时与内存预算](adr/022-scheduler-debounce-ratebudget-rpc-timeout-memory-budget.md)
- [ADR-023：契约自检 Episodes 种子精确断言](adr/023-contract-episodes-seed-assertions.md)
- [ADR-024：播放交付双闭环与轨迹可观测性（R-G06~G08）](adr/024-playback-delivery-rg06-rg08.md)
- [ADR-025：`.strm` 单行净化、fallback 引擎收口、内部字段裁剪与组织轮询 checkpoint 治理](adr/025-strm-single-line-engine-fallback-internal-fields-polling-checkpoint.md)
- [ADR-026：资源稳定性与同步/契约收口（R-G15/G16/G05/G09）](adr/026-resource-stability-sync-contract-rg15-rg16-rg05-rg09.md)
- [ADR-027：优化建议批次收口（R-O1 ~ R-O5）](adr/027-optimization-batch-ro1-ro5.md)
