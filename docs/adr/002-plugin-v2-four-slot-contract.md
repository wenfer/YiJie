# ADR-002: `yijie.plugin.v2` Four-Slot Orthogonal Plugin Contract & Sandbox Boundary

- **Status**: Accepted
- **Date**: 2026-12-08

## Context

YiJie enforces a strict kernel boundary: external catalog metadata providers, cloud storage adapters, resource resolvers, and transfer/download bridges must run out-of-process as untrusted plugins inside the Linux 5-layer OS sandbox (`cgroup v2`/`prlimit`, Landlock, `seccomp-bpf`, user/net namespace, and UDS outbound domain-allowlist proxy).

The `yijie.plugin.v1` contract coupled storage lifecycle (`Handshake`, `Health`, `ListDir`, `GetPlayURL`) with an ad-hoc `ExtendedPlugin` (`Search`, `AddOffline`, `Download`, `TaskStatus`), lacked incremental directory change tracking (`WatchChanges`), lacked structured work identity and technical profiles (`CanonicalKeys`, `TechProfile`), and could not carry `work_id` end-to-end from resolution through transfer completion into `media_sources`.

## Decision

Introduce **`yijie.plugin.v2`** (`contract_version: "2.0"`) as a clean-slate, four-slot orthogonal gRPC contract over Unix Domain Sockets (UDS) using the gRPC JSON codec:

### 1. Orthogonal Services & Capability Slots

Every v2 plugin implements `PluginCore` plus any non-empty subset of four orthogonal capability slots:

| Service | Capability Slot | RPCs | Responsibility |
|---|---|---|---|
| `yijie.plugin.v2.PluginCore` | *(mandatory)* | `Handshake`, `Health`, optional `QRAuthStart`, `QRAuthPoll` (`auth.qrcode`) | Strict `2.0` contract negotiation, config injection, health/backoff reporting, and optional QR login |
| `yijie.plugin.v2.CatalogPlugin` | `catalog` | `SearchCatalog`, `GetWorkDetail`, `ListFeed` | Feeds, search, and canonical work metadata carrying standard external IDs (`tmdb`, `imdb`, `douban`, `bangumi`) |
| `yijie.plugin.v2.StoragePlugin` | `storage` | `ListDir`, `WatchChanges`, `ResolveStream` | Direct virtual-source directory listing, cursor-based incremental change sync, and direct-link resolution (`redirect` / `proxy`) |
| `yijie.plugin.v2.ResolverPlugin` | `resolver` | `ResolveCandidates` | Maps canonical `Work` identity (and optional season/episode range) to scored `ResourceCandidate` items with `TechProfile` and opaque `resource_token` |
| `yijie.plugin.v2.TransferPlugin` | `transfer` | `SubmitTransfer`, `GetTransferStatus`, `CancelTransfer` | Executes transfer/download jobs carrying `work_id` and returns target `remote_ref` artifacts on completion for direct zero-guess binding into `media_sources` |

### 2. Strict Manifest & Sandbox Permission Schema

- `contract_version` MUST equal `"2.0"`. Legacy v1 versions (`1.x`) and v1 capability names (`L1.*`, `L2.*`) are rejected during manifest validation and `Handshake`.
- `capabilities` MUST declare at least one functional slot (`catalog`, `storage`, `resolver`, `transfer`) and may include `auth.qrcode`.
- At server construction (`sdk/pluginv2.NewServer`), declared capability slots are strictly cross-checked against implemented Go interfaces; undeclared slots are never registered on the gRPC server.
- `permissions` declares least-privilege sandbox boundaries:
  - `network_domains`: exact hostnames or `*.domain` allowlist enforced by the core UDS outbound proxy (`YIJIE_OUTBOUND_PROXY_SOCK`) and SDK HTTP client helpers.
  - `read_paths` / `write_paths`: absolute filesystem paths enforced by Landlock and SDK path helpers.
  - `resource_limits`: optional `max_memory_mb`, `max_cpu_milli`, `max_open_files`, `max_pids` mapped to OS sandbox limits.

### 3. Cross-Platform SDK & Transport

- `sdk/pluginv2` (types, manifest validation, UDS gRPC server/client, outbound proxy HTTP client) uses standard POSIX UDS and has no `//go:build linux` restriction, allowing unit and loopback UDS integration tests to run natively on macOS and Linux while the host kernel still enforces the Linux 5-layer OS sandbox in production.
- Secrets (`config` values such as tokens/cookies) are passed only over the private `0600` UDS during `Handshake` and must never be written to logs, errors, or cross-plugin responses.

## Consequences & Invariants

- **Zero v1 Leakage**: Core plugin management and external plugins target a single clean `2.0` contract with orthogonal slot composition.
- **Direct Work Binding**: `SubmitTransfer` accepts `work_id` and `GetTransferStatus` returns `work_id` + target `remote_ref` (and optional multi-file `artifacts`), eliminating fragile post-download filename guessing.
- **Virtual-First Storage**: `StoragePlugin.ListDir` + `WatchChanges` + `ResolveStream` feed virtual `MediaSource` records directly into the Work Graph and Unified Delivery Engine without requiring `.strm` files on disk.
- **Sandbox Integrity**: Plugins inside the Linux netns sandbox have no direct internet access and route all outbound HTTP(S) through `YIJIE_OUTBOUND_PROXY_SOCK` via `pluginv2.HTTPClient`.
