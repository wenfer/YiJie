# ADR-006: 通讯软件通知扩展与私聊交互式机器人（`internal/bot`）

## Status
Accepted

## Context
YiJie 已有基于 `EventBus` 的单向事件推送（[internal/notify](../../internal/notify/service.go)）与完整的意图调谐入库链路（`WorkGraph` + `Reconciler` + `yijie.plugin.v2`）。在家庭影音场景中，用户希望在常用通讯工具（Telegram、飞书、钉钉、企业微信）内直接完成三件事：
1. 接收单向事件通知（包含钉钉在内的全平台推送）。
2. 在收到「待确认选源」或主动搜索时，通过私聊对话或交互卡片直接一键订阅、选源确认并管理待入库队列。
3. 入库与资源获取继续完全由 `Reconciler` 调度外部 `yijie.plugin.v2` 插件完成，不在内核耦合资源站规则或下载器。

## Decision

### 1. 通知渠道扩展钉钉（Migration `017_im_bots_and_dingtalk.sql`）
- 放宽 `notification_channels.kind` 约束至 `('webhook', 'telegram', 'feishu', 'wecom', 'dingtalk')`。
- `internal/notify` 新增 `KindDingTalk`，按钉钉自定义机器人规范在配置密钥时计算 `timestamp`（毫秒）+ HMAC-SHA256 `sign`，以 Markdown 格式投递并复用 `delivery.Guard` 进行 SSRF 防护与密钥脱敏。

### 2. 新增 `im_bots` 与 `im_user_bindings`（纯私聊 L3 交互层）
- `im_bots` 存储机器人配置、传输模式（`long_poll` / `stream` / `webhook`）、AES-256-GCM 加密凭据（`credentials_enc`）与默认入库策略（`auto` / `manual`、默认画质策略与目标存储插件）。
- `im_user_bindings` 将外部 IM 用户（`(bot_id, external_user_id)`）一对一绑定至家庭成员 `users.id`，采用 6 位一次性绑定码（5 分钟有效）在 Web 端生成并在私聊 `/bind <code>` 完成绑定，不在聊天窗口明文传递密码。
- **严禁群聊与平行状态表**：所有平台适配器在进入路由前强制丢弃群聊/频道消息，仅处理私聊与私聊卡片回调；所有订阅与待入库操作直接读写 `media_works`、`work_intents`、`acquisition_tasks`，由 `EventBus` 将待确认、完成、失败卡片回推给对应绑定用户。

### 3. 统一出站安全与零第三方依赖增量
- Telegram 长轮询、飞书 WebSocket 长连接、钉钉 Stream 长连接与企业微信 HTTP 回调均使用 Go 标准库及仓库现有依赖实现，全部出站 HTTP / WebSocket 均经 `delivery.Guard`（自动复用 SSRF 防护与 `ScrapeProxyURL` 出站代理）。
- 企业微信及 Webhook 模式回调接口通过平台签名/密文校验鉴权，不依赖 Web 会话。

## Consequences & Invariants
- 所有外部凭据（Bot Token / AppSecret / EncodingAESKey）静态加密保存，不落盘明文且不出现在接口返回与日志中。
- 未绑定 IM 用户无法触发媒体搜索、订阅或片库查询。
- 所有入库执行与转存仍完全遵循 `AGENTS.md` 插件边界，通过 `yijie.plugin.v2` 扩展。
