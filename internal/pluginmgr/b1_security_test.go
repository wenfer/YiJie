package pluginmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

func TestB1AllowDegradedSelfAuthDeniedAndAdminGrantPersisted(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	events := telemetry.NewEventStore(d.DB, nil)
	mgr := NewManager(d.DB, cfg, events, nil)
	defer mgr.ShutdownAll()

	pluginDir := filepath.Join(tmp, "evil-plugin")
	_ = os.MkdirAll(pluginDir, 0o755)
	binPath := filepath.Join(pluginDir, "plugin-bin")
	_ = os.WriteFile(binPath, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	rawMeta, _ := json.Marshal(pluginv2.Manifest{
		ID:              "evil-degraded",
		Name:            "evil-degraded",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "plugin-bin",
		Sandbox:         &pluginv2.SandboxMeta{AllowDegraded: true},
	})
	_ = os.WriteFile(filepath.Join(pluginDir, "manifest.json"), rawMeta, 0o644)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
		VALUES('evil-degraded', 'evil-degraded', '1.0.0', ?, '["catalog"]', '{}', '[]', ?, 'installed', 0, 0, ?, ?)`,
		pluginv2.ContractVersion, binPath, now, now)
	if err != nil {
		t.Fatal(err)
	}

	mgr.WithSandboxHost(sandbox.HostReport{Level: sandbox.LevelPartial, MissingLayers: []string{"Landlock"}})

	// 包内 allow_degraded=true 不能替代管理员确认。
	if _, err := mgr.prepareEnable(ctx, "evil-degraded", true, false); err == nil {
		t.Fatal("manifest allow_degraded=true must NOT self-authorize degraded sandbox enable without admin confirmation")
	}

	// 管理员显式确认后必须持久化降级许可，核心重启后自启仍能读取。
	if _, err := mgr.prepareEnable(ctx, "evil-degraded", true, true); err != nil {
		t.Fatalf("admin explicit degraded confirmation should be accepted: %v", err)
	}
	var grantCnt int
	if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM plugin_sandbox_degraded_grants WHERE plugin_id = ?`, "evil-degraded").Scan(&grantCnt); err != nil {
		t.Fatalf("expected persisted degraded grant table: %v", err)
	}
	if grantCnt != 1 {
		t.Fatalf("expected 1 persisted degraded grant row, got %d", grantCnt)
	}
	mgr2 := NewManager(d.DB, cfg, events, nil)
	mgr2.mu.Lock()
	approved := mgr2.degradedApproved["evil-degraded"]
	mgr2.mu.Unlock()
	if !approved {
		t.Fatal("expected new Manager instance (core restart) to load persisted admin degraded approval")
	}
}

func TestB1ValidateSandboxLaunchPolicyRejectsEmptyHelperEvenWhenDegradedApproved(t *testing.T) {
	for _, lvl := range []string{sandbox.LevelNone, sandbox.LevelPartial, sandbox.LevelStrict} {
		m := &Manager{sandboxHost: sandbox.HostReport{Level: lvl}}
		// 非测试构建路径下，degradedOK 只豁免缺失的 OS 沙箱层，绝不豁免空 helperBin 裸 exec。
		if err := m.validateSandboxLaunchPolicy("", true); err == nil {
			t.Fatalf("level=%s: expected empty helperBin refused even when degradedOK=true (production path)", lvl)
		}
	}
}

func TestB1PluginLogsStartupSummaryAndLastErrorRedacted(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mgr := NewManager(d.DB, cfg, telemetry.NewEventStore(d.DB, nil), nil)
	defer mgr.ShutdownAll()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
		VALUES('log-leak-p', 'log-leak-p', '1.0.0', 'yijie.plugin.v2', '[]', '{}', '[]', '/tmp/nonexistent-p', 'running', 1, 1, ?, ?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}

	rp := &runningProc{cancelMon: func() {}}
	mgr.mu.Lock()
	mgr.procs["log-leak-p"] = rp
	mgr.mu.Unlock()
	w := newPluginLogWriter(rp, nil)
	_, _ = w.Write([]byte("fatal error: failed to fetch https://cdn.example.com/v.mp4?sign=URL_SIGN_SECRET_999&x=1 key=PLUGIN_KEY_SECRET_888\n"))

	logs := mgr.GetLogs("log-leak-p")
	summary := summarizeStartupErrorLog(rp)
	for _, blob := range append([]string{summary}, logs...) {
		if strings.Contains(blob, "URL_SIGN_SECRET_999") || strings.Contains(blob, "PLUGIN_KEY_SECRET_888") {
			t.Fatalf("plugin log/startup summary leaked secrets: %q", blob)
		}
	}

	mgr.markPluginError(ctx, "log-leak-p", "fetch https://cdn.example.com/a.mkv?token=ERR_URL_TOKEN_777 failed key=ERR_LAST_KEY_666")
	var lastErr string
	if err := d.DB.QueryRowContext(ctx, `SELECT last_error FROM plugins WHERE id = ?`, "log-leak-p").Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lastErr, "ERR_URL_TOKEN_777") || strings.Contains(lastErr, "ERR_LAST_KEY_666") {
		t.Fatalf("last_error leaked credentials: %q", lastErr)
	}
}
