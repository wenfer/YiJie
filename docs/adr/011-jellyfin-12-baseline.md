# ADR-011: Jellyfin 对外协议基线固定为 12.4.0 与兼容边界

## Status
Accepted（2026-12-26 用户拍板确认，正式取代 2026-12-01「对外报 Jellyfin 10.10.x」的早期拍板）

## Context
- 早期（2026-12-01）产品拍板要求对外报告 Jellyfin `10.10.x`，首批客户端为 VidHub、SenPlayer、Infuse、Fileball。
- 开发过程中提交 `490166a` 将 `internal/config/config.go` 的 `JellyfinVer` 升至 `12.4.0`，同步引入了 Jellyfin 12.x 的 `/socket` WebSocket 行为，并将 `/emby/*` 调整为 P2 历史兜底别名，但事先未编写 ADR（评审编号 R-M05）。
- 评审同时发现契约自检 `internal/contract/contract.go` 对 `/Shows/{id}/Episodes` 仅断言 HTTP 200，无法兜住版本基线下的语义回归（R-M18，归入后续 Q-2/B2-2 批次整改，不在本 ADR 内改契约代码）。

## Decision
1. **对外版本基线**：`config.JellyfinVer` 固定为 `12.4.0`，`/System/Info/Public`、`/System/Info` 与登录响应统一上报该版本；不实施回退 `10.10.x`。
2. **路由与鉴权基线**：
   - 主路由对齐 Jellyfin 12.x（无前缀路径，如 `/Users/...`、`/Items`、`/Shows/{id}/Episodes`、`/socket`）。
   - `/emby/*` 保留为**默认开启**的 P2 历史路径别名（大小写不敏感剥离前缀转发，见 `server.go`），`/embywebsocket` 保留兼容；仅用于兼容老客户端习惯，**不承诺 Emby 专有协议兼容**。
   - 鉴权首选 `Authorization: MediaBrowser ...` / `Bearer` / `?ApiKey=`，继续保留 `X-Emby-Authorization`、`X-Emby-Token`、`?api_key=` 兜底（与 `docs/jellyfin-protocol.md` 一致）。
3. **ADR 前置门禁**：今后任何修改 `JellyfinVer`、增删主路由前缀（含 `/emby/*` 默认开关）或改变鉴权主格式的提交，必须同步新增/修订 ADR 并通过 `contract-test`。

## Consequences & Invariants
- 客户端必须以 **Jellyfin 服务器类型**添加 `yijie`（文档与 `docs/recovery-guide.md` 保持一致）。
- 复审与发版前须在真实客户端实测 Infuse、VidHub、SenPlayer、Fileball 与 Jellyfin 官方客户端的登录、片库浏览、`/Shows/{id}/Episodes` 剧集非空与季集归属、多源切换与进度/收藏同步；不得以单一 HTTP 200 作为兼容证明。
- `internal/config/brand_contract_test.go` 锁定 `JellyfinVer == "12.4.0"`。
