-- 010_library_cover.sql: Add custom cover image path for media libraries.
ALTER TABLE libraries ADD COLUMN cover_path TEXT NOT NULL DEFAULT '';
