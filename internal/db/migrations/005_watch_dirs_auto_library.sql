-- 005_watch_dirs_auto_library.sql: Allow watch_dirs without fixed target_library_id or target_root_path so organize auto-routes via libraries configuration.
-- PRAGMA foreign_keys = OFF
CREATE TABLE watch_dirs_new (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    source_path TEXT NOT NULL UNIQUE,
    target_library_id TEXT NOT NULL DEFAULT '',
    target_root_path TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL CHECK (mode IN ('hardlink', 'move', 'copy')),
    naming_template TEXT NOT NULL DEFAULT '',
    min_size_mb INTEGER NOT NULL DEFAULT 50,
    stable_seconds INTEGER NOT NULL DEFAULT 30,
    auto_execute INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'active',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
INSERT INTO watch_dirs_new SELECT id, name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled, status, last_error, created_at, updated_at FROM watch_dirs;
DROP TABLE watch_dirs;
ALTER TABLE watch_dirs_new RENAME TO watch_dirs;
