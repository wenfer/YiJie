package thumbs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

func TestListThumbnailsOmitsHostImagePathInJSON(t *testing.T) {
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
	svc := NewService(d.DB, cfg, nil, events)

	const itemID = "thumbitem00000000000000000001"
	now := "2026-12-28T00:00:00Z"
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at)
		VALUES('lib-th', 'ThumbsLib', 'movie', '[]', ?, ?)
	`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, created_at, updated_at)
		VALUES(?, 'lib-th', 'Movie', 'Thumb Movie', ?, ?)
	`, itemID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, priority, created_at, updated_at)
		VALUES('src-th', ?, 'lib-th', '/data/movie.mkv', 'local', 100, ?, ?)
	`, itemID, now, now); err != nil {
		t.Fatal(err)
	}

	thumbDir := filepath.Join(cfg.ThumbnailsDir(), itemID)
	if err := os.MkdirAll(thumbDir, 0o750); err != nil {
		t.Fatal(err)
	}
	hostPath := filepath.Join(thumbDir, "preview_10_0000.jpg")
	if err := os.WriteFile(hostPath, []byte("fake-jpg"), 0o640); err != nil {
		t.Fatal(err)
	}

	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_thumbnails(id, item_id, source_id, kind, interval_sec, index_num, timestamp_ms, image_path, width, height, created_at)
		VALUES('th-1', ?, 'src-th', 'preview', 10, 0, 5000, ?, 320, 180, ?)
	`, itemID, hostPath, now); err != nil {
		t.Fatal(err)
	}

	list, err := svc.ListThumbnails(ctx, itemID, "")
	if err != nil {
		t.Fatalf("ListThumbnails: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 thumbnail, got %d", len(list))
	}
	if list[0].ImageURL == "" {
		t.Fatal("expected non-empty image_url")
	}

	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "image_path") || strings.Contains(string(raw), hostPath) {
		t.Fatalf("thumbnail JSON must never expose host image_path: %s", string(raw))
	}

	// Internal lookup via GetThumbnailPath must still resolve the on-disk file.
	gotPath, err := svc.GetThumbnailPath(ctx, itemID, "preview", 0)
	if err != nil || gotPath != hostPath {
		t.Fatalf("GetThumbnailPath = (%q, %v), want %q", gotPath, err, hostPath)
	}
}
