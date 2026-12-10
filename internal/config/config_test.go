package config

import (
	"os"
	"path/filepath"
	"strings"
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

func TestConfigSecretsEncryptedAtRest(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	dataDir := filepath.Join(tmp, "data")

	mgr, err := NewManager(cfgDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	const secretTMDB = "tmdb-secret-value-123"
	const secretCookie = "dbcl2=cookie-value-456"
	if err := mgr.Update(func(c *Config) error {
		c.TMDBAPIKey = secretTMDB
		c.DoubanCookie = secretCookie
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(raw)
	if strings.Contains(rawStr, secretTMDB) || strings.Contains(rawStr, secretCookie) {
		t.Fatalf("expected secrets encrypted on disk, got plaintext in config.json: %s", rawStr)
	}
	if !strings.Contains(rawStr, "enc:v1:") {
		t.Fatalf("expected enc:v1: ciphertext prefix in config.json")
	}

	reloaded, err := NewManager(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	got := reloaded.Get()
	if got.TMDBAPIKey != secretTMDB || got.DoubanCookie != secretCookie {
		t.Fatalf("expected decrypted secrets in memory, got tmdb=%q douban=%q", got.TMDBAPIKey, got.DoubanCookie)
	}
}

func TestLocalTransferIntakeModeValidation(t *testing.T) {
	tmp := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if mgr.Get().LocalTransferIntakeMode != LocalTransferIntakeHardlink {
		t.Fatalf("expected default hardlink mode, got %q", mgr.Get().LocalTransferIntakeMode)
	}
	for _, valid := range []string{
		LocalTransferIntakeReadonlyMount,
		LocalTransferIntakeCopy,
		LocalTransferIntakeMove,
		LocalTransferIntakeHardlink,
	} {
		if err := mgr.Update(func(c *Config) error {
			c.LocalTransferIntakeMode = valid
			return nil
		}); err != nil {
			t.Fatalf("expected mode %q valid, got %v", valid, err)
		}
	}
	if err := mgr.Update(func(c *Config) error {
		c.LocalTransferIntakeMode = "invalid_mode"
		return nil
	}); err == nil {
		t.Fatalf("expected invalid local_transfer_intake_mode rejected")
	}
}
