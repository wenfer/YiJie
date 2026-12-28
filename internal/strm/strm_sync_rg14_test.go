package strm

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"yijie/sdk/pluginv2"

	"yijie/internal/library"
)

// TestRG14CheckpointPersistIsFrequencyBounded: R-G14 — checkpoint writes must
// be spaced far apart (every 200 crawled dirs), not every 20 dirs. For 60
// dirs the defective implementation wrote the checkpoint 3 times; the fixed
// threshold writes none during the crawl.
func TestRG14CheckpointPersistIsFrequencyBounded(t *testing.T) {
	ctx := context.Background()
	_, d, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)
	_ = d

	const dirCount = 60
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			if req.Path == "/root" {
				entries := make([]pluginv2.StorageEntry, 0, dirCount)
				for i := 0; i < dirCount; i++ {
					entries = append(entries, pluginv2.StorageEntry{
						Name:    filepath.Join("dir", subdirNameRG14(i)),
						IsDir:   true,
						RemoteRef: subdirNameRG14(i),
					})
				}
				return &pluginv2.ListDirResponse{Entries: entries, ChangeCursor: "cur-rg14"}, nil
			}
			// Each subdir holds one big video file.
			return &pluginv2.ListDirResponse{
				Entries: []pluginv2.StorageEntry{{
					Name:      strings.TrimPrefix(req.Path, "/") + ".mkv",
					IsDir:     false,
					RemoteRef: "fid-" + filepath.Base(req.Path),
					SizeBytes: 12 << 30,
				}},
			}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	var checkpointWrites atomic.Int64
	strmSvc.checkpointPersistHook = func() { checkpointWrites.Add(1) }

	lib, err := libSvc.CreateLibrary(ctx, "RG14 网盘", library.TypeMovie, nil)
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "RG14 网盘",
		PluginID:        "pan115",
		RemotePath:      "/root",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateVirtualMount: %v", err)
	}
	res, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
	if err != nil {
		t.Fatalf("SyncVirtualMount: %v", err)
	}
	if res.Generated != dirCount {
		t.Fatalf("expected %d generated .strm files, got %d", dirCount, res.Generated)
	}
	if n := checkpointWrites.Load(); n > 1 {
		t.Fatalf("checkpoint persisted %d times for a %d-dir crawl (old code: every 20 dirs); must be bounded", n, dirCount)
	}
}

// TestRG14CheckpointJSONSizeCap: the serialized checkpoint must be capped:
// when SeenPaths/Visited blow past the size budget they are dropped (the
// resumed crawl re-derives them idempotently) instead of writing
// multi-megabyte TEXT rows every checkpoint interval.
func TestRG14CheckpointJSONSizeCap(t *testing.T) {
	const budget = 64 << 10
	longPaths := make([]string, 0, 4000)
	for i := 0; i < 4000; i++ {
		longPaths = append(longPaths, strings.Repeat("p", 40)+string(rune('a'+i%26))+string(rune('a'+(i/26)%26)))
	}
	cp := bfsCheckpoint{
		Queue:     []bfsDirNode{{RemotePath: "/root", RelLocal: "", Depth: 0}},
		SeenPaths: longPaths,
		Visited:   append([]string{"/root"}, longPaths...),
	}

	out := trimCheckpointJSON(cp, budget)
	if out == "" {
		t.Fatal("trimCheckpointJSON must not return an empty checkpoint")
	}
	if len(out) > budget {
		t.Fatalf("checkpoint JSON %d bytes exceeds budget %d", len(out), budget)
	}
	var back bfsCheckpoint
	if err := json.Unmarshal([]byte(out), &back); err != nil {
		t.Fatalf("trimmed checkpoint must stay valid JSON: %v", err)
	}
	if len(back.Queue) == 0 {
		t.Fatal("trimmed checkpoint must keep the resumable queue")
	}
}

func subdirNameRG14(i int) string {
	return "dir-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('0'+i%10))
}
