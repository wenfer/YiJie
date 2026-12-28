-- 029: R-G07 — delivery_traces gains a dedicated target_ref column.
-- strm item ids and LiveTV channel ids were previously shoehorned into the
-- work_id column, mixing identities and breaking per-work diagnostics.
ALTER TABLE delivery_traces ADD COLUMN target_ref TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_delivery_traces_target ON delivery_traces(target_ref, created_at DESC);
