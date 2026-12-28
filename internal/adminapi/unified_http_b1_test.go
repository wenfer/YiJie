package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

// R-M19: HTTP 预检支持 multipart 流上传并返回绑定暂存文件的 preflight_token；恢复凭 token 不再重复上传整包。
func TestB1UnifiedHTTPMultipartPreflightAndTokenRestore(t *testing.T) {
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
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Events: events})

	if _, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{Username: "admin_b1u", Password: "admin12345", Role: auth.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "admin_b1u", "admin12345", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Binary export streams directly as gzip attachment.
	expReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/unified-backup/export", nil)
	expReq.Header.Set("Authorization", "Bearer "+tok)
	expRec := httptest.NewRecorder()
	srv.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || expRec.Body.Len() == 0 {
		t.Fatalf("export failed: code=%d body=%s", expRec.Code, expRec.Body.String())
	}

	// 2. Preflight via multipart/form-data file upload.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "backup.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(fw, bytes.NewReader(expRec.Body.Bytes())); err != nil {
		t.Fatal(err)
	}
	_ = mw.WriteField("validate_dirs", "false")
	_ = mw.Close()

	preReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/unified-backup/preflight", &buf)
	preReq.Header.Set("Authorization", "Bearer "+tok)
	preReq.Header.Set("Content-Type", mw.FormDataContentType())
	preRec := httptest.NewRecorder()
	srv.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from multipart preflight, got %d: %s", preRec.Code, preRec.Body.String())
	}
	var preResp map[string]any
	_ = json.Unmarshal(preRec.Body.Bytes(), &preResp)
	if preResp["valid"] != true {
		t.Fatalf("expected valid=true from preflight, got %s", preRec.Body.String())
	}
	tokenStr, _ := preResp["preflight_token"].(string)
	shaStr, _ := preResp["archive_sha256"].(string)
	if tokenStr == "" || shaStr == "" {
		t.Fatalf("expected preflight_token and archive_sha256 in response, got %s", preRec.Body.String())
	}

	// 3. Restore using preflight_token without re-uploading archive bytes.
	restBody, _ := json.Marshal(map[string]any{
		"preflight_token": tokenStr,
		"archive_sha256":  shaStr,
		"validate_dirs":   false,
		"refills":         map[string]string{"system:tmdb_api_key": "HTTP_REFILL_KEY"},
	})
	restReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/unified-backup/restore", bytes.NewReader(restBody))
	restReq.Header.Set("Authorization", "Bearer "+tok)
	restReq.Header.Set("Content-Type", "application/json")
	restRec := httptest.NewRecorder()
	srv.ServeHTTP(restRec, restReq)
	if restRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from token restore, got %d: %s", restRec.Code, restRec.Body.String())
	}
	var restResp map[string]any
	_ = json.Unmarshal(restRec.Body.Bytes(), &restResp)
	if staged, _ := restResp["staged_db_path"].(string); staged == "" {
		t.Fatalf("expected staged_db_path in restore response, got %s", restRec.Body.String())
	}
	// Must NOT apply refill online before restart.
	if cfg.Get().TMDBAPIKey == "HTTP_REFILL_KEY" {
		t.Fatal("restore must not apply refill online before restart")
	}
}

func TestHandleCreateBackupAtomicAndCleansUpOnCancel(t *testing.T) {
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
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Events: events})

	if _, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{Username: "admin_bak", Password: "admin12345", Role: auth.RoleAdmin}); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "admin_bak", "admin12345", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Canceled request reaching handleCreateBackup -> 500, no .db and no .tmp files left in BackupsDir.
	cCtx, cancel := context.WithCancel(ctx)
	cancel()
	failReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backup", nil).WithContext(cCtx)
	failRec := httptest.NewRecorder()
	srv.handleCreateBackup(failRec, failReq)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on canceled backup request, got %d: %s", failRec.Code, failRec.Body.String())
	}
	if entries, _ := os.ReadDir(cfg.BackupsDir()); len(entries) != 0 {
		t.Fatalf("expected no leftover files after canceled manual backup, got %d", len(entries))
	}

	// 2. Normal request -> 200 OK, verified backup file exists, no .tmp left behind.
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backup", nil)
	okReq.Header.Set("Authorization", "Bearer "+tok)
	okRec := httptest.NewRecorder()
	srv.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on manual backup, got %d: %s", okRec.Code, okRec.Body.String())
	}
	var resp map[string]string
	_ = json.Unmarshal(okRec.Body.Bytes(), &resp)
	if resp["backup_path"] == "" {
		t.Fatalf("missing backup_path in response: %s", okRec.Body.String())
	}
	if err := db.VerifyBackupIntegrity(ctx, resp["backup_path"]); err != nil {
		t.Fatalf("manual backup integrity failed: %v", err)
	}
	if tmps, _ := filepath.Glob(filepath.Join(cfg.BackupsDir(), ".*.tmp")); len(tmps) != 0 {
		t.Fatalf("unexpected hidden temp files left behind: %v", tmps)
	}
}
