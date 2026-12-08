-- 015_kernel_m3.sql: Encrypted notification channels and progressive enrichment index.

CREATE TABLE IF NOT EXISTS notification_channels (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('webhook', 'telegram', 'feishu', 'wecom')),
    endpoint_enc TEXT NOT NULL,
    secret_enc TEXT NOT NULL DEFAULT '',
    events_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    last_sent_at TEXT,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notification_channels_enabled ON notification_channels(enabled, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_media_works_enrichment ON media_works(enrichment_state, updated_at);
