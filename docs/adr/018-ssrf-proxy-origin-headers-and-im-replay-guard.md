# ADR-018：HTTP 代理 SSRF 盲区收敛、凭据头同源转发与 IM 回调防重放

- 状态：Accepted
- 日期：2026-12-26
- 关联：ADR-003、ADR-006、ADR-014、ADR-015；评审 R-G01 / R-G02 / R-G03（B1-9 / B1-10，政策线 G-02/G-03、技术线 G-05/O-3）

## 背景

2026-12-26 评审在三项高优先级安全一般项中指出凭据与 SSRF 边界缺口：

1. **R-G01（HTTP 代理 SSRF 盲区）**：`delivery/ssrf.go` 配置 HTTP 代理时，目标域名只做 `isInternalHostname` 字符串黑名单，漏 `.lan` 与单标签主机名（`nas`、`router.lan`），且目标 DNS 由代理服务器解析，绕过了 `safeDialWithDialer` 的解析后 `CheckIP`；`isProxyIPBlocked` 漏 CGNAT `100.64.0.0/10`；刮削 `scraper/http_resilience.go` 把全量 RFC1918 填入 `AllowedLANHosts`，令目标 IP 校验也放行私网（目标白名单与代理端点白名单未分离）。
2. **R-G02（LiveTV HLS 分片跨 host 凭据头）**：`livetv/service.go` 用频道 `Cookie/Authorization/Referer` 请求 playlist 与分片，分片 URL 可由上游 m3u8 指向第三方域名，而 `delivery/engine.go:proxyHTTPStream` 初始请求不做跨 host 剥头（仅 HTTP 重定向 `CheckRedirect` 有），可被篡改 m3u8 外泄直播源凭据。
3. **R-G03（IM Bot 回调防重放）**：飞书配 `EncryptKey` 但 `VerificationToken` 空时跳过全部 token 校验且无 `X-Lark-Signature`/时间窗；钉钉 ±1h 且无 `msgId` 去重；企微不验 `ts` 新鲜度与 `MsgID`；Telegram 无 `update_id` 去重；`CommandRouter.handleActionToken` 的 `GetAction` 非一次性消费，写操作令牌可被重放。

## 决策

1. **SSRF 代理边界收敛（R-G01）**：
   - `isInternalHostname` 纳入 `.lan` 后缀与所有单标签主机名（不含 `.`），同时保留既有 `localhost`/`.local`/`.internal`/`.home.arpa` 规则；显式列在 `AllowedLANHosts` 的主机名/CIDR 仍可放行（不误伤管理员授权的内网 NAS）。
   - `isProxyIPBlocked` 补齐 `IsCGNAT(ip)`（`100.64.0.0/10`）；保留 RFC1918/loopback 代理端点的既有放行，以继续支持内网 HTTP/SOCKS5 代理。
   - HTTP 代理 `Proxy` 回调在转发前对目标域名做本地预解析（`g.resolver`）并对全部解析 IP 执行 `CheckRemoteIP`；字面量 IP 已由 `ValidateHTTPURL` 校验，公网域名在本地 DNS 不可用时交由代理（不误伤），内部后缀/短主机名已在 `ValidateHTTPURL` 拒绝或放行于显式白名单。SOCKS5 分支原有解析后校验保持不变。
   - 刮削目标白名单 `scrapeTargetAllowedLAN` 收窄为仅 loopback（`localhost`、`127.0.0.0/8`、`::1/128`），不再把全量 RFC1918/ULA 作为目标放行；代理端点豁免由 `isProxyIPBlocked` 独立负责，实现**目标白名单与代理端点白名单分离**。

2. **凭据头仅向同源目标转发（R-G02）**：
   - `delivery` 新增内部（永不转发）键 `CredentialOriginHeader` 与 `SameHTTPOrigin(a, b)`（scheme + host:port，默认端口归一化）。`proxyHTTPStream` 仅当 `targetURL` 与声明的 credential origin 同源时转发 `Cookie`/`Authorization`/`Referer`，`User-Agent` 始终允许。
   - `livetv.streamChannel` 在构造频道头时写入 `CredentialOriginHeader = streamURL`（playlist 源地址）；当 `segToken` 解出的分片 `targetURL` 与 `streamURL` 不同源时，额外调用 `stripCrossHostLiveCredentials` 主动剥离凭据头（纵深防御）。
   - 同源判定采用严格 scheme+host:port 比较：即便上游 playlist 与 CDN 同注册域但不同 host，也一律剥离凭据（安全优先于 CDN 兼容性），直播源凭据不得外泄至第三方域名。

3. **IM 回调验签、时间窗与一次性消费（R-G03）**：
   - 迁移 `026_bot_callback_replays.sql` 建立 `bot_callback_replays(platform, bot_id, event_id, seen_at)`，`ReplayGuard` 提供 24h 去重（DB 持久，按 `(platform, bot_id, event_id)` 声明"首次处理"；DB 错误 fail-closed；历史记录超 24h 可重新认领）。`Manager.buildAdapter` 注入 DB 守卫，各适配器独立构造默认内存守卫（有界 LRU）。
   - **飞书**：配置 `EncryptKey` 时强制校验 `X-Lark-Signature = SHA256(timestamp + nonce + encrypt_key + rawBody)`（hex，常数时间比对）与 `X-Lark-Request-Timestamp` ±5min 窗，即便 `VerificationToken` 留空也不再跳过；配置 `VerificationToken` 时仍做 payload token 比对；事件按 `header.event_id`（缺省回退 `message_id`）去重。
   - **钉钉**：签名时间窗由 ±1h 收紧至 ±5min，按 `msgId` 去重。
   - **企业微信**：GET/POST 均校验 `timestamp` ±5min 新鲜度，按 `MsgId` 去重（event 消息无 `MsgId` 时以 `ts|nonce|EventKey` 兜底）。
   - **Telegram**：`secret_token` 校验保留，按 `update_id` 去重。
   - **动作令牌**：`Store.ConsumeAction` 原子读取并删除令牌；`CommandRouter.handleActionToken` 先做属主校验（失败不消耗令牌），再对写操作（`ActionSubscribe`/`ActionConfirmCandidate`/`ActionRetryIntent`/`ActionDeleteIntent`）一次性消费；只读翻页/提示（`ActionSearchPage`/`ActionSelectIntent`）仍可重复。

## 后果

- HTTP 代理模式下访问内网 .lan/短主机名目标需管理员显式写入 `AllowedLANHosts`；未授权时 fail-closed 拒绝，并会做一次本地 DNS 预解析（仅 HTTP 代理生效时，有 3s 超时上界）。
- 飞书纯明文模式（仅 `VerificationToken`、无 `EncryptKey`）无官方签名头，仍以 token 比对 + 24h `event_id` 去重防护；推荐同时配置 `EncryptKey` 以启用签名与时间窗。
- LiveTV 跨 host 分片不再携带频道 Cookie/Authorization/Referer，可能与要求同凭据的第三方 CDN 不兼容，但杜绝了凭据外泄。
- 新增迁移 026，随 `db.Open` 自动应用；未建表时 DB 守卫 fail-closed，平台正常回调会重试。
