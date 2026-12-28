# yijie Jellyfin 12.4.0 兼容协议基线

> 对外报告版本：`12.4.0`（对齐 Jellyfin `12.x` 规范；基线决策与兼容边界见 [ADR-011](adr/011-jellyfin-12-baseline.md)）。

## 1. 全局编码与鉴权约定

1. **客户端服务器类型约定**：所有客户端以 **Jellyfin 服务器类型**添加 `yijie`；上游 Jellyfin 12.0+ 已移除 `/emby/*` 与 `/mediabrowser/*` 路由前缀，本服务保留 `/emby/*` 作为**默认开启**的 P2 历史兜底别名（见 [ADR-011](adr/011-jellyfin-12-baseline.md)），不承诺 Emby 专有协议兼容。
2. **UDP 局域网发现（`7359/udp`）**：Docker 部署如需客户端广播自动发现，必须配置 `network_mode: host`（bridge 模式下广播包无法跨网段送达）。
3. **JSON 命名**：所有 Jellyfin 接口响应使用 `PascalCase`。
4. **ID 格式**：32 位无横线小写十六进制 GUID（基于稳定路径/命名空间确定性生成）。
5. **时间与日期**：
   - 时长/播放进度：`ticks`（1 秒 = `10,000,000` ticks）。
   - 日期时间：ISO 8601 UTC（如 `2026-12-01T00:00:00.0000000Z`）。
6. **用户名与路由规范（Jellyfin 12.x）**：
   - 用户名严格大小写不敏感（创建与登录均按小写归一化防重复账号）。
   - 全路由大小写不敏感；请求 JSON 体未知字段静默忽略。
7. **数组与分隔符**：
   - 查询数组参数支持逗号 `,` 或竖线 `|`（`genres` / `studios` / `tags` / `officialRatings` 优先支持竖线分隔，同时兼容逗号）。
8. **Token 提取顺序（12.4 标准优先，兼容兜底）**：
   - 首选标准 Header：`Authorization: MediaBrowser Client="...", Device="...", DeviceId="...", Version="...", Token="..."`（及 `Authorization: Bearer ...`）
   - 备选标准 Query（适用于外部直链播放/图片下载）：`?ApiKey=...`
   - 历史兼容兜底：`X-Emby-Authorization`、`X-Emby-Token`、`?api_key=`
9. **客户端识别**：解析 `Authorization`（及兜底 `X-Emby-Authorization`）中的 `Client`、`Device`、`DeviceId`、`Version`，结合 `User-Agent` 记录连接客户端类型。
10. **302 直链失败重入（R-G06）**：插件/源声明 redirect 模式时，`/Videos/{id}/stream` 以 `302 Found` 下发直链；若客户端跟随直链失败（典型：直链过期上游 `403`），客户端应以**相同 URL 追加 `?force_proxy=1`** 重新请求，服务端改为走服务端中转返回媒体流。

## 2. 接口清单（P0 / P1 / P2）

### P0（核心接口）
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

### P1（常用扩展接口）
- `GET /UserItems/Resume`、`GET /Users/{userId}/Items/Resume`
- `GET /Shows/NextUp`
- `GET /Items/Latest`、`GET /Users/{userId}/Items/Latest`（**必须返回扁平数组**）
- `GET /Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{format}`
- `POST /UserFavoriteItems/{itemId}`、`DELETE /UserFavoriteItems/{itemId}`（及 `/Users/{userId}/FavoriteItems/{itemId}`）
- `GET /Branding/Configuration`、`GET /Branding/Css`
- `GET /QuickConnect/Enabled`、`POST /QuickConnect/Initiate`、`GET /QuickConnect/Connect`
- `GET /Sessions`
- `GET /System/Endpoint`
- `DELETE /Videos/ActiveEncodings`（返回 `204`）
- `GET /Search/Hints`
- `GET /Items/{itemId}/Download`
- **智能合集（`BoxSet` Smart Collections）**：
  - `GET /UserViews`（及 `/Users/{userId}/Views`）在用户存在可播内容时返回虚拟 `CollectionFolder` 视图（`CollectionType: "boxsets"`，名称 `精选片单`，严格遵循用户媒体库可见性隔离）。
  - `GET /Items?ParentId=<boxsetsViewId>` / `GET /Items?IncludeItemTypes=BoxSet` 返回基于 `user_work_state`、`work_intents` 与片库状态生成的 4 组智能合集（`我的收藏`、`追更与想看已就绪`、`高分精选`、`最近入库`）；支持 `GET /Items/{boxsetId}` 与 `GET /Items?ParentId=<boxsetId>` 浏览和直接播放合集内条目。
- **多源版本切换（`MediaSources`）**：
  - `PlaybackInfo` 与条目详情返回同一 `Canonical Work` 下所有健康/降级片源（按 `health_state` 与 `priority DESC` 排序），并以 `[本地]` / `[云端]` / `[直播]` + 分辨率/HDR/编码命名，支持播放器通过 `?MediaSourceId=` 直接切换本地与云端片源。
- **直播频道（Live TV）**：
  - `GET /LiveTv/Info`、`GET /LiveTv/Channels`、`GET /LiveTv/Channels/{channelId}`、`GET /LiveTv/Programs`、`POST /LiveTv/Programs`、`GET /LiveTv/Programs/Recommended`（频道播放统一通过 `/Videos/{itemId}/stream` 走 Delivery Engine）。

### P2（兜底兼容）
- `POST /Users/{userId}/PlayingItems/{itemId}`、`POST /Users/{userId}/PlayingItems/{itemId}/Progress`、`DELETE /Users/{userId}/PlayingItems/{itemId}`
- `GET /Items/Filters`、`GET /Items/Filters2`
- `GET /Users/{userId}/Items/Root`、`GET /Items/Root`
- `GET /Items/{itemId}/Similar`
- `GET /System/Info`
- `/emby/*` 全路径别名
- 未知路径返回 `404`，并脱敏记录请求路径（不记录 token/cookie/api_key）。
