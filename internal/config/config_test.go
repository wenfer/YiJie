package config

import (
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/crypto"
)

func TestManagerMasterKeyAndFailClosed(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	dataDir := filepath.Join(tmp, "data")

	mgr, err := NewManager(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	keyPath := filepath.Join(cfgDir, ".master.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat master key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected master key perm 0600, got %o", info.Mode().Perm())
	}

	ct, err := crypto.EncryptAESGCM(mgr.MasterKey(), []byte("super-secret-cookie"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	pt, err := crypto.DecryptAESGCM(mgr.MasterKey(), ct)
	if err != nil || string(pt) != "super-secret-cookie" {
		t.Fatalf("decrypt mismatch: %v %q", err, string(pt))
	}

	// Mark setup completed and delete master key -> must fail rather than regenerating (SEC-01/FR-35).
	if err := mgr.Update(func(c *Config) error {
		c.SetupCompleted = true
		return nil
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatalf("remove master key: %v", err)
	}
	if _, err := NewManager(cfgDir, dataDir); err == nil {
		t.Fatalf("expected error when master key is missing after setup completed")
	}
}
