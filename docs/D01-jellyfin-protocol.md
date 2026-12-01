# yijie D01 Jellyfin 10.10.x 兼容协议基线

> 基线版本号：对外报告 `10.10.6`（`10.10.x`）｜参考来源：PRD 7.5 & 需求梳理 v0.3 第 6 节

## 1. 全局编码与鉴权约定（FR-13）

1. **客户端服务器类型约定（DEC-18）**：所有客户端必须以 **Jellyfin 服务器类型** 添加 `yijie`；`/emby/*` 仅作为历史兜底别名，不承诺 Emby 协议兼容。
2. **UDP 局域网发现（7359/udp，DEC-18）**：Docker 部署如需客户端广播自动发现，必须配置 `network_mode: host`（bridge 模式下广播包无法跨网段送达）。
3. **JSON 命名**：所有 Jellyfin 接口响应使用 `PascalCase`。
2. **ID 格式**：32 位无横线小写十六进制 GUID（基于稳定路径/命名空间确定性生成，如 `md5`/`sha256` 截断为 128-bit hex）。
3. **时间与日期**：
   - 时长/播放进度：`ticks`（1 秒 = `10,000,000` ticks）。
   - 日期时间：ISO 8601 UTC（如 `2026-12-01T00:00:00.0000000Z`）。
4. **路由匹配**：
   - 全路由大小写不敏感。
   - 支持 `/emby/*` 前缀别名，Strip 前缀后与根路由走同一鉴权与处理器。
   - 请求 JSON 体未知字段静默忽略。
5. **数组与分隔符**：
   - 查询数组参数支持逗号 `,` 或竖线 `|`（`genres` / `studios` / `tags` / `officialRatings` 优先支持竖线分隔，同时兼容逗号）。
6. **Token 提取顺序（三入口等价）**：
   - Header `X-Emby-Token`
   - Header `Authorization` / `X-Emby-Authorization` 中的 `MediaBrowser Token="..."`（或 `Emby Token="..."`）
   - Query 参数 `api_key` 或 `ApiKey`
7. **客户端识别**：解析 `X-Emby-Authorization` / `Authorization` 中的 `Client`、`Device`、`DeviceId`、`Version`，结合 `User-Agent` 识别 `VidHub` / `SenPlayer` / `Infuse` / `Fileball`。

## 2. 接口清单（P0 / P1 / P2）

### P0（必须 100% 通过）
- `UDP :7359` 局域网发现（响应 `Id`, `Name`, `Address`, `EndpointAddress`）
- `GET /System/Info/Public`
- `GET /System/Ping`、`POST /System/Ping`
- `POST /Users/AuthenticateByName`（错误密码返回 `401` 空响应体）
- `GET /Users/Me`
- `GET /Users/Public`
- `GET /UserViews`、`GET /Users/{userId}/Views`
- `GET /Items`、`GET /Users/{userId}/Items`
- `GET /Persons`
- `GET /Items/{itemId}`、`GET /Users/{userId}/Items/{itemId}`
- `GET /Shows/{seriesId}/Seasons`
- `GET /Shows/{seriesId}/Episodes`
- `GET /Items/{itemId}/Images/{imageType}`、`GET /Items/{itemId}/Images/{imageType}/{imageIndex}`（支持 `maxWidth`/`maxHeight` 等比缩放）
- `GET /Items/{itemId}/PlaybackInfo`、`POST /Items/{itemId}/PlaybackInfo`
- `GET /Videos/{itemId}/stream`、`HEAD /Videos/{itemId}/stream`（及 `/Videos/{itemId}/stream.{container}`）
- `POST /Sessions/Playing`、`POST /Sessions/Playing/Progress`、`POST /Sessions/Playing/Stopped`、`POST /Sessions/Playing/Ping`
- `POST /UserPlayedItems/{itemId}`、`DELETE /UserPlayedItems/{itemId}`（及 `/Users/{userId}/PlayedItems/{itemId}`）
- `POST /Sessions/Capabilities`、`POST /Sessions/Capabilities/Full`（均返回 `204`）

### P1（目标 ≥ 95%，全部落地）
- `GET /UserItems/Resume`、`GET /Users/{userId}/Items/Resume`
- `GET /Shows/NextUp`
- `GET /Items/Latest`、`GET /Users/{userId}/Items/Latest`（**必须返回扁平数组**）
- `GET /Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{format}`
- `POST /UserFavoriteItems/{itemId}`、`DELETE /UserFavoriteItems/{itemId}`（及 `/Users/{userId}/FavoriteItems/{itemId}`）
- `GET /Branding/Configuration`、`GET /Branding/Css`
- `GET /QuickConnect/Enabled`（返回 `false`）
- `GET /Sessions`
- `GET /System/Endpoint`
- `DELETE /Videos/ActiveEncodings`（返回 `204`）
- `GET /Search/Hints`
- `GET /Items/{itemId}/Download`

### P2（兜底兼容）
- `POST /Users/{userId}/PlayingItems/{itemId}`、`POST /Users/{userId}/PlayingItems/{itemId}/Progress`、`DELETE /Users/{userId}/PlayingItems/{itemId}`
- `GET /Items/Filters`、`GET /Items/Filters2`
- `GET /Users/{userId}/Items/Root`、`GET /Items/Root`
- `GET /Items/{itemId}/Similar`
- `GET /System/Info`
- `/emby/*` 全路径别名
- 未知路径返回 `404`，并脱敏记录请求路径（不记录 token/cookie/api_key）。
