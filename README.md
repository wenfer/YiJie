# YiJie（亦界）

面向 NAS 与家庭影院的轻量级媒体管理与 Jellyfin 兼容流媒体服务端 —— 基于 Go 单二进制、SQLite 与内嵌 React 管理端构建，原生支持 `linux/amd64` 与 `linux/arm64` 多架构容器化部署。

---

## 核心特性

- **Jellyfin 12.4.0 协议兼容**
  - 原生兼容 Infuse、VidHub、Jellyfin 官方客户端、Swiftfin、Findroid、SenPlayer 等第三方播放器（支持可选 `/emby/*` 路径别名）。
  - 支持 UDP `7359` 局域网广播发现与 QuickConnect 授权码快速登录。
- **智能刮削与目录整理**
  - 内置强化版文件名解析引擎，自动清洗分辨率、编码、字幕组、剧集标识等混淆词提取规范片名与年份。
  - 支持 TMDB 多候选查询、放宽年份检索及豆瓣元数据回退，并支持目录监控、自动整理归档与重命名。
- **STRM 与网盘插件体系**
  - 容器镜像在 `/usr/local/share/yijie/` 预置了 `openlist-plugin`（OpenList 桥接）与 `pan115-plugin`（115 网盘扫码/凭证接入）二进制文件，可在 Web 管理端插件页面按需安装与启用，支持远程目录浏览、STRM 生成与直链播放。
  - 支持插件隔离运行，配合自定义 seccomp 配置可在 Linux 宿主机启用 5 层 OS 沙箱约束与出站代理校验。
- **直播源（IPTV / Live TV）管理**
  - 支持导入 M3U / M3U8 / TXT 格式直播源并自动拉取/同步电视频道列表，直接通过 Jellyfin Live TV 接口向客户端输出频道与播放流。
- **多用户与 RBAC 权限管理**
  - 支持自定义角色与精细化权限配置、按用户授权可访问媒体库、并发会话数量限制与账号有效期控制。
  - 管理端接口（`/api/v1/*`）与播放器端接口（Jellyfin 协议）采用严格 Token 隔离。
- **播放与硬件转码**
  - 支持源文件/网盘直连播放与自适应 HLS 转码，集成 FFmpeg / FFprobe 探测，支持 VAAPI / QSV / NVENC / RKMPP 等硬件加速后端（需映射 `/dev/dri` 或对应设备）。
- **现代化 Web 管理端**
  - 单二进制内嵌静态资源并预压缩，适配桌面端与移动端响应布局，支持系统深浅色模式自适应、交互式初始化向导与统一配置打包备份/恢复。

---

## 快速部署（Docker Compose）

仓库已通过 GitHub Actions 自动发布多架构镜像（支持 `linux/amd64` 与 `linux/arm64`）：

```text
ghcr.io/wenfer/yijie:latest
```

### 1. 创建 `docker-compose.yml`

可以直接复制仓库中的 [`deploy/docker-compose.yml`](deploy/docker-compose.yml)，或按以下示例创建：

```yaml
services:
  yijie:
    image: ghcr.io/wenfer/yijie:latest
    container_name: yijie
    restart: unless-stopped
    # 若需客户端通过 UDP 7359 局域网广播自动发现，建议改用 network_mode: host 并注释 ports
    # network_mode: host
    ports:
      - "8096:8096"
      - "7359:7359/udp"
    environment:
      - TZ=Asia/Shanghai
      - YIJIE_CONFIG_DIR=/config
      - YIJIE_DATA_DIR=/data
      - YIJIE_LISTEN=:8096
    volumes:
      - ./config:/config
      - ./data:/data
      - /path/to/media:/media
    # 在内核 >= 5.13 的 Linux NAS 宿主机上如需开启 strict 5 层插件沙箱，可挂载 deploy/seccomp-yijie-sandbox.json（若在 deploy/ 目录运行 compose 则为 ./seccomp-yijie-sandbox.json）：
    # security_opt:
    #   - seccomp:./deploy/seccomp-yijie-sandbox.json
    # 如需开启硬件转码加速（Intel/AMD VAAPI/QSV），取消下方设备映射注释：
    # devices:
    #   - /dev/dri:/dev/dri
```

### 2. 启动与更新

```bash
# 启动服务
docker compose up -d

# 查看运行日志
docker compose logs -f yijie

# 更新到最新镜像
docker compose pull && docker compose up -d
```

### 3. Docker Run 单行启动（可选）

```bash
docker run -d \
  --name yijie \
  --restart unless-stopped \
  -p 8096:8096 \
  -p 7359:7359/udp \
  -e TZ=Asia/Shanghai \
  -v $(pwd)/config:/config \
  -v $(pwd)/data:/data \
  -v /path/to/media:/media \
  ghcr.io/wenfer/yijie:latest
```

### 4. Rockchip（RK3588 / RK3568 等）硬件转码部署示例

容器镜像内置 `jellyfin-ffmpeg7`（含 `rkmpp` / `scale_rkrga` 支持），并将运行用户加入 `video`、`render` 组。由于不同主板/内核暴露的设备节点名称略有差异，建议先在宿主机检查存在哪些节点：

```bash
ls -d /dev/dri /dev/dma_heap /dev/mali0 /dev/rga /dev/mpp_service /dev/iep /dev/mpp-service /dev/vpu_service /dev/vpu-service /dev/hevc_service /dev/hevc-service /dev/rkvdec 2>/dev/null
```

然后仅将宿主机实际存在的设备加入 `devices`（部分内核版本若设备未自动创建在标准命名下，缺失节点会导致 Docker 启动报错）：

```yaml
services:
  yijie:
    image: ghcr.io/wenfer/yijie:latest
    container_name: yijie
    restart: unless-stopped
    privileged: true
    network_mode: host
    environment:
      - TZ=Asia/Shanghai
      - YIJIE_CONFIG_DIR=/config
      - YIJIE_DATA_DIR=/data
      - YIJIE_LISTEN=:8096
    volumes:
      - ./config:/config
      - ./data:/data
      - /path/to/media:/media
    devices:
      - "/dev/dri"
      - "/dev/dma_heap"
      - "/dev/mali0"
      - "/dev/rga"
      - "/dev/mpp_service"
      - "/dev/iep"
      - "/dev/mpp-service"
      - "/dev/vpu_service"
      - "/dev/vpu-service"
      - "/dev/hevc_service"
      - "/dev/hevc-service"
      - "/dev/rkvdec"
```

启动后进入 **Web 管理端 → 播放与硬件探测**，打开 **开启实验级硬解后端** 并选择 `rkmpp`（或 `auto`），再点击探测/硬解基准即可验证 RKMPP + RKRGA 管线。

---

## 初始化与客户端连接

1. **初始化管理端**：浏览器打开 `http://<宿主机IP>:8096`，按引导完成管理员账号创建、TMDB/豆瓣刮削器配置与媒体库添加。
2. **连接播放器客户端**：在 Infuse、VidHub、Jellyfin、Swiftfin 等客户端中将服务器地址填写为 `http://<宿主机IP>:8096`，使用已创建的账号密码（或 QuickConnect 授权码）登录即可。
3. **局域网发现**：使用桥接网络时，如需稳定的 UDP `7359` 局域网自动发现，建议在 `docker-compose.yml` 中启用 `network_mode: host`。

---

## 环境变量与命令行说明

### 环境变量

| 变量名 | 默认值（CLI / Docker） | 说明 |
| :--- | :--- | :--- |
| `YIJIE_CONFIG_DIR` | `./config` / `/config` | 配置文件、日志与运行配置持久化目录 |
| `YIJIE_DATA_DIR` | `./data` / `/data` | SQLite 数据库、缓存、缩略图与备份目录 |
| `YIJIE_LISTEN` | `:8096` / `:8096` | HTTP / WebSocket 监听地址 |
| `TZ` | `UTC` | 容器时区（推荐 `Asia/Shanghai`） |
| `PUID` / `PGID` | `1000` / `1000` | 默认以非特权 `yijie` (1000:1000) 用户运行；可按需调整 UID/GID（如需 root 显式设为 `0`） |

### CLI 子命令

| 命令 | 说明 |
| :--- | :--- |
| `yijie serve` | 启动 HTTP 服务（默认入口，支持 `--config-dir`、`--data-dir`、`--listen`） |
| `yijie probe` | 检测系统 FFmpeg / FFprobe 与硬件加速编解码能力 |
| `yijie contract-test` | 运行内置核心契约自检测试 |
| `yijie sandbox-exec --policy <file> -- <plugin>` | 插件隔离沙箱执行器 |
| `yijie version` | 输出版本、Commit、构建时间与兼容协议版本 |

---

## 本地源码构建

环境要求：Go `1.27+`、Node.js `24+`（服务主程序针对 Linux 构建，支持在 macOS / Linux 交叉编译）。

```bash
# 1. 构建 Web 管理端静态资源
npm ci --prefix web && npm run build --prefix web

# 2. 交叉编译 Linux 二进制与内置插件（产物位于 bin/）
make build

# 或同时构建 linux/amd64 与 linux/arm64：
make cross-build
```

---

## 相关文档

- [API 接入规范（Jellyfin 兼容 & 管理端 API）](docs/api-integration.md)
- [Jellyfin 协议兼容清单](docs/D01-jellyfin-protocol.md)
- [插件 SDK 开发指南](docs/plugin-sdk.md)
- [故障恢复与备份迁移指南](docs/recovery-guide.md)
- [第三方开源许可说明](docs/THIRD_PARTY_LICENSES.md)
