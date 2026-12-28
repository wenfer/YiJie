package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrationFailureFusePreventsRestartLoop(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")
	bakDir := filepath.Join(tmp, "backups")

	d, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatal(err)
	}
	failing := []MigrationSpec{
		{Version: 99, Name: "099_broken.sql", SQL: `ALTER TABLE users ADD COLUMN extra TEXT; INVALID SQL;`},
	}
	outcome, err := d.ApplyMigrations(failing, bakDir)
	if err == nil || !outcome.RolledBack {
		t.Fatalf("expected rollback on broken migration, outcome=%+v err=%v", outcome, err)
	}
	if _, err := os.Stat(migrationFusePath(dbPath)); err != nil {
		t.Fatalf("expected migration fuse marker after rollback: %v", err)
	}

	// Simulate container restart: reopening must work (no pending embedded migrations),
	// but retrying the same target version must be refused without a new backup/restore cycle.
	d2, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatalf("reopen after rollback failed: %v", err)
	}
	defer d2.Close()
	before, _ := ListBackups(ctx, bakDir, false)
	if _, err := d2.ApplyMigrations(failing, bakDir); err == nil || !strings.Contains(err.Error(), "熔断") {
		t.Fatalf("expected fuse refusal on retry, got %v", err)
	}
	after, _ := ListBackups(ctx, bakDir, false)
	if len(after) != len(before) {
		t.Fatalf("fuse refusal must not create another pre-upgrade backup: before=%d after=%d", len(before), len(after))
	}

	// A newer build (higher target version) may try once; success clears the fuse.
	d3, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatal(err)
	}
	defer d3.Close()
	fixed := []MigrationSpec{
		{Version: 100, Name: "100_fixed.sql", SQL: `ALTER TABLE users ADD COLUMN extra TEXT;`},
	}
	if outcome, err := d3.ApplyMigrations(fixed, bakDir); err != nil || len(outcome.AppliedVersions) != 1 {
		t.Fatalf("expected higher target version to succeed after fuse check, outcome=%+v err=%v", outcome, err)
	}
	if _, err := os.Stat(migrationFusePath(dbPath)); !os.IsNotExist(err) {
		t.Fatalf("expected fuse cleared after successful migration, stat err=%v", err)
	}
}

func TestScheduledBackupIfDueRetentionAndExport(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")
	bakDir := filepath.Join(tmp, "backups")
	exportDir := filepath.Join(tmp, "export")

	d, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	opts := ScheduledBackupOptions{
		BackupDir: bakDir,
		ExportDir: exportDir,
		Retention: 2,
		Interval:  24 * time.Hour,
		Timeout:   2 * time.Minute,
		Now:       func() time.Time { return now },
	}
	p1, err := RunScheduledBackupIfDue(context.Background(), d, opts)
	if err != nil || p1 == "" {
		t.Fatalf("first scheduled backup failed: path=%q err=%v", p1, err)
	}
	if err := VerifyBackupIntegrity(context.Background(), p1); err != nil {
		t.Fatalf("scheduled backup integrity failed: %v", err)
	}
	// Same time: not due again.
	if p2, err := RunScheduledBackupIfDue(context.Background(), d, opts); err != nil || p2 != "" {
		t.Fatalf("expected skip when not due, got path=%q err=%v", p2, err)
	}
	// Advance 25h twice -> retention 2 keeps the newest two in both dirs.
	now = now.Add(25 * time.Hour)
	if _, err := RunScheduledBackupIfDue(context.Background(), d, opts); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if _, err := RunScheduledBackupIfDue(context.Background(), d, opts); err != nil {
		t.Fatal(err)
	}
	mainFiles, _ := listScheduledBackups(bakDir)
	exportFiles, _ := listScheduledBackups(exportDir)
	if len(mainFiles) != 2 || len(exportFiles) != 2 {
		t.Fatalf("expected retention=2 in both dirs, main=%v export=%v", mainFiles, exportFiles)
	}
	if mainFiles[0] != exportFiles[0] {
		t.Fatalf("expected newest backup mirrored to export dir: main=%v export=%v", mainFiles, exportFiles)
	}
}

func TestPendingRestorePreSwapUsesConsistentSnapshot(t *testing.T) {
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
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u1', 'before_swap', 'h', 'admin', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	bakName := "snap.db"
	if err := d.ConsistentBackup(context.Background(), filepath.Join(bakDir, bakName)); err != nil {
		t.Fatal(err)
	}
	// Mutate after snapshot while WAL may still hold pages.
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u2', 'after_snap', 'h', 'user', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := SchedulePendingRestore(bakDir, bakName); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithBackupDir(dbPath, bakDir)
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	defer reopened.Close()

	matches, _ := filepath.Glob(filepath.Join(bakDir, "pre-swap-*.db"))
	if len(matches) == 0 {
		t.Fatalf("expected pre-swap snapshot")
	}
	if err := VerifyBackupIntegrity(context.Background(), matches[len(matches)-1]); err != nil {
		t.Fatalf("pre-swap snapshot must be consistent/valid: %v", err)
	}
}
