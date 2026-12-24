# YiJie 仓库研发约束（AGENTS.md）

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

## 4. Web 双面隔离
- 前端页面与组件必须明确归属「观影面（Cinema）」或「运维面（Console）」，不得把后台运维参数、调试控件混入观影流。
- 观影面播放、进度上报与收藏状态必须直接消费统一交付接口与 `user_work_state`，不得维护独立的私有播放状态机。

## 5. 架构决策与不变量门禁
- 涉及核心 Schema、插件协议、沙箱安全策略或 Jellyfin 外部契约的改动，须先在 `docs/adr/` 新增简短 ADR 记录设计依据与影响范围。
- 修改 Jellyfin 协议、沙箱隔离、403 自动降级、硬链/数据库回滚或插件契约时，必须同步更新并通过对应的自动化契约/不变量测试。
- 每个阶段收尾须主动执行一次代码熵减清理：合并重复逻辑、移除未被核心抽象吸收的临时补丁与死代码。
