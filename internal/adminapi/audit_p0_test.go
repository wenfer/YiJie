package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/probe"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
)

func TestAuditP0BrowseDirsAllowsOrganizePerm(t *testing.T) {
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

	authSvc := auth.NewService(d.DB, cfg)
	if _, err := authSvc.CreateUser(ctx, "root", "secret123", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	orgRole, err := authSvc.CreateRole(ctx, auth.RoleInput{
		Name:        "整理专员",
		Permissions: []string{auth.PermAdminAccess, auth.PermAdminOrganize},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username: "organizer",
		Password: "secret123",
		RoleID:   orgRole.ID,
	}); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "organizer", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc})
	req := httptest.NewRequest("GET", "/api/v1/plugins/nonexistent/browse-dirs", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
		t.Fatalf("expected PermAdminOrganize user to pass RBAC on browse-dirs, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuditP0PlayerMissingLocal404MultiSourceAndFavoritePreservation(t *testing.T) {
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
	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)
	delEng := delivery.NewEngine(delivery.Options{DB: d.DB})

	admin, err := authSvc.CreateUser(ctx, "adminp0", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "adminp0", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	movieDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(movieDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}

	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Multi Source Movie",
		Year:          2025,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "54321"},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := "2026-12-08T08:00:00Z"
	missingFile := filepath.Join(movieDir, "deleted_on_disk.mp4")
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, work_id, type, title, runtime_ticks, created_at, updated_at)
		VALUES('mov-p0', ?, ?, 'Movie', 'Multi Source Movie', 6000000000, ?, ?)
	`, lib.ID, work.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, work_id, source_kind, file_path, kind, container, video_codec, audio_codec, width, height, priority, health_state, created_at, updated_at)
		VALUES('src-local-missing', 'mov-p0', ?, ?, 'local', ?, 'local', 'mp4', 'h264', 'aac', 1920, 1080, 10, 'healthy', ?, ?)
	`, lib.ID, work.ID, missingFile, now, now)
	if err != nil {
		t.Fatal(err)
	}
	// Mount a second virtual cloud source directly on the same Work (without item_id).
	_, err = wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "fid-4k-hdr",
		Priority:   20,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			VideoCodec: "hevc",
			Width:      3840,
			Height:     2160,
			Resolution: "2160p",
			HDR:        "HDR10",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate user favoriting and watching from another client/Discover in user_work_state (no user_item_data row yet).
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:        admin.ID,
		WorkID:        work.ID,
		PositionTicks: 1200_000_000, // 120s
		IsFavorite:    true,
		LastPlayedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Events: events,
		WorkGraph: wg, Delivery: delEng,
	})

	// 1. Missing local file must return 404 (never 200 empty body).
	streamReq := httptest.NewRequest("GET", "/api/v1/player/items/mov-p0/stream?source_id=src-local-missing", nil)
	streamReq.Header.Set("Authorization", "Bearer "+adminTok)
	streamRec := httptest.NewRecorder()
	srv.ServeHTTP(streamRec, streamReq)
	if streamRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing local file, got %d", streamRec.Code)
	}

	// 2. Player session must include BOTH work sources (local + cross-work virtual) and fallback resume_sec from user_work_state.
	sessReq := httptest.NewRequest("POST", "/api/v1/player/items/mov-p0/session", bytes.NewBufferString(`{}`))
	sessReq.Header.Set("Authorization", "Bearer "+adminTok)
	sessRec := httptest.NewRecorder()
	srv.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session failed: %d %s", sessRec.Code, sessRec.Body.String())
	}
	var sessBody struct {
		ResumeSec float64          `json:"resume_sec"`
		Sources   []map[string]any `json:"sources"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sessBody); err != nil {
		t.Fatal(err)
	}
	if sessBody.ResumeSec < 119 || sessBody.ResumeSec > 121 {
		t.Fatalf("expected resume_sec fallback ~120s from user_work_state, got %v", sessBody.ResumeSec)
	}
	if len(sessBody.Sources) != 2 {
		t.Fatalf("expected 2 sources (local + work virtual), got %d: %+v", len(sessBody.Sources), sessBody.Sources)
	}
	foundVirtual := false
	for _, src := range sessBody.Sources {
		if src["source_kind"] == "virtual" && src["provider_id"] == "pan115" {
			foundVirtual = true
			if src["resolution"] != "2160p" || src["hdr"] != true || src["health_state"] != "healthy" {
				t.Fatalf("unexpected virtual source metadata: %+v", src)
			}
		}
	}
	if !foundVirtual {
		t.Fatalf("expected pan115 virtual source in player session sources: %+v", sessBody.Sources)
	}

	// 3. Updating playback progress must NOT wipe user_work_state.is_favorite = true.
	srv.updatePlayerUserProgressLocked(ctx, admin.ID, "mov-p0", 2400_000_000, false)
	ws, err := wg.GetUserWorkState(ctx, admin.ID, work.ID)
	if err != nil || ws == nil {
		t.Fatalf("GetUserWorkState: %v", err)
	}
	if !ws.IsFavorite {
		t.Fatalf("expected user_work_state.is_favorite to remain true after playback progress update")
	}
	var itemFav int
	if err := d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = ? AND item_id = 'mov-p0'`, admin.ID).Scan(&itemFav); err != nil {
		t.Fatalf("query user_item_data: %v", err)
	}
	if itemFav != 1 {
		t.Fatalf("expected user_item_data.is_favorite=1 synced from WorkGraph, got %d", itemFav)
	}
}

func TestAuditP0DiscoverDetailAcceptsPluginProvider(t *testing.T) {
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
	scrSvc := scraper.NewService(d.DB, cfg, events, nil)
	discSvc := discover.NewService(d.DB, cfg, scrSvc)
	if _, err := authSvc.CreateUser(ctx, "root", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "root", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Scr: scrSvc, Discover: discSvc, Events: events})

	// plugin:<id> provider with non-numeric ID must pass HTTP handler validation (not 400).
	req := httptest.NewRequest("GET", "/api/v1/discover/detail/plugin:bangumi-v2/tv/bgm-12345", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code == http.StatusBadRequest {
		t.Fatalf("expected plugin:* provider to pass validation, got 400: %s", rec.Body.String())
	}

	// Unknown non-plugin provider must still be rejected with 400.
	badReq := httptest.NewRequest("GET", "/api/v1/discover/detail/unknown/movie/123", nil)
	badReq.Header.Set("Authorization", "Bearer "+tok)
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), "不支持的数据源") {
		t.Fatalf("expected 400 for unknown provider, got %d %s", badRec.Code, badRec.Body.String())
	}
}

func TestAuditLiveQASetupWizardLibraryEmptyJSONAndProbeOS(t *testing.T) {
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
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Events: events})

	// 1. Verify probe.DetectSystem reports real runtime.GOOS (not hardcoded "linux").
	rep := probe.DetectSystem(ctx, "", "")
	if rep.OS != runtime.GOOS {
		t.Fatalf("expected SystemProbeReport.OS=%q, got %q", runtime.GOOS, rep.OS)
	}

	// 2. Complete setup with media_path (omitting library_name/type) -> must auto-create default "电影" library.
	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	setupBody, _ := json.Marshal(map[string]any{
		"language":   "zh-CN",
		"username":   "qaadmin",
		"password":   "secret123",
		"media_path": mediaDir,
	})
	setupReq := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(setupBody))
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup/complete failed: %d %s", setupRec.Code, setupRec.Body.String())
	}
	var setupOut struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupOut)

	libs, err := libSvc.ListLibraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 1 || libs[0].Name != "电影" || libs[0].Type != library.TypeMovie {
		t.Fatalf("expected auto-created default movie library '电影', got %+v", libs)
	}

	// 3. Delete the library and verify GET /api/v1/libraries returns literal JSON [] (never null).
	if err := libSvc.DeleteLibrary(ctx, libs[0].ID); err != nil {
		t.Fatal(err)
	}
	listReq := httptest.NewRequest("GET", "/api/v1/libraries", nil)
	listReq.Header.Set("Authorization", "Bearer "+setupOut.Token)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/libraries failed: %d %s", listRec.Code, listRec.Body.String())
	}
	if strings.TrimSpace(listRec.Body.String()) != "[]" {
		t.Fatalf("expected literal [] for empty libraries list, got %q", listRec.Body.String())
	}
}
