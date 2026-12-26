# ADR-015: B1 第一批安全止血策略（插件降级、Intake 防覆盖与播放状态归属）

## Status
Accepted（2026-12-26 评审整改批次 B1 第一批执行基线；细化 ADR-007、ADR-014 在 B1 安全止血中的落地契约）

## Context
2026-12-26 评审意见书列出重大问题 R-M01、R-M03、R-M04、R-M11、R-M12 与高优先级一般项 R-G04（对应概算项 B1-1/B1-3/B1-4/B1-6/B1-8）：
- 插件包内 `sandbox.allow_degraded` 可替代管理员确认降级运行，且降级获批后允许空 `helperBin` 回退到裸 `exec.Command`（无 seccomp/Landlock/netns）。
- Intake 查询不存在的 `organize_watch_dirs` 表并静默吞错；冲突备选路径 `altPath` 只占 1 个哈希名且不循环判存，copy/move 落盘非 `NOREPLACE`。
- 插件日志、`summarizeStartupErrorLog` 与 `last_error` 脱敏标准不一致，`RedactSensitive` 漏 `key=`/`sign=` 等参数，`RedactURL` 解析失败时残留查询串。
- 进度/已播/收藏/转码状态与 legacy PlayingItems 接口部分入口未核对库可见性、会话属主或 ItemID 一致性。

## Decision
1. **插件降级许可（R-M01 / B1-1 第一部分）**：
   - `SandboxMeta.AllowDegraded` 字段仅为解析存量 manifest 保留（标记 `Deprecated`），**永不**作为启用或启动降级沙箱的依据。
   - 降级许可仅由管理员调用启用接口显式传入 `degraded_confirmed=true` 产生，写入新表 `plugin_sandbox_degraded_grants`（迁移 `024_plugin_sandbox_grants.sql`）持久化；`NewManager` 启动时加载，`Disable`/`Uninstall`/重新非降级启用时清除。
   - 空 `helperBin` 裸 `exec.Command` 回退在生产路径**彻底关闭**（`degradedOK` 只豁免缺失的内核隔离层，不豁免 `sandbox-exec` 辅助入口）；仅 Go 单元测试二进制通过 `isGoTestBinary()` 内部显式传入 `allowTestUnsandboxed` 直启测试夹具插件。
   - 插件包数字签名信任链（R-M02 / B1-2）不在本 ADR 范围内，另行批次实施。
2. **本地 Intake 授权根与防覆盖（R-M11 / B1-6，R-M03 / B1-3）**：
   - 本地授权根查询修正为 `watch_dirs WHERE enabled = 1`；SQL 查询/扫描错误直接返回给调用方，禁止静默吞错。
   - 冲突候选按 `原名 → 原名 [tag] → 原名 [tag-2]...` 循环判存（`os.Lstat` 判占用，`os.SameFile` 识别同一 inode）。
   - copy 与 move 落盘统一走 `NOREPLACE`（Linux `renameat2(RENAME_NOREPLACE)`，不支持时回退原子硬链接创建 + 删除源临时文件）；并发抢占返回 `EEXIST` 时重新选名重试，绝不覆盖已有文件。普通监控整理的覆盖语义与回滚逻辑不在本次变更内。
3. **凭据脱敏（R-M04 / B1-4）**：
   - `RedactSensitive` 覆盖 `key=`、`sign=`、`pass=` 及 JSON 同名字段；`RedactURL` 在 `url.Parse` 失败时直接截去 `?` 后内容再脱敏。
   - 插件 stdout/stderr 写入内存环形缓冲与 `installTask` 日志前统一执行 `RedactURLsInText`；`GetLogs`、`summarizeStartupErrorLog`、`markPluginError` 与崩溃重启 `last_error` 写出前同样走 `RedactURLsInText`（纵深防御）。宿主自身的 `slog` 运行日志文件仍按设计保留排障详情，不在本项范围。
4. **播放状态与转码状态归属（R-G04 / B1-8）**：
   - Jellyfin 的 `PlayedItems`、`FavoriteItems`、`Sessions/Playing`（含 `/Progress`、`/Stopped`）以及 legacy `Users/{id}/PlayingItems` 接口，统一前置校验：条目存在（否则 404）→ `CanAccessLibrary`（否则 403）→ 会话存在时属主必须等于当前用户且 `item_id` 与请求一致（否则 403）。已停止会话的迟到进度/重复停止按幂等空操作返回 204 且不更新 `user_item_data`/`user_work_state`。
   - Web 端 `POST /api/v1/player/progress`、`/stop` 执行同样规则；`GET /api/v1/player/transcode/{playSessionId}` 校验 `playback_sessions.user_id` 与转码 `UserID` 属于当前用户，否则返回 403。

## Consequences & Invariants
- 每个上述修复均配套「先红后绿」自动化回归测试（见 `docs/review/2026-12-26/06-B1第一批安全止血执行记录.md`），并纳入 CI 全量功能测试门禁。
- 非严格沙箱环境下，已获管理员确认并持久化的插件在核心重启后可按 `StartEnabledPlugins` 自启；未经确认的插件或生产环境缺失 `sandbox-exec` 时必须 fail-closed。
