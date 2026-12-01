-- 003_v02_tables.sql: V0.2 transcode sessions and preview/chapter thumbnail indexing (D22/D26)

CREATE TABLE IF NOT EXISTS transcode_sessions (
    id TEXT PRIMARY KEY,
    play_session_id TEXT NOT NULL,
    user_id TEXT NOT NULL DEFAULT '',
    item_id TEXT NOT NULL DEFAULT '',
    media_source_id TEXT NOT NULL DEFAULT '',
    format TEXT NOT NULL DEFAULT 'ts',
    requested_backend TEXT NOT NULL DEFAULT 'auto',
    actual_backend TEXT NOT NULL DEFAULT 'software',
    fallback_reason TEXT NOT NULL DEFAULT '',
    bitrate INTEGER NOT NULL DEFAULT 0,
    start_ticks INTEGER NOT NULL DEFAULT 0,
    subtitle_index INTEGER NOT NULL DEFAULT -1,
    subtitle_method TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'stopped', 'failed')),
    exit_error TEXT NOT NULL DEFAULT '',
    temp_dir TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL,
    stopped_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_transcode_sessions_status ON transcode_sessions(status, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_transcode_sessions_play_session ON transcode_sessions(play_session_id);

CREATE TABLE IF NOT EXISTS media_thumbnails (
    id TEXT PRIMARY KEY,
    item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    source_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL CHECK (kind IN ('preview', 'chapter')),
    interval_sec INTEGER NOT NULL DEFAULT 10,
    index_num INTEGER NOT NULL,
    timestamp_ms INTEGER NOT NULL,
    image_path TEXT NOT NULL,
    width INTEGER NOT NULL DEFAULT 320,
    height INTEGER NOT NULL DEFAULT 180,
    created_at TEXT NOT NULL,
    UNIQUE(item_id, kind, interval_sec, index_num)
);
CREATE INDEX IF NOT EXISTS idx_media_thumbnails_item ON media_thumbnails(item_id, kind, index_num ASC);
