-- 022_plugin_auto_update.sql: Per-plugin independent auto-update opt-in.

ALTER TABLE plugins ADD COLUMN auto_update INTEGER NOT NULL DEFAULT 0;
