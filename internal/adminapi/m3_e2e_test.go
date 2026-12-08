package adminapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/notify"
	"yijie/internal/telemetry"
)

type m3FakeEnricher struct{}

func (m3FakeEnricher) EnrichWork(_ context.Context, _ kernel.Work) (*kernel.MetadataPatch, error) {
	return &kernel.MetadataPatch{
		Title: "Should Not Overwrite Locked Title",
		Year:  2024,
		CanonicalKeys: kernel.CanonicalKeys{
			IMDB: "tt9999999",
		},
		Metadata: map[string]any{
			"overview":         "Enriched overview text",
			"community_rating": 8.7,
		},
	}, nil
}

type m3FakeProber struct{}

func (m3FakeProber) ProbeSource(_ context.Context, _ kernel.MediaSource) (*kernel.TechProfile, error) {
	return &kernel.TechProfile{
		Container:  "mkv",
		VideoCodec: "hevc",
		Width:      3840,
		Height:     2160,
		HDR:        "hdr10",
	}, nil
}

func TestM3AdminAPIQualityProfilesNotifyAndEnrichment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tmp := t.TempDir()

	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1", "localhost"}
		return nil
	}); err != nil {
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

	if _, err := authSvc.CreateUser(ctx, "m3admin", "secret123", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "m3admin", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	movieDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(movieDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}

	// Capture webhook deliveries.
	const webhookSecret = "super-secret-signing-key-m3"
	var hookMu sync.Mutex
	var receivedEvents []string
	hookCh := make(chan string, 8)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sig := r.Header.Get("X-YiJie-Signature")
		mac := hmac.New(sha256.New, []byte(webhookSecret))
		mac.Write(body)
		wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if sig != wantSig {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		ev := r.Header.Get("X-YiJie-Event")
		hookMu.Lock()
		receivedEvents = append(receivedEvents, ev)
		hookMu.Unlock()
		select {
		case hookCh <- ev:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	bus := kernel.NewEventBus()
	defer bus.Close()
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	wg := kernel.NewWorkGraph(d.DB, bus)
	rec := kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{Budget: budget})
	delEng := delivery.NewEngine(delivery.Options{
		DB: d.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfg.Get().AllowedLANHosts },
		},
	})
	notifySvc := notify.NewService(d.DB, cfg, delEng.Guard(), bus)
	stopNotify := notifySvc.StartEventListener(ctx)
	defer stopNotify()

	enrSvc := kernel.NewEnrichmentPipeline(d.DB, wg, bus, budget, m3FakeEnricher{}, m3FakeProber{})

	srv := NewServer(Deps{
		DB:         d.DB,
		Cfg:        cfg,
		Auth:       authSvc,
		Lib:        libSvc,
		Events:     events,
		WorkGraph:  wg,
		Reconciler: rec,
		Delivery:   delEng,
		EventBus:   bus,
		RateBudget: budget,
		Notify:     notifySvc,
		Enrichment: enrSvc,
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

	// 1. Quality Profiles CRUD (MB <-> bytes conversion, validation, default/referenced delete guards).
	qpCreate := doJSON(http.MethodPost, "/api/v1/quality-profiles", map[string]any{
		"name":        "M3 Custom HDR",
		"description": "Custom 4K HDR",
		"rules": map[string]any{
			"preferred_resolutions": []string{"2160p", "1080p"},
			"preferred_codecs":      []string{"hevc", "av1"},
			"require_hdr":           true,
			"min_size_mb":           1024,
			"max_size_mb":           40960,
			"min_confidence":        0.85,
		},
	})
	if qpCreate.Code != http.StatusCreated {
		t.Fatalf("POST /quality-profiles status=%d body=%s", qpCreate.Code, qpCreate.Body.String())
	}
	var qpCreated struct {
		Profile qualityProfileView `json:"profile"`
	}
	_ = json.Unmarshal(qpCreate.Body.Bytes(), &qpCreated)
	if qpCreated.Profile.ID == "" || qpCreated.Profile.Rules.MinSizeMB != 1024 || qpCreated.Profile.Rules.MaxSizeBytes != 40960*1024*1024 {
		t.Fatalf("unexpected created profile: %+v", qpCreated.Profile)
	}

	// Update profile.
	qpUpdate := doJSON(http.MethodPut, "/api/v1/quality-profiles/"+qpCreated.Profile.ID, map[string]any{
		"name":        "M3 Custom HDR Updated",
		"description": "Updated",
		"rules": map[string]any{
			"preferred_resolutions": []string{"2160p"},
			"min_size_mb":           2048,
			"max_size_mb":           51200,
			"min_confidence":        0.9,
		},
	})
	if qpUpdate.Code != http.StatusOK {
		t.Fatalf("PUT /quality-profiles status=%d body=%s", qpUpdate.Code, qpUpdate.Body.String())
	}

	// Deleting default profile must return 400.
	if rr := doJSON(http.MethodDelete, "/api/v1/quality-profiles/balanced_1080p", nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting default profile, got %d body=%s", rr.Code, rr.Body.String())
	}

	// Delete unused custom profile -> 200.
	if rr := doJSON(http.MethodDelete, "/api/v1/quality-profiles/"+qpCreated.Profile.ID, nil); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting unused profile, got %d body=%s", rr.Code, rr.Body.String())
	}

	// 2. Notification Channels CRUD + SSRF blocking + masked secret + test + live EventBus webhook.
	ssrfRR := doJSON(http.MethodPost, "/api/v1/notifications/channels", map[string]any{
		"name":     "Blocked IMDS",
		"kind":     "webhook",
		"endpoint": "http://169.254.169.254/latest/meta-data/",
		"events":   []string{notify.EventIntentFulfilled},
		"enabled":  true,
	})
	if ssrfRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 SSRF block for metadata IP, got %d body=%s", ssrfRR.Code, ssrfRR.Body.String())
	}

	chCreate := doJSON(http.MethodPost, "/api/v1/notifications/channels", map[string]any{
		"name":     "Home Webhook",
		"kind":     "webhook",
		"endpoint": hookSrv.URL + "/hook?token=secret-query-tok",
		"secret":   webhookSecret,
		"events":   []string{notify.EventIntentFulfilled},
		"enabled":  true,
	})
	if chCreate.Code != http.StatusCreated {
		t.Fatalf("POST /notifications/channels status=%d body=%s", chCreate.Code, chCreate.Body.String())
	}
	if strings.Contains(chCreate.Body.String(), webhookSecret) || strings.Contains(chCreate.Body.String(), "secret-query-tok") {
		t.Fatalf("plaintext secret or token leaked in response: %s", chCreate.Body.String())
	}
	var chResp struct {
		Channel notify.Channel `json:"channel"`
	}
	_ = json.Unmarshal(chCreate.Body.Bytes(), &chResp)
	if !chResp.Channel.HasSecret || chResp.Channel.ID == "" {
		t.Fatalf("unexpected channel response: %+v", chResp.Channel)
	}

	// Send test notification -> verifies HMAC signature on hookSrv!
	testRR := doJSON(http.MethodPost, "/api/v1/notifications/channels/"+chResp.Channel.ID+"/test", nil)
	if testRR.Code != http.StatusOK {
		t.Fatalf("POST /notifications/channels/{id}/test status=%d body=%s", testRR.Code, testRR.Body.String())
	}

	// Trigger live intent.fulfilled via WorkGraph + POST /api/v1/intents -> async EventBus webhook!
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "888"},
		Title:         "Locked M3 Movie",
		LockedFields:  []string{"title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		SourceKind: kernel.SourceKindLocal,
		FilePath:   filepath.Join(movieDir, "m3.mkv"),
	}); err != nil {
		t.Fatal(err)
	}
	intRR := doJSON(http.MethodPost, "/api/v1/intents", map[string]any{
		"work_id":        work.ID,
		"intent_type":    "want",
		"autonomy_mode":  "auto",
		"auto_reconcile": true,
	})
	if intRR.Code != http.StatusCreated {
		t.Fatalf("POST /intents status=%d body=%s", intRR.Code, intRR.Body.String())
	}

	gotFulfilledWebhook := false
	deadline := time.After(3 * time.Second)
	for !gotFulfilledWebhook {
		select {
		case ev := <-hookCh:
			if ev == notify.EventIntentFulfilled {
				gotFulfilledWebhook = true
			}
		case <-deadline:
			hookMu.Lock()
			evs := append([]string(nil), receivedEvents...)
			hookMu.Unlock()
			t.Fatalf("timed out waiting for intent.fulfilled webhook, received=%v", evs)
		}
	}

	// 3. POST /api/v1/enrichment/run -> transitions basic -> enriched while preserving locked title!
	enrRR := doJSON(http.MethodPost, "/api/v1/enrichment/run", nil)
	if enrRR.Code != http.StatusOK {
		t.Fatalf("POST /enrichment/run status=%d body=%s", enrRR.Code, enrRR.Body.String())
	}
	var enrRes kernel.EnrichBatchResult
	_ = json.Unmarshal(enrRR.Body.Bytes(), &enrRes)
	if enrRes.Enriched < 1 || enrRes.Failed != 0 {
		t.Fatalf("expected >= 1 enriched work, got %+v", enrRes)
	}
	gotWork, err := wg.GetWork(ctx, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotWork.EnrichmentState != kernel.EnrichmentEnriched || gotWork.Title != "Locked M3 Movie" || gotWork.CanonicalKeys.IMDB != "tt9999999" {
		t.Fatalf("unexpected work after enrichment: %+v", gotWork)
	}
}
