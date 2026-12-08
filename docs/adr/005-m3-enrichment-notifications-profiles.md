# ADR-005: M3 Progressive Enrichment Pipeline, Encrypted Notification Channels, and v2 Catalog Integration

## Status
Accepted (M3)

## Context
With M1 and M2 in place, YiJie ingests local and virtual cloud media instantly into `media_works` and `media_sources` and orchestrates subscriptions via `KernelScheduler`. To complete the full content lifecycle without sacrificing 100k-scale ingestion speed or cloud account safety (Constitution Axiom 5):
1. Newly mounted works should be playable immediately in `basic` state, while metadata scraping and FFprobe technical stream inspection run lazily in bounded batches that strictly respect user `locked_fields_json` and per-provider `RateBudget` cooldowns.
2. Users need event-driven notifications (`intent.fulfilled`, `intent.awaiting_confirm`, `intent.failed`, `source.mounted`) across Webhook, Telegram, Feishu, and WeCom without duplicating SSRF protections or leaking credentials at rest or in logs (`AGENTS.md` §2–3).
3. Operators need validated custom `QualityProfile` CRUD with safe deletion guards, and viewers need external v2 `CatalogPlugin` feeds surfaced seamlessly alongside TMDB/Douban in Discover.

## Decision

### 1. Migration `015_kernel_m3.sql`
- Creates `notification_channels(id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at)` with `CHECK (kind IN ('webhook', 'telegram', 'feishu', 'wecom'))` and `idx_notification_channels_enabled`.
- Adds `idx_media_works_enrichment ON media_works(enrichment_state, updated_at)` to power O(log N) lazy enrichment batch selection.

### 2. Progressive `EnrichmentPipeline` (`internal/kernel/enrichment.go`)
- Decoupled from scraper/probe/plugin internals via `MetadataEnricher` and `SourceProber` interfaces.
- State transitions: `basic` / `failed` -> `enriching` (atomic compare-and-set in SQLite) -> `enriched` (or `failed` on unrecoverable errors).
- **Locked-field safety**: metadata patches flow through `WorkGraph.UpsertWork`, guaranteeing fields listed in `locked_fields_json` are never overwritten.
- **Cloud risk-control safety**: probing virtual cloud sources checks `RateBudget.Allow(providerID)` first; when a provider is in backoff or returns `ErrRateLimited`, enrichment defers cleanly back to `basic` without hammering upstream APIs or marking the work failed.
- **Bounded async reactivity**: `StartEventListener(ctx)` listens to `TopicSourceMounted` and newly created `TopicWorkUpserted` events using a bounded non-blocking work queue, complemented by periodic `EnrichPendingBatch(ctx, limit)` on `KernelScheduler`.

### 3. Encrypted SSRF-Guarded Event Notifications (`internal/notify`)
- Reuses `internal/delivery.Guard` (`ValidateHTTPURL`, `HTTPClient`, `RedactURL`/`RedactText`) for all outbound webhook/bot requests — zero parallel SSRF or HTTP proxy code.
- Encrypts `endpoint_enc` and `secret_enc` using `internal/crypto` with the server master key; list APIs and error messages return only masked endpoints and `has_secret: bool`.

### 4. Quality Profile Validation & v2 Catalog Discover
- `ValidateQualityProfile` enforces valid names, resolution tokens, confidence (`[0, 1]`), score (`[0, 100]`), and size bounds; `DeleteQualityProfile` blocks deletion of the default profile or any profile referenced by `work_intents`.
- `discover.Service` accepts an `ExternalCatalogProvider` adapter backed by running v2 `CatalogPlugin` instances, merging feeds and search results via canonical key deduplication.

## Consequences & Invariants
- Zero plaintext notification URLs/tokens in SQLite, API responses, or logs.
- Zero blocking on `EventBus` during lazy enrichment or notification dispatch.
- v14 -> v15 migration is additive and verified with `PRAGMA foreign_key_check`.
