package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

func TestB1WebPlayerProgressAndTranscodeStatusOwnership(t *testing.T) {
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

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib-a','A','movie','[]',?,?),('lib-b','B','movie','[]',?,?)
	`, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, runtime_ticks, created_at, updated_at) VALUES
		('itm-a','lib-a','Movie','Item A',6000000000,?,?), ('itm-b','lib-b','Movie','Item B',6000000000,?,?)
	`, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}

	allowAll := false
	viewer, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "viewer_b1",
		Password:          "viewer123",
		Role:              auth.RoleUser,
		AllowAllLibraries: &allowAll,
		AllowedLibraryIDs: []string{"lib-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "viewer_b1", "viewer123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{Username: "other_web_b1", Password: "other12345", Role: auth.RoleUser})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `INSERT INTO playback_sessions(play_session_id, user_id, item_id, client_name, device_name, device_id, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
		VALUES('web-ps-other', ?, 'itm-a', 'Web', 'Browser', 'other-dev', 100, 0, 'playing', 1, ?, ?)`, other.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `INSERT INTO playback_sessions(play_session_id, user_id, item_id, client_name, device_name, device_id, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
		VALUES('web-ps-stopped', ?, 'itm-a', 'Web', 'Browser', 'web-'+?, 0, 0, 'stopped', 1, ?, ?)`, viewer.ID, viewer.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. 写他人播放会话进度（即使该 item 自己有权限）也必须拒绝且不写进度。
	if rec := do("POST", "/api/v1/player/progress", map[string]any{
		"item_id": "itm-a", "play_session_id": "web-ps-other", "position_sec": 123,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for writing progress to other user's session, got %d: %s", rec.Code, rec.Body.String())
	}

	// 1b. 对他人播放会话发送停止请求同样拒绝。
	if rec := do("POST", "/api/v1/player/stop", map[string]any{
		"item_id": "itm-a", "play_session_id": "web-ps-other", "position_sec": 123,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 stopping other user's session, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. 受限库 itemB 进度必须拒绝。
	if rec := do("POST", "/api/v1/player/progress", map[string]any{
		"item_id": "itm-b", "play_session_id": "web-ps-new-b", "position_sec": 50,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for restricted itemB progress, got %d", rec.Code)
	}

	// 3. 已停止会话迟到进度不得再写入 user_item_data。
	if rec := do("POST", "/api/v1/player/progress", map[string]any{
		"item_id": "itm-a", "play_session_id": "web-ps-stopped", "position_sec": 456,
	}); rec.Code != http.StatusNoContent && rec.Code != http.StatusConflict && rec.Code != http.StatusForbidden {
		t.Fatalf("unexpected status for stopped session progress: %d", rec.Code)
	}

	var pos int64
	_ = d.DB.QueryRow(`SELECT COALESCE((SELECT position_ticks FROM user_item_data WHERE user_id = ? AND item_id = 'itm-a'), 0)`, viewer.ID).Scan(&pos)
	if pos != 0 {
		t.Fatalf("expected user progress NOT modified by hijacked/stopped session reports, got position_ticks=%d", pos)
	}

	// 4. 他人转码会话状态查询必须 403（不泄露是否存在该会话或参数）。
	if rec := do("GET", "/api/v1/player/transcode/web-ps-other", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 querying other user's transcode session status, got %d", rec.Code)
	}
}
