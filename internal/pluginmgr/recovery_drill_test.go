//go:build linux

package pluginmgr

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

// TestStopServiceBackupAndRecoveryDrill exercises manual backup & recovery flow end-to-end.
func TestStopServiceBackupAndRecoveryDrill(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	dataDir := filepath.Join(tmp, "data")
	safeBakDir := filepath.Join(tmp, "offsite_backup")
	_ = os.MkdirAll(safeBakDir, 0o755)

	// 1. Start initial instance and populate user, config, encrypted plugin secret.
	cfg1, err := config.NewManager(cfgDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	d1, err := db.Open(cfg1.DBPath())
	if err != nil {
		t.Fatal(err)
	}

	events1 := telemetry.NewEventStore(d1.DB, nil)
	auth1 := auth.NewService(d1.DB, cfg1)
	pm1 := NewManager(d1.DB, cfg1, events1, nil)

	u, err := auth1.CreateUser(ctx, "nasadmin", "drillpass123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg1.Update(func(c *config.Config) error {
		c.SetupCompleted = true
		c.ServerName = "yijie"
		return nil
	})

	dummyBin := filepath.Join(tmp, "dummy-plugin")
	_ = os.WriteFile(dummyBin, []byte("#!/bin/sh\nsleep 1\n"), 0o755)
	_, err = pm1.InstallFromBinary(ctx, pluginv2.Manifest{
		ID:              "drill-plugin",
		Name:            "drill-plugin",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "dummy-plugin",
		Capabilities:    []string{pluginv2.CapabilityStorage},
		ConfigSchema:    []pluginv2.ConfigField{{Key: "cookie", Label: "Cookie", Type: "secret"}},
	}, dummyBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := pm1.SetConfig(ctx, "drill-plugin", map[string]string{
		"base_url": "https://pan.example.com",
		"cookie":   "PAN_SID=top_secret_value",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Consistent online SQLite backup (VACUUM INTO) + backup .master.key + config.json
	dbBackupPath := filepath.Join(safeBakDir, "yijie-backup.db")
	if err := d1.ConsistentBackup(ctx, dbBackupPath); err != nil {
		t.Fatal(err)
	}
	keyBak, err := os.ReadFile(filepath.Join(cfgDir, ".master.key"))
	if err != nil {
		t.Fatal(err)
	}
	cfgBak, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = d1.Close()

	// 3. Simulate DB corruption and verify detection
	_ = os.Remove(cfg1.DBPath() + "-wal")
	_ = os.Remove(cfg1.DBPath() + "-shm")
	_ = os.WriteFile(cfg1.DBPath(), []byte("CORRUPTED_DB_BYTES"), 0o644)
	if _, err := db.Open(cfg1.DBPath()); err == nil {
		t.Fatalf("expected corrupted DB open to fail")
	}

	// 4. Stop-service recovery: verify backup integrity, restore DB + config + 0600 master key
	bakCheck, err := db.Open(dbBackupPath)
	if err != nil {
		t.Fatalf("open backup failed: %v", err)
	}
	if err := bakCheck.IntegrityCheck(ctx); err != nil {
		t.Fatalf("backup integrity check failed: %v", err)
	}
	_ = bakCheck.Close()

	rawDB, err := os.ReadFile(dbBackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg1.DBPath(), rawDB, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, ".master.key"), keyBak, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), cfgBak, 0o600); err != nil {
		t.Fatal(err)
	}

	// 5. Restart instance and verify user login + plugin secret decryption succeed
	cfg2, err := config.NewManager(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("restart config manager failed: %v", err)
	}
	d2, err := db.Open(cfg2.DBPath())
	if err != nil {
		t.Fatalf("restart db open failed: %v", err)
	}
	defer d2.Close()

	auth2 := auth.NewService(d2.DB, cfg2)
	sess, _, err := auth2.Authenticate(ctx, u.Username, "drillpass123", "admin", auth.ClientInfo{})
	if err != nil || sess.User.ID != u.ID {
		t.Fatalf("post-recovery admin login failed: %v", err)
	}

	pm2 := NewManager(d2.DB, cfg2, nil, nil)
	plainCfg, err := pm2.decryptConfig(ctx, "drill-plugin")
	if err != nil {
		t.Fatalf("post-recovery plugin secret decrypt failed: %v", err)
	}
	if plainCfg["cookie"] != "PAN_SID=top_secret_value" {
		t.Fatalf("post-recovery decrypted cookie mismatch: %q", plainCfg["cookie"])
	}
}
