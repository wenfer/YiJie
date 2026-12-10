# YiJie 硬件解码与转码指引

本文档面向部署和运维 YiJie 的管理员，说明各硬件平台的加速能力、系统与驱动依赖、Docker/裸机配置方法，以及在 Web 控制台启用和排查硬件解码的操作流程。

---

## 1. 支持的硬件平台与加速方式总览

| 硬件平台 | 加速后端 | 典型设备节点 | 转码模式说明 |
| :--- | :--- | :--- | :--- |
| Intel 核显 / 独显 | VAAPI / Intel QSV | `/dev/dri/renderD*` | 支持全硬件解编，按实测能力自动降级 |
| AMD 独立显卡 / APU | VAAPI | `/dev/dri/renderD*` | 支持全硬件解编；仅具解码引擎的老显卡自动走「VAAPI 硬解 + 缩放 + CPU 编码」混合模式 |
| NVIDIA 显卡 | NVIDIA NVENC | `/dev/nvidia0` 等 | CUDA/CUVID 硬件解码 + NVENC 硬件编码（不支持的解码格式自动软解后交由 NVENC 编码） |
| Rockchip（RK3588 / RK3568 等） | Rockchip MPP | `/dev/mpp_service`、`/dev/rga`、`/dev/dma_heap` 等 | RKMPP 解码/编码 + RKRGA 硬件缩放 |
| 海思 / 麒麟 ARM 平台 | OpenMAX IL | `/dev/hi_vdec` | 厂商 OMX 硬件解码 + CPU 编码混合模式 |
| 通用嵌入式 V4L2（实验性） | V4L2 M2M | `/dev/video10`–`/dev/video12` | 部分设备支持 `h264_v4l2m2m` 硬件编码 |

---

## 2. 通用环境与权限要求

### 2.1 操作系统
- 支持 **Linux（`amd64` / `arm64`）**，推荐使用内核 `>= 5.10` 的发行版，以获得完整的 DRM 渲染节点与 GPU 运行时支持。

### 2.2 FFmpeg 与 FFprobe
- **Docker 部署（推荐）**：官方镜像 `ghcr.io/wenfer/yijie:latest` 基于 Debian Trixie，已内置 `jellyfin-ffmpeg7`（启用了 VAAPI / QSV / NVENC / RKMPP 支持）及常用媒体驱动，挂载设备节点后即可开箱使用。
- **裸机部署**：
  - 需安装包含目标硬件加速支持的 `ffmpeg` 与 `ffprobe`（建议 `>= 4.4` 或 `jellyfin-ffmpeg7`，最低兼容 `4.1`）。
  - YiJie 默认从系统 `PATH` 查找 `ffmpeg`；如使用独立路径（例如 `/usr/lib/jellyfin-ffmpeg/ffmpeg`），可在 `<config_dir>/config.json` 中设置 `ffmpeg_path` 指定。

### 2.3 设备权限与用户组
- 运行 YiJie 进程的系统用户必须对目标硬件设备节点具备读写权限（Linux 下 `/dev/dri/renderD*` 通常归属于 `video` 与 `render` 组）。
- 官方容器默认以非特权用户（`PUID=1000`、`PGID=1000`）运行，并在启动时自动附加容器内的 `video` 与 `render` 组。
- 若宿主机的 `render` 或 `video` 组 GID 与容器内不同，请先在宿主机查询设备节点的实际组 ID：
  ```bash
  stat -c '%g' /dev/dri/renderD128
  ```
  然后在 `docker-compose.yml` 中通过 `group_add` 补充对应的 GID（也可显式设置 `PUID=0`、`PGID=0` 以 `root` 运行）。

---

## 3. 各平台驱动依赖与部署配置

### 3.1 Intel 核显 / 独显（VAAPI / Intel QSV）
- **内核与设备节点**：确认内核已加载 `i915`（或新代际核显/独显的 `xe`）驱动，且 `/dev/dri/renderD128` 存在。
- **裸机用户态驱动**：
  - 安装 `intel-media-va-driver-non-free`（提供 `iHD` 驱动，10 代酷睿及更新核显建议 `>= 20.x`）、`libva2`、`libva-drm2`。
  - 推荐同时安装 `vainfo`，以便探测阶段直接读取完整的编解码支持矩阵。
  - 若选择 **Intel QSV**，还需安装对应硬件代际的 Intel VPL / MediaSDK 运行时（例如 `onevpl-intel-gpu`、`libmfx-gen1.2` 或 `libmfx1`）。
  - **老旧系统源提示**：Debian 10 等较早发行版默认软件源中的 `intel-media-va-driver 18.x` / `i965-va-driver 2.3.x` 缺少较新核显的设备识别表，会导致 VAAPI 与 QSV 均无法初始化。此类宿主机建议升级驱动包，或改用自带新版驱动的 YiJie 官方 Docker 镜像。
- **Docker Compose 配置示例**：
  ```yaml
  services:
    yijie:
      image: ghcr.io/wenfer/yijie:latest
      devices:
        - /dev/dri:/dev/dri
      # 如宿主机 render/video 组 GID 与容器内不一致，按实际 stat 结果取消注释并填入：
      # group_add:
      #   - "109"
  ```

### 3.2 AMD 独立显卡 / APU（VAAPI）
- **支持范围**：涵盖 AMD 独立显卡及桌面/移动 Ryzen APU 核显（如 Vega / RDNA2 600M / RDNA3 700M / RDNA3.5 800M 系列；RDNA2 及以上核显原生支持 AV1 硬解，RDNA3 及以上支持 AV1 硬编）。
- **内核与设备节点**：确认内核已加载 `amdgpu`（部分早期型号为 `radeon`），且 `/dev/dri/renderD*` 存在。使用 Linux `>= 5.19` 内核时，控制台还可实时观测 VCN 解码/编码占用率、核心频率与功耗指标。
- **裸机用户态驱动**：安装 `mesa-va-drivers`、`libva2`、`libva-drm2`（推荐同时安装 `vainfo`）。注意部分发行版（如 Fedora / openSUSE）默认仓库中的 Mesa VA-API 驱动因版权策略移除了 H.264/HEVC 硬件加速，需额外安装 `mesa-va-drivers-freeworld` 或直接使用 YiJie 官方 Docker 镜像。
- **混合模式与 HDR 说明**：对于仅具备硬件解码与缩放能力、无硬件编码引擎的老旧 AMD 显卡，YiJie 会在实测后自动启用「VAAPI 硬件解码 + `scale_vaapi` 缩放 + CPU 编码」混合管线；若片源为 HDR10，会自动在 VCN 硬件解码后完成色调映射并回传 VAAPI 编码。
- **Docker Compose 配置**：与 Intel 相同，映射 `/dev/dri:/dev/dri`（及按需配置 `group_add`）即可。

### 3.3 NVIDIA 显卡（NVENC）
- **宿主机驱动**：安装与显卡匹配的 NVIDIA 官方闭源驱动，确认宿主机执行 `nvidia-smi` 可正常显示 GPU 信息。
- **裸机环境**：`ffmpeg` 须启用 CUDA、CUVID 与 NVENC 编译选项（官方容器内默认已支持）。
- **Docker Compose 配置**：宿主机需先安装 `nvidia-container-toolkit`，再在 `docker-compose.yml` 中分配 GPU 设备与能力：
  ```yaml
  services:
    yijie:
      image: ghcr.io/wenfer/yijie:latest
      environment:
        - NVIDIA_VISIBLE_DEVICES=all
        - NVIDIA_DRIVER_CAPABILITIES=compute,video,utility
      deploy:
        resources:
          reservations:
            devices:
              - driver: nvidia
                count: all
                capabilities: [gpu, video]
  ```

### 3.4 Rockchip 瑞芯微（RKMPP）
- **内核与 FFmpeg 依赖**：需使用包含 Rockchip MPP 与 RKRGA 驱动的 Linux BSP 内核；裸机 FFmpeg 须编译支持 `rkmpp` 与 `scale_rkrga`（官方 `arm64` 镜像已内置）。
- **节点检查**：不同主板与内核版本暴露的设备节点名称存在差异，部署前先在宿主机确认实际存在的节点：
  ```bash
  ls -d /dev/dri /dev/dma_heap /dev/mali0 /dev/rga /dev/mpp_service /dev/iep /dev/mpp-service /dev/vpu_service /dev/vpu-service /dev/hevc_service /dev/hevc-service /dev/rkvdec 2>/dev/null
  ```
- **Docker Compose 配置**：仅将上一步实际存在的节点写入 `devices`（映射不存在的节点会导致容器启动失败）：
  ```yaml
  services:
    yijie:
      image: ghcr.io/wenfer/yijie:latest
      privileged: true
      devices:
        - "/dev/dri"
        - "/dev/dma_heap"
        - "/dev/mali0"
        - "/dev/rga"
        - "/dev/mpp_service"
  ```

### 3.5 海思 / 麒麟 ARM 平台（OpenMAX IL）
- **适用环境**：面向原生暴露 `/dev/hi_vdec` 节点并提供厂商 OpenMAX IL 解码库（如 `libOMX.hisi.video.decoder.so`）与对应硬件解码器（`*_omx_dec`）的 ARM Linux 设备。
- **部署建议**：此类硬件依赖宿主机厂商专有用户态库与配套 FFmpeg，推荐采用**裸机二进制**方式直接运行，并确认运行用户对 `/dev/hi_vdec` 及相关媒体节点具有访问权限。
- **运行表现**：支持 H.264、HEVC（8-bit）、MPEG-2 等格式的硬件解码 + CPU 编码；遇到硬件不支持的规格（如 HEVC 10-bit）时自动回退原生软件解码。

### 3.6 V4L2 M2M（实验性）
- **适用环境**：部分暴露 `/dev/video10`–`/dev/video12` 内存到内存编解码节点的 ARM 开发板或机顶盒设备。
- **依赖要求**：FFmpeg 需启用 `h264_v4l2m2m` 编码器，运行用户需属于 `video` 组。

---

## 4. 在 Web 控制台启用与验证

1. 打开 YiJie Web 控制台，进入 **播放与诊断** 页面。
2. 在 **硬件解码** 卡片中开启 **开启硬件解码** 开关。
3. 在设备下拉框中选择期望使用的后端与 GPU/加速节点（多显卡或同时具备多个渲染节点的主机可按需切换具体设备）。
4. 等待即时探测完成，页面将显示该设备对 `H.264`、`HEVC`、`HEVC 10-bit`、`MPEG-2`、`VC-1`、`VP8`、`VP9`、`AV1` 八种主流格式的解码与编码能力矩阵，确认后点击 **保存** 生效。此后每次打开该页面都会直接保留并展示已验证的能力表格。
5. 若关闭 **开启硬件解码**，系统所有转码任务将统一使用纯软件处理。

### 命令行与运行时验证
- **命令行自检**：在宿主机或容器内执行以下指令查看设备探测摘要：
  ```bash
  yijie probe
  # Docker 环境：
  docker exec yijie yijie probe
  ```
- **查看实际播放链路**：触发一次转码播放后，回到 **播放与诊断 → 播放链路** 列表，可核对最近转码会话实际使用的**设备**与**编码**转换结果（未走转码的直接串流不记录在此列表中）。

---

## 5. 常见问题排查

- **提示「未检测到可用硬件解码设备」**
  - 检查宿主机是否存在对应节点（如 `/dev/dri/renderD128`、`/dev/nvidia0`、`/dev/mpp_service`）。
  - 检查 Docker Compose 是否已映射对应 `devices`。
  - 检查运行用户权限与 `video` / `render` 组 GID 是否匹配。
- **Intel 平台提示 VAAPI / QSV 驱动初始化失败**
  - 多见于宿主机未映射驱动或驱动版本过老（如 `intel-media-va-driver 18.x` / `i965-va-driver 2.3.x` 无法识别 10 代及更新核显）。请升级 `intel-media-va-driver-non-free` 至 `20.x+`，或使用内置新版驱动的官方 Docker 镜像。
- **Intel QSV 提示 `MFX_ERR_DEVICE_FAILED (-17)`**
  - 说明系统缺少适配当前核显的 `onevpl-intel-gpu` / `libmfx-gen` 运行时。可安装对应运行时包，或在 **硬件解码** 设备列表中改选同一张显卡的 **VAAPI** 节点。
- **能力表格仅勾选了「解码」而未勾选「编码」**
  - 表示当前显卡或驱动仅支持硬件解码（无可用的硬件编码器）。属正常硬件特性，YiJie 会自动启用「硬解 + CPU 编码」混合管线，仍可明显降低高码率视频解码时的 CPU 占用。
- **特定视频（如 HEVC 10-bit）仍走软件解码**
  - 若设备能力表中对应格式的「解码」列未勾选，说明该显卡/驱动不支持该编码或位深的硬件解码；YiJie 会在运行时自动回退为软件解码以保障正常播放，不会出现花屏或报错中断。
