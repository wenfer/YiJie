package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
)

// TestRG12ItemDetailHidesInternalFieldsFromPlainViewers: R-G12 — users whose
// only relevant permission is PermMediaPlay must not receive server-internal
// fields (nfo_*, sources[].file_path / strm_target / probe_error,
// subtitles[].file_path). Only library administrators do.
func TestRG12ItemDetailHidesInternalFieldsFromPlainViewers(t *testing.T) {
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
	thumbSvc := thumbs.NewService(d.DB, cfg, nil, events)
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Thumbs: thumbSvc, Events: events})

	if _, err := authSvc.CreateUser(ctx, "root", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "root", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	// Custom role holding only media-play permission.
	roleBody, _ := json.Marshal(map[string]any{
		"name":        "viewer",
		"permissions": []string{auth.PermMediaPlay},
	})
	req := httptest.NewRequest("POST", "/api/v1/roles", bytes.NewReader(roleBody))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create viewer role failed: %d %s", rec.Code, rec.Body.String())
	}
	var role struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &role)

	userBody, _ := json.Marshal(map[string]any{
		"username": "plainviewer",
		"password": "view12345",
		"role_id":  role.ID,
	})
	req = httptest.NewRequest("POST", "/api/v1/users", bytes.NewReader(userBody))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create viewer user failed: %d %s", rec.Code, rec.Body.String())
	}

	// Viewer logs in via the Web admin login endpoint.
	loginBody, _ := json.Marshal(map[string]any{"username": "plainviewer", "password": "view12345"})
	req = httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBody))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer login failed: %d %s", rec.Code, rec.Body.String())
	}
	var loginRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &loginRes)

	// Seed a movie item with one media source and one external subtitle row.
	lib, err := libSvc.CreateLibrary(ctx, "RG12电影", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}
	const itemID = "rg12item0000000000000000000001"
	_, err = d.DB.ExecContext(ctx,
		`INSERT INTO media_items(id, library_id, title, type, nfo_path, scrape_status, scrape_error, missing, created_at, updated_at)
		 VALUES(?, ?, ?, 'Movie', ?, 'failed', 'tmdb timeout: internal upstream detail', 0, '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z')`,
		itemID, lib.ID, "RG12 电影", "/data/movies/rg12/x.nfo")
	if err != nil {
		t.Fatalf("seed media item: %v", err)
	}
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO media_sources(id, item_id, library_id, file_path, kind, priority, created_at, updated_at)
		 VALUES('rg12src00000000000000000000001', ?, ?, '/data/movies/rg12/x.mkv', 'local', 100, '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z')`,
		itemID, lib.ID); err != nil {
		t.Fatalf("seed media source: %v", err)
	}
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO external_subtitles(id, source_id, item_id, stream_index, file_path, language, title, codec, is_default)
		 VALUES('rg12sub0000000000000000000001', 'rg12src00000000000000000000001', ?, 0, '/data/movies/rg12/x.zh.srt', 'zh', '中文字幕', 'srt', 1)`,
		itemID); err != nil {
		t.Fatalf("seed subtitle: %v", err)
	}
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO media_thumbnails(id, item_id, source_id, kind, interval_sec, index_num, timestamp_ms, image_path, width, height, created_at)
		 VALUES('rg12th00000000000000000000001', ?, 'rg12src00000000000000000000001', 'preview', 10, 0, 5000, '/var/lib/yijie/thumbs/rg12/preview_10_0000.jpg', 320, 180, '2026-12-28T00:00:00Z')`,
		itemID); err != nil {
		t.Fatalf("seed thumbnail: %v", err)
	}

	getDetail := func(token string) map[string]any {
		req := httptest.NewRequest("GET", "/api/v1/items/"+itemID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET item detail failed: %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	forbiddenKeys := []string{"nfo_path", "nfo_root", "nfo_target_path", "nfo_preview_xml", "nfo_disk_xml", "scrape_error"}
	viewerResp := getDetail(loginRes.Token)
	for _, k := range forbiddenKeys {
		if _, exists := viewerResp[k]; exists {
			t.Fatalf("plain viewer must not see %q", k)
		}
	}
	sourcesRaw, _ := json.Marshal(viewerResp["sources"])
	sourcesJSON := string(sourcesRaw)
	for _, leak := range []string{"file_path", "strm_target", "probe_error"} {
		if strings.Contains(sourcesJSON, leak) {
			t.Fatalf("plain viewer sources must not expose %q: %s", leak, sourcesJSON)
		}
	}
	subsRaw, _ := json.Marshal(viewerResp["subtitles"])
	if strings.Contains(string(subsRaw), "file_path") {
		t.Fatalf("plain viewer subtitles must not expose file_path: %s", subsRaw)
	}
	thumbsRaw, _ := json.Marshal(viewerResp["thumbnails"])
	if strings.Contains(string(thumbsRaw), "image_path") || strings.Contains(string(thumbsRaw), "/var/lib/yijie") {
		t.Fatalf("plain viewer thumbnails must not expose host image_path: %s", thumbsRaw)
	}
	if !strings.Contains(string(thumbsRaw), "image_url") {
		t.Fatalf("plain viewer thumbnails must retain image_url: %s", thumbsRaw)
	}

	// List endpoint (/api/v1/items) must also hide scrape_error from plain viewers.
	listReq := httptest.NewRequest("GET", "/api/v1/items", nil)
	listReq.Header.Set("Authorization", "Bearer "+loginRes.Token)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/v1/items failed: %d %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), "scrape_error") {
		t.Fatalf("plain viewer /api/v1/items must not expose scrape_error: %s", listRec.Body.String())
	}

	adminResp := getDetail(adminTok)
	for _, k := range forbiddenKeys {
		if _, exists := adminResp[k]; !exists {
			t.Fatalf("library admin must still see %q", k)
		}
	}
	adminThumbsRaw, _ := json.Marshal(adminResp["thumbnails"])
	if strings.Contains(string(adminThumbsRaw), "image_path") || strings.Contains(string(adminThumbsRaw), "/var/lib/yijie") {
		t.Fatalf("thumbnails JSON must not expose host image_path: %s", adminThumbsRaw)
	}

	adminListReq := httptest.NewRequest("GET", "/api/v1/items", nil)
	adminListReq.Header.Set("Authorization", "Bearer "+adminTok)
	adminListRec := httptest.NewRecorder()
	srv.ServeHTTP(adminListRec, adminListReq)
	if adminListRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/items failed: %d %s", adminListRec.Code, adminListRec.Body.String())
	}
	if !strings.Contains(adminListRec.Body.String(), "scrape_error") {
		t.Fatalf("library admin /api/v1/items must still see scrape_error: %s", adminListRec.Body.String())
	}
}
