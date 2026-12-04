package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

func setupDeleteTestService(t *testing.T) (*db.DB, *Service, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	events := telemetry.NewEventStore(d.DB, nil)
	return d, NewService(d.DB, cfg, events), tmp
}

func TestDeleteItemMovieFolderAndSharedProtection(t *testing.T) {
	ctx := context.Background()
	d, svc, tmp := setupDeleteTestService(t)

	root := filepath.Join(tmp, "movies")
	dedicatedDir := filepath.Join(root, "Inception (2010)")
	sharedDir := filepath.Join(root, "SharedDir")
	if err := os.MkdirAll(dedicatedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Dedicated movie directory with sidecar NFO, subtitle, and poster.
	dedVideo := filepath.Join(dedicatedDir, "Inception.2010.mkv")
	dedSub := filepath.Join(dedicatedDir, "Inception.2010.zh.srt")
	dedNFO := filepath.Join(dedicatedDir, "Inception.2010.nfo")
	dedPoster := filepath.Join(dedicatedDir, "poster.jpg")
	for _, p := range []string{dedVideo, dedSub, dedNFO, dedPoster} {
		if err := os.WriteFile(p, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 2. Shared directory containing two distinct movies.
	sharedA := filepath.Join(sharedDir, "MovieA.2022.mkv")
	sharedASub := filepath.Join(sharedDir, "MovieA.2022.en.srt")
	sharedB := filepath.Join(sharedDir, "MovieB.2023.mkv")
	for _, p := range []string{sharedA, sharedASub, sharedB} {
		if err := os.WriteFile(p, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 3. File sitting directly inside the library root.
	rootMovie := filepath.Join(root, "RootMovie.2024.mkv")
	if err := os.WriteFile(rootMovie, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}

	lib, err := svc.CreateLibrary(ctx, "Movies", TypeMovie, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := svc.ScanLibrary(ctx, lib.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Added != 4 {
		t.Fatalf("expected 4 movies scanned, got %+v", sum)
	}

	lookupByPath := func(p string) string {
		t.Helper()
		var id string
		if err := d.QueryRow(`SELECT item_id FROM media_sources WHERE file_path = ?`, p).Scan(&id); err != nil {
			t.Fatalf("lookup %s failed: %v", p, err)
		}
		return id
	}

	dedID := lookupByPath(dedVideo)
	sharedAID := lookupByPath(sharedA)
	sharedBID := lookupByPath(sharedB)
	rootMovieID := lookupByPath(rootMovie)

	// Delete dedicated movie + containing folder.
	res, err := svc.DeleteItem(ctx, dedID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("delete dedicated item failed: %v", err)
	}
	if len(res.DeletedFolders) != 1 || res.DeletedFolders[0] != dedicatedDir {
		t.Fatalf("expected dedicated folder %q deleted, got %+v", dedicatedDir, res)
	}
	if _, err := os.Stat(dedicatedDir); !os.IsNotExist(err) {
		t.Fatalf("expected dedicatedDir to be removed, stat err=%v", err)
	}

	// Delete one movie in sharedDir -> only its own file + subtitle deleted; sharedDir + MovieB must remain.
	resShared, err := svc.DeleteItem(ctx, sharedAID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("delete shared item failed: %v", err)
	}
	if len(resShared.DeletedFolders) != 0 {
		t.Fatalf("shared folder must not be deleted: %+v", resShared)
	}
	if len(resShared.SkippedReasons) == 0 {
		t.Fatalf("expected skipped reason for shared folder, got none")
	}
	if _, err := os.Stat(sharedA); !os.IsNotExist(err) {
		t.Fatalf("expected sharedA deleted, err=%v", err)
	}
	if _, err := os.Stat(sharedASub); !os.IsNotExist(err) {
		t.Fatalf("expected sharedA subtitle deleted, err=%v", err)
	}
	if _, err := os.Stat(sharedB); err != nil {
		t.Fatalf("expected sharedB intact, err=%v", err)
	}

	// Delete root movie -> file removed, library root preserved.
	resRoot, err := svc.DeleteItem(ctx, rootMovieID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("delete root movie failed: %v", err)
	}
	if len(resRoot.DeletedFolders) != 0 {
		t.Fatalf("library root must never be deleted: %+v", resRoot)
	}
	if _, err := os.Stat(rootMovie); !os.IsNotExist(err) {
		t.Fatalf("expected rootMovie removed, err=%v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("expected library root intact, err=%v", err)
	}

	// SharedB must still exist in DB.
	var cnt int
	if err := d.QueryRow(`SELECT COUNT(1) FROM media_items WHERE id = ?`, sharedBID).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected sharedB still in DB, cnt=%d err=%v", cnt, err)
	}
}

func TestDeleteItemSeriesSeasonEpisodeAndSymlinkSafety(t *testing.T) {
	ctx := context.Background()
	d, svc, tmp := setupDeleteTestService(t)

	tvRoot := filepath.Join(tmp, "tv")
	seasonDir := filepath.Join(tvRoot, "DemoShow", "Season 01")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1 := filepath.Join(seasonDir, "DemoShow.S01E01.mkv")
	ep2 := filepath.Join(seasonDir, "DemoShow.S01E02.mkv")
	for _, p := range []string{ep1, ep2} {
		if err := os.WriteFile(p, []byte("episode"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	lib, err := svc.CreateLibrary(ctx, "TV", TypeSeries, []string{tvRoot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(ctx, lib.ID, false); err != nil {
		t.Fatal(err)
	}

	var ep1ID, ep2ID, seriesID string
	_ = d.QueryRow(`SELECT item_id FROM media_sources WHERE file_path = ?`, ep1).Scan(&ep1ID)
	_ = d.QueryRow(`SELECT item_id FROM media_sources WHERE file_path = ?`, ep2).Scan(&ep2ID)
	_ = d.QueryRow(`SELECT id FROM media_items WHERE type = 'Series' AND library_id = ?`, lib.ID).Scan(&seriesID)
	if ep1ID == "" || ep2ID == "" || seriesID == "" {
		t.Fatalf("missing scanned TV rows: ep1=%q ep2=%q series=%q", ep1ID, ep2ID, seriesID)
	}

	// Delete ep1 -> seasonDir still contains ep2 so seasonDir stays.
	res1, err := svc.DeleteItem(ctx, ep1ID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("delete ep1 failed: %v", err)
	}
	if len(res1.DeletedFolders) != 0 {
		t.Fatalf("expected season folder preserved while ep2 exists, got %+v", res1)
	}
	if _, err := os.Stat(ep2); err != nil {
		t.Fatalf("expected ep2 intact: %v", err)
	}

	// Delete ep2 -> seasonDir is now dedicated to ep2; folder removed and empty Season/Series DB cleaned up.
	res2, err := svc.DeleteItem(ctx, ep2ID, DeleteOptions{DeleteFiles: true, DeleteFolder: true})
	if err != nil {
		t.Fatalf("delete ep2 failed: %v", err)
	}
	if len(res2.DeletedFolders) == 0 {
		t.Fatalf("expected season folder removed on last episode, got %+v", res2)
	}
	if _, err := os.Stat(seasonDir); !os.IsNotExist(err) {
		t.Fatalf("expected seasonDir removed, err=%v", err)
	}
	var remainingItems int
	_ = d.QueryRow(`SELECT COUNT(1) FROM media_items WHERE library_id = ?`, lib.ID).Scan(&remainingItems)
	if remainingItems != 0 {
		t.Fatalf("expected empty Season and Series rows cleaned up, got %d items", remainingItems)
	}

	// Symlink escape guard: target outside library root must not be removed.
	outsideDir := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(outsideDir, 0o755)
	outsideFile := filepath.Join(outsideDir, "secret.mkv")
	_ = os.WriteFile(outsideFile, []byte("keep-me"), 0o644)

	symlinkDir := filepath.Join(tvRoot, "EscapeLink")
	if err := os.Symlink(outsideDir, symlinkDir); err == nil {
		// Insert a synthetic item referencing symlinkDir/secret.mkv.
		linkFile := filepath.Join(symlinkDir, "secret.mkv")
		if _, err := d.Exec(`INSERT INTO media_items (id, library_id, type, title, created_at, updated_at) VALUES ('esc-item', ?, 'Movie', 'Escape', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, lib.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO media_sources (id, item_id, library_id, root_path, file_path, kind, created_at, updated_at) VALUES ('esc-src', 'esc-item', ?, ?, ?, 'local', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, lib.ID, tvRoot, linkFile); err != nil {
			t.Fatal(err)
		}

		resEsc, err := svc.DeleteItem(ctx, "esc-item", DeleteOptions{DeleteFiles: true, DeleteFolder: true})
		if err != nil {
			t.Fatalf("delete symlink item failed: %v", err)
		}
		if _, err := os.Stat(outsideFile); err != nil {
			t.Fatalf("symlink escape deleted outside file! err=%v", err)
		}
		joined := strings.Join(resEsc.SkippedReasons, ";")
		if joined == "" {
			t.Fatalf("expected skipped reason for symlink escape, got %+v", resEsc)
		}
	}
}
