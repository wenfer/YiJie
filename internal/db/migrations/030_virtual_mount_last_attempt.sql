-- 030_virtual_mount_last_attempt.sql: R-G05 split last_attempt_at from last_sync_at
-- so failed/rate-limited attempts no longer masquerade as successful syncs and
-- bypass the next_retry_at backoff window.

ALTER TABLE virtual_mounts ADD COLUMN last_attempt_at TEXT;
UPDATE virtual_mounts SET last_attempt_at = last_sync_at WHERE last_attempt_at IS NULL AND last_sync_at IS NOT NULL;
