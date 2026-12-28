package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// R-M12: DB 提交失败时，已删除的磁盘文件/目录必须可恢复，不能先删盘后失败丢文件。
func TestB1DeleteItemRollsBackDiskWhenDBTxFails(t *testing.T) {
	ctx := context.Background()
	d, svc, tmp := setupDeleteTestService(t)

	root := filepath.Join(tmp, "movies")
	dedDir := filepath.Join(root, "RollbackMovie (2024)")
	if err := os.MkdirAll(dedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dedDir, "RollbackMovie.2024.mkv")
	sub := filepath.Join(dedDir, "RollbackMovie.2024.zh.srt")
	for _, p := range []string{video, sub} {
		if err := os.WriteFile(p, []byte("important-original-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lib, err := svc.CreateLibrary(ctx, "MoviesRB", TypeMovie, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(ctx, lib.ID, false); err != nil {
		t.Fatal(err)
	}
	var itemID string
	if err := d.QueryRow(`SELECT item_id FROM media_sources WHERE file_path = ?`, video).Scan(&itemID); err != nil {
		t.Fatal(err)
	}

	// Inject a deterministic DB failure inside deleteItemsTx.
	if _, err := d.Exec(`CREATE TRIGGER b1_fail_delete_item BEFORE DELETE ON media_items WHEN OLD.id = '` + itemID + `' BEGIN SELECT RAISE(ABORT, 'forced db delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d.Exec(`DROP TRIGGER IF EXISTS b1_fail_delete_item`) }()

	res, err := svc.DeleteItem(ctx, itemID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err == nil {
		t.Fatalf("expected DB error to propagate, got res=%+v", res)
	}

	// Both DB row and every on-disk file/folder must still be intact.
	var cnt int
	if qErr := d.QueryRow(`SELECT COUNT(1) FROM media_items WHERE id = ?`, itemID).Scan(&cnt); qErr != nil || cnt != 1 {
		t.Fatalf("expected media_items row to survive failed tx, cnt=%d err=%v", cnt, qErr)
	}
	for _, p := range []string{video, sub, dedDir} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("R-M12 regression: on-disk path lost after failed DB tx (%s): %v", p, statErr)
		}
	}
	b, readErr := os.ReadFile(video)
	if readErr != nil || string(b) != "important-original-bytes" {
		t.Fatalf("restored video content corrupted: %q err=%v", string(b), readErr)
	}

	// Drop the failing trigger: subsequent normal delete must succeed and clean disk files.
	if _, err := d.Exec(`DROP TRIGGER b1_fail_delete_item`); err != nil {
		t.Fatal(err)
	}
	res2, err := svc.DeleteItem(ctx, itemID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("expected subsequent delete to succeed after DB recovered, got %v", err)
	}
	if len(res2.DeletedFolders) != 1 || res2.DeletedFolders[0] != dedDir {
		t.Fatalf("expected dedicated folder recorded as deleted, got %+v", res2)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(dedDir); os.IsNotExist(statErr) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, statErr := os.Stat(dedDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected dedicatedDir removed after committed delete, statErr=%v", statErr)
	}
	// Library root must never be removed.
	if _, statErr := os.Stat(root); statErr != nil {
		t.Fatalf("library root was removed: %v", statErr)
	}
}

// Crash-recovery sweep restores staged files listed in an uncommitted manifest.
func TestB1DeleteQuarantineSweepRestoresCrashedBatch(t *testing.T) {
	root := t.TempDir()
	origDir := filepath.Join(root, "MovieX")
	if err := os.MkdirAll(origDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origFile := filepath.Join(origDir, "MovieX.mkv")
	qdir := filepath.Join(root, deleteQuarantineDirName, "crashed-batch")
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedFile := filepath.Join(qdir, "item_000000")
	if err := os.WriteFile(stagedFile, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate crash BEFORE DB commit: manifest uncommitted, old mtime (>5min).
	m := deleteQuarantineManifest{
		CreatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano),
		LibraryID: "lib1",
		Committed: false,
		Moves:     []quarantinedMove{{Orig: origFile, Staged: stagedFile}},
	}
	if err := writeJSONAtomic(filepath.Join(qdir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(qdir, old, old)

	sweepDeleteQuarantine([]string{root})

	b, err := os.ReadFile(origFile)
	if err != nil || string(b) != "precious" {
		t.Fatalf("expected crashed batch file restored, content=%q err=%v", string(b), err)
	}
	if _, err := os.Stat(qdir); !os.IsNotExist(err) {
		t.Fatalf("expected quarantine batch dir removed after sweep, err=%v", err)
	}
}

func TestRollbackAndSweepPreserveManifestAndUnrestoredFiles(t *testing.T) {
	root := t.TempDir()
	origDir := filepath.Join(root, "MovieKeep")
	if err := os.MkdirAll(origDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origFile := filepath.Join(origDir, "MovieKeep.mkv")
	if err := os.WriteFile(origFile, []byte("original-precious-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	batches, err := stageQuarantinedMoves("lib1", map[string][]string{root: {origFile}})
	if err != nil || len(batches) != 1 {
		t.Fatalf("stageQuarantinedMoves failed: batches=%d err=%v", len(batches), err)
	}
	b := batches[0]
	stagedFile := b.moves[0].Staged

	// Reoccupy origFile so rollback cannot restore stagedFile.
	if err := os.WriteFile(origFile, []byte("new-occupier"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rbErr := rollbackBatches(batches); rbErr == nil {
		t.Fatalf("expected rollbackBatches error when target path is reoccupied")
	}
	// manifest.json and stagedFile MUST survive failed rollback.
	if _, err := os.Stat(b.manifest); err != nil {
		t.Fatalf("rollbackBatches deleted manifest.json despite failed restore: %v", err)
	}
	if data, err := os.ReadFile(stagedFile); err != nil || string(data) != "original-precious-data" {
		t.Fatalf("staged file lost after failed rollback: data=%q err=%v", string(data), err)
	}

	// Age batch >5min and run sweep while origFile is still occupied: MUST NOT RemoveAll!
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(b.dir, old, old)
	sweepDeleteQuarantine([]string{root})
	if _, err := os.Stat(b.manifest); err != nil {
		t.Fatalf("sweep deleted manifest.json while unrestored file remained: %v", err)
	}
	if data, err := os.ReadFile(stagedFile); err != nil || string(data) != "original-precious-data" {
		t.Fatalf("sweep destroyed unrestored file via RemoveAll: data=%q err=%v", string(data), err)
	}

	// Remove occupier and sweep again -> stagedFile restores cleanly and batch dir is removed.
	if err := os.Remove(origFile); err != nil {
		t.Fatal(err)
	}
	sweepDeleteQuarantine([]string{root})
	if data, err := os.ReadFile(origFile); err != nil || string(data) != "original-precious-data" {
		t.Fatalf("expected staged file restored once occupier removed: data=%q err=%v", string(data), err)
	}
	if _, err := os.Stat(b.dir); !os.IsNotExist(err) {
		t.Fatalf("expected emptied batch dir removed after full restore, stat err=%v", err)
	}
}

func TestSweepCommittedNoGhostResurrectionAndMissingManifestSafe(t *testing.T) {
	root := t.TempDir()
	origFile := filepath.Join(root, "DeletedMovie.mkv")

	// Case 1: Committed=true batch left behind by crash before async purge -> sweep purges without resurrecting origFile.
	committedDir := filepath.Join(root, deleteQuarantineDirName, "committed-batch")
	if err := os.MkdirAll(committedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	committedStaged := filepath.Join(committedDir, "item_000000")
	if err := os.WriteFile(committedStaged, []byte("should-stay-deleted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(committedDir, "manifest.json"), deleteQuarantineManifest{
		CreatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano),
		LibraryID: "lib1",
		Committed: true,
		Moves:     []quarantinedMove{{Orig: origFile, Staged: committedStaged}},
	}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(committedDir, old, old)

	// Case 2: Batch without manifest.json that still holds a data file -> MUST NOT RemoveAll!
	orphanDir := filepath.Join(root, deleteQuarantineDirName, "orphan-no-manifest")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orphanFile := filepath.Join(orphanDir, "item_000000")
	if err := os.WriteFile(orphanFile, []byte("do-not-destroy"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(orphanDir, old, old)

	sweepDeleteQuarantine([]string{root})

	if _, err := os.Stat(origFile); !os.IsNotExist(err) {
		t.Fatalf("committed batch resurrected deleted file: err=%v", err)
	}
	if _, err := os.Stat(committedDir); !os.IsNotExist(err) {
		t.Fatalf("expected committed batch dir purged, err=%v", err)
	}
	if data, err := os.ReadFile(orphanFile); err != nil || string(data) != "do-not-destroy" {
		t.Fatalf("sweep destroyed unrestored file in manifest-less batch: data=%q err=%v", string(data), err)
	}
}

func TestServiceSweepDeleteQuarantineStartupRecoversImmediately(t *testing.T) {
	ctx := context.Background()
	_, svc, tmp := setupDeleteTestService(t)
	root := filepath.Join(tmp, "movies_startup")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateLibrary(ctx, "StartupSweepLib", TypeMovie, []string{root}); err != nil {
		t.Fatal(err)
	}

	origFile := filepath.Join(root, "RecentCrash.mkv")
	qdir := filepath.Join(root, deleteQuarantineDirName, "recent-batch")
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedFile := filepath.Join(qdir, "item_000000")
	if err := os.WriteFile(stagedFile, []byte("recovered-on-startup"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Note: fresh mtime (<5min) — startup sweep must still recover it immediately.
	if err := writeJSONAtomic(filepath.Join(qdir, "manifest.json"), deleteQuarantineManifest{
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		LibraryID: "lib1",
		Committed: false,
		Moves:     []quarantinedMove{{Orig: origFile, Staged: stagedFile}},
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.SweepDeleteQuarantine(ctx); err != nil {
		t.Fatalf("SweepDeleteQuarantine failed: %v", err)
	}
	if data, err := os.ReadFile(origFile); err != nil || string(data) != "recovered-on-startup" {
		t.Fatalf("expected startup sweep to recover recent uncommitted batch: data=%q err=%v", string(data), err)
	}
	if _, err := os.Stat(qdir); !os.IsNotExist(err) {
		t.Fatalf("expected emptied quarantine dir removed after startup sweep, err=%v", err)
	}

	// Constructing another service after startup must not roll back a live deletion.
	batches, err := stageQuarantinedMoves("lib1", map[string][]string{root: {origFile}})
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackBatches(batches)
	NewService(svc.db, svc.cfg, svc.events)
	if _, err := os.Stat(origFile); !os.IsNotExist(err) {
		t.Fatalf("service construction interfered with an in-flight deletion: %v", err)
	}
	if data, err := os.ReadFile(batches[0].moves[0].Staged); err != nil || string(data) != "recovered-on-startup" {
		t.Fatalf("staged file lost after service construction: data=%q err=%v", data, err)
	}
}

func TestValidateDedicatedFolderFailClosedOnDBError(t *testing.T) {
	ctx := context.Background()
	d, svc, tmp := setupDeleteTestService(t)

	root := filepath.Join(tmp, "movies_fc")
	dedDir := filepath.Join(root, "SoloMovie (2025)")
	if err := os.MkdirAll(dedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Simulate DB query error via canceled context -> must fail-closed (non-empty skip reason).
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	reason := svc.validateDedicatedFolder(canceledCtx, dedDir, root, []string{root}, map[string]bool{"item1": true})
	if reason == "" {
		t.Fatalf("validateDedicatedFolder failed open on canceled DB query")
	}

	// Also verify closed DB fails closed.
	_ = d.Close()
	reason2 := svc.validateDedicatedFolder(ctx, dedDir, root, []string{root}, map[string]bool{"item1": true})
	if reason2 == "" {
		t.Fatalf("validateDedicatedFolder failed open on closed DB")
	}
}
