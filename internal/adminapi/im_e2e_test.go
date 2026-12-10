package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/bot"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/internal/telemetry"
)

type imE2EMockDiscover struct{}

func (imE2EMockDiscover) Search(_ context.Context, _ discover.UserScope, q discover.SearchQuery) (*discover.SearchResponse, error) {
	return &discover.SearchResponse{
		Items: []discover.DiscoverCard{{
			CanonicalKey: "tmdb:693134",
			Provider:     "tmdb",
			MediaType:    "movie",
			TMDBID:       "693134",
			Title:        q.Q,
			Year:         2024,
			Rating:       8.5,
		}},
		TotalResults: 1,
	}, nil
}

type imE2EMockResolver struct{}

func (imE2EMockResolver) ResolveCandidates(_ context.Context, _ kernel.ResolveRequest) ([]kernel.Candidate, error) {
	return []kernel.Candidate{{
		CandidateID:      "cand-e2e-4k",
		ResolverPluginID: "res-mock",
		Title:            "沙丘2 2160p HDR",
		Resolution:       "2160p",
		Codec:            "hevc",
		HDR:              "hdr10",
		Confidence:       0.75,
		ResourceToken:    "magnet:?xt=urn:btih:e2e",
		ProviderHint:     "pan115-storage",
	}}, nil
}

func TestIMBotWebhookEndToEndSubscribeFlow(t *testing.T) {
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

	var mu sync.Mutex
	var sentMsgs []map[string]any
	msgSignal := make(chan struct{}, 8)
	tgMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			raw, _ := io.ReadAll(r.Body)
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil {
				mu.Lock()
				sentMsgs = append(sentMsgs, payload)
				mu.Unlock()
				select {
				case msgSignal <- struct{}{}:
				default:
				}
			}
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgMock.Close()

	authSvc := auth.NewService(d.DB, cfg)
	adminUser, err := authSvc.CreateUser(ctx, "imadmin", "AdminPass123!", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := authSvc.CreateUser(ctx, "imviewer", "ViewerPass123!", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "imadmin", "AdminPass123!", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	_, viewerTok, err := authSvc.Authenticate(ctx, "imviewer", "ViewerPass123!", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := d.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib_m', '电影', 'movie', '["/tmp/m"]', ?, ?)`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(d.DB, bus)
	rec := kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{Resolver: imE2EMockResolver{}})
	guard := delivery.NewGuard(delivery.GuardOptions{AllowedLANHosts: func() []string { return []string{"127.0.0.1", "localhost"} }})
	botMgr := bot.NewManager(bot.Deps{
		DB:         d.DB,
		Cfg:        cfg,
		Auth:       authSvc,
		Discover:   imE2EMockDiscover{},
		WorkGraph:  wg,
		Reconciler: rec,
		EventBus:   bus,
		Guard:      guard,
	})
	defer botMgr.Shutdown()

	srv := NewServer(Deps{
		DB:         d.DB,
		Cfg:        cfg,
		Auth:       authSvc,
		WorkGraph:  wg,
		Reconciler: rec,
		EventBus:   bus,
		Bots:       botMgr,
		Events:     telemetry.NewEventStore(d.DB, nil),
	})

	doAuthJSON := func(tok, method, path string, body any) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr
	}

	// 1. Admin creates a Telegram webhook bot.
	const whSecret = "e2e-tg-webhook-secret"
	createRR := doAuthJSON(adminTok, http.MethodPost, "/api/v1/im/bots", map[string]any{
		"name":      "E2E-TG",
		"platform":  "telegram",
		"transport": "webhook",
		"credentials": map[string]any{
			"bot_token":      "123:E2E_TOKEN",
			"webhook_secret": whSecret,
			"api_base":       tgMock.URL,
		},
		"settings": map[string]any{
			"default_autonomy_mode": "manual",
		},
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("create bot failed: %d %s", createRR.Code, createRR.Body.String())
	}
	var createResp struct {
		Bot bot.BotView `json:"bot"`
	}
	_ = json.Unmarshal(createRR.Body.Bytes(), &createResp)
	if createResp.Bot.WebhookPath == "" {
		t.Fatalf("expected non-empty webhook_path: %+v", createResp.Bot)
	}

	// 2. Bind-code RBAC & target user validation:
	// 2a. Non-admin viewer cannot generate a bind code for another user (403).
	if rr := doAuthJSON(viewerTok, http.MethodPost, "/api/v1/im/bind-code", map[string]any{"user_id": adminUser.ID}); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer bind-code for admin expected 403, got %d %s", rr.Code, rr.Body.String())
	}
	// 2b. Admin specifying nonexistent user gets 404.
	if rr := doAuthJSON(adminTok, http.MethodPost, "/api/v1/im/bind-code", map[string]any{"user_id": "usr_nonexistent"}); rr.Code != http.StatusNotFound {
		t.Fatalf("admin bind-code for missing user expected 404, got %d %s", rr.Code, rr.Body.String())
	}
	// 2c. Admin generates a 6-digit bind code on behalf of viewer.
	codeRR := doAuthJSON(adminTok, http.MethodPost, "/api/v1/im/bind-code", map[string]any{"user_id": viewer.ID})
	if codeRR.Code != http.StatusOK {
		t.Fatalf("create bind-code failed: %d %s", codeRR.Code, codeRR.Body.String())
	}
	var bindCode bot.BindCodeView
	_ = json.Unmarshal(codeRR.Body.Bytes(), &bindCode)

	postTGWebhook := func(payload string) {
		req := httptest.NewRequest(http.MethodPost, createResp.Bot.WebhookPath, strings.NewReader(payload))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", whSecret)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("webhook POST failed: %d %s", rr.Code, rr.Body.String())
		}
		select {
		case <-msgSignal:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Telegram reply")
		}
	}

	// 3. Deliver /bind <code> over signed webhook -> verify my-bindings has viewer bound.
	postTGWebhook(`{"update_id":1,"message":{"message_id":1,"from":{"id":777,"first_name":"Viewer"},"chat":{"id":777,"type":"private"},"text":"/bind ` + bindCode.Code + `"}}`)

	myBindsRR := doAuthJSON(viewerTok, http.MethodGet, "/api/v1/im/my-bindings", nil)
	if myBindsRR.Code != http.StatusOK {
		t.Fatalf("GET /im/my-bindings failed: %d", myBindsRR.Code)
	}
	var myBinds struct {
		Items []bot.BindingView `json:"items"`
	}
	_ = json.Unmarshal(myBindsRR.Body.Bytes(), &myBinds)
	if len(myBinds.Items) != 1 || myBinds.Items[0].YijieUserID != viewer.ID {
		t.Fatalf("expected viewer binding created, got %+v", myBinds.Items)
	}

	// 4. Deliver "沙丘2 4K" -> click Inline Keyboard button -> verify intent created for viewer.
	postTGWebhook(`{"update_id":2,"message":{"message_id":2,"from":{"id":777,"first_name":"Viewer"},"chat":{"id":777,"type":"private"},"text":"沙丘2 4K"}}`)

	mu.Lock()
	searchMsg := sentMsgs[len(sentMsgs)-1]
	mu.Unlock()
	rm, _ := searchMsg["reply_markup"].(map[string]any)
	kb, _ := rm["inline_keyboard"].([]any)
	firstRow, _ := kb[0].([]any)
	firstBtn, _ := firstRow[0].(map[string]any)
	subToken, _ := firstBtn["callback_data"].(string)
	if subToken == "" {
		t.Fatalf("expected callback_data button token on search reply: %+v", searchMsg)
	}

	postTGWebhook(`{"update_id":3,"callback_query":{"id":"cb-sub","from":{"id":777,"first_name":"Viewer"},"data":"` + subToken + `","message":{"message_id":2,"chat":{"id":777,"type":"private"}}}}`)

	intentsRR := doAuthJSON(viewerTok, http.MethodGet, "/api/v1/intents", nil)
	if intentsRR.Code != http.StatusOK {
		t.Fatalf("GET /intents failed: %d", intentsRR.Code)
	}
	var intResp struct {
		Items []workIntentView `json:"items"`
	}
	_ = json.Unmarshal(intentsRR.Body.Bytes(), &intResp)
	if len(intResp.Items) != 1 || intResp.Items[0].WorkTitle != "沙丘2" || intResp.Items[0].State != kernel.IntentStateAwaitingConfirm {
		t.Fatalf("expected 沙丘2 awaiting_confirm intent created via bot, got %+v", intResp.Items)
	}

	// 5. Viewer unbinds and admin deletes bot.
	if rr := doAuthJSON(viewerTok, http.MethodDelete, "/api/v1/im/my-bindings/"+myBinds.Items[0].ID, nil); rr.Code != http.StatusOK {
		t.Fatalf("unbind failed: %d", rr.Code)
	}
	if rr := doAuthJSON(adminTok, http.MethodDelete, "/api/v1/im/bots/"+createResp.Bot.ID, nil); rr.Code != http.StatusOK {
		t.Fatalf("delete bot failed: %d", rr.Code)
	}
}
