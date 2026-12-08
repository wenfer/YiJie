-- 014_kernel_m2.sql: Series episode subscription tracking columns and M2 traversal/scheduling indexes.

ALTER TABLE work_intents ADD COLUMN target_season INTEGER NOT NULL DEFAULT 0;
ALTER TABLE work_intents ADD COLUMN target_episodes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE work_intents ADD COLUMN fulfilled_episodes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE work_intents ADD COLUMN total_episodes INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_media_works_parent_kind ON media_works(parent_work_id, kind);
CREATE INDEX IF NOT EXISTS idx_work_intents_type_state ON work_intents(intent_type, state, updated_at DESC);
