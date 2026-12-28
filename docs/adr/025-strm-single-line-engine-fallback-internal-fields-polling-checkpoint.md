# ADR-025：strm 单行安全、交付引擎兜底修正、内部字段收敛与轮询/断点资源治理（R-G10~G14）

日期：2026-12-28　状态：已接受　批次：B4（一般问题 R-G10/R-G11/R-G12/R-G13/R-G14）

## 背景

2026-12-26 评审意见书 17 项一般问题中剩余的 5 项（R-G10~G14），涉及 `.strm` 格式安全、交付引擎兜底路径、Web 内部字段暴露、本地监控轮询资源放大与云端同步断点写放大。

## 决策

### R-G10：`.strm` 单行契约与字幕落盘安全
- `buildStrmContent` 对 `pluginID` 与 `RemoteRef` 剥离全部 ASCII 控制字符（CR/LF/DEL/C0，`sanitizeStrmSingleLine`），`.strm` 恒为「URL 行 + meta 行」两行，杜绝上游文件名/ID 换行注入（CWE-93）。
- 新增 `validateSubtitleMediaPath`：字幕仅允许写入**绝对本地路径**媒体旁；`plugin://`、`http(s)://` 与相对路径在发起网络请求前拒绝。
- 新增 `writeSubtitleAtomic`：唯一临时文件（`os.CreateTemp`）+ 写完关闭后 rename，替代固定 `<target>.yijie.tmp`（并发互覆撕裂，CWE-379）。

### R-G11：交付引擎兜底路径修正
- `strm.NewService` 自建 fallback Delivery Engine 的 `GuardOpts` 补 `ProxyURL`（与共享引擎同源 `ScrapeProxyURL`），不再绕出站代理；新增 `Engine.GuardProxyURL()` / `Guard.GuardProxyURL()` 诊断访问器。
- `getWorkGraph()` 兜底 WorkGraph 改为**单例缓存并接入共享 EventBus**，不再每次调用新建 nil-bus 图（丢事件 + 重复建状态）。
- singleflight 等待方 `select { ctx.Done() | wg.Wait }`：客户端取消立即返回 `ctx.Err()`，不再阻塞协程至上游解析完成。
- `SQLiteTraceStore.EnsureSchema` 拆分单语句执行，消除多语句单 Exec 的驱动兼容隐患。

### R-G12：内部字段收敛与文档对齐
- `GET /api/v1/items/{id}`：仅管理员/片库管理员可见 `nfo_*`、`sources[].file_path/strm_target/probe_error`、`subtitles[].file_path`；纯 `PermMediaPlay` 观影用户剥离（`stripInternalFields`）。
- 文档对齐：`KERNEL_ARCHITECTURE.md` §5 目录映射补 `library/organize/tasks/strm/livetv/thumbs/telemetry` 行、trace 保留量改 100；§6 ADR 索引补 ADR-019~024；ADR-010 退避序列补 `16h` 档（`15m→1h→4h→16h→24h 封顶`）；迁移 023 首行注释文件名更正。

### R-G13：本地监控轮询资源治理
- **稳态零 per-file SQL**：`stabilityEntry` 增加 `processed` 标记；仅对从未见过或 size/mtime 变化的文件做一次任务存在性 SQL，已整理文件后续轮询零 SQL（此前 1 万文件 = 每分钟 6 万次 SQL）。
- **目录 mtime 跳过**：`shouldScanDir` 缓存目录 ModTime，未变化的子树跳过（`filepath.SkipDir`）；`fullRescanInterval=10min` 定期全量兜底，覆盖原位修改（不改变目录 mtime）场景。**关键不变量**：`pendingDirs` 记录每目录未达稳定/未处理文件数——含 pending 文件的目录永不跳过，否则稳定性重观测被跳过导致文件永不建任务（首版实现踩此坑，被既有测试 `TestWatchOrganizeHardlinkMoveCopyAndRollback` 红测抓出后修正）。
- **轮询间隔可配置**：新增 `organize_poll_interval_sec`（默认 30s，原 10s），`main.go` 接线。

### R-G14：同步断点写治理
- checkpoint 持久化间隔 20 → **200 目录**（`maxCheckpointIntervalDirs`）。
- 新增 `trimCheckpointJSON`（预算 4MiB）：超限先丢 `Visited`、再丢 `SeenPaths`（恢复爬取幂等重建），不再写数 MB TEXT 行引发 WAL 放大与 SD/SSD 磨损。
- `persistMountCheckpoint` 失败不再静默吞错，记录 `STRM_CHECKPOINT_PERSIST_FAILED` 告警；新增 `checkpointPersistHook` 测试挂点。

## 不变量影响

- `.strm` 格式不变（仍两行），仅内容净化；library 解析端无需变更。
- 字幕写盘位置不变，仅拒绝非法路径与并发撕裂。
- 共享引擎行为不变；仅 fallback 引擎对齐出站代理与事件总线。
- Web API 对纯观影用户响应字段减少（内部字段），管理员视角不变。
- 整理任务发现语义不变（新文件一个轮询内创建），原位修改的发现延迟上界 10 分钟。
- 断点续传语义不变，超大库恢复时可能重爬部分目录（幂等）。

## 红绿验证

- 新增红测 7 文件 11 用例：strm CRLF 两场景、字幕路径/并发撕裂 3 场景、fallback WG 单例与代理接线、singleflight 取消（红测实测阻塞 30s）、R-G12 字段泄露、R-G13 计数 driver 稳态 SQL（红测实测 2 条/轮询）与目录跳过/全扫兜底、R-G14 频率与 4MiB 上限。
