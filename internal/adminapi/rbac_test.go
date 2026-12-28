package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/telemetry"
)

func TestRoleCRUDAndDelegatedPermissionEnforcement(t *testing.T) {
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

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Events: events,
	})

	if _, err := authSvc.CreateUser(ctx, "root", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "root", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	// Create delegated manager user via API
	createUserBody, _ := json.Marshal(map[string]any{
		"username": "mediaops",
		"password": "ops12345",
		"role_id":  "manager",
		"remark":   "片库运维",
	})
	req := httptest.NewRequest("POST", "/api/v1/users", bytes.NewReader(createUserBody))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create manager user failed: %d %s", rec.Code, rec.Body.String())
	}
	var opsUser auth.User
	_ = json.Unmarshal(rec.Body.Bytes(), &opsUser)

	// Manager logs into Web Admin via /api/v1/auth/login -> succeeds!
	loginBody, _ := json.Marshal(map[string]any{"username": "mediaops", "password": "ops12345"})
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBody))
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("manager login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginRes)

	// Manager can access /api/v1/libraries (admin.libraries) -> 200
	libReq := httptest.NewRequest("GET", "/api/v1/libraries", nil)
	libReq.Header.Set("Authorization", "Bearer "+loginRes.Token)
	libRec := httptest.NewRecorder()
	srv.ServeHTTP(libRec, libReq)
	if libRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/v1/libraries for manager, got %d %s", libRec.Code, libRec.Body.String())
	}

	// Manager has domain ops perms (libraries/organize/playback) -> 200 on those scoped settings & delivery cache
	for _, path := range []string{
		"/api/v1/scrape/settings",
		"/api/v1/transcode/settings",
		"/api/v1/organize/settings",
		"/api/v1/delivery/cache",
		"/api/v1/system/media-dirs",
	} {
		okReq := httptest.NewRequest("GET", path, nil)
		okReq.Header.Set("Authorization", "Bearer "+loginRes.Token)
		okRec := httptest.NewRecorder()
		srv.ServeHTTP(okRec, okReq)
		if okRec.Code != http.StatusOK {
			t.Fatalf("expected 200 on %s for manager, got %d (%s)", path, okRec.Code, okRec.Body.String())
		}
	}

	// Manager lacks admin.users, admin.plugins, admin.settings -> 403
	for _, path := range []string{"/api/v1/users", "/api/v1/plugins/settings", "/api/v1/system/settings"} {
		forbidReq := httptest.NewRequest("GET", path, nil)
		forbidReq.Header.Set("Authorization", "Bearer "+loginRes.Token)
		forbidRec := httptest.NewRecorder()
		srv.ServeHTTP(forbidRec, forbidReq)
		if forbidRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for manager, got %d", path, forbidRec.Code)
		}
	}

	// Single-domain role (admin.libraries only) must be isolated from other domain settings
	libOnlyBody, _ := json.Marshal(map[string]any{
		"name":        "仅片库专员",
		"description": "仅管理媒体库与刮削",
		"permissions": []string{auth.PermAdminLibraries},
	})
	libOnlyRoleReq := httptest.NewRequest("POST", "/api/v1/roles", bytes.NewReader(libOnlyBody))
	libOnlyRoleReq.Header.Set("Authorization", "Bearer "+adminTok)
	libOnlyRoleRec := httptest.NewRecorder()
	srv.ServeHTTP(libOnlyRoleRec, libOnlyRoleReq)
	if libOnlyRoleRec.Code != http.StatusCreated {
		t.Fatalf("create lib-only role failed: %d %s", libOnlyRoleRec.Code, libOnlyRoleRec.Body.String())
	}
	var libOnlyRole auth.RoleDef
	_ = json.Unmarshal(libOnlyRoleRec.Body.Bytes(), &libOnlyRole)
	libUserBody, _ := json.Marshal(map[string]any{
		"username": "libonly",
		"password": "lib12345",
		"role_id":  libOnlyRole.ID,
	})
	libUserReq := httptest.NewRequest("POST", "/api/v1/users", bytes.NewReader(libUserBody))
	libUserReq.Header.Set("Authorization", "Bearer "+adminTok)
	libUserRec := httptest.NewRecorder()
	srv.ServeHTTP(libUserRec, libUserReq)
	if libUserRec.Code != http.StatusCreated {
		t.Fatalf("create lib-only user failed: %d %s", libUserRec.Code, libUserRec.Body.String())
	}
	libLoginBody, _ := json.Marshal(map[string]any{"username": "libonly", "password": "lib12345"})
	libLoginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(libLoginBody))
	libLoginRec := httptest.NewRecorder()
	srv.ServeHTTP(libLoginRec, libLoginReq)
	if libLoginRec.Code != http.StatusOK {
		t.Fatalf("lib-only login failed: %d %s", libLoginRec.Code, libLoginRec.Body.String())
	}
	var libLoginRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(libLoginRec.Body.Bytes(), &libLoginRes)
	for _, path := range []string{"/api/v1/scrape/settings", "/api/v1/system/media-dirs"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+libLoginRes.Token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on %s for libonly, got %d (%s)", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/api/v1/transcode/settings", "/api/v1/plugins/settings", "/api/v1/organize/settings", "/api/v1/delivery/cache", "/api/v1/system/settings"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+libLoginRes.Token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for libonly, got %d", path, rec.Code)
		}
	}

	// Admin creates custom role -> updates user authz via PUT /api/v1/users/{id}
	roleBody, _ := json.Marshal(map[string]any{
		"name":        "设置审计员",
		"description": "只看设置",
		"permissions": []string{auth.PermAdminSettings},
	})
	roleReq := httptest.NewRequest("POST", "/api/v1/roles", bytes.NewReader(roleBody))
	roleReq.Header.Set("Authorization", "Bearer "+adminTok)
	roleRec := httptest.NewRecorder()
	srv.ServeHTTP(roleRec, roleReq)
	if roleRec.Code != http.StatusCreated {
		t.Fatalf("create role failed: %d %s", roleRec.Code, roleRec.Body.String())
	}
	var customRole auth.RoleDef
	_ = json.Unmarshal(roleRec.Body.Bytes(), &customRole)

	updBody, _ := json.Marshal(map[string]any{
		"role_id":             customRole.ID,
		"max_active_sessions": 2,
		"remark":              "已调岗",
	})
	updReq := httptest.NewRequest("PUT", "/api/v1/users/"+opsUser.ID, bytes.NewReader(updBody))
	updReq.Header.Set("Authorization", "Bearer "+adminTok)
	updRec := httptest.NewRecorder()
	srv.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update user authz failed: %d %s", updRec.Code, updRec.Body.String())
	}
	var updatedUser auth.User
	_ = json.Unmarshal(updRec.Body.Bytes(), &updatedUser)
	if updatedUser.RoleID != customRole.ID || updatedUser.MaxActiveSessions != 2 {
		t.Fatalf("unexpected updated user: %+v", updatedUser)
	}
}

func TestM1ToM3KernelRBACAndIntentOwnershipIsolation(t *testing.T) {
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
	sched := kernel.NewKernelScheduler(bus)
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:       "noop_job",
		Name:     "Noop",
		Interval: time.Minute,
		Run:      func(_ context.Context) error { return nil },
	})

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Events: events,
		EventBus: bus, Scheduler: sched,
	})

	adminUser, err := authSvc.CreateUser(ctx, "rbac_admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "rbac_admin", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	_, jfTok, err := authSvc.Authenticate(ctx, "rbac_admin", "pass1234", "jellyfin", auth.ClientInfo{ClientName: "Infuse"})
	if err != nil {
		t.Fatal(err)
	}

	// Create a viewer role with ONLY PermAdminAccess (can browse Cinema & own intents, NO Console ops permissions).
	viewerRole, err := authSvc.CreateRole(ctx, auth.RoleInput{
		Name:        "影院普通成员",
		Description: "仅观影与个人想看",
		Permissions: []string{auth.PermAdminAccess, auth.PermMediaPlay},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username: "cinema_viewer",
		Password: "pass1234",
		RoleID:   viewerRole.ID,
	}); err != nil {
		t.Fatal(err)
	}
	_, viewerTok, err := authSvc.Authenticate(ctx, "cinema_viewer", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(tok, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rdr)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr
	}

	// Seed intents owned by admin and by cinema_viewer.
	adminIntentRR := doReq(adminTok, http.MethodPost, "/api/v1/intents", map[string]any{
		"title": "Admin Movie", "kind": "movie", "tmdb_id": "1001", "intent_type": "want", "auto_reconcile": false,
	})
	if adminIntentRR.Code != http.StatusCreated {
		t.Fatalf("admin create intent failed: %d %s", adminIntentRR.Code, adminIntentRR.Body.String())
	}
	var adminIntResp struct {
		Intent workIntentView `json:"intent"`
		WorkID string         `json:"work_id"`
	}
	_ = json.Unmarshal(adminIntentRR.Body.Bytes(), &adminIntResp)

	viewerIntentRR := doReq(viewerTok, http.MethodPost, "/api/v1/intents", map[string]any{
		"title": "Viewer Movie", "kind": "movie", "tmdb_id": "1002", "intent_type": "want", "auto_reconcile": false,
	})
	if viewerIntentRR.Code != http.StatusCreated {
		t.Fatalf("viewer create intent failed: %d %s", viewerIntentRR.Code, viewerIntentRR.Body.String())
	}
	var viewerIntResp struct {
		Intent workIntentView `json:"intent"`
	}
	_ = json.Unmarshal(viewerIntentRR.Body.Bytes(), &viewerIntResp)

	// 1. Unauthenticated and Jellyfin tokens MUST receive 401 across all M1-M3 endpoints.
	allRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/intents"},
		{http.MethodPost, "/api/v1/intents"},
		{http.MethodPost, "/api/v1/intents/" + adminIntResp.Intent.ID + "/reconcile"},
		{http.MethodPost, "/api/v1/intents/" + adminIntResp.Intent.ID + "/confirm"},
		{http.MethodDelete, "/api/v1/intents/" + adminIntResp.Intent.ID},
		{http.MethodGet, "/api/v1/works"},
		{http.MethodGet, "/api/v1/works/" + adminIntResp.WorkID},
		{http.MethodGet, "/api/v1/acquisitions"},
		{http.MethodPost, "/api/v1/acquisitions/acq_missing/poll"},
		{http.MethodGet, "/api/v1/quality-profiles"},
		{http.MethodPost, "/api/v1/quality-profiles"},
		{http.MethodPut, "/api/v1/quality-profiles/balanced_1080p"},
		{http.MethodDelete, "/api/v1/quality-profiles/balanced_1080p"},
		{http.MethodGet, "/api/v1/virtual-mounts"},
		{http.MethodPost, "/api/v1/virtual-mounts"},
		{http.MethodDelete, "/api/v1/virtual-mounts/vm_missing"},
		{http.MethodPost, "/api/v1/virtual-mounts/vm_missing/sync"},
		{http.MethodGet, "/api/v1/delivery/traces"},
		{http.MethodGet, "/api/v1/collections"},
		{http.MethodGet, "/api/v1/system/scheduler"},
		{http.MethodPost, "/api/v1/system/scheduler/noop_job/run"},
		{http.MethodGet, "/api/v1/notifications/channels"},
		{http.MethodPost, "/api/v1/notifications/channels"},
		{http.MethodPut, "/api/v1/notifications/channels/nc_missing"},
		{http.MethodDelete, "/api/v1/notifications/channels/nc_missing"},
		{http.MethodPost, "/api/v1/notifications/channels/nc_missing/test"},
		{http.MethodPost, "/api/v1/enrichment/run"},
		{http.MethodGet, "/api/v1/im/bots"},
		{http.MethodPost, "/api/v1/im/bots"},
		{http.MethodPut, "/api/v1/im/bots/bot_missing"},
		{http.MethodDelete, "/api/v1/im/bots/bot_missing"},
		{http.MethodPost, "/api/v1/im/bots/bot_missing/test"},
		{http.MethodGet, "/api/v1/im/bindings"},
		{http.MethodDelete, "/api/v1/im/bindings/imb_missing"},
		{http.MethodPost, "/api/v1/im/bind-code"},
		{http.MethodGet, "/api/v1/im/my-bindings"},
		{http.MethodDelete, "/api/v1/im/my-bindings/imb_missing"},
	}
	for _, rt := range allRoutes {
		if rr := doReq("", rt.method, rt.path, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s: expected 401, got %d", rt.method, rt.path, rr.Code)
		}
		if rr := doReq(jfTok, rt.method, rt.path, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("jellyfin token %s %s: expected 401, got %d", rt.method, rt.path, rr.Code)
		}
	}

	// 2. Viewer (PermAdminAccess only) MUST receive 403 on Console/privileged M1-M3 routes.
	forbiddenForViewer := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/intents/" + adminIntResp.Intent.ID + "/reconcile"},
		{http.MethodPost, "/api/v1/intents/" + adminIntResp.Intent.ID + "/confirm"},
		{http.MethodGet, "/api/v1/acquisitions"},
		{http.MethodPost, "/api/v1/acquisitions/acq_missing/poll"},
		{http.MethodPost, "/api/v1/quality-profiles"},
		{http.MethodPut, "/api/v1/quality-profiles/balanced_1080p"},
		{http.MethodDelete, "/api/v1/quality-profiles/balanced_1080p"},
		{http.MethodGet, "/api/v1/virtual-mounts"},
		{http.MethodPost, "/api/v1/virtual-mounts"},
		{http.MethodDelete, "/api/v1/virtual-mounts/vm_missing"},
		{http.MethodPost, "/api/v1/virtual-mounts/vm_missing/sync"},
		{http.MethodGet, "/api/v1/delivery/traces"},
		{http.MethodPost, "/api/v1/system/scheduler/noop_job/run"},
		{http.MethodGet, "/api/v1/notifications/channels"},
		{http.MethodPost, "/api/v1/notifications/channels"},
		{http.MethodPut, "/api/v1/notifications/channels/nc_missing"},
		{http.MethodDelete, "/api/v1/notifications/channels/nc_missing"},
		{http.MethodPost, "/api/v1/notifications/channels/nc_missing/test"},
		{http.MethodPost, "/api/v1/enrichment/run"},
		{http.MethodGet, "/api/v1/im/bots"},
		{http.MethodPost, "/api/v1/im/bots"},
		{http.MethodPut, "/api/v1/im/bots/bot_missing"},
		{http.MethodDelete, "/api/v1/im/bots/bot_missing"},
		{http.MethodPost, "/api/v1/im/bots/bot_missing/test"},
		{http.MethodGet, "/api/v1/im/bindings"},
		{http.MethodDelete, "/api/v1/im/bindings/imb_missing"},
	}
	for _, rt := range forbiddenForViewer {
		if rr := doReq(viewerTok, rt.method, rt.path, nil); rr.Code != http.StatusForbidden {
			t.Fatalf("viewer %s %s: expected 403, got %d (%s)", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}

	// Viewer CAN generate personal bind codes and list own bindings (any active web session).
	for _, rt := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/im/bind-code"},
		{http.MethodGet, "/api/v1/im/my-bindings"},
	} {
		if rr := doReq(viewerTok, rt.method, rt.path, nil); rr.Code != http.StatusOK {
			t.Fatalf("viewer %s %s: expected 200, got %d (%s)", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}

	// 3. Intent ownership isolation: viewer only sees own intent even when passing ?user_id=<adminID> and gets 403 deleting admin's intent!
	vListRR := doReq(viewerTok, http.MethodGet, "/api/v1/intents?user_id="+adminUser.ID, nil)
	if vListRR.Code != http.StatusOK {
		t.Fatalf("viewer GET /intents failed: %d", vListRR.Code)
	}
	var vList struct {
		Items []workIntentView `json:"items"`
	}
	_ = json.Unmarshal(vListRR.Body.Bytes(), &vList)
	if len(vList.Items) != 1 || vList.Items[0].ID != viewerIntResp.Intent.ID {
		t.Fatalf("viewer must only see own intent, got %+v", vList.Items)
	}
	if rr := doReq(viewerTok, http.MethodDelete, "/api/v1/intents/"+adminIntResp.Intent.ID, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer deleting admin's intent must return 403, got %d", rr.Code)
	}
	if rr := doReq(viewerTok, http.MethodDelete, "/api/v1/intents/"+viewerIntResp.Intent.ID, nil); rr.Code != http.StatusOK {
		t.Fatalf("viewer deleting own intent must return 200, got %d %s", rr.Code, rr.Body.String())
	}

	// 4. Admin can access all M1-M3 read/action endpoints cleanly (200 OK).
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/intents"},
		{http.MethodGet, "/api/v1/works"},
		{http.MethodGet, "/api/v1/works/" + adminIntResp.WorkID},
		{http.MethodGet, "/api/v1/acquisitions"},
		{http.MethodGet, "/api/v1/quality-profiles"},
		{http.MethodGet, "/api/v1/virtual-mounts"},
		{http.MethodGet, "/api/v1/delivery/traces"},
		{http.MethodGet, "/api/v1/collections"},
		{http.MethodGet, "/api/v1/system/scheduler"},
		{http.MethodPost, "/api/v1/system/scheduler/noop_job/run"},
		{http.MethodGet, "/api/v1/notifications/channels"},
		{http.MethodPost, "/api/v1/enrichment/run"},
		{http.MethodGet, "/api/v1/im/bots"},
		{http.MethodGet, "/api/v1/im/bindings"},
	} {
		if rr := doReq(adminTok, rt.method, rt.path, nil); rr.Code != http.StatusOK {
			t.Fatalf("admin %s %s: expected 200, got %d (%s)", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}
}

func TestDualModePortalViewerCinemaLiveTVAndConsoleIsolation(t *testing.T) {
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
	delEng := delivery.NewEngine(delivery.Options{
		DB: d.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1", "localhost"} },
		},
	})
	ltvSvc := livetv.NewService(d.DB, cfg, events)
	ltvSvc.SetDeliveryEngine(delEng)
	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)
	colSvc := kernel.NewSmartCollections(d.DB)

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, LiveTV: ltvSvc,
		Events: events, EventBus: bus, WorkGraph: wg, Collections: colSvc, Delivery: delEng,
	})

	// Create admin + two libraries (libA allowed, libB restricted).
	if _, err := authSvc.CreateUser(ctx, "root", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	dirA := filepath.Join(tmp, "libA")
	dirB := filepath.Join(tmp, "libB")
	_ = os.MkdirAll(dirA, 0o755)
	_ = os.MkdirAll(dirB, 0o755)
	libA, err := libSvc.CreateLibrary(ctx, "电影库A", library.TypeMovie, []string{dirA})
	if err != nil {
		t.Fatal(err)
	}
	libB, err := libSvc.CreateLibrary(ctx, "私密库B", library.TypeMovie, []string{dirB})
	if err != nil {
		t.Fatal(err)
	}

	mediaA := filepath.Join(dirA, "movieA.mp4")
	mediaB := filepath.Join(dirB, "movieB.mp4")
	_ = os.WriteFile(mediaA, []byte("PAYLOAD_MOVIE_A_1234567890"), 0o644)
	_ = os.WriteFile(mediaB, []byte("PAYLOAD_MOVIE_B_0987654321"), 0o644)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, runtime_ticks, created_at, updated_at)
		VALUES('itm-a', ?, 'Movie', '电影A', 6000000000, ?, ?),
		      ('itm-b', ?, 'Movie', '私密电影B', 6000000000, ?, ?)
	`, libA.ID, now, now, libB.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, container, width, height, size_bytes, runtime_ticks, created_at, updated_at)
		VALUES('src-a', 'itm-a', ?, ?, 'local', 'mp4', 1920, 1080, 26, 6000000000, ?, ?),
		      ('src-b', 'itm-b', ?, ?, 'local', 'mp4', 1920, 1080, 26, 6000000000, ?, ?)
	`, libA.ID, mediaA, now, now, libB.ID, mediaB, now, now)
	if err != nil {
		t.Fatal(err)
	}

	// Create a plain family viewer (role: user) scoped ONLY to libA.
	allowAll := false
	viewer, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "familyviewer",
		Password:          "viewer123",
		Role:              auth.RoleUser,
		AllowAllLibraries: &allowAll,
		AllowedLibraryIDs: []string{libA.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if viewer.AllowsAdminPortal() {
		t.Fatalf("plain viewer must NOT have AllowsAdminPortal()")
	}

	// Upstream HLS live TV server with secret token in query string.
	hlsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live/seg001.ts" {
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte{0x47, 0x40, 0x00, 0x10})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg001.ts\n"))
	}))
	defer hlsSrv.Close()

	m3u := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-chno=\"1\" group-title=\"央视\",CCTV-1\n" +
		hlsSrv.URL + "/live/cctv1.m3u8?token=SUPER_SECRET_UPSTREAM_TOK\n" +
		"#EXTINF:-1 tvg-chno=\"2\" group-title=\"卫视\",停用频道\n" +
		hlsSrv.URL + "/live/off.m3u8\n"
	_, syncRes, err := ltvSvc.CreateSource(ctx, livetv.SourceInput{
		Name:       "测试直播源",
		SourceType: "inline",
		Content:    m3u,
		ProxyMode:  "redirect", // Even if source is redirect, Cinema proxy forces proxy mode!
	})
	if err != nil || syncRes == nil || syncRes.Added != 2 {
		t.Fatalf("CreateSource live failed: res=%+v err=%v", syncRes, err)
	}
	allCh, _, err := ltvSvc.ListChannels(ctx, livetv.ChannelFilter{Limit: 10})
	if err != nil || len(allCh) != 2 {
		t.Fatalf("ListChannels failed: %v", err)
	}
	var cctvID, offID string
	for _, ch := range allCh {
		if ch.Name == "CCTV-1" {
			cctvID = ch.ID
		} else {
			offID = ch.ID
		}
	}
	if _, err := ltvSvc.BatchSetChannelsEnabled(ctx, []string{offID}, false); err != nil {
		t.Fatal(err)
	}

	// 1. Plain viewer logs into Web Cinema via POST /api/v1/auth/login -> 200 OK.
	loginBody, _ := json.Marshal(map[string]string{"username": "familyviewer", "password": "viewer123"})
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected plain viewer login 200, got %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginOut struct {
		Token string    `json:"token"`
		User  auth.User `json:"user"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginOut); err != nil || loginOut.Token == "" {
		t.Fatalf("invalid login response: %s", loginRec.Body.String())
	}
	viewerTok := loginOut.Token

	doReq := func(tok, method, path string, body []byte) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 2. Viewer sees ONLY libA in /libraries, ONLY itm-a in /items, gets 403 on libB/itm-b, and can play itm-a.
	meRec := doReq(viewerTok, http.MethodGet, "/api/v1/auth/me", nil)
	if meRec.Code != http.StatusOK {
		t.Fatalf("viewer /auth/me expected 200, got %d", meRec.Code)
	}
	libsRec := doReq(viewerTok, http.MethodGet, "/api/v1/libraries", nil)
	if libsRec.Code != http.StatusOK {
		t.Fatalf("viewer /libraries expected 200, got %d", libsRec.Code)
	}
	var libsOut []library.Library
	_ = json.Unmarshal(libsRec.Body.Bytes(), &libsOut)
	if len(libsOut) != 1 || libsOut[0].ID != libA.ID {
		t.Fatalf("viewer must see only libA, got %+v", libsOut)
	}

	itemsRec := doReq(viewerTok, http.MethodGet, "/api/v1/items", nil)
	if itemsRec.Code != http.StatusOK || !strings.Contains(itemsRec.Body.String(), "itm-a") || strings.Contains(itemsRec.Body.String(), "itm-b") {
		t.Fatalf("viewer /items leaked unauthorized item: code=%d body=%s", itemsRec.Code, itemsRec.Body.String())
	}
	if rr := doReq(viewerTok, http.MethodGet, "/api/v1/items?library_id="+libB.ID, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer /items?library_id=libB expected 403, got %d", rr.Code)
	}
	if rr := doReq(viewerTok, http.MethodGet, "/api/v1/items/itm-b", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer /items/itm-b expected 403, got %d", rr.Code)
	}
	if rr := doReq(viewerTok, http.MethodPost, "/api/v1/player/items/itm-a/session", []byte(`{}`)); rr.Code != http.StatusOK {
		t.Fatalf("viewer player session itm-a expected 200, got %d %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(viewerTok, http.MethodGet, "/api/v1/player/items/itm-a/stream", nil); rr.Code != http.StatusOK || rr.Body.String() != "PAYLOAD_MOVIE_A_1234567890" {
		t.Fatalf("viewer VOD stream itm-a failed: %d %q", rr.Code, rr.Body.String())
	}
	if rr := doReq(viewerTok, http.MethodPost, "/api/v1/player/items/itm-b/session", []byte(`{}`)); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer player session itm-b expected 403, got %d", rr.Code)
	}

	// 3. Viewer lists enabled Cinema Live TV channels (never leaking upstream token) & streams via Delivery Engine proxy.
	tvRec := doReq(viewerTok, http.MethodGet, "/api/v1/cinema/livetv/channels", nil)
	if tvRec.Code != http.StatusOK {
		t.Fatalf("viewer /cinema/livetv/channels expected 200, got %d %s", tvRec.Code, tvRec.Body.String())
	}
	if strings.Contains(tvRec.Body.String(), "SUPER_SECRET_UPSTREAM_TOK") || strings.Contains(tvRec.Body.String(), "停用频道") {
		t.Fatalf("cinema livetv response leaked upstream secret or disabled channel: %s", tvRec.Body.String())
	}
	var tvList struct {
		Items []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			StreamURL string `json:"stream_url"`
		} `json:"items"`
		Total  int      `json:"total"`
		Groups []string `json:"groups"`
	}
	if err := json.Unmarshal(tvRec.Body.Bytes(), &tvList); err != nil {
		t.Fatal(err)
	}
	if tvList.Total != 1 || len(tvList.Items) != 1 || tvList.Items[0].ID != cctvID || tvList.Items[0].StreamURL != "/api/v1/cinema/livetv/channels/"+cctvID+"/stream" {
		t.Fatalf("unexpected cinema livetv list: %+v", tvList)
	}

	streamRec := doReq(viewerTok, http.MethodGet, tvList.Items[0].StreamURL, nil)
	if streamRec.Code != http.StatusOK {
		t.Fatalf("cinema livetv stream expected 200, got %d %s", streamRec.Code, streamRec.Body.String())
	}
	playlistBody := streamRec.Body.String()
	if strings.Contains(playlistBody, hlsSrv.URL) || strings.Contains(playlistBody, "SUPER_SECRET_UPSTREAM_TOK") {
		t.Fatalf("rewritten HLS playlist leaked raw upstream URL or token:\n%s", playlistBody)
	}
	var rewrittenSegURL string
	for _, line := range strings.Split(playlistBody, "\n") {
		tr := strings.TrimSpace(line)
		if strings.HasPrefix(tr, "/api/v1/cinema/livetv/channels/"+cctvID+"/stream?seg=") {
			rewrittenSegURL = tr
			break
		}
	}
	if rewrittenSegURL == "" {
		t.Fatalf("expected same-origin ?seg= URL in rewritten HLS playlist, got:\n%s", playlistBody)
	}
	segRec := doReq(viewerTok, http.MethodGet, rewrittenSegURL, nil)
	if segRec.Code != http.StatusOK || len(segRec.Body.Bytes()) != 4 || segRec.Body.Bytes()[0] != 0x47 {
		t.Fatalf("same-origin ?seg= fetch failed: code=%d body=%x", segRec.Code, segRec.Body.Bytes())
	}
	if badSeg := doReq(viewerTok, http.MethodGet, rewrittenSegURL+"tamper", nil); badSeg.Code != http.StatusForbidden {
		t.Fatalf("tampered ?seg= token expected 403, got %d", badSeg.Code)
	}
	// Disabled channel must be rejected with 403.
	if rr := doReq(viewerTok, http.MethodGet, "/api/v1/cinema/livetv/channels/"+offID+"/stream", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("disabled channel stream expected 403, got %d", rr.Code)
	}
	// Verify delivery_traces recorded a proxy trace for the Live TV stream.
	var traceCount int
	if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM delivery_traces WHERE target_ref = ? AND decision = 'proxy'`, cctvID).Scan(&traceCount); err != nil || traceCount < 1 {
		t.Fatalf("expected delivery_traces proxy record for channel %s, got count=%d err=%v", cctvID, traceCount, err)
	}

	// 4. Plain viewer gets 403 Forbidden on EVERY Console admin endpoint.
	consoleEndpoints := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/dashboard"},
		{http.MethodPost, "/api/v1/libraries"},
		{http.MethodDelete, "/api/v1/libraries/" + libA.ID},
		{http.MethodPatch, "/api/v1/items/itm-a"},
		{http.MethodDelete, "/api/v1/items/itm-a"},
		{http.MethodGet, "/api/v1/plugins"},
		{http.MethodGet, "/api/v1/plugins/marketplace"},
		{http.MethodGet, "/api/v1/users"},
		{http.MethodGet, "/api/v1/roles"},
		{http.MethodGet, "/api/v1/system/settings"},
		{http.MethodGet, "/api/v1/livetv/sources"},
		{http.MethodGet, "/api/v1/livetv/channels"},
		{http.MethodGet, "/api/v1/acquisitions"},
		{http.MethodGet, "/api/v1/delivery/traces"},
		{http.MethodPost, "/api/v1/enrichment/run"},
		{http.MethodGet, "/api/v1/virtual-mounts"},
		{http.MethodGet, "/api/v1/notifications/channels"},
		{http.MethodGet, "/api/v1/system/scheduler"},
	}
	for _, ep := range consoleEndpoints {
		if rr := doReq(viewerTok, ep.method, ep.path, []byte(`{}`)); rr.Code != http.StatusForbidden {
			t.Fatalf("plain viewer %s %s: expected 403 Forbidden, got %d (%s)", ep.method, ep.path, rr.Code, rr.Body.String())
		}
	}

	// 5. Jellyfin client tokens MUST STILL get 401 Unauthorized on ALL /api/v1/* routes (both Cinema & Console).
	_, jfTok, err := authSvc.Authenticate(ctx, "familyviewer", "viewer123", "jellyfin", auth.ClientInfo{ClientName: "Infuse"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/auth/me"},
		{http.MethodGet, "/api/v1/libraries"},
		{http.MethodGet, "/api/v1/items"},
		{http.MethodGet, "/api/v1/cinema/resume"},
		{http.MethodGet, "/api/v1/cinema/livetv/channels"},
		{http.MethodGet, "/api/v1/cinema/livetv/channels/" + cctvID + "/stream"},
		{http.MethodPost, "/api/v1/player/items/itm-a/session"},
		{http.MethodGet, "/api/v1/dashboard"},
	} {
		if rr := doReq(jfTok, ep.method, ep.path, []byte(`{}`)); rr.Code != http.StatusUnauthorized {
			t.Fatalf("jellyfin token on %s %s: expected 401 Unauthorized, got %d (%s)", ep.method, ep.path, rr.Code, rr.Body.String())
		}
	}

	// 6. Verify GET /api/v1/cinema/resume enforces CanAccessLibrary RBAC and returns spotlight + resume + source_summary.
	_, _ = d.DB.ExecContext(ctx, `UPDATE media_items SET backdrop_path = '/tmp/bd-a.jpg', overview = '概览A', community_rating = 8.6 WHERE id = 'itm-a'`)
	_, _ = d.DB.ExecContext(ctx, `UPDATE media_items SET backdrop_path = '/tmp/bd-b.jpg', community_rating = 9.9 WHERE id = 'itm-b'`)
	_, _ = d.DB.ExecContext(ctx, `UPDATE media_sources SET tech_profile_json = '{"resolution":"2160p","hdr":"HDR10"}' WHERE id = 'src-a'`)
	_, _ = d.DB.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, 'itm-a', 2400000000, 0, 0, 0, ?, ?),
		      (?, 'itm-b', 3000000000, 0, 0, 0, ?, ?)
	`, viewer.ID, now, now, viewer.ID, now, now)

	resRec := doReq(viewerTok, http.MethodGet, "/api/v1/cinema/resume", nil)
	if resRec.Code != http.StatusOK {
		t.Fatalf("viewer /cinema/resume expected 200, got %d %s", resRec.Code, resRec.Body.String())
	}
	if strings.Contains(resRec.Body.String(), "itm-b") || strings.Contains(resRec.Body.String(), "私密电影B") {
		t.Fatalf("cinema/resume leaked unauthorized library item itm-b: %s", resRec.Body.String())
	}
	var resBody struct {
		Spotlight []cinemaSpotlightItem `json:"spotlight"`
		Resume    []cinemaSpotlightItem `json:"resume"`
	}
	if err := json.Unmarshal(resRec.Body.Bytes(), &resBody); err != nil {
		t.Fatal(err)
	}
	if len(resBody.Resume) != 1 || resBody.Resume[0].ID != "itm-a" || resBody.Resume[0].ProgressPct != 40 {
		t.Fatalf("unexpected resume payload: %+v", resBody.Resume)
	}
	if resBody.Resume[0].SourceSummary != "4K HDR / 本地" || !resBody.Resume[0].HasBackdrop {
		t.Fatalf("expected source_summary='4K HDR / 本地' and has_backdrop=true, got %+v", resBody.Resume[0])
	}
	if len(resBody.Spotlight) != 1 || resBody.Spotlight[0].ID != "itm-a" {
		t.Fatalf("unexpected spotlight payload: %+v", resBody.Spotlight)
	}

	// Verify GET /api/v1/items includes has_backdrop.
	itemsWithBD := doReq(viewerTok, http.MethodGet, "/api/v1/items", nil)
	if !strings.Contains(itemsWithBD.Body.String(), `"has_backdrop":true`) {
		t.Fatalf("expected has_backdrop:true in /api/v1/items response, got: %s", itemsWithBD.Body.String())
	}
}
