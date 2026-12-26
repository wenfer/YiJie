package jellyfin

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

func TestB1JellyfinProgressPlayedFavoriteRBAC(t *testing.T) {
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
	jf := NewServer(d.DB, cfg, authSvc, events, nil)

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
	kid, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "kid_b1",
		Password:          "kidpass123",
		Role:              auth.RoleUser,
		AllowAllLibraries: &allowAll,
		AllowedLibraryIDs: []string{"lib-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "other_b1",
		Password:          "otherpass123",
		Role:              auth.RoleUser,
		AllowAllLibraries: &allowAll,
		AllowedLibraryIDs: []string{"lib-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, kidTok, err := authSvc.Authenticate(ctx, "kid_b1", "kidpass123", "jellyfin", auth.ClientInfo{ClientName: "Infuse", DeviceID: "kid-dev"})
	if err != nil {
		t.Fatal(err)
	}

	// other 用户创建的播放会话 ps-other。
	_, err = d.DB.ExecContext(ctx, `INSERT INTO playback_sessions(play_session_id, user_id, item_id, client_name, device_name, device_id, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
		VALUES('ps-other', ?, 'itm-b', 'Infuse', 'TV', 'tv-other', 0, 0, 'playing', 1, ?, ?)`, other.ID, now, now)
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
		req.Header.Set("X-Emby-Token", kidTok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		jf.ServeHTTP(rec, req)
		return rec
	}

	// 1. 受限库 itemA 的已播/收藏标记必须拒绝且不写库。
	if rec := do("POST", "/Users/"+kid.ID+"/PlayedItems/itm-a", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 marking forbidden library item played, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/Users/"+kid.ID+"/FavoriteItems/itm-a", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 favoriting forbidden library item, got %d: %s", rec.Code, rec.Body.String())
	}
	var cnt int
	_ = d.DB.QueryRow(`SELECT COUNT(1) FROM user_item_data WHERE user_id = ? AND item_id = 'itm-a'`, kid.ID).Scan(&cnt)
	if cnt != 0 {
		t.Fatalf("expected 0 user_item_data rows for forbidden itemA, got %d", cnt)
	}

	// 1b. Legacy PlayingItems 同样受库可见性约束。
	if rec := do("POST", "/Users/"+kid.ID+"/PlayingItems/itm-a", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 legacy PlayingItems on restricted itemA, got %d", rec.Code)
	}
	if rec := do("POST", "/Users/"+kid.ID+"/PlayingItems/itm-a/Progress", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 legacy PlayingItems Progress on restricted itemA, got %d", rec.Code)
	}
	if rec := do("DELETE", "/Users/"+kid.ID+"/PlayingItems/itm-a", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 legacy PlayingItems Stop on restricted itemA, got %d", rec.Code)
	}

	// 2. Sessions/Playing 写受限库 itemA 进度 -> 拒绝且不写 user_item_data。
	if rec := do("POST", "/Sessions/Playing", map[string]any{"ItemId": "itm-a", "PlaySessionId": "ps-kid-new", "PositionTicks": 9999999}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Playing restricted itemA, got %d", rec.Code)
	}
	// 3. Sessions/Playing 冒用他人 ps-other 会话 ID 更新 itemB -> 拒绝。
	if rec := do("POST", "/Sessions/Playing", map[string]any{"ItemId": "itm-b", "PlaySessionId": "ps-other", "PositionTicks": 555}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 hijacking other user's PlaySessionId in Playing, got %d", rec.Code)
	}
	// 4. Progress 写入受限库 itemA（会话不存在时也不允许绕过）-> 拒绝。
	if rec := do("POST", "/Sessions/Playing/Progress", map[string]any{"ItemId": "itm-a", "PlaySessionId": "ps-kid-2", "PositionTicks": 777}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Progress for restricted itemA, got %d", rec.Code)
	}
	// 5. Progress 用本人新会话 ID 携带与已有会话不同的 ItemId 串集 -> 拒绝。
	_, err = d.DB.ExecContext(ctx, `INSERT INTO playback_sessions(play_session_id, user_id, item_id, client_name, device_name, device_id, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
		VALUES('ps-kid-own', ?, 'itm-b', 'Infuse', 'TV', 'kid-dev', 0, 0, 'playing', 1, ?, ?)`, kid.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	if rec := do("POST", "/Sessions/Playing/Progress", map[string]any{"ItemId": "itm-a", "PlaySessionId": "ps-kid-own", "PositionTicks": 123456}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Progress when session item_id mismatches req.ItemId, got %d", rec.Code)
	}

	var pos int64
	_ = d.DB.QueryRow(`SELECT COALESCE((SELECT position_ticks FROM user_item_data WHERE user_id = ? AND item_id = 'itm-a'), 0)`, kid.ID).Scan(&pos)
	if pos != 0 {
		t.Fatalf("restricted itemA progress was modified: %d", pos)
	}
}
