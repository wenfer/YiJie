# yijie 第三方依赖与许可清单（D33 / RK-04）

> 用途：供发布法务/合规评审（重点确认外部媒体工具 `RK-04` 分发边界）。

## 1. Go 后端依赖（`go 1.27.4`，静态链接至 `yijie` 主程序，均无 GPL 传染条款）

| 模块 | 版本（`go.mod`） | 许可证 | 用途 |
|---|---|---|---|
| `modernc.org/sqlite` | `v1.64.0` | BSD-3-Clause | 纯 Go 无 CGO SQLite 引擎 |
| `golang.org/x/crypto` | `v0.59.0` | BSD-3-Clause | 密码哈希、AES-GCM 密钥工具 |
| `golang.org/x/sys` | `v0.50.0` | BSD-3-Clause | Linux `Landlock` / `seccomp` / `prlimit` 系统调用 |
| `golang.org/x/net` / `text` / `image` | `v0.63.0` / `v0.44.0` / `v0.48.0` | BSD-3-Clause | HTTP/2 传输与图片缩放 |
| `google.golang.org/grpc` | `v1.85.0` | Apache-2.0 | 插件 UDS gRPC 通信 |
| `google.golang.org/protobuf` | `v1.36.12` | BSD-3-Clause | 契约序列化 |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause | ID 生成 |

## 2. Web 管理端依赖（打包嵌入静态资源）

| 包名 | 版本（`web/package.json`） | 许可证 |
|---|---|---|
| `react` / `react-dom` | `^19.3.1` | MIT |
| `vite` / `@vitejs/plugin-react`（构建期） | `^8.4.1` / `^6.3.0` | MIT |
| `typescript`（构建期） | `^7.0.2` | Apache-2.0 |

## 3. 外部媒体处理工具分发边界（RK-04）

| 组件 | 获取与调用方式 | 许可证与合规说明 |
|---|---|---|
| `ffmpeg` / `ffprobe` / `jellyfin-ffmpeg` | **独立外部进程执行（`exec.Command`），不静态/动态链接入 `yijie` 二进制** | `ffmpeg`（启用 `libx264`/non-free/GPL 编解码器时）适用 GPLv3 / LGPL。裸机二进制 `yijie` 不内嵌 `ffmpeg`；Docker 容器若内置 Debian `ffmpeg` 或 `jellyfin-ffmpeg`，须在发布镜像与文档中附带对应源码获取指引及 GPL/LGPL 声明，并经法务最终签认关闭 `RK-04`。 |
| `fonts-noto-cjk` | Docker 容器内置字体包 | SIL Open Font License 1.1（OFL-1.1），允许随容器镜像分发。 |
