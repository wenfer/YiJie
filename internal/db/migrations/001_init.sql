-- 001_init.sql: Initial schema for yijie (V0.1 - V0.3 extensible)

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'user')),
    disabled INTEGER NOT NULL DEFAULT 0,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    locked_until TEXT,
    token_version INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS auth_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    token_kind TEXT NOT NULL CHECK (token_kind IN ('jellyfin', 'admin')),
    client_name TEXT NOT NULL DEFAULT '',
    device_name TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    client_version TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    remote_ip TEXT NOT NULL DEFAULT '',
    token_version INTEGER NOT NULL DEFAULT 1,
    last_active_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_tokens_user ON auth_tokens(user_id, revoked);

CREATE TABLE IF NOT EXISTS libraries (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('movie', 'series', 'other')),
    paths_json TEXT NOT NULL,
    scan_status TEXT NOT NULL DEFAULT 'idle',
    last_scan_at TEXT,
    last_scan_checkpoint TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS media_items (
    id TEXT PRIMARY KEY,
    library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    parent_id TEXT,
    series_id TEXT,
    season_id TEXT,
    type TEXT NOT NULL CHECK (type IN ('Movie', 'Series', 'Season', 'Episode', 'Video')),
    title TEXT NOT NULL,
    original_title TEXT NOT NULL DEFAULT '',
    sort_title TEXT NOT NULL DEFAULT '',
    overview TEXT NOT NULL DEFAULT '',
    year INTEGER,
    premiere_date TEXT,
    season_number INTEGER,
    episode_number INTEGER,
    runtime_ticks INTEGER NOT NULL DEFAULT 0,
    tmdb_id TEXT NOT NULL DEFAULT '',
    imdb_id TEXT NOT NULL DEFAULT '',
    genres_json TEXT NOT NULL DEFAULT '[]',
    studios_json TEXT NOT NULL DEFAULT '[]',
    tags_json TEXT NOT NULL DEFAULT '[]',
    official_rating TEXT NOT NULL DEFAULT '',
    community_rating REAL,
    poster_path TEXT NOT NULL DEFAULT '',
    backdrop_path TEXT NOT NULL DEFAULT '',
    thumb_path TEXT NOT NULL DEFAULT '',
    nfo_path TEXT NOT NULL DEFAULT '',
    scrape_status TEXT NOT NULL DEFAULT 'unscraped' CHECK (scrape_status IN ('unscraped', 'scraping', 'completed', 'partial_failed', 'failed')),
    scrape_error TEXT NOT NULL DEFAULT '',
    locked_fields_json TEXT NOT NULL DEFAULT '[]',
    missing INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_media_items_lib_type ON media_items(library_id, type, missing);
CREATE INDEX IF NOT EXISTS idx_media_items_parent ON media_items(parent_id, type, season_number, episode_number);
CREATE INDEX IF NOT EXISTS idx_media_items_series ON media_items(series_id, type, season_number, episode_number);
CREATE INDEX IF NOT EXISTS idx_media_items_title ON media_items(title);
CREATE INDEX IF NOT EXISTS idx_media_items_created ON media_items(created_at DESC);

CREATE TABLE IF NOT EXISTS media_sources (
    id TEXT PRIMARY KEY,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    root_path TEXT NOT NULL,
    file_path TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('local', 'http_strm', 'virtual_strm')),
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
    probe_status TEXT NOT NULL DEFAULT 'pending',
    probe_error TEXT NOT NULL DEFAULT '',
    missing INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_media_sources_item ON media_sources(item_id);
CREATE INDEX IF NOT EXISTS idx_media_sources_lib ON media_sources(library_id, missing);

CREATE TABLE IF NOT EXISTS external_subtitles (
    id TEXT PRIMARY KEY,
    source_id TEXT NOT NULL REFERENCES media_sources(id) ON DELETE CASCADE,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    stream_index INTEGER NOT NULL,
    file_path TEXT NOT NULL,
    language TEXT NOT NULL DEFAULT 'und',
    title TEXT NOT NULL DEFAULT '',
    codec TEXT NOT NULL NOT NULL,
    is_default INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_external_subtitles_item ON external_subtitles(item_id, source_id);

CREATE TABLE IF NOT EXISTS persons (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    role_type TEXT NOT NULL DEFAULT 'Actor',
    image_path TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_persons_name_role ON persons(name, role_type);

CREATE TABLE IF NOT EXISTS item_persons (
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    person_id TEXT NOT NULL REFERENCES persons(id) ON DELETE CASCADE,
    character_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'Actor',
    sort_order INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (item_id, person_id, role)
);
CREATE INDEX IF NOT EXISTS idx_item_persons_person ON item_persons(person_id);

CREATE TABLE IF NOT EXISTS user_item_data (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    position_ticks INTEGER NOT NULL DEFAULT 0,
    played INTEGER NOT NULL DEFAULT 0,
    play_count INTEGER NOT NULL DEFAULT 0,
    is_favorite INTEGER NOT NULL DEFAULT 0,
    last_played_at TEXT,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (user_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_user_item_data_resume ON user_item_data(user_id, position_ticks, updated_at DESC);

CREATE TABLE IF NOT EXISTS playback_sessions (
    play_session_id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    media_source_id TEXT NOT NULL DEFAULT '',
    client_name TEXT NOT NULL DEFAULT '',
    device_name TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    remote_ip TEXT NOT NULL DEFAULT '',
    play_method TEXT NOT NULL DEFAULT 'DirectPlay',
    position_ticks INTEGER NOT NULL DEFAULT 0,
    is_paused INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'playing' CHECK (state IN ('playing', 'stopped')),
    seq_no INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    last_activity_at TEXT NOT NULL,
    stopped_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_playback_sessions_active ON playback_sessions(state, last_activity_at);

CREATE TABLE IF NOT EXISTS watch_dirs (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    source_path TEXT NOT NULL UNIQUE,
    target_library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    target_root_path TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('hardlink', 'move', 'copy')),
    naming_template TEXT NOT NULL DEFAULT '',
    min_size_mb INTEGER NOT NULL DEFAULT 50,
    stable_seconds INTEGER NOT NULL DEFAULT 30,
    auto_execute INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'active',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS organize_tasks (
    id TEXT PRIMARY KEY,
    watch_dir_id TEXT NOT NULL REFERENCES watch_dirs(id) ON DELETE CASCADE,
    source_path TEXT NOT NULL,
    source_size INTEGER NOT NULL,
    source_mtime INTEGER NOT NULL,
    source_inode TEXT NOT NULL DEFAULT '',
    parsed_title TEXT NOT NULL DEFAULT '',
    parsed_year INTEGER,
    parsed_type TEXT NOT NULL DEFAULT '',
    parsed_season INTEGER,
    parsed_episode INTEGER,
    confidence REAL NOT NULL DEFAULT 0,
    planned_mode TEXT NOT NULL,
    actual_mode TEXT NOT NULL DEFAULT '',
    target_path TEXT NOT NULL DEFAULT '',
    target_size INTEGER NOT NULL DEFAULT 0,
    target_mtime INTEGER NOT NULL DEFAULT 0,
    target_inode TEXT NOT NULL DEFAULT '',
    target_sha256 TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('pending', 'identifying', 'needs_confirm', 'executing', 'completed', 'skipped', 'failed', 'rolled_back')),
    reason TEXT NOT NULL DEFAULT '',
    rolled_back_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_organize_tasks_status ON organize_tasks(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_organize_tasks_source ON organize_tasks(source_path);

CREATE TABLE IF NOT EXISTS scrape_records (
    id TEXT PRIMARY KEY,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    external_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    error_message TEXT NOT NULL DEFAULT '',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_scrape_records_item ON scrape_records(item_id, created_at DESC);

CREATE TABLE IF NOT EXISTS plugins (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    version TEXT NOT NULL,
    contract_version TEXT NOT NULL,
    capabilities_json TEXT NOT NULL DEFAULT '[]',
    permissions_json TEXT NOT NULL DEFAULT '{}',
    config_schema_json TEXT NOT NULL DEFAULT '[]',
    binary_path TEXT NOT NULL,
    backup_binary_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('installed', 'running', 'stopped', 'error', 'disabled', 'uninstalled')),
    enabled INTEGER NOT NULL DEFAULT 0,
    risk_confirmed INTEGER NOT NULL DEFAULT 0,
    restart_timestamps_json TEXT NOT NULL DEFAULT '[]',
    last_error TEXT NOT NULL DEFAULT '',
    encrypted_config TEXT NOT NULL DEFAULT '',
    backup_encrypted_config TEXT NOT NULL DEFAULT '',
    installed_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS strm_tasks (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    plugin_id TEXT NOT NULL REFERENCES plugins(id) ON DELETE CASCADE,
    remote_path TEXT NOT NULL,
    target_library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    target_dir TEXT NOT NULL,
    cron_expr TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_run_at TEXT,
    last_status TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    last_generated_count INTEGER NOT NULL DEFAULT 0,
    checkpoint_cursor TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS direct_link_cache (
    cache_key TEXT PRIMARY KEY,
    plugin_id TEXT NOT NULL,
    file_id TEXT NOT NULL,
    url TEXT NOT NULL,
    headers_json TEXT NOT NULL DEFAULT '{}',
    mode TEXT NOT NULL CHECK (mode IN ('redirect', 'proxy')),
    kind TEXT NOT NULL CHECK (kind IN ('original', 'transcoded')),
    expires_at TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'valid' CHECK (status IN ('valid', 'refreshing', 'invalid')),
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS telemetry_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_name TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_telemetry_events_name ON telemetry_events(event_name, created_at DESC);

CREATE TABLE IF NOT EXISTS system_alerts (
    id TEXT PRIMARY KEY,
    level TEXT NOT NULL CHECK (level IN ('info', 'warning', 'error')),
    module TEXT NOT NULL,
    code TEXT NOT NULL,
    message TEXT NOT NULL,
    acknowledged INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_system_alerts_ack ON system_alerts(acknowledged, created_at DESC);
