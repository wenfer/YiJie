-- 016_audit_p0_fixes.sql: Widen discover_favorites.provider CHECK to accept M3 CatalogPlugin providers ('plugin:<id>').
-- PRAGMA foreign_keys = OFF

CREATE TABLE discover_favorites_new (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    canonical_key TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (provider IN ('tmdb', 'douban') OR provider LIKE 'plugin:%'),
    media_type TEXT NOT NULL CHECK (media_type IN ('movie', 'tv')),
    tmdb_id TEXT NOT NULL DEFAULT '',
    douban_id TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL,
    original_title TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    release_date TEXT NOT NULL DEFAULT '',
    overview TEXT NOT NULL DEFAULT '',
    genres_json TEXT NOT NULL DEFAULT '[]',
    rating REAL NOT NULL DEFAULT 0,
    rating_source TEXT NOT NULL DEFAULT '',
    poster_url TEXT NOT NULL DEFAULT '',
    backdrop_url TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(user_id, canonical_key)
);

INSERT INTO discover_favorites_new (
    id, user_id, canonical_key, provider, media_type, tmdb_id, douban_id,
    title, original_title, year, release_date, overview, genres_json,
    rating, rating_source, poster_url, backdrop_url, created_at, updated_at
)
SELECT
    id, user_id, canonical_key, provider, media_type, tmdb_id, douban_id,
    title, original_title, year, release_date, overview, genres_json,
    rating, rating_source, poster_url, backdrop_url, created_at, updated_at
FROM discover_favorites;

DROP TABLE discover_favorites;
ALTER TABLE discover_favorites_new RENAME TO discover_favorites;

CREATE INDEX IF NOT EXISTS idx_discover_favorites_user_created ON discover_favorites(user_id, created_at DESC);
