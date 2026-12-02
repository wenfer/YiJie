package organize

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestWatchOrganizeHardlinkMoveCopyAndRollback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	orgSvc := NewService(d.DB, cfg, libSvc, events)

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	orgSvc.WithClock(func() time.Time { return now })

	watchDirPath := filepath.Join(tmp, "watch")
	libDirPath := filepath.Join(tmp, "library")
	_ = os.MkdirAll(watchDirPath, 0o755)
	_ = os.MkdirAll(libDirPath, 0o755)

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{libDirPath})
	if err != nil {
		t.Fatal(err)
	}

	wd, err := orgSvc.CreateWatchDir(ctx, WatchDir{
		Name:            "下载监控",
		SourcePath:      watchDirPath,
		TargetLibraryID: lib.ID,
		TargetRootPath:  libDirPath,
		Mode:            ModeHardlink,
		MinSizeMB:       1, // 1MB for fast test
		StableSeconds:   30,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Write a 1.5MB media file -> first poll records stability baseline (0 tasks created).
	srcFile := filepath.Join(watchDirPath, "Inception.2010.1080p.mkv")
	data := make([]byte, 1500*1024)
	copy(data, "TEST_MOVIE_CONTENT")
	if err := os.WriteFile(srcFile, data, 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := orgSvc.PollOnce(ctx)
	if err != nil || n != 0 {
		t.Fatalf("first poll expected 0 tasks (not yet stable), got n=%d err=%v", n, err)
	}

	// Advance 35s without size/mtime change -> 1 task created.
	now = now.Add(35 * time.Second)
	n, err = orgSvc.PollOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("second poll expected 1 task, got n=%d err=%v", n, err)
	}

	// Preview is read-only (FR-05).
	previews, err := orgSvc.PreviewWatchDir(ctx, wd.ID)
	if err != nil || len(previews) != 1 {
		t.Fatalf("expected 1 preview item, got %+v err=%v", previews, err)
	}
	if _, err := os.Stat(previews[0].TargetPath); !os.IsNotExist(err) {
		t.Fatalf("preview must not create target file")
	}

	// Execute hardlink task.
	tasksList, _ := orgSvc.ListTasks(ctx, "", 10)
	resTask, err := orgSvc.ExecuteTask(ctx, tasksList[0].ID)
	if err != nil || resTask.Status != "completed" {
		t.Fatalf("execute task failed: %+v err=%v", resTask, err)
	}
	if _, err := os.Stat(resTask.TargetPath); err != nil {
		t.Fatalf("target file missing: %v", err)
	}

	// Rollback hardlink: removes target, keeps source, idempotent on repeat (FR-06/DEC-01).
	rb, err := orgSvc.RollbackTask(ctx, resTask.ID)
	if err != nil || rb.Status != "rolled_back" {
		t.Fatalf("rollback failed: %+v err=%v", rb, err)
	}
	if _, err := os.Stat(resTask.TargetPath); !os.IsNotExist(err) {
		t.Fatalf("expected target file removed after hardlink rollback")
	}
	if _, err := os.Stat(srcFile); err != nil {
		t.Fatalf("source file must remain after hardlink rollback: %v", err)
	}
	// Repeat rollback is idempotent.
	if rb2, err := orgSvc.RollbackTask(ctx, resTask.ID); err != nil || rb2.Status != "rolled_back" {
		t.Fatalf("repeat rollback should be idempotent, got %+v err=%v", rb2, err)
	}

	// Test low disk space refusal (EX-14).
	orgSvc.WithFreeSpaceFn(func(string) (uint64, error) { return 100 * 1024 * 1024, nil }) // 100MB < 1GB
	now = now.Add(35 * time.Second)
	src2 := filepath.Join(watchDirPath, "Matrix.1999.mkv")
	_ = os.WriteFile(src2, data, 0o644)
	_, _ = orgSvc.PollOnce(ctx)
	now = now.Add(35 * time.Second)
	n, _ = orgSvc.PollOnce(ctx)
	if n != 1 {
		t.Fatalf("expected Matrix task created")
	}
	pending, _ := orgSvc.ListTasks(ctx, "pending", 10)
	if _, err := orgSvc.ExecuteTask(ctx, pending[0].ID); err == nil {
		t.Fatalf("expected disk low failure")
	}
}

func TestSymlinkEscapeBlockedAndInodeRollbackRefusedAndScrapeHook(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	orgSvc := NewService(d.DB, cfg, libSvc, events)
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	orgSvc.WithClock(func() time.Time { return now })

	watchDir := filepath.Join(tmp, "watch")
	libDir := filepath.Join(tmp, "lib")
	outsideDir := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(watchDir, 0o755)
	_ = os.MkdirAll(libDir, 0o755)
	_ = os.MkdirAll(outsideDir, 0o755)

	// V0.1-BLOCK-01: pre-plant symlink inside libDir pointing outside libDir
	escapeSubdir := filepath.Join(libDir, "Avatar (2009)")
	if err := os.Symlink(outsideDir, escapeSubdir); err != nil {
		t.Fatal(err)
	}
	if err := ensureInsideRoot(libDir, filepath.Join(escapeSubdir, "Avatar (2009).mkv")); err == nil {
		t.Fatalf("expected symlink escape rejected by ensureInsideRoot")
	}

	// Test V0.1-BLOCK-02: inode change on target refuses rollback even if size & mtime match!
	lib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{libDir})
	wd, err := orgSvc.CreateWatchDir(ctx, WatchDir{
		Name:            "w",
		SourcePath:      watchDir,
		TargetLibraryID: lib.ID,
		TargetRootPath:  libDir,
		Mode:            ModeCopy,
		MinSizeMB:       1,
		StableSeconds:   10,
	})
	if err != nil {
		t.Fatal(err)
	}

	var scrapedIDs []string
	orgSvc.SetOnNewItems(func(_ context.Context, ids []string) {
		scrapedIDs = append(scrapedIDs, ids...)
	})

	src := filepath.Join(watchDir, "Titanic.1997.mkv")
	payload := make([]byte, 1024*1024)
	copy(payload, "TITANIC")
	_ = os.WriteFile(src, payload, 0o644)
	_, _ = orgSvc.PollOnce(ctx)
	now = now.Add(15 * time.Second)
	n, _ := orgSvc.PollOnce(ctx)
	if n != 1 {
		t.Fatalf("expected 1 task created for %s, got %d", wd.ID, n)
	}
	tasks, _ := orgSvc.ListTasks(ctx, "pending", 10)
	res, err := orgSvc.ExecuteTask(ctx, tasks[0].ID)
	if err != nil || res.Status != "completed" {
		t.Fatalf("execute failed: %v", err)
	}
	if len(scrapedIDs) != 1 {
		t.Fatalf("expected post-organize scrape hook called with 1 item, got %v", scrapedIDs)
	}

	// Replace target file with a new inode having identical content, size, and mtime -> rollback MUST refuse!
	origInfo, _ := os.Stat(res.TargetPath)
	_ = os.Remove(res.TargetPath)
	_ = os.WriteFile(res.TargetPath, payload, 0o644)
	_ = os.Chtimes(res.TargetPath, origInfo.ModTime(), origInfo.ModTime())

	if _, err := orgSvc.RollbackTask(ctx, res.ID); err == nil {
		t.Fatalf("expected rollback refused when target inode changed")
	}

	// DEC-13: ModeCopy NEVER supports rollback even when target is intact.
	src2 := filepath.Join(watchDir, "Interstellar.2014.mkv")
	_ = os.WriteFile(src2, payload, 0o644)
	_, _ = orgSvc.PollOnce(ctx)
	now = now.Add(15 * time.Second)
	_, _ = orgSvc.PollOnce(ctx)
	pending2, _ := orgSvc.ListTasks(ctx, "pending", 10)
	if len(pending2) == 0 {
		t.Fatalf("expected pending copy task")
	}
	resCopy, err := orgSvc.ExecuteTask(ctx, pending2[0].ID)
	if err != nil || Mode(resCopy.ActualMode) != ModeCopy {
		t.Fatalf("expected completed copy task, got %+v err=%v", resCopy, err)
	}
	if _, err := orgSvc.RollbackTask(ctx, resCopy.ID); err == nil {
		t.Fatalf("DEC-13: expected copy rollback rejected even when target is intact")
	}
	if _, err := os.Stat(resCopy.TargetPath); err != nil {
		t.Fatalf("DEC-13: copy target must remain intact after rejected rollback: %v", err)
	}
}

func TestAutoRouteByLibraryConfigWithoutTargetLibrary(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	orgSvc := NewService(d.DB, cfg, libSvc, events)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	orgSvc.WithClock(func() time.Time { return now })

	watchDir := filepath.Join(tmp, "downloads")
	movieDir := filepath.Join(tmp, "media", "movies")
	seriesDir := filepath.Join(tmp, "media", "tv")
	_ = os.MkdirAll(watchDir, 0o755)
	_ = os.MkdirAll(movieDir, 0o755)
	_ = os.MkdirAll(seriesDir, 0o755)

	movieLib, err := libSvc.CreateLibrary(ctx, "电影库", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}
	seriesLib, err := libSvc.CreateLibrary(ctx, "剧集库", library.TypeSeries, []string{seriesDir})
	if err != nil {
		t.Fatal(err)
	}

	// Create watch dir WITHOUT target_library_id or target_root_path.
	wd, err := orgSvc.CreateWatchDir(ctx, WatchDir{
		Name:          "统一下载目录",
		SourcePath:    watchDir,
		Mode:          ModeHardlink,
		MinSizeMB:     1,
		StableSeconds: 10,
	})
	if err != nil {
		t.Fatalf("CreateWatchDir without library failed: %v", err)
	}

	data := make([]byte, 1200*1024)
	_ = os.WriteFile(filepath.Join(watchDir, "Dune.2021.1080p.mkv"), data, 0o644)
	_ = os.WriteFile(filepath.Join(watchDir, "Breaking.Bad.S01E01.mkv"), data, 0o644)

	_, _ = orgSvc.PollOnce(ctx)
	now = now.Add(15 * time.Second)
	n, err := orgSvc.PollOnce(ctx)
	if err != nil || n != 2 {
		t.Fatalf("expected 2 auto-routed tasks, got n=%d err=%v", n, err)
	}

	previews, err := orgSvc.PreviewWatchDir(ctx, wd.ID)
	if err != nil || len(previews) != 2 {
		t.Fatalf("expected 2 previews, got %+v err=%v", previews, err)
	}

	tasks, err := orgSvc.ListTasks(ctx, "pending", 10)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("expected 2 pending tasks, got %+v err=%v", tasks, err)
	}
	for _, tk := range tasks {
		res, eErr := orgSvc.ExecuteTask(ctx, tk.ID)
		if eErr != nil || res.Status != "completed" {
			t.Fatalf("execute auto-routed task failed: %+v err=%v", res, eErr)
		}
		if tk.ParsedType == "Episode" {
			if !filepath.HasPrefix(res.TargetPath, seriesDir) || res.TargetLibraryName != seriesLib.Name {
				t.Fatalf("expected episode routed to %s (%s), got path=%s lib=%s", seriesDir, seriesLib.Name, res.TargetPath, res.TargetLibraryName)
			}
		} else {
			if !filepath.HasPrefix(res.TargetPath, movieDir) || res.TargetLibraryName != movieLib.Name {
				t.Fatalf("expected movie routed to %s (%s), got path=%s lib=%s", movieDir, movieLib.Name, res.TargetPath, res.TargetLibraryName)
			}
		}
	}

	// Verify both libraries received their respective organized items automatically.
	mLibs, _ := libSvc.ListLibraries(ctx)
	counts := map[string]int{}
	for _, l := range mLibs {
		counts[l.ID] = l.ItemCount
	}
	if counts[movieLib.ID] < 1 || counts[seriesLib.ID] < 1 {
		t.Fatalf("expected both libraries scanned and populated, got counts=%+v", counts)
	}
}
