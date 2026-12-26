# yijie

面向个人与家庭混合存储影音场景的**单二进制、零信任沙箱化「声明式媒体内核（Declarative Media Kernel）」** —— 基于 Go 单二进制、SQLite 与内嵌 React 双面应用构建，原生支持 `linux/amd64` 与 `linux/arm64` 多架构容器化部署。

---

## 核心特性

- **作品中心与声明式自动入库闭环**
  - 以标准作品身份（`Canonical Work`）解耦逻辑作品与底层存储位置，跨本地硬盘与云端网盘自动合并多版本片源，观看进度、收藏与追更意图独立沉淀。
  - 支持从发现、想看/追更（`Intent`）到策略化选优入库、零误差绑定挂载的完整生命周期调谐。
- **Jellyfin 12.4.0 协议兼容**
  - 原生兼容 Infuse、VidHub、Jellyfin 官方客户端、Swiftfin、Findroid、SenPlayer 等第三方播放器（支持可选 `/emby/*` 历史路径别名）。
  - 支持 UDP `7359` 局域网广播发现与 QuickConnect 授权码快速登录。
- **智能刮削与本地整理**
  - 内置文件名解析引擎，自动清洗分辨率、编码、字幕组、剧集标识等混淆词提取规范片名与年份；支持 TMDB / 豆瓣元数据刮削与本地目录监控、可逆硬链/移动整理。
- **`yijie.plugin.v2` 四槽沙箱插件体系**
  - 通过 Catalog / Storage / Resolver / Transfer 四槽正交契约对接外部片单源、网盘存储（如维护于独立仓库 [wenfer/YiJie-plugins](https://github.com/wenfer/YiJie-plugins) 的 115 / OpenList 插件）、资源解析与入库执行。
  - 云端片源以虚拟存储源原生同步入库并支持直链 302 / 服务端中转；插件运行于独立进程与 Linux 5 层 OS 沙箱及 UDS 出站白名单代理之中。
- **直播源（Live TV）与统一交付引擎**
  - 支持导入 M3U / M3U8 / TXT 直播源并在内置 Web 影院（`/tv`）与 Jellyfin Live TV 接口中统一播放；本地直放、网盘 302/中转（含 403 自动降级）、直播转流与自适应硬件转码统一收敛于 Delivery Engine，支持 VAAPI / QSV / NVENC / RKMPP 硬件加速，`delivery_traces` 保留最新 5 条全链路取流诊断记录。
- **多用户权限与双面 Web 体验**
  - 支持 1–5 人家庭轻量多用户、按用户分配可见媒体库及精细化权限隔离，管理端接口（`/api/v1/*`）与播放器端接口严格 Token 隔离；单二进制内嵌预压缩 Web 应用，默认进入前台「观影面（Cinema）」（`片库 / 发现 / 收藏 / 电视直播`，支持影院深色 / 日间画廊浅色双主题与 `4K / 1080p / 720p / 480p` 画质阶梯），管理员可从右上角账户菜单一键切换至运维「控制台（Console，`/admin/*`）」。

---

## 快速部署（Docker Compose）

仓库通过 GitHub Actions 发布多架构镜像（支持 `linux/amd64` 与 `linux/arm64`），镜像标签规则如下：

- **只有推送 `vYY.WW.N` 格式的正式版本标签（如 `v26.52.3`）才会触发打包发布镜像**，`main` 分支日常 push 不打包镜像、也不更新 `latest`；不符合 `vYY.WW.N` 格式的 tag 会被工作流直接拒绝；打包前强制运行 `quality-gate`（`go vet`、核心并发包 `go test -race`、全量功能测试、`contract-test` 与交叉编译），测试不过绝不发布镜像；
- 每次发布都会生成纯版本标签 `YY.WW.N`（及单架构标签 `YY.WW.N-amd64` / `YY.WW.N-arm64`）与同名 `vYY.WW.N` 标签，并同步更新 `:latest` 与 `:latest-<arch>`；
- 默认 compose 直接跟随 `latest`，日常更新一条命令 `docker compose pull && docker compose up -d` 即可；如需固定版本，可通过 `.env` 中的 `YIJIE_TAG` 指定。

### 1. 创建 `docker-compose.yml`（可选 `.env`）

可以直接复制仓库中的 [`deploy/docker-compose.yml`](deploy/docker-compose.yml)。默认使用 `latest` 无需额外配置；如需锁定固定版本，在 compose 同级创建 `.env`：

```dotenv
# .env（可选）：不建此文件默认使用 latest；指定后锁定为该版本标签
YIJIE_TAG=26.50.7
```

`docker-compose.yml` 中的镜像行配置为（未设置 `YIJIE_TAG` 时默认使用 `latest`）：

```yaml
services:
  yijie:
    image: ghcr.io/wenfer/yijie:${YIJIE_TAG:-latest}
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

# 更新到最新镜像（跟随 latest 时直接 pull；固定版本则先改 .env 中 YIJIE_TAG 再执行）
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
    image: ghcr.io/wenfer/yijie:${YIJIE_TAG:-latest}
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

启动后进入 **Web 控制台 → 播放与诊断**，在「硬件解码」区域打开 **开启硬件解码**，选择 Rockchip MPP 设备并点击 **保存**，即可查看编解码能力表并启用 RKMPP + RKRGA 管线。更多硬件平台的驱动依赖与配置说明见 [硬件解码与转码指引](docs/hardware-decode-guide.md)。

---

## 初始化与客户端连接

1. **初始化与访问**：浏览器打开 `http://<宿主机IP>:8096`，按引导完成管理员账号创建、TMDB/豆瓣刮削器配置与媒体库添加。初始化完成后 `/` 默认直接进入前台观影面（Cinema）；管理员可通过右上角账户菜单中的「进入控制台」切换至后台运维界面（`/admin/*`）。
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

环境要求：Go `1.27+`、Node.js `24+`（生产目标为 Linux，支持在 macOS / Linux 原生编译与交叉编译）。

```bash
# 1. 构建 Web 前后台静态资源
npm ci --prefix web && npm run build --prefix web

# 2. 交叉编译 Linux 主程序与参考示例插件（产物位于 bin/）
make build

# 或同时构建 linux/amd64 与 linux/arm64：
make cross-build
```

---

## 相关文档

- [产品宪法](docs/CONSTITUTION.md)
- [内核架构说明](docs/KERNEL_ARCHITECTURE.md)
- [`yijie.plugin.v2` 插件开发指南](docs/plugin-v2-sdk.md)
- [Jellyfin 12.4.0 协议兼容基线](docs/jellyfin-protocol.md)
- [备份、升级保护与恢复指南](docs/recovery-guide.md)
- [硬件解码与转码指引](docs/hardware-decode-guide.md)
- [第三方依赖与开源许可说明](docs/THIRD_PARTY_LICENSES.md)
