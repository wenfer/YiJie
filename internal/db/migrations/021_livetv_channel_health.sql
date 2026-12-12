-- 021_livetv_channel_health.sql: Persist LiveTV channel availability check results and detected stream format.

ALTER TABLE live_channels ADD COLUMN check_status TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE live_channels ADD COLUMN check_latency_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_channels ADD COLUMN check_error TEXT NOT NULL DEFAULT '';
ALTER TABLE live_channels ADD COLUMN checked_at TEXT NOT NULL DEFAULT '';
ALTER TABLE live_channels ADD COLUMN stream_format TEXT NOT NULL DEFAULT '';
