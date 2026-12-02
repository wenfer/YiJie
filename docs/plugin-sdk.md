# yijie 插件开发与 SDK 指南

> 运行平台：仅限 Linux（`amd64` / `arm64`，DEC-20）｜契约版本：`1.0`（L1 基线）/ `1.1`（L1+L2）/ `1.2`（OS 沙箱感知）｜通信机制：独立进程 + gRPC（Unix Domain Socket）｜定义文件：[plugin.proto](file:///home/qiuyuan/vscode/新建文件夹/proto/yijie/plugin/v1/plugin.proto)

## 0. 协议传输与编解码说明

- `proto/yijie/plugin/v1/plugin.proto` 定义了完整的 L1（`StoragePlugin`）与 L2（`ExtendedPlugin`）接口、字段名与数据结构契约。
- **运行时编码**：为避免跨环境构建依赖 `protoc` 代码生成工具链，当前 Go SDK（`sdk/plugin`）及主服务通过标准 HTTP/2 gRPC 通道结合官方 **gRPC JSON Codec**（`Content-Type: application/grpc+json`，`grpc.CallContentSubtype("json")`）序列化消息；JSON 字段名与 `.proto` 定义严格一一对应（`snake_case`）。
- 若使用非 Go 语言（如 Python/Rust/Node）自研独立插件，可直接使用对应语言 gRPC 库并注册 `json` codec 对接 `yijie.plugin.v1.StoragePlugin`（L1）与 `yijie.plugin.v1.ExtendedPlugin`（L2）服务名；后续引入标准 protobuf wire 编码时将通过 `manifest.contract_version` 升级兼容表处理。

## 1. 契约版本兼容规则（FR-33 / FR-38）

| 插件契约版本 | 核心支持情况 | 说明 |
|---|---|---|
| `1.0` | 支持 | L1 基础契约，含 `Handshake`、`Health`、`ListDir`、`GetPlayURL` |
| `1.1` | 支持 | L1+L2 兼容扩展，在 L1 基础上支持可选 `ExtendedPlugin` L2 接口与能力发现 |
| `1.2` | 支持 | OS 沙箱感知契约（支持 `manifest.sandbox` 声明与 `plugin.HTTPClient()` UDS 出站代理） |
| `0.9` 及以下 / 未支持版本 | 拒绝加载 | 安装与安装/启动阶段直接拒绝并提示版本不兼容 |

## 2. 快速构建与运行示例插件

- L1 基础示例插件：[cmd/example-plugin/main.go](file:///home/qiuyuan/vscode/新建文件夹/cmd/example-plugin/main.go)
- L1+L2 扩展示例插件（独立包）：[cmd/example-l2-plugin/main.go](file:///home/qiuyuan/vscode/新建文件夹/cmd/example-l2-plugin/main.go)

```bash
go build -o bin/example-plugin ./cmd/example-plugin
./bin/example-plugin --print-manifest > manifest.json
tar -czf example-storage-0.1.0.tar.gz manifest.json -C bin example-plugin

# L1+L2 示例插件
go build -o bin/example-l2-plugin ./cmd/example-l2-plugin
./bin/example-l2-plugin --print-manifest > manifest.json
tar -czf example-l2-storage-0.3.0.tar.gz manifest.json -C bin example-l2-plugin
```

在 `yijie` Web 管理端「插件」页输入压缩包路径安装，填写配置并确认第三方插件风险声明后启用。

## 3. L1 核心接口（所有插件必选基础能力）

- `ListDir(path, cursor, page_size)`：分页返回目录项，包含 `file_id`、`name`、`is_dir`、`size_bytes`、`modified_unix`。
- `GetPlayURL(file_id, client_name, remote_ip)`：返回直链 `url`、`expires_at_unix`、`headers`、`mode`（`redirect` / `proxy`）、`kind`（`original` / `transcoded`）。当 `headers` 非空或 `mode="proxy"` 时，`yijie` 核心将强制通过服务端中转取流并剥离上游敏感头。

## 4. L2 扩展契约（experimental，DEC-16 / FR-38）

> **实验性声明（DEC-16）**：在 L1 契约正式冻结且有 3 个真实第三方插件在用前，L2 扩展契约标记为 **`experimental`**，不承诺接口向后兼容。

- 仅当插件在 `manifest.json`（及 `Handshake` 响应）的 `capabilities` 中显式声明对应能力且处于运行状态时，核心与 Web UI 才开放并允许调用该 L2 RPC；仅声明 L1 能力的旧插件保持零破坏运行，管理端不会展示 L2 控件。
- `ExtendedPlugin` 服务名：`yijie.plugin.v1.ExtendedPlugin`（在同一 UDS gRPC Server 上随 `plugin.Serve` 自动注册）：
  - `L2.Search` -> `Search(keyword, media_type)`：返回外置搜索条目列表（`id`, `title`, `resource`, `size_bytes`, `source`）；核心内置媒体库搜索与之严格隔离，不合并也不依赖插件搜索。
  - `L2.AddOffline` -> `AddOffline(resource, target_dir)`：提交离线转存任务并返回 `task_id`、`status`、`message`。
  - `L2.Download` -> `Download(resource, target_dir, filename)`：提交本地下载任务并返回 `task_id`、`status`、`message`。
  - `L2.TaskStatus` -> `TaskStatus(task_id)`：返回异步任务 `status`（`pending`/`running`/`completed`/`failed`）、`progress_pct`、`output_path`、`message`。
- SDK 提供 `plugin.HasCapability(capabilities, target)` 辅助函数；`yijie` 核心负责统一校验插件登录/配置状态、权限范围（`CheckPathPermission` / `CheckNetworkPermission`）、取消超时与本地调用计数统计，而**不**将资源搜索站点解析器或下载器写入核心二进制。

## 5. Linux 5 层 OS 沙箱与运行模型（DEC-12 / FR-56）

- 核心通过 `yijie sandbox-exec` 对插件施加 5 层 Linux 隔离：进程隔离（`no_new_privs`、`Pdeathsig`、环境变量清理）、资源限额（cgroup v2 / `prlimit`）、Landlock 文件系统白名单、seccomp-bpf 高危系统调用拦截、user/net namespace 仅保留 `lo`。
- **出站网络**：沙箱内插件禁止直连外网或宿主私网，插件开发者必须调用 `plugin.HTTPClient(timeout...)`（自动经核心通过 `YIJIE_OUTBOUND_PROXY_SOCK` 注入的 Unix socket 代理执行 `network_domains` 与 SSRF 校验；非 Go 语言插件可通过该 UDS 走标准 HTTP / `CONNECT` 代理）。
- 插件配置与凭据通过主服务 AES-256-GCM 主密钥（`0600`）加密落盘；严禁在日志、错误输出或导出包中明文输出 `Cookie`、`token`、`tmdb_api_key` 或带签名直链。
- 插件安装、升级与调用统计仅记录于本地 SQLite `telemetry_events` 表，严禁向外部上报任何数据。

## 6. 示例插件索引

- `cmd/example-plugin/main.go`：最小 L1 内存示例插件。
- `cmd/example-l2-plugin/main.go`：L1 + L2（搜索、离线下载、任务状态）扩展契约示例插件。
- `cmd/openlist-plugin/main.go`：OpenList/AList 桥接插件（`v1.2` 沙箱出站代理）。
- `cmd/pan115-plugin/main.go`：基于 `github.com/SheltonZhu/115driver` 的 115 网盘示例插件（`v1.2` 沙箱出站代理 + L1 目录/直链播放 + L2 搜索/离线下载，可通过 `make package-pan115` 打包）。
