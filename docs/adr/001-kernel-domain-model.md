# ADR-001: M1 Clean-Slate Domain Kernel & Event-Driven Reconciler

## Status
Accepted (M1; §1.8 amended by ADR-010)

## Context
YiJie's legacy schema centered around physical file paths (`media_items` + `media_sources` keyed by `file_path` and `.strm` files) and disconnected polling loops. Under that model:
- The same logical film or episode across local disks and cloud netdisks fragmented into duplicate library entries.
- Removing or migrating a storage source risked losing user watch progress, play counts, and favorites.
- Cloud media required writing intermediate `.strm` files to disk.
- Want-to-watch / auto-acquisition lacked a declarative state machine separating **Favorite** from **Intent** and decoupling kernel orchestration from external plugins.

Per [CONSTITUTION.md](../CONSTITUTION.md) (Axioms 1–3, 5) and [KERNEL_ARCHITECTURE.md](../KERNEL_ARCHITECTURE.md), M1 introduces the orthogonal Clean-Slate Domain Kernel (`internal/kernel`) and SQLite migration `013_kernel_m1.sql`.

## Decision

### 1. Orthogonal Domain Schema (`013_kernel_m1.sql`)
1. **`media_works`**: First-class logical work (`movie`, `series`, `season`, `episode`, `video`) anchored by canonical external keys (`tmdb`, `imdb`, `douban`, `bangumi`) stored in both `canonical_keys_json` and partial-indexed columns (`tmdb_id`, `imdb_id`, `douban_id`, `bangumi_id`), plus `local_key` for unmatched home videos/local files (Axiom 1).
2. **`media_sources` (Backward-Compatible Evolution)**: Safely migrated using `PRAGMA foreign_keys = OFF` table rebuild without breaking `external_subtitles(source_id)` foreign keys or existing Jellyfin/library queries. Adds:
   - `work_id` (`REFERENCES media_works(id) ON DELETE CASCADE`)
   - `provider_id` (e.g., `local`, `pan115`, `openlist`, `live`)
   - `source_kind` (`local` | `virtual` | `live`)
   - `remote_ref`, `tech_profile_json`, `priority` (higher integer = preferred source, default `100`), `health_state` (`healthy` | `degraded` | `unavailable`)
   - Makes `item_id` and `library_id` nullable so kernel sources can exist prior to library projection, while preserving `ON DELETE CASCADE` when projected.
   - Adds `media_items.work_id` so multiple sources under one `Work` project deterministically onto a single `media_items` row per library for multi-version playback in Jellyfin/Infuse.
3. **`quality_profiles`**: Named scoring policy definitions (`rules_json`) with built-in presets (`balanced_1080p`, `uhd_hdr`, `fast_compact`).
4. **`work_intents`**: User declarative desired state (`want` | `subscribe`), autonomy mode (`auto` | `manual`), `quality_profile_id`, lifecycle state (`wanted` -> `resolving` -> `awaiting_confirm` -> `acquiring` -> `fulfilled` | `failed`), and scored candidate snapshot (`candidates_json`) when paused for human confirmation.
5. **`acquisition_tasks`**: Execution records binding an `intent_id` + `work_id` to a `resolver_plugin_id`, `transfer_plugin_id`, candidate metadata, progress, and resulting `bound_source_id`.
6. **`user_work_state`**: Unified per-user playback position, played flag, play count, and favorite state keyed by `(user_id, work_id)` — completely decoupled from `media_sources` and physical file paths so user state survives source unmounting or storage migration.
7. **`delivery_traces`**: Structured playback routing & fallback diagnostics (`work_id`, `source_id`, `client_name`, `decision`, `fallback_reason`, `upstream_status`, `latency_ms`, `created_at`).
8. **`virtual_mounts`**: Cloud directory mount configurations (amended by [ADR-010](010-cloud-local-strm-sync-and-notify-batching.md) to support managed local `.strm` mirrors alongside direct virtual mounts).

### 2. Kernel Package (`internal/kernel`, Cross-Platform)
- **`EventBus`**: Typed in-process pub/sub with non-blocking fan-out over topics `work.upserted`, `source.mounted`, `source.removed`, `intent.changed`, `acquisition.updated`, `delivery.traced`, `user_state.changed`. Replaces independent `time.Ticker` polling glue.
- **`WorkGraph`**: Canonical key deduplication across `tmdb`/`imdb`/`douban`/`bangumi` (merging newly discovered keys onto the existing `Work`), multi-source mounting with priority ordering and automatic Jellyfin `media_items` projection when a library is linked, soft/hard unmounting, and `user_work_state` persistence.
- **`QualityProfile` & `ScoreCandidate`**: Deterministic scoring over resolution, HDR format, video codec, subtitle language tags, size constraints, and confidence threshold.
- **`Reconciler`**: Pure domain state machine depending only on pluggable `CandidateResolver` and `TransferSubmitter` interfaces (zero direct imports of `internal/pluginmgr` or `sdk/pluginv2`). Auto-fulfills when a healthy playable source already exists; resolves & scores candidates; auto-submits transfers only when `autonomy_mode == "auto"` and top candidate meets quality & confidence gates; otherwise pauses in `awaiting_confirm` for `ConfirmCandidate`. On transfer completion, mounts the resulting `MediaSource` carrying the known `work_id` directly with zero filename re-guessing.
- **`RateBudget`**: Per-provider token-bucket limiter plus exponential backoff tracker (with jitterless deterministic cap/reset hooks) to protect cloud netdisk accounts from rate-limit bans (Axiom 5).

## Consequences & Invariants
- **No parallel state tables**: All future Cinema/Console/Jellyfin features converge on `media_works`, `media_sources`, `work_intents`, `user_work_state`, and `delivery_traces`.
- **External FK integrity**: Migration `013_kernel_m1.sql` preserves `external_subtitles.source_id -> media_sources.id` cascading behavior and passes `PRAGMA foreign_key_check`.
- **Cross-platform kernel**: `internal/kernel` carries no OS-specific build tags and runs natively on macOS and Linux (`CGO_ENABLED=0 GOOS=linux`).
- **Automated invariant tests**: Covered in `internal/kernel/*_test.go` for migration FK integrity, canonical dedup/merging, multi-source priority & fallback, user state survival on source removal, auto vs manual reconciliation, and rate-budget backoff.
