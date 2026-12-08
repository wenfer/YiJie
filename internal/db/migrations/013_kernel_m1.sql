-- 013_kernel_m1.sql: M1 Clean-Slate Domain Kernel tables and backward-compatible media_sources evolution.
-- PRAGMA foreign_keys = OFF

-- 1. First-class logical works anchored by canonical external keys (or local_key fallback).
CREATE TABLE IF NOT EXISTS media_works (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('movie', 'series', 'season', 'episode', 'video')),
    parent_work_id TEXT REFERENCES media_works(id) ON DELETE CASCADE,
    canonical_keys_json TEXT NOT NULL DEFAULT '{}',
    tmdb_id TEXT NOT NULL DEFAULT '',
    imdb_id TEXT NOT NULL DEFAULT '',
    douban_id TEXT NOT NULL DEFAULT '',
    bangumi_id TEXT NOT NULL DEFAULT '',
    local_key TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL,
    original_title TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    season_number INTEGER NOT NULL DEFAULT 0,
    episode_number INTEGER NOT NULL DEFAULT 0,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    locked_fields_json TEXT NOT NULL DEFAULT '[]',
    enrichment_state TEXT NOT NULL DEFAULT 'basic' CHECK (enrichment_state IN ('basic', 'enriching', 'enriched', 'failed')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_media_works_kind_parent ON media_works(kind, parent_work_id, season_number, episode_number);
CREATE INDEX IF NOT EXISTS idx_media_works_tmdb ON media_works(kind, tmdb_id, season_number, episode_number) WHERE tmdb_id != '';
CREATE INDEX IF NOT EXISTS idx_media_works_imdb ON media_works(kind, imdb_id, season_number, episode_number) WHERE imdb_id != '';
CREATE INDEX IF NOT EXISTS idx_media_works_douban ON media_works(kind, douban_id, season_number, episode_number) WHERE douban_id != '';
CREATE INDEX IF NOT EXISTS idx_media_works_bangumi ON media_works(kind, bangumi_id, season_number, episode_number) WHERE bangumi_id != '';
CREATE INDEX IF NOT EXISTS idx_media_works_local_key ON media_works(kind, local_key) WHERE local_key != '';
CREATE INDEX IF NOT EXISTS idx_media_works_title ON media_works(title);
CREATE INDEX IF NOT EXISTS idx_media_works_updated ON media_works(updated_at DESC);

-- Link projected media_items back to their canonical Work for deterministic multi-source Jellyfin projection.
ALTER TABLE media_items ADD COLUMN work_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_media_items_work_lib ON media_items(work_id, library_id) WHERE work_id != '';

-- 2. Safely evolve media_sources to support work_id, virtual/live sources, tech profile, priority, and health_state
-- while preserving all existing columns, unique file_path upsert behavior, and external_subtitles FK references.
CREATE TABLE media_sources_new (
    id TEXT PRIMARY KEY,
    item_id TEXT REFERENCES media_items(id) ON DELETE CASCADE,
    library_id TEXT REFERENCES libraries(id) ON DELETE CASCADE,
    work_id TEXT REFERENCES media_works(id) ON DELETE CASCADE,
    provider_id TEXT NOT NULL DEFAULT '',
    source_kind TEXT NOT NULL DEFAULT 'local' CHECK (source_kind IN ('local', 'virtual', 'live')),
    remote_ref TEXT NOT NULL DEFAULT '',
    root_path TEXT NOT NULL DEFAULT '',
    file_path TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL DEFAULT 'local' CHECK (kind IN ('local', 'http_strm', 'virtual_strm', 'virtual', 'live')),
    strm_target TEXT NOT NULL DEFAULT '',
    plugin_id TEXT NOT NULL DEFAULT '',
    plugin_file_id TEXT NOT NULL DEFAULT '',
    container TEXT NOT NULL DEFAULT '',
    video_codec TEXT NOT NULL DEFAULT '',
    audio_codec TEXT NOT NULL DEFAULT '',
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    bitrate INTEGER NOT NULL DEFAULT 0,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    mtime_unix INTEGER NOT NULL DEFAULT 0,
    runtime_ticks INTEGER NOT NULL DEFAULT 0,
    tech_profile_json TEXT NOT NULL DEFAULT '{}',
    priority INTEGER NOT NULL DEFAULT 100,
    health_state TEXT NOT NULL DEFAULT 'healthy' CHECK (health_state IN ('healthy', 'degraded', 'unavailable')),
    probe_status TEXT NOT NULL DEFAULT 'pending',
    probe_error TEXT NOT NULL DEFAULT '',
    missing INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT INTO media_sources_new (
    id, item_id, library_id, work_id, provider_id, source_kind, remote_ref,
    root_path, file_path, kind, strm_target, plugin_id, plugin_file_id,
    container, video_codec, audio_codec, width, height, bitrate, size_bytes,
    mtime_unix, runtime_ticks, tech_profile_json, priority, health_state,
    probe_status, probe_error, missing, created_at, updated_at
)
SELECT
    id,
    item_id,
    library_id,
    NULL,
    CASE
        WHEN plugin_id != '' THEN plugin_id
        WHEN kind = 'local' THEN 'local'
        ELSE 'http'
    END,
    CASE
        WHEN kind = 'local' THEN 'local'
        ELSE 'virtual'
    END,
    CASE
        WHEN plugin_file_id != '' THEN plugin_file_id
        WHEN strm_target != '' THEN strm_target
        ELSE file_path
    END,
    root_path,
    file_path,
    kind,
    strm_target,
    plugin_id,
    plugin_file_id,
    container,
    video_codec,
    audio_codec,
    width,
    height,
    bitrate,
    size_bytes,
    mtime_unix,
    runtime_ticks,
    '{}',
    100,
    CASE WHEN missing = 1 THEN 'unavailable' ELSE 'healthy' END,
    probe_status,
    probe_error,
    missing,
    created_at,
    updated_at
FROM media_sources;

DROP TABLE media_sources;
ALTER TABLE media_sources_new RENAME TO media_sources;

CREATE INDEX IF NOT EXISTS idx_media_sources_item ON media_sources(item_id);
CREATE INDEX IF NOT EXISTS idx_media_sources_lib ON media_sources(library_id, missing);
CREATE INDEX IF NOT EXISTS idx_media_sources_work ON media_sources(work_id, missing, priority DESC, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_media_sources_provider_ref ON media_sources(provider_id, remote_ref) WHERE provider_id != '' AND remote_ref != '';
CREATE INDEX IF NOT EXISTS idx_media_sources_health ON media_sources(source_kind, health_state, missing);

-- 3. Quality profiles for deterministic candidate scoring.
CREATE TABLE IF NOT EXISTS quality_profiles (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    rules_json TEXT NOT NULL DEFAULT '{}',
    is_default INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT OR IGNORE INTO quality_profiles(id, name, description, rules_json, is_default, created_at, updated_at) VALUES
(
    'balanced_1080p',
    'Balanced 1080p',
    'Prefer 1080p HEVC/H264 with Chinese subtitles and moderate file size.',
    '{"preferred_resolutions":["1080p","2160p","720p"],"min_resolution":"720p","preferred_hdr":["hdr10","dv","sdr"],"preferred_codecs":["hevc","h265","av1","h264"],"preferred_subtitles":["zh","chs","cht","chinese"],"min_size_bytes":104857600,"max_size_bytes":21474836480,"min_confidence":0.75,"min_score":50}',
    1,
    '2026-01-01T00:00:00Z',
    '2026-01-01T00:00:00Z'
),
(
    'uhd_hdr',
    '4K UHD HDR',
    'Prefer 2160p Dolby Vision / HDR10 HEVC or AV1 releases.',
    '{"preferred_resolutions":["2160p","1080p"],"min_resolution":"1080p","preferred_hdr":["dv","hdr10+","hdr10","hlg"],"preferred_codecs":["hevc","h265","av1"],"preferred_subtitles":["zh","chs","cht","chinese"],"min_size_bytes":1073741824,"max_size_bytes":107374182400,"min_confidence":0.80,"min_score":60}',
    0,
    '2026-01-01T00:00:00Z',
    '2026-01-01T00:00:00Z'
),
(
    'fast_compact',
    'Fast Compact',
    'Prefer lightweight 1080p/720p releases under 4 GiB for fast streaming.',
    '{"preferred_resolutions":["1080p","720p"],"min_resolution":"720p","preferred_hdr":["sdr","hdr10"],"preferred_codecs":["hevc","h265","h264","av1"],"preferred_subtitles":["zh","chs","cht","chinese"],"min_size_bytes":52428800,"max_size_bytes":4294967296,"min_confidence":0.70,"min_score":40}',
    0,
    '2026-01-01T00:00:00Z',
    '2026-01-01T00:00:00Z'
);

-- 4. Declarative user desired state (Want / Subscribe).
CREATE TABLE IF NOT EXISTS work_intents (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES media_works(id) ON DELETE CASCADE,
    intent_type TEXT NOT NULL CHECK (intent_type IN ('want', 'subscribe')),
    autonomy_mode TEXT NOT NULL DEFAULT 'manual' CHECK (autonomy_mode IN ('auto', 'manual')),
    quality_profile_id TEXT NOT NULL DEFAULT 'balanced_1080p' REFERENCES quality_profiles(id),
    target_provider_id TEXT NOT NULL DEFAULT '',
    target_library_id TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'wanted' CHECK (state IN ('wanted', 'resolving', 'awaiting_confirm', 'acquiring', 'fulfilled', 'failed')),
    last_reason TEXT NOT NULL DEFAULT '',
    candidates_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, work_id)
);
CREATE INDEX IF NOT EXISTS idx_work_intents_state ON work_intents(state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_work_intents_work ON work_intents(work_id);

-- 5. Acquisition execution records linked to an intent and canonical work.
CREATE TABLE IF NOT EXISTS acquisition_tasks (
    id TEXT PRIMARY KEY,
    intent_id TEXT NOT NULL REFERENCES work_intents(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES media_works(id) ON DELETE CASCADE,
    resolver_plugin_id TEXT NOT NULL DEFAULT '',
    transfer_plugin_id TEXT NOT NULL DEFAULT '',
    external_task_id TEXT NOT NULL DEFAULT '',
    candidate_json TEXT NOT NULL DEFAULT '{}',
    target_provider_id TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'completed', 'failed', 'cancelled')),
    progress_pct INTEGER NOT NULL DEFAULT 0,
    bound_source_id TEXT NOT NULL DEFAULT '',
    error_detail TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_acquisition_tasks_intent ON acquisition_tasks(intent_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_acquisition_tasks_work ON acquisition_tasks(work_id);
CREATE INDEX IF NOT EXISTS idx_acquisition_tasks_state ON acquisition_tasks(state, updated_at DESC);

-- 6. Unified per-user watch progress & favorite state decoupled from media_sources.
CREATE TABLE IF NOT EXISTS user_work_state (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES media_works(id) ON DELETE CASCADE,
    position_ticks INTEGER NOT NULL DEFAULT 0,
    played INTEGER NOT NULL DEFAULT 0,
    play_count INTEGER NOT NULL DEFAULT 0,
    is_favorite INTEGER NOT NULL DEFAULT 0,
    last_played_at TEXT,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (user_id, work_id)
);
CREATE INDEX IF NOT EXISTS idx_user_work_state_resume ON user_work_state(user_id, position_ticks, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_work_state_fav ON user_work_state(user_id, is_favorite, updated_at DESC);

-- 7. Structured delivery routing & fallback trace log.
CREATE TABLE IF NOT EXISTS delivery_traces (
    id TEXT PRIMARY KEY,
    work_id TEXT NOT NULL DEFAULT '',
    source_id TEXT NOT NULL DEFAULT '',
    client_name TEXT NOT NULL DEFAULT '',
    decision TEXT NOT NULL CHECK (decision IN ('direct', 'redirect_302', 'proxy', 'transcode')),
    fallback_reason TEXT NOT NULL DEFAULT '',
    upstream_status INTEGER NOT NULL DEFAULT 0,
    latency_ms INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_delivery_traces_work ON delivery_traces(work_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_delivery_traces_source ON delivery_traces(source_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_delivery_traces_created ON delivery_traces(created_at DESC);

-- 8. Native virtual cloud mounts syncing remote storage directly into media_works + media_sources.
CREATE TABLE IF NOT EXISTS virtual_mounts (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    plugin_id TEXT NOT NULL,
    remote_path TEXT NOT NULL,
    target_library_id TEXT REFERENCES libraries(id) ON DELETE SET NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    sync_cursor TEXT NOT NULL DEFAULT '',
    last_sync_at TEXT,
    last_status TEXT NOT NULL DEFAULT 'idle',
    last_error TEXT NOT NULL DEFAULT '',
    mounted_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(plugin_id, remote_path)
);
CREATE INDEX IF NOT EXISTS idx_virtual_mounts_plugin ON virtual_mounts(plugin_id, enabled);
