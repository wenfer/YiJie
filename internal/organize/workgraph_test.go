//go:build linux

package organize

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestOrganizeCompletedSyncsWorkGraphAndPreservesRollback(t *testing.T) {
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
	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	libSvc.SetWorkGraph(wg)
	libSvc.SetEventBus(bus)

	orgSvc := NewService(d.DB, cfg, libSvc, events)
	orgSvc.SetWorkGraph(wg)
	orgSvc.SetEventBus(bus)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	orgSvc.WithClock(func() time.Time { return now })

	watchDir := filepath.Join(tmp, "downloads")
	movieDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(watchDir, 0o755)
	_ = os.MkdirAll(movieDir, 0o755)

	movieLib, err := libSvc.CreateLibrary(ctx, "电影库", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}
	_, err = orgSvc.CreateWatchDir(ctx, WatchDir{
		Name:            "下载监控",
		SourcePath:      watchDir,
		TargetLibraryID: movieLib.ID,
		TargetRootPath:  movieDir,
		Mode:            ModeHardlink,
		MinSizeMB:       1,
		StableSeconds:   5,
	})
	if err != nil {
		t.Fatal(err)
	}

	payload := make([]byte, 1200*1024)
	if err := os.WriteFile(filepath.Join(watchDir, "Dune.2021.1080p.mkv"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	_, _ = orgSvc.PollOnce(ctx)
	now = now.Add(10 * time.Second)
	if n, err := orgSvc.PollOnce(ctx); err != nil || n != 1 {
		t.Fatalf("expected 1 organized pending task, got n=%d err=%v", n, err)
	}
	tasks, _ := orgSvc.ListTasks(ctx, "pending", 10)
	if len(tasks) != 1 {
		t.Fatalf("expected 1 pending task, got %d", len(tasks))
	}

	ch, unsub := bus.Subscribe(kernel.TopicSourceMounted, 16)
	defer unsub()

	res, err := orgSvc.ExecuteTask(ctx, tasks[0].ID)
	if err != nil || res.Status != "completed" {
		t.Fatalf("ExecuteTask failed: %+v err=%v", res, err)
	}

	var gotEvent bool
	select {
	case ev := <-ch:
		if sm, ok := ev.Payload.(kernel.SourceMountedEvent); ok && sm.SourceKind == kernel.SourceKindLocal && sm.WorkID != "" {
			gotEvent = true
		}
	case <-time.After(2 * time.Second):
	}
	if !gotEvent {
		t.Fatalf("expected TopicSourceMounted after organize ExecuteTask")
	}

	// Atomic rollback still works cleanly and removes the target hardlink while keeping source intact.
	rb, err := orgSvc.RollbackTask(ctx, res.ID)
	if err != nil || rb.Status != "rolled_back" {
		t.Fatalf("RollbackTask failed: %+v err=%v", rb, err)
	}
	if _, err := os.Stat(res.TargetPath); !os.IsNotExist(err) {
		t.Fatalf("expected hardlink target removed after rollback")
	}
}
