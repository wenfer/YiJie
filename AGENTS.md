# yijie 仓库研发约束（AGENTS.md）

本仓库中的所有设计与代码变更，必须严格遵循以下内核边界与工程纪律：

## 1. 设计前必读
- 新增或修改领域模型、插件契约、后台调度、交付链路或前端页面前，必须先查阅 [docs/CONSTITUTION.md](docs/CONSTITUTION.md) 与 [docs/KERNEL_ARCHITECTURE.md](docs/KERNEL_ARCHITECTURE.md)。
- 任何新功能在编码前须通过「抽象一致性、闭环完整性、用户价值密度」三项准入检查；无法归属到现有内核抽象的需求不得直接落地。

## 2. 禁止平行造轮子
- **单一事实来源**：作品、片源、意图、个人收藏与播放进度必须统一收敛于 `media_works`、`media_sources`、`work_intents`、`user_work_state`，严禁绕过核心模型新增平行状态表或孤立收藏体系。
- **单一事件驱动**：禁止在入口处继续叠加互不感知的独立 `time.Ticker` 轮询胶水；异步流转与调度必须统一接入内核事件总线（Event Bus）与 Reconciler。
- **单一交付底座**：禁止为某一种片源（如直播或某类网盘）单独实现 HTTP 代理、SSRF 防护或 302 回退逻辑；所有取流统一走 Delivery Engine 并记录 `delivery_traces`。
- **云端源统一入库**：云端片源统一经 `virtual_mounts` 收敛于内核 `media_works` / `media_sources`（`source_kind="virtual"`）与 Delivery Engine，支持本地 `.strm` 镜像（`sync_mode="strm"`）与在线直连（`sync_mode="virtual"`），同步须统一受 `RateBudget` 限速与熔断保护。

## 3. 插件与安全红线
- **能力边界**：内核代码严禁内置具体资源站爬虫、BT/PT 下载逻辑或特定网盘私有适配；外部能力一律通过 `yijie.plugin.v2` 四槽契约由独立沙箱插件提供。
- **零信任约束**：严禁新增绕过 5 层 OS 沙箱与 UDS 出站白名单代理的插件启动路径；API Key、Cookie、Token 与直链敏感参数严禁明文写入日志、错误响应或跨插件透传。
- **家庭信任模型与品牌**：信任模型为「1–5 人家庭 RBAC + 库级可见性隔离」（[ADR-014](docs/adr/014-household-rbac-trust-model.md)），写越界防护与凭据安全不因家庭受信豁免；产品唯一品牌写法为小写 `yijie`（[ADR-012](docs/adr/012-brand-lowercase-yijie.md)），冻结的 `X-YiJie-*` 协议头与外部仓 URL 除外。

## 4. Web 双面隔离
- 前端页面与组件必须明确归属「观影面（Cinema）」或「运维面（Console）」，不得把后台运维参数、调试控件混入观影流。
- 观影面播放、进度上报与收藏状态必须直接消费统一交付接口与 `user_work_state`，不得维护独立的私有播放状态机。

## 5. 架构决策与不变量门禁
- 涉及核心 Schema、插件协议、沙箱安全策略或 Jellyfin 外部契约（含 `JellyfinVer` 与路由前缀策略，见 [ADR-011](docs/adr/011-jellyfin-12-baseline.md)）的改动，须先在 `docs/adr/` 新增简短 ADR 记录设计依据与影响范围。修改 `internal/config.JellyfinVer` 或 Jellyfin 路由表必须同步更新基线 ADR，`TestJellyfinBaselineBackedByADR` 会校验版本值与 ADR 一致。
- 修改 Jellyfin 协议、沙箱隔离、403 自动降级、硬链/数据库回滚或插件契约时，必须同步更新并通过对应的自动化契约/不变量测试。`proto/yijie/plugin/v2/plugin.proto` 的 message/字段变更必须同步更新 `sdk/pluginv2` struct JSON tag，由 `proto_consistency_test.go` 自动校验漂移。
- **测试门禁制度红线**：禁止以 workflow 注释、删除步骤或条件表达式任何形式全局禁用/跳过测试门禁（`go vet`、核心并发包 `go test -race`、全量功能测试、`contract-test`、交叉编译）；耗时压测仅允许通过 `-skip` 白名单排除具名用例，不得整包/整阶段注释。`TestCIGatesPresentAndNotCommentedOut` 与 `TestReleaseWorkflowReusesCIGateAndTagOnly` 会校验 `.github/workflows/ci.yml` 与 `docker-ghcr.yml` 的门禁完整性。
- **发布通道红线**：禁止在 workflow 中以注释方式全局禁用测试门禁；镜像打包发布**仅由推送 `vYY.WW.N` 标签（如 `v26.52.3`）触发**（`main` 分支日常推送不打包镜像、不支持手动 workflow 打包，非 `vYY.WW.N` 格式 tag 直接报错拒绝），且必须先通过 `quality-gate` 调用 `ci.yml`（`go vet`、核心并发包 `go test -race`、全量功能测试、`contract-test`、交叉编译全绿）才允许构建推送镜像；镜像同时打 `YY.WW.N`（由 tag 去掉 `v` 得到，严格一致）、`vYY.WW.N` 与 `latest`。
- **`main` 分支保护门禁**：已开启必需状态检查 `build`（即 `.github/workflows/ci.yml` 的 CI job，含 `go vet`、核心包 `-race`、全量功能测试、`contract-test` 与交叉编译）与 `enforce_admins=true`（管理员同样受限，另禁强推/删分支）。向 `main` 合入新提交须走短分支 + PR 并等 `build` 通过，不可直接 push 新提交到 `main`；`main` push 只跑 CI，不打包镜像。
- **发版指令执行 SOP（用户说「发版」时执行）**：
  1. 确认工作区状态与目标提交（默认当前 `HEAD`），先跑 `go build ./...` 与相关测试确认可发布；若有未提交改动需随版发布，走短分支 commit → push 分支 → PR 合入 `main` 并确认 `build` 检查通过（`main` 受保护不可直推新提交）。
  2. 计算版本号 `YY.WW.N`：`YY_WW` 取 `TZ=Asia/Shanghai date +%g.%V`（两位 ISO 年.两位 ISO 周）；汇总远端 git tags（`git ls-remote --tags origin`）与 GHCR 已有标签中属于本周 `${YY_WW}` 的数字 N（兼容 `vYY.WW.N` 与裸 `YY.WW.N`），取最大 N + 1（本周首个则为 1）。
  3. 打 tag 并推送远端触发打包：`git tag "v${YY_WW}.${NEXT_N}" <commit>` 后执行 `git push origin "v${YY_WW}.${NEXT_N}"`；推送后回查 tag 已上远端，并向用户报告版本号、commit 与镜像标签，并按 `docs/recovery-guide.md` 第 5 节附上本次质量门禁记录（`go vet`、核心 `-race`、全量测试、`contract-test`、交叉编译与最近一次恢复演练状态）。
- 每个阶段收尾须主动执行一次代码熵减清理：合并重复逻辑、移除未被核心抽象吸收的临时补丁与死代码。
