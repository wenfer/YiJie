# ADR-004: M2 Unified KernelScheduler, Series Episode Auto-Completion, and Smart Collections

## Status
Accepted (M2)

## Context
After M1 established the clean-slate Domain Kernel (`media_works`, `media_sources`, `work_intents`, `acquisition_tasks`, `user_work_state`, `delivery_traces`, `virtual_mounts`), three architectural gaps remained before M2 completion:
1. `cmd/yijie/main.go` still ran six independent `startPeriodicLoop` (`time.Ticker`) goroutines with no unified observability, panic isolation, manual trigger API, or event-driven coordination (`AGENTS.md` §2).
2. `work_intents` supported movie-level `want`/`subscribe`, but lacked season/episode targeting and incremental episode-gap completion for ongoing TV series.
3. Favorites, fulfilled subscriptions, top-rated works, and recently added media were not yet projected into a single `SmartCollections` model consumable by both Jellyfin `BoxSet` clients (Infuse/VidHub/Swiftfin) and the Web Cinema surface.

## Decision

### 1. Migration `014_kernel_m2.sql`
Extend `work_intents` additively (preserving all existing rows and foreign keys):
- `target_season INTEGER NOT NULL DEFAULT 0`
- `target_episodes_json TEXT NOT NULL DEFAULT '[]'`
- `fulfilled_episodes INTEGER NOT NULL DEFAULT 0`
- `total_episodes INTEGER NOT NULL DEFAULT 0`

Add covering lookup indexes:
- `idx_media_works_parent_kind ON media_works(parent_work_id, kind)` for fast series -> episode graph traversal.
- `idx_work_intents_type_state ON work_intents(intent_type, state, updated_at DESC)` for due subscription scheduling.

### 2. Unified `KernelScheduler` (`internal/kernel/scheduler.go`)
Replaces ad-hoc `time.Ticker` loops with a single observable scheduler:
- Named job registration (`SchedulerJobSpec`: `ID`, `Name`, `Interval`, optional `TriggerTopics` on `EventBus`, `Run` callback).
- Per-job atomic non-overlapping execution guard so slow jobs never pile up.
- Panic recovery converting panics into structured `last_error` without terminating the server.
- First-class observability (`ListJobStatus() []SchedulerJobStatus`) and manual invocation (`RunNow(ctx, jobID)`) for the Console dashboard.
- Paired with `RateBudget.ListProviderStatuses() []RateBudgetStatus` to expose per-provider token capacity and risk-control backoff windows.

### 3. Series Episode-Gap Reconciliation (`internal/kernel/series_subscribe.go`)
- `ReconcileSeriesSubscription(ctx, intentID)` inspects a `subscribe` intent targeting a `series` work, computes the target `(season, episode)` set, detects missing slots against existing playable child `episode` works/sources, upserts missing child episode works, and resolves/scores/transfers **only** missing episodes (skipping episodes that already have active `pending`/`running` acquisition tasks).
- `CompleteAcquisition` updates `fulfilled_episodes` / `total_episodes` on series subscriptions and transitions the parent subscription intent to `fulfilled` only once all target episodes are playable.
- `ReconcileDueSubscriptions(ctx)` and `PollActiveAcquisitions(ctx)` serve as scheduled jobs registered on `KernelScheduler`.

### 4. Unified `SmartCollections` (`internal/kernel/collections.go`)
Synthesizes four canonical collections directly from single-source-of-truth tables (`user_work_state`, `user_item_data`, `work_intents`, `media_works`, `media_items`):
- `favorites` (`我的收藏`)
- `subscribed_ready` (`追更与想看已就绪`)
- `top_rated` (`高分精选`)
- `recently_added` (`最近入库`)

Each `SmartCollection` carries projected `media_items` IDs and work metadata so both Jellyfin `BoxSet` views and the Web Cinema surface share one consistent definition.

## Consequences & Invariants
- Zero new parallel state tables or ad-hoc polling tickers.
- v13 -> v14 migration is purely additive and verified with `PRAGMA foreign_key_check`.
- All M2 kernel components are 100% cross-platform and race-tested (`go test -race`).
