-- R-M12: 转存先落库后调外部（幂等键持久化）与多 artifact 逐条子状态断点恢复。
ALTER TABLE acquisition_tasks ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT '';
ALTER TABLE acquisition_tasks ADD COLUMN artifact_progress_json TEXT NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS idx_acquisition_tasks_idempotency ON acquisition_tasks(idempotency_key);
