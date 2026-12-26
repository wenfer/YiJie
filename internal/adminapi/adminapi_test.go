package adminapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"yijie/internal/transcode"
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
	_, normalTok, err := authSvc.Authenticate(ctx, "normal", "pass1234", "admin", auth.ClientInfo{})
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
		t.Fatal("expected exported config bundle to redact TMDB key")
	}
	var exportedBundle cfgpkg.ConfigBundle
	if err := json.Unmarshal(admExpRec.Body.Bytes(), &exportedBundle); err != nil {
		t.Fatal(err)
	}
	hasTMDBPrompt := false
	for _, p := range exportedBundle.PendingCredentials {
		if p.Key == "system:tmdb_api_key" {
			hasTMDBPrompt = true
			break
		}
	}
	if !hasTMDBPrompt {
		t.Fatalf("expected PendingCredentials to prompt for system:tmdb_api_key, got %+v", exportedBundle.PendingCredentials)
	}

	// Setup endpoints reject once setup completed
	setupImp := httptest.NewRequest("POST", "/api/v1/setup/config-import", bytes.NewReader([]byte(`{}`)))
	setupImpRec := httptest.NewRecorder()
	srv.ServeHTTP(setupImpRec, setupImp)
	if setupImpRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on setup/config-import after completion, got %d", setupImpRec.Code)
	}

	// Verify /api/v1/plugins/stats & /api/v1/plugins/missing/browse-dirs RBAC & error handling
	statsReq := httptest.NewRequest("GET", "/api/v1/plugins/stats", nil)
	statsReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	statsRec := httptest.NewRecorder()
	srv.ServeHTTP(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on plugins/stats, got %d", statsRec.Code)
	}
	dirsReq := httptest.NewRequest("GET", "/api/v1/plugins/missing/browse-dirs?path=/", nil)
	dirsReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	dirsRec := httptest.NewRecorder()
	srv.ServeHTTP(dirsRec, dirsReq)
	if dirsRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing plugin browse-dirs, got %d", dirsRec.Code)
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

	// Local transfer intake mode settings validation (GET/PUT).
	intakeBadReq := httptest.NewRequest("PUT", "/api/v1/system/settings", bytes.NewReader([]byte(`{"local_transfer_intake_mode":"bad_mode"}`)))
	intakeBadReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	intakeBadRec := httptest.NewRecorder()
	srv.ServeHTTP(intakeBadRec, intakeBadReq)
	if intakeBadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid local_transfer_intake_mode, got %d", intakeBadRec.Code)
	}
	intakeOkReq := httptest.NewRequest("PUT", "/api/v1/system/settings", bytes.NewReader([]byte(`{"local_transfer_intake_mode":"readonly_mount","default_transfer_plugin_id":"qbittorrent-transfer"}`)))
	intakeOkReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	intakeOkRec := httptest.NewRecorder()
	srv.ServeHTTP(intakeOkRec, intakeOkReq)
	if intakeOkRec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving valid local_transfer_intake_mode, got %d: %s", intakeOkRec.Code, intakeOkRec.Body.String())
	}
	intakeGetReq := httptest.NewRequest("GET", "/api/v1/system/settings", nil)
	intakeGetReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	intakeGetRec := httptest.NewRecorder()
	srv.ServeHTTP(intakeGetRec, intakeGetReq)
	if intakeGetRec.Code != http.StatusOK ||
		!strings.Contains(intakeGetRec.Body.String(), `"local_transfer_intake_mode":"readonly_mount"`) ||
		!strings.Contains(intakeGetRec.Body.String(), `"default_transfer_plugin_id":"qbittorrent-transfer"`) {
		t.Fatalf("expected GET settings to return readonly_mount and default_transfer_plugin_id, got %d: %s", intakeGetRec.Code, intakeGetRec.Body.String())
	}

	// NFR-09: Prometheus /metrics requires admin auth (401/403 rejected) and serves exposition text when authorized.
	mUnauth := httptest.NewRecorder()
	srv.ServeHTTP(mUnauth, httptest.NewRequest("GET", "/metrics", nil))
	if mUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("NFR-09 expected 401 on unauthenticated /metrics, got %d", mUnauth.Code)
	}
	mNormReq := httptest.NewRequest("GET", "/api/v1/metrics", nil)
	mNormReq.Header.Set("Authorization", "Bearer "+normalTok)
	mNorm := httptest.NewRecorder()
	srv.ServeHTTP(mNorm, mNormReq)
	if mNorm.Code != http.StatusForbidden {
		t.Fatalf("NFR-09 expected 403 for normal user on /api/v1/metrics, got %d", mNorm.Code)
	}
	mAdmReq := httptest.NewRequest("GET", "/metrics", nil)
	mAdmReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	mAdm := httptest.NewRecorder()
	srv.ServeHTTP(mAdm, mAdmReq)
	if mAdm.Code != http.StatusOK {
		t.Fatalf("NFR-09 expected 200 on admin /metrics, got %d: %s", mAdm.Code, mAdm.Body.String())
	}
	bodyStr := mAdm.Body.String()
	for _, wantMetric := range []string{"yijie_media_items{type=\"movie\"}", "yijie_process_goroutines", "yijie_transcode_sessions_active"} {
		if !strings.Contains(bodyStr, wantMetric) {
			t.Fatalf("NFR-09 missing metric %q in response:\n%s", wantMetric, bodyStr)
		}
	}
	_ = exportedBundle
}

func TestSetupCompleteBindMediaDirsOnly(t *testing.T) {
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

	dirA := filepath.Join(tmp, "media_a")
	dirB := filepath.Join(tmp, "media_b")
	_ = os.MkdirAll(dirA, 0o755)
	_ = os.MkdirAll(dirB, 0o755)

	// Invalid media_dirs entry must fail before creating admin or completing setup.
	badBody, _ := json.Marshal(map[string]any{
		"language":   "zh-CN",
		"username":   "rootadmin",
		"password":   "adminpass",
		"media_dirs": []string{filepath.Join(tmp, "does_not_exist")},
	})
	badReq := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(badBody))
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on nonexistent media_dirs, got %d: %s", badRec.Code, badRec.Body.String())
	}
	if cfg.Get().SetupCompleted {
		t.Fatalf("setup must remain incomplete after directory validation error")
	}

	// Binding directories without library_name / library_type should only bind dirs, not create libraries.
	okBody, _ := json.Marshal(map[string]any{
		"language":   "zh-CN",
		"username":   "rootadmin",
		"password":   "adminpass",
		"media_dirs": []string{dirA, dirB, dirA},
	})
	okReq := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(okBody))
	okRec := httptest.NewRecorder()
	srv.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on setup/complete with media_dirs, got %d: %s", okRec.Code, okRec.Body.String())
	}

	gotDirs := cfg.Get().MediaDirs
	if len(gotDirs) != 2 || gotDirs[0] != dirA || gotDirs[1] != dirB {
		t.Fatalf("expected deduplicated MediaDirs [%s %s], got %v", dirA, dirB, gotDirs)
	}
	libs, err := libSvc.ListLibraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 0 {
		t.Fatalf("expected no library auto-created when binding dirs only, got %+v", libs)
	}
}

func makeTestPluginTarGz(t *testing.T, id, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	manifestBytes, _ := json.Marshal(map[string]any{
		"id":               id,
		"name":             "Upload Test Plugin",
		"version":          version,
		"contract_version": "2.0",
		"entrypoint":       "test-plugin",
		"capabilities":     []string{"storage"},
		"sandbox":          map[string]bool{"require_outbound_proxy": true},
	})
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(manifestBytes))})
	_, _ = tw.Write(manifestBytes)

	binBytes := []byte("#!/bin/sh\nexit 0\n")
	_ = tw.WriteHeader(&tar.Header{Name: "test-plugin", Mode: 0o755, Size: int64(len(binBytes))})
	_, _ = tw.Write(binBytes)

	_ = tw.Close()
	_ = gw.Close()
	return buf.Bytes()
}

func TestUploadInstallAndUpgradePluginArchive(t *testing.T) {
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

	completeReq := httptest.NewRequest("POST", "/api/v1/setup/complete", strings.NewReader(`{"language":"zh-CN","username":"admin","password":"adminpass"}`))
	completeRec := httptest.NewRecorder()
	srv.ServeHTTP(completeRec, completeReq)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("setup/complete failed: %d %s", completeRec.Code, completeRec.Body.String())
	}

	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"adminpass"}`))
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	cookies := loginRec.Result().Cookies()

	sendUpload := func(targetURL, filename string, archive []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(archive)
		_ = mw.Close()

		req := httptest.NewRequest("POST", targetURL, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Unsupported extension must fail cleanly with 400
	badRec := sendUpload("/api/v1/plugins/install", "plugin.txt", []byte("bad"))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad extension, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// Upload install v0.1.0
	installRec := sendUpload("/api/v1/plugins/install", "upload-test-0.1.0.tar.gz", makeTestPluginTarGz(t, "upload-test", "0.1.0"))
	if installRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on multipart install, got %d: %s", installRec.Code, installRec.Body.String())
	}

	// Upload upgrade v0.2.0
	upgradeRec := sendUpload("/api/v1/plugins/upload-test/upgrade", "upload-test-0.2.0.tar.gz", makeTestPluginTarGz(t, "upload-test", "0.2.0"))
	if upgradeRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on multipart upgrade, got %d: %s", upgradeRec.Code, upgradeRec.Body.String())
	}

	list, err := pm.ListPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "upload-test" || list[0].Version != "0.2.0" {
		t.Fatalf("expected upgraded plugin upload-test v0.2.0, got %+v", list)
	}

	// Marketplace source validation & update endpoint
	badSrcReq := httptest.NewRequest(http.MethodPut, "/api/v1/plugins/marketplace/source", bytes.NewBufferString(`{"registry_url":"http://169.254.169.254/latest"}`))
	badSrcReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		badSrcReq.AddCookie(c)
	}
	badSrcRec := httptest.NewRecorder()
	srv.ServeHTTP(badSrcRec, badSrcReq)
	if badSrcRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for SSRF registry_url, got %d: %s", badSrcRec.Code, badSrcRec.Body.String())
	}

	goodSrcReq := httptest.NewRequest(http.MethodPut, "/api/v1/plugins/marketplace/source", bytes.NewBufferString(`{"registry_url":"","mirror_prefix":"https://gh-proxy.com/"}`))
	goodSrcReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		goodSrcReq.AddCookie(c)
	}
	goodSrcRec := httptest.NewRecorder()
	srv.ServeHTTP(goodSrcRec, goodSrcReq)
	if goodSrcRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid mirror_prefix, got %d: %s", goodSrcRec.Code, goodSrcRec.Body.String())
	}
	if !strings.Contains(goodSrcRec.Body.String(), `"mirror_prefix":"https://gh-proxy.com/"`) {
		t.Fatalf("expected mirror_prefix in response, got %s", goodSrcRec.Body.String())
	}

	// Async multipart upload install + task status + SSE stream
	asyncRec := sendUpload("/api/v1/plugins/install?async=1", "upload-async-0.1.0.tar.gz", makeTestPluginTarGz(t, "upload-async", "0.1.0"))
	if asyncRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on async multipart install, got %d: %s", asyncRec.Code, asyncRec.Body.String())
	}
	var asyncTask struct {
		TaskID string `json:"task_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(asyncRec.Body.Bytes(), &asyncTask); err != nil {
		t.Fatalf("decode async task failed: %v", err)
	}
	if asyncTask.TaskID == "" {
		t.Fatalf("expected non-empty task_id, got %s", asyncRec.Body.String())
	}

	streamReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin-install-tasks/"+asyncTask.TaskID+"/stream", nil)
	for _, c := range cookies {
		streamReq.AddCookie(c)
	}
	streamRec := httptest.NewRecorder()
	srv.ServeHTTP(streamRec, streamReq)
	if streamRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on SSE stream, got %d: %s", streamRec.Code, streamRec.Body.String())
	}
	if ct := streamRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream Content-Type, got %q", ct)
	}
	streamBody := streamRec.Body.String()
	if !strings.Contains(streamBody, "event: progress") || !strings.Contains(streamBody, `"status":"succeeded"`) {
		t.Fatalf("expected SSE progress stream to reach succeeded, got: %s", streamBody)
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin-install-tasks/"+asyncTask.TaskID, nil)
	for _, c := range cookies {
		statusReq.AddCookie(c)
	}
	statusRec := httptest.NewRecorder()
	srv.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK || !strings.Contains(statusRec.Body.String(), `"progress":100`) {
		t.Fatalf("expected task status progress=100, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	// Async enable: fake binary exits immediately -> SSE stream must report failed with error log and keep enabled=false.
	enableReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/upload-async/enable?async=1", bytes.NewBufferString(`{"risk_confirmed":true,"degraded_confirmed":true}`))
	enableReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		enableReq.AddCookie(c)
	}
	enableRec := httptest.NewRecorder()
	srv.ServeHTTP(enableRec, enableReq)
	if enableRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on async enable, got %d: %s", enableRec.Code, enableRec.Body.String())
	}
	var enableTask struct {
		TaskID string `json:"task_id"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(enableRec.Body.Bytes(), &enableTask); err != nil {
		t.Fatalf("decode async enable task failed: %v", err)
	}
	if enableTask.TaskID == "" || enableTask.Action != "enable" {
		t.Fatalf("unexpected async enable task payload: %s", enableRec.Body.String())
	}

	enableStreamReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin-install-tasks/"+enableTask.TaskID+"/stream", nil)
	for _, c := range cookies {
		enableStreamReq.AddCookie(c)
	}
	enableStreamRec := httptest.NewRecorder()
	srv.ServeHTTP(enableStreamRec, enableStreamReq)
	if enableStreamRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on enable SSE stream, got %d: %s", enableStreamRec.Code, enableStreamRec.Body.String())
	}
	enableStreamBody := enableStreamRec.Body.String()
	if !strings.Contains(enableStreamBody, "event: progress") || !strings.Contains(enableStreamBody, `"status":"failed"`) {
		t.Fatalf("expected enable SSE stream to reach failed on dummy binary, got: %s", enableStreamBody)
	}

	recAfterFail, err := pm.GetPlugin(ctx, "upload-async")
	if err != nil {
		t.Fatal(err)
	}
	if recAfterFail.Enabled || recAfterFail.Status != "error" || recAfterFail.LastError == "" {
		t.Fatalf("expected failed enable to clear enabled flag and record error, got %+v", recAfterFail)
	}
}

func TestAdminDeleteItemAndUserDeletePermission(t *testing.T) {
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

	var removedLib string
	var removedIDs []string
	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Org: orgSvc, Scr: scrSvc,
		Plugins: pm, Strm: strmSvc, Tasks: tm, Events: events, Contract: contract.NewRunner(),
		OnLibraryItemsRemoved: func(libID string, itemIDs []string) {
			removedLib = libID
			removedIDs = append([]string{}, itemIDs...)
		},
	})

	mediaRoot := filepath.Join(tmp, "movies")
	movieDir := filepath.Join(mediaRoot, "TestMovie (2024)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	movieFile := filepath.Join(movieDir, "TestMovie.2024.mkv")
	if err := os.WriteFile(movieFile, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	setupBody, _ := json.Marshal(map[string]any{
		"language":     "zh-CN",
		"username":     "rootadmin",
		"password":     "adminpass",
		"library_name": "电影",
		"library_type": "movie",
		"media_path":   mediaRoot,
	})
	setupReq := httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(setupBody))
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup/complete failed: %d %s", setupRec.Code, setupRec.Body.String())
	}
	var setupRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupRes)
	if setupRes.Token == "" {
		t.Fatalf("expected non-empty setup token")
	}

	var libID, itemID string
	_ = d.QueryRow(`SELECT id FROM libraries LIMIT 1`).Scan(&libID)
	deadline := time.Now().Add(15 * time.Second)
	var lastScanErr error
	lastScanMsg := ""
	for time.Now().Before(deadline) {
		if err := d.QueryRow(`SELECT id FROM media_items WHERE library_id = ? LIMIT 1`, libID).Scan(&itemID); err == nil && itemID != "" {
			break
		}
		sum, scanErr := libSvc.ScanLibrary(ctx, libID, false)
		lastScanErr = scanErr
		if sum != nil {
			lastScanMsg = fmt.Sprintf("added=%d updated=%d skipped=%d totalFiles=%d newIDs=%d", sum.Added, sum.Updated, sum.Skipped, sum.TotalFiles, len(sum.NewItemIDs))
		}
		if scanErr == nil && sum != nil && len(sum.NewItemIDs) > 0 {
			itemID = sum.NewItemIDs[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if itemID == "" {
		var rows int
		_ = d.QueryRow(`SELECT COUNT(1) FROM media_items WHERE library_id = ?`, libID).Scan(&rows)
		var allRows int
		_ = d.QueryRow(`SELECT COUNT(1) FROM media_items`).Scan(&allRows)
		t.Fatalf("expected scanned itemID in library %s (rows=%d allRows=%d lastErr=%v lastSum=%s)", libID, rows, allRows, lastScanErr, lastScanMsg)
	}

	// Create ordinary user with can_delete=false
	createBody, _ := json.Marshal(map[string]any{
		"username":   "member1",
		"password":   "pass1234",
		"role":       "user",
		"can_delete": false,
	})
	createReq := httptest.NewRequest("POST", "/api/v1/users", bytes.NewReader(createBody))
	createReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	createRec := httptest.NewRecorder()
	srv.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create user failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var created auth.User
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	if created.CanDelete {
		t.Fatalf("expected can_delete=false initially")
	}

	// Toggle delete permission to true
	permBody, _ := json.Marshal(map[string]any{"can_delete": true})
	permReq := httptest.NewRequest("POST", "/api/v1/users/"+created.ID+"/delete-permission", bytes.NewReader(permBody))
	permReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	permRec := httptest.NewRecorder()
	srv.ServeHTTP(permRec, permReq)
	if permRec.Code != http.StatusOK {
		t.Fatalf("toggle delete-permission failed: %d %s", permRec.Code, permRec.Body.String())
	}
	users, err := authSvc.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, u := range users {
		if u.ID == created.ID {
			found = true
			if !u.CanDelete {
				t.Fatalf("expected user %s can_delete=true after update", u.ID)
			}
		}
	}
	if !found {
		t.Fatalf("created user not in ListUsers")
	}

	// Ordinary user must still be blocked on admin item delete endpoint (403)
	_, memberTok, err := authSvc.Authenticate(ctx, "member1", "pass1234", "admin", auth.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}
	forbidReq := httptest.NewRequest("DELETE", "/api/v1/items/"+itemID, nil)
	forbidReq.Header.Set("Authorization", "Bearer "+memberTok)
	forbidRec := httptest.NewRecorder()
	srv.ServeHTTP(forbidRec, forbidReq)
	if forbidRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin calling admin delete endpoint, got %d", forbidRec.Code)
	}

	// Admin deletes item + containing folder
	delReq := httptest.NewRequest("DELETE", "/api/v1/items/"+itemID+"?delete_files=true&delete_folder=true", nil)
	delReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("admin delete item failed: %d %s", delRec.Code, delRec.Body.String())
	}
	var delRes library.DeleteResult
	if err := json.Unmarshal(delRec.Body.Bytes(), &delRes); err != nil {
		t.Fatal(err)
	}
	if len(delRes.DeletedFolders) != 1 || delRes.DeletedFolders[0] != movieDir {
		t.Fatalf("expected DeletedFolders=[%s], got %+v", movieDir, delRes)
	}
	if _, err := os.Stat(movieDir); !os.IsNotExist(err) {
		t.Fatalf("expected movieDir removed from disk, stat err=%v", err)
	}
	if removedLib != libID || len(removedIDs) != 1 || removedIDs[0] != itemID {
		t.Fatalf("expected OnLibraryItemsRemoved(%q, [%q]), got (%q, %v)", libID, itemID, removedLib, removedIDs)
	}
}

func TestAdminCRUDPaginationPasswordAndSelfDeleteGuard(t *testing.T) {
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	events := telemetry.NewEventStore(database.DB, nil)
	authSvc := auth.NewService(database.DB, cfgMgr)
	libSvc := library.NewService(database.DB, cfgMgr, events)
	orgSvc := organize.NewService(database.DB, cfgMgr, libSvc, events)
	scrSvc := scraper.NewService(database.DB, cfgMgr, events, nil)
	pm := pluginmgr.NewManager(database.DB, cfgMgr, events, nil)
	strmSvc := strm.NewService(database.DB, cfgMgr, pm, libSvc, events)
	taskMgr := tasks.NewManager()

	srv := NewServer(Deps{
		DB: database.DB, Cfg: cfgMgr, Auth: authSvc, Lib: libSvc, Org: orgSvc,
		Scr: scrSvc, Plugins: pm, Strm: strmSvc, Tasks: taskMgr, Events: events,
	})

	mediaDir1 := filepath.Join(tmp, "movies1")
	mediaDir2 := filepath.Join(tmp, "movies2")
	_ = os.MkdirAll(mediaDir1, 0o755)
	_ = os.MkdirAll(mediaDir2, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir1, "Movie.A.2022.mkv"), []byte("video-a"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir1, "Movie.B.2023.mkv"), []byte("video-b"), 0o644)

	// Complete setup as admin
	setupBody, _ := json.Marshal(map[string]any{
		"username": "rootadmin", "password": "secret123", "language": "zh-CN", "media_dirs": []string{mediaDir1},
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/setup/complete", bytes.NewReader(setupBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	var setupRes struct {
		Token string `json:"token"`
		User  struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &setupRes)

	// Create + Update library
	ctx := context.Background()
	lib, err := libSvc.CreateLibrary(ctx, "电影库", library.TypeMovie, []string{mediaDir1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := libSvc.ScanLibrary(ctx, lib.ID, false); err != nil {
		t.Fatal(err)
	}

	updBody, _ := json.Marshal(map[string]any{"name": "新电影库", "paths": []string{mediaDir1, mediaDir2}})
	updReq := httptest.NewRequest("PUT", "/api/v1/libraries/"+lib.ID, bytes.NewReader(updBody))
	updReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	updRec := httptest.NewRecorder()
	srv.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update library failed: %d %s", updRec.Code, updRec.Body.String())
	}
	gotLib, _ := libSvc.GetLibrary(ctx, lib.ID)
	if gotLib.Name != "新电影库" || len(gotLib.Paths) != 2 {
		t.Fatalf("expected updated library, got %+v", gotLib)
	}

	// Paged items endpoint
	pageReq := httptest.NewRequest("GET", "/api/v1/items?paged=1&limit=1&offset=0", nil)
	pageReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("paged items failed: %d %s", pageRec.Code, pageRec.Body.String())
	}
	if pageRec.Header().Get("X-Total-Count") != "2" {
		t.Fatalf("expected X-Total-Count=2, got %q", pageRec.Header().Get("X-Total-Count"))
	}
	var pageResp struct {
		Items  []map[string]any `json:"items"`
		Total  int              `json:"total"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
	}
	if err := json.Unmarshal(pageRec.Body.Bytes(), &pageResp); err != nil {
		t.Fatal(err)
	}
	if pageResp.Total != 2 || len(pageResp.Items) != 1 || pageResp.Limit != 1 {
		t.Fatalf("unexpected paged items response: %+v", pageResp)
	}

	// Self-delete & self-disable guard
	selfDelReq := httptest.NewRequest("DELETE", "/api/v1/users/"+setupRes.User.ID, nil)
	selfDelReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	selfDelRec := httptest.NewRecorder()
	srv.ServeHTTP(selfDelRec, selfDelReq)
	if selfDelRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on self-delete, got %d %s", selfDelRec.Code, selfDelRec.Body.String())
	}

	// Create user + change password
	member, err := authSvc.CreateUser(ctx, "member_pw", "oldpass", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	pwBody, _ := json.Marshal(map[string]any{"password": "newpass99"})
	pwReq := httptest.NewRequest("POST", "/api/v1/users/"+member.ID+"/password", bytes.NewReader(pwBody))
	pwReq.Header.Set("Authorization", "Bearer "+setupRes.Token)
	pwRec := httptest.NewRecorder()
	srv.ServeHTTP(pwRec, pwReq)
	if pwRec.Code != http.StatusOK {
		t.Fatalf("change password failed: %d %s", pwRec.Code, pwRec.Body.String())
	}
	if _, _, err := authSvc.Authenticate(ctx, "member_pw", "newpass99", "jellyfin", auth.ClientInfo{}); err != nil {
		t.Fatalf("login with new password failed: %v", err)
	}
}

func TestListTranscodeSessionsCappedAtFiveAndIncludesDiagnostics(t *testing.T) {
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

	adm, err := authSvc.CreateUser(ctx, "admin_tc", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, adm.Username, "pass1234", "admin", auth.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 7; i++ {
		_, err := d.Exec(`
			INSERT INTO transcode_sessions(
				id, play_session_id, user_id, item_id, format,
				requested_backend, actual_backend, device_path,
				source_video_codec, target_video_codec,
				bitrate, video_bitrate, audio_bitrate, target_width, target_height,
				ffmpeg_command, status, exit_code, stderr_tail, stage_history_json, started_at
			) VALUES(?, ?, ?, ?, 'ts', 'rkmpp', 'failed', '/dev/mpp_service', 'hevc', 'h264', 4000000, 3400000, 128000, 1920, 1080,
				'ffmpeg -y -hide_banner -loglevel warning -i /movie.mkv', 'failed', 2, 'rkmpp error output',
				'[{"stage":"rkmpp_upload","status":"failed","duration_ms":120,"exit_code":2,"error":"rkmpp failed"}]', ?)
		`, fmt.Sprintf("sess-%d", i), fmt.Sprintf("ps-%d", i), adm.ID, fmt.Sprintf("item-%d", i), fmt.Sprintf("2026-12-10T23:00:%02dZ", i))
		if err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest("GET", "/api/v1/transcode/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/transcode/sessions failed: %d %s", rec.Code, rec.Body.String())
	}

	var got []transcode.SessionInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != transcode.MaxRetainedSessions {
		t.Fatalf("expected %d transcode sessions, got %d", transcode.MaxRetainedSessions, len(got))
	}
	if got[0].ID != "sess-6" || got[0].FFmpegCommand == "" || got[0].ExitCode == nil || *got[0].ExitCode != 2 || len(got[0].StageHistory) != 1 || got[0].StderrTail != "rkmpp error output" {
		t.Fatalf("unexpected diagnostic session payload: %+v", got[0])
	}
}

func TestAdminAPICookieCSRFAndTrustedSecureRequest(t *testing.T) {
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
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc})
	adm, err := authSvc.CreateUser(ctx, "csrf_adm", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, adm.Username, "pass1234", "admin", auth.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cross-origin Cookie POST is rejected with 403.
	reqCross := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqCross.Host = "yijie.local:8096"
	reqCross.Header.Set("Origin", "https://evil.example.com")
	reqCross.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: tok})
	recCross := httptest.NewRecorder()
	srv.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin cookie POST, got %d", recCross.Code)
	}

	// 2. Sec-Fetch-Site: cross-site Cookie POST is rejected with 403.
	reqFetch := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqFetch.Host = "yijie.local:8096"
	reqFetch.Header.Set("Sec-Fetch-Site", "cross-site")
	reqFetch.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: tok})
	recFetch := httptest.NewRecorder()
	srv.ServeHTTP(recFetch, reqFetch)
	if recFetch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site cookie POST, got %d", recFetch.Code)
	}

	// 3. Same-origin Cookie POST succeeds.
	reqSame := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqSame.Host = "yijie.local:8096"
	reqSame.Header.Set("Origin", "http://yijie.local:8096")
	reqSame.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: tok})
	recSame := httptest.NewRecorder()
	srv.ServeHTTP(recSame, reqSame)
	if recSame.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin cookie POST, got %d: %s", recSame.Code, recSame.Body.String())
	}

	// 4. isSecureRequest ignores X-Forwarded-Proto from untrusted public IP, trusts loopback.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.10:12345"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if srv.isSecureRequest(reqUntrusted) {
		t.Fatalf("expected X-Forwarded-Proto from untrusted IP to be ignored")
	}
	reqLoop := httptest.NewRequest(http.MethodGet, "/", nil)
	reqLoop.RemoteAddr = "127.0.0.1:12345"
	reqLoop.Header.Set("X-Forwarded-Proto", "https")
	if !srv.isSecureRequest(reqLoop) {
		t.Fatalf("expected X-Forwarded-Proto from loopback proxy to be trusted")
	}
}

type stubAutoScrapeProvider struct {
	hits atomic.Int32
}

func (p *stubAutoScrapeProvider) Name() string { return "tmdb" }
func (p *stubAutoScrapeProvider) Search(_ context.Context, _ string, _ int, mediaType, _ string) ([]scraper.SearchCandidate, error) {
	p.hits.Add(1)
	return []scraper.SearchCandidate{{ExternalID: "42", Provider: "tmdb", MediaType: mediaType, Title: "Stub Movie", Year: 2024}}, nil
}
func (p *stubAutoScrapeProvider) FetchDetail(_ context.Context, externalID, _ string, _, _ int, _ string) (*scraper.MetadataDetail, error) {
	return &scraper.MetadataDetail{ExternalID: externalID, Provider: "tmdb", Title: "Stub Movie", Year: 2024}, nil
}
func (p *stubAutoScrapeProvider) DownloadImage(_ context.Context, _ string) ([]byte, error) {
	return nil, fmt.Errorf("no image")
}

func TestUnifiedScanHooksTriggerAutoScrapeAcrossEntryPoints(t *testing.T) {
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
	prov := &stubAutoScrapeProvider{}
	scrSvc := scraper.NewService(d.DB, cfg, events, prov)
	tm := tasks.NewManager()

	var libChangedCalls atomic.Int32
	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Scr: scrSvc, Tasks: tm, Events: events,
		OnLibraryChanged: func(_ string, _ []string) {
			libChangedCalls.Add(1)
		},
	})

	adm, err := authSvc.CreateUser(ctx, "scan_adm", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, adm.Username, "pass1234", "admin", auth.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir, "MovieOne.2024.mkv"), []byte("m1"), 0o644)

	lib, err := libSvc.CreateLibrary(ctx, "统一扫库", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := libSvc.SetScanInterval(ctx, lib.ID, 15); err != nil {
		t.Fatal(err)
	}

	// 1. Scheduled scan triggers unified auto-scrape & single OnLibraryChanged callback.
	if ran := libSvc.RunScheduledScans(ctx, time.Now().UTC()); ran != 1 {
		t.Fatalf("expected 1 scheduled scan run, got %d", ran)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && prov.hits.Load() < 1 {
		time.Sleep(25 * time.Millisecond)
	}
	if prov.hits.Load() != 1 || libChangedCalls.Load() != 1 {
		t.Fatalf("expected 1 auto-scrape hit and 1 OnLibraryChanged call after scheduled scan, got hits=%d changed=%d", prov.hits.Load(), libChangedCalls.Load())
	}

	// 2. Manual scan API triggers unified auto-scrape & single OnLibraryChanged callback (not duplicated).
	_ = os.WriteFile(filepath.Join(mediaDir, "MovieTwo.2024.mkv"), []byte("m2"), 0o644)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/libraries/"+lib.ID+"/scan", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 from manual scan, got %d: %s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && (prov.hits.Load() < 2 || libChangedCalls.Load() < 2) {
		time.Sleep(25 * time.Millisecond)
	}
	if prov.hits.Load() != 2 || libChangedCalls.Load() != 2 {
		t.Fatalf("expected total 2 auto-scrape hits and 2 OnLibraryChanged calls after manual scan, got hits=%d changed=%d", prov.hits.Load(), libChangedCalls.Load())
	}
}
