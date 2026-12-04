package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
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
