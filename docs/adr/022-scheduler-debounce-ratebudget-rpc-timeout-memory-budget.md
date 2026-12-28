# ADR-022: R-M13~R-M16 — 调度防抖、RateBudget 收口、RPC 超时与内存预算

- 状态：Accepted
- 日期：2026-12-28
- 关联：评审 R-M13（B2-6）、R-M14（B2-7）、R-M15（B2-8）、R-M16（B2-9）；ADR-015/016/017/018/019/020/021

## 背景（评审缺陷）

- **R-M13**：调度器对运行中触发事件直接丢弃、无防抖；`updateIntentState` 不判状态与原因不变即每次 UPDATE 并发 `TopicIntentChanged` 形成事件风暴；`awaiting_confirm` 也被强转 `resolving` 反复重调全部 Resolver；剧集订阅「任一源可播即 fulfill」；未知集数 fallback `[]int{1}` 永远只追 E01。
- **R-M14**：`ResolveStream` / `ResolveCandidates` / 手动浏览 `ListDir` 完全不经 RateBudget；富化管线对虚拟源空探测调 `RecordSuccess` 清掉真实风控退避；`PollActiveAcquisitions` 紧循环非阻塞 `Allow` 导致轮询吞吐塌缩（Burst=1 时每轮约 1 个任务）。
- **R-M15**：SDK 14 处 gRPC `Invoke` 无内置超时；调度 job 无执行时限，挂死即永久锁死任务槽与插件锁；Docker HEALTHCHECK 探测的 `/System/Ping` 恒 200，进程半死不活不会自愈。
- **R-M16**：SQLite 每连接页缓存 31.25 MiB × 16 连接；Delivery 直链缓存无条数上限且 key 含 UA；VTT 字幕缓存 32 条 × 10 MiB 理论 320 MiB；discover `memLRU` 不限单条字节；organize `seen` 映射只增不减。

## 决策

### R-M13（调度与订阅一致性）
1. `KernelScheduler` 事件触发改为 **dirty 标记 + 补跑**：运行中收到的事件不再丢弃，置 `dirty`；runner 用 `dirty.Swap(false)` 判定并补跑（Swap 而非 Store+Load，保留运行期间置位的标记），连续补跑上限 8 次；新增 `Debounce` 字段合并窗口内的连续触发。`running` 原子量仍是唯一非重叠守卫，`RunNow`/周期触发与之严密配合。
2. `updateIntentState` 读写当前 `(state, last_reason)`，**不变则不写不发事件**；进度簿记（`persistSeriesProgress`）仍可刷新 `updated_at`，但不产生状态突变与事件。
3. 订阅 `awaiting_confirm` 在 **30 分钟 TTL** 内不重解析（`awaitingConfirmStillFresh`），不再覆盖用户正在确认的手动候选。
4. `fulfillOpenIntentsForWork` 对剧集订阅改走 `refreshSeriesSubscriptionProgress` 按期望集缺口判定 fulfill，不再「任一源可播即 fulfill」。
5. 未知集数不再 fallback `[1]`：返回空目标集，重置剧集 `enrichment_state='basic'` 触发元数据富化，intent 保持 wanted 并记录 awaiting enrichment。

### R-M14（RateBudget 全入口收口）
1. `Manager.SetRateBudget` 挂接共享预算；`ListDir` / `WatchChanges` / `ResolveStream` 经 `waitRateBudget`（阻塞、受调用方 deadline 约束），`ResolveCandidates` 经非阻塞 `allowRateBudget`，全部失败时返回 `kernel.ErrRateLimited`。同步、播放解析、候选搜索、手动浏览共享单一限速咽喉点，strm 层原 `waitBudget` 调用移除以避免双扣令牌。
2. 富化管线仅当 `tp != nil`（真实发生了上游探测）才 `RecordSuccess`；空探测不再清掉真实风控退避。
3. `PollActiveAcquisitions` 先按任务目标 provider 调新增的 `RateBudget.WaitAvailable`（**peek 不消费**、30s 上限），令牌由 `PollAcquisition` 自身的 `Allow` 消费，吞吐从「每轮 1 个」恢复为按令牌节奏推进。

### R-M15（超时与深度健康）
1. `sdk/pluginv2` 新增 `invoke`：全部 RPC 按 `DefaultRPCTimeouts` 类型默认超时执行（Handshake/Health 10s、ListDir/ResolveStream 30s、WatchChanges/目录类 60s、ResolveCandidates 90s、Transfer 30~60s）；调用方更早的 deadline 恒获胜——调用只能缩短默认值。
2. `SchedulerJobSpec.ExecTimeout`（默认 30 分钟）：`executeHeld` 为每个 job 注入超时 ctx（与调用方 deadline 取更早者），挂死 job 被取消并释放守卫。
3. 新增 `GET /health/deep`（无鉴权、无副作用）：聚合 `KernelScheduler.DeepHealth()`（job 卡死/周期任务失联检测）与 `strm.PluginLockHealth`（持锁超 15 分钟判定 wedged）；健康 200、异常 503。`deploy/Dockerfile` HEALTHCHECK 由 `/System/Ping` 切换至 `/health/deep`。

### R-M16（内存预算）
1. SQLite `cache_size` 31.25 MiB → **8 MiB/连接**，`MaxIdleConns` 8 → 4（暖缓存 32 MiB）。
2. Delivery 直链缓存改 **1024 条有界 LRU**（`container/list` + 反向索引，命中前移、失效/清空同步移除）。
3. VTT 字幕缓存改 **总字节预算 32 MiB + 32 条**（先淘汰过期再淘汰最旧，超预算单条不入缓存）。
4. discover `memLRU`：单条 ≤ 4 MiB（超限拒存）+ 总量 ≤ 32 MiB 字节记账淘汰。
5. organize `seen` 稳定性映射封顶 50000 条，超限淘汰最旧 `firstSeen`。

## 后果

- 正面：上游 Resolver/网盘请求风暴消除；真实风控退避不再被假成功清除；单次插件半开连接可自愈（RPC 超时 → job 超时 → 深度健康 503 → Docker 重启）；常驻内存各缓存均有确定上界。
- 权衡：事件合流使一次运行覆盖一批事件（语义为「至少一次后置运行」，无丢失）；阻塞式 Wait 使手动浏览在预算耗尽时最多等待调用方 deadline；`/health/deep` 为无鉴权端点但仅暴露聚合状态布尔与任务名，无敏感信息。
- 发布侧：无配套变更需求；旧客户端对 `/System/Ping` 的使用不受影响。

## 验证

- 红绿测试：`internal/kernel/scheduler_rm13_test.go`（事件合流、ExecTimeout、updateIntentState 去重、awaiting_confirm TTL、未知集数、轮询吞吐、WaitAvailable 不消费）、`internal/pluginmgr/marketplace_rm14_test.go`、`sdk/pluginv2/client_rm15_test.go`、`internal/strm/pluginlock_rm15_test.go`、`internal/adminapi/health_rm15_test.go`、`internal/delivery/engine_rm16_test.go`、`internal/discover/cache_rm16_internal_test.go`。
- 每项修复均在旧实现上验证红、新实现转绿（详见执行记录 13）。
