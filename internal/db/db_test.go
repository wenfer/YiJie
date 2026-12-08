package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenMigrateAndConsistentBackup(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")

	d, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer d.Close()

	if err := d.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("IntegrityCheck failed: %v", err)
	}

	backupPath := filepath.Join(tmp, "backup.db")
	if err := d.ConsistentBackup(context.Background(), backupPath); err != nil {
		t.Fatalf("ConsistentBackup failed: %v", err)
	}

	b, err := Open(backupPath)
	if err != nil {
		t.Fatalf("Open backup failed: %v", err)
	}
	defer b.Close()
	if err := b.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("backup IntegrityCheck failed: %v", err)
	}
}

func TestUpgradePreBackupBlocksAndAutoRollbackFR55(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")
	bakDir := filepath.Join(tmp, "backups")

	d, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatalf("initial OpenWithBackupDir failed: %v", err)
	}
	// Seed user, playback state, and plugin encrypted config before simulated upgrade.
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u1', 'alice', 'hash', 'admin', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO plugins(id, name, version, contract_version, binary_path, encrypted_config, status, enabled, installed_at, updated_at) VALUES('p1', 'demo', '0.1.0', '1.0', '/bin/p1', 'AESGCM:secret-blob', 'stopped', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	// Case 1: Backup failure MUST block pending migration without altering DB!
	badBakFile := filepath.Join(tmp, "not_a_dir")
	_ = os.WriteFile(badBakFile, []byte("blocker"), 0o600)
	failBackupSpecs := []MigrationSpec{
		{Version: 99, Name: "099_blocked.sql", SQL: `ALTER TABLE users ADD COLUMN should_not_exist TEXT;`},
	}
	if _, err := d.ApplyMigrations(failBackupSpecs, badBakFile); err == nil {
		t.Fatalf("expected pending migration blocked when backup creation fails")
	}
	var applied99 int
	_ = d.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = 99`).Scan(&applied99)
	if applied99 != 0 {
		t.Fatalf("migration 99 must not run when pre-upgrade backup failed")
	}

	// Case 2: Valid pre-upgrade backup + failing SQL migration -> auto-rollback restores pre-upgrade DB cleanly.
	failingUpgradeSpecs := []MigrationSpec{
		{Version: 99, Name: "099_broken.sql", SQL: `ALTER TABLE users ADD COLUMN partial_col TEXT; INVALID SQL SYNTAX HERE;`},
	}
	outcome, err := d.ApplyMigrations(failingUpgradeSpecs, bakDir)
	if err == nil {
		t.Fatalf("expected failing migration error")
	}
	if !outcome.RolledBack || outcome.PreUpgradeBackupPath == "" || !strings.Contains(filepath.Base(outcome.PreUpgradeBackupPath), "pre-upgrade-") {
		t.Fatalf("expected automatic rollback from pre-upgrade backup, got outcome=%+v", outcome)
	}

	// Re-open with existing version (simulating downgrade/old binary restart): user + plugin encrypted secret intact & no migration 99!
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen after auto-rollback failed: %v", err)
	}
	defer reopened.Close()
	if err := reopened.IntegrityCheck(ctx); err != nil {
		t.Fatalf("integrity check after rollback failed: %v", err)
	}
	var uname, encCfg string
	if err := reopened.QueryRow(`SELECT username FROM users WHERE id = 'u1'`).Scan(&uname); err != nil || uname != "alice" {
		t.Fatalf("expected user alice preserved after rollback, got %q err=%v", uname, err)
	}
	if err := reopened.QueryRow(`SELECT encrypted_config FROM plugins WHERE id = 'p1'`).Scan(&encCfg); err != nil || encCfg != "AESGCM:secret-blob" {
		t.Fatalf("expected plugin encrypted config preserved, got %q err=%v", encCfg, err)
	}
	list, err := ListBackups(ctx, bakDir, true)
	if err != nil || len(list) == 0 || !list[0].IntegrityOK {
		t.Fatalf("expected verified backup listed in bakDir, got %+v err=%v", list, err)
	}
}

func TestScheduleAndApplyPendingRestoreOnStartup(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")
	bakDir := filepath.Join(tmp, "backups")
	if err := os.MkdirAll(bakDir, 0o750); err != nil {
		t.Fatal(err)
	}

	d, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u1', 'keep_me', 'h', 'admin', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	bakName := "good-snap.db"
	if err := d.ConsistentBackup(context.Background(), filepath.Join(bakDir, bakName)); err != nil {
		t.Fatal(err)
	}
	// Mutate current DB after snapshot
	if _, err := d.Exec(`DELETE FROM users WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()

	if err := SchedulePendingRestore(bakDir, bakName); err != nil {
		t.Fatalf("SchedulePendingRestore failed: %v", err)
	}
	reopened, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatalf("OpenWithBackupDir with pending restore failed: %v", err)
	}
	defer reopened.Close()

	var uname string
	if err := reopened.QueryRow(`SELECT username FROM users WHERE id = 'u1'`).Scan(&uname); err != nil || uname != "keep_me" {
		t.Fatalf("expected restored user 'keep_me', got %q err=%v", uname, err)
	}
	if _, err := os.Stat(filepath.Join(bakDir, pendingRestoreMarker)); !os.IsNotExist(err) {
		t.Fatalf("expected pending restore marker removed, stat err=%v", err)
	}
}

func TestMigration011DiscoverSchemaAndIndexes(t *testing.T) {
	tmp := t.TempDir()
	d, err := Open(filepath.Join(tmp, "yijie.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer d.Close()

	ver, err := CurrentSchemaVersion(context.Background(), d.DB)
	if err != nil || ver < 11 {
		t.Fatalf("expected schema version >= 11, got %d err=%v", ver, err)
	}

	for _, tbl := range []string{"discover_user_feedback", "discover_cache", "discover_id_map", "discover_favorites"} {
		var name string
		if err := d.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name); err != nil {
			t.Fatalf("expected table %s to exist: %v", tbl, err)
		}
	}
	for _, idx := range []string{
		"idx_media_items_tmdb_id",
		"idx_media_items_douban_id",
		"idx_media_items_imdb_id",
		"idx_user_item_data_user_updated",
		"idx_discover_feedback_user_action",
		"idx_discover_cache_expires",
		"idx_discover_favorites_user_created",
	} {
		var name string
		if err := d.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil {
			t.Fatalf("expected index %s to exist: %v", idx, err)
		}
	}
}
