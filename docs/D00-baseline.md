# yijie D00 工程基线与决策执行记录

> 日期：2026-12-01｜基线版本：PRD v0.1.1 + 开发计划 v0.1 + CR-NAME-01

## 1. 范围决策落地口径（DEC-01 ~ DEC-08）

| 编号 | 决策事项 | 本工程实现口径 | 外部待签认项 |
|---|---|---|---|
| DEC-01 | 单条整理回滚 | 按 DEC-13 / FR-06：硬链接回滚 = 删除目标链接保留源；移动回滚 = 移回原位（源冲突拒绝）；**复制（`copy`）方式不提供回滚**，仅提示人工清理；变更冲突（inode/哈希）拒绝回滚。 | PO/QA 正式签认 |
| DEC-02 | 外挂字幕 | V0.1 实现同名 `.srt` / `.vtt` 发现、MediaSource 暴露与带 token 鉴权读取；字幕转换与烧录留 V0.2。 | PO 正式签认 |
| DEC-03 | 302 直链 403 边界 | 中转模式（`proxy`）由核心拉流可观测 403 并触发刷新重试（最多追加 2 次，总计 3 次）；`redirect` (302) 模式保证过期前刷新、主动失效及并发合并，不伪称观测客户端直连收到的 403。 | PO 正式签认 |
| DEC-04 | 插件权限边界 | r2（DEC-12 / FR-56）：采用独立进程 + gRPC + Linux 5 层 OS 沙箱（`sandbox-exec` 进程隔离、cgroup v2/`prlimit`、Landlock、seccomp-bpf、user/net namespace + UDS 出站代理）强制执行 manifest 权限；低内核降级环境默认拒绝启用，需管理员逐插件确认降级并记审计日志。 | TL/SEC/PO 正式签认 |
| DEC-05 | 插件升级失败回退 | 升级包先校验再解压（防路径穿越/炸弹）；新版本拉起/握手失败时自动恢复旧二进制与兼容配置，状态置为 `disabled` 并产生告警，等待管理员确认后手动启用。 | PO 正式签认 |
| DEC-06 | V0.1 媒体探测 | 使用独立 `ffprobe` 进程探测时长（RunTimeTicks）、容器、音视频编码、分辨率、码率；缺失 `ffprobe` 时降级记录状态而不阻断直放。V0.1 不执行转码。 | TL 确认 |
| DEC-07 | 数据库备份与恢复 | V0.1 提供 `SQLite` 一致性备份 API（`VACUUM INTO`）与停服备份/恢复手册（`docs/recovery-guide.md`）；不映射宿主 Docker socket。 | OPS/PO 确认 |
| DEC-08 | 裸机单二进制与指标 | 主服务为单个 Go 零 CGO 二进制 `yijie`（内嵌 Web UI），支持 `--config-dir` / `--data-dir`；外部 `ffprobe` 作为受管探测依赖。 | PO/QA 确认 |
| DEC-09 | 媒体目录受信边界 | 明确“媒体目录写权限等同服务器受信边界”，禁止挂载系统敏感路径，纯播放目录建议只读挂载（见 `docs/recovery-guide.md`）。 | OPS/SEC 确认 |
| DEC-21 | 标准 Jellyfin 规范与自适配边界 | 严格遵守 **Jellyfin `12.4.0`（`12.x`）标准规范**（[D01-jellyfin-protocol.md](file:///home/qiuyuan/vscode/新建文件夹/docs/D01-jellyfin-protocol.md) + `internal/contract` + WebSocket `/socket`），不采购、不抓包、不针对 VidHub / SenPlayer / Infuse / Fileball 做客户端特化适配，由客户端自行向标准服务端适配。 | PO/TL 确认 |

## 2. 技术栈选型（D02）

- **运行平台（DEC-20）**：仅限 Linux（Docker 与裸机，`amd64` / `arm64`），代码通过 `//go:build linux` 约束，不支持 Windows / macOS 服务端运行或构建。
- **后端**：Go 1.22+（`CGO_ENABLED=0`），`net/http`（Go 1.22 增强路由 + 大小写不敏感匹配中间件），`modernc.org/sqlite`（纯 Go SQLite + WAL），`google.golang.org/grpc`。
- **前端**：React 18 + TypeScript + Vite，编译产物通过 `go:embed` 打入主二进制。
- **配置与数据目录**：
  - `config_dir`：`config.json`、`.master.key`（权限 `0600`）、`plugins/`、`logs/`
  - `data_dir`：`yijie.db`（SQLite WAL）、`cache/images/`、`cache/subtitles/`、`backups/`
- **本地埋点策略**：所有埋点仅写入 SQLite `telemetry_events` 表及本地 JSON 日志，默认保留 30 天 / 最多 100,000 条定期清理，禁止任何外发遥测。

## 3. 命名一致性基线（CR-NAME-01）

- 产品名唯一使用小写英文 `yijie`。
- 二进制/命令：`yijie`；默认服务名：`yijie`；品牌域名：`yijie.de`。
- 代码包、Web 页面标题、登录页、关于页、CLI `--help`、Docker 镜像、SDK 包路径统一为 `yijie`。
