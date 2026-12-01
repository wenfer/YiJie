# yijie V0.3 RC 与 V0.4 需求和开发任务规划

| 项目 | 内容 |
|---|---|
| 版本 | 规划 r2（取代 r1） |
| 日期 | 2026-12-01 |
| 依据 | `PRD-yijie-v0.1.1.md`（已修订到 PRD r2）、`评审-yijie-V0.1-V0.4.md` 第 8 节决策记录、`开发计划-yijie-v0.1.md` 第 5 和 14 节台账、`验收报告-yijie-V0.1-2026-12-01.md` |
| 变更 | r1 → r2：V0.1—V0.3 合并为 **V0.3 RC** 统一验收；硬解矩阵扩展并按后端分级；插件权限采用方案 A（OS 级沙箱）；原盘、插件仓库源、第二批客户端移到 V0.5 |

## 1. 已定决策

| 编号 | 决策 | 决策人 |
|---|---|---|
| DEC-10 | V0.1—V0.3 合并为 V0.3 RC，统一验收，不再分版本补验收 | 需求方 |
| DEC-11 | 硬解适配“越多越好”，**仅限 Linux**：QSV / VAAPI / NVENC 保持 Must；RKMPP 在 V0.4 升为 Must；增加 V4L2 | 需求方 |
| DEC-20 | 部署平台限定为 Linux（Docker 与裸机，amd64 / arm64） | 需求方 |
| DEC-12 | 插件权限采用方案 A：OS 级沙箱强制执行 manifest 权限（取代 DEC-04 的“仅资源限额”降级方案） | 需求方 |
| DEC-13 | 复制方式不提供回滚；硬链接回滚 = 删除链接，移动回滚 = 移回原位 | 评审方代定 |
| DEC-14 | 官方提供 OpenList 桥接参考插件（关闭 OP-01），独立仓库、独立发布 | 评审方代定 |
| DEC-15 | FR / NFR 作为唯一需求编号；R 编号停用；文档版本统一用 r 编号 | 评审方代定 |
| DEC-16 | L2 扩展契约标记为 experimental，不承诺兼容性，直到 L1 冻结且有第三方插件在用 | 评审方代定 |
| DEC-17 | 配置导入导出与升级前备份合并为统一“备份包” | 评审方代定 |
| DEC-18 | 只支持以 **Jellyfin 服务器类型**添加；`/emby/*` 只是兜底别名，不承诺 Emby 协议 | 评审方代定 |
| DEC-19 | 核心 KPI 收敛为 4 个（P0/P1 兼容通过率、取流首字节 P50、200 个独立样本识别准确率、10 万条目 `/Items` P95）；其余改为观察指标 | 评审方代定 |

## 2. 版本结构

```mermaid
flowchart LR
  A["V0.1-V0.3 工程成果"] --> RC["V0.3 RC：口径修正 + 沙箱 + 外部统一验收"]
  RC --> G{"RC 门禁"}
  G -->|"通过"| V4["V0.4：首个可发布版<br/>OpenList + RKMPP/V4L2 + 兼容修补"]
  G -->|"不通过"| FIX["只修复，不开新功能"]
  V4 --> V5["V0.5：第二批客户端、仓库源、原盘"]
```

## 3. 硬件解码矩阵 r2（DEC-11）

**原则**：后端越多越好，但**只有实机验证过的后端才能对外宣称“支持”**。每个后端单独分级，未验证的后端不阻塞整体发布。

| 分级 | 含义 | 对外口径 |
|---|---|---|
| 已验证 | 指定参考硬件实机通过 TC-HW 用例 | 管理端标绿色“已验证”，文档列入支持清单 |
| 实验 | 探测与流水线已实现，但缺实机验证 | 默认关闭，管理员手动开启；管理端标“实验” |
| 规划 | 尚未实现 | 不出现在管理端 |

| 后端 | 平台 | 参考硬件（需采购或借用） | V0.3 RC | V0.4 | V0.5 |
|---|---|---|---|---|---|
| VAAPI | Linux，Intel / AMD | Intel N100（已有本机 VAAPI 通过记录）；AMD Ryzen 5000 / 7000 APU | **Must 已验证**（Intel + AMD 各一台） | — | — |
| QSV | Linux，Intel | Intel N100 / 12—14 代核显；Intel Arc A310（AV1 编码） | **Must 已验证** | AV1 硬编 | — |
| NVENC / NVDEC + CUDA 色调映射 | Linux，NVIDIA | GTX 1650 或 RTX 3050（含消费卡并发路数限制验证） | **Must 已验证** | AV1 硬编（RTX 40 系列） | — |
| RKMPP | Linux arm64，Rockchip | RK3588 开发板或 ARM NAS | 实验 | **Must 已验证**（RK3588 / 3588S）；RK356x 实验 | — |
| V4L2 M2M | Linux arm64，树莓派 4 等 | Raspberry Pi 4 | 规划 | **Should 实验**（官方已弃用，只做部分加速，明确标注） | — |
| Vulkan 互通 | Linux，AMD | 同 AMD APU | 随 VAAPI 一起验证 | AMD HDR 色调映射 | — |

**各后端的统一验收内容（TC-HW）**：

- 探测结果与实际能力一致；
- 解码 H.264 / HEVC / HEVC 10-bit / VP9 / AV1（以芯片能力为准）；
- 编码 H.264 / HEVC（AV1 视芯片而定）；
- HDR10 / HLG → SDR，杜比视界 P5 / P8 → SDR；
- 1080p HEVC 10-bit 转码 CPU 降幅 ≥ 50%；
- 强制让某个阶段失败后，能回退软解并发出告警；
- 达到并发上限时返回明确错误；
- 容器设备映射说明可复现。

> [!NOTE]
> 平台范围（DEC-20）：仅面向 Linux 部署（Docker 与裸机，amd64 / arm64）。

## 4. 插件沙箱设计（DEC-12，方案 A）

### 4.1 目标

manifest 声明的权限必须由 OS 强制执行，未声明的能力直接不可用，从而满足 SEC-03 和 NFR-08，并关闭 V0.1-SEC-04。

### 4.2 分层机制

| 层 | 机制 | 实现要点 | 内核或环境要求 |
|---|---|---|---|
| 进程隔离 | 独立进程、`no_new_privs`、`Pdeathsig`、清理环境变量、独立工作目录 | 已有部分实现，补全即可 | 任意 |
| 资源限额 | cgroup v2（CPU / 内存 / pids），不可用时退回 `prlimit` | 每个插件一个子 cgroup | 容器需开启 cgroup 委派；不满足时降级到 `prlimit` |
| 文件系统 | Landlock：只开放 manifest 声明的只读或读写目录，以及插件自己的数据目录 | 纯 Go 库 `go-landlock` | 内核 ≥ 5.13，且启用 Landlock LSM |
| 系统调用 | seccomp-bpf 白名单：禁止 `ptrace`、`mount`、`kexec`、`bpf`、raw socket 等 | 纯 Go 库（如 `elastic/go-seccomp-bpf`），保持静态编译 | 内核 ≥ 3.17 |
| 网络 | user 与 net namespace：插件只有 loopback；对外流量必须经核心提供的 **Unix socket 出站代理**。代理按 manifest 域名白名单放行，并复用 SEC-02 修复后的私网 / DNS / 重定向校验 | gRPC 本来就走 Unix socket，不受影响；SDK 提供已配置好代理的 `plugin.HTTPClient()`；其他语言用 CONNECT over Unix socket | 需要允许非特权 user namespace；容器内受 Docker seccomp 默认配置约束，需 PoC 验证 |

**启动方式**：Go 无法在 fork 和 exec 之间执行自定义代码，所以采用“自身再执行”的方式。核心以 `yijie sandbox-exec --policy <file> -- <plugin>` 启动一个辅助进程，由它建立 namespace、应用 Landlock 和 seccomp，然后 `execve` 插件二进制。这两项限制会在 `execve` 之后继续生效。

### 4.3 隔离等级与策略

| 等级 | 条件 | 默认行为 |
|---|---|---|
| 严格 | 上述五层全部可用 | 正常启用 |
| 部分 | 缺少网络隔离或 Landlock | **默认拒绝启用**；管理员可以对单个插件明确确认“降级运行”，系统写审计日志，插件页红色标注缺失的是哪一层 |
| 无 | 只有进程隔离和资源限额 | 同上，并在仪表盘持续告警 |

启动时探测宿主能力，在“插件”和“系统设置”页显示当前机器能达到的隔离等级，以及缺失项的修复建议（例如内核版本、容器参数）。

### 4.4 主要风险：NAS 内核碎片化

| 系统 | 典型内核 | 预计可达等级 |
|---|---|---|
| TrueNAS SCALE、Unraid 6.12+、飞牛 fnOS | 6.x | 严格（容器参数待 PoC 确认） |
| 群晖 DSM 7.x | 4.4 或 5.10（视机型） | **部分或无**：内核低于 5.13，没有 Landlock |
| 威联通 QTS 5.x | 5.10 前后（视机型） | 部分 |

应对：

- D45 先在五类系统上做 PoC，以实测结果为准，上表只是预估；
- 低内核环境不允许静默放行，必须由管理员逐个插件确认降级；
- 发布配套的 Compose / seccomp profile 示例，让容器能够创建 namespace。

## 5. V0.3 RC 任务（统一验收）

单位为人日，沿用开发计划 5.1 的口径。

| ID | 任务 | 依赖 | 完成标准 | 主责（协作） | 人日 | 本机工程/自动化状态（2026-12-01） |
|---|---|---|---|---|---|---|
| D33 | git 基线与发布流水线 | 无 | 初始化仓库并打 `v0.3.0-rc.1` 标签；CI 注入构建号；第三方许可清单（供 RK-04 使用） | OPS（BE） | 2—4 | **已落地**：`Makefile` / `.github/workflows/ci.yml` 注入 `GitCommit` / `BuildTime`（`0.3.0-rc.1`），新增 [THIRD_PARTY_LICENSES.md](file:///home/qiuyuan/vscode/新建文件夹/docs/THIRD_PARTY_LICENSES.md)（RK-04）与 `.gitignore`，初始化本地 git 基线并打 `v0.3.0-rc.1` 标签 |
| D43 | PRD 口径修正落地到代码 | PRD r2 | 复制方式不再提供回滚（DEC-13）；L2 在 UI 和文档中标注 experimental（DEC-16）；部署文档补充 Jellyfin 类型添加和 UDP 发现需要 host 网络的说明（DEC-18） | BE（FE） | 2—3 | **已通过**：[organize.go](file:///home/qiuyuan/vscode/新建文件夹/internal/organize/organize.go) 拒绝 `ModeCopy` 回滚并新增单测，[WatchOrganize.tsx](file:///home/qiuyuan/vscode/新建文件夹/web/src/pages/WatchOrganize.tsx) 隐藏 `copy` 回滚按钮；L2 在 UI/[plugin-sdk.md](file:///home/qiuyuan/vscode/新建文件夹/docs/plugin-sdk.md) 标注 `experimental`；[D01-jellyfin-protocol.md](file:///home/qiuyuan/vscode/新建文件夹/docs/D01-jellyfin-protocol.md)/[docker-compose.yml](file:///home/qiuyuan/vscode/新建文件夹/deploy/docker-compose.yml)/向导页补齐 `DEC-18` 说明 |
| D44 | 真实媒体样本库与质量补强 | 无 | 可解码样本库；200 个独立识别样本 ≥ 90%；pluginmgr / crypto / probe / telemetry / SDK 覆盖率 ≥ 50%；文件名解析 fuzz 测试 | QA（BE） | 6—9 | **单测与 Fuzz 已达标**：200 样本 `199/200 (99.5%)`；`FuzzParseFilename`（63,633 次）零崩溃；5 包覆盖率均 ≥ 50%（`pluginmgr` 51.2%、`crypto` 54.2%、`probe` 50.5%、`telemetry` 54.3%、`sdk/plugin` 70.3%）；待补真实片源片库资产 |
| D45 | 沙箱 PoC | 无 | 在 TrueNAS、Unraid、飞牛、群晖、威联通五类系统的容器中实测各层是否可用，输出等级表与容器参数 | BE/OPS（SEC） | 3—5 | **本机探针通过，待 5 类 NAS 容器实测**：[probe.go](file:///home/qiuyuan/vscode/新建文件夹/internal/sandbox/probe.go) 已在 `Linux 6.18.48` 实测通过 `strict`（Landlock ABI v7 / seccomp-bpf / userns+netns / cgroup2），待外部五类 NAS 容器实跑 |
| D46 | 插件沙箱实现 | D45 | `sandbox-exec` 辅助进程；namespace、Landlock、seccomp、cgroup；Unix socket 出站代理与域名白名单；能力探测与等级策略；SDK `HTTPClient()`；插件页展示 | BE（FE/SEC） | 15—25 | **已通过**：完成 [exec_linux.go](file:///home/qiuyuan/vscode/新建文件夹/internal/sandbox/exec_linux.go)（`yijie sandbox-exec`）、[proxy.go](file:///home/qiuyuan/vscode/新建文件夹/internal/sandbox/proxy.go)、[httpclient.go](file:///home/qiuyuan/vscode/新建文件夹/sdk/plugin/httpclient.go)（契约 `1.2`）、[manager.go](file:///home/qiuyuan/vscode/新建文件夹/internal/pluginmgr/manager.go) 降级拒绝/审计及前端展示；Chrome E2E 实测 5 层沙箱下运行 L1/L2 插件通过 |
| D47 | 沙箱渗透测试 | D46 | 越权读写目录、直连外网、访问私网、fork 炸弹、内存耗尽、`ptrace` 等用例全部被拦截；降级确认流程有审计日志 | SEC（QA） | 3—5 | **自动化渗透测试已通过**：[sandbox_pentest_test.go](file:///home/qiuyuan/vscode/新建文件夹/internal/sandbox/sandbox_pentest_test.go) 与 [l2_test.go](file:///home/qiuyuan/vscode/新建文件夹/internal/pluginmgr/l2_test.go) 实测越权读 `.master.key` / 越权写 / 直连回环与外网 / 私网与 `169.254.169.254` 重定向 / `ptrace` / `unshare` 全部拦截，且降级确认写入审计与告警 |
| D48 | 硬解实验室 | 采购到位 | Intel N100、Arc A310、AMD APU、GTX 1650 / RTX 3050、RK3588、树莓派 4 就位，形成可复用的 TC-HW 环境 | OPS | 2—3（不含采购周期） | 待硬件采购/借用就位 |
| D32 | 外部统一验收 | D33、D48 | 合并原 18 项：四客户端真机、Jellyfin 10.10.6 基准抓包、Docker 双架构、QSV / VAAPI / NVENC 实机（TC-HW）、10 万条目压测、恢复演练、DEC-01—19 签认、RK-04 法务意见 | QA/OPS（PO/SEC） | 沿用原估算，不重复计入 | 待外部真机/客户端/法务签认执行 |
| D49 | RC 回归与发布签认 | 以上全部 | 全量回归、RC 制品、已知限制清单、发布与回退包 | QA（PO） | 4—6 | 待 D32/D45 NAS/D48 外部项闭环后完成最终 RC 签认 |
| 小计 | | | 不含 D32 与采购周期 | | **37—60** |

**RC 门禁**：

- 四客户端在 P0 / P1 用例上分别达到 100% / ≥ 95%；
- QSV / VAAPI（Intel + AMD）/ NVENC 实机达到“已验证”；
- 沙箱在至少一种目标系统上达到“严格”，所有系统的等级都已探明并写入文档；
- 无 S0 或高危缺陷；
- 4 个核心 KPI 达标；
- 签认与 RK-04 已关闭。

## 6. V0.4 任务（首个可发布版）

| ID | 任务 | 依赖 | 完成标准 | 主责（协作） | 人日 |
|---|---|---|---|---|---|
| D37 | OpenList 桥接插件 | RC 沙箱 | 独立仓库；实现 L1 ListDir / GetPlayURL；在“严格”等级下运行；README 写明责任边界；amd64 / arm64 产物 | BE | 6—10 |
| D34 | 抓包分析与 `/socket` 决策 | D32 抓包资料 | 接口缺口清单；关闭 OP-02 | BE（QA） | 2—3 |
| D35 | WebSocket 会话（条件式） | D34 结论为需要 | KeepAlive、UserDataChanged、LibraryChanged、Sessions 推送；不做远程控制 | BE | 5—8（条件式） |
| D36 | 首批客户端兼容修补 | D34 | 抓包发现的缺口修复；补齐契约测试 | BE（QA） | 5—8 |
| D50 | RKMPP 转正 | D48 | arm64 jellyfin-ffmpeg；映射 `/dev/mpp_service`、`/dev/rga`、`/dev/dri`；RK3588 通过 TC-HW；RK356x 标为实验 | BE（OPS） | 8—12 |
| D51 | V4L2 后端（实验） | D48 | 树莓派 4 上 H.264 硬编和部分硬解；标注“部分加速、官方已弃用” | BE | 4—6 |
| D52 | 编码能力扩展 | D48 | Arc / RTX 40 上 AV1 硬编；AMD Vulkan HDR 色调映射；杜比视界 P5 / P8 各后端覆盖矩阵 | BE（QA） | 5—8 |
| D53 | 统一备份包 | 现有 cfgpkg 和升级备份 | 一个包里含数据库快照、脱敏配置和版本信息；导入时做版本与目标校验并要求重填凭据；升级前自动生成；UI 合并为一个入口 | BE（FE） | 3—5 |
| D54 | 10 人内测 | RC 制品 | 部署时长中位数 ≤ 15 分钟（观察指标）；收集反馈并决定 V0.5 的排序 | PO/QA | 3—5 |
| D42 | V0.4 回归与发布 | 以上全部 | 全量回归、硬解分级表、制品与发布 / 回退包 | QA/OPS（PO） | 6—10 |
| 小计 | | | | | **42—67**（D35 另加 5—8） |

**V0.4 门禁**：

- RC 门禁不回归；
- RKMPP 达到“已验证”；
- OpenList 插件在“严格”等级下全链路可播；
- 有 3 个 L1 插件在用，评估是否冻结 L1 契约；
- 内测首批客户端零 P0 缺陷。

## 7. V0.5 候选（依据内测反馈排序）

| 项目 | 说明 |
|---|---|
| 第二批客户端 | Conflux、Yamby、官方 Jellyfin 客户端 |
| 插件仓库源 | 社区插件达到 5 个以上后再做 |
| 原盘 ISO / BDMV | 关闭 OP-03 |
| PostgreSQL | 达到 PRD 5.7 的触发阈值后再做 |

## 8. 关键路径与首轮安排

```mermaid
flowchart LR
  D33["D33 git 基线"] --> D32["D32 外部统一验收"]
  D48["D48 硬解实验室（含采购）"] --> D32
  D45["D45 沙箱 PoC"] --> D46["D46 沙箱实现"] --> D47["D47 渗透测试"] --> D49["D49 RC 签认"]
  D44["D44 样本与质量"] --> D49
  D43["D43 口径修正"] --> D49
  D32 --> D49
  D49 --> V4["V0.4 任务"]
```

**关键路径预判**：沙箱（D45 → D46 → D47，合计 21—35 人日）和硬件采购是 RC 的两条最长链。

**本周可以立即启动**：

1. D33 初始化 git；
2. D45 沙箱 PoC；
3. D48 提交硬件采购单；
4. D43 / D44 并行推进。

## 9. 风险

| 编号 | 风险 | 等级 | 应对 |
|---|---|---|---|
| RK-V4-01 | 群晖、威联通内核过低，沙箱只能达到“部分”或“无” | 高 | D45 实测；在低内核环境强制要求逐插件确认并审计；文档写明不同系统的隔离差异 |
| RK-V4-02 | 硬件采购和借用周期拖慢 RC | 高 | 本周提交采购单；优先借用社区和内测用户的设备；未到位的后端保持“实验”，但 Must 三项必须到位 |
| RK-V4-03 | 沙箱破坏现有插件（直连网络被拦截） | 中 | SDK 提供默认带代理的 HTTPClient；示例插件和 OpenList 插件先完成迁移；契约版本升到 1.2 并在 manifest 中声明 `sandbox` 字段 |
| RK-V4-04 | 外部验收再次延期 | 高 | RC 门禁是硬性门禁，不通过就不开 V0.4 新功能 |
| RK-V4-05 | NVIDIA 消费卡并发路数限制影响多路转码 | 低 | 探测并显示并发上限；文档说明 |

本规划为工程计划，估算为区间值，置信度偏低，D45 PoC 和 D48 采购完成后需要复估；涉及合规的内容（RK-04、OpenList 插件、L2 下载能力）请结合法务意见确认。
