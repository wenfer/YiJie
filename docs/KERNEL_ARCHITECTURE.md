# YiJie（亦界）内核架构与 v2 插件蓝图

本文档将 [CONSTITUTION.md](CONSTITUTION.md) 的产品定位与领域公理映射为清洁的内核分层、数据模型、v2 插件契约与演进路线。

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

## 2. Clean-Slate 核心领域模型（SQLite 概念 Schema）

围绕「作品中心」与「声明式调谐」建立最小正交核心表，消除文件驱动模型下的状态割裂：

| 表名 | 核心职责 | 关键字段与约束 |
|---|---|---|
| `media_works` | 逻辑作品第一公民 | `id`, `kind` (`movie\|series\|season\|episode\|video`), `parent_work_id`, `canonical_keys_json` (`tmdb`/`imdb`/`douban`/`bangumi`), `title`, `metadata_json`, `locked_fields_json`, `enrichment_state` |
| `media_sources` | 挂载在作品下的具体片源 | `id`, `work_id`, `provider_id`, `source_kind` (`local\|virtual\|live`), `remote_ref`, `tech_profile_json` (分辨率/编码/HDR/音轨/外挂字幕), `priority`, `health_state`, `missing`；同 `work_id` 支持多源并存与优先级切换 |
| `work_intents` | 用户的「想看 / 追更」期望状态 | `id`, `user_id`, `work_id`, `intent_type` (`want\|subscribe`), `autonomy_mode` (`auto\|manual`), `quality_profile_id`, `state` (`wanted\|resolving\|awaiting_confirm\|acquiring\|fulfilled\|failed`), `last_reason` |
| `acquisition_tasks` | 一次具体入库执行的追踪记录 | `id`, `intent_id`, `work_id`, `resolver_plugin_id`, `transfer_plugin_id`, `candidate_json`, `target_provider_id`, `state`, `progress_pct`, `bound_source_id`, `error_detail` |
| `user_work_state` | 跨端统一的消费与个人喜好状态 | `user_id`, `work_id`, `position_ticks`, `played`, `play_count`, `is_favorite`, `last_played_at`；完全与物理文件路径解耦 |
| `delivery_traces` | 结构化取流路由与排障轨迹 | `id`, `work_id`, `source_id`, `client_name`, `decision` (`direct\|redirect_302\|proxy\|transcode`), `fallback_reason`, `upstream_status`, `latency_ms`, `created_at` |

---

## 3. v2 四槽正交插件契约（`yijie.plugin.v2`）

插件通过 UDS + gRPC/Protobuf 与内核通信，在 `Handshake` 阶段声明所实现的能力槽位集合（单个插件可同时实现多个槽位）及最小权限清单（出站域名白名单、内存/CPU 配额、配置 Schema），由内核强制套用 Linux 5 层 OS 沙箱执行。

| 能力槽位 | 核心 RPC 接口 | 语义与职责边界 |
|---|---|---|
| **CatalogPlugin** | `SearchCatalog` / `GetWorkDetail` / `ListFeed` | 提供片单、榜单与权威元数据，输出带标准外部 ID 的 `WorkCandidate` |
| **StoragePlugin** | `ListDir` / `WatchChanges` / `ResolveStream` | 同步云端目录增量变更直接入库；按 `remote_ref` 返回直链 URL、过期时间、请求头及推荐交付模式（`redirect` 或 `proxy`） |
| **ResolverPlugin** | `ResolveCandidates` | 接收标准 `Work` 身份与季集范围，返回结构化候选资源列表（标题、分辨率、编码、HDR、体积、字幕标签、置信度、资源令牌） |
| **TransferPlugin** | `SubmitTransfer` / `GetTransferStatus` / `CancelTransfer` | 接收候选令牌、目标存储与 `work_id` 执行转存或下载桥接；完成后返回目标存储 `remote_ref`，内核直接零误差绑定为 `media_sources` |

**主仓与生态仓分工**：`pan115`、`openlist` 等官方插件独立维护于外部插件仓（`wenfer/YiJie-plugins`），严格遵循 `yijie.plugin.v2` 契约构建与沙箱打包，主仓不耦合任何具体网盘私有逻辑。

---

## 4. 统一交付引擎与双面架构

### 4.1 Unified Delivery Engine
将本地文件直放、虚拟网盘直链（singleflight 缓存、过期前主动刷新、403 自动降级为服务端中转）、LiveTV 无限流转流与 FFmpeg 硬件转码（VAAPI / QSV / NVENC / RKMPP）收敛于同一条交付管线：
- **统一安全边界**：全系统共用唯一一套 SSRF / 私网拦截、出站代理与 URL 脱敏日志底座，禁止任何模块私自实现平行 HTTP 代理。
- **白盒诊断能力**：每次起播决策与异常降级写入 `delivery_traces`，运维台可一键还原任意影片「选了哪条源 → 为何直链或降级中转 → 耗时与上游状态码」。

### 4.2 Local Intake（本地整理适配器）
本地目录监控与整理（硬链、移动、inode 级可逆回滚）作为本地存储的 Intake 适配器接入统一事件总线，整理完成后直接触发 `Work Graph` 挂载或更新 `media_sources`。

### 4.3 Web 双面分层架构
Web 应用在路由、导航与 API 边界上拆分为两个职责纯净的表面，共享同一内核状态：
- **观影面（Cinema Surface）**：发现片单、想看/追更按钮、海报墙、库内收藏、直播频道、内置 Web 播放器（支持多源版本切换、字幕切换、选集连播）。播放与进度统一走核心交付接口与 `user_work_state`。
- **运维面（Console Surface）**：存储源管理、v2 插件与沙箱等级、入库任务与待人工确认队列、取流链路诊断、硬解探测、用户管理与统一备份恢复。

---

## 5. 可复用底层资产清单

在 Clean-slate 内核重构中，优先提纯并复用以下经过验证的底层组件：
- `internal/sandbox`：Linux 5 层 OS 沙箱执行器与 UDS 出站域名白名单代理。
- `internal/jellyfin` 与 `internal/contract`：Jellyfin 12.4.0 协议适配层及自动化 P0/P1/P2 契约回归测试器。
- `internal/transcode` 与 `internal/probe`：FFmpeg/FFprobe 探测、多硬件加速管线与中文字幕烧录。
- `internal/mediautil` 与 `internal/scraper`：文件名清洗解析引擎、TMDB/豆瓣抗熔断元数据客户端。
- `internal/crypto`、`internal/cfgpkg`、`internal/db`：主密钥保护、统一配置迁移包与 `VACUUM INTO` 升级前一致性备份。

---

## 6. M1 最小垂直闭环与 ADR 演进机制

### M1 验收闭环（Vertical Slice）
1. **底座就绪**：落地 Clean-slate 新 Schema 与核心服务（`Work Graph`、`Intent Reconciler`、`Event Bus`、`Unified Delivery`）。
2. **虚拟源直入**：落地 `yijie.plugin.v2` 契约与沙箱宿主，接通 v2 版 `pan115` / `openlist` 插件，实现网盘片源无 `.strm` 落盘直接入库与 302/中转播放。
3. **自动入库打通**：配合一个最小参考 `Resolver + Transfer` 插件，跑通「发现页点击想看 → 生成 Intent → Reconciler 选优或挂起确认 → 入库携带 `Work ID` 挂载 → Infuse 与 Web 影院即时可播 → 链路诊断可查」完整垂直闭环。

### 后续演进（M2+）与 ADR 规范
- **M2+ 方向**：LiveTV 彻底合入统一交付引擎、Web 观影面与运维面体验精细化、剧集季集自动补齐、智能片单以 Jellyfin Collections 形态透出至第三方播放器。
- **ADR 沉淀**：所有改变核心数据模型、插件协议、安全边界或外部协议契约的决策，均须在 `docs/adr/NNN-title.md` 记录背景、方案与不变量影响。
