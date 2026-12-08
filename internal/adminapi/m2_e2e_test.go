package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

type m2FakeResolver struct{}

func (m2FakeResolver) ResolveCandidates(_ context.Context, req kernel.ResolveRequest) ([]kernel.Candidate, error) {
	return []kernel.Candidate{
		{
			CandidateID:      fmt.Sprintf("m2_cand_s%02de%02d", req.SeasonNumber, req.EpisodeNumber),
			ResolverPluginID: "resolver_v2",
			Title:            fmt.Sprintf("%s.S%02dE%02d.1080p.HEVC.CHS", req.Work.Title, req.SeasonNumber, req.EpisodeNumber),
			Resolution:       "1080p",
			Codec:            "hevc",
			HDR:              "hdr10",
			SubtitleTags:     []string{"zh"},
			SizeBytes:        2 * 1024 * 1024 * 1024,
			Confidence:       0.96,
			ResourceToken:    fmt.Sprintf("tok_s%02de%02d", req.SeasonNumber, req.EpisodeNumber),
			ProviderHint:     "pan115",
		},
	}, nil
}

type m2FakeTransfer struct {
	mu  sync.Mutex
	seq int
}

func (x *m2FakeTransfer) SubmitTransfer(_ context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	x.mu.Lock()
	x.seq++
	extID := fmt.Sprintf("m2_ext_%d", x.seq)
	x.mu.Unlock()
	return &kernel.TransferSubmitResult{
		TransferPluginID: "transfer_v2",
		ExternalTaskID:   extID,
		TargetProviderID: "pan115",
	}, nil
}

func (x *m2FakeTransfer) GetTransferStatus(_ context.Context, _, extID string) (*kernel.TransferStatusResult, error) {
	return &kernel.TransferStatusResult{
		State:       kernel.AcqStateCompleted,
		ProgressPct: 100,
		MountedAsset: &kernel.TransferMountedAsset{
			ProviderID: "pan115",
			SourceKind: kernel.SourceKindVirtual,
			RemoteRef:  "pick_" + extID,
			Priority:   150,
		},
	}, nil
}

func (x *m2FakeTransfer) CancelTransfer(_ context.Context, _, _ string) error { return nil }

func TestM2AdminAPISchedulerSeriesCollectionsAndMultiSource(t *testing.T) {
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
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)

	adminUser, err := authSvc.CreateUser(ctx, "m2admin", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "m2admin", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	movieDir := filepath.Join(tmp, "movies")
	tvDir := filepath.Join(tmp, "tv")
	_ = os.MkdirAll(movieDir, 0o755)
	_ = os.MkdirAll(tvDir, 0o755)
	libMovie, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}
	libTV, err := libSvc.CreateLibrary(ctx, "TV", library.TypeSeries, []string{tvDir})
	if err != nil {
		t.Fatal(err)
	}

	bus := kernel.NewEventBus()
	defer bus.Close()
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	budget.Allow("pan115")

	wg := kernel.NewWorkGraph(d.DB, bus)
	cols := kernel.NewSmartCollections(d.DB)
	rec := kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{
		Resolver: m2FakeResolver{},
		Transfer: &m2FakeTransfer{},
		Budget:   budget,
	})
	delEng := delivery.NewEngine(delivery.Options{DB: d.DB})

	sched := kernel.NewKernelScheduler(bus)
	var manualRuns atomic.Int32
	if err := sched.Register(kernel.SchedulerJobSpec{
		ID:       "reconciler_subscriptions",
		Name:     "意图调谐与剧集追更补齐",
		Interval: 60 * time.Second,
		Run: func(jobCtx context.Context) error {
			manualRuns.Add(1)
			_, err1 := rec.ReconcileDueSubscriptions(jobCtx)
			_, err2 := rec.PollActiveAcquisitions(jobCtx)
			if err1 != nil {
				return err1
			}
			return err2
		},
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{
		DB:          d.DB,
		Cfg:         cfg,
		Auth:        authSvc,
		Lib:         libSvc,
		Events:      events,
		WorkGraph:   wg,
		Reconciler:  rec,
		Delivery:    delEng,
		EventBus:    bus,
		RateBudget:  budget,
		Scheduler:   sched,
		Collections: cols,
	})

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr
	}

	// 1. Multi-source movie: mount BOTH local 1080p and virtual cloud 4K under one Work -> verify GET /items/{id} returns work_id and GET /works/{id} returns formatted sources!
	wMovie, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603"},
		Title:         "The Matrix",
		Year:          1999,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcLocal, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wMovie.ID,
		LibraryID:  libMovie.ID,
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   filepath.Join(movieDir, "matrix.1080p.mkv"),
		Priority:   100,
		TechProfile: kernel.TechProfile{
			VideoCodec: "h264",
			Height:     1080,
			SizeBytes:  3 * 1024 * 1024 * 1024,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wMovie.ID,
		LibraryID:  libMovie.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pick_matrix_4k",
		Priority:   200,
		TechProfile: kernel.TechProfile{
			VideoCodec: "hevc",
			Height:     2160,
			HDR:        "dv",
			SizeBytes:  22 * 1024 * 1024 * 1024,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mark movie favorite via unified UserWorkState & fulfill a want intent.
	_, _ = wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:     adminUser.ID,
		WorkID:     wMovie.ID,
		IsFavorite: true,
	})
	_, _ = d.Exec(`UPDATE media_items SET community_rating = 8.9 WHERE id = ?`, srcLocal.ItemID)

	// Verify GET /api/v1/items/{id} exposes work_id.
	itemRR := doJSON(http.MethodGet, "/api/v1/items/"+srcLocal.ItemID, nil)
	if itemRR.Code != http.StatusOK {
		t.Fatalf("GET /items/{id} status=%d body=%s", itemRR.Code, itemRR.Body.String())
	}
	var itemResp map[string]any
	_ = json.Unmarshal(itemRR.Body.Bytes(), &itemResp)
	if itemResp["work_id"] != wMovie.ID {
		t.Fatalf("expected item detail work_id=%q, got %v", wMovie.ID, itemResp["work_id"])
	}

	// Verify GET /api/v1/works/{id} returns both sources sorted by priority DESC with human labels.
	workRR := doJSON(http.MethodGet, "/api/v1/works/"+wMovie.ID, nil)
	if workRR.Code != http.StatusOK {
		t.Fatalf("GET /works/{id} status=%d body=%s", workRR.Code, workRR.Body.String())
	}
	var workResp struct {
		Sources []workSourceView `json:"sources"`
	}
	_ = json.Unmarshal(workRR.Body.Bytes(), &workResp)
	if len(workResp.Sources) != 2 || workResp.Sources[0].SourceKind != kernel.SourceKindVirtual || !workResp.Sources[0].HDR {
		t.Fatalf("expected 2 merged sources with 4K HDR cloud first, got %+v", workResp.Sources)
	}

	// 2. Series subscription with target_season=1, target_episodes=[1,2] -> run via KernelScheduler API!
	createSubRR := doJSON(http.MethodPost, "/api/v1/intents", map[string]any{
		"title":              "Severance",
		"year":               2022,
		"kind":               "series",
		"tmdb_id":            "95396",
		"intent_type":        "subscribe",
		"autonomy_mode":      "auto",
		"target_provider_id": "pan115",
		"target_library_id":  libTV.ID,
		"target_season":      1,
		"target_episodes":    []int{1, 2},
		"auto_reconcile":     true,
	})
	if createSubRR.Code != http.StatusCreated {
		t.Fatalf("POST /intents series status=%d body=%s", createSubRR.Code, createSubRR.Body.String())
	}
	var subResp struct {
		Intent workIntentView `json:"intent"`
	}
	_ = json.Unmarshal(createSubRR.Body.Bytes(), &subResp)
	if subResp.Intent.TargetSeason != 1 || subResp.Intent.TotalEpisodes != 2 {
		t.Fatalf("expected target_season=1 total_episodes=2, got %+v", subResp.Intent)
	}

	// Trigger KernelScheduler RunNow via Console API -> polls & completes both episodes!
	runRR := doJSON(http.MethodPost, "/api/v1/system/scheduler/reconciler_subscriptions/run", nil)
	if runRR.Code != http.StatusOK {
		t.Fatalf("POST /system/scheduler/{id}/run status=%d body=%s", runRR.Code, runRR.Body.String())
	}
	if manualRuns.Load() != 1 {
		t.Fatalf("expected scheduler RunNow to execute job once, got %d", manualRuns.Load())
	}

	// Verify GET /api/v1/system/scheduler reports job status + rate_budgets.
	schedRR := doJSON(http.MethodGet, "/api/v1/system/scheduler", nil)
	if schedRR.Code != http.StatusOK {
		t.Fatalf("GET /system/scheduler status=%d body=%s", schedRR.Code, schedRR.Body.String())
	}
	var schedResp struct {
		Jobs        []kernel.SchedulerJobStatus `json:"jobs"`
		RateBudgets []kernel.RateBudgetStatus   `json:"rate_budgets"`
	}
	_ = json.Unmarshal(schedRR.Body.Bytes(), &schedResp)
	if len(schedResp.Jobs) != 1 || schedResp.Jobs[0].RunCount != 1 || len(schedResp.RateBudgets) == 0 {
		t.Fatalf("unexpected scheduler status response: %+v", schedResp)
	}

	// Verify series intent reached 2/2 fulfilled!
	listIntRR := doJSON(http.MethodGet, "/api/v1/intents?work_id="+subResp.Intent.WorkID, nil)
	var listIntResp struct {
		Items []workIntentView `json:"items"`
	}
	_ = json.Unmarshal(listIntRR.Body.Bytes(), &listIntResp)
	if len(listIntResp.Items) != 1 || listIntResp.Items[0].FulfilledEpisodes != 2 || listIntResp.Items[0].State != kernel.IntentStateFulfilled {
		t.Fatalf("expected series subscription 2/2 fulfilled, got %+v", listIntResp.Items)
	}

	// 3. Verify GET /api/v1/collections returns unified favorites & top_rated.
	colRR := doJSON(http.MethodGet, "/api/v1/collections", nil)
	if colRR.Code != http.StatusOK {
		t.Fatalf("GET /collections status=%d body=%s", colRR.Code, colRR.Body.String())
	}
	var colResp struct {
		Items []kernel.SmartCollection `json:"items"`
	}
	_ = json.Unmarshal(colRR.Body.Bytes(), &colResp)
	if len(colResp.Items) != 4 {
		t.Fatalf("expected 4 smart collections, got %d", len(colResp.Items))
	}
	if colResp.Items[0].Kind != kernel.CollectionFavorites || colResp.Items[0].ItemCount != 1 {
		t.Fatalf("expected 1 favorite item (The Matrix), got %+v", colResp.Items[0])
	}
}
