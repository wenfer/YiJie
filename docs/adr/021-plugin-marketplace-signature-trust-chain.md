# ADR-021：插件市场独立签名信任链与升级权限确认闭环

- 状态：Accepted
- 日期：2026-12-28
- 关联：ADR-001、ADR-002、ADR-015、`CONSTITUTION.md` 公理 4、`AGENTS.md` §3；评审 R-M02（B1-2，政策 M-02 + G-01）

## 背景

2026-12-26 评审指出插件市场存在一条完整的供应链投毒通道：

1. `marketplace.go` 的 `fetchRegistry` 用 `applyMirrorPrefix(regURL, mirrorPrefix)` 拉取索引，mirrorPrefix 同时改写索引与资产 URL；索引无 detached 签名，资产仅校验取自同一索引的 SHA256，镜像代理或链路 MITM 同改索引与 SHA256 即可投递任意二进制。
2. `UpdateMarketplaceSource` 依赖 `Guard.ValidateHTTPURL`，允许 `http://` 索引与镜像前缀。
3. 手动市场升级 `blockPermissionEscalation: autoUpdate` 为 `false`，只记录 `plugin_permission_expanded` 事件不阻断，可静默放大沙箱读写与出站权限；`manifest.go` 的 `validatePermissionPath` 允许 `/etc`、`/proc`、`/sys` 等系统路径。

## 决策

1. **固定内置 Ed25519 发布公钥、独立 detached 签名**：内核内置固定 Ed25519 公钥 `defaultMarketplacePublicKeyHex`（对应私钥由发布流水线保管，永不入库）。索引 `registry.json` 必须有同目录 `registry.json.sig`（base64 编码 64 字节 Ed25519 签名，域分隔 `yijie-marketplace-index-v1\n` + 索引原始字节）；每个 `RegistryAsset` 必须有 `signature` 字段（域分隔 `yijie-marketplace-asset-v1\n` + 资产 SHA256 hex 的签名）。索引验签、资产签名校验、SHA256 完整性校验三层全部通过方可安装/升级；签名缺失、不匹配或固定公钥不符一律 fail-closed。SHA256 仅作完整性校验，不作信任锚。
2. **镜像前缀只作用于最终资产下载**：`fetchRegistry` 与索引签名 URL 始终直连可信原始 `regURL`，绝不套 `applyMirrorPrefix`；镜像前缀仅作用于 `resolveAssetURL` 的最终 Release 资产，并同样受 HTTPS 与 SSRF 校验约束。
3. **全链强制 HTTPS**：`UpdateMarketplaceSource`、`fetchRegistry`、签名拉取、资产下载、下载重定向目标全部要求 `https://`（在 `Guard.ValidateHTTPURL` 之上叠加 scheme 校验），拒绝明文 `http://`。
4. **手动升级权限扩张显式确认闭环**：自动更新沿用 `blockPermissionEscalation` 阻断；手动市场升级改为要求一次性确认令牌。新增 `PreviewMarketplaceUpgrade` 下载并验签目标资产、解压读取 manifest、计算精确权限差异（`expandedPluginPermissions`），签发绑定 `(plugin_id, asset_sha256, added_permissions)` 且 15 分钟有效的单次消费令牌；`InstallFromMarketplaceWithConfirmation` / `StartInstallFromMarketplaceAsyncWithConfirmation` 在升级前消费令牌，令牌缺失或不匹配即阻断。Web 端 `PluginsPage` 升级前调用 `GET /api/v1/plugins/marketplace/{id}/upgrade-preview`，展示权限差异并由管理员确认后携带 `confirm_token` 提交。
5. **收紧 manifest 系统路径黑名单**：`validatePermissionPath` 拒绝 `/etc`、`/proc`、`/sys`、`/dev`、`/root`、`/boot`、`/run`、`/var/run`、`/var/log`、`/usr`、`/bin`、`/sbin`、`/lib`、`/lib64`、`/home` 及其子路径与 NUL 字节。

## 后果

- 发布侧（外部 `wenfer/YiJie-plugins` 仓库）需配套产出 `registry.json.sig` 与每个资产的 `signature` 字段；未配套签名前生产市场 fail-closed，不再接受未签名索引或包，这是刻意的安全默认。
- 内置公钥的新轮换需通过新版本内核发布，不经镜像或索引分发；测试专用密钥对仅存在于 `_test.go`，通过 `Manager.marketPublicKey` 包内注入，生产 `NewManager` 恒为 nil 并使用内置公钥。
- 权限扩张不再随手动升级静默生效，管理员必须先看到精确差异再确认；确认令牌与资产摘要绑定，防止用旧令牌升级另一个包。
