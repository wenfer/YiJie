package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
)

// R-M09: user_work_state is the single authoritative source for progress/favorites.
// Legacy user_item_data is a read-only projection and must converge on it, so an
// uncancelled favorite cannot resurrect via "whoever is non-zero wins" merging.
func TestB2R_M09UserWorkStateIsSingleSourceOfTruth(t *testing.T) {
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
	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)
	libSvc := library.NewService(d.DB, cfg, events)
	libSvc.SetWorkGraph(wg)
	libSvc.SetEventBus(bus)
	scrSvc := scraper.NewService(d.DB, cfg, events, nil)
	thSvc := thumbs.NewService(d.DB, cfg, nil, events)

	admin, err := authSvc.CreateUser(ctx, "adminb2", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "adminb2", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	movieDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(movieDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}
	mediaFile := filepath.Join(movieDir, "sample.mp4")
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err := os.WriteFile(mediaFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-08T08:00:00Z"
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, runtime_ticks, created_at, updated_at)
		VALUES('mov-1', ?, 'Movie', '示例电影', 6000000000, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, container, video_codec, audio_codec, width, height, size_bytes, runtime_ticks, created_at, updated_at)
		VALUES('src-1', 'mov-1', ?, ?, 'local', 'mp4', 'h264', 'aac', 1920, 1080, ?, 6000000000, ?, ?)
	`, lib.ID, mediaFile, len(payload), now, now); err != nil {
		t.Fatal(err)
	}
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{LocalKey: "local:mov-1"},
		Title:         "示例电影",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `UPDATE media_items SET work_id = ? WHERE id = 'mov-1'`, work.ID); err != nil {
		t.Fatal(err)
	}
	// Authoritative state: favorite cancelled (0), progress 100s, play_count 3.
	// Stale projection still has is_favorite=1 (the double-fact-source inconsistency).
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: admin.ID, WorkID: work.ID, PositionTicks: 1_000_000_000,
		PlayCount: 3, IsFavorite: false, LastPlayedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `UPDATE user_item_data SET is_favorite = 1 WHERE user_id = ? AND item_id = 'mov-1'`, admin.ID); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Scr: scrSvc, Thumbs: thSvc, Events: events, WorkGraph: wg})

	do := func(method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: adminTok})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Detail must trust user_work_state (cancelled favorite), not resurrect from stale projection.
	detailRec := do(http.MethodGet, "/api/v1/items/mov-1", nil)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("expected 200 detail, got %d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detail struct {
		UserData map[string]any `json:"user_data"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if fav, _ := detail.UserData["is_favorite"].(bool); fav {
		t.Fatalf("R-M09 reproduced: cancelled favorite resurrected in Web detail: %+v", detail.UserData)
	}

	// 2. A progress report must converge the projection to authoritative state, not OR-lock favorite to 1.
	sessRec := do(http.MethodPost, "/api/v1/player/items/mov-1/session", []byte(`{}`))
	if sessRec.Code != http.StatusOK {
		t.Fatalf("expected 200 session, got %d body=%s", sessRec.Code, sessRec.Body.String())
	}
	var sessOut struct {
		PlaySessionID string `json:"play_session_id"`
	}
	_ = json.Unmarshal(sessRec.Body.Bytes(), &sessOut)
	progBody, _ := json.Marshal(playerReportReq{
		ItemID: "mov-1", MediaSourceID: "src-1", PlaySessionID: sessOut.PlaySessionID,
		PositionSec: 150.5, PlayMethod: "DirectPlay",
	})
	if rec := do(http.MethodPost, "/api/v1/player/progress", progBody); rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 progress, got %d body=%s", rec.Code, rec.Body.String())
	}
	var projFav, authFav int
	var projPos, authPos int64
	if err := d.DB.QueryRow(`SELECT COALESCE(is_favorite,0), COALESCE(position_ticks,0) FROM user_item_data WHERE user_id = ? AND item_id = 'mov-1'`, admin.ID).Scan(&projFav, &projPos); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.QueryRow(`SELECT COALESCE(is_favorite,0), COALESCE(position_ticks,0) FROM user_work_state WHERE user_id = ? AND work_id = ?`, admin.ID, work.ID).Scan(&authFav, &authPos); err != nil {
		t.Fatal(err)
	}
	if projFav != 0 || authFav != 0 || projPos != authPos || projPos != 1_505_000_000 {
		t.Fatalf("R-M09 reproduced: projection/authority diverged: proj(fav=%d,pos=%d) auth(fav=%d,pos=%d)", projFav, projPos, authFav, authPos)
	}

	// 3. Field-level mutation of favorite must not clobber progress or play_count.
	if _, err := wg.PatchUserWorkState(ctx, kernel.UserWorkStatePatch{
		UserID: admin.ID, WorkID: work.ID, IsFavorite: boolPtr(true),
	}); err != nil {
		t.Fatalf("PatchUserWorkState: %v", err)
	}
	var playCount int
	if err := d.DB.QueryRow(`SELECT play_count FROM user_work_state WHERE user_id = ? AND work_id = ?`, admin.ID, work.ID).Scan(&playCount); err != nil {
		t.Fatal(err)
	}
	if playCount != 3 || authPos != 1_505_000_000 {
		t.Fatalf("favorite-only patch clobbered progress/play_count: playCount=%d", playCount)
	}
}

func boolPtr(v bool) *bool { return &v }
