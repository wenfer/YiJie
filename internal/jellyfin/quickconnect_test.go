package jellyfin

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
	"yijie/internal/telemetry"
)

func TestQuickConnectFullFlow(t *testing.T) {
	ctx := context.Background()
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
	u, err := authSvc.CreateUser(ctx, "tvuser", "tvpass123", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(database.DB, cfgMgr, authSvc, events, nil)

	// 1. Enabled -> true
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/QuickConnect/Enabled", nil))
	if rec.Code != http.StatusOK || string(bytes.TrimSpace(rec.Body.Bytes())) != "true" {
		t.Fatalf("expected QuickConnect/Enabled=true, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Initiate
	initReq := httptest.NewRequest("POST", "/QuickConnect/Initiate", nil)
	initReq.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Jellyfin TV", Device="AppleTV", DeviceId="tv-1", Version="1.0"`)
	initRec := httptest.NewRecorder()
	srv.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("QuickConnect/Initiate failed: %d %s", initRec.Code, initRec.Body.String())
	}
	var qc QuickConnectResult
	if err := json.Unmarshal(initRec.Body.Bytes(), &qc); err != nil {
		t.Fatal(err)
	}
	if qc.Authenticated || len(qc.Code) != 6 || qc.Secret == "" {
		t.Fatalf("unexpected QuickConnect initiate payload: %+v", qc)
	}

	// 3. Connect before authorization -> Authenticated=false
	connRec := httptest.NewRecorder()
	srv.ServeHTTP(connRec, httptest.NewRequest("GET", "/QuickConnect/Connect?secret="+qc.Secret, nil))
	if connRec.Code != http.StatusOK {
		t.Fatalf("QuickConnect/Connect failed: %d", connRec.Code)
	}
	var qcConn QuickConnectResult
	_ = json.Unmarshal(connRec.Body.Bytes(), &qcConn)
	if qcConn.Authenticated {
		t.Fatalf("expected Authenticated=false before approval")
	}

	// 4. Authorize code for tvuser
	if err := srv.AuthorizeQuickConnect(qc.Code, u.ID); err != nil {
		t.Fatalf("AuthorizeQuickConnect failed: %v", err)
	}

	// 5. Connect after authorization -> Authenticated=true
	connRec2 := httptest.NewRecorder()
	srv.ServeHTTP(connRec2, httptest.NewRequest("GET", "/QuickConnect/Connect?secret="+qc.Secret, nil))
	_ = json.Unmarshal(connRec2.Body.Bytes(), &qcConn)
	if !qcConn.Authenticated {
		t.Fatalf("expected Authenticated=true after approval")
	}

	// 6. Exchange secret for Jellyfin token
	authBody, _ := json.Marshal(map[string]string{"Secret": qc.Secret})
	authRec := httptest.NewRecorder()
	srv.ServeHTTP(authRec, httptest.NewRequest("POST", "/Users/AuthenticateWithQuickConnect", bytes.NewReader(authBody)))
	if authRec.Code != http.StatusOK {
		t.Fatalf("AuthenticateWithQuickConnect failed: %d %s", authRec.Code, authRec.Body.String())
	}
	var ar AuthResult
	if err := json.Unmarshal(authRec.Body.Bytes(), &ar); err != nil {
		t.Fatal(err)
	}
	if ar.AccessToken == "" || ar.User.Id != u.ID {
		t.Fatalf("unexpected auth result: %+v", ar)
	}

	// 7. Token works on /Users/Me
	meReq := httptest.NewRequest("GET", "/Users/Me", nil)
	meReq.Header.Set("X-Emby-Token", ar.AccessToken)
	meRec := httptest.NewRecorder()
	srv.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected /Users/Me 200 with QuickConnect token, got %d", meRec.Code)
	}
}
