package pluginmgr

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

func TestZipSlipRejectedAndUpgradeRollbackAndRestartCap(t *testing.T) {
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
	pm := NewManager(d.DB, cfg, events, nil)
	defer pm.ShutdownAll()

	// 1. Zip-slip archive must be rejected (FR-34/D17)
	evilZip := filepath.Join(tmp, "evil.zip")
	zf, _ := os.Create(evilZip)
	zw := zip.NewWriter(zf)
	w, _ := zw.Create("../../escaped.txt")
	_, _ = w.Write([]byte("pwn"))
	_ = zw.Close()
	_ = zf.Close()

	if _, err := pm.InstallFromArchive(ctx, evilZip); err == nil {
		t.Fatalf("expected zip-slip archive rejected")
	}

	// 2. Build real example-v2-plugin and install v2.0.0
	binPath := filepath.Join(tmp, "example-v2-plugin")
	if out, err := exec.Command("go", "build", "-o", binPath, "../../cmd/example-v2-plugin").CombinedOutput(); err != nil {
		t.Fatalf("build example-v2-plugin failed: %v\n%s", err, string(out))
	}

	m1 := pluginv2.Manifest{
		ID:              "example-v2",
		Name:            "example-v2",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "example-v2-plugin",
		Capabilities: []string{
			pluginv2.CapabilityCatalog,
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityResolver,
			pluginv2.CapabilityTransfer,
		},
		Permissions: pluginv2.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, m1, binPath); err != nil {
		t.Fatal(err)
	}
	degraded := runtime.GOOS != "linux"
	if err := pm.Enable(ctx, "example-v2", true, degraded); err != nil {
		t.Fatalf("Enable v2.0.0 failed: %v", err)
	}

	// 3. Upgrade to a failing binary (shell script exiting 1) -> must rollback to v2.0.0, set disabled, and emit alert
	badBin := filepath.Join(tmp, "bad-plugin-v2")
	_ = os.WriteFile(badBin, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	m2 := m1
	m2.Version = "2.1.0"
	m2.Entrypoint = "bad-plugin-v2"

	if err := pm.Upgrade(ctx, "example-v2", m2, badBin); err == nil {
		t.Fatalf("expected Upgrade to fail and rollback")
	}

	rec, err := pm.GetPlugin(ctx, "example-v2")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version != "2.0.0" || rec.Status != "disabled" || rec.Enabled {
		t.Fatalf("expected rolled back to 2.0.0 & disabled, got %+v", rec)
	}

	// Admin confirms and re-enables restored old version -> must start cleanly!
	if err := pm.Enable(ctx, "example-v2", true, degraded); err != nil {
		t.Fatalf("re-enable restored v2.0.0 failed: %v", err)
	}
	cli, err := pm.GetClient("example-v2")
	if err != nil {
		t.Fatalf("expected running client after re-enable: %v", err)
	}
	if resp, err := cli.Health(ctx); err != nil || !resp.Healthy {
		t.Fatalf("restored plugin health check failed: %+v err=%v", resp, err)
	}
}

func TestResolvePluginResourceLimits(t *testing.T) {
	// 1. Default limits when manifest omits ResourceLimits -> 256 MB, GOMEMLIMIT=192 MiB.
	def := resolvePluginResourceLimits(nil, 0)
	if def.maxMemMB != 256 || def.goMemLimitMB != 192 || def.maxCPUMilli != 1000 || def.maxPids != 64 || def.maxOpenFiles != 512 {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	// 2. Plugin declares 256 MB, global cap 0 -> 256 MB / 192 MiB.
	rl256 := &pluginv2.ResourceLimits{MaxMemoryMB: 256, MaxCPUMilli: 500, MaxPids: 64}
	got := resolvePluginResourceLimits(rl256, 0)
	if got.maxMemMB != 256 || got.goMemLimitMB != 192 || got.maxCPUMilli != 500 || got.maxPids != 64 {
		t.Fatalf("unexpected 256MB limits: %+v", got)
	}

	// 3. Global cap tightens 256 MB down to 128 MB -> GOMEMLIMIT=96 MiB.
	tightened := resolvePluginResourceLimits(rl256, 128)
	if tightened.maxMemMB != 128 || tightened.goMemLimitMB != 96 || tightened.maxMemBytes != 128*1024*1024 {
		t.Fatalf("unexpected tightened limits: %+v", tightened)
	}

	// 4. Global cap (128 MB) must NOT widen a plugin declaring 64 MB -> stays 64 MB / 48 MiB.
	rl64 := &pluginv2.ResourceLimits{MaxMemoryMB: 64}
	notWidened := resolvePluginResourceLimits(rl64, 128)
	if notWidened.maxMemMB != 64 || notWidened.goMemLimitMB != 48 {
		t.Fatalf("expected 64MB not widened by 128MB cap, got: %+v", notWidened)
	}

	// 5. Boundary clamping: tiny values clamp up, oversized values clamp down.
	clamped := resolvePluginResourceLimits(&pluginv2.ResourceLimits{
		MaxMemoryMB:  8,
		MaxCPUMilli:  10,
		MaxOpenFiles: 4,
		MaxPids:      2,
	}, 0)
	if clamped.maxMemMB != 32 || clamped.goMemLimitMB != 32 || clamped.maxCPUMilli != 100 || clamped.maxOpenFiles != 16 || clamped.maxPids != 16 {
		t.Fatalf("unexpected lower clamp: %+v", clamped)
	}

	over := resolvePluginResourceLimits(&pluginv2.ResourceLimits{MaxMemoryMB: 8192}, 4096)
	if over.maxMemMB != 2048 || over.goMemLimitMB != 1536 {
		t.Fatalf("unexpected upper clamp: %+v", over)
	}
}

func setupMarketplaceTestManager(t *testing.T) (*Manager, *config.Manager) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatalf("NewManager config: %v", err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1", "localhost"}
		return nil
	}); err != nil {
		t.Fatalf("update AllowedLANHosts: %v", err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	pm := NewManager(d.DB, cfg, nil, nil)
	pm.marketPlatform = "linux/amd64"
	t.Cleanup(pm.ShutdownAll)
	return pm, cfg
}

func TestInstallTaskRetryResetPruningAndMarkErrorPreservesEnabled(t *testing.T) {
	ctx := context.Background()
	pm, _ := setupMarketplaceTestManager(t)

	// 1. resetTransferForRetry resets downloaded bytes and allows progress to step back cleanly.
	pm.marketMu.Lock()
	task := pm.newInstallTaskLocked("demo-p", "Demo Plugin", "marketplace", "install")
	pm.marketInstallTaskID["demo-p"] = task.state.TaskID
	pm.marketMu.Unlock()

	task.updateTransfer(6000, 10000, 1024, 55)
	if st := task.snapshot(); st.Progress != 55 || st.DownloadedBytes != 6000 {
		t.Fatalf("unexpected progress before retry: %+v", st)
	}
	task.resetTransferForRetry("重试下载安装包", 10)
	if st := task.snapshot(); st.Progress != 10 || st.DownloadedBytes != 0 || st.StageLabel != "重试下载安装包" {
		t.Fatalf("expected retry reset to progress=10 and downloaded=0, got %+v", st)
	}
	task.complete(&PluginRecord{ID: "demo-p", Name: "Demo Plugin", Version: "1.0.0"})

	// 2. Evicting completed tasks beyond maxRetainedInstallTasks also cleans stale index entries.
	firstTaskID := task.state.TaskID
	for i := 0; i < maxRetainedInstallTasks+2; i++ {
		pid := fmt.Sprintf("p-%d", i)
		pm.marketMu.Lock()
		extra := pm.newInstallTaskLocked(pid, pid, "enable", "enable")
		pm.enableTaskID[pid] = extra.state.TaskID
		pm.marketMu.Unlock()
		extra.complete(&PluginRecord{ID: pid, Name: pid, Version: "1.0.0"})
	}
	if _, ok := pm.GetInstallTask(firstTaskID); ok {
		t.Fatalf("expected oldest completed task %q to be pruned", firstTaskID)
	}
	pm.marketMu.Lock()
	_, stillMapped := pm.marketInstallTaskID["demo-p"]
	pm.marketMu.Unlock()
	if stillMapped {
		t.Fatalf("expected pruned task ID to be removed from marketInstallTaskID")
	}

	// 3. markPluginError preserves enabled=1 so auto-start & crash-restart policies remain intact.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := pm.db.ExecContext(ctx, `
		INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
		VALUES('crash-p', 'Crash Plugin', '1.0.0', '2.0', '[]', '{}', '[]', '/tmp/crash-p', 'running', 1, 1, ?, ?)
	`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	pm.markPluginError(ctx, "crash-p", "simulated crash")
	rec, err := pm.GetPlugin(ctx, "crash-p")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "error" || !rec.Enabled || rec.LastError != "simulated crash" {
		t.Fatalf("expected status=error with enabled=true preserved, got %+v", rec)
	}
}

func TestPluginConfiguredState(t *testing.T) {
	ctx := context.Background()
	pm, _ := setupMarketplaceTestManager(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	insertPlugin := func(id, schemaJSON string) {
		t.Helper()
		_, err := pm.db.ExecContext(ctx, `
			INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
			VALUES(?, ?, '1.0.0', '2.0', '["storage"]', '{}', ?, '/tmp/' || ?, 'running', 1, 1, ?, ?)
		`, id, id, schemaJSON, id, now, now)
		if err != nil {
			t.Fatal(err)
		}
	}

	insertPlugin("no-cfg", `[]`)
	insertPlugin("req-cfg", `[{"key":"base_url","label":"URL","type":"string","required":true},{"key":"token","label":"Token","type":"secret","required":true}]`)
	insertPlugin("qr-cfg", `[{"key":"cookie","label":"Cookie","type":"secret","required":false,"auth_method":"qrcode"}]`)

	rec, err := pm.GetPlugin(ctx, "no-cfg")
	if err != nil || !rec.Configured {
		t.Fatalf("expected empty-schema plugin configured=true, got rec=%+v err=%v", rec, err)
	}
	rec, err = pm.GetPlugin(ctx, "req-cfg")
	if err != nil || rec.Configured {
		t.Fatalf("expected missing required fields plugin configured=false, got rec=%+v err=%v", rec, err)
	}
	if err := pm.SetConfig(ctx, "req-cfg", map[string]string{"base_url": "https://pan.example", "token": "abc"}); err != nil {
		t.Fatal(err)
	}
	rec, err = pm.GetPlugin(ctx, "req-cfg")
	if err != nil || !rec.Configured {
		t.Fatalf("expected filled required fields plugin configured=true, got rec=%+v err=%v", rec, err)
	}

	rec, err = pm.GetPlugin(ctx, "qr-cfg")
	if err != nil || rec.Configured {
		t.Fatalf("expected qr-auth plugin before login configured=false, got rec=%+v err=%v", rec, err)
	}
	if err := pm.SetConfig(ctx, "qr-cfg", map[string]string{"cookie": "uid=1"}); err != nil {
		t.Fatal(err)
	}
	rec, err = pm.GetPlugin(ctx, "qr-cfg")
	if err != nil || !rec.Configured {
		t.Fatalf("expected qr-auth plugin after login configured=true, got rec=%+v err=%v", rec, err)
	}
}
