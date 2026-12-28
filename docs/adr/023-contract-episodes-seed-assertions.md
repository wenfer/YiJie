# ADR-023: 契约自检 Episodes 种子数量与字段归属断言收严（R-M18 收尾）

- 状态：Accepted
- 日期：2026-12-28
- 关联：评审 R-M18（本地测试与契约自检形成「假门禁」）；ADR-019（R-M07 Series→Episode 投影）；ADR-011（Jellyfin 12.4.0 基线）

## 背景

评审 R-M18 指出：`internal/contract` 对 `GET /Shows/{id}/Episodes` 仅断言 HTTP 200（第 1 步已加宽为「非空 ≥2 + SeriesId 归属 + foundEp1」），但仍存在两类漏检：

1. **宽松数量口径**：`TotalRecordCount >= 2 && len(Items) >= 2` 在种子恰好 2 集的前提下，若投影层产生**重复 Episode 行**（R-M07 同类缺陷）或**数量虚增**，契约仍显示「全通过」——正是 R-M18 要防的「假门禁掩盖剧集事故」。
2. **字段归属未验**：`SeasonId`、`ParentId`、`IndexNumber`、`ParentIndexNumber` 逐条目归属从未被校验；SeasonId 指向不存在的 Season item、集号重复/缺失、季号错误都会静默通过。

此外 `contract-test`（Makefile 与 CI）均未在 `-race` 下运行，jellyfin/delivery 并发路径缺少 race 覆盖（第 1 步已把核心 5 包 `-race` 纳入 `make test`，contract 自检是遗留缺口）。

## 决策

1. **抽出纯函数 `verifyEpisodesSeedContract(episodes, total, seasons, seriesID)`**（`internal/contract/contract.go`），返回违规明细列表，空列表即通过。`Runner.Execute` 的 P0 Episodes 断言改为调用该函数，违规明细拼入 `CaseResult.Detail` 便于定位。
2. **收严断言口径**：
   - 种子数量**精确等于 2**（`total` 与 `Items` 长度均须 `== contractSeedEpisodeCount`），拒绝「至少 N」口径下的重复行虚增；
   - Item `Id` 唯一；
   - `Type == "Episode"` 且 `SeriesId == seriesID`；
   - `SeasonId` 非空且必须命中 `/Seasons` 返回的某个 Season item；
   - `ParentId == 自身 SeasonId`（本地扫描为 Jellyfin 三层结构 Series→Season→Episode，Episode.ParentId 指向所属 Season item，与 `internal/library` 扫描器 `parentID=seasonID` 写入及客户端经 ParentId 上钻导航的语义一致）；
   - `IndexNumber` 非空、落在 `1..2` 且不重复；
   - `ParentIndexNumber` 非空且 `== 1`（Season 01）；
   - 违规明细必须点名 item Id 与字段名。
3. **Makefile 与 CI 的 `contract-test` 统一改为 `go run -race ./cmd/yijie contract-test`**，契约自检与 `build` 门禁其余步骤同受 race 检测覆盖（实测单次约 1m13s，CI 时限内）。

## 红绿验证

`internal/contract/contract_rm18_test.go` 9 个场景：宽松旧口径下 6 个场景红（重复行、幻影 Season、重复/缺失 IndexNumber、错季号、错 ParentId、明细不含字段名）；收严后全绿。收严断言接入真实 fixture 后即抓出**断言口径与实现语义不一致**（ParentId 指 Season 而非 Series），按协议语义修正口径后 `overall_passed=true`、P0 26/26。

## 后果

- 契约门禁对「Episodes 空/重复/字段归属错」三类缺陷不再静默放行，掩盖事故窗口关闭，R-M18 关闭。
- 契约自检进入 race 覆盖；若未来 fixture 种子变更（如增集），仅需同步 `contractSeedEpisodeCount` 与断言区间。
