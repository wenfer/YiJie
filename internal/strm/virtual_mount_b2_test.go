package strm

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/sdk/pluginv2"
)

// R-M10: native virtual sync must group episodes under a Series Work and soft-unmount
// remote-deleted sources on a complete, untruncated full crawl (never on abort/risk control).
func TestB2R_M10NativeEpisodeGroupingAndFullDiffSoftUnmount(t *testing.T) {
	ctx := context.Background()
	_, d, bus, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)

	removedCh, unsubRemoved := bus.Subscribe(kernel.TopicSourceRemoved, 8)
	defer unsubRemoved()

	lib, err := libSvc.CreateLibrary(ctx, "剧集", library.TypeSeries, nil)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "native剧集",
		SyncMode:        SyncModeVirtual,
		PluginID:        "pan115",
		RemotePath:      "/shows",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			switch req.Path {
			case "/shows":
				return &pluginv2.ListDirResponse{Entries: []pluginv2.StorageEntry{
					{Name: "ShowA", IsDir: true, RemoteRef: "cid-show-a"},
				}}, nil
			case "/shows/ShowA":
				return &pluginv2.ListDirResponse{Entries: []pluginv2.StorageEntry{
					{Name: "ShowA.S01E01.mkv", IsDir: false, RemoteRef: "fid-a1"},
					{Name: "ShowA.S01E02.mkv", IsDir: false, RemoteRef: "fid-a2"},
				}}, nil
			default:
				return &pluginv2.ListDirResponse{}, nil
			}
		},
	}
	strmSvc.SetStorageBrowser(browser)

	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err != nil {
		t.Fatalf("first full sync: %v", err)
	}

	rows, err := d.DB.Query(`SELECT id, COALESCE(parent_work_id, ''), local_key, season_number, episode_number FROM media_works WHERE kind = 'episode'`)
	if err != nil {
		t.Fatal(err)
	}
	type epRow struct {
		id, parent, localKey string
		season, episode      int
	}
	var eps []epRow
	for rows.Next() {
		var e epRow
		if err := rows.Scan(&e.id, &e.parent, &e.localKey, &e.season, &e.episode); err != nil {
			t.Fatal(err)
		}
		eps = append(eps, e)
	}
	_ = rows.Close()
	if len(eps) != 2 {
		t.Fatalf("expected 2 episode works, got %d", len(eps))
	}
	if eps[0].parent == "" || eps[0].parent != eps[1].parent {
		t.Fatalf("R-M10 reproduced: episodes must share a parent Series work, got parents %q and %q", eps[0].parent, eps[1].parent)
	}
	if eps[0].localKey == eps[1].localKey {
		t.Fatalf("R-M10 reproduced: episode LocalKeys must be distinct, got %q", eps[0].localKey)
	}
	var seriesCount int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_works WHERE kind = 'series'`).Scan(&seriesCount); err != nil || seriesCount != 1 {
		t.Fatalf("expected 1 series work, got %d err=%v", seriesCount, err)
	}

	// Remote deleted fid-a1: a complete full crawl must soft-unmount only that source.
	browser.listFn = func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
		switch req.Path {
		case "/shows":
			return &pluginv2.ListDirResponse{Entries: []pluginv2.StorageEntry{
				{Name: "ShowA", IsDir: true, RemoteRef: "cid-show-a"},
			}}, nil
		case "/shows/ShowA":
			return &pluginv2.ListDirResponse{Entries: []pluginv2.StorageEntry{
				{Name: "ShowA.S01E02.mkv", IsDir: false, RemoteRef: "fid-a2"},
			}}, nil
		default:
			return &pluginv2.ListDirResponse{}, nil
		}
	}
	select {
	case <-removedCh:
	default:
	}
	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err != nil {
		t.Fatalf("second full sync: %v", err)
	}
	var active, total, missingA1 int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND missing = 0`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND remote_ref = 'fid-a1' AND missing = 1`).Scan(&missingA1); err != nil {
		t.Fatal(err)
	}
	if active != 1 || total != 2 || missingA1 != 1 {
		t.Fatalf("R-M10 reproduced: expected soft-unmount of fid-a1 (active=%d total=%d missingA1=%d)", active, total, missingA1)
	}
	select {
	case evt := <-removedCh:
		if ev := evt.Payload.(kernel.SourceRemovedEvent); ev.Hard {
			t.Fatalf("expected soft unmount event, got Hard=true: %+v", ev)
		}
	default:
		t.Fatalf("expected TopicSourceRemoved event for remote-deleted source")
	}

	// Risk-control abort must never trigger diff cleanup.
	browser.listFn = func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
		return nil, errors.New("429 too many requests: 触发风控限制")
	}
	_, _ = strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	var activeAfterAbort int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND missing = 0`).Scan(&activeAfterAbort); err != nil {
		t.Fatal(err)
	}
	if activeAfterAbort != 1 {
		t.Fatalf("risk-control abort must not change sources, got active=%d", activeAfterAbort)
	}
}

func TestNativeSyncGuardsEmptyAndPartialWipe(t *testing.T) {
	ctx := context.Background()
	_, d, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)

	lib, err := libSvc.CreateLibrary(ctx, "NativeGuard", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "NativeGuardMount",
		SyncMode:        SyncModeVirtual,
		PluginID:        "pan115",
		RemotePath:      "/movies",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	makeEntries := func(n int) []pluginv2.StorageEntry {
		out := make([]pluginv2.StorageEntry, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, pluginv2.StorageEntry{
				Name:      fmt.Sprintf("Movie.%02d.2024.mkv", i+1),
				RemoteRef: fmt.Sprintf("fid-%02d", i+1),
				SizeBytes: 2 << 30,
			})
		}
		return out
	}

	current := makeEntries(6)
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			return &pluginv2.ListDirResponse{Entries: current}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err != nil {
		t.Fatalf("initial sync failed: %v", err)
	}
	countActive := func() int {
		var n int
		if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND source_kind = 'virtual' AND missing = 0`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := countActive(); n != 6 {
		t.Fatalf("expected 6 active sources, got %d", n)
	}

	// Empty remote listing must NOT wipe existing virtual sources.
	current = nil
	resEmpty, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil {
		t.Fatalf("empty listing sync failed: %v", err)
	}
	if resEmpty.Removed != 0 || countActive() != 6 {
		t.Fatalf("empty listing must not remove sources, removed=%d active=%d", resEmpty.Removed, countActive())
	}

	// Partial listing (4/6 = 66.7% < 80%) must NOT wipe missing sources.
	current = makeEntries(4)
	resPartial, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil {
		t.Fatalf("partial listing sync failed: %v", err)
	}
	if resPartial.Removed != 0 || countActive() != 6 {
		t.Fatalf("<80%% listing must not remove sources, removed=%d active=%d", resPartial.Removed, countActive())
	}

	// Healthy listing (5/6 = 83.3% >= 80%) removes the 1 missing source.
	current = makeEntries(5)
	resHealthy, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil {
		t.Fatalf("healthy listing sync failed: %v", err)
	}
	if resHealthy.Removed != 1 || countActive() != 5 {
		t.Fatalf(">=80%% listing should remove 1 source, removed=%d active=%d", resHealthy.Removed, countActive())
	}
}

func TestNativeSyncLibrarylessMountSoftUnmountsNullLibraryID(t *testing.T) {
	ctx := context.Background()
	_, d, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "NoLibMount",
		SyncMode:        SyncModeVirtual,
		PluginID:        "pan115",
		RemotePath:      "/nolib",
		TargetLibraryID: "",
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	entries := []pluginv2.StorageEntry{
		{Name: "Alpha.2024.mkv", RemoteRef: "fid-nl-1", SizeBytes: 2 << 30},
		{Name: "Beta.2024.mkv", RemoteRef: "fid-nl-2", SizeBytes: 2 << 30},
	}
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			return &pluginv2.ListDirResponse{Entries: entries}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	var nullLibCount int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND root_path = '/nolib' AND library_id IS NULL AND missing = 0`).Scan(&nullLibCount); err != nil {
		t.Fatal(err)
	}
	if nullLibCount != 2 {
		t.Fatalf("expected 2 sources with library_id IS NULL, got %d", nullLibCount)
	}

	// Remove Alpha remotely; full sync must soft-unmount it even though library_id is NULL.
	entries = entries[1:]
	res, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil {
		t.Fatalf("second full sync: %v", err)
	}
	if res.Removed != 1 {
		t.Fatalf("expected 1 removed source for library-less mount, got %d", res.Removed)
	}
	var missingAlpha, activeBeta int
	_ = d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND remote_ref = 'fid-nl-1' AND missing = 1`).Scan(&missingAlpha)
	_ = d.DB.QueryRow(`SELECT COUNT(1) FROM media_sources WHERE provider_id = 'pan115' AND remote_ref = 'fid-nl-2' AND missing = 0`).Scan(&activeBeta)
	if missingAlpha != 1 || activeBeta != 1 {
		t.Fatalf("expected fid-nl-1 missing=1 and fid-nl-2 missing=0, got %d / %d", missingAlpha, activeBeta)
	}
}

func TestNativeSyncPendingCheckpointSkipsWatchChangesAndResumes(t *testing.T) {
	ctx := context.Background()
	_, d, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)

	lib, err := libSvc.CreateLibrary(ctx, "NativeResume", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "NativeResumeMount",
		SyncMode:        SyncModeVirtual,
		PluginID:        "pan115",
		RemotePath:      "/movies",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed both an existing sync_cursor AND an unfinished BFS checkpoint.
	cpJSON := trimCheckpointJSON(bfsCheckpoint{
		Queue:            []bfsDirNode{{RemotePath: "/movies/Part2", Depth: 1}},
		Visited:          []string{"/movies", "/movies/Part2"},
		RootChangeCursor: "cur-new",
	}, maxCheckpointJSONBytes)
	if _, err := d.DB.Exec(`UPDATE virtual_mounts SET sync_cursor = 'cur-old', sync_checkpoint_json = ? WHERE id = ?`, cpJSON, vm.ID); err != nil {
		t.Fatal(err)
	}

	watchCalled := false
	listCalledPaths := []string{}
	browser := &fakeStorageBrowser{
		watchFn: func(_ context.Context, _ string, _ pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
			watchCalled = true
			return &pluginv2.WatchChangesResponse{NextCursor: "cur-watch"}, nil
		},
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			listCalledPaths = append(listCalledPaths, req.Path)
			if req.Path == "/movies/Part2" {
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{{Name: "Part2.2024.mkv", RemoteRef: "fid-p2", SizeBytes: 2 << 30}},
				}, nil
			}
			return &pluginv2.ListDirResponse{}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	res, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
	if err != nil {
		t.Fatalf("resume sync failed: %v", err)
	}
	if watchCalled {
		t.Fatal("WatchChanges must not run while a resumable BFS checkpoint is pending")
	}
	if len(listCalledPaths) != 1 || listCalledPaths[0] != "/movies/Part2" {
		t.Fatalf("expected BFS resume from /movies/Part2, got %v", listCalledPaths)
	}
	if res.Mounted != 1 {
		t.Fatalf("expected 1 mounted source from resumed checkpoint, got %d", res.Mounted)
	}
	after, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
	if after.HasCheckpoint || after.SyncCursor != "cur-new" {
		t.Fatalf("expected checkpoint cleared and cursor advanced to cur-new, got %+v", after)
	}
}
