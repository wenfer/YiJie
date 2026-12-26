-- R-M01 (B1-1): 持久化由管理员显式确认的插件沙箱降级运行许可，插件包 manifest allow_degraded 不再自我授权。
CREATE TABLE IF NOT EXISTS plugin_sandbox_degraded_grants (
    plugin_id TEXT PRIMARY KEY,
    approved_at TEXT NOT NULL
);
