-- 009_user_roles_permissions.sql: Multi-user RBAC roles, per-user library authorization, session quotas, and expiry.

CREATE TABLE IF NOT EXISTS roles (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    is_system INTEGER NOT NULL DEFAULT 0,
    permissions_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT OR IGNORE INTO roles(id, name, description, is_system, permissions_json, created_at, updated_at) VALUES
('admin', '超级管理员', '拥有系统全部管理与媒体播放权限', 1, '["admin.access","admin.libraries","admin.organize","admin.livetv","admin.playback","admin.plugins","admin.users","admin.settings","media.play","media.transcode","media.download","media.livetv","media.delete"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
('manager', '媒体管理员', '可登录管理端管理媒体库、整理、网盘与直播，无用户与系统设置权限', 1, '["admin.access","admin.libraries","admin.organize","admin.livetv","admin.playback","media.play","media.transcode","media.download","media.livetv","media.delete"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
('user', '普通成员', '标准观影账号，支持播放、转码、下载与电视直播', 1, '["media.play","media.transcode","media.download","media.livetv"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
('kids', '儿童 / 访客', '受限观影账号，仅允许直连播放已授权媒体库，禁止转码、下载与直播', 1, '["media.play"]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');

ALTER TABLE users ADD COLUMN role_id TEXT NOT NULL DEFAULT 'user';
ALTER TABLE users ADD COLUMN allow_all_libraries INTEGER NOT NULL DEFAULT 1;
ALTER TABLE users ADD COLUMN max_active_sessions INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN expires_at TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN remark TEXT NOT NULL DEFAULT '';

UPDATE users SET role_id = 'admin' WHERE role = 'admin';

CREATE TABLE IF NOT EXISTS user_library_access (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    PRIMARY KEY (user_id, library_id)
);
CREATE INDEX IF NOT EXISTS idx_user_library_access_lib ON user_library_access(library_id);
