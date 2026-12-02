-- 004_douban_id.sql: Store Douban subject ID alongside TMDB/IMDB IDs for multi-provider scraping.
ALTER TABLE media_items ADD COLUMN douban_id TEXT NOT NULL DEFAULT '';
