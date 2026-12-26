# ADR-008: 显式硬件解码选择与播放链路诊断增强

## Status
Accepted

## Context
1. 主机可能挂载多块 GPU、多个渲染节点（`/dev/dri/renderD*`）或多种驱动后端，且部分老旧显卡（如 AMD Oland UVD 3.1）仅支持特定编码的硬件解码而无硬件编码引擎。默认枚举后端集合已由 ADR-013 收敛为 4 个（VAAPI / QSV / NVENC / RKMPP，不再包含 V4L2/OMX）。
2. `delivery_traces` 原先记录了未走转码/硬解的本地 `direct` 串流，挤占了严格上限为 5 条的诊断环形队列，且缺乏实际使用的硬件设备与编码转换信息。

## Decision
1. **显式硬件解码配置与持久化画像（`config.Config.TranscodeHWProfile`）**：
   - 新增 `DiscoverHardwareCandidates()` 发现主机上全部可用的 `(backend, device_path)` 候选设备。
   - 新增 `POST /api/v1/system/probe/hardware` 按需探测用户选定的单个 `(backend, device_path)`，输出统一 8 格式编解码能力矩阵（`H.264`、`HEVC`、`HEVC 10-bit`、`MPEG-2`、`VC-1`、`VP8`、`VP9`、`AV1`），并随设置持久化至 `transcode_hw_profile`。
2. **播放链路过滤与设备/编码扩展（Migration `018_delivery_trace_hw_info.sql`）**：
   - `delivery_traces` 新增 `device` 与 `codec` 列，并清理历史 `decision = 'direct'` 记录。
   - `DeliverLocal` 不再向 `delivery_traces` 写入本地 `direct` 串流记录，`GET /api/v1/delivery/traces` 默认排除 `direct`，转码播放写入具体 `device` 与 `codec`。

## Consequences & Invariants
- 保持 `delivery_traces` 5 条上限不变量不变，仅保留具有诊断价值的转码、代理与重定向轨迹。
- 关闭「开启硬件解码」时，转码固定回退纯软件模式（`transcode_backend = "software"`）。
