# ADR-012: 品牌唯一写法小写 `yijie` 与外部技术标识冻结边界

## Status
Accepted（2026-12-26 用户拍板确认，重申并落实 2026-12-01「唯一小写 `yijie`、不带中文别名」拍板）

## Context
- 2026-12-01 11:48 用户明确拍板：产品名称唯一写法为小写英文 `yijie`，不采用中文名称、中文别名或中英双名，界面、文档、命令、制品、默认服务名与 SDK 统一。
- 现行代码与文档中扩散了 `YiJie`（如 `config.AppName = "YiJie"` 作为默认 `ServerName`、Jellyfin `ProductName`、Web `<title>` 与 UI 品牌文案、`YiJie（亦界）` 标题），形成评审问题 R-G17 的品牌半项。

## Decision
1. **人类可读品牌唯一为小写 `yijie`**：
   - `config.AppName = "yijie"`；默认 `ServerName`、Jellyfin `ProductName`、CLI 版本/帮助输出、Web `<title>` 与页面标题后缀、登录/侧栏/顶栏/设置默认服务名、Bot 与通知标题/正文、文档一级标题统一使用 `yijie`，彻底移除「亦界」别名。
   - Web 端上报会话的 `ClientName` 统一为 `"yijie Web"`（历史会话表中已落库的 `"YiJie Web"` 字符串不做追溯重写）。
2. **冻结保留的线缆与外部仓标识（不做破坏性改名）**：
   - 自定义 HTTP 头 `X-YiJie-*`（含 `X-YiJie-Stream-Format`、`X-YiJie-Transcode-Id`、`X-YiJie-Transcode-Backend`、`X-YiJie-Signature`、`X-YiJie-Event`、`X-YiJie-Client`）属于已发布并被前端/接收方消费的协议标识，**原样保留大小写与拼写**。
   - 出站 UA 技术 token（如 `YiJie-Notify/1.0`、`YiJie-Bot/1.0`、`YiJie-LiveTV/1.0`、`YiJie/<ver>` 市场请求 UA）与第三方字幕 UA 中的兼容标识冻结保留，避免对端风控/解析或回调校验出现无谓漂移。
   - 外部 GitHub 仓库地址 `github.com/wenfer/YiJie` 与 `wenfer/YiJie-plugins` 及默认市场索引 URL 保留原名；若未来外部仓改名，须先提供重定向/双地址灰度方案再另行落 ADR。
   - 环境变量前缀 `YIJIE_*`、Go module 名 `yijie`、契约名 `yijie.plugin.v2` 保持不变（本就符合）。

## Consequences & Invariants
- 外部审查或检索时不得以 `X-YiJie-*` 头或 `wenfer/YiJie-plugins` URL 的存在判定品牌决策未执行；判断标准为 `AppName`、默认 `ServerName`、UI/通知展示文案与文档主标题。
- `internal/config/brand_contract_test.go` 锁定 `AppName == "yijie"` 与默认 `ServerName == AppName`。
