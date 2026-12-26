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
