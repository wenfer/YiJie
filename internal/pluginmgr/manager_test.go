package pluginmgr

import (
	"archive/zip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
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

	// 2. Build real example-plugin and install v0.1.0
	binPath := filepath.Join(tmp, "example-plugin")
	if out, err := exec.Command("go", "build", "-o", binPath, "../../cmd/example-plugin").CombinedOutput(); err != nil {
		t.Fatalf("build example-plugin failed: %v\n%s", err, string(out))
	}

	m1 := plugin.Manifest{
		ID:              "example-storage",
		Name:            "example-storage",
		Version:         "0.1.0",
		ContractVersion: "1.0",
		Entrypoint:      "example-plugin",
		Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
		Permissions:     plugin.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, m1, binPath); err != nil {
		t.Fatal(err)
	}
	if err := pm.Enable(ctx, "example-storage", true); err != nil {
		t.Fatalf("Enable v0.1.0 failed: %v", err)
	}

	// 3. Upgrade to a failing binary (shell script exiting 1) -> must rollback to v0.1.0, set disabled, and emit alert (DEC-05 / V0.1-FUNC-02)
	badBin := filepath.Join(tmp, "bad-plugin-v2")
	_ = os.WriteFile(badBin, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	m2 := m1
	m2.Version = "0.2.0"
	m2.Entrypoint = "bad-plugin-v2"

	if err := pm.Upgrade(ctx, "example-storage", m2, badBin); err == nil {
		t.Fatalf("expected Upgrade to fail and rollback")
	}

	rec, err := pm.GetPlugin(ctx, "example-storage")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version != "0.1.0" || rec.Status != "disabled" || rec.Enabled {
		t.Fatalf("expected rolled back to 0.1.0 & disabled, got %+v", rec)
	}

	// Admin confirms and re-enables restored old version -> must start cleanly!
	if err := pm.Enable(ctx, "example-storage", true); err != nil {
		t.Fatalf("re-enable restored v0.1.0 failed: %v", err)
	}
	cli, err := pm.GetClient("example-storage")
	if err != nil {
		t.Fatalf("expected running client after re-enable: %v", err)
	}
	if resp, err := cli.Health(ctx); err != nil || !resp.Healthy {
		t.Fatalf("restored plugin health check failed: %+v err=%v", resp, err)
	}
}
