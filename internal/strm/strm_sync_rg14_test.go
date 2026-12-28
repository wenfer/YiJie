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
						Name:      filepath.Join("dir", subdirNameRG14(i)),
						IsDir:     true,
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
	if !back.SeenIncomplete {
		t.Fatal("trimmed checkpoint dropping SeenPaths must set SeenIncomplete=true")
	}
	if len(back.SeenPaths) != 0 {
		t.Fatalf("trimmed checkpoint must drop SeenPaths, got %d", len(back.SeenPaths))
	}
}

func TestCheckpointTrimSkipsStaleCleanupOnResumeAndUncappedCleans(t *testing.T) {
	ctx := context.Background()

	t.Run("trimmed checkpoint skips stale cleanup on resume", func(t *testing.T) {
		origBudget := checkpointMaxJSONBytes
		t.Cleanup(func() { checkpointMaxJSONBytes = origBudget })
		// Small enough to force SeenPaths trimming once /root/a is crawled, while keeping Queue intact.
		checkpointMaxJSONBytes = 220

		_, _, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)
		strmSvc.SetMaxPagesPerPass(2) // Page 1: /root, Page 2: /root/a -> pause before /root/b

		browser := &fakeStorageBrowser{
			listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
				switch req.Path {
				case "/root":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "dir-alpha-long-prefix", IsDir: true, RemoteRef: "cid-a"},
							{Name: "dir-beta-long-prefix", IsDir: true, RemoteRef: "cid-b"},
						},
						ChangeCursor: "cur-trim",
					}, nil
				case "/root/dir-alpha-long-prefix":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "Movie.Alpha.Part1.2160p.REMUX.mkv", RemoteRef: "fid-a1", SizeBytes: 10 << 30},
							{Name: "Movie.Alpha.Part2.2160p.REMUX.mkv", RemoteRef: "fid-a2", SizeBytes: 10 << 30},
						},
					}, nil
				case "/root/dir-beta-long-prefix":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "Movie.Beta.2160p.REMUX.mkv", RemoteRef: "fid-b1", SizeBytes: 10 << 30},
						},
					}, nil
				default:
					return &pluginv2.ListDirResponse{}, nil
				}
			},
		}
		strmSvc.SetStorageBrowser(browser)

		lib, err := libSvc.CreateLibrary(ctx, "TrimTest", library.TypeMovie, nil)
		if err != nil {
			t.Fatal(err)
		}
		vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
			Name:            "TrimMount",
			PluginID:        "pan115",
			RemotePath:      "/root",
			TargetLibraryID: lib.ID,
			Enabled:         true,
		})
		if err != nil {
			t.Fatal(err)
		}

		res1, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
		if err != nil {
			t.Fatalf("pass 1 failed: %v", err)
		}
		if !res1.PausedAtCheckpoint {
			t.Fatal("expected pass 1 to pause at checkpoint")
		}
		mid, err := strmSvc.GetVirtualMount(ctx, vm.ID)
		if err != nil {
			t.Fatal(err)
		}
		cp, ok := decodeCheckpoint(mid.SyncCheckpointJSON)
		if !ok {
			t.Fatalf("expected valid checkpoint after pause, got %q", mid.SyncCheckpointJSON)
		}
		if !cp.SeenIncomplete || len(cp.SeenPaths) != 0 {
			t.Fatalf("expected trimmed checkpoint with SeenIncomplete=true and empty SeenPaths, got %+v", cp)
		}

		// Pass 2 resumes /root/dir-beta-long-prefix and completes. Total files = 3 (<5, bypassing 80% guard).
		// Because SeenIncomplete=true, stale cleanup MUST be skipped so alpha files are preserved.
		res2, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
		if err != nil {
			t.Fatalf("pass 2 failed: %v", err)
		}
		if res2.Deleted != 0 {
			t.Fatalf("trimmed resume must skip stale cleanup, deleted=%d", res2.Deleted)
		}
		for _, rel := range []string{
			filepath.Join("dir-alpha-long-prefix", "Movie.Alpha.Part1.2160p.REMUX.strm"),
			filepath.Join("dir-alpha-long-prefix", "Movie.Alpha.Part2.2160p.REMUX.strm"),
			filepath.Join("dir-beta-long-prefix", "Movie.Beta.2160p.REMUX.strm"),
		} {
			if _, err := filepath.Glob(filepath.Join(vm.LocalStrmDir, rel)); err != nil {
				t.Fatal(err)
			}
			matches, _ := filepath.Glob(filepath.Join(vm.LocalStrmDir, rel))
			if len(matches) != 1 {
				t.Fatalf("expected legitimate .strm %s to remain after trimmed resume", rel)
			}
		}
	})

	t.Run("untrimmed checkpoint resume cleans stale files normally", func(t *testing.T) {
		_, _, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)
		strmSvc.SetMaxPagesPerPass(2)

		browser := &fakeStorageBrowser{
			listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
				switch req.Path {
				case "/root":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "a", IsDir: true, RemoteRef: "cid-a"},
							{Name: "b", IsDir: true, RemoteRef: "cid-b"},
						},
						ChangeCursor: "cur-clean",
					}, nil
				case "/root/a":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "Alpha.mkv", RemoteRef: "fid-a1", SizeBytes: 10 << 30},
						},
					}, nil
				case "/root/b":
					return &pluginv2.ListDirResponse{
						Entries: []pluginv2.StorageEntry{
							{Name: "Beta.mkv", RemoteRef: "fid-b1", SizeBytes: 10 << 30},
						},
					}, nil
				default:
					return &pluginv2.ListDirResponse{}, nil
				}
			},
		}
		strmSvc.SetStorageBrowser(browser)

		lib, err := libSvc.CreateLibrary(ctx, "CleanTest", library.TypeMovie, nil)
		if err != nil {
			t.Fatal(err)
		}
		vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
			Name:            "CleanMount",
			PluginID:        "pan115",
			RemotePath:      "/root",
			TargetLibraryID: lib.ID,
			Enabled:         true,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Seed a stale .strm belonging to pan115 that no longer exists remotely.
		stalePath := filepath.Join(vm.LocalStrmDir, "a", "Removed.strm")
		if _, err := writeStrmAtomic(stalePath, "plugin://pan115/fid-removed\n# yijie-meta: container=mkv size=100 mtime=1\n", 1); err != nil {
			t.Fatal(err)
		}

		res1, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
		if err != nil || !res1.PausedAtCheckpoint {
			t.Fatalf("expected pass 1 pause, res=%+v err=%v", res1, err)
		}
		mid, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
		cp, ok := decodeCheckpoint(mid.SyncCheckpointJSON)
		if !ok || cp.SeenIncomplete {
			t.Fatalf("expected untrimmed checkpoint with SeenIncomplete=false, got %+v", cp)
		}

		res2, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
		if err != nil {
			t.Fatalf("pass 2 failed: %v", err)
		}
		if res2.Deleted != 1 {
			t.Fatalf("untrimmed resume should delete 1 stale .strm, got deleted=%d", res2.Deleted)
		}
		if matches, _ := filepath.Glob(stalePath); len(matches) != 0 {
			t.Fatalf("expected stale .strm %s to be deleted", stalePath)
		}
	})
}

func subdirNameRG14(i int) string {
	return "dir-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('0'+i%10))
}
