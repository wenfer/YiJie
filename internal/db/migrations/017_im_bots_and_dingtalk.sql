-- 017_im_bots_and_dingtalk.sql: Add dingtalk notification kind and private-chat IM bots/bindings.
-- PRAGMA foreign_keys = OFF

CREATE TABLE notification_channels_new (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('webhook', 'telegram', 'feishu', 'wecom', 'dingtalk')),
    endpoint_enc TEXT NOT NULL,
    secret_enc TEXT NOT NULL DEFAULT '',
    events_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_sent_at TEXT,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT INTO notification_channels_new (
    id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at
)
SELECT
    id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at
FROM notification_channels;

DROP TABLE notification_channels;
ALTER TABLE notification_channels_new RENAME TO notification_channels;
CREATE INDEX IF NOT EXISTS idx_notification_channels_enabled ON notification_channels(enabled, created_at DESC);

CREATE TABLE IF NOT EXISTS im_bots (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    platform TEXT NOT NULL CHECK (platform IN ('telegram', 'feishu', 'dingtalk', 'wecom')),
    transport TEXT NOT NULL CHECK (transport IN ('long_poll', 'stream', 'webhook')),
    credentials_enc TEXT NOT NULL DEFAULT '',
    settings_json TEXT NOT NULL DEFAULT '{}',
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'stopped',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_im_bots_enabled ON im_bots(enabled, created_at DESC);

CREATE TABLE IF NOT EXISTS im_user_bindings (
    id TEXT PRIMARY KEY,
    bot_id TEXT NOT NULL REFERENCES im_bots(id) ON DELETE CASCADE,
    platform TEXT NOT NULL CHECK (platform IN ('telegram', 'feishu', 'dingtalk', 'wecom')),
    external_user_id TEXT NOT NULL,
    external_chat_id TEXT NOT NULL DEFAULT '',
    external_name TEXT NOT NULL DEFAULT '',
    yijie_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    UNIQUE(bot_id, external_user_id)
);
CREATE INDEX IF NOT EXISTS idx_im_user_bindings_user ON im_user_bindings(yijie_user_id);
CREATE INDEX IF NOT EXISTS idx_im_user_bindings_bot ON im_user_bindings(bot_id);
