package library

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 24, G: 118, B: 210, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLibraryCoverLifecycle(t *testing.T) {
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

	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(d.DB, cfg, nil)
	lib, err := svc.CreateLibrary(ctx, "电影库", TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	// Reject non-image payloads.
	if _, err := svc.SaveLibraryCover(ctx, lib.ID, []byte("not-an-image")); err == nil {
		t.Fatalf("expected invalid image payload rejected")
	}

	// Save valid PNG cover.
	pngData := makeTestPNG(t, 64, 36)
	tag, err := svc.SaveLibraryCover(ctx, lib.ID, pngData)
	if err != nil {
		t.Fatalf("SaveLibraryCover failed: %v", err)
	}
	if tag == "" {
		t.Fatalf("expected non-empty cover tag")
	}

	got, err := svc.GetLibrary(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasCover || got.CoverPath == "" || got.CoverTag == "" {
		t.Fatalf("expected library cover metadata populated, got %+v", got)
	}
	if _, err := os.Stat(got.CoverPath); err != nil {
		t.Fatalf("expected cover file written at %s: %v", got.CoverPath, err)
	}
	list, err := svc.ListLibraries(ctx)
	if err != nil || len(list) != 1 || !list[0].HasCover {
		t.Fatalf("expected ListLibraries to report has_cover=true, got %+v err=%v", list, err)
	}

	coverPath := got.CoverPath

	// Replace with minimal JPEG payload -> old .png should be cleaned up.
	jpgData := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9}
	if _, err := svc.SaveLibraryCover(ctx, lib.ID, jpgData); err != nil {
		t.Fatalf("SaveLibraryCover jpg replace failed: %v", err)
	}
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Fatalf("expected previous png cover %s removed after replacing with jpg", coverPath)
	}
	got2, err := svc.GetLibrary(ctx, lib.ID)
	if err != nil || filepath.Ext(got2.CoverPath) != ".jpg" {
		t.Fatalf("expected updated .jpg cover path, got %+v err=%v", got2, err)
	}

	// ClearLibraryCover removes file and resets metadata.
	if err := svc.ClearLibraryCover(ctx, lib.ID); err != nil {
		t.Fatalf("ClearLibraryCover failed: %v", err)
	}
	if _, err := os.Stat(got2.CoverPath); !os.IsNotExist(err) {
		t.Fatalf("expected cleared cover %s deleted from disk", got2.CoverPath)
	}
	cleared, err := svc.GetLibrary(ctx, lib.ID)
	if err != nil || cleared.HasCover || cleared.CoverPath != "" || cleared.CoverTag != "" {
		t.Fatalf("expected cleared cover metadata, got %+v err=%v", cleared, err)
	}

	// Re-upload and confirm DeleteLibrary deletes managed cover file.
	if _, err := svc.SaveLibraryCover(ctx, lib.ID, pngData); err != nil {
		t.Fatal(err)
	}
	reloaded, err := svc.GetLibrary(ctx, lib.ID)
	if err != nil || reloaded.CoverPath == "" {
		t.Fatalf("expected cover path before delete, got %+v err=%v", reloaded, err)
	}
	if err := svc.DeleteLibrary(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(reloaded.CoverPath); !os.IsNotExist(err) {
		t.Fatalf("expected managed cover %s deleted on DeleteLibrary", reloaded.CoverPath)
	}
}
