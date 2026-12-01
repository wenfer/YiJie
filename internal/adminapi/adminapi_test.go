package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/contract"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/organize"
	"yijie/internal/pluginmgr"
	"yijie/internal/scraper"
	"yijie/internal/strm"
	"yijie/internal/tasks"
	"yijie/internal/telemetry"
)

func TestWizardCompletionLocksAdminCreateAndEnforcesRBAC(t *testing.T) {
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
	orgSvc := organize.NewService(d.DB, cfg, libSvc, events)
	scrSvc := scraper.NewService(d.DB, cfg, events, nil)
	pm := pluginmgr.NewManager(d.DB, cfg, events, nil)
	strmSvc := strm.NewService(d.DB, cfg, pm, libSvc, events)
	tm := tasks.NewManager()

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Org: orgSvc, Scr: scrSvc,
		Plugins: pm, Strm: strmSvc, Tasks: tm, Events: events, Contract: contract.NewRunner(),
	})

	mediaDir := filepath.Join(tmp, "media")
	_ = os.MkdirAll(mediaDir, 0o755)

	// 1. Concurrent setup/complete race check: only 1 request may succeed (V0.1-FUNC-03)
	body, _ := json.Marshal(map[string]any{
		"language":     "zh-CN",
		"username":     "rootadmin",
		"password":     "adminpass",
		"library_name": "电影",
		"library_type": "movie",
		"media_path":   mediaDir,
	})
	var wg sync.WaitGroup
	var okCount atomic.Int32
	var setupToken string
	var tokMu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code == 200 {
				okCount.Add(1)
				var res struct {
					Token string `json:"token"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &res)
				tokMu.Lock()
				setupToken = res.Token
				tokMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 || setupToken == "" {
		t.Fatalf("expected exactly 1 setup/complete success, got %d", okCount.Load())
	}
	setupRes := struct{ Token string }{Token: setupToken}

	// 2b. Admin user's Jellyfin token (30d) MUST NOT be accepted on /api/v1/* (V0.1-FUNC-05)
	_, jfAdminTok, err := authSvc.Authenticate(ctx, "rootadmin", "adminpass", "jellyfin", auth.ClientInfo{ClientName: "VidHub"})
	if err != nil {
		t.Fatal(err)
	}
	jfDashReq := httptest.NewRequest("GET", "/api/v1/dashboard", nil)
	jfDashReq.Header.Set("Authorization", "Bearer "+jfAdminTok)
	jfDashRec := httptest.NewRecorder()
	srv.ServeHTTP(jfDashRec, jfDashReq)
	if jfDashRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when using jellyfin token on admin API, got %d", jfDashRec.Code)
	}

	// 2. Second call to /api/v1/setup/complete MUST be forbidden (FR-39)
	req2 := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(body))
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on repeat setup/complete, got %d", rec2.Code)
	}

	// 3. Create an ordinary user and verify they receive 403 on admin endpoints (FR-43)
	_, err = authSvc.CreateUser(ctx, "normal", "pass1234", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	_, normalTok, err := authSvc.Authenticate(ctx, "normal", "pass1234", "jellyfin", auth.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}
	dashReq := httptest.NewRequest("GET", "/api/v1/dashboard", nil)
	dashReq.Header.Set("Authorization", "Bearer "+normalTok)
	dashRec := httptest.NewRecorder()
	srv.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for ordinary user on dashboard, got %d", dashRec.Code)
	}

	// 4. Admin can access dashboard & create consistent backup
	admDash := httptest.NewRequest("GET", "/api/v1/dashboard", nil)
	admDash.Header.Set("Authorization", "Bearer "+setupRes.Token)
	admRec := httptest.NewRecorder()
	srv.ServeHTTP(admRec, admDash)
	if admRec.Code != 200 {
		t.Fatalf("expected 200 for admin dashboard, got %d", admRec.Code)
	}

	bkReq := httptest.NewRequest("POST", "/api/v1/system/backup", nil)
	bkReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	bkRec := httptest.NewRecorder()
	srv.ServeHTTP(bkRec, bkReq)
	if bkRec.Code != 200 {
		t.Fatalf("expected 200 on backup, got %d: %s", bkRec.Code, bkRec.Body.String())
	}

	// 5. Plant TMDB secret, verify ConfigBundle export redacts it, ordinary user is 403,
	//    unauthenticated is 401, and setup/config-import is 403 once SetupCompleted=true.
	if err := cfg.Update(func(c *config.Config) error { c.TMDBAPIKey = "SECRET_TMDB_V03"; return nil }); err != nil {
		t.Fatal(err)
	}
	unauthExp := httptest.NewRequest("GET", "/api/v1/system/config-bundle/export", nil)
	unauthRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthRec, unauthExp)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated config-bundle/export, got %d", unauthRec.Code)
	}
	normExp := httptest.NewRequest("GET", "/api/v1/system/config-bundle/export", nil)
	normExp.Header.Set("Authorization", "Bearer "+normalTok)
	normExpRec := httptest.NewRecorder()
	srv.ServeHTTP(normExpRec, normExp)
	if normExpRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for normal user on config-bundle/export, got %d", normExpRec.Code)
	}

	admExp := httptest.NewRequest("GET", "/api/v1/system/config-bundle/export", nil)
	admExp.Header.Set("Authorization", "Bearer "+setupRes.Token)
	admExpRec := httptest.NewRecorder()
	srv.ServeHTTP(admExpRec, admExp)
	if admExpRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on admin config-bundle/export, got %d: %s", admExpRec.Code, admExpRec.Body.String())
	}
	if strings.Contains(admExpRec.Body.String(), "SECRET_TMDB_V03") {
		t.Fatal("exported config bundle leaked TMDB secret!")
	}
	var exportedBundle cfgpkg.ConfigBundle
	if err := json.Unmarshal(admExpRec.Body.Bytes(), &exportedBundle); err != nil {
		t.Fatal(err)
	}

	// Setup endpoints reject once setup completed
	setupImp := httptest.NewRequest("POST", "/api/v1/setup/config-import", bytes.NewReader([]byte(`{}`)))
	setupImpRec := httptest.NewRecorder()
	srv.ServeHTTP(setupImpRec, setupImp)
	if setupImpRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on setup/config-import after completion, got %d", setupImpRec.Code)
	}

	// Verify /api/v1/plugins/stats & /api/v1/plugins/nonexistent/l2/search RBAC & error handling
	statsReq := httptest.NewRequest("GET", "/api/v1/plugins/stats", nil)
	statsReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	statsRec := httptest.NewRecorder()
	srv.ServeHTTP(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on plugins/stats, got %d", statsRec.Code)
	}
	l2Req := httptest.NewRequest("POST", "/api/v1/plugins/missing/l2/search", bytes.NewReader([]byte(`{"keyword":"test"}`)))
	l2Req.Header.Set("Authorization", "Bearer "+setupRes.Token)
	l2Rec := httptest.NewRecorder()
	srv.ServeHTTP(l2Rec, l2Req)
	if l2Rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing L2 plugin, got %d", l2Rec.Code)
	}

	// FR-57: experimental backends (qsv/nvenc/rkmpp) are rejected by default until explicitly enabled.
	expFailReq := httptest.NewRequest("PUT", "/api/v1/system/settings", bytes.NewReader([]byte(`{"transcode_backend":"qsv"}`)))
	expFailReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	expFailRec := httptest.NewRecorder()
	srv.ServeHTTP(expFailRec, expFailReq)
	if expFailRec.Code != http.StatusBadRequest {
		t.Fatalf("FR-57 expected 400 saving experimental backend without opt-in, got %d", expFailRec.Code)
	}
	expOkReq := httptest.NewRequest("PUT", "/api/v1/system/settings", bytes.NewReader([]byte(`{"enable_experimental_hw_backends":true,"transcode_backend":"qsv"}`)))
	expOkReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	expOkRec := httptest.NewRecorder()
	srv.ServeHTTP(expOkRec, expOkReq)
	if expOkRec.Code != http.StatusOK {
		t.Fatalf("FR-57 expected 200 after opting into experimental backends, got %d: %s", expOkRec.Code, expOkRec.Body.String())
	}
	_ = exportedBundle
}
