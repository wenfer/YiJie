# YiJie `yijie.plugin.v2` 插件开发指南

本指南面向开发 YiJie 外部扩展（云盘存储、片单数据源、资源解析器、转存/下载桥接）的开发者，涵盖四槽正交能力契约、`manifest.json` 规范、零信任沙箱通信与 Go SDK 快速上手。

---

## 1. 运行架构与零信任沙箱

YiJie 内核不内置具体网盘私有协议、资源站爬虫或下载器。所有第三方插件均作为独立子进程启动，通过私有 Unix Domain Socket（权限 `0600`）上的 **gRPC + JSON Codec** 与内核通信，并在 Linux 宿主机上强制套用 5 层 OS 沙箱：

1. **进程与资源限额**：`PR_SET_PDEATHSIG`、`PR_SET_NO_NEW_PRIVS`、`cgroup v2` / `prlimit`（内存、打开文件数、进程数上限）。
2. **文件系统隔离**：Landlock 仅放行插件自身工作目录、运行时 Socket 目录以及 `manifest.json` 声明的 `read_paths` / `write_paths`。
3. **系统调用过滤**：`seccomp-bpf` 阻断提权、挂载、ptrace 等危险 syscall。
4. **网络命名空间隔离**：`CLONE_NEWUSER | CLONE_NEWNET` 使插件进程无直接公网/宿主机路由，仅可访问回环与 UDS。
5. **UDS 出站域名白名单代理**：内核通过环境变量 `YIJIE_OUTBOUND_PROXY_SOCK` 提供 HTTP/CONNECT 代理，强制校验 `permissions.network_domains` 并拦截私网、回环、CGNAT 及云元数据端点（SSRF 防护）。

> **凭据安全原则**：API Key、Cookie、Token 等配置由内核使用 AES-256-GCM 加密持久化，仅在 `Handshake` 时通过私有 UDS 注入当前插件。插件严禁将敏感凭据或直链签名参数明文输出到 stdout/stderr 日志或错误信息中。

---

## 2. 四槽正交能力契约（`yijie.plugin.v2`）

Protobuf 定义位于 [`proto/yijie/plugin/v2/plugin.proto`](../proto/yijie/plugin/v2/plugin.proto)，Go SDK 位于 [`sdk/pluginv2`](../sdk/pluginv2)。

每个插件必须实现基础生命周期服务 `PluginCore`，并按需组合实现 4 个正交能力槽位中的至少 1 个（单个插件可同时声明多个槽位）：

| 服务名 | 能力标识 (`capabilities`) | RPC 方法 | 职责说明 |
| :--- | :--- | :--- | :--- |
| `yijie.plugin.v2.PluginCore` | *(必选)* | `Handshake`、`Health` | 校验 `contract_version == "2.0"`、接收配置并上报健康状态与限流退避时间 (`rate_limit_reset_unix`) |
| `yijie.plugin.v2.PluginCore` | `auth.qrcode` *(可选)* | `QRAuthStart`、`QRAuthPoll` | 扫码登录流程，确认后通过 `config_updates` 将凭据安全回写内核加密存储 |
| `yijie.plugin.v2.CatalogPlugin` | `catalog` | `SearchCatalog`、`GetWorkDetail`、`ListFeed` | 提供发现页榜单、搜索与权威元数据，输出携带标准外部 ID（`tmdb`/`imdb`/`douban`/`bangumi`）的 `WorkCandidate` |
| `yijie.plugin.v2.StoragePlugin` | `storage` | `ListDir`、`WatchChanges`、`ResolveStream` | 目录遍历、基于游标的增量变更同步（直接写入内核虚拟 `MediaSource`，无需落盘 `.strm`）以及播放直链解析（`redirect` / `proxy`） |
| `yijie.plugin.v2.ResolverPlugin` | `resolver` | `ResolveCandidates` | 接收标准 `Work` 身份及可选季集范围，返回带 `TechProfile`、匹配置信度与资源令牌（`resource_token`）的候选列表 |
| `yijie.plugin.v2.TransferPlugin` | `transfer` | `SubmitTransfer`、`GetTransferStatus`、`CancelTransfer` | 接收 `work_id` 与 `resource_token` 执行转存或下载桥接，完成后返回目标存储 `remote_ref`（及多文件 `artifacts`），内核直接零误差挂载至该作品 |

> `sdk/pluginv2.NewServer` 在启动时会严格交叉校验：`manifest.Capabilities` 声明的每个槽位都必须实现对应的 Go 接口，未声明的槽位不会被注册到 gRPC 服务中（调用将返回 `codes.Unimplemented`）。

---

## 3. `manifest.json` 规范

插件根目录必须包含 `manifest.json`，并通过 `--print-manifest` 子参数输出相同结构以便校验与调试：

```json
{
  "id": "my-cloud-storage",
  "name": "My Cloud Storage",
  "version": "2.0.0",
  "contract_version": "2.0",
  "entrypoint": "my-cloud-storage",
  "description": "云端虚拟存储与转存插件",
  "capabilities": ["storage", "transfer", "auth.qrcode"],
  "config_schema": [
    {
      "key": "cookie",
      "label": "账号凭据",
      "type": "secret",
      "required": true,
      "auth_method": "qrcode"
    },
    {
      "key": "delivery_mode",
      "label": "默认交付模式",
      "type": "select",
      "default": "redirect",
      "options": ["redirect", "proxy"]
    }
  ],
  "permissions": {
    "network_domains": ["api.provider.example", "*.cdn.provider.example"],
    "read_paths": [],
    "write_paths": [],
    "resource_limits": {
      "max_memory_mb": 128,
      "max_cpu_milli": 500,
      "max_open_files": 128,
      "max_pids": 32
    }
  },
  "sandbox": {
    "require_outbound_proxy": true
  }
}
```

### 字段约束
- `id`：匹配 `^[a-z0-9][a-z0-9\-_.]{1,62}$`。
- `contract_version`：必须严格为 `"2.0"`。
- `entrypoint`：相对路径文件名，不得为绝对路径或包含 `..`。
- `capabilities`：仅允许 `catalog`、`storage`、`resolver`、`transfer`、`auth.qrcode`，且至少包含一个功能槽位（不能仅声明 `auth.qrcode`）。
- `config_schema[].type`：支持 `string`、`secret`、`bool`、`number`、`dir`、`remote_dir`、`select`；其中 `secret` 字段在运维台脱敏展示并在导出备份时自动隐藏。
- `permissions.network_domains`：仅允许精确主机名、`*.domain.tld` 通配子域或 `*`（不得含协议头或路径）。
- `permissions.read_paths` / `write_paths`：必须为不含 `..` 的绝对路径。

---

## 4. 传输协议与沙箱出站 HTTP 客户端

### 启动约定
内核启动插件时会传入：
- `--socket unix:///tmp/yj-p-xxxx/p.sock`（同时设置环境变量 `YIJIE_PLUGIN_SOCKET`）
- `YIJIE_OUTBOUND_PROXY_SOCK=/tmp/yj-p-xxxx/out.sock`

使用 `pluginv2.Serve(manifest, impl)` 会自动处理 `--print-manifest`、`--socket` / `YIJIE_PLUGIN_SOCKET`、`0600` Socket 权限及 `SIGINT`/`SIGTERM` 优雅退出。

### 出站 HTTP 请求
在沙箱网络命名空间内，插件**必须**使用 SDK 提供的 HTTP 客户端发起所有外部 HTTP/HTTPS 请求：

```go
// 自动通过 YIJIE_OUTBOUND_PROXY_SOCK 走内核出站白名单代理
httpCli := pluginv2.HTTPClient(30 * time.Second)

// 额外在插件进程侧校验 manifest.Permissions.NetworkDomains（含重定向校验）
strictCli := pluginv2.HTTPClientWithPermissions(manifest.Permissions, 30 * time.Second)
```

---

## 5. 快速上手（Go SDK）

最小只读云盘存储插件骨架：

```go
package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"yijie/sdk/pluginv2"
)

var manifest = pluginv2.Manifest{
	ID:              "demo-storage",
	Name:            "Demo Storage",
	Version:         "2.0.0",
	ContractVersion: pluginv2.ContractVersion,
	Entrypoint:      "demo-storage",
	Capabilities:    []string{pluginv2.CapabilityStorage},
	Permissions: pluginv2.Permissions{
		NetworkDomains: []string{"api.example.com"},
		ResourceLimits: &pluginv2.ResourceLimits{MaxMemoryMB: 128, MaxOpenFiles: 128, MaxPids: 32},
	},
	Sandbox: &pluginv2.SandboxMeta{RequireOutboundProxy: true},
}

type demoPlugin struct {
	mu      sync.RWMutex
	cfg     map[string]string
	httpCli *http.Client
}

func (p *demoPlugin) Configure(_ context.Context, cfg map[string]string) error {
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
	return nil
}

func (p *demoPlugin) Health(_ context.Context) (*pluginv2.HealthResponse, error) {
	return &pluginv2.HealthResponse{Healthy: true, Message: "ok"}, nil
}

func (p *demoPlugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	return &pluginv2.ListDirResponse{
		Entries: []pluginv2.StorageEntry{{
			RemoteRef:    "file-001",
			Path:         req.Path,
			Name:         "Movie.2024.2160p.HEVC.mkv",
			SizeBytes:    1024 * 1024 * 4000,
			ModifiedUnix: time.Now().Unix(),
			MimeType:     "video/x-matroska",
		}},
		ChangeCursor: "1",
	}, nil
}

func (p *demoPlugin) WatchChanges(_ context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	return &pluginv2.WatchChangesResponse{NextCursor: req.Cursor}, nil
}

func (p *demoPlugin) ResolveStream(_ context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	return &pluginv2.ResolveStreamResponse{
		URL:           "https://api.example.com/stream/" + req.RemoteRef,
		ExpiresAtUnix: time.Now().Add(10 * time.Minute).Unix(),
		DeliveryMode:  pluginv2.DeliveryModeRedirect,
		StreamKind:    pluginv2.StreamKindOriginal,
	}, nil
}

func main() {
	impl := &demoPlugin{
		httpCli: pluginv2.HTTPClientWithPermissions(manifest.Permissions, 20*time.Second),
	}
	if err := pluginv2.Serve(manifest, impl); err != nil {
		log.Fatal(err)
	}
}
```

### 完整参考实现与本地测试

仓库内置的四槽参考实现位于 [`cmd/example-v2-plugin/main.go`](../cmd/example-v2-plugin/main.go)，完整实现了 `Catalog` + `Storage` + `Resolver` + `Transfer` 及全生命周期 UDS 集成测试：

```bash
# 输出并检查清单
go run ./cmd/example-v2-plugin --print-manifest

# 原生运行 SDK 与参考插件测试（支持 macOS 与 Linux）
go test -v -race ./sdk/pluginv2/... ./cmd/example-v2-plugin/...

# 交叉编译 Linux 静态二进制
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/example-v2-plugin ./cmd/example-v2-plugin
```

---

## 6. 打包分发与生态仓库分工

### 安装包格式
YiJie 运维台支持上传 `.tar.gz` / `.tgz` / `.zip` 插件包，压缩包根目录下包含 `manifest.json` 与对应架构的可执行入口文件（严禁包含符号链接或路径穿越条目）：

```text
my-plugin-linux-amd64.tar.gz
├── manifest.json
└── my-cloud-storage   # CGO_ENABLED=0 GOOS=linux 可执行文件 (0755)
```

### 外部插件生态
具体网盘适配器（如 115 网盘 `pan115`、OpenList `openlist` 等）独立维护于生态仓库 [wenfer/YiJie-plugins](https://github.com/wenfer/YiJie-plugins)，通过引入 `yijie/sdk/pluginv2` 实现 `yijie.plugin.v2` 契约并独立发版，与 YiJie 内核主仓保持解耦。
