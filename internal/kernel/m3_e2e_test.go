package kernel_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/internal/notify"
)

type m3FakeCatalog struct{}

func (m3FakeCatalog) ListPluginFeeds(_ context.Context) ([]discover.ExternalFeedSection, error) {
	return []discover.ExternalFeedSection{
		{
			PluginID: "example-v2",
			FeedID:   "trending",
			Title:    "Plugin Trending",
			Items: []discover.ExternalCatalogItem{
				{
					PluginID:  "example-v2",
					MediaType: "movie",
					TMDBID:    "438631",
					Title:     "Dune",
					Year:      2021,
				},
			},
		},
	}, nil
}

func (m3FakeCatalog) SearchPluginCatalog(_ context.Context, _ string, _ string, _ int) ([]discover.ExternalCatalogItem, error) {
	return []discover.ExternalCatalogItem{
		{
			PluginID:  "example-v2",
			MediaType: "movie",
			TMDBID:    "438631",
			Title:     "Dune",
			Year:      2021,
		},
	}, nil
}

func TestM3CrossPlatformEndToEndEnrichmentNotifyCatalogAndProfiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1", "localhost"}
		c.EnableTMDB = false
		c.TMDBAPIKey = ""
		c.EnableDouban = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	eventCh := make(chan string, 4)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case eventCh <- r.Header.Get("X-YiJie-Event"):
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	bus := kernel.NewEventBus()
	defer bus.Close()
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	graph := kernel.NewWorkGraph(d.DB, bus)
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{Budget: budget})
	guard := delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: func() []string { return cfg.Get().AllowedLANHosts },
	})

	notifySvc := notify.NewService(d.DB, cfg, guard, bus)
	stopNotify := notifySvc.StartEventListener(ctx)
	defer stopNotify()

	enabled := true
	if _, err := notifySvc.CreateChannel(ctx, notify.CreateChannelInput{
		Name:     "Test Hook",
		Kind:     notify.KindWebhook,
		Endpoint: hookSrv.URL + "/events",
		Events:   []string{notify.EventIntentFulfilled},
		Enabled:  &enabled,
	}); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// 1. CatalogPlugin -> Discover search returns plugin-provided Dune.
	discSvc := discover.NewService(d.DB, cfg, nil)
	discSvc.SetWorkGraph(graph)
	discSvc.SetExternalCatalog(m3FakeCatalog{})
	searchRes, err := discSvc.Search(ctx, discover.UserScope{UserID: "u1", AllowAllLibraries: true}, discover.SearchQuery{
		Q:         "Dune",
		MediaType: "movie",
		Page:      1,
		PageSize:  20,
	})
	if err != nil || len(searchRes.Items) == 0 {
		t.Fatalf("expected external catalog search item, got %+v err=%v", searchRes, err)
	}

	// 2. UpsertWork + MountSource + CreateIntent -> Reconcile auto-fulfills -> triggers live EventBus webhook!
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "438631"},
		Title:         "沙丘（手动锁定）",
		LockedFields:  []string{"title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  "lib1",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Dune.mkv",
	}); err != nil {
		t.Fatal(err)
	}
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:     "u1",
		WorkID:     work.ID,
		IntentType: kernel.IntentWant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.ReconcileIntent(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-eventCh:
		if ev != notify.EventIntentFulfilled {
			t.Fatalf("expected %s webhook event, got %q", notify.EventIntentFulfilled, ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for EventBus webhook dispatch")
	}

	// 3. Lazy enrichment transitions work to enriched while preserving locked title.
	pipe := kernel.NewEnrichmentPipeline(d.DB, graph, bus, budget, &fakeEnricher{
		patch: &kernel.MetadataPatch{
			Title:         "Overwritten Title",
			CanonicalKeys: kernel.CanonicalKeys{IMDB: "tt1160419"},
		},
	}, &fakeProber{
		tp: &kernel.TechProfile{VideoCodec: "hevc", Height: 2160},
	})
	batch, err := pipe.EnrichPendingBatch(ctx, 10)
	if err != nil || batch.Enriched != 1 {
		t.Fatalf("expected 1 enriched work, got %+v err=%v", batch, err)
	}
	got, _ := graph.GetWork(ctx, work.ID)
	if got.EnrichmentState != kernel.EnrichmentEnriched || got.Title != "沙丘（手动锁定）" || got.CanonicalKeys.IMDB != "tt1160419" {
		t.Fatalf("unexpected enriched work: %+v", got)
	}
}
