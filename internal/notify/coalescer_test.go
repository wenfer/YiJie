package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/kernel"
	"yijie/internal/library"
)

func TestSourceMountCoalescerFolds1000ItemsIntoSingleDigest(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	var mu sync.Mutex
	var payloads []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		payloads = append(payloads, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	bus := kernel.NewEventBus()
	defer bus.Close()
	svc := NewService(database.DB, cfgMgr, nil, bus)
	svc.SetSourceMountCoalesceWindow(150*time.Millisecond, 500*time.Millisecond)

	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "DigestHook",
		Kind:     KindWebhook,
		Endpoint: srv.URL + "/hook",
		Events:   []string{EventSourceMounted, EventProviderRateLimited},
	}); err != nil {
		t.Fatal(err)
	}

	stop := svc.StartEventListener(ctx)
	defer stop()

	// Publish 1000 new items (800 movies + 200 episodes of a show) plus 50 UpdatedOnly updates.
	for i := 1; i <= 800; i++ {
		bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
			SourceID:   fmt.Sprintf("src_m_%d", i),
			WorkID:     fmt.Sprintf("wrk_m_%d", i),
			ProviderID: "pan115",
			SourceKind: kernel.SourceKindVirtual,
			LibraryID:  "lib_1",
			WorkKind:   kernel.WorkKindMovie,
			Title:      fmt.Sprintf("电影%d", i),
		})
	}
	for i := 1; i <= 200; i++ {
		bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
			SourceID:      fmt.Sprintf("src_e_%d", i),
			WorkID:        fmt.Sprintf("wrk_e_%d", i),
			ProviderID:    "pan115",
			SourceKind:    kernel.SourceKindVirtual,
			LibraryID:     "lib_1",
			WorkKind:      kernel.WorkKindEpisode,
			SeriesTitle:   "三体",
			SeasonNumber:  1,
			EpisodeNumber: i,
		})
	}
	for i := 1; i <= 50; i++ {
		bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
			SourceID:    fmt.Sprintf("src_upd_%d", i),
			WorkID:      fmt.Sprintf("wrk_upd_%d", i),
			ProviderID:  "pan115",
			SourceKind:  kernel.SourceKindVirtual,
			LibraryID:   "lib_1",
			UpdatedOnly: true,
		})
	}

	// Trigger early batch flush.
	bus.Publish(kernel.TopicBatchSyncFinished, kernel.BatchSyncFinishedEvent{
		LibraryID:  "lib_1",
		ProviderID: "pan115",
		Added:      1000,
	})

	time.Sleep(400 * time.Millisecond)

	mu.Lock()
	got := append([]map[string]any(nil), payloads...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected EXACTLY 1 coalesced digest for 1000 items, got %d: %+v", len(got), got)
	}
	body, _ := got[0]["body"].(string)
	if !strings.Contains(body, "1000") || !strings.Contains(body, "电影 800") || !strings.Contains(body, "剧集 200 集") {
		t.Fatalf("unexpected digest body: %q", body)
	}

	// Verify UpdatedOnly-only events trigger 0 notifications.
	bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
		SourceID:    "src_only_upd",
		WorkID:      "wrk_only_upd",
		ProviderID:  "pan115",
		SourceKind:  kernel.SourceKindVirtual,
		LibraryID:   "lib_1",
		UpdatedOnly: true,
	})
	time.Sleep(250 * time.Millisecond)
	mu.Lock()
	countAfterUpd := len(payloads)
	mu.Unlock()
	if countAfterUpd != 1 {
		t.Fatalf("expected 0 notifications for UpdatedOnly event, total=%d", countAfterUpd)
	}
}

func TestFormatEpisodeRangeFoldingAndRescanZeroDuplicateEvents(t *testing.T) {
	items := make([]MountedItemSummary, 0, 20)
	for ep := 1; ep <= 20; ep++ {
		items = append(items, MountedItemSummary{
			SourceID:      fmt.Sprintf("s_%d", ep),
			WorkID:        fmt.Sprintf("w_%d", ep),
			SourceKind:    kernel.SourceKindVirtual,
			WorkKind:      kernel.WorkKindEpisode,
			SeriesTitle:   "三体",
			SeasonNumber:  1,
			EpisodeNumber: ep,
		})
	}
	title, body, _ := FormatMountedBatch(SourceMountBatch{
		LibraryID:  "lib_tv",
		ProviderID: "pan115",
		Items:      items,
	}, nil, func(string) string { return "剧集" })
	if !strings.Contains(title, "新入库 20 项") || !strings.Contains(body, "《三体》S01E01–E20（共 20 集）") {
		t.Fatalf("unexpected folded episode output: title=%q body=%q", title, body)
	}

	// Verify rescanning unchanged library & metadata sync produce 0 duplicate TopicSourceMounted events.
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)
	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(database.DB, bus)
	libSvc := library.NewService(database.DB, cfgMgr, nil)
	libSvc.SetWorkGraph(wg)
	libSvc.SetEventBus(bus)

	mediaDir := filepath.Join(t.TempDir(), "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	strmFile := filepath.Join(mediaDir, "Dune.2021.2160p.strm")
	_ = os.WriteFile(strmFile, []byte("plugin://pan115/fid-dune\n# yijie-meta: container=mkv size=10000000000 mtime=1700000000\n"), 0o644)

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	srcCh, unsub := bus.Subscribe(kernel.TopicSourceMounted, 64)
	defer unsub()

	sum1, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || sum1.Added != 1 {
		t.Fatalf("ScanLibrary #1 failed: %+v err=%v", sum1, err)
	}

	// Drain initial mount events.
	newEvents := 0
	for {
		select {
		case evt := <-srcCh:
			if sm, ok := evt.Payload.(kernel.SourceMountedEvent); ok && !sm.UpdatedOnly {
				newEvents++
			}
		default:
			goto drained
		}
	}
drained:
	if newEvents == 0 {
		t.Fatalf("expected at least 1 initial non-UpdatedOnly SourceMountedEvent")
	}

	// Rescan unchanged library and call SyncItemMetadataToWorkGraph -> ZERO non-UpdatedOnly events.
	if _, err := libSvc.ScanLibrary(ctx, lib.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := libSvc.SyncItemMetadataToWorkGraph(ctx, sum1.NewItemIDs[0]); err != nil {
		t.Fatal(err)
	}
	dupEvents := 0
	for {
		select {
		case evt := <-srcCh:
			if sm, ok := evt.Payload.(kernel.SourceMountedEvent); ok && !sm.UpdatedOnly {
				dupEvents++
			}
		default:
			goto doneCheck
		}
	}
doneCheck:
	if dupEvents != 0 {
		t.Fatalf("expected 0 duplicate SourceMountedEvents on rescan+metadata sync, got %d", dupEvents)
	}
}

func TestFormatSingleItemNoInternalEnumsLeaked(t *testing.T) {
	title, body, meta := FormatMountedBatch(SourceMountBatch{
		LibraryID:  "lib_mv",
		ProviderID: "pan115",
		Items: []MountedItemSummary{
			{
				SourceID:   "s_1",
				WorkID:     "w_1",
				SourceKind: kernel.SourceKindVirtual,
				WorkKind:   kernel.WorkKindMovie,
				Title:      "沙丘",
			},
		},
	}, nil, func(string) string { return "电影库" })
	if title != "新影片入库：沙丘" {
		t.Fatalf("unexpected single-item title: %q", title)
	}
	if body != "《沙丘》已入库（电影库）" {
		t.Fatalf("unexpected single-item body: %q", body)
	}
	if strings.Contains(body, "virtual") || strings.Contains(body, "pan115") {
		t.Fatalf("internal enum/provider leaked in body: %q", body)
	}
	if meta["provider_id"] != "pan115" || meta["source_kind"] != "virtual" {
		t.Fatalf("expected metadata preserved for webhook consumers: %+v", meta)
	}

	// Fallback when library name is missing uses readable source label instead of provider_id.
	_, fallbackBody, _ := FormatMountedBatch(SourceMountBatch{
		ProviderID: "pan115",
		Items: []MountedItemSummary{
			{
				SourceID:   "s_2",
				WorkID:     "w_2",
				SourceKind: kernel.SourceKindVirtual,
				WorkKind:   kernel.WorkKindMovie,
				Title:      "星际穿越",
			},
		},
	}, nil, nil)
	if fallbackBody != "《星际穿越》已入库（网盘）" {
		t.Fatalf("unexpected fallback body: %q", fallbackBody)
	}
}

func TestSourceMountCoalescerBoundsMemoryOnLargeImport(t *testing.T) {
	ctx := context.Background()
	var got SourceMountBatch
	c := NewSourceMountCoalescer(time.Second, 5*time.Second, func(_ context.Context, batch SourceMountBatch) {
		got = batch
	})
	defer c.Stop(ctx, false)

	for i := 1; i <= 10000; i++ {
		c.Add(ctx, kernel.SourceMountedEvent{
			SourceID:   fmt.Sprintf("m_%d", i),
			WorkID:     fmt.Sprintf("wm_%d", i),
			ProviderID: "pan115",
			SourceKind: kernel.SourceKindVirtual,
			LibraryID:  "lib_big",
			WorkKind:   kernel.WorkKindMovie,
			Title:      fmt.Sprintf("电影_%d", i),
		})
	}
	for i := 1; i <= 5000; i++ {
		c.Add(ctx, kernel.SourceMountedEvent{
			SourceID:      fmt.Sprintf("e_%d", i),
			WorkID:        fmt.Sprintf("we_%d", i),
			ProviderID:    "pan115",
			SourceKind:    kernel.SourceKindVirtual,
			LibraryID:     "lib_big",
			WorkKind:      kernel.WorkKindEpisode,
			SeriesTitle:   "大剧集",
			SeasonNumber:  1,
			EpisodeNumber: i,
		})
	}
	c.FlushMatching(ctx, "lib_big", "pan115")

	if len(got.Items) > maxCoalescedSampleItems {
		t.Fatalf("expected bounded sample items <= %d, got %d", maxCoalescedSampleItems, len(got.Items))
	}
	if got.TotalCount != 15000 || got.MovieCount != 10000 || got.EpisodeCount != 5000 {
		t.Fatalf("unexpected totals: %+v", got)
	}
	_, body, meta := FormatMountedBatch(got, nil, func(string) string { return "网盘" })
	if meta["count"] != 15000 || !strings.Contains(body, "15000") || !strings.Contains(body, "电影 10000") || !strings.Contains(body, "剧集 5000 集") {
		t.Fatalf("unexpected formatted digest for bounded batch: body=%q meta=%+v", body, meta)
	}
}
