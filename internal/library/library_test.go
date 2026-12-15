package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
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

func TestSequentialScanRateNFR04(t *testing.T) {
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
	mediaRoot := filepath.Join(tmp, "ssd1k")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	const count = 1000
	for i := 1; i <= count; i++ {
		p := filepath.Join(mediaRoot, fmt.Sprintf("Movie%04d (2024).strm", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("http://127.0.0.1:9/m/%d.mp4\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lib, err := svc.CreateLibrary(ctx, "SSD1k", TypeMovie, []string{mediaRoot})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	sum, err := svc.ScanLibrary(ctx, lib.ID, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Added != count {
		t.Fatalf("expected %d added, got %+v", count, sum)
	}
	rate := float64(count) / elapsed.Seconds()
	t.Logf("NFR-04 Sequential Scan (%d files): elapsed=%s rate=%.1f files/s", count, elapsed, rate)
	if rate < 200 {
		t.Fatalf("NFR-04 scan rate %.1f files/s < 200 files/s", rate)
	}

	sumInc, err := svc.ScanLibrary(ctx, lib.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if sumInc.Skipped != count || sumInc.Added != 0 {
		t.Fatalf("expected %d skipped on incremental scan, got %+v", count, sumInc)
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
