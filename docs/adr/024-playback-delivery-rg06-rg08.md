# ADR-024: R-G06~G08 播放交付线修复 — 302 重入闭环、trace 可观测性与云端源保留

- 状态：Accepted
- 日期：2026-12-28
- 关联：评审 R-G06 / R-G07 / R-G08；ADR-010（云端禁转码、直放优先）；ADR-011（Jellyfin 12.4.0 基线）；ADR-018（R-G02 LiveTV 凭据剥离）

## 背景

播放/交付线三项一般问题：

1. **R-G06**：`DeliverVirtual` 302 直链分支无失败闭环，`KERNEL_ARCHITECTURE.md` §4.1 却宣称「403 自动降级为服务端中转」（文档漂移）；Web Cinema `handlePlayerStream` 对所有源写死 `ForceProxy:true` 且 strm/LiveTV/虚拟回退写死 `ModeProxy`，架空引擎按插件 Mode/Headers 自动决策的能力——云端播放 100% 走服务器中转。
2. **R-G07**：`delivery_traces` 全局仅保留 5 条且 INSERT/Prune 非同事务（多客户端几次点播即覆盖故障现场）；`work_id` 列混存 strm 条目 ID 与 LiveTV 频道 ID；`recordTraceBestEffort` 用无超时 Background ctx；`pruneDBSessions` 的保留窗口被 running 会话占满时非运行历史可被清零；`TopicDeliveryTraced` 0 订阅者死事件。
3. **R-G08**：PlaybackInfo 在客户端禁用直放时 `continue` 剔除云端源，纯云端库返回 400 `NoCompatibleStream`——与 ADR-010「云端禁转码、直放优先」矛盾。

## 决策

### R-G06：302 重入闭环（客户端闭环 + 服务端支撑）+ 去 ForceProxy 写死
- 302 直链失败**无法由服务端捕获**（302 后的请求由客户端直发），采用评审给定的「重入闭环」口径：客户端对失败直链以相同 URL 追加 `?force_proxy=1` 重新请求，服务端改走中转。
- `GET /Videos/{id}/stream`（jellyfin）解析 `force_proxy=1` 注入 `DeliveryRequest.ForceProxy`；`docs/jellyfin-protocol.md` 全局约定补第 10 条说明该重入契约。
- Web Cinema `handlePlayerStream`：`ForceProxy` 由 `?force_proxy=1` 决定（默认 false）；strm/LiveTV/虚拟回退的 `DeliverRemoteStream` mode 由写死 `ModeProxy` 改为 `ModeAuto`，由插件 entry.Headers / Provider Mode / force_proxy 决定 302 或中转。
- `KERNEL_ARCHITECTURE.md` §4.1 修正：明确「服务端 403 自动刷新重试（中转路径）/ 客户端 `?force_proxy=1` 重入（302 路径）」双闭环，消除「302 可被服务端静默降级」的虚假承诺。

### R-G07：trace 可观测性收口
- `DefaultMaxDeliveryTraces` 5 → 100；`Record` 的 INSERT 与 prune 改**同一事务**（并发写入不超帽）。
- 新增迁移 029：`delivery_traces` 加 `target_ref` 列 + 索引；`EnsureSchema` 同步建列（幂等 ALTER 兼容）。strm 条目 ID 与 LiveTV 频道 ID 写入 `DeliveryRequest.TargetRef`，`work_id` 只承载真实 Work ID；`TraceFilter` 与 Console 查询支持 `target_ref`。
- `recordTraceBestEffort` 的 Background ctx 加 3s 超时。
- `pruneDBSessions` 保留窗口子查询限定 `status != 'running'`（running 永不删、不占配额）。
- 移除 `main.go` 中 0 订阅者的 `TopicDeliveryTraced` 发布（诊断保留在 `delivery_traces`，待真实订阅者出现再启用事件）。

### R-G08：云端源保留直放声明
- PlaybackInfo 转码分支中云端源不再因 `directDisabled` 被剔除：始终保留于 compatible，声明 `SupportsDirectPlay=true`、`SupportsDirectStream=true`、`SupportsTranscoding=false`、`TranscodingUrl=""`，交由客户端决策。

## 红绿验证

- `internal/delivery/engine_rg07_test.go`：默认保留量 100（旧 5 → 红）、`target_ref` 写读过滤、`work_id` 不再命中混存行、并发 Record 不超帽（旧非事务实现 → 红风险场景）。
- `internal/transcode/transcode_rg07_test.go`：running 会话占满最新位时历史不被清零（旧 SQL 红实锤 3 条历史全删）、溢出时保留最新 N 条非运行历史。
- `internal/jellyfin/playback_rg06_test.go`：`?force_proxy=1` 重入走中转（旧忽略 → 红）、缺省保持 302；R-G08 禁直放返回 200 且云端源保留直放声明（旧 400 → 红）。
- 既有测试同步：`TestDeliveryTracesStrictFiveRowCap` 改为显式 limit 覆盖语义；`livetv_test.go` / `rbac_test.go` 的 trace 断言改 `target_ref` 过滤；`delivery_workgraph_test.go` 的 R-G08 旧断言（400）改为新契约。

## 后果

- 302 直链失败具备可操作闭环，协议文档与实现一致；Cinema 云端播放恢复按插件 Mode 优先 302，不再强制全量中转。
- 取流故障现场保留量提升 20 倍且原子裁剪；身份列分离使按作品/按条目/按频道诊断互不污染；转码历史不再被长会话清零。
- 纯云端库在客户端禁直放时不再 400，符合 ADR-010 直放优先契约。
- R-G06/G07/G08 关闭。
