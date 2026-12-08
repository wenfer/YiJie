package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/discover"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
)

func TestDiscoverEndpointsRBACValidationAndHeaders(t *testing.T) {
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
	scrSvc := scraper.NewService(d.DB, cfg, events, nil)
	discSvc := discover.NewService(d.DB, cfg, scrSvc)

	// Mock image server to verify HTTP headers on /api/v1/discover/image.
	validPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	}
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(validPNG)
	}))
	defer imgSrv.Close()
	imgURL, _ := url.Parse(imgSrv.URL)
	_ = cfg.Update(func(c *config.Config) error {
		c.TMDBImageBaseURL = imgSrv.URL + "/t/p/w500"
		return nil
	})
	discSvc.ImageProxy().SetHTTPClientForTest(imgSrv.Client(), imgURL.Hostname())

	srv := NewServer(Deps{
		DB: d.DB, Cfg: cfg, Auth: authSvc, Scr: scrSvc, Discover: discSvc, Events: events,
	})

	// Create admin + custom admin.access-only user.
	if _, err := authSvc.CreateUser(ctx, "root", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	viewerRole, err := authSvc.CreateRole(ctx, auth.RoleInput{
		Name:        "发现只读员",
		Permissions: []string{auth.PermAdminAccess},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username: "discoverer",
		Password: "pass1234",
		RoleID:   viewerRole.ID,
	}); err != nil {
		t.Fatal(err)
	}
	_, viewerTok, err := authSvc.Authenticate(ctx, "discoverer", "pass1234", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated -> 401.
	unauthRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthRec, httptest.NewRequest("GET", "/api/v1/discover/status", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /discover/status, got %d", unauthRec.Code)
	}

	// 2. admin.access-only user -> 200 on /discover/status and genres.anime has no 'animation'.
	req := httptest.NewRequest("GET", "/api/v1/discover/status", nil)
	req.Header.Set("Authorization", "Bearer "+viewerTok)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin.access user, got %d %s", rec.Code, rec.Body.String())
	}
	var st discover.StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	for _, g := range st.Genres.Anime {
		if g.ID == "animation" {
			t.Fatalf("genres.anime must not contain animation")
		}
	}

	// 3. Detail param validation rejects invalid provider/mediaType/non-digit ID with 400.
	for _, badPath := range []string{
		"/api/v1/discover/detail/imdb/movie/123",
		"/api/v1/discover/detail/tmdb/anime/123",
		"/api/v1/discover/detail/tmdb/movie/abc",
	} {
		dReq := httptest.NewRequest("GET", badPath, nil)
		dReq.Header.Set("Authorization", "Bearer "+viewerTok)
		dRec := httptest.NewRecorder()
		srv.ServeHTTP(dRec, dReq)
		if dRec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", badPath, dRec.Code)
		}
	}

	// 4. Feedback POST + DELETE.
	fbBody, _ := json.Marshal(map[string]any{
		"canonical_key": "tmdb:movie:550",
		"media_type":    "movie",
		"tmdb_id":       "550",
		"action":        "not_interested",
		"genres":        []string{"剧情"},
	})
	fbReq := httptest.NewRequest("POST", "/api/v1/discover/feedback", bytes.NewReader(fbBody))
	fbReq.Header.Set("Authorization", "Bearer "+viewerTok)
	fbRec := httptest.NewRecorder()
	srv.ServeHTTP(fbRec, fbReq)
	if fbRec.Code != http.StatusOK {
		t.Fatalf("POST /discover/feedback failed: %d %s", fbRec.Code, fbRec.Body.String())
	}

	delReq := httptest.NewRequest("DELETE", "/api/v1/discover/feedback?canonical_key=tmdb:movie:550", nil)
	delReq.Header.Set("Authorization", "Bearer "+viewerTok)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /discover/feedback failed: %d %s", delRec.Code, delRec.Body.String())
	}

	// 5. Image proxy headers (Content-Type, nosniff, CSP, Cache-Control) & path traversal rejection.
	imgReq := httptest.NewRequest("GET", "/api/v1/discover/image?provider=tmdb&size=w500&path=/ok.jpg", nil)
	imgReq.Header.Set("Authorization", "Bearer "+viewerTok)
	imgRec := httptest.NewRecorder()
	srv.ServeHTTP(imgRec, imgReq)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("GET /discover/image failed: %d %s", imgRec.Code, imgRec.Body.String())
	}
	if ct := imgRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("expected image/png, got %q", ct)
	}
	if csp := imgRec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'" {
		t.Fatalf("expected strict CSP, got %q", csp)
	}
	if nosniff := imgRec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected nosniff, got %q", nosniff)
	}
	if cc := imgRec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=604800") {
		t.Fatalf("expected private 7d Cache-Control, got %q", cc)
	}

	badImgReq := httptest.NewRequest("GET", "/api/v1/discover/image?provider=tmdb&size=w500&path=/../etc/passwd.jpg", nil)
	badImgReq.Header.Set("Authorization", "Bearer "+viewerTok)
	badImgRec := httptest.NewRecorder()
	srv.ServeHTTP(badImgRec, badImgReq)
	if badImgRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on path traversal, got %d", badImgRec.Code)
	}

	// 6. Favorites POST -> GET -> DELETE lifecycle.
	favBody, _ := json.Marshal(map[string]any{
		"canonical_key": "tmdb:movie:27205",
		"provider":      "tmdb",
		"media_type":    "movie",
		"tmdb_id":       "27205",
		"title":         "盗梦空间",
		"year":          2010,
		"genres":        []string{"科幻"},
		"rating":        8.4,
		"poster_url":    "/api/v1/discover/image?provider=tmdb&size=w500&path=/ok.jpg",
	})
	addFavReq := httptest.NewRequest("POST", "/api/v1/discover/favorites", bytes.NewReader(favBody))
	addFavReq.Header.Set("Authorization", "Bearer "+viewerTok)
	addFavRec := httptest.NewRecorder()
	srv.ServeHTTP(addFavRec, addFavReq)
	if addFavRec.Code != http.StatusOK {
		t.Fatalf("POST /discover/favorites failed: %d %s", addFavRec.Code, addFavRec.Body.String())
	}

	listFavReq := httptest.NewRequest("GET", "/api/v1/discover/favorites?media_type=all", nil)
	listFavReq.Header.Set("Authorization", "Bearer "+viewerTok)
	listFavRec := httptest.NewRecorder()
	srv.ServeHTTP(listFavRec, listFavReq)
	if listFavRec.Code != http.StatusOK {
		t.Fatalf("GET /discover/favorites failed: %d %s", listFavRec.Code, listFavRec.Body.String())
	}
	var favResp discover.FavoritesResponse
	if err := json.Unmarshal(listFavRec.Body.Bytes(), &favResp); err != nil {
		t.Fatalf("decode favorites resp: %v", err)
	}
	if favResp.TotalResults != 1 || favResp.Items[0].CanonicalKey != "tmdb:movie:27205" || !favResp.Items[0].Favorited {
		t.Fatalf("unexpected favorites response: %+v", favResp)
	}

	delFavReq := httptest.NewRequest("DELETE", "/api/v1/discover/favorites?canonical_key=tmdb:movie:27205", nil)
	delFavReq.Header.Set("Authorization", "Bearer "+viewerTok)
	delFavRec := httptest.NewRecorder()
	srv.ServeHTTP(delFavRec, delFavReq)
	if delFavRec.Code != http.StatusOK {
		t.Fatalf("DELETE /discover/favorites failed: %d %s", delFavRec.Code, delFavRec.Body.String())
	}
}
