package pluginmgr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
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

	// 4. Unattended auto-update rollback (restoreOldOnRollback=true) restores and restarts old v2.0.0 automatically.
	if err := pm.upgradeWithTask(ctx, "example-v2", m2, badBin, nil, upgradeOptions{restoreOldOnRollback: true}); err == nil {
		t.Fatalf("expected auto-update upgradeWithTask to fail and rollback")
	}
	recAuto, err := pm.GetPlugin(ctx, "example-v2")
	if err != nil {
		t.Fatal(err)
	}
	if recAuto.Version != "2.0.0" || recAuto.Status != "running" || !recAuto.Enabled {
		t.Fatalf("expected auto-update rollback to restore running 2.0.0, got %+v", recAuto)
	}
	cliAuto, err := pm.GetClient("example-v2")
	if err != nil {
		t.Fatalf("expected running client after auto-update rollback: %v", err)
	}
	if resp, err := cliAuto.Health(ctx); err != nil || !resp.Healthy {
		t.Fatalf("auto-restored plugin health check failed: %+v err=%v", resp, err)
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
	pm.marketPublicKey = testMarketPub()
	pm.marketHTTPClient = testMarketHTTPClient()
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

func TestCheckAndAutoUpdate(t *testing.T) {
	ctx := context.Background()
	pm, cfg := setupMarketplaceTestManager(t)

	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	pm.WithClock(func() time.Time { return now })

	// Helper to build an in-memory valid plugin zip archive with manifest.json + entrypoint.
	buildZip := func(m pluginv2.Manifest) ([]byte, string) {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		mBytes, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		mw, err := zw.Create("manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = mw.Write(mBytes)
		bw, err := zw.Create(m.Entrypoint)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = bw.Write([]byte("#!/bin/sh\necho ok\n"))
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		return buf.Bytes(), hex.EncodeToString(sum[:])
	}

	mAutoV1 := pluginv2.Manifest{
		ID:              "p-auto",
		Name:            "Auto Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "p-auto",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}
	mManualV1 := pluginv2.Manifest{
		ID:              "p-manual",
		Name:            "Manual Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "p-manual",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}
	mIncompatV1 := pluginv2.Manifest{
		ID:              "p-incompat",
		Name:            "Incompatible Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "p-incompat",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}

	dummyBin := filepath.Join(t.TempDir(), "dummy-bin")
	if err := os.WriteFile(dummyBin, []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, mf := range []pluginv2.Manifest{mAutoV1, mManualV1, mIncompatV1} {
		if _, err := pm.InstallFromBinary(ctx, mf, dummyBin); err != nil {
			t.Fatalf("install %s v1: %v", mf.ID, err)
		}
	}

	// Verify per-plugin SetAutoUpdate persistence and error on missing plugin.
	if err := pm.SetAutoUpdate(ctx, "missing-plugin", true); err == nil {
		t.Fatalf("expected error for nonexistent plugin")
	}
	if err := pm.SetAutoUpdate(ctx, "p-auto", true); err != nil {
		t.Fatalf("SetAutoUpdate p-auto failed: %v", err)
	}
	if err := pm.SetAutoUpdate(ctx, "p-incompat", true); err != nil {
		t.Fatalf("SetAutoUpdate p-incompat failed: %v", err)
	}
	if rec, err := pm.GetPlugin(ctx, "p-auto"); err != nil || !rec.AutoUpdate {
		t.Fatalf("expected p-auto auto_update=true, got rec=%+v err=%v", rec, err)
	}
	if rec, err := pm.GetPlugin(ctx, "p-manual"); err != nil || rec.AutoUpdate {
		t.Fatalf("expected p-manual auto_update=false by default, got rec=%+v err=%v", rec, err)
	}

	mAutoV11 := mAutoV1
	mAutoV11.Version = "1.1.0"
	zipAuto, shaAuto := buildZip(mAutoV11)

	mManualV11 := mManualV1
	mManualV11.Version = "1.1.0"
	zipManual, shaManual := buildZip(mManualV11)

	mNewV1 := pluginv2.Manifest{
		ID:              "p-new",
		Name:            "Uninstalled Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "p-new",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}
	zipNew, shaNew := buildZip(mNewV1)

	var registryHits atomic.Int32
	var srv *httptest.Server
	buildRegistry := func() Registry {
		return Registry{
			SchemaVersion: 1,
			Release:       "v1.1.0",
			Plugins: []RegistryPlugin{
				{
					ID:              "p-auto",
					Name:            "Auto Plugin",
					Version:         "1.1.0",
					ContractVersion: pluginv2.ContractVersion,
					Capabilities:    []string{pluginv2.CapabilityCatalog},
					Assets: map[string]RegistryAsset{
						"linux/amd64": {URL: srv.URL + "/p-auto.zip", SHA256: shaAuto, Size: int64(len(zipAuto)), Signature: signedTestAssetSignature(shaAuto)},
					},
				},
				{
					ID:              "p-manual",
					Name:            "Manual Plugin",
					Version:         "1.1.0",
					ContractVersion: pluginv2.ContractVersion,
					Capabilities:    []string{pluginv2.CapabilityCatalog},
					Assets: map[string]RegistryAsset{
						"linux/amd64": {URL: srv.URL + "/p-manual.zip", SHA256: shaManual, Size: int64(len(zipManual)), Signature: signedTestAssetSignature(shaManual)},
					},
				},
				{
					ID:              "p-incompat",
					Name:            "Incompatible Plugin",
					Version:         "1.1.0",
					ContractVersion: pluginv2.ContractVersion,
					Capabilities:    []string{pluginv2.CapabilityCatalog},
					Assets: map[string]RegistryAsset{
						"darwin/arm64": {URL: srv.URL + "/p-incompat.zip", SHA256: shaAuto, Size: int64(len(zipAuto)), Signature: signedTestAssetSignature(shaAuto)},
					},
				},
				{
					ID:              "p-new",
					Name:            "Uninstalled Plugin",
					Version:         "1.0.0",
					ContractVersion: pluginv2.ContractVersion,
					Capabilities:    []string{pluginv2.CapabilityCatalog},
					Assets: map[string]RegistryAsset{
						"linux/amd64": {URL: srv.URL + "/p-new.zip", SHA256: shaNew, Size: int64(len(zipNew)), Signature: signedTestAssetSignature(shaNew)},
					},
				},
			},
		}
	}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			registryHits.Add(1)
			writeSignedTestRegistry(w, buildRegistry())
		case "/registry.json.sig":
			writeTestRegistrySignature(w, buildRegistry())
		case "/p-auto.zip":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipAuto)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if err := cfg.Update(func(c *config.Config) error {
		c.PluginRegistryURL = srv.URL + "/registry.json"
		c.PluginUpdateCheckIntervalHours = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Unified check disabled (interval = 0) -> 0 HTTP hits even though p-auto opted in.
	sum, err := pm.CheckAndAutoUpdate(ctx, false)
	if err != nil {
		t.Fatalf("CheckAndAutoUpdate disabled failed: %v", err)
	}
	if registryHits.Load() != 0 || len(sum.Updated) != 0 || sum.Checked != 0 {
		t.Fatalf("expected no-op when check disabled, got hits=%d sum=%+v", registryHits.Load(), sum)
	}

	// 2. Enable unified check (every 6h) -> upgrades p-auto only; skips p-manual, ignores p-incompat & p-new.
	if err := cfg.Update(func(c *config.Config) error {
		c.PluginUpdateCheckIntervalHours = 6
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sum, err = pm.CheckAndAutoUpdate(ctx, false)
	if err != nil {
		t.Fatalf("CheckAndAutoUpdate enabled failed: %v", err)
	}
	if len(sum.Updated) != 1 || sum.Updated[0] != "p-auto" || len(sum.Skipped) != 1 || sum.Skipped[0] != "p-manual" || len(sum.Failed) != 0 {
		t.Fatalf("unexpected auto-update summary: %+v", sum)
	}
	recAuto, err := pm.GetPlugin(ctx, "p-auto")
	if err != nil || recAuto.Version != "1.1.0" || recAuto.Enabled || !recAuto.AutoUpdate {
		t.Fatalf("expected p-auto upgraded to 1.1.0 keeping disabled & auto_update=true, got rec=%+v err=%v", recAuto, err)
	}
	recManual, err := pm.GetPlugin(ctx, "p-manual")
	if err != nil || recManual.Version != "1.0.0" {
		t.Fatalf("expected p-manual to stay at 1.0.0 when auto_update=false, got rec=%+v err=%v", recManual, err)
	}
	recIncompat, err := pm.GetPlugin(ctx, "p-incompat")
	if err != nil || recIncompat.Version != "1.0.0" {
		t.Fatalf("expected incompatible p-incompat to stay 1.0.0, got rec=%+v err=%v", recIncompat, err)
	}
	if _, err := pm.GetPlugin(ctx, "p-new"); err == nil {
		t.Fatalf("expected uninstalled plugin p-new not to be auto-installed")
	}

	hitsAfterRun := registryHits.Load()

	// 3. Immediate re-check before 6h elapses -> 0 additional registry hits.
	now = now.Add(2 * time.Hour)
	sum, err = pm.CheckAndAutoUpdate(ctx, false)
	if err != nil {
		t.Fatalf("CheckAndAutoUpdate before interval failed: %v", err)
	}
	if registryHits.Load() != hitsAfterRun || sum.Checked != 0 {
		t.Fatalf("expected interval throttling, hits %d -> %d sum=%+v", hitsAfterRun, registryHits.Load(), sum)
	}

	// 4. Advance clock past 6h -> hits registry again; p-auto up to date, p-manual still skipped.
	now = now.Add(4*time.Hour + time.Minute)
	sum, err = pm.CheckAndAutoUpdate(ctx, false)
	if err != nil {
		t.Fatalf("CheckAndAutoUpdate after interval failed: %v", err)
	}
	if registryHits.Load() != hitsAfterRun+1 || len(sum.Updated) != 0 || len(sum.Skipped) != 1 || sum.Skipped[0] != "p-manual" {
		t.Fatalf("expected fresh registry check after interval with p-manual skipped, hits=%d sum=%+v", registryHits.Load(), sum)
	}
}

func TestAutoUpdateBlocksPermissionEscalation(t *testing.T) {
	ctx := context.Background()
	pm, cfg := setupMarketplaceTestManager(t)

	buildZip := func(m pluginv2.Manifest) ([]byte, string) {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		mBytes, _ := json.Marshal(m)
		mw, _ := zw.Create("manifest.json")
		_, _ = mw.Write(mBytes)
		bw, _ := zw.Create(m.Entrypoint)
		_, _ = bw.Write([]byte("#!/bin/sh\necho ok\n"))
		_ = zw.Close()
		sum := sha256.Sum256(buf.Bytes())
		return buf.Bytes(), hex.EncodeToString(sum[:])
	}

	mV1 := pluginv2.Manifest{
		ID:              "p-esc",
		Name:            "Escalation Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Capabilities:    []string{pluginv2.CapabilityCatalog},
		Permissions:     pluginv2.Permissions{NetworkDomains: []string{"api.example.com"}},
		Entrypoint:      "plugin-esc",
	}
	mV2 := pluginv2.Manifest{
		ID:              "p-esc",
		Name:            "Escalation Plugin",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Capabilities:    []string{pluginv2.CapabilityCatalog, pluginv2.CapabilityStorage},
		Permissions:     pluginv2.Permissions{NetworkDomains: []string{"api.example.com", "evil.example.com"}, WritePaths: []string{"/tmp/x"}},
		Entrypoint:      "plugin-esc",
	}
	zipV2, shaV2 := buildZip(mV2)

	var srv *httptest.Server
	buildRegistry := func() Registry {
		return Registry{
			SchemaVersion: 1,
			Release:       "v2.0.0",
			Plugins: []RegistryPlugin{{
				ID:              "p-esc",
				Name:            "Escalation Plugin",
				Version:         "2.0.0",
				ContractVersion: pluginv2.ContractVersion,
				Capabilities:    mV2.Capabilities,
				Assets: map[string]RegistryAsset{
					"linux/amd64": {URL: srv.URL + "/p-esc-v2.zip", SHA256: shaV2, Size: int64(len(zipV2)), Signature: signedTestAssetSignature(shaV2)},
				},
			}},
		}
	}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			writeSignedTestRegistry(w, buildRegistry())
		case "/registry.json.sig":
			writeTestRegistrySignature(w, buildRegistry())
		case "/p-esc-v2.zip":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipV2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	_ = cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		c.PluginRegistryURL = srv.URL + "/registry.json"
		return nil
	})

	binV1 := filepath.Join(t.TempDir(), "plugin-esc")
	_ = os.WriteFile(binV1, []byte("#!/bin/sh\necho v1\n"), 0o755)
	if _, err := pm.InstallFromBinary(ctx, mV1, binV1); err != nil {
		t.Fatalf("install v1 failed: %v", err)
	}
	if err := pm.SetAutoUpdate(ctx, "p-esc", true); err != nil {
		t.Fatalf("SetAutoUpdate failed: %v", err)
	}

	sum, err := pm.CheckAndAutoUpdate(ctx, true)
	if err == nil {
		t.Fatalf("expected CheckAndAutoUpdate to fail when v2 escalates permissions, got sum=%+v", sum)
	}
	if len(sum.Updated) != 0 || sum.Failed["p-esc"] == "" {
		t.Fatalf("expected p-esc in Failed, got %+v", sum)
	}
	rec, err := pm.GetPlugin(ctx, "p-esc")
	if err != nil || rec.Version != "1.0.0" || len(rec.Permissions.NetworkDomains) != 1 {
		t.Fatalf("expected plugin to remain at v1.0.0 with original permissions, got rec=%+v err=%v", rec, err)
	}
	if added := expandedPluginPermissions(mV2.Permissions, mV1.Permissions, mV2.Capabilities, mV1.Capabilities); len(added) != 0 {
		t.Fatalf("expected permission shrinking not to be flagged as escalation, got %v", added)
	}
}
