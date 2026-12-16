package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
)

func setupBotTestDB(t *testing.T) (*config.Manager, *db.DB) {
	t.Helper()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return cfgMgr, database
}

type mockDiscoverSearcher struct {
	items []discover.DiscoverCard
}

func (m *mockDiscoverSearcher) Search(_ context.Context, _ discover.UserScope, q discover.SearchQuery) (*discover.SearchResponse, error) {
	var out []discover.DiscoverCard
	for _, it := range m.items {
		if strings.Contains(strings.ToLower(it.Title), strings.ToLower(q.Q)) {
			out = append(out, it)
		}
	}
	return &discover.SearchResponse{Items: out, TotalResults: len(out)}, nil
}

type mockResolver struct {
	cands []kernel.Candidate
}

func (m *mockResolver) ResolveCandidates(_ context.Context, _ kernel.ResolveRequest) ([]kernel.Candidate, error) {
	return m.cands, nil
}

type mockTransfer struct {
	mu       sync.Mutex
	canceled []string
}

func (m *mockTransfer) SubmitTransfer(_ context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	return &kernel.TransferSubmitResult{
		TransferPluginID: "pan115-storage",
		ExternalTaskID:   "ext-tr-" + req.WorkID,
		TargetProviderID: "pan115-storage",
		ImmediateSource: &kernel.TransferMountedAsset{
			ProviderID: "pan115-storage",
			SourceKind: kernel.SourceKindVirtual,
			RemoteRef:  "pc-dune-4k",
			FilePath:   "virtual://pan115-storage/pc-dune-4k",
			TechProfile: kernel.TechProfile{
				Resolution: "2160p",
				VideoCodec: "hevc",
			},
		},
	}, nil
}

func (m *mockTransfer) GetTransferStatus(_ context.Context, _, _ string) (*kernel.TransferStatusResult, error) {
	return &kernel.TransferStatusResult{State: kernel.AcqStateCompleted, ProgressPct: 100}, nil
}

func (m *mockTransfer) CancelTransfer(_ context.Context, _, externalTaskID string) error {
	m.mu.Lock()
	m.canceled = append(m.canceled, externalTaskID)
	m.mu.Unlock()
	return nil
}

func TestRouterEndToEndSubscribeConfirmListCancelAndRBAC(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupBotTestDB(t)
	authSvc := auth.NewService(database.DB, cfgMgr)
	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(database.DB, bus)
	rec := kernel.NewReconciler(database.DB, wg, bus, kernel.ReconcilerConfig{
		Resolver: &mockResolver{cands: []kernel.Candidate{
			{
				CandidateID:      "cand-1080",
				ResolverPluginID: "res-1",
				Title:            "沙丘2 1080p",
				Resolution:       "1080p",
				Codec:            "h264",
				Confidence:       0.75, // Below auto threshold -> pauses in awaiting_confirm unless auto chooses
				ResourceToken:    "magnet:?xt=urn:btih:111",
				ProviderHint:     "pan115-storage",
			},
			{
				CandidateID:      "cand-4k",
				ResolverPluginID: "res-1",
				Title:            "沙丘2 2160p DV",
				Resolution:       "2160p",
				Codec:            "hevc",
				HDR:              "dv",
				Confidence:       0.72,
				ResourceToken:    "magnet:?xt=urn:btih:222",
				ProviderHint:     "pan115-storage",
			},
		}},
		Transfer: &mockTransfer{},
	})

	// Create two libraries so we can verify /lib library isolation for regular users.
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := database.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib_movies', '电影库', 'movie', '["/tmp/movies"]', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib_secret', '私密库', 'movie', '["/tmp/secret"]', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}

	adminUser, err := authSvc.CreateUser(ctx, "admin1", "AdminPass123!", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	memberUser, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "kid",
		Password:          "KidPass123!",
		Role:              auth.RoleUser,
		AllowAllLibraries: boolPtr(false),
		AllowedLibraryIDs: []string{"lib_movies"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mount a playable work in lib_secret vs lib_movies.
	wAllowed, _ := wg.UpsertWork(ctx, kernel.UpsertWorkInput{Kind: kernel.WorkKindMovie, Title: "奥本海默", Year: 2023})
	wHidden, _ := wg.UpsertWork(ctx, kernel.UpsertWorkInput{Kind: kernel.WorkKindMovie, Title: "奥本海默幕后", Year: 2023})
	_, _ = wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID: wAllowed.ID, LibraryID: "lib_movies", ProviderID: "local", SourceKind: kernel.SourceKindLocal,
		RemoteRef: "/tmp/movies/oppenheimer.mkv", TechProfile: kernel.TechProfile{Resolution: "2160p"},
	})
	_, _ = wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID: wHidden.ID, LibraryID: "lib_secret", ProviderID: "local", SourceKind: kernel.SourceKindLocal,
		RemoteRef: "/tmp/secret/behind.mkv",
	})

	store := NewStore(database.DB, cfgMgr)
	disc := &mockDiscoverSearcher{items: []discover.DiscoverCard{
		{CanonicalKey: "tmdb:693134", Provider: "tmdb", MediaType: "movie", TMDBID: "693134", Title: "沙丘2", Year: 2024, Rating: 8.4},
		{CanonicalKey: "tmdb:999999", Provider: "tmdb", MediaType: "tv", TMDBID: "999999", Title: "庆余年", Year: 2024, Rating: 8.0},
	}}
	router := NewCommandRouter(store, Deps{
		DB:         database.DB,
		Cfg:        cfgMgr,
		Auth:       authSvc,
		Discover:   disc,
		WorkGraph:  wg,
		Reconciler: rec,
		EventBus:   bus,
	})

	// Create a Telegram bot configured for manual confirmation first so we exercise awaiting_confirm -> confirm!
	botView, err := store.CreateBot(ctx, CreateBotInput{
		Name:        "TestBot",
		Platform:    PlatformTelegram,
		Transport:   TransportLongPoll,
		Credentials: BotCredentials{BotToken: "123:ABC"},
		Settings: BotSettings{
			DefaultAutonomyMode:    "manual",
			DefaultTargetLibraryID: "lib_movies",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	botRec, err := store.getBotRecord(ctx, botView.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unbound user is rejected.
	rep := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", ExternalChatID: "tg-kid", Text: "沙丘2"})
	if rep == nil || !strings.Contains(rep.Title, "尚未绑定") {
		t.Fatalf("expected unbound user rejection, got %+v", rep)
	}

	// 2. Bind regular member via 6-digit bind code.
	bc, err := store.CreateBindCode(memberUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	rep = router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", ExternalChatID: "tg-kid", ExternalName: "Kid", Text: "/bind " + bc.Code})
	if rep == nil || !strings.Contains(rep.Title, "绑定成功") {
		t.Fatalf("expected bind success, got %+v", rep)
	}

	// 3. Regular user cannot run /status (admin only) and /lib only shows allowed library.
	repStatus := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "/status"})
	if repStatus == nil || !strings.Contains(repStatus.Title, "权限不足") {
		t.Fatalf("expected /status permission denied for member, got %+v", repStatus)
	}
	repLib := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "/lib 奥本海默"})
	if repLib == nil || !strings.Contains(repLib.Body, "奥本海默") || strings.Contains(repLib.Body, "幕后") {
		t.Fatalf("expected /lib library isolation, got %+v", repLib)
	}

	// 4. Plain-text search returns Top results with subscribe button.
	repSearch := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "沙丘2"})
	if repSearch == nil || len(repSearch.Buttons) == 0 || !strings.Contains(repSearch.Body, "《沙丘2》") {
		t.Fatalf("unexpected search reply: %+v", repSearch)
	}

	// 5. Reply "1" (numeric shortcut) triggers subscribe -> pauses in awaiting_confirm -> presents candidate buttons!
	repSub := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "1"})
	if repSub == nil || !strings.Contains(repSub.Title, "请确认入库片源") || len(repSub.Buttons) == 0 {
		t.Fatalf("expected awaiting_confirm candidate card, got %+v", repSub)
	}
	var confirm4KTok string
	for _, row := range repSub.Buttons {
		for _, btn := range row {
			if btn.Label == "选第 2 项" {
				confirm4KTok = btn.Token
			}
		}
	}
	if confirm4KTok == "" {
		t.Fatalf("missing candidate #2 button: %+v", repSub.Buttons)
	}

	// 6. Clicking button 2 confirms candidate -> completes acquisition & mounts media_source!
	// First verify a forwarded callback with a mismatched ExternalChatID (e.g. group chat) is rejected cleanly.
	repForwarded := router.HandleIncoming(ctx, *botRec, IncomingEvent{
		BotID:          botRec.ID,
		ExternalUserID: "tg-kid",
		ExternalChatID: "oc_group_forwarded",
		ActionToken:    confirm4KTok,
		CallbackID:     "cb-fwd",
	})
	if repForwarded == nil || !strings.Contains(repForwarded.Title, "仅支持私聊操作") {
		t.Fatalf("expected forwarded card callback from different chat_id to be rejected, got %+v", repForwarded)
	}

	repConfirm := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", ExternalChatID: "tg-kid", ActionToken: confirm4KTok, CallbackID: "cb-1"})
	if repConfirm == nil || repConfirm.CallbackID != "cb-1" || !strings.Contains(repConfirm.Title, "已入库") {
		t.Fatalf("expected confirmed acquisition completion, got %+v", repConfirm)
	}

	// 7. Search with season hint "庆余年 第2季" -> /list -> /cancel 1.
	repTV := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "/sub 庆余年 第2季"})
	if repTV == nil || !strings.Contains(repTV.Title, "第 2 季") || len(repTV.Buttons) == 0 {
		t.Fatalf("expected season search reply, got %+v", repTV)
	}
	_ = router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", ActionToken: repTV.Buttons[0][0].Token})

	repList := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "/list"})
	if repList == nil || !strings.Contains(repList.Body, "庆余年") {
		t.Fatalf("expected 庆余年 in /list, got %+v", repList)
	}
	repCancel := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-kid", Text: "/cancel 1"})
	if repCancel == nil || !strings.Contains(repCancel.Title, "已取消待入库") {
		t.Fatalf("expected cancel confirmation, got %+v", repCancel)
	}

	// 8. Bind admin and verify /status succeeds.
	bcAdm, _ := store.CreateBindCode(adminUser.ID)
	_ = router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-admin", Text: "/bind " + bcAdm.Code})
	repAdmStatus := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-admin", Text: "/status"})
	if repAdmStatus == nil || !strings.Contains(repAdmStatus.Title, "YiJie 运行状态") {
		t.Fatalf("expected admin /status reply, got %+v", repAdmStatus)
	}

	// 9. Natural-language quality hint parsing ("沙丘2 4K") selects a matching 4K QualityProfile on the created WorkIntent.
	if q, s, qh := parseSearchHints("庆余年 第2季 1080p"); q != "庆余年" || s != 2 || qh != "1080P" {
		t.Fatalf("unexpected parseSearchHints result: q=%q s=%d qh=%q", q, s, qh)
	}
	rep4KSearch := router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-admin", Text: "沙丘2 4K"})
	if rep4KSearch == nil || !strings.Contains(rep4KSearch.Title, "4K") || len(rep4KSearch.Buttons) == 0 {
		t.Fatalf("expected 4K hint in search title, got %+v", rep4KSearch)
	}
	_ = router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-admin", ActionToken: rep4KSearch.Buttons[0][0].Token})
	admIntents, err := rec.ListIntents(ctx, kernel.ListIntentsFilter{UserID: adminUser.ID, Limit: 5})
	if err != nil || len(admIntents) == 0 {
		t.Fatalf("expected admin intent created via 4K bot search, err=%v", err)
	}
	if admIntents[0].QualityProfileID != "uhd_hdr" {
		t.Fatalf("expected uhd_hdr quality profile selected by 4K hint, got %q", admIntents[0].QualityProfileID)
	}

	// 10. Rate limit enforcement after burst.
	var lastRateRep *ReplyMessage
	for i := 0; i < 20; i++ {
		lastRateRep = router.HandleIncoming(ctx, *botRec, IncomingEvent{BotID: botRec.ID, ExternalUserID: "tg-admin", Text: "/whoami"})
	}
	if lastRateRep == nil || !strings.Contains(lastRateRep.Title, "操作过于频繁") {
		t.Fatalf("expected rate limit response after burst, got %+v", lastRateRep)
	}
}

func TestManagerEventBusPushesInteractiveNotificationToBoundUser(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfgMgr, database := setupBotTestDB(t)
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	var sentText string
	var mu sync.Mutex
	sentDone := make(chan struct{}, 1)
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			mu.Lock()
			sentText = string(buf[:n])
			mu.Unlock()
			select {
			case sentDone <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgSrv.Close()

	authSvc := auth.NewService(database.DB, cfgMgr)
	user, _ := authSvc.CreateUser(ctx, "bob", "BobPass123!", auth.RoleUser)
	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(database.DB, bus)
	rec := kernel.NewReconciler(database.DB, wg, bus, kernel.ReconcilerConfig{})
	guard := delivery.NewGuard(delivery.GuardOptions{AllowedLANHosts: func() []string { return []string{"127.0.0.1"} }})

	mgr := NewManager(Deps{
		DB:         database.DB,
		Cfg:        cfgMgr,
		Auth:       authSvc,
		WorkGraph:  wg,
		Reconciler: rec,
		EventBus:   bus,
		Guard:      guard,
	})
	botView, err := mgr.CreateBot(ctx, CreateBotInput{
		Name:      "PushBot",
		Platform:  PlatformTelegram,
		Transport: TransportWebhook,
		Credentials: BotCredentials{
			BotToken: "999:PUSH",
			APIBase:  tgSrv.URL,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Store().UpsertBinding(ctx, botView.ID, PlatformTelegram, "tg-bob", "tg-bob", "Bob", user.ID); err != nil {
		t.Fatal(err)
	}

	stop := mgr.StartEventListener(ctx)
	defer stop()

	work, _ := wg.UpsertWork(ctx, kernel.UpsertWorkInput{Kind: kernel.WorkKindMovie, Title: "银翼杀手2049", Year: 2017})
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:     user.ID,
		WorkID:     work.ID,
		IntentType: kernel.IntentWant,
	})
	if err != nil {
		t.Fatal(err)
	}
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: intent.ID,
		UserID:   user.ID,
		WorkID:   work.ID,
		State:    kernel.IntentStateFulfilled,
		Reason:   "4K HDR 已挂载",
	})

	select {
	case <-sentDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for EventBus notification push to bound bot user")
	}

	mu.Lock()
	if !strings.Contains(sentText, "银翼杀手2049") || !strings.Contains(sentText, "tg-bob") {
		mu.Unlock()
		t.Fatalf("unexpected pushed Telegram message: %s", sentText)
	}
	mu.Unlock()

	// Regression: suppressing push for (botID, intentID) skips duplicate EventBus echo for direct bot reply,
	// while expired suppression resumes normal background EventBus pushes.
	mgr.Store().SuppressIntentPush(botView.ID, intent.ID)
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: intent.ID,
		UserID:   user.ID,
		WorkID:   work.ID,
		State:    kernel.IntentStateFulfilled,
		Reason:   "Suppressed echo",
	})
	select {
	case <-sentDone:
		t.Fatalf("expected EventBus push to be suppressed right after direct bot reply")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestUnifiedChannelPushTargetEventsAndInteractiveToggle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfgMgr, database := setupBotTestDB(t)
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	var mu sync.Mutex
	var getMeCalls int
	var sentMessages []string
	sentDone := make(chan struct{}, 16)
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			mu.Lock()
			getMeCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":123,"is_bot":true,"username":"yijie_test_bot"}}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			mu.Lock()
			sentMessages = append(sentMessages, string(buf[:n]))
			mu.Unlock()
			select {
			case sentDone <- struct{}{}:
			default:
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer tgSrv.Close()

	authSvc := auth.NewService(database.DB, cfgMgr)
	user, _ := authSvc.CreateUser(ctx, "alice", "AlicePass123!", auth.RoleUser)
	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(database.DB, bus)
	rec := kernel.NewReconciler(database.DB, wg, bus, kernel.ReconcilerConfig{})
	guard := delivery.NewGuard(delivery.GuardOptions{AllowedLANHosts: func() []string { return []string{"127.0.0.1"} }})

	mgr := NewManager(Deps{
		DB:         database.DB,
		Cfg:        cfgMgr,
		Auth:       authSvc,
		WorkGraph:  wg,
		Reconciler: rec,
		EventBus:   bus,
		Guard:      guard,
	})
	defer mgr.Shutdown()

	botView, err := mgr.CreateBot(ctx, CreateBotInput{
		Name:     "UnifiedTG",
		Platform: PlatformTelegram,
		Credentials: BotCredentials{
			BotToken: "111:UNIFIED",
			APIBase:  tgSrv.URL,
		},
		Settings: BotSettings{
			EnableEventPush:   boolPtr(true),
			PushEvents:        []string{EventSourceMounted, EventIntentFulfilled},
			PushTarget:        "-100999888",
			EnableInteractive: boolPtr(false),
		},
	})
	if err != nil {
		t.Fatalf("CreateBot unified failed: %v", err)
	}
	if botView.WebhookPath != "" {
		t.Fatalf("expected empty WebhookPath when interactive disabled, got %q", botView.WebhookPath)
	}

	stop := mgr.StartEventListener(ctx)
	defer stop()

	work, _ := wg.UpsertWork(ctx, kernel.UpsertWorkInput{Kind: kernel.WorkKindMovie, Title: "奥本海默", Year: 2023})

	// 1. TopicSourceMounted pushes directly to PushTarget without any bound user.
	bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
		SourceID:   "src-opp",
		WorkID:     work.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
	})
	select {
	case <-sentDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for TopicSourceMounted push to PushTarget")
	}

	// 2. Unsubscribed intent.failed does NOT push; subscribed intent.fulfilled pushes once even if bound user shares same chat_id.
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:     user.ID,
		WorkID:     work.ID,
		IntentType: kernel.IntentWant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Store().UpsertBinding(ctx, botView.ID, PlatformTelegram, "-100999888", "-100999888", "Alice", user.ID); err != nil {
		t.Fatal(err)
	}
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: intent.ID,
		UserID:   user.ID,
		WorkID:   work.ID,
		State:    kernel.IntentStateFailed,
		Reason:   "ignored failure",
	})
	select {
	case <-sentDone:
		t.Fatalf("expected unsubscribed intent.failed not to push")
	case <-time.After(150 * time.Millisecond):
	}

	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: intent.ID,
		UserID:   user.ID,
		WorkID:   work.ID,
		State:    kernel.IntentStateFulfilled,
		Reason:   "4K 已就绪",
	})
	select {
	case <-sentDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for intent.fulfilled push")
	}
	select {
	case <-sentDone:
		t.Fatalf("expected deduplicated single send when bound user shares PushTarget")
	case <-time.After(150 * time.Millisecond):
	}

	// 3. TestBot verifies getMe and pushes test notification to PushTarget.
	if err := mgr.TestBot(ctx, botView.ID); err != nil {
		t.Fatalf("TestBot failed: %v", err)
	}

	mu.Lock()
	gotGetMe := getMeCalls
	msgs := append([]string(nil), sentMessages...)
	mu.Unlock()
	if gotGetMe != 1 {
		t.Fatalf("expected 1 getMe call from TestBot, got %d", gotGetMe)
	}
	if len(msgs) != 3 ||
		!strings.Contains(msgs[0], "奥本海默") || !strings.Contains(msgs[0], "-100999888") ||
		!strings.Contains(msgs[1], "已入库可播") ||
		!strings.Contains(msgs[2], "YiJie 通知测试") {
		t.Fatalf("unexpected sent messages: %#v", msgs)
	}

	// 4. Router blocks interactive commands when EnableInteractive=false, while /bind and /whoami still work.
	botRec, err := mgr.Store().getBotRecord(ctx, botView.ID)
	if err != nil {
		t.Fatal(err)
	}
	repSub := mgr.Router().HandleIncoming(ctx, *botRec, IncomingEvent{
		BotID:          botRec.ID,
		ExternalUserID: "-100999888",
		ExternalChatID: "-100999888",
		Text:           "/sub 奥本海默",
	})
	if repSub == nil || !strings.Contains(repSub.Title, "未开启消息机器人") {
		t.Fatalf("expected interactive disabled reply, got %+v", repSub)
	}
	repWho := mgr.Router().HandleIncoming(ctx, *botRec, IncomingEvent{
		BotID:          botRec.ID,
		ExternalUserID: "-100999888",
		ExternalChatID: "-100999888",
		Text:           "/whoami",
	})
	if repWho == nil || !strings.Contains(repWho.Body, "alice") {
		t.Fatalf("expected /whoami to work when interactive disabled, got %+v", repWho)
	}

	bc, err := mgr.CreateBindCode(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	repBind := mgr.Router().HandleIncoming(ctx, *botRec, IncomingEvent{
		BotID:          botRec.ID,
		ExternalUserID: "tg-new-user",
		ExternalChatID: "tg-new-user",
		Text:           "/bind " + bc.Code,
	})
	if repBind == nil || !strings.Contains(repBind.Title, "绑定成功") {
		t.Fatalf("expected /bind to work when interactive disabled, got %+v", repBind)
	}
}

func boolPtr(b bool) *bool { return &b }
