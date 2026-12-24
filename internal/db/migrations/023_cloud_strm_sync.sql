-- 022_cloud_strm_sync.sql: Evolve virtual_mounts to support managed local .strm mirroring,
-- safe manual/interval scheduling, persistent rate-limit backoff, and resumable BFS checkpoints.

ALTER TABLE virtual_mounts ADD COLUMN sync_mode TEXT NOT NULL DEFAULT 'virtual';
ALTER TABLE virtual_mounts ADD COLUMN local_strm_dir TEXT NOT NULL DEFAULT '';
ALTER TABLE virtual_mounts ADD COLUMN sync_interval_mins INTEGER NOT NULL DEFAULT 0;
ALTER TABLE virtual_mounts ADD COLUMN last_full_sync_at TEXT;
ALTER TABLE virtual_mounts ADD COLUMN next_retry_at TEXT;
ALTER TABLE virtual_mounts ADD COLUMN consecutive_errors INTEGER NOT NULL DEFAULT 0;
ALTER TABLE virtual_mounts ADD COLUMN sync_checkpoint_json TEXT NOT NULL DEFAULT '';
ALTER TABLE virtual_mounts ADD COLUMN initial_sync_completed INTEGER NOT NULL DEFAULT 0;
