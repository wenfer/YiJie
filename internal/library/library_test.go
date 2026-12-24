package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/telemetry"
)

func TestScanIncrementalMissingRecoveryAndSubtitles(t *testing.T) {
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
	svc := NewService(d.DB, cfg, events)

	mediaRoot1 := filepath.Join(tmp, "movies1")
	mediaRoot2 := filepath.Join(tmp, "tv2")
	_ = os.MkdirAll(filepath.Join(mediaRoot2, "DemoShow", "Season 01"), 0o755)
	_ = os.MkdirAll(mediaRoot1, 0o755)

	moviePath := filepath.Join(mediaRoot1, "Inception.2010.mkv")
	_ = os.WriteFile(moviePath, []byte("fake-mkv-data"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaRoot1, "Inception.2010.zh.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\n你好\n"), 0o644)

	strmPath := filepath.Join(mediaRoot2, "DemoShow", "Season 01", "DemoShow.S01E01.mp4.strm")
	_ = os.WriteFile(strmPath, []byte("https://cdn.example.com/video.mp4\n"), 0o644)

	libMovie, err := svc.CreateLibrary(ctx, "电影", TypeMovie, []string{mediaRoot1})
	if err != nil {
		t.Fatal(err)
	}
	libTV, err := svc.CreateLibrary(ctx, "剧集", TypeSeries, []string{mediaRoot2})
	if err != nil {
		t.Fatal(err)
	}

	sum1, err := svc.ScanLibrary(ctx, libMovie.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum1.Added != 1 {
		t.Fatalf("expected 1 movie added, got %+v", sum1)
	}

	// Second incremental scan skips unchanged file.
	sum2, err := svc.ScanLibrary(ctx, libMovie.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum2.Skipped != 1 || sum2.Added != 0 {
		t.Fatalf("expected 1 skipped, got %+v", sum2)
	}

	// Verify subtitle discovered.
	var subCount int
	if err := d.QueryRow(`SELECT COUNT(1) FROM external_subtitles`).Scan(&subCount); err != nil || subCount != 1 {
		t.Fatalf("expected 1 external subtitle, got %d (err=%v)", subCount, err)
	}

	// Remove movie file -> marked missing (not deleted).
	_ = os.Remove(moviePath)
	sum3, err := svc.ScanLibrary(ctx, libMovie.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum3.Missing != 1 {
		t.Fatalf("expected 1 missing, got %+v", sum3)
	}

	// Restore file -> recovered.
	_ = os.WriteFile(moviePath, []byte("fake-mkv-data"), 0o644)
	sum4, err := svc.ScanLibrary(ctx, libMovie.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum4.Updated != 1 {
		t.Fatalf("expected 1 recovered/updated, got %+v", sum4)
	}

	// Scan TV strm library -> Episode + container != "strm".
	sumTV, err := svc.ScanLibrary(ctx, libTV.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sumTV.Added != 1 {
		t.Fatalf("expected 1 episode added, got %+v", sumTV)
	}
	var container string
	if err := d.QueryRow(`SELECT container FROM media_sources WHERE library_id = ?`, libTV.ID).Scan(&container); err != nil {
		t.Fatal(err)
	}
	if container == "strm" || container == "" {
		t.Fatalf("strm container must not be 'strm', got %q", container)
	}
}

func TestCloudOnlyLibraryAndHybridScanPreservesVirtualSources(t *testing.T) {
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

	svc := NewService(d.DB, cfg, nil)

	// 1. Cloud-only library with empty local paths succeeds and scans cleanly.
	cloudLib, err := svc.CreateLibrary(ctx, "云盘电影", TypeMovie, nil)
	if err != nil {
		t.Fatalf("CreateLibrary with empty paths failed: %v", err)
	}
	if len(cloudLib.Paths) != 0 {
		t.Fatalf("expected 0 local paths, got %v", cloudLib.Paths)
	}
	if _, err := svc.ScanLibrary(ctx, cloudLib.ID, false); err != nil {
		t.Fatalf("ScanLibrary on cloud-only library failed: %v", err)
	}

	// 2. Hybrid library: local ScanLibrary must NOT mark virtual:// sources missing.
	localDir := filepath.Join(tmp, "hybrid")
	_ = os.MkdirAll(localDir, 0o755)
	_ = os.WriteFile(filepath.Join(localDir, "Local.Movie.2024.mkv"), []byte("local-video"), 0o644)

	hybridLib, err := svc.CreateLibrary(ctx, "混合电影", TypeMovie, []string{localDir})
	if err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := d.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, created_at, updated_at)
		VALUES('v-item', ?, 'Movie', 'Cloud Movie', ?, ?)
	`, hybridLib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, provider_id, source_kind, remote_ref, root_path, file_path, kind, health_state, missing, created_at, updated_at)
		VALUES('v-src', 'v-item', ?, 'pan115', 'virtual', 'f-1', '/Movies', 'virtual://pan115/f-1', 'virtual_strm', 'healthy', 0, ?, ?)
	`, hybridLib.ID, now, now); err != nil {
		t.Fatal(err)
	}

	sum, err := svc.ScanLibrary(ctx, hybridLib.ID, false)
	if err != nil {
		t.Fatalf("ScanLibrary on hybrid library failed: %v", err)
	}
	if sum.Added != 1 || sum.Missing != 0 {
		t.Fatalf("unexpected hybrid scan summary: %+v", sum)
	}

	var missing int
	var health string
	if err := d.QueryRowContext(ctx, `SELECT missing, health_state FROM media_sources WHERE id = 'v-src'`).Scan(&missing, &health); err != nil {
		t.Fatal(err)
	}
	if missing != 0 || health != "healthy" {
		t.Fatalf("virtual source was corrupted by local scan: missing=%d health=%q", missing, health)
	}
}

func TestScanLibraryInitialSyncAndOnScanCompletedHook(t *testing.T) {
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

	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)
	svc := NewService(d.DB, cfg, nil)
	svc.SetWorkGraph(wg)
	svc.SetEventBus(bus)

	srcCh, unsubSrc := bus.Subscribe(kernel.TopicSourceMounted, 16)
	defer unsubSrc()
	batchCh, unsubBatch := bus.Subscribe(kernel.TopicBatchSyncFinished, 16)
	defer unsubBatch()

	var hookCalls []*ScanSummary
	svc.SetOnScanCompleted(func(_ string, sum *ScanSummary) {
		hookCalls = append(hookCalls, sum)
	})

	dir1 := filepath.Join(tmp, "lib1")
	_ = os.MkdirAll(dir1, 0o755)
	_ = os.WriteFile(filepath.Join(dir1, "Dune.2021.mkv"), []byte("v1"), 0o644)

	lib1, err := svc.CreateLibrary(ctx, "电影首扫", TypeMovie, []string{dir1})
	if err != nil {
		t.Fatal(err)
	}

	// 1. First scan of a local library sets InitialSync=true on summary and events.
	sum1, err := svc.ScanLibrary(ctx, lib1.ID, false)
	if err != nil {
		t.Fatalf("first scan failed: %v", err)
	}
	if !sum1.InitialSync || sum1.Added != 1 || len(hookCalls) != 1 {
		t.Fatalf("expected InitialSync=true, Added=1, hookCalls=1; got sum=%+v hooks=%d", sum1, len(hookCalls))
	}
	select {
	case evt := <-srcCh:
		if sm := evt.Payload.(kernel.SourceMountedEvent); !sm.InitialSync {
			t.Fatalf("expected SourceMountedEvent.InitialSync=true on first scan")
		}
	default:
		t.Fatalf("expected TopicSourceMounted event on first scan")
	}
	select {
	case evt := <-batchCh:
		if bf := evt.Payload.(kernel.BatchSyncFinishedEvent); !bf.InitialSync {
			t.Fatalf("expected BatchSyncFinishedEvent.InitialSync=true on first scan")
		}
	default:
		t.Fatalf("expected TopicBatchSyncFinished event on first scan")
	}

	// 2. Second scan sets InitialSync=false.
	_ = os.WriteFile(filepath.Join(dir1, "Arrival.2016.mkv"), []byte("v2"), 0o644)
	sum2, err := svc.ScanLibrary(ctx, lib1.ID, false)
	if err != nil {
		t.Fatalf("second scan failed: %v", err)
	}
	if sum2.InitialSync || sum2.Added != 1 || len(hookCalls) != 2 {
		t.Fatalf("expected InitialSync=false, Added=1, hookCalls=2; got sum=%+v hooks=%d", sum2, len(hookCalls))
	}
	select {
	case evt := <-srcCh:
		if sm := evt.Payload.(kernel.SourceMountedEvent); sm.InitialSync {
			t.Fatalf("expected SourceMountedEvent.InitialSync=false on subsequent scan")
		}
	default:
		t.Fatalf("expected TopicSourceMounted event on second scan")
	}
	select {
	case evt := <-batchCh:
		if bf := evt.Payload.(kernel.BatchSyncFinishedEvent); bf.InitialSync {
			t.Fatalf("expected BatchSyncFinishedEvent.InitialSync=false on subsequent scan")
		}
	default:
		t.Fatalf("expected TopicBatchSyncFinished event on second scan")
	}

	// 3. Organize trigger never sets InitialSync=true even on a brand new library.
	dir2 := filepath.Join(tmp, "lib2")
	_ = os.MkdirAll(dir2, 0o755)
	_ = os.WriteFile(filepath.Join(dir2, "Heat.1995.mkv"), []byte("v3"), 0o644)
	lib2, err := svc.CreateLibrary(ctx, "整理目标库", TypeMovie, []string{dir2})
	if err != nil {
		t.Fatal(err)
	}
	sumOrg, err := svc.ScanLibraryWithOptions(ctx, lib2.ID, ScanOptions{Trigger: "organize"})
	if err != nil {
		t.Fatalf("organize scan failed: %v", err)
	}
	if sumOrg.InitialSync {
		t.Fatalf("expected Trigger=organize not to set InitialSync=true")
	}
}
