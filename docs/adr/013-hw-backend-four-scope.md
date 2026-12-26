# ADR-013: 硬件解码后端收敛为 QSV / VAAPI / NVENC / RKMPP（移除 V4L2 与 OMX）

## Status
Accepted（2026-12-26 用户拍板确认，重申 2026-12-01 硬解范围拍板；收窄 ADR-008 的后端枚举范围）

## Context
- 2026-12-01 用户拍板：硬件解码对标 Jellyfin，只做 Linux 后端 QSV / VAAPI / NVENC（Must）+ RKMPP（Should），内置 `jellyfin-ffmpeg`；明确 **V4L2 / AMF / VideoToolbox 不做**。
- 提交 `9675d37` 新增了 `v4l2`（V4L2 M2M）与 `omx`（海思/麒麟 OpenMAX IL）候选探测、实测矩阵与转码阶梯，仅在默认关闭的 `EnableExperimentalHWBackends` 后做部分门控，且 `DiscoverHardwareCandidates` 不受该开关过滤（评审 R-G17 / 政策 G-05）。
- 技术可持续性核查：
  - `omx` 依赖厂商私有 `h264_omx_dec` / `hevc_omx_dec` 等非主线解码器符号，官方内置 `jellyfin-ffmpeg7` 并不提供，OpenMAX IL 亦已被行业主流淘汰；
  - `h264_v4l2m2m` 被 FFmpeg 上游标记为弃用方案，且实现仅覆盖部分 H.264 编码加速，无通用硬解闭环，增加 ARM 板卡探测噪音与维护面。

## Decision
1. **支持后端白名单固定为 6 个配置值**：`software`、`auto`、`vaapi`、`qsv`、`nvenc`、`rkmpp`。其中后端能力仅收敛于四硬解后端：**VAAPI（主基线，verified）、QSV、NVENC、RKMPP**。
2. **彻底移除 `v4l2` 与 `omx`**：
   - 删除 `probe.go` 中 `/dev/hi_vdec`、`/dev/video10~12` 候选发现、`HardwareResults` 中的 V4L2 卡片（固定返回 4 个后端状态）、`verifyBackendReal` / `RunHardwareBenchmark` / `probeBackendCodecMatrix` 中对应分支及 OMX 专用辅助函数；
   - 删除 `transcode.go` 中 `omx_decode` 阶段、`h264_v4l2m2m` 编码器参数与相关设备解析分支；
   - 设置接口 `POST /api/v1/system/playback/settings`（`handlers_system.go`）对 `transcode_backend` 增加白名单校验，非法值直接返回 400，不再静默入库；
   - `buildBackendLadderForRequest` 将 `default` 仅保留给显式 `"auto"`（改为 `case "auto":`），**未知或已移除的后端名一律回退 `["software"]`**，杜绝老配置残留 `"v4l2"` 在升级后静默落入 `auto` 意外触发硬解；
   - 前端 `PlaybackProbe.tsx` `isHardwareBackend` 与 `docs/hardware-decode-guide.md` 同步收敛。
3. **`EnableExperimentalHWBackends` 开关保留**：继续作为 QSV / NVENC / RKMPP 实验通道的门控（VAAPI 与 software 不受此限），不随 V4L2/OMX 删除而取消。ADR-008 中「默认枚举全部 5 个后端」表述由本 ADR 更新为 4 个后端。

## Consequences & Invariants
- 未显式开启实验开关的用户默认路径（software / VAAPI）完全不变；存量配置若曾手动写入 `v4l2`/`omx`，运行期安全回退 `software`，下次保存设置时提示改为白名单值。
- 不再支持海思/麒麟 OpenMAX IL 与通用 V4L2 M2M 加速；相关硬件可继续使用软件转码。
- 新增 `internal/transcode/backend_scope_test.go` 锁定移除后端与未知后端的软解兜底不变量，`probe_test.go` 锁定 4 后端返回数量。
