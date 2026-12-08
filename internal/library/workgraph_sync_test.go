//go:build linux

package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
)

func TestScanLocalMergesWithVirtualWorkAndEmitsSourceMounted(t *testing.T) {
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

	// Pre-mount a virtual cloud source for Dune (TMDB 438631).
	cloudWork, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "438631"},
		Title:         "Dune",
		Year:          2021,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     cloudWork.ID,
		ProviderID: "example-v2",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "cloud/dune.mkv",
		FilePath:   "virtual://example-v2/cloud/dune.mkv",
		Priority:   100,
	}); err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	if err := os.WriteFile(filepath.Join(mediaDir, "Dune (2021) {tmdb-438631}.mkv"), []byte("local-video"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(d.DB, cfg, nil)
	svc.SetWorkGraph(wg)
	svc.SetEventBus(bus)

	lib, err := svc.CreateLibrary(ctx, "电影库", TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub := bus.Subscribe(kernel.TopicSourceMounted, 16)
	defer unsub()

	sum, err := svc.ScanLibrary(ctx, lib.ID, true)
	if err != nil || sum.Added != 1 {
		t.Fatalf("ScanLibrary failed: sum=%+v err=%v", sum, err)
	}

	// Verify local source merged into the SAME canonical Work (cloudWork.ID) alongside the virtual source!
	sources, err := wg.ListSources(ctx, cloudWork.ID, false)
	if err != nil || len(sources) != 2 {
		t.Fatalf("expected 2 merged sources (local + virtual) under work %s, got %+v err=%v", cloudWork.ID, sources, err)
	}

	var gotMounted bool
	select {
	case ev := <-ch:
		if p, ok := ev.Payload.(kernel.SourceMountedEvent); ok && p.WorkID == cloudWork.ID && p.SourceKind == kernel.SourceKindLocal {
			gotMounted = true
		}
	case <-time.After(2 * time.Second):
	}
	if !gotMounted {
		t.Fatalf("expected TopicSourceMounted emitted for local work %s", cloudWork.ID)
	}
}
