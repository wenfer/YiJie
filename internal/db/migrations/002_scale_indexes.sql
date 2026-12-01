-- 002_scale_indexes.sql: Covering & pre-sorted indexes for 100k+ library NFR-01 performance

CREATE INDEX IF NOT EXISTS idx_media_items_parent_count ON media_items(missing, parent_id, type);
CREATE INDEX IF NOT EXISTS idx_media_items_parent_sort ON media_items(missing, parent_id, sort_title, id, type);
CREATE INDEX IF NOT EXISTS idx_media_items_root_sort ON media_items(missing, sort_title, id, type);
CREATE INDEX IF NOT EXISTS idx_media_items_missing_created ON media_items(missing, type, created_at DESC);
