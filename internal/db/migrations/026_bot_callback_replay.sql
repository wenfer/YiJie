-- R-G03 (B1-10): IM Bot 回调事件短期去重，防止捕获合法回调报文后在时间窗内重放。
CREATE TABLE IF NOT EXISTS bot_callback_replays (
    platform TEXT NOT NULL,
    bot_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    seen_at INTEGER NOT NULL,
    PRIMARY KEY (platform, bot_id, event_id)
);
CREATE INDEX IF NOT EXISTS idx_bot_callback_replays_seen_at ON bot_callback_replays(seen_at);
