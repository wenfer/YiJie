# ADR-003: Unified Delivery Engine (`internal/delivery`)

- **Status**: Accepted
- **Date**: 2026-12-08
- **Scope**: `internal/delivery/**`, `delivery_traces` schema integration, and integration across `internal/jellyfin`, `internal/strm`, `internal/livetv`, and Console diagnostics

## Context

Previously, media stream delivery and outbound HTTP safety were duplicated across three subsystems:
1. `internal/jellyfin/handlers_playback.go`: local file serving (`Range` / `HEAD`) with ad-hoc status capture.
2. `internal/strm/strm.go`: virtual/HTTP `.strm` resolution, singleflight link cache, 302 vs proxy routing, 403 retry, and its own SSRF/private-IP validator and `http.Client`.
3. `internal/livetv/service.go`: LiveTV infinite stream proxying, M3U8 relative-URL rewriting, chunked flushing, and a second copy of the SSRF/CGNAT/proxy dialer and redirect checker.

This duplication violated the single-delivery-base invariant in `AGENTS.md` and `docs/KERNEL_ARCHITECTURE.md` Section 4.1, and left playback routing without a unified diagnostic trail (`delivery_traces`).

## Decision

Introduce a single, cross-platform `internal/delivery` package that consolidates all stream delivery paths, outbound SSRF protections, and playback tracing behind one engine:

1. **Canonical SSRF & Outbound HTTP Guard (`ssrf.go`)**:
   - Single scheme/host/IP validator (`ValidateHTTPURL`, `ValidateStreamURL`, `CheckIP`) unconditionally blocking cloud metadata endpoints (`169.254.169.254`, `fd00:ec2::254`, `metadata.google.internal`, `metadata.goog`), link-local/multicast/unspecified ranges, and CGNAT (`100.64.0.0/10`), and blocking loopback/private LAN addresses unless explicitly listed in `AllowedLANHosts` (exact host, `*.suffix`, or CIDR).
   - `SafeDialContext` validates resolved DNS IPs immediately before dialing the validated IP directly to mitigate DNS rebinding.
   - `HTTPClient` enforces redirect hop limits, re-validates every redirect target against the SSRF guard, and strips `Cookie`, `Authorization`, `Proxy-Authorization`, and `X-Emby-Token` on cross-host redirects.
   - `RedactURL` and `RedactText` strip URL credentials, query tokens, and sensitive header/JSON values before any error, log, or trace is persisted.

2. **Decoupled Contracts & Trace Persistence (`types.go`)**:
   - `StreamResolver` interface decouples the engine from plugin runtime transport (`pluginmgr`), allowing `yijie.plugin.v2` `StoragePlugin.ResolveStream` adapters and deterministic test doubles.
   - `TraceStore` interface with `SQLiteTraceStore` targeting the canonical `delivery_traces` table (`id`, `work_id`, `source_id`, `client_name`, `decision`, `fallback_reason`, `upstream_status`, `latency_ms`, `created_at`, capped synchronously to the latest 5 rows via `DefaultMaxDeliveryTraces = 5`) and a bounded `MemoryTraceStore` fallback when DB is `nil`.

3. **Unified Delivery Engine (`engine.go`)**:
   - `DeliverLocal`: serves local files via `http.ServeContent` with accurate container MIME typing, full `Range` (206) and `HEAD` support, and `direct` trace recording.
   - `DeliverVirtual`: resolves virtual cloud references with singleflight coalescing, bounded TTL caching, proactive pre-expiry refresh (capped to prevent short-TTL thrashing, with graceful fallback to still-valid cached links on transient resolver errors), `redirect_302` vs `proxy` routing (mandating proxy whenever upstream returns custom headers or the caller sets `ForceProxy`), and automatic cache invalidation + refresh retry on upstream `403 Forbidden` (up to 3 total attempts) with structured fallback traces.
   - `DeliverRemoteStream`: serves both remote HTTP media URLs and LiveTV infinite streams (supporting M3U8 relative URL rewriting and immediate chunked `http.Flusher` streaming with no total `Client.Timeout`) through the exact same SSRF guard and header-allowlist proxy.
   - `ListTraces`: exposes filtered playback trace queries for Console one-click playback diagnostics.

## Invariants & Consequences

- **Security invariants**: No module outside `internal/delivery` should implement a parallel streaming proxy or SSRF validator. Upstream requests only forward allowlisted headers (`Cookie`, `Authorization`, `Referer`, `User-Agent`); downstream responses only copy allowlisted content headers (`Content-Type`, `Content-Length`, `Content-Range`, `Accept-Ranges`) and never leak `Set-Cookie` or `Location`.
- **Observability**: Every local, virtual, and remote/live delivery attempt emits a structured `DeliveryTrace` (with redacted error/fallback details) persisted to `delivery_traces` and optionally forwarded via `OnTrace` to the kernel Event Bus.
- **Integration**: `internal/jellyfin`, `internal/strm`, `internal/livetv`, and Console diagnostics APIs are wired to `internal/delivery.Engine`, retiring duplicate proxy and SSRF helpers and keeping `delivery_traces` bounded to the latest 5 records.
