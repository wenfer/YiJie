-- 007_library_scan_interval.sql: Optional periodic incremental scan interval (minutes, 0 = manual only).
ALTER TABLE libraries ADD COLUMN scan_interval_mins INTEGER NOT NULL DEFAULT 0;
