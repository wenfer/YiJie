# 《评审意见书》—— yijie 项目设计文档与开发实现评审

- **文件编号**：YJ-REV-2026-1226
- **评审日期**：2026-12-26
- **评审组织**：项目评审专家团（沈度衡 主理签发；李守则 / 梁栋材 / 钱可衡 / 汪涌金 四线独立评审）
- **送审基准**：Git HEAD `3f7e885`（分支最新提交 `fix(security,strm,library,plugins,web): harden webhooks/SSRF/CSRF...`）
- **【执行方式】** **团队编排**（已建正式团队 `yijie-design-code-review`；四位评审师以独立 Agent 各自出报告并落盘原文；跨成员信息全部由主理人中转，Phase 2 并行 → Phase 3 串行接收 Phase 2 原文 → Phase 4 串行接收概算核定值 → 主理人独立裁决汇编）。因评审对象为软件项目而非政府投资基建项目，团队按四线框架映射为：**政策线＝红线/安全/决策一致性；技术线＝内核架构与实现一致性；概算线＝资源预算/复杂度与技术债/整改人日概算；经济线＝质量经济性/可靠性/交付与灾备风险**。未套用基建定额或投资文号。

---

## 一、项目基本情况

| 项目要素 | 内容（来源标注） |
|---|---|
| 项目名称 | `yijie`（当前文档与界面广泛写作 `YiJie` / `YiJie（亦界）`，与早期拍板命名存在分歧，见 M-05 之外的品牌决策项 G-17） |
| 产品定位 | 面向 NAS（Linux / Docker，amd64 / arm64）的「单二进制 + SQLite + 内嵌 React 双面应用」声明式媒体内核：本地整理、云端虚拟源/`.strm`、四槽沙箱插件、统一交付引擎、Jellyfin 兼容与内置 Web 影院/运维台（`docs/CONSTITUTION.md` §1） |
| 代码规模 | 非测试 Go：**119 文件 / 69,505 行**；测试：**39 文件 / 14,441 行**（测试/源码 = **20.78%**）；前端 `web/src`：约 **24,495 行** TS/TSX（主理人与概算线独立脚本复核一致） |
| 数据库规模 | 23 个迁移 SQL（全部可被 Python `sqlite3` 正常执行），共 **39 张用户表、117 个索引（68 显式 + 49 autoindex）**（概算线实测统计） |
| 插件与协议 | `yijie.plugin.v2` 四槽契约（Catalog / Storage / Resolver / Transfer），gRPC over UDS + **JSON codec**（非 protobuf 二进制，手写 `ServiceDesc` + 1,490 行 SDK struct，对应 340 行 `plugin.proto`）；Jellyfin 对外版本 `12.4.0`（`internal/config/config.go:18`） |
| 设计基准文件 | `AGENTS.md`、`docs/CONSTITUTION.md`、`docs/KERNEL_ARCHITECTURE.md`、`docs/adr/001~010`、`docs/jellyfin-protocol.md`、`docs/plugin-v2-sdk.md`、`docs/recovery-guide.md` |
| 早期用户拍板基准（2026-12-01 项目记忆） | ① 唯一命名小写 `yijie`，不带中文别名；② Jellyfin 对外报 `10.10.x`；③ 单用户受信（读媒体不做目录隔离，但**整理/回滚写越界与 strm 临时文件写越界不豁免**）；④ 硬解仅 QSV/VAAPI/NVENC + RKMPP，不做 V4L2/AMF/VideoToolbox；⑤ 直放优先、转码兜底 |
| 验证环境受限 | **本机未安装 Go 工具链**（`go build` / `go test` / `go vet` / `make contract-test` 均未执行）；已执行前端只读类型检查 `./node_modules/.bin/tsc --noEmit` **通过（0 错误）**。全程未修改任何源码，仅新增 `docs/review/2026-12-26/` 评审归档文件 |

## 二、受理判定

- **受理类型判定：正式受理（静态评审）**。送审仓库代码、ADR、设计文档齐全，四线评审均独立完成并留档完整原文。
- **资料缺失与边界说明（不臆测填充）**：
  1. 早期《PRD-yijie-v0.1.1.md》《需求梳理》《开发计划》及 DEC 系列记录**已不在当前工作树**（仅存于 Git 历史，最后见于提交 `1183188`/`ffbf293`），本次以仓库现行 `CONSTITUTION.md` / `AGENTS.md` / `docs/adr/` 与项目长期记忆中的用户拍板记录为决策对照基准。
  2. `wenfer/YiJie-plugins` 外部插件仓、GitHub 远端分支保护设置不在本地仓库内，未作远端事实假定。
  3. Go 编译、单测、`-race` 竞态、契约测试与 RSS 实测无法在本环境执行，列入第九节「复审必须补交的实测证据」，不以静态推演冒充实测结论。

## 三、评审结论（主理人签发）

> ## 最终评审结论：**不予通过**
> **一句话理由**：当前 HEAD 存在 **19 项跨线去重后的重大问题**，同时突破沙箱零绕过、凭据不明文日志、单一事实来源、网盘风控预算与「测试通过方可交付」五条硬红线，且 CI 禁测、`docker-ghcr.yml` 在零测试下自动把每次 main 提交发布为 `:latest` 并触发用户数据库迁移，若直接交付将持续把数据错乱与覆盖风险注入存量用户库；须完成阻断项整改、落实 3 项用户拍板事项并重建测试发布门禁后，重新申请复审。

| 评审线 | 分线结论 | 原始问题统计 | 核心阻断理由 |
|---|---|---|---|
| 红线、安全与决策一致性（李守则） | 不予通过 | 重大 5 / 一般 9 / 优化 5 | 插件 manifest 自我授权绕过沙箱降级、市场无签名且镜像重写索引、`Intake` 备选路径可覆盖用户已有文件、插件日志/last_error 明文泄露凭据、Jellyfin 12.4 无 ADR 偏离拍板 |
| 内核架构与实现一致性（梁栋材） | 不予通过 | 重大 8 / 一般 11 / 优化 5 | Episode 串集与 `series_id` 投影错误、裸投影 item 顶替扫描 item、`user_work_state` 双轨丢状态、watch 表名写错致本地入库失效、先删盘后提交 DB、事件风暴与订阅误 fulfill |
| 资源预算、复杂度与整改概算（钱可衡） | 不予通过 | 重大 3 / 一般 5 / 优化 3 | RateBudget 绕过/零请求 `RecordSuccess` 清退避/轮询塌缩 36 倍、14 处外部 RPC 无超时永久锁死 job 与插件锁、SQLite 页缓存与无界缓存致内存预算失控（静态推演 RSS 300–700MB） |
| 质量经济性与交付风险（汪涌金） | 不予通过 | 重大 3 / 一般 6 / 优化 3 | CI 明令禁测且独立 workflow 直推 `:latest`、本地 `make test`/`contract-test` 假门禁（embed 失败 + Episodes 只查 200）、统一备份 >256MB 导出成功但恢复预检必败 |
| **主理人合并裁决** | **不予通过** | **去重后：重大 19 / 一般 17 / 优化 5**（另吸收跨线重复一般项与优化项） | 跨线重叠已去重，跨线定级冲突已由主理人裁决（见第四节开头裁决说明） |

**同时必须如实肯定的基础（不是推倒重来）**：四线一致确认项目「骨架方向对、部分底座实现严谨」——`source_kind` 三值（`local/virtual/live`）在 CHECK 约束与代码中严格收敛；四槽 RPC 名称在 proto / SDK / 适配器中完全一致并真实接入 discover、Delivery 与 Reconciler；全仓唯一媒体流代理在 `internal/delivery/engine.go:959`，无 `httputil.ReverseProxy`，SSRF Guard 被广泛复用；5 层沙箱本体（`sandbox-exec`、Landlock、seccomp BPF、netns、UDS 白名单代理）实现与渗透测试质量高；Zip Slip / 备份解压 / AES-GCM / bcrypt / Cookie 会话 / CSRF / 整理回滚目录越界防护扎实；Web Cinema 与 Console 双 Shell 路由隔离清晰，`tsc --noEmit` 零错误；未内置资源站爬虫、BT/PT 协议栈或网盘私有客户端，LiveTV 未做录播/重型 EPG。**本次不予通过针对的是核心数据不变量缺陷、沙箱降级/供应链缺口与发布门禁失守，而非否定整体架构路线。**

---

## 四、问题清单（主理人去重、裁决后三张分级表）

**主理人关键裁决与跨线口径修正（裁决留痕）**：
1. **`organize_watch_dirs` 表名错误（技术 M-06 = 政策 G-04）**：安全方向虽 fail-closed（不扩大越权），但直接使 ADR-007 监控目录本地下载自动入库主链路失效，且现有测试真路径调用 0 次 → **裁决升级为重大问题 M-11**。
2. **先删磁盘后提交 DB 与入库非幂等（技术 M-07 + 政策 G-08）**：政策线从越界安全视角列一般，技术线从原子性/数据不可逆视角列重大 → **裁决按数据不可逆后果定为重大 M-12**；政策 O-2（恢复先在线 Import 后重启整库替换互覆）并入重大 M-19。
3. **插件手动升级权限扩张不确认（政策 G-01）**：与政策 M-02 供应链信任链同属插件升级入口 → **合并进重大 M-02**（对应概算项 B1-2 本就包含 G-01，保持概算与人日不变）。
4. **健康检查假绿（经济 G-03 部分）**：与概算 M-03 RPC 无超时锁死构成「挂死不自愈」闭环 → **健康检查部分并入重大 M-15**；事件丢弃与 trace 部分归入一般 G-07/G-16。
5. **概算线 M-01「内伤 A」触发频率修正（主理人复核）**：概算线原文称「同一虚拟源因探测不出 codec 每 5 分钟重复选中并清退避」。主理人核对 `internal/kernel/enrichment.go:96,207`：该 Work 完成后会置 `enrichment_state='enriched'`，**同一 Work 不会每 5 分钟反复选中**；但**每批新入库或 failed 重试的虚拟作品富化**时，`localSourceProber.ProbeSource`（`main.go:561-563`）对非本地源**零网络调用返回 `(nil, nil)`**，随后 `enrichment.go:186-188` 仍调 `RecordSuccess` 无条件清空同 `ProviderID` 桶 `backoffUntil`（`ratebudget.go:292-298`）。**修正频率表述但不改重大定性（M-14）**。
6. **删测试与现存 bug 的因果关系（采纳经济线 A/B/C 分级）**：`59db22d` 删测（测试行数 24,072 → 12,419，当前回升至 14,441；Test 函数 216 → 135，净减 37.5%）确实移除了 RSS ≤300MiB、Web 进度保护 `user_work_state` 等关键断言（A 类）；但部分重大 bug（如 `Intake` `altPath` 覆盖、Episode `LocalKey` 串集——旧 `m2_test.go` 夹具 Series 未设 `LocalKey`）**旧测试同样不能触发**，属设计/夹具盲区而非单纯「删测删出了 bug」。意见书不夸大因果，按真实证据归责。
7. **跨线小口径更正**：周期调度任务数采信概算线复核的 **10 个**（`cmd/yijie/main.go:379-467` 共 10 次 `Register`，主理人已核对）；技术线正面第 5 条的「11 项」按 10 个周期 job 修正；测试前 `make test`/`make contract-test` 干净克隆失败为**基于 Go embed 语义的确定性静态推演**（本机因存在未跟踪 `web/dist` 不复现），尚未在干净环境实测。

### 4.1 重大问题表（19 项，全部闭环后方可申请复审）

| 编号 | 问题描述与核心实证（文件:行号） | 依据（文件+条款 / ADR / 拍板 / CWE） | 影响 | 整改建议（批次映射） |
|---|---|---|---|---|
| **R-M01**（政策 M-01） | **插件 `allow_degraded` 自我授权降级沙箱 + `helperBin` 空回退裸启动**：`sdk/pluginv2/manifest.go:92` 允许包内声明 `allow_degraded`；`internal/pluginmgr/manager.go:366-369` 使其替代管理员确认，`manager.go:871-880` 传入启动策略，`manager.go:1312-1319` 在 `degradedOK` 时放行空 `helperBin`，最终落入 `manager.go:972-981` 裸 `exec.Command`（仅 prlimit 或无，无 netns/Landlock/seccomp） | `AGENTS.md` §3（严禁绕过 5 层沙箱启动路径）；`CONSTITUTION.md` 公理 4；CWE-250 / CWE-693 | 非 strict 宿主机上恶意或被篡改插件无需管理员同意即脱离网络命名空间与文件系统隔离运行 | 删除 manifest `allow_degraded` 自动放行；降级许可仅由管理员显式确认并持久化；非测试场景移除裸 `exec.Command` 回退，沙箱不可用 fail-closed（**B1-1**） |
| **R-M02**（政策 M-02 + G-01） | **插件市场无独立签名 + 镜像前缀重写索引 + 允许 HTTP + 手动升级不确认权限扩张**：`marketplace.go:646-657` 索引用 `applyMirrorPrefix` 拉取且无签名，`:933-955` 资产与 `:878-885` 期望 SHA256 同源；`:218-234` 允许 `http://` 源；手动升级 `blockPermissionEscalation:false`（`marketplace.go:439`）只记录事件不阻断，`manifest.go:264-278` 允许 `/etc` 类路径与 `network_domains:["*"]` | `CONSTITUTION.md` 公理 4（零信任最小权限）；`AGENTS.md` §3；CWE-494 / CWE-353 / CWE-269 | 镜像代理或链路 MITM 同改索引与 SHA256 即可投毒插件二进制；手动升级静默放大沙箱读写与出站权限 | Ed25519/minisign 独立验签（固定公钥）；镜像前缀只作用于资产下载、不改写索引 URL；强制 HTTPS；手动升级返回权限差异并要求显式确认，收紧系统路径黑名单（**B1-2**） |
| **R-M03**（政策 M-03） | **Local Intake 备选路径不循环判存且落盘非 NOREPLACE，可覆盖用户已有文件**：`internal/organize/intake.go:329-339` 仅算 1 个 `sha256(src)[:8]` 备选名，`altPath` 存在且非同一 inode 仍 `return altPath, false, nil`；随后 copy 模式 `atomicCopyFile` 内 `os.Rename` 覆盖（`organize.go:1223-1224`），move 模式 `os.Rename(src, final)` 覆盖（`intake.go:145-152`） | `CONSTITUTION.md` 公理 3（原始媒体只读、原子可逆）；2026-12-01 信任模型边界（整理写越界不豁免）；CWE-73 / CWE-367 | 同名多版本与哈希标签碰撞时，静默不可逆覆盖目标库内另一份不同媒体文件 | 循环递增候选并逐个判「不存在或 SameFile」；落盘用 `renameat2(RENAME_NOREPLACE)` 或 `O_EXCL` 占位；补冲突覆盖回归测试（**B1-3**） |
| **R-M04**（政策 M-04） | **插件运行日志、启动错误摘要与 `last_error` 脱敏不完整**：`manager.go:1550-1556` `rp.logs` 直接存原文并经 `handlers_strm_plugins.go:617` 返回 `GET /api/v1/plugins/{id}/logs`；`summarizeStartupErrorLog`（`manager.go:1117-1142`）拼原始行入 API 错误；`markPluginError`（`:1285-1288`）只调 `RedactSensitive`，其正则（`telemetry.go:22`）漏 `key=` 等参数且不剥路径 token | `AGENTS.md` §3（凭据严禁明文日志/错误）；`ADR-002` / `ADR-003`；CWE-532 / CWE-209 | 插件打印带签名直链/Cookie/Token 时，经运维日志接口、错误响应与 DB 长期明文外泄 | 日志写入内存前统一走 `RedactURLsInText(RedactSensitive(...))`；`markPluginError` 与启动 error 同标准脱敏；补脱敏测试（**B1-4**） |
| **R-M05**（政策 M-05，★含用户拍板） | **Jellyfin 基线由拍板 `10.10.x` 升至 `12.4.0` 无 ADR、无用户确认留存**：`config.go:18` `JellyfinVer="12.4.0"`（commit `490166a`），`docs/jellyfin-protocol.md:7` 将 `/emby/*` 降为可选别名，`docs/adr/` 无对应 ADR | `AGENTS.md` §5（Jellyfin 外部契约改动须先有 ADR）；`CONSTITUTION.md` §2 规则 2；2026-12-01 用户拍板 `10.10.x` | 大版本路由与能力探测变化可能影响 Infuse/VidHub 等兼容；用户原始拍板被无声覆盖 | **提请用户拍板**：确认 12.4.0 或回退 10.10.x；补 ADR 与客户端兼容矩阵，补入架构文档索引（**B1-5**，1~6 开发人日差异取决于是否回退） |
| **R-M06**（技术 M-01） | **Episode 继承 Series `LocalKey` 致多集合并成同一 Work（串集）**：`series_subscribe.go:104-112` 与 `reconciler.go:894-902` 把 `seriesWork.CanonicalKeys` 原样赋给 Episode；而 Series `LocalKey` 在 `workgraph_sync.go:98` 与 `organize.go:727` 非空；`workgraph.go:477-480` 按 `kind + local_key` 查重**不带 season/episode**，`:326,334-337` 直接命中 E01 并覆盖标题 | `CONSTITUTION.md` 公理 1；`AGENTS.md` §2；`ADR-001`/`ADR-004` | 多集追更/整季转存后多集源全挂到同一个 Episode Work，其余集缺失、标题互覆 | Episode `LocalKey` 按 `(seriesKey, season, episode)` 独立派生；`local_key` 查重附季集号；禁 `epNum=0` 非季源合并；补 E01/E02 不同 ID 测试与存量拆分（**B2-1**） |
| **R-M07**（技术 M-02） | **Episode 父级模型读写矛盾，投影 `series_id`/`season_id` 系统性写错且不自愈**：写入方全把 `ParentWorkID` 设为 Series Work ID（`workgraph_sync.go:69-94` 等），`workgraph.go:353` 却按 Season 中间层解析；`ensureProjectedItemTx`（`workgraph.go:893-906`）把 Series item 当 season，将其 `parent_id`（实为 `libraryID`，`library.go:1279` 一带）写成 `series_id`；已有 item 分支（`:871-884`）从不修正层级列 | `CONSTITUTION.md` 公理 1；`KERNEL_ARCHITECTURE.md` §2；`docs/jellyfin-protocol.md` | 经投影挂载的剧集在 Jellyfin `/Shows/{id}/Episodes`（`handlers_items.go:547` 查 `m.series_id=?`）与 Web 详情（`handlers_library.go:600`）集体查不到；契约自检因只查 HTTP 200 而不报警 | 统一采用 `Series→Episode` 两层契约并修正投影逻辑（或全写入方建 Season，二选一并落 ADR）；迁移修复存量 `series_id/season_id` 并在 UPDATE 分支校准（**B2-2**） |
| **R-M08**（技术 M-03 + G-08） | **`MountSource` 裸投影 item 顶替扫描 item 并清零技术参数；扫描同步绕开 WorkGraph 直写 SQL**：`workgraph.go:648-655` 先建随机 `itm_` 裸 item 再匹配已有 `sourceID`（`:661-676`），随后改挂 `item_id`（`:716-748`）并在 `:769-770,801-820` 清理删除旧 item；UPDATE 分支（`:731-740`）无条件覆盖未传 codec/width/bitrate，`priority=0` 强改 100（`:599-602`）；`workgraph_sync.go:206-210` 非事务直改 SQL 强制 `health_state='healthy'` 且吞错；`organize.go:768-780` 只传 container/size 再 `_, _` 补丁更新旧 item | `CONSTITUTION.md` 公理 1、公理 3；`AGENTS.md` §2（WorkGraph 统一入口） | 带海报/NFO/层级的真实扫描条目被裸 item 替代或并存（幽灵重复条目），已探测技术参数被清零，故障源被误复活 | 命中已有 source 优先保留其 `item_id`；先关联已有扫描 item 再考虑建投影；技术参数非零/字段掩码更新，`priority` 仅 INSERT 默认；删除 `workgraph_sync.go` 与 `organize.go` 平行补丁，统一走 `MountSource` 事务（**B2-3**） |
| **R-M09**（技术 M-04） | **`user_work_state` 与 `user_item_data` 双事实源互写、非事务吞错且并发丢状态**：`workgraph.go:1249-1276` 写 `user_work_state` 后 `_, _ =` 镜像所有同 work item 的 `user_item_data` 且全字段覆盖；Jellyfin 一次进度上报写 `user_item_data` 再读回镜像最多 3 次写（`handlers_playback.go:1686-1843`）；Jellyfin/ Web 读路径大面积仍读旧表（`handlers_items.go:271,325,342,404...`），详情用「谁非零用谁」合并（`handlers_library.go:523-551`）无法表达取消收藏 `0`；`setFavoriteFlag`/`setPlayedFlag` 不持锁且两端 `playMu` 不同（`:1764-1813`） | `AGENTS.md` §2、§4；`CONSTITUTION.md` 公理 1（进度收藏不丢） | Web 与 Jellyfin 端收藏/进度互相覆盖回跳、取消收藏失效、多 item 关联时镜像部分失败，SQLite 写放大 | 定唯一写入口并在单事务内写 `user_work_state`，读路径全部改 JOIN `user_work_state`；提供字段级 patch/单列更新替代先读后全量写；迁移收敛旧表后停止双写；补并发竞态测试（**B2-4**） |
| **R-M10**（技术 M-05） | **native `sync_mode='virtual'` 产出无父孤立 Episode，全量同步从不卸载远端已删源**：`virtual_mount.go:739-746` `mountVirtualEntry` 建 Episode 不传 `ParentWorkID` 也不建 Series，`LocalKey` 为单文件 `virtual:...`（`:737`）；全量 BFS `syncVirtualMountNative`（`:433-662`）只逐个挂载，不对 `seen` 做差集软卸载，`unmountByProviderRef` 仅增量 `ChangeOpDelete` 调用（`:484`），而扫描排除 `virtual://`（`library.go:677`） | `CONSTITUTION.md` 公理 3、公理 5；`ADR-010`（双模式一致性） | 在线虚拟模式剧集无剧级归组、无法追更；远端删除或漏推删除事件后条目永久假健康 | `mountVirtualEntry` 按剧名/年份/TMDB 归组 Series 并传 `ParentWorkID`；全量完整无截断遍历结束后对差集 `UnmountSource(hard=false)` 并发事件（中断/风控严禁差集清理）（**B2-5**） |
| **R-M11**（技术 M-06 = 政策 G-04，主理人升级） | **本地 Intake 查询不存在的表 `organize_watch_dirs` 并静默吞错**：`internal/organize/intake.go:217` 写 `SELECT source_path, target_root_path FROM organize_watch_dirs` 且 `if err == nil`，真实表名为 `watch_dirs`（`migrations/001_init.sql:184`）；导致 watch 目录不在 `cfg.MediaDirs` 时 `intake.go:40-44` 授权根校验拒绝；现存测试 `IntakeLocalFile` 直接调用 **0 次**（仅 fake） | `ADR-007` §2（授权根含监控整理目录）；`AGENTS.md` §2 | 管理员未额外手配 `MediaDirs` 时，监控下载完成后 hardlink/copy/move 本地入库全部报错失败 | 改查 `watch_dirs`（核对实际列名与 `enabled` 条件），SQL 错误记录日志/返回，禁止静默吞错；补真实 `IntakeLocalFile` 测试（**B1-6**） |
| **R-M12**（技术 M-07 + 政策 G-08） | **删除与入库外部副作用先于 DB 记账，失败不可回滚且不幂等**：`library/delete.go:103-184` 先删磁盘目录/视频/sidecar，`187` 行才提交 `deleteItemsTx`（失败则文件没了 DB 仍健康且无事件）；`reconciler.go:699-735` 先外部 `SubmitTransfer` 成功后 INSERT `acquisition_tasks`；`completeAcquisitionArtifacts`（`:894-1004`）逐个 move/复制中途失败不记子项进度，重试时前项源已移走导致 `os.Stat` 永久失败 | `CONSTITUTION.md` 公理 3（原子、幂等、可回滚）；`ADR-007` | DB 瞬时故障即造成不可逆原始文件丢失但库里仍显示可播；转存产生远端孤儿任务与重复提交；`move` 入库失败重试永久卡死 | 删除改「先移入同盘隔离暂存目录/事务内标 deleting + outbox → 提交 DB → 异步清理，失败移回」；转存先落 `submitting` 任务与幂等键再调外部；artifact 落逐条子状态，重试跳过已成功项并识别已在目标路径文件（**B1-7**） |
| **R-M13**（技术 M-08） | **事件无防抖 + 状态不变也发事件 + 手动待确认订阅反复重解析，且订阅 fulfill 与集数判定失真**：`scheduler.go:168-198` 对触发消息立即 CAS、运行中事件直接丢、无 debounce；`reconciler.go:1224-1253` 不判 `prev==next` 每次 UPDATE 并发 `TopicIntentChanged`；`series_subscribe.go:93-96` 连 `awaiting_confirm` 也强转 `resolving` 重调全部 Resolver（`adapters.go:87-128` 串行扇出）；`fulfillOpenIntentsForWork`（`reconciler.go:337-349`）任一源可播即 fulfill 剧集订阅；未知集数 fallback `[]int{1}`（`series_subscribe.go:456`） | `CONSTITUTION.md` 公理 2、公理 5；`ADR-004`；`AGENTS.md` §2 | 对上游 Resolver 插件形成请求风暴与网盘风控诱因；反复覆盖用户正在确认的手动候选；剧集部分可播即停止追更，未知集数永远只追 E01 | 调度器事件加 debounce 与 dirty 补跑标记；`updateIntentState` 状态与原因不变不写不发事件；`awaiting_confirm` 未过期不重解析；订阅按期望集缺口 fulfilled；未知集数先触发元数据富化，去掉 `[1]` 兜底（**B2-6**） |
| **R-M14**（概算 M-01，含主理人频率校准） | **RateBudget 覆盖缺口 + 零请求 `RecordSuccess` 清真实退避 + 轮询吞吐塌缩**：① `ResolveStream`（`adapters.go:50`→`manager.go:1810-1822`）与 `ResolveCandidates`（`adapters.go:121`→`manager.go:1826-1838`）完全不经 RateBudget；手动浏览 `ListDir`（`handlers_strm_plugins.go:531-534`）绕过；② `enrichment.go:161,186-188` 对虚拟源空探测（`main.go:561` 返回 `nil,nil`）调 `RecordSuccess` 清空 `backoffUntil`（触发条件经主理人校准为**每批富化中的新/失败虚拟 Work**，非同一 Work 每 5 分钟重复）；③ `PollActiveAcquisitions`（`series_subscribe.go:402-410`）紧循环非阻塞 `Allow`（`reconciler.go:766`），Burst=1、0.6 QPS 下每 60s 实际只成功轮询约 1 个任务 | `CONSTITUTION.md` 公理 5（网盘风控保护是一级约束）；`AGENTS.md` §2 | 解析请求裸奔叠加真实风控退避被内核假成功清掉，触发网盘账号限流乃至封禁（不可逆）；转存状态查询效率缩水约 36 倍导致用户误判卡死重复提交 | 限速收口到 `Manager` 的 ResolveStream/ResolveCandidates/ListDir 全入口；无真实上游请求禁止调 `RecordSuccess`；轮询改带 ctx 超时的阻塞 `Wait` 消费令牌（**B2-7**，B2-10 退避序列校准紧随） |
| **R-M15**（概算 M-03 + 经济 G-03 健康检查部分） | **14 处外部 gRPC `Invoke` 无超时 + 调度无 deadline，挂死永久锁死任务与插件锁且健康检查假绿**：`sdk/pluginv2/client.go:48~142` 14 处 `conn.Invoke` 均无内置超时，`PluginTimeoutSec` 只在 Delivery 生效（`engine.go:835`）；`scheduler.go:232,259` 用无 deadline 进程 ctx 执行 job；`virtual_mount.go:390` 仅 `WithCancel` 且 `:424` 持插件互斥锁。挂起后 `/System/Ping`（`server.go:451-455`）仍无条件 200，Docker HEALTHCHECK（`deploy/Dockerfile:51`）保持 healthy | `CONSTITUTION.md` §1 完整可靠内核；`ADR-002` 沙箱故障隔离目标；可用性工程准则 | 单次插件半开连接即永久卡死周期任务或某网盘全部同步，Docker 不会自愈，只能人工发现并重启进程（MTTR 数小时~数天） | SDK client 或 `Manager` 调用层统一按 RPC 类型设默认超时并合并调用方 deadline；Scheduler `executeHeld` 为每个 job 注入 `timeout` ctx（或最大执行时限+看门狗）；增加深度健康检查端点供 Docker HEALTHCHECK 探测调度心跳与插件锁积压（**B2-8**） |
| **R-M16**（概算 M-02） | **常驻内存预算失控，突破「百 MB 级」与旧测试 NFR ≤300MiB 红线**：`internal/db/db.go:78-85` `cache_size(-32000)`（31.25 MiB/连接私有页缓存）+ `MaxOpenConns(16)`/`MaxIdleConns(8)` → 8 热连接 **250 MiB**、16 满配 **500 MiB**（与 OS page cache 双缓存）；Delivery `e.cache` 无条数上限且 key 含 UA（`engine.go:120,921-957,1322`）；Web VTT 缓存 32 条 × 单字幕上限 10MiB（`handlers_player.go:236`）理论 **320 MiB**；`memLRU` 512 条不限单条字节；`organize.seen` 只增不减 | `CONSTITUTION.md` §1（百 MB 级常驻资源）；被删测试 `spec_self_closure_test.go` NFR-04 VmRSS ≤300MiB | 静态推演主进程典型 RSS 约 **300–700 MB**（未实测），在 1–2GB 内存 NAS 上挤压 OS 缓存、诱发 swap 与 OOM | SQLite `cache_size` 下调至 8MiB/连接并限制 `MaxIdleConns`/总页缓存预算（或改 mmap 可控）；Delivery 缓存改有界 LRU + 字节/条数上限 + 定期淘汰；字幕缓存改总字节预算（如 32MiB）；补有界单测并在有 Go 环境实测 VmRSS（**B2-9**） |
| **R-M17**（经济 M-01） | **CI 明令禁测且 GHCR 发布流水线独立直推 `:latest` 触发用户 DB 迁移**：`.github/workflows/ci.yml:22` 注释禁跑单测/自检（commit `102797c` 删除 `go test -race` 与 `contract-test`），无 `go vet`；`docker-ghcr.yml:4-5` 独立监听 main push，`needs` 只依赖内部 job（`:104,160`），`:137-142,180-183` 推 `:latest`；Dockerfile 只 `npm run build` + `go build`；`deploy/docker-compose.yml:3` 默认 `latest`，启动即跑 `MigrateWithBackup`（`main.go:112`） | `AGENTS.md` §5（改动协议/沙箱/回滚等必须同步更新并通过自动化测试）；CI/CD 质量门禁基本准则 | **确定性事实**：任何能编译、过 `tsc` 的 main 提交，未经任何 Go 测试即成为官方 `:latest` 镜像并自动迁移用户生产库（当前 HEAD 即含本表 19 项重大缺陷）；且镜像关闭了 `provenance`/`sbom`（`:138-139`） | **第 0 步立即执行（0.5~1 人日，计入 Q-1）**：切断 main push 自动更新 `latest`，`latest` 仅限 release tag 或手动晋级；恢复 CI `go vet`/`go test`（核心包 `-race`）/`contract-test`/沙箱测试并令镜像 job `needs` 测试通过；开启 `provenance`/`sbom`；compose 默认固定版本标签（**Q-1 / Q-2**） |
| **R-M18**（经济 M-02） | **本地测试与契约自检形成「假门禁」**：`Makefile:16-20` `test`/`contract-test` 无 `web` 依赖且不跑 `-race`，而 `web/embed.go:15` `//go:embed all:dist` 且 `web/dist` 被 gitignore（`git ls-files web/dist`=0），干净克隆编译必败（静态推演）；`internal/contract/contract.go:264-265` 对 `/Shows/{id}/Episodes` 只断言 HTTP 200，即使返回空列表也判过（P0 全过+P1≥95% 即 `OverallPassed`，`:397`） | `AGENTS.md` §5；`docs/KERNEL_ARCHITECTURE.md:112`（宣称 P0/P1/P2 契约回归） | 开发者按 CI 注释在干净环境跑门禁直接编译报错；即便跑通，`/Episodes` 因 M-07 返回空数组仍显示「契约全通过」，掩盖剧集消失事故 | `Makefile` `test`/`contract-test` 加 `web` 依赖（或提供最小测试 embed 夹具），核心包加 `-race -count=1`；`/Episodes` 等核心查询断言种子数量与字段归属；补 R-M01~R-M16 的红→绿回归用例（**Q-1 / Q-2 / Q-3**） |
| **R-M19**（经济 M-03 + 政策 O-2） | **统一备份「导出成功、恢复必败」256MB 陷阱 + 恢复在线/重启互覆与资源放大**：`unified.go:26` `maxUnifiedArchiveRaw=256MiB`；导出 `ExportUnifiedBackup`（`:67-165`）无大小检查并 `os.ReadFile` 全读入内存（`:86`），落盘 `yijie-unified-*.tar.gz` 又不符合 `ListBackups` 的 `.db` 过滤（`db.go:483`）导致列表不可见、无清理；恢复 `:305`（压缩包>256MB）与 `:338`（解压累计>256MB）硬拒——概算线估十万级库 DB 为 **0.7~1.5GB**，目标规模下恢复必败。恢复还执行两遍全量内存解压（`:246,254`）、HTTP base64 无 `http.MaxBytesReader`（`handlers_system.go:986-1021`）、同一快照 **5 次**全库 `integrity_check`（`unified.go:222,278`、`db.go:402,436,350`）；且在重启整库替换前先在线 `s.Import`（`unified.go:284`）并提示「实时生效」（`:300`），重启时覆盖 `[T_import, T_restart]` 窗口内全部新增数据 | `CONSTITUTION.md` 公理 3（可回滚一致性）、§1（十万级片库）；`docs/recovery-guide.md:19` | 用户正常导出的备份在大库规模下 100% 无法通过恢复预检；恢复过程峰值内存暴涨（base64+双份 map 可达包体 4–6 倍）且易诱发 NAS OOM；用户误以为已实时生效而延迟重启，导致窗口内新数据被旧快照覆盖丢失 | 统一导出与恢复容量契约并改**流式 tar.gz 管道+临时文件落盘**（取消 256MB 硬上限与内存全量驻留）；HTTP 改 multipart 流上传加 `MaxBytesReader`；预检结果用 SHA-256 绑定暂存文件把 `integrity_check` 从 5 次降为 ≤2 次；去掉在线 `s.Import`，仅保留「暂存→重启原子替换」单一路径并明确提示重启语义；`.tar.gz` 纳入备份列表与保留清理（**B1-7 / B3-4 吸收，人日向区间上限预留**） |

### 4.2 一般问题表（17 项，需修改完善）

| 编号 | 问题描述与实证（来源线编号） | 依据 | 影响与整改建议（批次） |
|---|---|---|---|
| **R-G01** | **HTTP 代理模式 SSRF 盲区与刮削代理私网放行**：`delivery/ssrf.go:312-317` 配 HTTP 代理时目标域名只查 `isInternalHostname`（`:492-500` 漏 `.lan` 与单标签主机名如 `nas`/`router.lan`）且不经本地解析 `CheckIP`；`isProxyIPBlocked`（`:558-569`）漏 CGNAT `100.64.0.0/10`；刮削 `http_resilience.go:19-37` 把全量 RFC1918 填入 `AllowedLANHosts` 使目标 IP 校验也放行私网（政策 G-02 + O-3） | `KERNEL_ARCHITECTURE.md` §4.1；CWE-918 | 条件性内网 SSRF 访问内网服务并回传内容。补 `.lan`/短主机名拦截与目标本地预解析、代理拦截 CGNAT、目标白名单与代理端点白名单分离（**B1-9**） |
| **R-G02** | **LiveTV HLS 分片跨 host 转发凭据头**：`internal/livetv/service.go:975-1015` 把频道 `Cookie/Authorization/Referer` 原样传给分片 `targetURL`，未核对分片 host 与 playlist host 同源；`engine.go:975-980` 初始请求直接 `Header.Set` 不剥离（技术 G-05） | `AGENTS.md` §3；`delivery/ssrf.go` 跨域剥头原则 | 被篡改 m3u8 引用攻击者域名即外泄直播源 Cookie/鉴权头。限制凭据头仅向 playlist 同源 host 发送（**B1-9**） |
| **R-G03** | **IM Bot 回调防重放与签名缺口**：飞书配置 `EncryptKey` 而 `VerificationToken` 空时跳过 token 比对且不验 `X-Lark-Signature`/时间窗（`adapter_feishu.go:283-356`）；钉钉时间窗 ±1h 无 `msgId` 去重（`adapter_dingtalk.go:308-330`）；企微不验 `ts` 新鲜度与 `MsgID`（`adapter_wecom.go:125-160`）；`router.go:526` `GetAction` 非一次性消费（政策 G-03） | `ADR-006` 安全设计；CWE-294 | 捕获合法回调报文可重复触发订阅/确认指令（属主校验限制其不能越他人账号，属缓解项）。强制 token/签名+±5min 窗、事件 ID 24h 去重、写操作 Action 令牌一次性消费（**B1-10**） |
| **R-G04** | **进度/已播/收藏与转码状态接口授权归属缺失**：Jellyfin `setPlayedFlag`/`setFavoriteFlag`（`handlers_playback.go:1764-1813`）与 Session Playing 接口不查 `CanAccessLibrary` 或会话 ItemID 匹配；Web `handlePlayerProgress`（`handlers_player.go:1550-1593`）在他人/已停会话下仍写进度返回 204；`handlePlayerTranscodeStatus`（`:1503-1528`）不核对会话属主（技术 G-06） | `AGENTS.md` §4；`KERNEL_ARCHITECTURE.md` §4.3 | 已登录播放用户知悉受限库 item GUID 即可写入状态或窥视他人转码参数。统一前置库可见性与会话属主/item 一致性校验（**B1-8**） |
| **R-G05** | **虚拟同步退避状态机与 `.strm` 防误清缺陷**：失败也更新 `last_sync_at`（`virtual_mount.go:865-880`）架空 `next_retry_at`；手动同步在 HTTP 请求内 `rb.Wait` 长睡（最长 24h，`handlers_kernel.go:1452`）；`isRiskControlError` 用子串 `"403"`/`"验证"` 误判（`strm_sync.go:80-98`）；`safeCleanupStaleStrms` 只在 `seen==0` 时保护（`:310`），`seen` 仅少量但非零时仍可清掉数千本地 `.strm`；序号命名跨轮漂移（政策/技术 G-01、G-02） | `ADR-010`；`CONSTITUTION.md` 公理 3、公理 5 | 重试推迟或请求挂死；非风控错误触发 24h 熔断或部分漏扫误删大量本地 `.strm`。拆 `last_attempt_at`/`last_success_at`，未到期返回 409+`retry_after`；结构化风控码+比例阈值（如低于上轮 80% 不清理）+稳定 hash 文件名（**B2-10**） |
| **R-G06** | **302 直放无 403 自动降级闭环，Cinema 反写死全量服务器中转**：302 分支直接 `http.Redirect`（`engine.go:479-485`）无服务端 403 捕获，`KERNEL_ARCH` §4.1 承诺「403 自动降级中转」与实际不符；同时 Web Cinema `handlers_player.go:967` 写死 `ForceProxy:true`（且 `:989,1004` `ModeProxy`），引擎本有按 Headers/Mode 自动中转能力（`engine.go:463-478`）却不用（技术 G-03+G-04 = 概算 G-04） | `CONSTITUTION.md` 公理 3（302 或按策略中转）；`KERNEL_ARCHITECTURE.md` §4.1 | 302 直链 403 时客户端裸失败；Cinema 云端播放 100% 走服务器中转（3 路 60Mbps 每小时下行 81GB）。明确 302 失败重入 `?force_proxy=1` 闭环或修正文档；去掉写死 `ForceProxy` 并按插件 Mode 优先 302（**B3-3**） |
| **R-G07** | **取流诊断可观测性薄弱与转码历史误删**：`delivery_traces` 全局仅留 5 条（`types.go:22`）且 INSERT/Prune 非同事务；`work_id` 列混存 itemID/channelID（`strm.go:285`、`livetv/service.go:986`）；`recordTraceBestEffort` 用无超时 Background ctx（`engine.go:372`）；`pruneDBSessions`（`transcode.go:1191-1200`）未排除 running 会删光非运行历史；`TopicDeliveryTraced`（`main.go:167`）0 订阅者死事件（技术 O-01、G-04 部分、G-10 部分；概算 O-1；经济 G-03 部分） | `AGENTS.md` §2（`delivery_traces` 排障底座） | 多客户端几次点播即覆盖故障现场，手工复现一次估耗 20–60 分钟；转码历史可被清零。保留量调至 50–100 条并事务化 prune、加 `session_id`/`target_ref` 列区分、修复 prune SQL、消除死事件（**B3-3**，死事件指标随 **B2-6**） |
| **R-G08** | **云端源在客户端禁用直放时被整体剔除返回 400**：`jellyfin/handlers_playback.go:550-577` `directDisabled` 时 `continue` 把云端源从 `compatible` 剔除（技术 G-07） | `ADR-010`（云端禁转码、直放优先）；`docs/jellyfin-protocol.md` | 默认关 DirectPlay 的第三方客户端播放纯云端库报 `NoCompatibleStream`。云端源保留直放声明 `SupportsTranscoding=false`，交由客户端决策（**B3-5**） |
| **R-G09** | **插件适配映射与 proto/SDK 双份维护漂移**：`adapters.go:583-586` 无前缀 externalID default 同时填 TMDB/Douban/Bangumi；`:395` `mapTransferState` 未知状态 default 当 running 无限轮询；`plugin.proto`（340 行）无 `.pb.go`，靠 1,490 行手写 SDK struct + JSON tag 对应，改字段无编译期校验（技术 G-09） | `ADR-002`；`KERNEL_ARCHITECTURE.md` §3（未注明 JSON codec） | 跨站 ID 错配搜片、未知转存状态无限挂起、契约字段静默漂移。default 只存 `Extra["external_id"]`；未知状态告警并转诊断失败；补 proto 字段与 struct tag 一致性自动测试，文档注明 JSON codec（**B2-11**；全面改 `.pb.go` 为可选替代包 P2 另计） |
| **R-G10** | **`.strm` CRLF 注入与字幕落盘路径/临时文件缺陷**：`strm_sync.go:149-167` `buildStrmContent` 未剥离 `e.RemoteRef` 内嵌 `\r\n`，而解析取首条非注释行（`library.go:1435-1440`）；字幕下载 `subtitles.go:206-209` 未校验 `mediaPath` 为本地路径（`plugin://` 会在 CWD 建 `plugin:` 目录），`:287` 固定 `.yijie.tmp` 并发互覆（政策 G-07 + O-1） | `ADR-010` 单行 strm 格式；CWE-93 / CWE-379 | 异常远端文件名/ID 换行可注入 strm 播放目标或元数据注释；CWD 垃圾目录与并发字幕写冲突。剥离控制字符并校验 strm 单行；字幕强制本地路径 + `os.CreateTemp`（吸收在 **B2-10 / B3-5** 同模块改动中，工作量小，纳入原区间上限内消化） |
| **R-G11** | **fallback 引擎与协程细节缺陷**：`strm.go:77-109` 自建 fallback Delivery 漏配 `ProxyURL` 且 `:272-280` 未注入 wg 时建 nil bus WorkGraph；`engine.go:806-814` singleflight `wg.Wait()` 不监听 `ctx.Done()`；`EnsureSchema` 多语句单 Exec（`types.go:152-172`）（技术 G-10 部分 + O-04；政策 O-5 随 M-03 同步 `NOREPLACE`） | `AGENTS.md` §2；`ADR-003` | fallback 路径绕出站代理/丢事件；客户端取消后协程仍阻塞在解析中。统一 Delivery 工厂、singleflight 改 `doneCh+select ctx.Done()`、清理 fallback 死胶水（**B3-5**） |
| **R-G12** | **内部字段对普通用户暴露与文档/ADR 多处漂移**：`GET /api/v1/items/{id}` 允许 `PermMediaPlay` 返回 `nfo_path/nfo_preview_xml/file_path`（`handlers_library.go:477-578`）；`KERNEL_ARCH` §6 ADR 索引漏 ADR-007/008/009；§4.1 trace/403 表述与 ADR-008 及代码不符；§5 目录映射漏 `library`/`strm`/`livetv`/`organize` 等；ADR-010 退避写 `15m→1h→4h→24h` 漏实际 `16h` 档（`ratebudget.go:36-44`）；`023_cloud_strm_sync.sql:1` 注释误写 022；`docs/recovery-guide.md` 容器内无 `sqlite3`（`Dockerfile:22`）、混淆宿主 bind mount 与容器 `/data` 路径、漏写重启替换语义（政策 G-09；技术 G-11；经济 G-05） | `AGENTS.md` §4、§5；`KERNEL_ARCHITECTURE.md` §6 | 普通播放用户获取服务器内部路径；文档误导后续开发与灾难现场恢复（灾难时敲命令撞墙拉长 RTO）。按权限裁剪 DTO；补齐 ADR 索引与交叉引用、修正目录/退避说明；重写恢复指南用 `docker inspect` 查宿主机路径与 Web 重启流程（**B3-6**） |
| **R-G13** | **10s 全树监控轮询破坏磁盘休眠与内存只增**：`organize_poll` 每 10s `WalkDir` 全树并逐文件 `SELECT COUNT`（`main.go:379-385`、`organize.go:310,329,361-366`），1 万文件即每分钟 6 万次 stat+6 万次 SQL，且先查 SQL 后比 `seen`，`organize.seen` 从不清理（`organize.go:114,334`）（概算 G-01） | `AGENTS.md` §2；`CONSTITUTION.md` §1 轻量定位 | 机械盘无法休眠（模型估每年多连续运转 5,840 小时，盘轴寿命消耗远大于 ¥18–28 电费），与播放争抢 SQLite 锁。改 inotify/fsnotify 优先 + 低频兜底，先查内存 `seen` 并定期清理失效项（**B3-1**） |
| **R-G14** | **`.strm` 断点 checkpoint 全量 JSON 重序列化写放大**：每 20 目录（`strm_sync.go:749-751`）把累计 `seenSet`/`visited`（`:580-604`）重新 Marshal 成 JSON 写入 `sync_checkpoint_json` TEXT 并 `_, _` 吞错；概算线估 2 万目录单轮产生约 3–6GB JSON 写入（含 WAL 放大可达 6–12GB）、单行 TEXT 达 10–20MB（概算 G-02） | `ADR-010` 断点续传与资源约束 | 大库同步期间磁盘写放大、SQLite 写锁占用与 SD 卡/SSD 磨损。改增量游标/分批持久化或独立轻量 checkpoint 表/文件，失败记告警（**B3-2**） |
| **R-G15** | **备份策略与升级重启循环风险**：无定时备份 job 且 `<data_dir>/backups` 与主库同卷（`config.go:331`、`docker-compose.yml:22`），非升级期 RPO 数周至数月且无盘级容灾；升级 `VACUUM INTO` 硬编码 30s 超时（`db.go:216`）配无超时 `integrity_check`（`:222`）；`pre-swap` 裸 `copyFileSync` 且吞错（`:442`，WAL 未 checkpoint 时不一致）；迁移失败 `os.Exit(1)`（`main.go:115`）遇 `restart: unless-stopped` 反复重跑坏迁移；备份列表 `handleListBackups` 硬编码 `verify=true`（`handlers_system.go:884`）每次刷新对每个 `.db` 跑全库 `integrity_check`（概算 G-03 + 经济 G-01、G-02） | `CONSTITUTION.md` 公理 3；`docs/recovery-guide.md:13-15` | 慢盘升级陷入「备份→校验→迁移失败→回滚→退出→重启→再迁移失败」循环；打开备份页触发数十 GB 全扫 IO 卡死服务。加定时在线备份+保留策略与异盘导出选项；备份超时可配置（默认 10m）、`pre-swap` 改 `VACUUM INTO` 失败即中止、回滚后写熔断标记防循环；列表默认不跑全库校验（**B1-7 / B3-4**） |
| **R-G16** | **EventBus 核心队列小且满即静默丢弃、零告警**：`eventbus.go:233-237` 满即非阻塞 drop 只累加 `dropped`；核心 Reconciler `TopicSourceMounted` 订阅缓冲仅 **64**（`reconciler.go:269`）、Scheduler 触发仅 **16**（`scheduler.go:170`），而非核心订阅（`main.go:317` 等）缓冲 4096；`DroppedCount()` 生产 0 调用，Prometheus `/metrics` 未导出，`internal/kernel` 无 `RecordAlert`；现有测试还把丢弃断言为正常（概算 G-05 + 经济 G-03 事件部分） | `AGENTS.md` §2 单一事件驱动 | 批量扫描挂载时丢核心状态事件且无迹可查（只靠 60s 轮询慢兜底），用户只见「库不更新」。调整核心订阅缓冲、导出 per-topic dropped 指标并在增长时告警、关键终态事件加持久化补偿对账（**B2-6**） |
| **R-G17**（★含用户拍板） | **品牌命名与硬解后端范围偏离早期拍板且无变更决策记录**：早期拍板唯一小写 `yijie`，但 `config.go:17` `AppName="YiJie"`（直接作默认 `ServerName`）、Web `<title>`/UI 大量 `YiJie`、`docs/CONSTITUTION.md:1` 写 `YiJie（亦界）`、`X-YiJie-*` 头与插件市场仓 `wenfer/YiJie-plugins` 固化（政策 G-06）；早期拍板排除 V4L2，现 `probe.go:1357-1385` 增 `omx`（海思/麒麟）与 `v4l2` 候选探测，`transcode.go:1381-1390` 增阶梯（受实验开关默认关缓解），`KERNEL_ARCH` §4.1 仍只写 4 后端（政策 G-05） | 2026-12-01 用户命名与硬解拍板；`AGENTS.md` §5 决策记录要求 | 品牌与外部接口标识（HTTP 头、默认 ServerName）偏离拍板且后期改有兼容成本；硬解维护面扩张与文档不一致。**提请用户拍板**：品牌定 `yijie` 还是保留 `YiJie`（去中文别名？）；V4L2/omx 保留并修订 ADR-008 还是移除。按决策执行（可选包 **P1**：文档对齐 1~1.5 人日，改代码/回退 5~10 人日另计，不计入 210~341 主表） |

### 4.3 优化建议表（5 项）

| 编号 | 建议内容与实证 | 预期收益 / 落地位置 |
|---|---|---|
| **R-O1** | **外部 Catalog/Resolver 插件串行扇出改有界并发**：`adapters.go:431-505,590-640,87-128` 逐个插件串行 RPC。建议 `errgroup` 限并发（如 4）+ 单插件超时子 ctx（与 R-M15 超时机制共用），结果按优先级稳定归并 | 缩短 Feed/Search/追更解析尾延迟；吸收在 **B2-8 / B2-11** 测试中顺带评估，不另列人日 |
| **R-O2** | **Docker 与前端制品细节瘦身**：`web/embed.go:15` `//go:embed all:dist` 同时内嵌原文件与 `.gz`（多花约 1.2–1.6MB 二进制，若只内嵌 `.gz` 需确认无压缩回退客户端兼容）；`deploy/Dockerfile:22` 同时装 `curl` 和 `wget` 冗余，`:51` 30s 一次 fork `wget`（2,880 次/天） | 镜像/二进制微幅精简与减少 fork；随 **B3-6 / O 包** 顺手完成 |
| **R-O3** | **外发 Webhook 重放防御文档化与脱敏兜底**：`notify/dispatcher.go:34-48` 有 HMAC 签名与 body 内 timestamp（基础良好），建议补 `Timestamp` 头并在文档规定接收方 ±5min 时间窗；`telemetry.go:44-45` `RedactURL` 在 `url.Parse` 失败时改为直接丢弃 `?` 后内容（政策 O-4） | 防接收端重放与畸形 URL 脱敏残留；随 **B1-4** 顺手完成 |
| **R-O4** | **契约代码与实现门禁制度化**：在 `AGENTS.md` §5 明确「禁止以 workflow 注释关闭测试门禁，慢压测用 `-skip` 白名单而非全禁」；增加「修改 `JellyfinVer`/路由表必须含 `docs/adr/` 变更」「proto message/字段与 `sdk/pluginv2` struct tag 一致性」脚本检查 | 防止 `102797c` 式禁测与无 ADR 契约漂移重演；吸收在 **Q-1 / Q-2 / B3-6** |
| **R-O5** | **季度恢复演练 Checklist 与发版质量指标公示**：在 `docs/recovery-guide.md` 附演练步骤（临时隔离目录起容器验证库打开与插件凭据可解密 + 核对异地 `.master.key`），正式 tag 发布附单测/`-race`/契约/恢复演练通过记录 | 把「备份工具可用」转化为「用户真能恢复」；吸收在 **Q-3 / B3-6** |

---

## 五、符合性红线与拍板范围复核（对应专家团红线复核口径）

| 红线项（仓库内「宪法/法律」） | 要求 | 实际核查结论 | 是否越界 |
|---|---|---|---|
| 单一事实来源（`AGENTS.md` §2） | 作品、片源、意图、收藏进度只收敛 `media_works`/`media_sources`/`work_intents`/`user_work_state` | 前三表主体在，但 `user_item_data` 仍被 **41 处（去注释）** 在 **9 个文件** 写入/查询，与 `user_work_state` 非事务互写；`workgraph_sync.go` 绕开 `MountSource` 直写 SQL；`strm.go:77-109` 保留平行 fallback 引擎 | **越界（重大）** |
| 单一事件驱动（`AGENTS.md` §2） | 禁止业务层自起 `time.Ticker` 轮询胶水，流转统一走 EventBus + Reconciler | 周期任务均收口 `KernelScheduler`（10 个 job），无业务模块私建 ticker；但 `organize_poll` 10s 全树扫、事件订阅无防抖且核心队列小静默丢事件、R-M13 状态自激风暴 | **部分符合，闭环质量越界** |
| 单一交付底座（`AGENTS.md` §2） | 取流、HTTP 代理、SSRF 统一走 Delivery Engine | 媒体流唯一代理在 `delivery`，SSRF Guard 高度复用（好）；但 Cinema 写死 `ForceProxy` 架空 302、302 无降级闭环、`strm.go` fallback 自建引擎漏代理配置、LiveTV 分片跨域透传凭据头 | **主体符合，局部越界** |
| 五层沙箱与凭据安全（`AGENTS.md` §3） | 严禁绕过 5 层沙箱与 UDS 白名单的插件启动路径；凭据严禁明文入日志/错误 | 沙箱本体无绕过，但 `allow_degraded` + 空 `helperBin` 回退开启裸 `exec.Command` 路径（R-M01）；`rp.logs`/`last_error` 凭据明文泄露（R-M04）；无签名插件包投毒链（R-M02） | **严重越界（重大）** |
| ADR 前置门禁（`AGENTS.md` §5） | Jellyfin 外部契约、核心 Schema、安全策略变更须先写 ADR | Jellyfin `10.10.x→12.4.0` 大版本与 `/emby/*` 默认策略变更无 ADR（commit `490166a`）；V4L2/omx 后端纳入在 ADR-008 中说明含糊；ADR 索引漏 007/008/009 | **越界** |
| 用户早期拍板范围（2026-12-01 记忆） | Jellyfin `10.10.x`；命名唯一小写 `yijie`；硬解排除 V4L2；单用户受信但整理写越界不豁免 | Jellyfin 已升 `12.4.0`；品牌广泛变 `YiJie（亦界）`；硬解增 `v4l2`/`omx`（默认实验开关关闭）；整理 `Intake` 存在覆盖写风险（R-M03）。注：1–5 人 RBAC 代码实现扎实（政策线正面第 5 条核实），但与早期「单用户受信」表述差异需用户明确以哪版为准 | **3+1 项待用户拍板确认**（Jellyfin 版本、品牌、V4L2/omx；RBAC 定位确认） |
| 资源预算承诺（`CONSTITUTION.md` §1） | 「百 MB 级常驻资源开销」、十万级片库秒级可见可播 | 主进程 RSS 静态推演 300–700MB（SQLite 页缓存 500MiB 理论上限 + 无界缓存），旧 VmRSS ≤300MiB 测试已删；备份恢复 256MB 硬顶使十万级库（0.7–1.5GB DB）不可恢复 | **高概率突破（待实测确认具体值）** |

**须提请用户拍板的决策事项汇总（评审方不越俎代庖，拍板后立即按 ADR 固化）**：
1. **Jellyfin 对外基线**：维持 `12.4.0`（补 ADR 与 Infuse/VidHub/SenPlayer 实测矩阵）还是回退拍板的 `10.10.x`？（阻塞 B1-5 与 R-M18 契约断言口径）
2. **产品品牌口径**：严格执行早期唯一小写 `yijie`（去 `亦界`、`AppName`/`ServerName` 改 `yijie`，`X-YiJie-*` 头保留兼容读取过渡）还是正式改为 `YiJie`（是否保留中文别名「亦界」）？若改需同步告知 `wenfer/YiJie-plugins` 外部仓命名是否跟随。
3. **硬解后端范围**：维持早期「仅 QSV/VAAPI/NVENC/RKMPP」移除 `v4l2`/`omx`，还是正式接纳 V4L2 M2M 与海思/麒麟 OpenMAX IL 并修订 ADR-008？
4. **（顺带确认）信任与多用户模型**：现行代码已实现 1–5 人 RBAC 与库可见性（且多数链路执行良好），是否将早期「单用户受信」正式更新为「家庭多用户权限隔离（媒体目录对管理员/库成员按 RBAC 授权），原始媒体只读可逆边界不变」并落一份 ADR？这样 R-G04 的补校验方向即为长期确定契约。

---

## 六、整改投入核定（映射「投资概算核定」口径）

本项目无货币投资概算，核定对象为**修复上述问题的工程工作量与投入方案**。以下全部为**基于静态代码审计的工程经验估算（非承诺工期）**，原概算线已用 Python 反向解析 Markdown 表格校验闭合，主理人亦独立复算通过。

### 6.1 送审与核定投入对照

| 口径 | 开发人日 | 测试/回归人日 | 合计区间（人日） | 中位人日 | 核定说明 |
|---|---|---|---|---|---|
| 概算线 27 项主表（未含 Q） | 105~175 | 92~143 | **197~318** | 257.5 | 按内容核定：27 项映射合理，无重复计项（P2 `.pb.go` 全替换与 P3 纯拆函数重构已正确声明为替代/不建议单列而非叠加）；主理人**核定通过该 27 项基线** |
| 加列 Q 预防门禁包（经济线提出） | 6~11 | 7~12 | **+13~23** | 18.0 | 原 27 项只含各修复项自身测试，未含 CI 流水线改造、发布解耦、`Makefile` embed 修复、契约非空断言与跨项被删测试资产恢复，**属合理增列（核增），理由充分** |
| **核定总投入（方案 B + Q）** | **111~186** | **99~155** | **210~341** | **275.5** | **算术自证**：105+6=111，175+11=186，92+7=99，143+12=155；111+99=210，186+155=341，197+13=210，318+23=341 |
| 其中：复审准入门最小集（方案 A，19 项） | 80~133 | 70~109 | **150~242** | 196.0 | 覆盖全部 16 项跨线重大来源问题（本意见书 R-M01~R-M16）及高危安全一般项；**不含** R-M17~R-M19 的门禁/灾备收口全貌，故不可单独作交付终点 |
| 方案 A + Q（预算受限次选） | 86~144 | 77~121 | **163~265** | 214.0 | 150+13=163、242+23=265；若再把备份治理 B3-4（5~9 人日）提前，则为 **168~274 人日**（163+5=168、265+9=274，自证闭合） |
| 非准入门 8 项（B2-10、B2-11 + 批次 3 六项） | 25~42 | 22~34 | **47~76** | 61.5 | 非准入门并入后：开发 80+25=105（与加 Q 前一致），133+42=175；测试 70+22=92、109+34=143；150+47=197、242+76=318，与批次小计 67+95+35=197、116+145+57=318 完全一致 |

**批次闭合（原三批口径）**：批次 1（10 项）开发 36~65 + 测试 31~51 = **67~116**；批次 2（11 项）开发 50~78 + 测试 45~67 = **95~145**；批次 3（6 项）开发 19~32 + 测试 16~25 = **35~57**；三批相加 **67+95+35=197**、**116+145+57=318**。
**区间预留提示**：因 R-M19 要求在 B1-7 / B3-4 内完成流式恢复改造、去除在线 `Import`、5 次 `integrity_check` 压至 ≤2 次，B1-7（原 14~23 人日）与 B3-4（原 5~9 人日）实施时**应向原区间上限预留**，不另行加价但排期预算不宜只按下限编排。

### 6.2 三方案比选核定（采用经济线透明参数模型，主理人已复算）

模型声明：风险敞口指数（0~100 分）与「人日当量/年」期望损失均为**相对比较用建模参数**（D1 数据不可逆 35、D2 安全供应链 25、D3 功能可用 25、D4 外部账号与凭据 10、D5 运维体验 5），非实测事故率或现金财务指标；复核脚本见归档目录 `verify_model.py` 与 `model_output.txt`。

| 指标 | 方案 C（不整改，继续加功能） | 方案 A（准入门 19 项） | 方案 A + Q | 方案 B（全量 27 项） | **方案 B + Q（主理人核定首选）** |
|---|---|---|---|---|---|
| 一次性投入（人日） | 0 | 150~242（中位 196.0） | 163~265（中位 214.0） | 197~318（中位 257.5） | **210~341（中位 275.5）** |
| 剩余风险敞口分值（消除比例） | 100.00（0%） | 30.50（69.50%） | 21.35（78.65%） | 18.00（82.00%） | **12.60（87.40%）** |
| 其中 D1 数据不可逆残余（基线 35） | 35.00 | 8.80 | 6.16 | 3.80 | **2.66** |
| 年事故期望损失 + 年返工放大（人日当量） | 47.00 + 30.00 = **77.00** | 15.64 + 15.00 = **30.64** | 10.95 + 7.50 + Q维护2.0 = **20.45** | 8.76 + 9.75 = **18.51** | 6.13 + 5.25 + Q维护2.0 = **13.38** |
| 5 年累计总代价（含一次性投入中位，未折现） | 385.00 | 349.18 | **316.23（账面最低）** | 350.05 | 342.41 |
| 5 年 NPV @5%（年金系数 4.3295） | 333.37 | 328.64 | **302.52** | 337.64 | 333.44 |
| 尾部敏感性 5 年累计（供应链单次损失按 400 人日计，C 年期望 93.8） | 469.00（最高） | 369.34 | 330.34 | 368.19 | **355.11（整改方案中次低且终态敞口最低）** |

**主理人对经济性结果的诚实裁决（不回避模型自身结论）**：
- 经济线原文同时指出「方案 C 长期最贵」与模型表中「3 年内 C 账面最低、A+Q 5 年账面最低」。主理人核定：**若纯粹按线性概率期望值且只看 3 年账面投入，确实无法证明 B+Q 回报最快；推荐 B+Q 的真正决定性依据不是纸面 NPV，而是两条硬约束**：① **不可逆资产与账号红线不能用期望值对冲**（用户原始媒体覆盖/删除、`.master.key` 配套恢复失败、网盘封禁属于不可恢复尾部事件，方案 A 后 D1 残余 8.80 仍是 B+Q 后 2.66 的 3.3 倍）；② **`:latest` 自动发布不修（R-M17）会让后续所有开发提交绕过测试直达用户生产库**，这是任何长期维护都必须先堵的系统性通道。
- **核定结论**：
  - **否决方案 C**（保留 100% 风险敞口继续加功能）；
  - **首选方案 B + Q（210~341 人日）**，一次完成全部模型收敛、RateBudget/内存/超时收口与门禁重建；
  - **若资源硬受限，次选「A + Q + 提前 B3-4」= 168~274 人日**作为过渡止血包，但必须明确它不是交付终点，剩余 B2-10/B2-11 与批次 3 余项须在下一迭代限期闭环（且实施 B2-7 时预留 B2-10 接口减少二次返工）；
  - 另列可选包 **P1**（G-17 硬解/品牌决策落地，1~10 人日，视拍板结果定）不计入 210~341 主表；**P2**（全改 `.pb.go`，10~16 人日）为 B2-11（4~7 人日）的**替代**而非叠加（替换后全表变为 216~350 人日：`210−4+10=216`、`341−7+16=350`，自证闭合）。

---

## 七、复审准入条件与整改路线（按风险最优顺序）

1. **第 0 步（立即，0.5~1 人日，含在 Q-1 内）**：修改 `docker-ghcr.yml` 停止 main push 自动更新 `:latest`（改为不可变 `YY.WW.N-<sha>` 标签，`latest` 仅在 tag 发布或人工 dispatch 时更新）；在 GitHub 仓库设置启用 main 分支保护（此步需仓库所有者在远端点击确认）。
2. **第 1 步（批次 1 + Q-1/Q-2/Q-3 并行启动，先建门禁再修代码）**：恢复 CI `go vet`、`go test`（核心包 `-race`）、`contract-test`、沙箱测试；修 `Makefile` `web` 依赖与 `contract-test` 非空断言。先按 R-M01~R-M04、R-M11、R-M12、R-M19 核心路径、R-G01~R-G04 完成安全与数据止血。全部 19 项重大问题每项必须遵循「先写复现失败用例（红）→ 修复转绿」并附测试文件路径。
3. **第 2 步（批次 2 全量 11 项连续闭环，不拆分搁置 B2-10）**：强串行先做 **B2-1（LocalKey 与存量串集治理）→ B2-2（父级层级与存量迁移）**，再做 B2-3（MountSource/扫描同源）与 B2-4（`user_work_state` 收敛）、B2-5（native 剧集归组与软卸载）、B2-6（事件防抖/队列与 fulfill）、B2-7/B2-10（RateBudget 与退避一体改）、B2-8（RPC/job 超时+深度健康检查）、B2-9（内存预算收口并实测 VmRSS）、B2-11（适配映射与契约校验）。
4. **第 3 步（批次 3 与文档灾备收尾 + 正式复审验收）**：完成 B3-1~B3-6、R-G06 302 优先与回退、R-G15 定时备份/异盘与重启熔断、`recovery-guide.md` 重写。**复审时必须提交有 Go 环境跑通的实测证据包**（见第八节），并做一次大库（验证 >256MB 原陷阱已消除的流式路径）统一备份 → 重启替换 → `.master.key` 解密插件凭据的端到端恢复演练。

---

## 八、待补充资料与待实测清单（复审前必须补齐，不得由评审推测代替）

1. **Go 环境实测包**：在装有 Go（`go.mod` 要求 `1.27.4`）的 Linux 环境执行并提交完整日志：`go vet ./...`、`go test -race -count=1 ./...`、`make contract-test`（修复 Makefile 后干净环境执行）、`internal/sandbox` 渗透测试运行结果。
2. **内存与性能实测**：十万级模拟片库（或生产等比库）下运行 30 分钟以上（含批量挂载、富化、3 路并发播放）的 `/proc/<pid>/status` VmRSS、Go heap profile、SQLite `PRAGMA page_count/page_size` 与缓存命中率，对比「百 MB 级常驻」承诺给出修订后的实测资源预算或代码达标证明。
3. **Jellyfin 客户端实测矩阵**：在拍板确定的 Jellyfin 版本基线下，用 Infuse、VidHub、SenPlayer（及 Jellyfin 官方客户端）实测登录、片库浏览、`/Shows/{id}/Episodes` 剧集非空与季集正确、多源切换、302/中转回退与进度/收藏双端同步。
4. **恢复演练实测记录**：含 `.master.key` + `config.json` + DB 快照在隔离环境停服/重启恢复的录像或日志，验证插件加密 Cookie 可解密、进度与收藏在恢复后一致。
5. **外部资料补充**：当前版本的正式 PRD/需求边界文档（若仓库内已废弃早期 `PRD-yijie-v0.1.1.md`，建议补一份现行范围说明入 `docs/`）、`wenfer/YiJie-plugins` 市场索引签名发布流程说明、GitHub main 分支保护与 GHCR 包可见性配置截图。

---

## 九、交付前自检（四类低级硬伤与算术闭合逐项复核）

| 自检项 | 复核过程与结论 | 状态 |
|---|---|---|
| 数据计算错误 | 主理人独立 Python 复核：非测试 69,505 行 / 测试 14,441 行（比值 0.2078 = 20.78%）；概算 27 项分批小计 67+95+35=197、116+145+57=318；准入门 150~242 + 非准入门 47~76 = 197~318；加 Q 后 210~341（开发 105+6=111、175+11=186；测试 92+7=99、143+12=155）；A+Q 163~265、A+Q+B3-4 168~274、P2 替换后 216~350 均闭合。`verify_model.py` 复算 NPV（4.3295 年金系数）、回收期、尾部敏感性与 RTO 全部与报告表一致；19 项重大表项数 = 政策 5 + 技术 8 + 概算 3 + 经济 3，无遗漏无重计 | ✅ 通过 |
| 定额/口径套用错误 | 未误用基建定额或成都投资文号；四线映射口径在文首如实声明；风险敞口权重与概率明确标注为评审建模参数而非实测统计 | ✅ 通过 |
| 数据单位使用错误 | 人日、人月（21.75 工作日/月）、MiB/MB 区分清晰（`cache_size(-32000)` = 32,000 KiB = 31.25 MiB，非 32 MB；256MiB 硬顶已按原码 `256*1024*1024` 表述为 256MB/256MiB 语境一致）；Mbps 与 GB 换算按十进制流量口径并在模型中给假设 | ✅ 通过 |
| 依据文件引用错误 | 主理人亲自 `sed` 抽验超 20 处核心引用：`intake.go:217,313-340`、`manager.go:365-375,1550-1561`、`series_subscribe.go:104-112,380-410`、`reconciler.go:756-785`、`enrichment.go:85-106,150-245`、`ratebudget.go:285-298`、`db.go:76-88,483`、`unified.go:26,86,284,305,338`、`server.go:451-455`、`client.go` 14 处 Invoke、`main.go` 10 处 Register，行号与代码内容全部准确 | ✅ 通过 |
| 算术闭合自证（核增/核减等价） | 投入闭合关系：`全量 197~318 = 批次1(67~116) + 批次2(95~145) + 批次3(35~57)`；`核定总量 210~341 = 全量 197~318 + 核增 Q(13~23)`；人日与测试分项分别闭合（见第六节逐项等式），无缺口无溢出 | ✅ 通过 |
| 跨线冲突裁决留痕 | 7 项跨线重叠/口径分歧均已在第四节开头公开裁决理由与修正过程（含主理人对概算线内伤 A 频率、删测因果 A/B/C 分级的修正） | ✅ 通过 |

---

## 附件索引（同目录归档，四线完整原文未删节）

1. `01-红线安全与决策一致性评审.md`（政策线完整报告，含正面合规清单 11 项与代码证据）
2. `02-内核架构与代码实现评审.md`（技术线完整报告，含九项架构对照表、74 处行号级证据与落地良好清单）
3. `03-资源预算复杂度与整改概算评审.md`（概算线完整报告，含巨型函数 Top 清单、27 项逐条改动面明细与依赖/制品体积核算）
4. `04-质量经济性与交付风险评审.md`（经济线完整报告，含 18 项指标复核表、被删测试 A/B/C 因果复盘与 RPO/RTO/MTTR 定量推演）
5. `verify_model.py`、`model_output.txt`（经济模型 Python 一键复算脚本与原始输出）

**签发**：沈度衡（项目评审专家团 首席评审官，经四线独立评审与主理人交叉抽验后签发）
