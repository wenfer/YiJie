-- 011_discover.sql: Discover recommendation cache, cross-provider ID map, per-user feedback, and local matching indexes.

CREATE INDEX IF NOT EXISTS idx_media_items_tmdb_id ON media_items(tmdb_id) WHERE tmdb_id != '';
CREATE INDEX IF NOT EXISTS idx_media_items_douban_id ON media_items(douban_id) WHERE douban_id != '';
CREATE INDEX IF NOT EXISTS idx_media_items_imdb_id ON media_items(imdb_id) WHERE imdb_id != '';
CREATE INDEX IF NOT EXISTS idx_user_item_data_user_updated ON user_item_data(user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS discover_user_feedback (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_type TEXT NOT NULL CHECK (media_type IN ('movie', 'tv')),
    tmdb_id TEXT NOT NULL DEFAULT '',
    douban_id TEXT NOT NULL DEFAULT '',
    canonical_key TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('not_interested', 'interested')),
    title TEXT NOT NULL DEFAULT '',
    genres_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, canonical_key)
);
CREATE INDEX IF NOT EXISTS idx_discover_feedback_user_action ON discover_user_feedback(user_id, action, updated_at DESC);

CREATE TABLE IF NOT EXISTS discover_cache (
    cache_key TEXT PRIMARY KEY,
    provider TEXT NOT NULL CHECK (provider IN ('tmdb', 'douban', 'merged')),
    kind TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    fetched_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_discover_cache_expires ON discover_cache(expires_at);
CREATE INDEX IF NOT EXISTS idx_discover_cache_fetched ON discover_cache(fetched_at ASC);

CREATE TABLE IF NOT EXISTS discover_id_map (
    media_type TEXT NOT NULL CHECK (media_type IN ('movie', 'tv')),
    tmdb_id TEXT NOT NULL DEFAULT '',
    douban_id TEXT NOT NULL DEFAULT '',
    imdb_id TEXT NOT NULL DEFAULT '',
    douban_rating REAL NOT NULL DEFAULT 0,
    douban_votes INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    PRIMARY KEY (media_type, tmdb_id, douban_id)
);
CREATE INDEX IF NOT EXISTS idx_discover_id_map_tmdb ON discover_id_map(media_type, tmdb_id) WHERE tmdb_id != '';
CREATE INDEX IF NOT EXISTS idx_discover_id_map_douban ON discover_id_map(media_type, douban_id) WHERE douban_id != '';
