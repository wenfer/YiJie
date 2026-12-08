package kernel_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"yijie/internal/db"
)

func loadMigrationSpecsUpTo(t *testing.T, maxVer int) []db.MigrationSpec {
	t.Helper()
	dir := filepath.Join("..", "db", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var specs []db.MigrationSpec
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(e.Name(), "_", 2)
		v, err := strconv.Atoi(parts[0])
		if err != nil || v > maxVer {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		specs = append(specs, db.MigrationSpec{Version: v, Name: e.Name(), SQL: string(raw)})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Version < specs[j].Version })
	return specs
}

func TestMigration013PreservesExternalSubtitlesFKAndUpgradesSources(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "upgrade.db")

	preSpecs := loadMigrationSpecsUpTo(t, 12)
	allSpecs := loadMigrationSpecsUpTo(t, 13)
	if len(allSpecs) < 13 {
		t.Fatalf("expected at least 13 migration specs, got %d", len(allSpecs))
	}

	// Open fresh DB at latest version first to verify fresh-install integrity.
	fresh, err := db.Open(filepath.Join(tmp, "fresh.db"))
	if err != nil {
		t.Fatalf("fresh Open failed: %v", err)
	}
	defer fresh.Close()

	ver, err := db.CurrentSchemaVersion(ctx, fresh.DB)
	if err != nil || ver < 13 {
		t.Fatalf("expected schema version >= 13, got %d err=%v", ver, err)
	}
	for _, tbl := range []string{
		"media_works", "media_sources", "quality_profiles",
		"work_intents", "acquisition_tasks", "user_work_state",
		"delivery_traces", "virtual_mounts",
	} {
		var name string
		if err := fresh.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name); err != nil {
			t.Fatalf("expected table %s: %v", tbl, err)
		}
	}
	var seededProfiles int
	if err := fresh.QueryRowContext(ctx, `SELECT COUNT(1) FROM quality_profiles`).Scan(&seededProfiles); err != nil || seededProfiles < 3 {
		t.Fatalf("expected >= 3 seeded quality profiles, got %d err=%v", seededProfiles, err)
	}

	// Simulate an existing v12 database with media_items, media_sources, and external_subtitles,
	// then upgrade to v13 and verify data migration + external_subtitles FK cascade still works.
	d12, err := openEmptyForMigrationTest(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d12.Close()

	if _, err := d12.ApplyMigrations(preSpecs, ""); err != nil {
		t.Fatalf("apply v1..v12: %v", err)
	}

	now := "2026-01-01T00:00:00Z"
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := d12.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib1', 'Movies', 'movie', '["/movies"]', ?, ?)`, now, now)
	mustExec(`INSERT INTO media_items(id, library_id, type, title, created_at, updated_at) VALUES('itm1', 'lib1', 'Movie', 'The Matrix', ?, ?)`, now, now)
	mustExec(`INSERT INTO media_sources(id, item_id, library_id, root_path, file_path, kind, plugin_id, plugin_file_id, missing, created_at, updated_at) VALUES('src_local', 'itm1', 'lib1', '/movies', '/movies/matrix.mkv', 'local', '', '', 0, ?, ?)`, now, now)
	mustExec(`INSERT INTO media_sources(id, item_id, library_id, root_path, file_path, kind, plugin_id, plugin_file_id, missing, created_at, updated_at) VALUES('src_cloud', 'itm1', 'lib1', '/movies', '/movies/matrix.strm', 'virtual_strm', 'pan115', 'pick_123', 0, ?, ?)`, now, now)
	mustExec(`INSERT INTO external_subtitles(id, source_id, item_id, stream_index, file_path, language, title, codec, is_default) VALUES('sub1', 'src_local', 'itm1', 2, '/movies/matrix.zh.srt', 'zh', 'Chinese', 'srt', 1)`)

	// Upgrade v12 -> v13 with backup dir enabled.
	bakDir := filepath.Join(tmp, "backups")
	outcome, err := d12.ApplyMigrations(allSpecs, bakDir)
	if err != nil {
		t.Fatalf("upgrade v12->v13 failed: %v", err)
	}
	if outcome.FromVersion != 12 || outcome.ToVersion != 13 {
		t.Fatalf("unexpected migration outcome: %+v", outcome)
	}

	// Verify PRAGMA foreign_key_check is completely clean.
	fkRows, err := d12.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check failed: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatalf("PRAGMA foreign_key_check reported foreign key violations after migration 013")
	}

	// Verify migrated columns on existing rows.
	var sk, provider, remoteRef, health string
	var priority int
	if err := d12.QueryRowContext(ctx, `SELECT source_kind, provider_id, remote_ref, health_state, priority FROM media_sources WHERE id = 'src_cloud'`).
		Scan(&sk, &provider, &remoteRef, &health, &priority); err != nil {
		t.Fatalf("query migrated src_cloud: %v", err)
	}
	if sk != "virtual" || provider != "pan115" || remoteRef != "pick_123" || health != "healthy" || priority != 100 {
		t.Fatalf("unexpected migrated src_cloud fields: sk=%q provider=%q ref=%q health=%q prio=%d", sk, provider, remoteRef, health, priority)
	}

	// Verify external_subtitles row survived AND deleting src_local still cascades delete to sub1!
	var subCount int
	if err := d12.QueryRowContext(ctx, `SELECT COUNT(1) FROM external_subtitles WHERE id = 'sub1'`).Scan(&subCount); err != nil || subCount != 1 {
		t.Fatalf("expected sub1 preserved after migration, got %d err=%v", subCount, err)
	}
	mustExec(`DELETE FROM media_sources WHERE id = 'src_local'`)
	if err := d12.QueryRowContext(ctx, `SELECT COUNT(1) FROM external_subtitles WHERE id = 'sub1'`).Scan(&subCount); err != nil || subCount != 0 {
		t.Fatalf("expected ON DELETE CASCADE from media_sources to external_subtitles, remaining=%d err=%v", subCount, err)
	}

	if err := d12.IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck after upgrade failed: %v", err)
	}
}
