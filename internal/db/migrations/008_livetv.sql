-- 008_livetv.sql: Live TV / IPTV playlist sources and parsed channels.

CREATE TABLE IF NOT EXISTS live_sources (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    source_type TEXT NOT NULL DEFAULT 'url' CHECK (source_type IN ('url', 'file', 'inline')),
    url TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL DEFAULT '',
    epg_url TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    refresh_interval_mins INTEGER NOT NULL DEFAULT 360,
    proxy_mode TEXT NOT NULL DEFAULT 'redirect' CHECK (proxy_mode IN ('redirect', 'proxy')),
    enabled INTEGER NOT NULL DEFAULT 1,
    channel_count INTEGER NOT NULL DEFAULT 0,
    last_sync_at TEXT NOT NULL DEFAULT '',
    last_status TEXT NOT NULL DEFAULT 'idle',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS live_channels (
    id TEXT PRIMARY KEY,
    source_id TEXT NOT NULL REFERENCES live_sources(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    group_title TEXT NOT NULL DEFAULT '未分组',
    channel_number TEXT NOT NULL DEFAULT '',
    tvg_id TEXT NOT NULL DEFAULT '',
    tvg_name TEXT NOT NULL DEFAULT '',
    logo_url TEXT NOT NULL DEFAULT '',
    stream_url TEXT NOT NULL,
    headers_json TEXT NOT NULL DEFAULT '{}',
    sort_order INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_live_channels_source ON live_channels(source_id, sort_order);
CREATE INDEX IF NOT EXISTS idx_live_channels_group ON live_channels(group_title, enabled);
