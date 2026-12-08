package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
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

	// Manager must be blocked on /api/v1/users and /api/v1/system/settings -> 403
	for _, path := range []string{"/api/v1/users", "/api/v1/system/settings"} {
		forbidReq := httptest.NewRequest("GET", path, nil)
		forbidReq.Header.Set("Authorization", "Bearer "+loginRes.Token)
		forbidRec := httptest.NewRecorder()
		srv.ServeHTTP(forbidRec, forbidReq)
		if forbidRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for manager, got %d", path, forbidRec.Code)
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
	}
	for _, rt := range forbiddenForViewer {
		if rr := doReq(viewerTok, rt.method, rt.path, nil); rr.Code != http.StatusForbidden {
			t.Fatalf("viewer %s %s: expected 403, got %d (%s)", rt.method, rt.path, rr.Code, rr.Body.String())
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
	} {
		if rr := doReq(adminTok, rt.method, rt.path, nil); rr.Code != http.StatusOK {
			t.Fatalf("admin %s %s: expected 200, got %d (%s)", rt.method, rt.path, rr.Code, rr.Body.String())
		}
	}
}
