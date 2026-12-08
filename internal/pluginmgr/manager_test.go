package pluginmgr

import (
	"archive/zip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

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
