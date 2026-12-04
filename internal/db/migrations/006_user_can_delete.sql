-- 006_user_can_delete.sql: Per-user permission for deleting media items and their folders via client/API.
ALTER TABLE users ADD COLUMN can_delete INTEGER NOT NULL DEFAULT 0;
UPDATE users SET can_delete = 1 WHERE role = 'admin';
