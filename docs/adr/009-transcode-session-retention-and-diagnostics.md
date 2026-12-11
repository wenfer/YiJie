# ADR-009: 转码会话 5 条保留策略、参数与命令诊断及取消信号解耦

## Status
Accepted

## Context
1. 浏览器 `hls.js` 默认 10 秒 manifest 加载超时且在致命 `NETWORK_ERROR` 时无限重连；当后端硬解阶段（如 `rkmpp_upload`）在 10 秒后未产出首个分片时，客户端中断连接导致 `ctx.Done()`（`context canceled`），后端却将其误判为硬件阶段失败并继续写入 `TRANSCODE_HW_FALLBACK` 告警、`delivery_traces` 与 `failed` 会话，且用已取消的 `ctx` 写库报错。
2. `transcode_sessions` 原先无限累积且查询 `LIMIT 30`，同时缺乏脱敏后的 FFmpeg 命令、具体编码/码率/分辨率参数、退出码、阶段尝试历史与 `stderr` 尾日志，排障成本高。

## Decision
1. **客户端取消与真实失败解耦**：
   - `StartOrReuse` 在 `ctx.Err() != nil` 时立即终止阶段循环，不再触发硬件降级告警、不再尝试后续 `software` 阶段，也不向 `transcode_sessions` 或 `delivery_traces` 写入失败脏记录。
   - 真实降级落库使用 `context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)` 脱离请求取消信号，避免写库报 `context canceled`。
   - 首片等待超时提升至 `30s`，`-loglevel` 调整为 `warning`，`TheaterPlayer` `hls.js` 加载超时提升至 `35s` 且致命网络错误重连上限设为 `3` 次。
2. **会话 5 条保留策略与诊断增强（Migration `019_transcode_session_diagnostics.sql`）**：
   - `transcode_sessions` 新增参数、脱敏 `ffmpeg_command`、`exit_code`、`stderr_tail` 与 `stage_history_json` 列；进程结束时由后台 `Wait()` 异步回写最终状态。
   - 每次写入/更新会话后自动清理超出最近 5 条的非运行中记录；`GET /api/v1/transcode/sessions` 固定返回最多 5 条（运行中优先保留）。

## Consequences & Invariants
- 所有落库及返回的 `ffmpeg_command`、`stderr_tail` 与错误信息必须经过 `RedactURLsInText` 脱敏，严禁明文出现 URL 查询参数、Token 或 Cookie（`AGENTS.md §3`）。
- 会话历史表严格收口至 5 条，与 `delivery_traces` 5 条诊断队列保持一致。
