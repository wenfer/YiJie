package strm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

type fakeStorageBrowser struct {
	mu             sync.Mutex
	listFn         func(ctx context.Context, pluginID string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error)
	watchFn        func(ctx context.Context, pluginID string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error)
	listCalls      []pluginv2.ListDirRequest
	watchCallCount int
}

func (f *fakeStorageBrowser) ListDir(ctx context.Context, pluginID string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	f.mu.Lock()
	f.listCalls = append(f.listCalls, req)
	fn := f.listFn
	f.mu.Unlock()
	if fn == nil {
		return &pluginv2.ListDirResponse{}, nil
	}
	return fn(ctx, pluginID, req)
}

func (f *fakeStorageBrowser) WatchChanges(ctx context.Context, pluginID string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	f.mu.Lock()
	f.watchCallCount++
	fn := f.watchFn
	f.mu.Unlock()
	if fn == nil {
		return nil, status.Error(codes.Unimplemented, "watch changes not supported")
	}
	return fn(ctx, pluginID, req)
}

type fakeScraperProvider struct{}

func (fakeScraperProvider) Name() string { return "tmdb" }
func (fakeScraperProvider) Search(_ context.Context, query string, _ int, mediaType, _ string) ([]scraper.SearchCandidate, error) {
	return []scraper.SearchCandidate{{
		ExternalID: "157336",
		Provider:   "tmdb",
		MediaType:  mediaType,
		Title:      "星际穿越",
		Year:       2014,
		Rating:     8.7,
	}}, nil
}
func (fakeScraperProvider) FetchDetail(_ context.Context, externalID, _ string, _, _ int, _ string) (*scraper.MetadataDetail, error) {
	return &scraper.MetadataDetail{
		ExternalID:    externalID,
		Provider:      "tmdb",
		IMDBID:        "tt0816692",
		Title:         "星际穿越",
		OriginalTitle: "Interstellar",
		Overview:      "穿越虫洞寻找新家园。",
		Year:          2014,
		Rating:        8.7,
		Genres:        []string{"科幻"},
		PosterURL:     "https://img.example/poster.jpg",
		BackdropURL:   "https://img.example/fanart.jpg",
	}, nil
}
func (fakeScraperProvider) DownloadImage(_ context.Context, _ string) ([]byte, error) {
	return []byte("fake-jpeg-bytes"), nil
}

type staticStreamResolver struct {
	url string
}

func (r staticStreamResolver) ResolveStream(_ context.Context, _ delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
	return &delivery.ResolvedStream{
		URL:       r.url,
		Mode:      delivery.ModeRedirect,
		Kind:      delivery.KindOriginal,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}, nil
}

func setupStrmSyncTestEnv(t *testing.T) (*config.Manager, *db.DB, *kernel.EventBus, *kernel.WorkGraph, *kernel.RateBudget, *library.Service, *Service) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	events := telemetry.NewEventStore(d.DB, nil)
	bus := kernel.NewEventBus()
	t.Cleanup(bus.Close)
	wg := kernel.NewWorkGraph(d.DB, bus)
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     1000,
		Burst:          100,
		InitialBackoff: 15 * time.Minute,
		MaxBackoff:     24 * time.Hour,
		BackoffFactor:  4.0,
	})
	libSvc := library.NewService(d.DB, cfg, events)
	libSvc.SetWorkGraph(wg)
	libSvc.SetEventBus(bus)

	strmSvc := NewService(d.DB, cfg, nil, libSvc, events)
	strmSvc.SetWorkGraph(wg)
	strmSvc.SetEventBus(bus)
	strmSvc.SetRateBudget(rb)
	return cfg, d, bus, wg, rb, libSvc, strmSvc
}

func TestCloudStrmMirrorGenerationFilterIdempotencyAndLocalScrape(t *testing.T) {
	ctx := context.Background()
	cfg, d, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)
	_ = cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	lib, err := libSvc.CreateLibrary(ctx, "115电影", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}

	const movieSize int64 = 12 << 30
	const modTime int64 = 1700000000
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			switch req.Path {
			case "/movies":
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{
						{Name: "Interstellar (2014)", IsDir: true, RemoteRef: "cid-interstellar"},
						{Name: "cover.jpg", IsDir: false, SizeBytes: 2 << 20, RemoteRef: "fid-cover"},
						{Name: "movie.nfo", IsDir: false, SizeBytes: 1024, RemoteRef: "fid-nfo"},
						{Name: "subs.srt", IsDir: false, SizeBytes: 4096, RemoteRef: "fid-srt"},
					},
					ChangeCursor: "cur-1",
				}, nil
			case "/movies/Interstellar (2014)":
				if req.RemoteRef != "cid-interstellar" {
					t.Errorf("expected RemoteRef cid-interstellar passed through, got %q", req.RemoteRef)
				}
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{
						{
							Name:         "Interstellar.2014.2160p.mkv",
							IsDir:        false,
							RemoteRef:    "fid-interstellar-4k",
							SizeBytes:    movieSize,
							ModifiedUnix: modTime,
						},
						{
							Name:         "Interstellar.2014.sample.mkv",
							IsDir:        false,
							RemoteRef:    "fid-sample",
							SizeBytes:    5 << 20, // < 10 MiB threshold -> skipped
							ModifiedUnix: modTime,
						},
					},
				}, nil
			default:
				return &pluginv2.ListDirResponse{}, nil
			}
		},
	}
	strmSvc.SetStorageBrowser(browser)

	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "115 电影库",
		PluginID:        "pan115",
		RemotePath:      "/movies",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateVirtualMount failed: %v", err)
	}
	if vm.SyncMode != SyncModeStrm || vm.LocalStrmDir == "" {
		t.Fatalf("expected default sync_mode=strm with auto-managed local_strm_dir, got %+v", vm)
	}
	if vm.SyncIntervalMins != 0 {
		t.Fatalf("expected default sync_interval_mins=0 (manual only), got %d", vm.SyncIntervalMins)
	}

	res1, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
	if err != nil {
		t.Fatalf("SyncVirtualMount #1 failed: %v", err)
	}
	if res1.Generated != 1 || res1.Deleted != 0 {
		t.Fatalf("expected 1 generated .strm (skipping jpg/nfo/srt/sample), got %+v", res1)
	}

	strmPath := filepath.Join(vm.LocalStrmDir, "Interstellar (2014)", "Interstellar.2014.2160p.strm")
	raw, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("expected .strm file at %s: %v", strmPath, err)
	}
	text := string(raw)
	if !strings.Contains(text, "plugin://pan115/fid-interstellar-4k") || !strings.Contains(text, "container=mkv") || !strings.Contains(text, fmt.Sprintf("size=%d", movieSize)) {
		t.Fatalf("unexpected .strm content: %q", text)
	}
	info1, err := os.Stat(strmPath)
	if err != nil {
		t.Fatal(err)
	}

	// Verify DB source recorded true container, remote size_bytes, and strm_skipped (zero ffprobe).
	var itemID, sourceID, container, probeStatus string
	var sizeBytes int64
	if err := d.QueryRowContext(ctx, `SELECT id, item_id, container, size_bytes, probe_status FROM media_sources WHERE file_path = ?`, strmPath).
		Scan(&sourceID, &itemID, &container, &sizeBytes, &probeStatus); err != nil {
		t.Fatalf("query scanned media_source failed: %v", err)
	}
	if container != "mkv" || sizeBytes != movieSize || probeStatus != "strm_skipped" {
		t.Fatalf("unexpected media_source: container=%q size=%d probe=%q", container, sizeBytes, probeStatus)
	}

	// Second full sync must NOT rewrite unchanged .strm or change its mtime, and incremental ScanLibrary skips it!
	res2, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil {
		t.Fatalf("SyncVirtualMount #2 failed: %v", err)
	}
	if res2.Generated != 0 || res2.Updated != 0 || res2.Skipped != 1 {
		t.Fatalf("expected idempotent skip on #2 sync, got %+v", res2)
	}
	info2, err := os.Stat(strmPath)
	if err != nil || !info2.ModTime().Equal(info1.ModTime()) {
		t.Fatalf("expected unchanged .strm mtime (%v vs %v)", info1.ModTime(), info2.ModTime())
	}
	scan2, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || scan2.Skipped != 1 || scan2.Added != 0 || scan2.Updated != 0 {
		t.Fatalf("expected incremental scan to skip unchanged .strm, got %+v err=%v", scan2, err)
	}

	// Scrape writes .nfo + poster + fanart directly beside the local .strm file!
	scrSvc := scraper.NewService(d.DB, cfg, nil, fakeScraperProvider{})
	if err := scrSvc.ScrapeItem(ctx, itemID, "", false, false); err != nil {
		t.Fatalf("ScrapeItem on .strm failed: %v", err)
	}
	dir := filepath.Dir(strmPath)
	for _, f := range []string{"Interstellar.2014.2160p.nfo", "Interstellar.2014.2160p-poster.jpg", "Interstellar.2014.2160p-fanart.jpg"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("expected sidecar metadata file %s written beside .strm: %v", f, err)
		}
	}

	// Verify playback goes through Unified Delivery Engine (302 redirect).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	eng := delivery.NewEngine(delivery.Options{
		DB:       d.DB,
		Resolver: staticStreamResolver{url: upstream.URL + "/video.mkv"},
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})
	defer func() { _ = eng.Close() }()
	strmSvc.SetDeliveryEngine(eng)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/Videos/x/stream", nil)
	if err := strmSvc.DeliverVirtualStrm(ctx, rec, req, itemID, sourceID, "pan115", "fid-interstellar-4k", "Infuse"); err != nil {
		t.Fatalf("DeliverVirtualStrm failed: %v", err)
	}
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != upstream.URL+"/video.mkv" {
		t.Fatalf("expected 302 redirect to upstream, got code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestSyncDueVirtualMountsRespectsIntervalRateLimitAndCheckpointResume(t *testing.T) {
	ctx := context.Background()
	_, _, bus, _, rb, libSvc, strmSvc := setupStrmSyncTestEnv(t)

	now := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	strmSvc.WithClock(func() time.Time { return now })
	rb.WithClock(func() time.Time { return now })

	rlCh, unsubRL := bus.Subscribe(kernel.TopicProviderRateLimited, 8)
	defer unsubRL()

	lib, _ := libSvc.CreateLibrary(ctx, "115剧集", library.TypeSeries, nil)

	// 1. Default sync_interval_mins=0 must NEVER trigger during SyncDueVirtualMounts.
	manualMount, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "手动挂载",
		PluginID:        "pan115",
		RemotePath:      "/manual",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	browser := &fakeStorageBrowser{}
	strmSvc.SetStorageBrowser(browser)
	if err := strmSvc.SyncDueVirtualMounts(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("expected no error on manual mount skip, got %v", err)
	}
	if len(browser.listCalls) != 0 || manualMount.SyncIntervalMins != 0 {
		t.Fatalf("expected 0 ListDir calls for sync_interval_mins=0, got %d", len(browser.listCalls))
	}

	// 2. Interval mount with 30m period: first hit succeeds partially, hits 429 on subdir -> circuit breaker + checkpoint + zero deletion.
	failSubdir := true
	browser2 := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			switch req.Path {
			case "/shows":
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{
						{Name: "ShowA", IsDir: true, RemoteRef: "cid-a"},
						{Name: "ShowB", IsDir: true, RemoteRef: "cid-b"},
					},
				}, nil
			case "/shows/ShowA":
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{
						{Name: "ShowA.S01E01.mkv", IsDir: false, RemoteRef: "fid-a1", SizeBytes: 500 << 20},
					},
				}, nil
			case "/shows/ShowB":
				if failSubdir {
					return nil, errors.New("429 too many requests: 触发风控限制，请稍后重试")
				}
				return &pluginv2.ListDirResponse{
					Entries: []pluginv2.StorageEntry{
						{Name: "ShowB.S01E01.mkv", IsDir: false, RemoteRef: "fid-b1", SizeBytes: 500 << 20},
					},
				}, nil
			default:
				return &pluginv2.ListDirResponse{}, nil
			}
		},
	}
	strmSvc.SetStorageBrowser(browser2)

	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:             "115 剧集",
		PluginID:         "pan115",
		RemotePath:       "/shows",
		TargetLibraryID:  lib.ID,
		SyncIntervalMins: 30,
		Enabled:          true,
	})
	if err != nil {
		t.Fatal(err)
	}

	res1, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
	if err == nil || !res1.RateLimited {
		t.Fatalf("expected rate-limited failure, got res=%+v err=%v", res1, err)
	}
	select {
	case evt := <-rlCh:
		rlEvt := evt.Payload.(kernel.ProviderRateLimitedEvent)
		if rlEvt.ProviderID != "pan115" || rlEvt.MountID != vm.ID {
			t.Fatalf("unexpected rate limited event: %+v", rlEvt)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected TopicProviderRateLimited emitted")
	}

	// Verify ShowA .strm was NOT deleted, checkpoint saved, and next_retry_at set.
	showAPath := filepath.Join(vm.LocalStrmDir, "ShowA", "ShowA.S01E01.strm")
	if _, statErr := os.Stat(showAPath); statErr != nil {
		t.Fatalf("ShowA .strm must survive rate-limit abort: %v", statErr)
	}
	afterRL, err := strmSvc.GetVirtualMount(ctx, vm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRL.LastStatus != "rate_limited" || !afterRL.HasCheckpoint || afterRL.NextRetryAt == "" || afterRL.ConsecutiveErrors != 1 {
		t.Fatalf("unexpected mount state after rate limit: %+v", afterRL)
	}

	// During cooldown (+5m), SyncDueVirtualMounts MUST NOT call ListDir again.
	callsBefore := len(browser2.listCalls)
	_ = strmSvc.SyncDueVirtualMounts(ctx, now.Add(5*time.Minute))
	if len(browser2.listCalls) != callsBefore {
		t.Fatalf("expected 0 calls during cooldown, before=%d after=%d", callsBefore, len(browser2.listCalls))
	}

	// After cooldown (+1h), upstream recovers -> resumes directly from ShowB checkpoint (does NOT re-scan /shows!).
	failSubdir = false
	now = now.Add(time.Hour)
	callsBeforeResume := len(browser2.listCalls)
	if err := strmSvc.SyncDueVirtualMounts(ctx, now); err != nil {
		t.Fatalf("resume sync failed: %v", err)
	}
	resumedCalls := browser2.listCalls[callsBeforeResume:]
	if len(resumedCalls) != 1 || resumedCalls[0].Path != "/shows/ShowB" || resumedCalls[0].RemoteRef != "cid-b" {
		t.Fatalf("expected checkpoint resume strictly at /shows/ShowB (cid-b), got %+v", resumedCalls)
	}
	showBPath := filepath.Join(vm.LocalStrmDir, "ShowB", "ShowB.S01E01.strm")
	if _, statErr := os.Stat(showBPath); statErr != nil {
		t.Fatalf("expected ShowB .strm generated on resume: %v", statErr)
	}
	finalVM, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
	if finalVM.LastStatus != "completed" || finalVM.HasCheckpoint || finalVM.ConsecutiveErrors != 0 || !finalVM.InitialSyncCompleted {
		t.Fatalf("unexpected final mount state: %+v", finalVM)
	}
}

func TestLegacyVirtualSourceScraperPersistsToMetadataCache(t *testing.T) {
	ctx := context.Background()
	cfg, d, _, wg, _, _, _ := setupStrmSyncTestEnv(t)

	lib, _ := library.NewService(d.DB, cfg, nil).CreateLibrary(ctx, "旧虚拟库", library.TypeMovie, nil)
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Interstellar",
		Year:          2014,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "157336"},
	})
	if err != nil {
		t.Fatal(err)
	}
	src, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:      work.ID,
		LibraryID:   lib.ID,
		ProviderID:  "pan115",
		SourceKind:  kernel.SourceKindVirtual,
		RemoteRef:   "fid-legacy-1",
		RootPath:    "/",
		FilePath:    "virtual://pan115/fid-legacy-1",
		HealthState: kernel.HealthHealthy,
	})
	if err != nil {
		t.Fatal(err)
	}

	scrSvc := scraper.NewService(d.DB, cfg, nil, fakeScraperProvider{})
	if err := scrSvc.ScrapeItem(ctx, src.ItemID, "", false, false); err != nil {
		t.Fatalf("ScrapeItem on virtual:// failed: %v", err)
	}

	var statusVal, nfoPath, posterPath string
	if err := d.QueryRowContext(ctx, `SELECT scrape_status, COALESCE(nfo_path,''), COALESCE(poster_path,'') FROM media_items WHERE id = ?`, src.ItemID).
		Scan(&statusVal, &nfoPath, &posterPath); err != nil {
		t.Fatal(err)
	}
	if statusVal != "completed" {
		t.Fatalf("expected scrape_status=completed (not partial_failed), got %q", statusVal)
	}
	if !strings.HasPrefix(filepath.Clean(nfoPath), filepath.Clean(cfg.MetadataCacheDir())) {
		t.Fatalf("expected nfo_path inside MetadataCacheDir (%s), got %q", cfg.MetadataCacheDir(), nfoPath)
	}
	if _, err := os.Stat(nfoPath); err != nil {
		t.Fatalf("expected fallback NFO file exists: %v", err)
	}
	if _, err := os.Stat(posterPath); err != nil {
		t.Fatalf("expected fallback poster file exists: %v", err)
	}
}

func TestRebindOrphanVirtualMountResolvesDefaultStrmDir(t *testing.T) {
	ctx := context.Background()
	cfg, d, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	lib, err := library.NewService(d.DB, cfg, nil).CreateLibrary(ctx, "重绑测试", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:       "孤立挂载",
		PluginID:   "cloud-a",
		RemotePath: "/movies",
		SyncMode:   SyncModeVirtual,
		Enabled:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rebound, err := strmSvc.RebindOrphanVirtualMount(ctx, orphan.ID, VirtualMount{
		Name:            "电影挂载",
		TargetLibraryID: lib.ID,
		SyncMode:        SyncModeStrm,
		LocalStrmDir:    "",
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("RebindOrphanVirtualMount failed: %v", err)
	}
	if rebound.SyncMode != SyncModeStrm || rebound.TargetLibraryID != lib.ID {
		t.Fatalf("unexpected rebound mount: %+v", rebound)
	}
	if !strings.HasPrefix(filepath.Clean(rebound.LocalStrmDir), filepath.Clean(cfg.StrmDir())) {
		t.Fatalf("expected default LocalStrmDir inside %s, got %q", cfg.StrmDir(), rebound.LocalStrmDir)
	}
}

func TestStrmSyncScopedCleanupAndIncrementalCollision(t *testing.T) {
	ctx := context.Background()
	_, _, _, _, _, libSvc, strmSvc := setupStrmSyncTestEnv(t)

	lib, err := libSvc.CreateLibrary(ctx, "115隔离测试", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}

	remoteEmpty := false
	watchBatch := 0
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			if remoteEmpty {
				return &pluginv2.ListDirResponse{ChangeCursor: "cur-empty"}, nil
			}
			return &pluginv2.ListDirResponse{
				Entries: []pluginv2.StorageEntry{
					{Name: "Movie.mkv", IsDir: false, RemoteRef: "ref-mkv", SizeBytes: 500 << 20, ModifiedUnix: 1700000001},
				},
				ChangeCursor: "cur-1",
			}, nil
		},
		watchFn: func(_ context.Context, _ string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
			watchBatch++
			if watchBatch == 1 {
				return &pluginv2.WatchChangesResponse{
					Changes: []pluginv2.StorageChange{{
						Op: pluginv2.ChangeOpUpsert,
						Entry: &pluginv2.StorageEntry{
							Name: "Movie.mp4", Path: "/movies", RemoteRef: "ref-mp4", SizeBytes: 600 << 20, ModifiedUnix: 1700000002,
						},
					}},
					NextCursor: "cur-2",
				}, nil
			}
			return &pluginv2.WatchChangesResponse{NextCursor: req.Cursor}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "隔离测试",
		PluginID:        "pan115",
		RemotePath:      "/movies",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Place manual http:// .strm and other-plugin .strm in the same directory.
	manualStrm := filepath.Join(vm.LocalStrmDir, "Manual.strm")
	otherPluginStrm := filepath.Join(vm.LocalStrmDir, "Other.strm")
	_ = os.WriteFile(manualStrm, []byte("https://cdn.example.com/manual.mp4\n"), 0o644)
	_ = os.WriteFile(otherPluginStrm, []byte("plugin://otherpan/fid-999\n"), 0o644)

	// 1. Full sync generates Movie.strm and preserves manual & other-plugin .strm files.
	res1, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil || res1.Generated != 1 {
		t.Fatalf("full sync failed: res=%+v err=%v", res1, err)
	}
	if _, err := os.Stat(manualStrm); err != nil {
		t.Fatalf("manual .strm must NOT be deleted: %v", err)
	}
	if _, err := os.Stat(otherPluginStrm); err != nil {
		t.Fatalf("other plugin .strm must NOT be deleted: %v", err)
	}

	// 2. Incremental sync adds Movie.mp4 -> must NOT overwrite Movie.strm (R-G05 stable hash suffix).
	res2, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "incremental")
	if err != nil || res2.Generated != 1 {
		t.Fatalf("incremental sync failed: res=%+v err=%v", res2, err)
	}
	rawMkv, err := os.ReadFile(filepath.Join(vm.LocalStrmDir, "Movie.strm"))
	if err != nil || !strings.Contains(string(rawMkv), "ref-mkv") {
		t.Fatalf("Movie.strm should still point to ref-mkv, got %q err=%v", string(rawMkv), err)
	}
	mp4Name := "Movie_" + stableRefHash("ref-mp4") + ".strm"
	rawMp4, err := os.ReadFile(filepath.Join(vm.LocalStrmDir, mp4Name))
	if err != nil || !strings.Contains(string(rawMp4), "ref-mp4") {
		t.Fatalf("%s should point to ref-mp4, got %q err=%v", mp4Name, string(rawMp4), err)
	}

	// 3. Remote directory becomes empty -> full sync deletes pan115's 2 .strm files while keeping manual/other.
	remoteEmpty = true
	res3, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	if err != nil || res3.Deleted != 2 {
		t.Fatalf("expected empty remote full sync to delete 2 pan115 .strm files, got res=%+v err=%v", res3, err)
	}
	if _, err := os.Stat(manualStrm); err != nil {
		t.Fatalf("manual .strm must survive empty-remote cleanup: %v", err)
	}
	if _, err := os.Stat(otherPluginStrm); err != nil {
		t.Fatalf("other plugin .strm must survive empty-remote cleanup: %v", err)
	}
}

// TestB2R_M15PluginLockHealthTracksHeldLocks verifies the deep-health input:
// held plugin sync locks are observable with their held duration and vanish
// once released.
func TestB2R_M15PluginLockHealthTracksHeldLocks(t *testing.T) {
	_, _, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	unlock := strmSvc.lockPlugin("pan115")
	held := strmSvc.PluginLockHealth(0)
	if d, ok := held["pan115"]; !ok || d < 0 {
		t.Fatalf("expected pan115 lock reported as held, got %+v", held)
	}

	unlock()
	if held := strmSvc.PluginLockHealth(0); len(held) != 0 {
		t.Fatalf("released lock must not be reported, got %+v", held)
	}
}

// TestB2R_M15PluginLockHealthThreshold filters locks held shorter than the
// threshold so normal sync passes never trip the deep health check.
func TestB2R_M15PluginLockHealthThreshold(t *testing.T) {
	_, _, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	unlock := strmSvc.lockPlugin("aliyun")
	defer unlock()
	if held := strmSvc.PluginLockHealth(15 * time.Minute); len(held) != 0 {
		t.Fatalf("freshly acquired lock must not exceed a 15min threshold, got %+v", held)
	}
}
