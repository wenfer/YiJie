# ADR-020：用户进度/收藏唯一事实源与只读投影收敛

- 状态：Accepted
- 日期：2026-12-26
- 关联：ADR-001、ADR-014、ADR-015；评审 R-M09（B2-4，技术线 M-04）

## 背景

2026-12-26 评审指出 `user_work_state` 与 `user_item_data` 构成双事实源互写：

1. `WorkGraph.SetUserWorkState` 写 `user_work_state` 后以 `_, _ =` 镜像所有同 Work 的 `user_item_data`，且全字段覆盖、吞掉 SQL 错误。
2. Jellyfin `updateUserProgressLocked` / `setPlayedFlag` / `setFavoriteFlag` 先读 `user_item_data` 再全量写，随后 `mirrorUserItemStateToWorkGraph` 读回并再调 `SetUserWorkState` 全字段覆盖，一次上报最多 3 次写；Web `updatePlayerUserProgressLocked` 另写 `user_item_data` 后再调 `SetUserWorkState`。
3. 读路径大面积仍读 `user_item_data`，Web 详情用「谁非零用谁」合并两表，无法表达取消收藏 `0`；`user_item_data` 的 `is_favorite = CASE WHEN ... = 1 OR excluded.is_favorite = 1 THEN 1 ELSE 0 END` 使旧投影中的收藏位无法清除。两端 `playMu` 不同且字段级并发写无事务保护，互相覆盖回跳。

## 决策

1. **唯一权威源与唯一写入口**：`user_work_state` 是进度/已播/播放次数/收藏的唯一权威事实源。新增 `WorkGraph.PatchUserWorkState(UserWorkStatePatch)` 作为**唯一写入口**，提供字段级 patch（含 `IncrementPlayCount`），在单个 `_txlock=immediate` 事务内读权威值、应用 patch、UPSERT `user_work_state`，并**在同一事务内**把结果投影回 `user_item_data`；投影 SQL 错误必须返回，不再 `_, _` 吞错。`SetUserWorkState` 退化为全字段 patch 的薄封装。
2. **删除所有平行写入与合并逻辑**：Jellyfin `/Users/{id}/PlayingItems` 进度与 `MarkPlayed`/`MarkFavorite`、`updateUserProgressLocked`、`setPlayedFlag`、`setFavoriteFlag` 以及 Web `updatePlayerUserProgressLocked`、`handlePlayerSession` 续播位置、Web 详情 `handleAdminItemDetail` 一律以 `user_work_state` 为准并经 `PatchUserWorkState` 写入；删除 `mirrorUserItemStateToWorkGraph`、OR 收藏合并与「谁非零用谁」读合并。仅当 item 未关联 Work（`work_id = ''`）时，才允许直接读写 `user_item_data`。
3. **保留 `user_item_data` 为只读投影**：Jellyfin、Web、Discover 共 56 处既有读路径按 `media_items.id` 关联 `user_item_data`。为避免一次性改写全部读 SQL 引入回归，`user_item_data` 保留为由 `user_work_state` 单事务维护的**只读投影**（精确覆盖全部 5 个状态列，不做 OR/非零合并）；任何业务代码不得再把它当作可写事实源。
4. **存量收敛迁移**：迁移 `028_user_state_converge.sql` 按 `media_items.work_id` 将 `user_item_data` 历史状态（进度取大、played/favorite 取或、play_count 取大、时间取较新）合并入 `user_work_state`，再由权威值回填投影，消除历史不一致。

## 后果

- Web 与 Jellyfin 端收藏/进度不再互相覆盖回跳，取消收藏写 `0` 可正确生效，字段级 patch 避免先读后全量写导致的并发丢状态。
- 权威与投影在单事务内一致，投影写入失败会使整个状态变更回滚并报错，不再静默丢状态。
- 只读投影的约束需在后续代码中遵守：新增状态写入路径必须调用 `WorkGraph.PatchUserWorkState`，禁止直接 `INSERT/UPDATE user_item_data`。
