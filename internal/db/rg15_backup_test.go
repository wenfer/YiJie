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

func TestPendingRestoreRecoversFromCorruptedLiveDB(t *testing.T) {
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
	if _, err := d.Exec(`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u_good', 'healthy_user', 'h', 'admin', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	bakName := "healthy-snap.db"
	if err := d.ConsistentBackupVerified(context.Background(), filepath.Join(bakDir, bakName), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// Corrupt live DB and its -wal/-shm sidecars with garbage bytes so VACUUM INTO must fail.
	if err := os.WriteFile(dbPath, []byte("CORRUPTED-SQLITE-HEADER-BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-wal", []byte("CORRUPTED-WAL-BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-shm", []byte("CORRUPTED-SHM-BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SchedulePendingRestore(bakDir, bakName); err != nil {
		t.Fatal(err)
	}

	// Disaster recovery MUST NOT deadlock on consistentBackupFile failure; it must preserve corrupt files and complete swap.
	reopened, err := OpenWithBackupTimeout(dbPath, bakDir, 30*time.Second)
	if err != nil {
		t.Fatalf("disaster recovery from corrupted live DB failed: %v", err)
	}
	defer reopened.Close()

	var uname string
	if err := reopened.QueryRow(`SELECT username FROM users WHERE id = 'u_good'`).Scan(&uname); err != nil || uname != "healthy_user" {
		t.Fatalf("expected restored healthy_user, got %q err=%v", uname, err)
	}

	// No partial pre-swap-*.db or hidden .pre-swap-*.tmp leftover should exist.
	if partial, _ := filepath.Glob(filepath.Join(bakDir, "pre-swap-*.db")); len(partial) != 0 {
		t.Fatalf("unexpected partial pre-swap snapshot left behind: %v", partial)
	}
	if hiddenTmp, _ := filepath.Glob(filepath.Join(bakDir, ".pre-swap-*.tmp")); len(hiddenTmp) != 0 {
		t.Fatalf("unexpected hidden pre-swap temp file left behind: %v", hiddenTmp)
	}

	// Forensic copies of corrupt live DB + -wal + -shm must be preserved in backupDir.
	corruptMain, _ := filepath.Glob(filepath.Join(bakDir, "corrupt-pre-swap-*.db"))
	if len(corruptMain) != 1 {
		t.Fatalf("expected 1 preserved corrupt-pre-swap-*.db file, got %v", corruptMain)
	}
	if raw, rErr := os.ReadFile(corruptMain[0]); rErr != nil || string(raw) != "CORRUPTED-SQLITE-HEADER-BYTES" {
		t.Fatalf("preserved corrupt main DB mismatch: %q err=%v", string(raw), rErr)
	}
	if raw, rErr := os.ReadFile(corruptMain[0] + "-wal"); rErr != nil || string(raw) != "CORRUPTED-WAL-BYTES" {
		t.Fatalf("preserved corrupt WAL mismatch: %q err=%v", string(raw), rErr)
	}
	if raw, rErr := os.ReadFile(corruptMain[0] + "-shm"); rErr != nil || string(raw) != "CORRUPTED-SHM-BYTES" {
		t.Fatalf("preserved corrupt SHM mismatch: %q err=%v", string(raw), rErr)
	}

	// Case 2: Valid SQLite header with corrupted interior pages so VACUUM INTO runs and fails mid-way.
	_ = reopened.Close()
	rawDB, err := os.ReadFile(dbPath)
	if err != nil || len(rawDB) < 8192 {
		t.Fatalf("expected valid db >=8192 bytes, len=%d err=%v", len(rawDB), err)
	}
	for i := 4096; i < len(rawDB); i++ {
		rawDB[i] ^= 0xff
	}
	if err := os.WriteFile(dbPath, rawDB, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SchedulePendingRestore(bakDir, bakName); err != nil {
		t.Fatal(err)
	}
	reopened2, err := OpenWithBackupTimeout(dbPath, bakDir, 30*time.Second)
	if err != nil {
		t.Fatalf("disaster recovery from interior-corrupted live DB failed: %v", err)
	}
	defer reopened2.Close()
	if hiddenTmp, _ := filepath.Glob(filepath.Join(bakDir, ".pre-swap-*.tmp")); len(hiddenTmp) != 0 {
		t.Fatalf("unexpected hidden pre-swap temp file left after interior-corrupt VACUUM failure: %v", hiddenTmp)
	}
	var uname2 string
	if err := reopened2.QueryRow(`SELECT username FROM users WHERE id = 'u_good'`).Scan(&uname2); err != nil || uname2 != "healthy_user" {
		t.Fatalf("expected restored healthy_user after interior-corrupt recovery, got %q err=%v", uname2, err)
	}
}

func TestApplyPendingRestoreHandlesPostRestoreMarkerError(t *testing.T) {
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
	bakName := "staged-restore-test.db"
	if err := d.ConsistentBackupVerified(context.Background(), filepath.Join(bakDir, bakName), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()

	base := strings.TrimSuffix(bakName, ".db")
	bp, op := PostRestoreSidecarPaths(bakDir, base)
	if err := os.WriteFile(bp, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(op, []byte(`{"refills":{"k":"v"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SchedulePendingRestore(bakDir, bakName); err != nil {
		t.Fatal(err)
	}

	// Block writePostRestoreConfigMarker by placing a directory at its .tmp path.
	blocker := filepath.Join(bakDir, postRestoreConfigMarker+".tmp")
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPendingRestore(dbPath, bakDir); err == nil {
		t.Fatalf("expected ApplyPendingRestore to return error when writePostRestoreConfigMarker fails")
	}
	// .pending-restore marker must remain so the failure is not silently dropped.
	if _, err := os.Stat(filepath.Join(bakDir, pendingRestoreMarker)); err != nil {
		t.Fatalf("expected .pending-restore marker preserved on post-restore marker write failure: %v", err)
	}
	// Pre-writing the marker before swap aborts cleanly: no pre-swap snapshot is created.
	if pres, _ := filepath.Glob(filepath.Join(bakDir, "pre-swap-*.db")); len(pres) != 0 {
		t.Fatalf("marker write failure must abort before creating pre-swap snapshot: %v", pres)
	}
}

func TestSchedulePendingRestoreOverwriteCleansOldSidecars(t *testing.T) {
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
	for _, name := range []string{"old-target.db", "new-target.db"} {
		if err := d.ConsistentBackupVerified(context.Background(), filepath.Join(bakDir, name), 30*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	_ = d.Close()

	oldB, oldO := PostRestoreSidecarPaths(bakDir, "old-target")
	newB, newO := PostRestoreSidecarPaths(bakDir, "new-target")
	for _, p := range []string{oldB, oldO, newB, newO} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := SchedulePendingRestore(bakDir, "old-target.db"); err != nil {
		t.Fatal(err)
	}
	if err := SchedulePendingRestore(bakDir, "new-target.db"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{oldB, oldO} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("stale sidecar %s not removed after scheduling newer restore: %v", p, err)
		}
	}
	for _, p := range []string{newB, newO} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("new target sidecar %s unexpectedly removed: %v", p, err)
		}
	}
}

func TestApplyPendingRestoreIdempotentWhenLiveAlreadyMatchesStaged(t *testing.T) {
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
	// Insert a row so the staged snapshot differs from the default open state.
	if _, err := d.Exec("INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u_same','same_user','x','admin',0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')"); err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	stagedName := "staged-restore-idem.db"
	stagedPath := filepath.Join(bakDir, stagedName)
	if err := d.ConsistentBackupVerified(context.Background(), stagedPath, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()

	// Simulate a previous startup that swapped the live DB but failed before writing the post-restore marker.
	raw, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	base := strings.TrimSuffix(stagedName, ".db")
	bp, op := PostRestoreSidecarPaths(bakDir, base)
	if err := os.WriteFile(bp, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(op, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SchedulePendingRestore(bakDir, stagedName); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPendingRestore(dbPath, bakDir); err != nil {
		t.Fatalf("idempotent ApplyPendingRestore failed: %v", err)
	}
	if pres, _ := filepath.Glob(filepath.Join(bakDir, "pre-swap-*.db")); len(pres) != 0 {
		t.Fatalf("already-identical live DB must skip pre-swap snapshot creation: %v", pres)
	}
	if _, err := os.Stat(filepath.Join(bakDir, pendingRestoreMarker)); !os.IsNotExist(err) {
		t.Fatalf("pending marker must be cleared after success: %v", err)
	}
	if _, err := PendingPostRestoreBase(bakDir); err != nil {
		t.Fatalf("post-restore marker should be valid: %v", err)
	}
}

func TestScheduledBackupFailureLeavesNoArtifactAndDoesNotSkipNextRun(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "yijie.db")
	bakDir := filepath.Join(tmp, "backups")
	d, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	opts := ScheduledBackupOptions{
		BackupDir: bakDir,
		Retention: 3,
		Interval:  24 * time.Hour,
		Timeout:   time.Minute,
		Now:       func() time.Time { return now },
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if p, err := RunScheduledBackupIfDue(canceledCtx, d, opts); err == nil || p != "" {
		t.Fatalf("expected canceled scheduled backup to fail, got path=%q err=%v", p, err)
	}
	entries, _ := os.ReadDir(bakDir)
	if len(entries) != 0 {
		t.Fatalf("expected zero leftover files in backupDir after failed scheduled backup, got %d", len(entries))
	}

	// Immediately retry at the same timestamp -> must NOT be skipped due to stale ModTime.
	p, err := RunScheduledBackupIfDue(context.Background(), d, opts)
	if err != nil || p == "" {
		t.Fatalf("expected retry after failed scheduled backup to run and succeed, got path=%q err=%v", p, err)
	}
	if err := VerifyBackupIntegrity(context.Background(), p); err != nil {
		t.Fatalf("retry scheduled backup integrity failed: %v", err)
	}
}

func TestMigrations027And028ParentChecksAndThreeDigitEpisodes(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "mig027_028.db")

	allSpecs, err := loadEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var preSpecs, targetSpecs []MigrationSpec
	for _, s := range allSpecs {
		if s.Version <= 26 {
			preSpecs = append(preSpecs, s)
		} else if s.Version == 27 || s.Version == 28 {
			targetSpecs = append(targetSpecs, s)
		}
	}
	if len(targetSpecs) != 2 {
		t.Fatalf("expected migrations 27 and 28, found %d", len(targetSpecs))
	}

	d, err := openRaw(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.ApplyMigrations(preSpecs, ""); err != nil {
		t.Fatalf("apply migrations <=26 failed: %v", err)
	}

	now := "2026-12-28T00:00:00Z"
	// Seed library, user, valid series, 3-digit episodes, valid movie work, and orphan rows (simulating legacy pre-FK data).
	conn, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	seedStmts := []string{
		`INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u1', 'tester', 'h', 'admin', 0, '` + now + `', '` + now + `')`,
		`INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib1', 'TV', 'series', '[]', '` + now + `', '` + now + `')`,
		// Valid Series work
		`INSERT INTO media_works(id, kind, local_key, canonical_keys_json, title, created_at, updated_at) VALUES('w_series', 'series', 'series:onepiece', '{"local_key":"series:onepiece"}', 'One Piece', '` + now + `', '` + now + `')`,
		// Episode 100 with buggy inherited series local_key -> must be repaired to series:onepiece:S01E100
		`INSERT INTO media_works(id, kind, parent_work_id, local_key, canonical_keys_json, title, season_number, episode_number, created_at, updated_at) VALUES('w_ep100', 'episode', 'w_series', 'series:onepiece', '{"local_key":"series:onepiece"}', 'EP100', 1, 100, '` + now + `', '` + now + `')`,
		// Episode 105 with already-valid 3-digit custom local_key -> must NOT be overwritten
		`INSERT INTO media_works(id, kind, parent_work_id, local_key, canonical_keys_json, title, season_number, episode_number, created_at, updated_at) VALUES('w_ep105', 'episode', 'w_series', 'custom:onepiece:S01E105', '{"local_key":"custom:onepiece:S01E105"}', 'EP105', 1, 105, '` + now + `', '` + now + `')`,
		// Orphan episode whose parent_work_id does not exist -> migration 027 must skip without NOT NULL failure
		`INSERT INTO media_works(id, kind, parent_work_id, local_key, canonical_keys_json, title, season_number, episode_number, created_at, updated_at) VALUES('w_orphan_ep', 'episode', 'missing_series_id', 'orphan:key', '{}', 'Orphan EP', 1, 1, '` + now + `', '` + now + `')`,
		// Valid item + user_item_data pointing to existing work w_ep100
		`INSERT INTO media_items(id, library_id, type, title, work_id, created_at, updated_at) VALUES('itm_valid', 'lib1', 'Episode', 'EP100', 'w_ep100', '` + now + `', '` + now + `')`,
		`INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at) VALUES('u1', 'itm_valid', 12345, 1, 2, 1, '` + now + `', '` + now + `')`,
		// Orphan item pointing to nonexistent media_works row -> migration 028 must skip without FK error
		`INSERT INTO media_items(id, library_id, type, title, work_id, created_at, updated_at) VALUES('itm_orphan', 'lib1', 'Movie', 'Ghost', 'nonexistent_work_id', '` + now + `', '` + now + `')`,
		`INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at) VALUES('u1', 'itm_orphan', 99999, 1, 1, 1, '` + now + `', '` + now + `')`,
	}
	for _, stmt := range seedStmts {
		if _, err := conn.ExecContext(context.Background(), stmt); err != nil {
			_ = conn.Close()
			t.Fatalf("seed failed (%s): %v", stmt, err)
		}
	}
	_, _ = conn.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`)
	_ = conn.Close()

	// Apply migrations 027 and 028 under normal PRAGMA foreign_keys = ON.
	if _, err := d.ApplyMigrations(targetSpecs, ""); err != nil {
		t.Fatalf("apply migrations 027/028 failed: %v", err)
	}

	var ep100Key, ep105Key, orphanKey string
	if err := d.QueryRow(`SELECT local_key FROM media_works WHERE id = 'w_ep100'`).Scan(&ep100Key); err != nil || ep100Key != "series:onepiece:S01E100" {
		t.Fatalf("expected ep100 local_key repaired to series:onepiece:S01E100, got %q err=%v", ep100Key, err)
	}
	if err := d.QueryRow(`SELECT local_key FROM media_works WHERE id = 'w_ep105'`).Scan(&ep105Key); err != nil || ep105Key != "custom:onepiece:S01E105" {
		t.Fatalf("expected valid 3-digit ep105 local_key preserved, got %q err=%v", ep105Key, err)
	}
	if err := d.QueryRow(`SELECT local_key FROM media_works WHERE id = 'w_orphan_ep'`).Scan(&orphanKey); err != nil || orphanKey != "orphan:key" {
		t.Fatalf("expected orphan episode left intact without failing migration, got %q err=%v", orphanKey, err)
	}

	var validPos, orphanCnt int
	if err := d.QueryRow(`SELECT position_ticks FROM user_work_state WHERE user_id = 'u1' AND work_id = 'w_ep100'`).Scan(&validPos); err != nil || validPos != 12345 {
		t.Fatalf("expected valid user_work_state converged with position_ticks=12345, got %d err=%v", validPos, err)
	}
	_ = d.QueryRow(`SELECT COUNT(1) FROM user_work_state WHERE work_id = 'nonexistent_work_id'`).Scan(&orphanCnt)
	if orphanCnt != 0 {
		t.Fatalf("expected 0 user_work_state rows for nonexistent work, got %d", orphanCnt)
	}
}
