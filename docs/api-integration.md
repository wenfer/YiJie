# YiJie API 接入文档

本文档基于当前服务端代码实现整理，涵盖 **Jellyfin 12.4.0 兼容客户端协议** 与 **YiJie Web/管理端 API（`/api/v1/*`）** 的接入规范、认证方式、核心接口及请求示例。

- **默认服务端口**：`8096`（HTTP + WebSocket）
- **局域网发现端口**：`7359/udp`（广播自动发现）
- **对客户端报告的 Jellyfin 协议版本**：`12.4.0`（完整协议清单另见 [D01-jellyfin-protocol.md](file:///home/qiuyuan/vscode/新建文件夹/docs/D01-jellyfin-protocol.md)）
- **ID 与时间格式**：
  - 媒体 / 库 / 用户 ID：32 位无横线小写十六进制 GUID
  - 时长与播放进度：`ticks`（1 秒 = `10,000,000` ticks）
  - 时间戳：ISO 8601 UTC 字符串

---

## 1. 两套接口与认证隔离规则

服务端同时暴露面向播放器客户端的 **Jellyfin 兼容接口** 与面向管理员的 **管理端接口**，两类 Token 严格隔离：

| 体系 | 路由前缀 | 命名风格 | 认证方式 | Token 类型要求 |
| :--- | :--- | :--- | :--- | :--- |
| Jellyfin 兼容客户端 | `/`（含可选 `/emby/*` 别名） | `PascalCase` | `Authorization: MediaBrowser ... Token="..."` / `Authorization: Bearer ...` / `X-Emby-Token` / `?ApiKey=` | `jellyfin` 登录签发的 Token |
| Web / 管理端 | `/api/v1/*` | `snake_case` | Cookie `yijie_admin_token` 或 `Authorization: Bearer <token>` | 仅限管理员且 Token 类型必须为 `admin` |

> [!IMPORTANT]
> 使用 Jellyfin 登录接口取得的 Token 访问 `/api/v1/*` 会返回 `401 Unauthorized`；非管理员账号访问 `/api/v1/*` 会返回 `403 Forbidden`。

### 1.1 客户端 Token 提取优先级与客户端标识

Jellyfin 客户端接口按以下顺序提取 Token：
1. Header `Authorization`（或兜底 `X-Emby-Authorization`）中的 `Token="..."`，或 `Bearer <token>`
2. Query 参数 `?ApiKey=<token>`
3. Header `X-Emby-Token`
4. Query 参数 `?api_key=<token>` 或 `?X-Emby-Token=<token>`

客户端设备信息同样优先从 `Authorization`（或 `X-Emby-Authorization`）解析：
```http
Authorization: MediaBrowser Client="MyPlayer", Device="AppleTV", DeviceId="dev-001", Version="1.0.0", Token="<AccessToken>"
```

---

## 2. 客户端接入流程（Jellyfin 兼容协议）

### 2.1 服务发现与健康探测（无需鉴权）

| 方法与路径 | 说明 | 响应 |
| :--- | :--- | :--- |
| `GET /System/Info/Public` | 获取服务端公开信息 | `{ "Id", "ServerName", "Version": "12.4.0", "ProductName": "YiJie", "LocalAddress", "StartupWizardCompleted" }` |
| `GET /System/Ping` / `POST /System/Ping` | 心跳检查 | `"YiJie"` |
| `GET /Users/Public` | 获取可见用户列表 | `UserDto[]`（含 `Policy`） |
| `GET /QuickConnect/Enabled` | QuickConnect 支持状态 | `false` |

### 2.2 用户登录与权限字段

- **登录**：`POST /Users/AuthenticateByName`
- **请求体**：
  ```json
  {
    "Username": "alice",
    "Pw": "your-password"
  }
  ```
- **响应**：
  - 成功 `200 OK`：返回 `AuthResult`，包含 `AccessToken`、`ServerId`、`SessionInfo` 和 `User`。
  - 密码错误 / 禁用 / 锁定：`401 Unauthorized`（空响应体）。

`User.Policy` 中与播放、下载及删除相关的关键权限字段：

| 字段 | 含义 | 说明 |
| :--- | :--- | :--- |
| `IsAdministrator` | 是否管理员 | `role == "admin"` 时为 `true` |
| `EnableMediaPlayback` | 允许播放 | 默认 `true` |
| `EnableVideoPlaybackTranscoding` / `EnableAudioPlaybackTranscoding` / `EnablePlaybackRemuxing` | 转码/封装权限 | 受系统设置 `enable_transcoding` 控制 |
| `EnableContentDownloading` | 允许下载原文件 | 默认 `true` |
| `EnableContentDeletion` | 允许删除媒体及目录 | 管理员恒为 `true`；普通用户取自 `can_delete` 配置 |
| `EnableContentDeletionFromFolders` | 允许删除的目录白名单 | 数组（当前返回 `[]`） |

登录成功后，可通过 `GET /Users/Me` 或 `GET /Users/{userId}` 获取当前用户信息（仅管理员或本人可查询对应 `{userId}`，越权返回 `403`）。

---

## 3. 媒体浏览、检索与海报

所有媒体条目响应为 `BaseItemDto`，其中 `CanDelete` 根据当前请求用户的 `AllowsDelete()` 权限动态下发，`CanDownload` 在非目录条目时为 `true`。

### 3.1 媒体库与条目查询

| 接口 | 说明 | 常用 Query 参数 |
| :--- | :--- | :--- |
| `GET /UserViews` / `GET /Users/{userId}/Views` | 获取顶级媒体库列表 | - |
| `GET /Items` / `GET /Users/{userId}/Items` | 分页/筛选条目列表（返回 `QueryResult`） | `ParentId`, `Recursive`, `IncludeItemTypes` (`Movie,Series,Episode,Video`), `SearchTerm`, `Genres`, `Years`, `PersonIds`, `Filters`, `SortBy`, `SortOrder` (`ASC`/`DESC`), `StartIndex`, `Limit`（上限 500） |
| `GET /Items/{itemId}` / `GET /Users/{userId}/Items/{itemId}` | 获取单条目详情（含 `People`、`MediaSources`） | - |
| `GET /Shows/{seriesId}/Seasons` | 获取剧集下全部季 | - |
| `GET /Shows/{seriesId}/Episodes` | 获取剧集下全部单集 | `SeasonId`, `Season` |
| `GET /UserItems/Resume` / `GET /Users/{userId}/Items/Resume` | 继续观看列表 | `Limit` |
| `GET /Items/Latest` / `GET /Users/{userId}/Items/Latest` | 最近添加列表（**扁平 `BaseItemDto[]` 数组**） | `ParentId`, `IncludeItemTypes`, `Limit` |
| `GET /Shows/NextUp` | 剧集下一集推荐 | `SeriesId`, `Limit` |
| `GET /Persons` | 演职员列表 | `StartIndex`, `Limit`, `SearchTerm` |
| `GET /Search/Hints` | 快速搜索建议 | `SearchTerm`, `IncludeItemTypes`, `Limit` |

> [!NOTE]
> 查询参数中的多值分隔同时支持英文逗号 `,` 与竖线 `|`。

### 3.2 图片与预览缩略图

| 接口 | 鉴权 | 说明 |
| :--- | :--- | :--- |
| `GET /Items/{itemId}/Images/{imageType}`（及 `/{imageIndex}`、`HEAD`） | 无需鉴权 | `imageType` 支持 `Primary`、`Backdrop`、`Thumb`；支持 `maxWidth` / `maxHeight` 等比缩放（单边上限 `4096`） |
| `GET /Items/{itemId}/Thumbnails` | 需要鉴权 | 列出预览图/章节缩略图 |
| `GET /Items/{itemId}/Thumbnails/{index}` | 需要鉴权 | 获取单张缩略图 |

---

## 4. 播放、转码与网络自适应（ABR）

### 4.1 PlaybackInfo 协商（`GET` / `POST /Items/{itemId}/PlaybackInfo`）

客户端在起播前应先调用 `PlaybackInfo` 获取直链或 HLS 转码地址，同时获取本次播放唯一 `PlaySessionId`。

**支持传入的请求体字段 / Query 参数**：

| 参数 | 类型 | 说明 |
| :--- | :--- | :--- |
| `MediaSourceId` | string | 指定媒体源 ID（省略时默认第一个） |
| `MaxStreamingBitrate` | int64 | 客户端最大允许码率（bps，也可以从 `DeviceProfile.MaxStreamingBitrate` 读取）；传负数返回 `400` (`ErrorCode: "NoCompatibleStream"`) |
| `MaxWidth` / `MaxHeight` | int | 客户端最大允许分辨率宽高（超过原片则触发转码缩放） |
| `EnableDirectPlay` / `EnableDirectStream` | bool | 是否允许直连播放 |
| `EnableTranscoding` | bool | 是否允许转码 |
| `EnableAdaptiveBitrate` / `?Adaptive=true` / `?TranscodeMode=abr` | bool/string | 请求自适应多码率转码（开启服务端 `enable_adaptive_transcoding` 时，返回 `master.m3u8` 主播放列表） |
| `NetworkBandwidthBps` / `EstimatedBandwidthBps` / `?Bandwidth=` | int64 | 客户端上报的当前实测下行带宽（bps） |
| `SubtitleStreamIndex` / `SubtitleMethod` | int/string | `SubtitleMethod=Encode` 且 `SubtitleStreamIndex>=0` 时触发字幕硬烧录 |
| `StartTimeTicks` | int64 | 起播偏移（ticks） |
| `SegmentContainer` | string | 转码分片格式：`ts` 或 `fmp4`（兼容 `mp4`/`m4s`） |

**其它网络测速传递方式**：
- HTTP Header `X-Network-Speed-Bps`（bps 整数）
- HTTP Header `Downlink`（Mbps 浮点，标准 Network Information API 格式）
- HTTP Header `Save-Data: on`（将带宽估算降为 `1,200,000` bps）

> [!TIP]
> 服务端在收到显式网速后会自动按 **80% 安全系数**（下限 `200,000` bps）计算安全码率预算并缓存至 `(DeviceID, RemoteIP)` 维度（用于后续直链/分片自适应）。客户端若未上报网速，服务端亦可根据历史请求分片下载速度估算带宽。

### 4.2 主动测速与流媒体播放地址

| 接口 | 说明 |
| :--- | :--- |
| `GET /Videos/SpeedTest?bytes=524288` | 客户端下行测速接口，返回确定性字节流（支持 `bytes` 范围 `65536` ~ `4194304`，默认 512KB；禁用缓存） |
| `GET /Videos/{itemId}/stream`（及 `/Videos/{itemId}/{streamFile}`、`HEAD`） | 原片直连流（支持 HTTP `Range` 请求返回 `206 Partial Content`；`http_strm`/`virtual_strm` 自动解析网盘直链） |
| `GET /Videos/{itemId}/master.m3u8` | 自适应 HLS 多清晰度主列表（`#EXT-X-STREAM-INF`），并会根据当前网速将最合适档位排在首位实现无卡顿起播 |
| `GET /Videos/{itemId}/main.m3u8` / `live.m3u8` | 单档位 HLS 转码播放列表（支持按 `MaxStreamingBitrate` / `MaxWidth` / `MaxHeight` / 实测网速动态缩放） |
| `GET /Videos/{itemId}/hls/{transcodeId}/{file}` | 获取 HLS 转码输出分片或子播放列表 |
| `GET /Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/{streamFile}` | 获取字幕流（外挂或内封提取，支持 WebVTT/SRT 等） |
| `GET /Items/{itemId}/Download` | 下载媒体原文件 |

**自定义测速 + 自适应播放示例（cURL）**：
```bash
# 1. 下载 1MB 测速包计算实际下行 bps（假设测得 6 Mbps = 6000000）
curl -H "X-Emby-Token: $TOKEN" -o /dev/null -w "%{speed_download}\n" \
  "http://localhost:8096/Videos/SpeedTest?bytes=1048576"

# 2. 请求自适应 PlaybackInfo（开启 ABR 并上报网速）
curl -X POST "http://localhost:8096/Items/${ITEM_ID}/PlaybackInfo" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "EnableAdaptiveBitrate": true,
    "NetworkBandwidthBps": 6000000,
    "MaxWidth": 1920,
    "MaxHeight": 1080
  }'
```

### 4.3 播放进度上报与转码清理

| 接口 | 说明 | 关键字段 |
| :--- | :--- | :--- |
| `POST /Sessions/Playing` | 上报开始播放 | `{ ItemId, MediaSourceId, PlaySessionId, PositionTicks, PlayMethod, IsPaused }` |
| `POST /Sessions/Playing/Progress` | 周期性上报进度（10~15s） | `{ ItemId, MediaSourceId, PlaySessionId, PositionTicks, IsPaused }` |
| `POST /Sessions/Playing/Stopped` | 停止播放（超阈值自动标记已播） | `{ ItemId, MediaSourceId, PlaySessionId, PositionTicks }` |
| `POST /Sessions/Playing/Ping` | 会话保活（返回 `204`） | `PlaySessionId`（Body 或 Query） |
| `DELETE /Videos/ActiveEncodings` | 按 `PlaySessionId` 或 `DeviceId` 停止活跃转码 | Query: `PlaySessionId`, `DeviceId` |
| `POST` / `DELETE /UserPlayedItems/{itemId}` | 标记已播 / 未播 | 同 `/Users/{userId}/PlayedItems/{itemId}` |
| `POST` / `DELETE /UserFavoriteItems/{itemId}` | 标记收藏 / 取消收藏 | 同 `/Users/{userId}/FavoriteItems/{itemId}` |

---

## 5. 客户端删除媒体与所在文件夹（Jellyfin 接口）

### 5.1 权限前置检查

- 普通用户需管理员在管理端开启 `can_delete` 权限（管理员始终具备删除权限）。
- 客户端可通过 `User.Policy.EnableContentDeletion` 与 `BaseItemDto.CanDelete` 判断是否展示删除入口。
- 无权限用户调用任何删除接口将收到 **`403 Forbidden`**。

### 5.2 删除接口定义

| 方法与路径 | 说明 | Query 参数 | 响应码 |
| :--- | :--- | :--- | :--- |
| `DELETE /Items/{itemId}` | 删除指定媒体条目（支持电影、视频、单集、季、整部剧集） | `deleteFiles`（默认 `true`）<br>`deleteFolder`（默认 `true`） | `204` 成功<br>`403` 无删除权限<br>`404` 条目不存在 |
| `DELETE /Users/{userId}/Items/{itemId}` | 同上（带用户上下文，需本人或管理员） | 同上 | 同上 |
| `DELETE /Items?Ids={id1},{id2}` | 批量删除多个条目（逗号或竖线分隔） | `Ids`（必填）及 `deleteFiles`、`deleteFolder` | `204` 成功<br>`400` 缺少 `Ids`<br>`403` 无删除权限 |

### 5.3 安全删除行为说明

执行删除时，服务端按以下逻辑保障存储安全：
1. **释放句柄**：优先调用 `StopByItemID` 终止该媒体相关的活跃转码任务。
2. **专用目录整删**：若 `deleteFolder=true`，且媒体所在的目录不是媒体库根目录、不是监控目录、不触发符号链接越界、且目录内**不包含其他有效媒体条目（`media_sources`）**，则整目录移除（含附带海报、`nfo`、外挂字幕等）。
3. **共享目录/根目录保护**：若媒体直接位于媒体库根目录，或与其它影片共享同一目录（或某季目录中尚存其他单集），**不会删除目录**，仅精确删除目标媒体文件、同主文件名附属文件及外挂字幕。
4. **剧集/季联动清理**：删除某分集后若对应的季或剧集在数据库中已无任何子集记录，会自动清理空的季与剧集父节点，并向 WebSocket 客户端推送 `LibraryChanged`（填充 `ItemsRemoved` 与 `FoldersRemovedFrom`）。

**示例**：
```bash
# 删除电影及所在独立文件夹
curl -X DELETE "http://localhost:8096/Items/${ITEM_ID}" \
  -H "X-Emby-Token: $TOKEN"

# 仅删除媒体条目与文件，保留文件夹
curl -X DELETE "http://localhost:8096/Items/${ITEM_ID}?deleteFolder=false" \
  -H "X-Emby-Token: $TOKEN"
```

---

## 6. WebSocket 实时通知

- **连接路径**：`GET /socket`（或 `/emby/socket`、`/embywebsocket`），标准 HTTP `101 Switching Protocols` 升级。
- **鉴权**：支持与 Jellyfin 接口相同的 Header 或 `?ApiKey=<token>` 鉴权，并支持 `?deviceId=<id>`。
- **服务端推送消息（JSON `MessageType`）**：
  - `LibraryChanged`：库新增或删除变更（包含 `FoldersAddedTo`、`FoldersRemovedFrom`、`ItemsAdded`、`ItemsRemoved`、`CollectionFolders`）
  - `UserDataChanged`：播放进度、已播、收藏变更
  - `Sessions`：会话播放状态更新
  - `ForceKeepAlive` / `KeepAlive`：服务端心跳保活

---

## 7. 管理端 API（`/api/v1/*`）

> 除 `/api/v1/setup/*` 初始化引导接口与 `POST /api/v1/auth/login` 外，所有 `/api/v1/*` 接口均需携带管理员 `admin` Token（`yijie_admin_token` Cookie 或 `Authorization: Bearer <token>`）。

### 7.1 认证与初始化

| 方法与路径 | 说明 | 请求体 / 返回 |
| :--- | :--- | :--- |
| `GET /api/v1/setup/status` | 查询初始化向导是否完成 | `{ "setup_completed": bool, ... }` |
| `POST /api/v1/setup/complete` | 首次初始化设置管理员与初始媒体库（完成后自动锁定） | `{ "language", "username", "password", "library_name", "library_type", "media_path" }` |
| `POST /api/v1/auth/login` | 管理员登录（非管理员返回 `403`） | Req: `{ "username", "password" }`<br>Resp: `{ "token", "user" }`（同时写入 `yijie_admin_token` Cookie） |
| `POST /api/v1/auth/logout` | 退出并吊销当前 Token | `{ "ok": true }` |
| `GET /api/v1/auth/me` | 获取当前管理员账号信息 | `auth.User` |

### 7.2 媒体库与媒体条目管理

| 方法与路径 | 说明 | 参数 / 响应 |
| :--- | :--- | :--- |
| `GET /api/v1/libraries` / `POST /api/v1/libraries` / `DELETE /api/v1/libraries/{id}` | 查询 / 创建 / 删除媒体库 | - |
| `POST /api/v1/libraries/{id}/scan` | 扫描媒体库（增量） | - |
| `POST /api/v1/libraries/{id}/cleanup-missing` | 清理已标记缺失（`missing=1`）的记录 | - |
| `GET /api/v1/items` / `GET /api/v1/items/{id}` | 分页查看媒体条目与源文件/字幕详情 | - |
| `PATCH /api/v1/items/{id}` | 手工编辑元数据（标题、年份、季/集、简介及锁定字段） | - |
| `POST /api/v1/items/{id}/scrape` | 触发重新刮削或绑定指定 TMDB/豆瓣 ID | - |
| `DELETE /api/v1/items/{id}` | 删除媒体条目、文件及所在文件夹 | Query：`delete_files`（默认 `true`）、`delete_folder`（默认 `true`）<br>Resp：`{ library_id, deleted_item_ids, deleted_files, deleted_folders, skipped_reasons }` |
| `GET /POST /api/v1/items/{id}/thumbnails` | 查看 / 生成预览图与章节缩略图 | `POST` Body: `{ "kind": "preview"\|"chapter", "interval_sec": 10 }` |

### 7.3 用户与删除权限管理

| 方法与路径 | 说明 | 请求体 |
| :--- | :--- | :--- |
| `GET /api/v1/users` | 获取全部用户列表（含 `can_delete` 字段） | - |
| `POST /api/v1/users` | 新建用户（普通用户可通过 `can_delete` 授权删除） | `{ "username": "...", "password": "...", "role": "user"\|"admin", "can_delete": false }` |
| `POST /api/v1/users/{id}/delete-permission` | 单独调整用户客户端删除媒体及文件夹权限 | `{ "can_delete": true\|false }` |
| `POST /api/v1/users/{id}/disable` | 启用或禁用用户 | `{ "disabled": true\|false }` |
| `DELETE /api/v1/users/{id}` | 删除用户 | - |
| `GET /api/v1/devices` / `POST /api/v1/devices/{tokenId}/revoke` | 查看已连接客户端设备 / 吊销会话 Token | - |

### 7.4 系统配置、转码与运维接口索引

- **系统设置与转码**：`GET / PUT /api/v1/system/settings`（包含 `enable_transcoding`、`enable_adaptive_transcoding`、`transcode_backend`、`transcode_format` 等）
- **转码会话监控**：`GET /api/v1/transcode/sessions`、`POST /api/v1/transcode/sessions/{id}/stop`
- **硬件探测与基准测试**：`GET / POST /api/v1/system/probe`、`POST /api/v1/system/transcode/benchmark`
- **监控目录与自动整理**：`GET / POST / DELETE /api/v1/watch-dirs`、`POST /api/v1/watch-dirs/poll`、`GET /api/v1/organize/tasks`（及 `confirm`、`execute`、`rollback`）
- **STRM 与插件体系**：`GET / POST / DELETE /api/v1/strm/tasks`、`POST /api/v1/strm/tasks/{id}/run`、`/api/v1/plugins/*`（安装、升级、启停、配置、二维码鉴权、L2 离线/搜索）
- **观测与灾备**：`GET /api/v1/dashboard`、`GET /api/v1/metrics`（与 `/metrics` Prometheus 文本）、`GET /api/v1/system/tasks`、`GET /api/v1/system/logs`、`GET/POST /api/v1/system/backup*`、`/api/v1/system/unified-backup/*`、`/api/v1/system/config-bundle/*`
