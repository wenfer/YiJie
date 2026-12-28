# 执行记录 16：R-G10~G14（strm 单行安全、引擎兜底、字段收敛、轮询与断点治理）

日期：2026-12-28　分支：`fix/b4-rg10-rg14-strm-data`　ADR：ADR-025

## 红测驱动过程

| 缺陷 | 红测 | 红测实测结果 | 修复后 |
|---|---|---|---|
| R-G10 strm CRLF 注入 | `strm_sync_rg10_test.go` 两场景 | 注入行致 3 行内容 | 净化后恒两行 |
| R-G10 字幕 `plugin://` 建目录 | `subtitles_rg10_test.go` 路径校验 | 无校验（CWD 建 `plugin:`） | `validateSubtitleMediaPath` 前置拒绝 |
| R-G10 固定 `.yijie.tmp` 互覆 | 16 并发写同目标 | 撕裂文件可能 | `writeSubtitleAtomic` CreateTemp+rename |
| R-G11 fallback 漏 ProxyURL | `strm_rg11_test.go` GuardProxyURL | 空 | 补 ScrapeProxyURL 接线 |
| R-G11 兜底 WG nil bus/每次新建 | getWorkGraph 指针同一性 | 每次 new | 单例缓存 + 接 bus |
| R-G11 singleflight 不听 ctx | `engine_rg11_test.go` | **等待方阻塞 30s**（实测） | select ctx.Done，80ms 内返回 |
| R-G12 内部字段泄露 | `handlers_library_rg12_test.go` | 纯观影用户可见 `nfo_path` | `stripInternalFields` 按权限剥离 |
| R-G13 稳态 per-file SQL | `organize_rg13_test.go` 计数 driver | **每轮询 2 条 SQL**（实测） | processed 标记后仅剩 ListWatchDirs 1 条 |
| R-G13 全树 stat | 目录跳过 + 全扫兜底测试 | — | 未变目录 skip，10min 全扫恢复 |
| R-G14 checkpoint 写放大 | `strm_sync_rg14_test.go` 挂点计数 + trim 单测 | 60 目录写 3 次 | 200 目录间隔 + 4MiB 上限 |

## 关键实现点

1. `sanitizeStrmSingleLine`（strm_sync.go）：`strings.Map` 剥 C0 控制符；`buildStrmContent` 对 pluginID/RemoteRef 双净化。行中 `#` 合法（注释判定为行前缀级）。
2. `validateSubtitleMediaPath`：拒绝含 `://`、非绝对路径、空路径；`DownloadSubtitleToMedia` 在任何网络/文件副作用前调用。SSRF 防护挡回环使 HTTP 集成红测不可行，改抽 `writeSubtitleAtomic` 纯文件级测试。
3. `getWorkGraph`：RLock 读共享 wg/bus，miss 后写锁二次确认再建 `s.fallbackWorkGraph`（防并发重复建）。
4. singleflight：等待方起 goroutine `f.wg.Wait()` + select ctx.Done；leader 路径不变。`GuardProxyURL()` 为诊断访问器（engine/ssrf 两级）。
5. R-G12 剥离器：管理员 = `IsAdmin() || PermAdminLibraries || PermAdminAccess`；剥离 `nfo_path/nfo_root/nfo_target_path/nfo_exists/nfo_preview_xml/nfo_disk_xml` + sources `file_path/strm_target/probe_error` + subtitles `file_path`。
6. R-G13：`stabilityEntry.processed` + `dir` 字段；新文件路径 = seen miss → 一次 `hasProcessedTask` → 命中标记 processed / 未命中记 firstSeen（`StableSeconds=0` 当轮即建任务，行为不变）；稳定后建任务成功即标 processed 并 `decPending`。`shouldScanDir` 目录 mtime 缓存 + 10min 全扫窗口 + **pendingDirs 守护**：目录内有未处理文件时永不跳过（首版无此守护导致稳定性重观测被跳过，三个既有 organize 测试红测抓出，改用 pending 计数修正）。`OrganizePollIntervalSec` 默认 30s。
7. R-G14：`buildCP` 改回 bfsCheckpoint struct，`trimCheckpointJSON` 4MiB 预算（先丢 Visited 再丢 SeenPaths）；`persistMountCheckpoint` 失败记 `STRM_CHECKPOINT_PERSIST_FAILED` 告警 + `checkpointPersistHook`。

## 测试修正记录

- 红测修正：media_items 无 `file_path` 列（nfo_path 直入）；organize_tasks 需 `planned_mode/created_at/updated_at`；watch_dirs 需 `created_at`；adminapi 登录响应字段为 `token`；strm 行数断言需含尾空行（`strings.Count == 2`）；organize 直构 Service 需显式 `seen` map；Phase-B recorded mtime 必须在写 video3 **之前**采样。
- 既有行为保持：`StableSeconds=0` 时新文件当轮创建任务；`delivery` 旧帽测试（R-G07 显式 limit 语义）不受影响。

## 门禁

本地：`go vet ./...` + 核心 5 包 `-race` + 全量（skip Scale100k）+ `contract-test`（race）— 全绿后推短分支 PR，CI `build` 绿合入 main。
