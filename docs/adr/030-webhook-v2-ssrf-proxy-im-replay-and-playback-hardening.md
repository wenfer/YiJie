# ADR-030：Webhook V2 时间戳入签、代理 SSRF 收口、IM 空 ID 防重放与播放/静态交付加固

- 状态：Accepted
- 日期：2026-12-28
- 关联：ADR-018（SSRF 代理与 IM 防重放）、ADR-024（302 `?force_proxy=1` 双闭环与 trace 治理）、ADR-027（R-O2/R-O3）

## 背景

安全与交付复核暴露以下外部契约与安全边界缺口：

1. **Webhook 时间戳未入签（Critical）**：`X-YiJie-Signature` 仅对 `rawBody` 做 HMAC，且文档校验示例未核对 `body.timestamp == X-YiJie-Timestamp`，攻击者可改写请求头时间戳重放历史报文。
2. **代理模式 SSRF 盲区（Critical）**：`socks5h://` 跳过域名 `CheckRemoteIP`；HTTP 代理 `validateHTTPProxyTarget` 本地 DNS 失败时 fail-open；非标准数字/八进制/十六进制 IPv4 伪域名（`127.1`、`0177.0.0.1`、`0x7f000001`、`2130706433` 等）绕过 `net.ParseIP`，经代理侧解析访问回环/内网。
3. **重定向判源与敏感头剥离**：`CheckRedirect` 仅比对 `URL.Host` 导致 `https -> http` 同主机降级不剥头；`StripSensitiveHeaders` 遗漏 `Referer`；`canonicalHTTPHostPort` 对无端口 IPv6（`[2001:db8::1]`）判源错误。
4. **IM 回调防重放空 ID fail-open**：`ReplayGuard.Claim` 对空 `eventID` 直接放行；Telegram 允许 `update_id <= 0`；钉钉/企微/飞书缺省事件 ID 时跳过防重放。
5. **Delivery trace 升级与内存过滤**：`SQLiteTraceStore.EnsureSchema` 先建 `target_ref` 索引后 `ALTER TABLE` 导致旧库升级失败；`MemoryTraceStore.List` 漏滤 `TargetRef`。
6. **302 `?force_proxy=1` 闭环与播放写校验 TOCTOU**：Web 观影端 `TheaterPlayer` 未在直链失败时重入 `?force_proxy=1`；Jellyfin `s.strm` 回退分支丢失 `ForceProxy`；`checkPlaybackWriteAccess` 位于 `playMu` 锁外存在并发 TOCTOU。
7. **内嵌静态资源服务**：`/assets/` 暴露目录清单、`Accept-Encoding: gzip;q=0` 仍发 gzip、非 gzip 变体缺 `Vary: Accept-Encoding`、缺 `ETag`/304 协商缓存。

## 决策

1. **Webhook V2 签名契约**：
   - 新增 `X-YiJie-Signature-V2 = "sha256=" + hex(HMAC-SHA256(secret, X-YiJie-Timestamp + "." + rawBody))`，保留 `X-YiJie-Signature`（V1）向后兼容。
   - 更新 `docs/notification-webhook.md` 校验流程与 Go 示例：强制校验 V2 签名并在验签后核对 `body.timestamp == X-YiJie-Timestamp`。
2. **代理 SSRF 与重定向安全收口（`internal/delivery/ssrf.go`）**：
   - 无条件拦截非标准数字/八进制/十六进制 IPv4 伪域名（1–4 段全数值/十六进制且非标准 `net.ParseIP` 写法），避免误杀正常域名。
   - `socks5h://` 统一解析域名并对全部 IP 执行 `CheckRemoteIP`（解析失败 fail-closed）并直拨已校验 IP。
   - HTTP 代理本地 DNS 失败默认 fail-closed，仅当显式配置 `GuardOptions.TrustProxyDNS = true` 时放行代理侧解析。
   - `CheckRedirect` 改用 `SameHTTPOrigin`；`StripSensitiveHeaders` 补删 `Referer`；`canonicalHTTPHostPort` 改用 `u.Hostname()`/`u.Port()` 并规范化 IP 字面量。
3. **IM 防重放 fail-closed（`internal/bot`）**：
   - `ReplayGuard.Claim` 对空 `eventID` 返回 `false`（fail-closed）。
   - Telegram Webhook 拒绝 `update_id <= 0`（HTTP 400）。
   - 钉钉/企微/飞书在 `eventID == ""` 时回退为「认证头/参数 + 原始请求体」的 SHA-256 摘要作为去重键。
4. **Trace 迁移与播放闭环/并发安全**：
   - `SQLiteTraceStore.EnsureSchema` 先幂等补齐 `target_ref` 列再建索引；`MemoryTraceStore.List` 补齐 `TargetRef` 过滤。
   - `TheaterPlayer` 远端直放失败自动一次重入 `?force_proxy=1`；Jellyfin `s.strm` 回退通过可选 `strmProxyDeliverer` 接口透传 `ForceProxy`；播放写校验全部移入 `playMu` 锁内执行。
5. **内嵌静态资源加固（`web/embed.go`）**：
   - 禁止目录访问（`/assets`、`/assets/` 返回 404）；按 RFC 9110 解析 `Accept-Encoding` `q` 权重（`gzip;q=0` 不发 gzip）；全部静态响应统一带 `Vary: Accept-Encoding` 与按编码区分的强 `ETag`，支持 `If-None-Match` 304。

## 影响与兼容性

- 旧 Webhook 接收方仍可读取 `X-YiJie-Signature`（V1），建议尽快切换至 `X-YiJie-Signature-V2` 并核对 `body.timestamp`。
- HTTP 代理环境下若本地完全无 DNS 能力，需要显式启用 `GuardOptions.TrustProxyDNS`；默认安全优先（fail-closed）。
- `s.strm` 透传 `ForceProxy` 通过包内可选接口类型断言实现，不破坏既有 `StrmDeliverer` 契约。
