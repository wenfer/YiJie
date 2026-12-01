package thumbs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/transcode"
)

func TestGenerateListAndIdempotentResumeFR53(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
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

	mediaDir := filepath.Join(tmp, "media")
	_ = os.MkdirAll(mediaDir, 0o755)
	vidPath := filepath.Join(mediaDir, "Clip.2024.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=24", "-t", "5", "-c:v", "libx264", "-pix_fmt", "yuv420p", vidPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create sample mp4 failed: %v\n%s", err, string(out))
	}

	libSvc := library.NewService(d.DB, cfg, nil)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) != 1 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	tm := transcode.NewManager(d.DB, cfg, nil, nil)
	svc := NewService(d.DB, cfg, tm, nil)

	list1, err := svc.GenerateItemThumbnails(ctx, itemID, "preview", 2)
	if err != nil {
		t.Fatalf("GenerateItemThumbnails failed: %v", err)
	}
	if len(list1) < 2 {
		t.Fatalf("expected >= 2 preview thumbnails for 5s clip @ 2s interval, got %d", len(list1))
	}
	p0, err := svc.GetThumbnailPath(ctx, itemID, "preview", 0)
	if err != nil || p0 == "" {
		t.Fatalf("expected index 0 thumbnail file on disk, got %q err=%v", p0, err)
	}

	// Re-run must be idempotent (same row count, no duplicates).
	list2, err := svc.GenerateItemThumbnails(ctx, itemID, "preview", 2)
	if err != nil || len(list2) != len(list1) {
		t.Fatalf("expected idempotent thumbnail count %d, got %d err=%v", len(list1), len(list2), err)
	}
}
