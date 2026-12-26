package strm

import (
	"context"
	"errors"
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
