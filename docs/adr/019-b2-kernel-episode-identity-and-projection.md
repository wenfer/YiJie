# ADR-019：Episode 身份独立派生、Series→Episode 两层投影与虚拟同步差集收敛

- 状态：Accepted
- 日期：2026-12-26
- 关联：ADR-001、ADR-004、ADR-007、ADR-010；评审 R-M06 / R-M07 / R-M08 / R-M10（B2-1 / B2-2 / B2-3 / B2-5，技术线 M-01~M-05）

## 背景

2026-12-26 评审在内核数据一致性维度指出四项重大缺陷：

1. **R-M06（Episode 串集）**：`series_subscribe.go` 与 `reconciler.go` 把 Series 的 `CanonicalKeys` 原样赋给 Episode，而 Series `LocalKey` 非空；`workgraph.go:findExistingWorkTx` 按 `kind + local_key` 查重不带季集号，导致多集追更/整季转存后多集源全挂到同一个 Episode Work，标题互相覆盖。
2. **R-M07（父级模型读写矛盾）**：写入方普遍将 Episode `ParentWorkID` 设为 Series Work ID，而投影 `ensureProjectedItemTx` 却按 Season 中间层解析，把 Series item 的 `parent_id`（实为 `libraryID`）写成 Episode 的 `series_id`；已有 item 分支从不修正层级列，导致 Jellyfin `/Shows/{id}/Episodes` 与 Web 详情查不到剧集。
3. **R-M08（裸投影顶替扫描 item 与技术参数清零）**：`MountSource` 先建随机 `itm_` 裸 item 再匹配已有 `sourceID`，UPDATE 分支无条件覆盖未传的 codec/width/bitrate，`priority=0` 强改 100；`workgraph_sync.go` 与 `organize.go` 另起平行 SQL 补丁强制 `health_state='healthy'` 且吞错。
4. **R-M10（虚拟同步孤立 Episode 与远端删除不卸载）**：`virtual_mount.go:mountVirtualEntry` 建 Episode 不传 `ParentWorkID` 也不建 Series；全量 BFS 只逐个挂载，不对 `seen` 做差集软卸载，远端删除或漏推删除事件后条目永久假健康。

## 决策

1. **Episode 身份独立派生（R-M06）**：
   - 新增 `WorkGraph.DeriveEpisodeCanonicalKeys(series, season, episode)`：仅返回按 `(series.LocalKey, season, episode)` 派生的 `LocalKey`，**不继承 Series 的 TMDB/IMDB/Douban/Bangumi 剧级外部 ID**；Series `LocalKey` 为空时退化为 `series:<title>[:<year>]` 再附季集号。
   - `series_subscribe.go` 与 `reconciler.go` 的 Episode `UpsertWork` 改用此函数；`virtual_mount.go` 的 Episode 同样改用。
   - `findExistingWorkTx` 的 `local_key` 查重对 `episode` 附 `season_number + episode_number`、对 `season` 附 `season_number`；无集号（`episode_number <= 0`）的非季源禁止经剧级外部 ID 或 parent/season 合并进编号 Episode。
   - 迁移 `027_kernel_episode_identity_and_projection.sql` 将存量 Episode 的 `local_key` 与 `canonical_keys_json.local_key` 从 Series 值重算为独立季集键。

2. **统一 Series→Episode 两层契约（R-M07）**：
   - Episode 的 `ParentWorkID` 指向 Series Work；投影层新增 `projectedHierarchyTx` 统一解析：Episode 的 `parent_id` 与 `series_id` 均指向 Series item，`season_id = NULL`，不再读取 `Series item.parent_id`（那是 `libraryID`）。仅在父 Work 本身是 `season` 的遗留三层数据时保留 Season 中间层。
   - `ensureProjectedItemTx` 的**已有 item 与新建 item 两个分支**均按该层级写入/校准，每次挂载自愈存量错误层级列；迁移 027 同步修复存量 `media_items`。

3. **MountSource 单一事务投影与字段掩码（R-M08）**：
   - 先按显式 ID / `(work_id, provider_id, remote_ref)` / `(provider_id, remote_ref)` / `file_path` 解析已有 source，再以 `oldItemID` 或显式 `PreferredItemID` 作为优先投影目标调用 `ensureProjectedItemTx`，**命中已有扫描 item 时保留其海报/NFO/层级/技术参数**，不再先建裸 `itm_` 顶替。
   - UPDATE 分支对 `container/video_codec/audio_codec/width/height/bitrate/size_bytes/runtime_ticks` 采用字段掩码（仅非零覆盖）并合并 `tech_profile_json`；`priority=0` 仅保留旧值，默认 100 仅作用于 INSERT。
   - `MountSourceInput` 新增 `PreferredItemID` 与 `SuppressEvent`；`library/workgraph_sync.go` 与 `organize/organize.go` 删除平行 SQL 补丁，统一走 `MountSource` 事务，由调用方按需发带完整元数据的 `TopicSourceMounted`（避免重复事件与吞错）。

4. **虚拟同步归组与差集软卸载（R-M10）**：
   - `mountVirtualEntry` 对 Episode 按 `(plugin, 剧名, 年份, TMDB)` 归组 Series Work 并传 `ParentWorkID`，Episode 键改用 `DeriveEpisodeCanonicalKeys`。
   - 仅当**从挂载根开始的完整、无截断全量遍历**正常结束（非 checkpoint 续跑、非分页暂停、无取消、无风控）时，对 `seen` 差集逐条 `UnmountSource(hard=false)` 并发布 `TopicSourceRemoved`；中断与风控严禁差集清理，Work 与用户状态始终保留。

## 后果

- 存量库打开时自动应用迁移 027，修复 Episode 独立键与投影层级；已经合并为一个 Work 的历史多集源需结合各 `media_sources.file_path` 再逐条拆分（本迁移不猜测拆分历史串集的 UserWorkState 归属）。
- 投影写入收敛到 `WorkGraph.MountSource` 单事务，减少幽灵重复条目与技术参数清零；部分挂载只带 container/size 时不再抹掉已探测 codec/分辨率/码率。
- 虚拟挂载完整全量同步现在会自动软卸载远端已删条目（保留 Work 与进度），分页暂停/断点续跑/风控中断时不做差集清理，避免误删。
- R-M09（`user_work_state` / `user_item_data` 双事实源）涉及 56 处读写与全部读路径迁移，拆为独立批次处理。
