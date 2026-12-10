# ADR-007: 外部下载器 `TransferPlugin` 契约扩展与可配置本地入库

## Status
Accepted

## Context
YiJie 的「待入库」流程（`WorkIntent` -> `AcquisitionTask` -> `Reconciler`）此前仅将 `TransferPlugin.GetTransferStatus` 的完成产物默认映射为 `virtual` 网盘源（`virtual://<provider>/<remote_ref>`），且多产物路径下未向下传递本地文件路径与存储类型。为支持 qBittorrent 等独立下载器以外部 `yijie.plugin.v2` 插件形态接入待入库闭环，同时恪守产品宪法边界（内核零 BT/PT 下载逻辑、零特定下载器私有代码、零绕过 5 层 OS 沙箱与 UDS 出站代理、保种只读安全及凭据零透传），需要扩展内核对本地下载产物的承接能力。

## Decision

### 1. 向后兼容扩展 `yijie.plugin.v2` Transfer 契约
- 在 `sdk/pluginv2/types.go` 的 `BoundArtifact` 与 `GetTransferStatusResponse` 中新增可选字段：
  - `storage_kind`：`"virtual"`（缺省，保持对 `pan115-storage` 等现有插件的 100% 兼容）或 `"local"`；
  - `local_path`：当 `storage_kind == "local"` 时，表示下载完成并经插件路径映射后的宿主机本地文件路径。
- 所有具体下载器（如 `qbittorrent-transfer`）作为外部沙箱 `TransferPlugin` 独立演进，私有 `.torrent` 内容通过 `SubmitTransferRequest.ResourceToken` 的 `torrent+base64:<raw>` 形式传递，不在插件间转发站点 Cookie。

### 2. 用户可配置的本地入库适配器（`kernel.LocalIntakeHandler`）
- 在系统配置 `Config` 中新增 `local_transfer_intake_mode`（`hardlink` | `readonly_mount` | `copy` | `move`），默认 `hardlink`：
  - `hardlink`：优先原子硬链接到目标媒体库标准化目录以保护做种只读并零磁盘冗余；遇跨文件系统 `EXDEV` 自动降级为 `readonly_mount`，避免保种场景因拷贝翻倍占用空间。
  - `readonly_mount`：直接在原下载路径挂载为本地 `MediaSource`，不移动、不复制。
  - `copy`：原子复制到目标媒体库并校验可用磁盘空间。
  - `move`：同盘重命名或跨盘原子复制后删除源文件。
- 由 `internal/organize` 实现 `kernel.LocalIntakeHandler`，强制校验 `local_path` 位于授权根目录（`media_dirs`、已配置媒体库路径或监控整理目录）之内，通过 `ensureInsideRoot` 拦截路径穿越与越界符号链接后，交由 `Reconciler` 携带已知 `work_id` 与季/集信息直接挂载为 `SourceKindLocal` 的 `MediaSource`。

### 3. 沙箱出站代理动态放行局域网下载器
- `sandbox.StartOutboundProxyDynamic` 通过动态闭包读取 `Config.AllowedLANHosts`，使管理员更新局域网白名单后无需重启插件即可放行内网下载器地址，同时保留 `delivery.Guard` 对云元数据地址（如 `169.254.169.254`）与 CGNAT 的强制拦截。

### 4. 多 `TransferPlugin` 共存与协议路由（`transfer_schemes` + `default_transfer_plugin_id`）
- `Manifest` 新增可选 `transfer_schemes`（例如 `["magnet", "torrent+base64", "http", "https"]` 或 `["magnet", "ed2k", "http", "https", "ftp", "thunder"]`；留空向后兼容为通配）。
- `Config` 新增全局 `default_transfer_plugin_id`，在用户未针对单条订阅指定目标存储/下载器且候选未指定 `provider_hint` 时生效。
- `TransferSubmitterAdapter.SubmitTransfer` 先按 `ResourceToken` 的协议前缀过滤出支持的运行中 `TransferPlugin`，再按「显式指定 `TargetProviderID` → 候选 `ProviderHint` → 同插件 `ResolverPluginID` → 全局 `default_transfer_plugin_id` → 显式声明该协议的兼容插件 → 首个兼容插件」顺序路由，避免把 `.torrent` 误发给仅支持磁力/电驴的网盘插件。

## Consequences & Invariants
- 内核不包含任何具体下载器实现、BT 客户端协议栈或下载器私有配置。
- `storage_kind` 缺省仍按 `virtual` 处理，现有 `pan115-storage` 等云端插件无需任何改动即可继续正常工作。
- 任何本地下载文件在进入 `WorkGraph.MountSource` 或文件整理前，必须通过授权根目录与符号链接逃逸校验。
