# ADR-027 优化建议批次收口（R-O1 ~ R-O5）

- 状态：已接受（2026-12-28）
- 范围：`internal/pluginmgr`、`web`、`web/scripts`、`deploy/Dockerfile`、`internal/notify`、`internal/config`、`AGENTS.md`、`docs/`

## 背景

评审意见书 4.3 的 5 项 Q 级优化建议（R-O1~R-O5）均属低风险、低工作量收口项：插件扇出串行导致尾延迟、前端制品与镜像冗余、Webhook 重放防御缺显式时间戳头与接收方文档、门禁制度与 Jellyfin 基线 ADR 缺自动化约束、恢复演练与发版质量记录未固化。

## 决策

1. **R-O1 插件扇出有界并发**
   - 新增 `internal/pluginmgr/fanout.go` 的 `fanOutRPC`：有界并发（`pluginFanoutConcurrency = 4`），按索引返回结果/错误保持原始插件顺序，单插件失败不取消其他插件；每个插件子调用使用 `context.WithTimeout` 套用 `pluginv2.DefaultRPCTimeout(method)`（与 R-M15 共用）。
   - 应用于 `CatalogProviderAdapter.ListPluginFeeds`（拆出 `listPluginFeedsFor`，保留部分成功 section）、`CatalogProviderAdapter.SearchPluginCatalog`、`CandidateResolverAdapter.ResolveCandidates`。
2. **R-O2 制品瘦身**
   - `web/scripts/gzip.mjs` 生成 `.gz` 后删除可压缩资源的原始副本（保留 `index.html` 与 <1KB / 不可压缩文件），`//go:embed all:dist` 仅内嵌 `.gz`，预计减少约 1.2–1.6MB 二进制。
   - `web/embed.go` 支持仅 `.gz` 布局：gzip 客户端直出预压缩；不支持 gzip 的客户端对 `.gz` 实时解压兜底；缺失资源 404 判定同时识别 `.gz`；抽 `newSPAHandler(fs.FS)` 便于测试。
   - `deploy/Dockerfile` 移除冗余 `curl`（改用 `wget` 下载 Jellyfin 源密钥），健康检查间隔 30s→60s（fork 减半，`retries=3` 仍 3 分钟内发现异常）。
3. **R-O3 Webhook 重放防御**
   - `notify.buildOutboundPayload` 为 webhook 增加 `X-YiJie-Timestamp` 头（RFC3339 UTC，与 body `timestamp` 同值），不改变既有 `X-YiJie-Signature = sha256=HMAC-SHA256(secret, rawBody)` 算法以保持向后兼容；`RedactURL` 畸形 URL 截断已在 R-M04 落地。
   - 新增 `docs/notification-webhook.md` 定义接收方验签、±5 分钟时间窗、body/header 时间戳一致性与 `(event, timestamp)` 重放去重流程。
4. **R-O4 门禁制度化**
   - `AGENTS.md` §5 增加测试门禁制度红线（禁止注释/删步骤/条件跳过；慢压测仅用 `-skip` 白名单）、修改 `JellyfinVer`/路由表必须同步基线 ADR、proto 与 SDK struct tag 必须同步。
   - 新增 `internal/config/governance_ro4_test.go`：`TestJellyfinBaselineBackedByADR` 校验 `JellyfinVer` 与 `docs/adr/*jellyfin*baseline*.md` 一致；`TestCIGatesPresentAndNotCommentedOut` 校验 `ci.yml` 必含全部门禁且未被注释；`TestReleaseWorkflowReusesCIGateAndTagOnly` 校验 `docker-ghcr.yml` 复用 `ci.yml`、依赖 `quality-gate` 且仅 tag 触发、无 `workflow_dispatch`。
5. **R-O5 恢复演练与发版公示**
   - `docs/recovery-guide.md` 新增第 5 节季度恢复演练 Checklist（11 步，含隔离沙箱、`.master.key` 异地核对、插件凭据解密、演练记录表）与第 6 节发版质量指标公示模板（门禁项与 CI run 记录）。
   - `AGENTS.md` 发版 SOP 第 3 步要求在报告中附本次质量门禁记录。

## 影响与兼容性

- 插件扇出返回值顺序与错误语义保持不变（仍是「全空且有错才报错」）；并发上限 4 可避免小 NAS 上同时拉起过多插件 RPC。
- `web/dist` 构建产物布局变化只影响未运行新 `gzip.mjs` 的旧产物（新旧布局 Handler 均兼容）；不支持 gzip 的客户端由实时解压兜底。
- Webhook 新头为增量字段，旧接收方忽略即可；现有签名算法与请求体结构不变。
- 治理测试在 `go test ./...`（CI 全量门禁）中自动生效，不新增外部依赖。
