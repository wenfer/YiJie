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
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
)

type stubPlayerStreamResolver func(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error)

func (f stubPlayerStreamResolver) ResolveStream(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
	return f(ctx, req)
}

func TestAdminPlayerSessionStreamSubtitlesAndProgress(t *testing.T) {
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
	scrSvc := scraper.NewService(d.DB, cfg, events, nil)
	thSvc := thumbs.NewService(d.DB, cfg, nil, events)

	admin, err := authSvc.CreateUser(ctx, "adminplayer", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "adminplayer", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	_, jfTok, err := authSvc.Authenticate(ctx, "adminplayer", "secret123", "jellyfin", auth.ClientInfo{ClientName: "Jellyfin"})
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
	mediaPayload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	if err := os.WriteFile(mediaFile, mediaPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	subFile := filepath.Join(movieDir, "sample.ass")
	assContent := "[Script Info]\nTitle: Demo\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:01.00,0:00:03.50,Default,,0,0,0,,{\\an8}你好影院\n"
	if err := os.WriteFile(subFile, []byte(assContent), 0o644); err != nil {
		t.Fatal(err)
	}

	now := "2026-12-08T08:00:00Z"
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, runtime_ticks, created_at, updated_at)
		VALUES('mov-1', ?, 'Movie', '示例电影', 6000000000, ?, ?)
	`, lib.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, container, video_codec, audio_codec, width, height, size_bytes, runtime_ticks, created_at, updated_at)
		VALUES('src-1', 'mov-1', ?, ?, 'local', 'mp4', 'h264', 'aac', 1920, 1080, ?, 6000000000, ?, ?)
	`, lib.ID, mediaFile, len(mediaPayload), now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO external_subtitles(id, item_id, source_id, stream_index, file_path, language, title, codec, is_default)
		VALUES('sub-100', 'mov-1', 'src-1', 100, ?, 'chi', '特效中字', 'ass', 1)
	`, subFile)
	if err != nil {
		t.Fatal(err)
	}

	// Series + Episode test fixture
	_, _ = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, created_at, updated_at)
		VALUES('ser-1', ?, 'Series', '测试剧集', ?, ?)
	`, lib.ID, now, now)
	_, _ = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, series_id, type, title, season_number, episode_number, runtime_ticks, created_at, updated_at)
		VALUES('ep-1', ?, 'ser-1', 'Episode', '第一集', 1, 1, 3000000000, ?, ?),
		      ('ep-2', ?, 'ser-1', 'Episode', '第二集', 1, 2, 3000000000, ?, ?)
	`, lib.ID, now, now, lib.ID, now, now)
	ep1File := filepath.Join(movieDir, "ep1.mp4")
	ep2File := filepath.Join(movieDir, "ep2.mp4")
	if err := os.WriteFile(ep1File, mediaPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep2File, mediaPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, container, video_codec, audio_codec, width, height, size_bytes, runtime_ticks, created_at, updated_at)
		VALUES('src-ep1', 'ep-1', ?, ?, 'local', 'mp4', 'h264', 'aac', 1920, 1080, ?, 3000000000, ?, ?),
		      ('src-ep2', 'ep-2', ?, ?, 'local', 'mp4', 'h264', 'aac', 1920, 1080, ?, 3000000000, ?, ?)
	`, lib.ID, ep1File, len(mediaPayload), now, now, lib.ID, ep2File, len(mediaPayload), now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.DB.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, 'ep-1', 1500000000, 1, 1, 0, ?, ?)
	`, admin.ID, now, now)

	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Scr: scrSvc, Thumbs: thSvc, Events: events})

	// 1. Auth isolation: no cookie / Jellyfin token rejected with 401
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/player/items/mov-1/session", nil)
	unauthRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}
	jfReq := httptest.NewRequest(http.MethodPost, "/api/v1/player/items/mov-1/session", nil)
	jfReq.Header.Set("Authorization", "Bearer "+jfTok)
	jfRec := httptest.NewRecorder()
	srv.ServeHTTP(jfRec, jfReq)
	if jfRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for jellyfin token on player route, got %d", jfRec.Code)
	}

	doAdmin := func(method, path string, body []byte, hdrs map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: adminTok})
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 2. Movie session loads sources + external ASS subtitle + quality presets
	sessRec := doAdmin(http.MethodPost, "/api/v1/player/items/mov-1/session", []byte(`{}`), nil)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("expected 200 player session, got %d body=%s", sessRec.Code, sessRec.Body.String())
	}
	var sessOut struct {
		PlaySessionID  string                `json:"play_session_id"`
		ItemID         string                `json:"item_id"`
		SubtitleTracks []playerSubtitleTrack `json:"subtitle_tracks"`
		QualityPresets []playerQualityPreset `json:"quality_presets"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sessOut); err != nil {
		t.Fatal(err)
	}
	if sessOut.PlaySessionID == "" || sessOut.ItemID != "mov-1" || len(sessOut.SubtitleTracks) != 1 || !sessOut.SubtitleTracks[0].IsASS {
		t.Fatalf("unexpected player session output: %+v", sessOut)
	}

	// 3. Series session auto-resolves to next unwatched ep-2
	serRec := doAdmin(http.MethodPost, "/api/v1/player/items/ser-1/session", []byte(`{}`), nil)
	if serRec.Code != http.StatusOK {
		t.Fatalf("expected 200 series session, got %d body=%s", serRec.Code, serRec.Body.String())
	}
	var serOut struct {
		ItemID        string            `json:"item_id"`
		PrevEpisodeID string            `json:"prev_episode_id"`
		Seasons       []playerSeasonNav `json:"seasons"`
	}
	_ = json.Unmarshal(serRec.Body.Bytes(), &serOut)
	if serOut.ItemID != "ep-2" || serOut.PrevEpisodeID != "ep-1" || len(serOut.Seasons) != 1 || len(serOut.Seasons[0].Episodes) != 2 {
		t.Fatalf("unexpected series resolution: %+v", serOut)
	}

	// 4. Range 206 stream
	streamRec := doAdmin(http.MethodGet, "/api/v1/player/items/mov-1/stream?source_id=src-1", nil, map[string]string{"Range": "bytes=0-9"})
	if streamRec.Code != http.StatusPartialContent || streamRec.Body.String() != "0123456789" {
		t.Fatalf("expected 206 partial content '0123456789', got status=%d body=%q", streamRec.Code, streamRec.Body.String())
	}

	// 5. External ASS -> WebVTT subtitle route
	subRec := doAdmin(http.MethodGet, "/api/v1/player/items/mov-1/subtitles/src-1/100.vtt", nil, nil)
	if subRec.Code != http.StatusOK || !strings.HasPrefix(subRec.Body.String(), "WEBVTT") || !strings.Contains(subRec.Body.String(), "你好影院") {
		t.Fatalf("unexpected subtitle response: status=%d body=%q", subRec.Code, subRec.Body.String())
	}

	// 6. Progress + Stop persist in user_item_data & playback_sessions
	progBody, _ := json.Marshal(playerReportReq{
		ItemID:        "mov-1",
		MediaSourceID: "src-1",
		PlaySessionID: sessOut.PlaySessionID,
		PositionSec:   125.5,
		PlayMethod:    "DirectPlay",
	})
	progRec := doAdmin(http.MethodPost, "/api/v1/player/progress", progBody, nil)
	if progRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on progress, got %d", progRec.Code)
	}
	stopRec := doAdmin(http.MethodPost, "/api/v1/player/stop", progBody, nil)
	if stopRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on stop, got %d", stopRec.Code)
	}
	var savedTicks int64
	var state string
	_ = d.DB.QueryRowContext(ctx, `SELECT position_ticks FROM user_item_data WHERE user_id = ? AND item_id = 'mov-1'`, admin.ID).Scan(&savedTicks)
	_ = d.DB.QueryRowContext(ctx, `SELECT state FROM playback_sessions WHERE play_session_id = ?`, sessOut.PlaySessionID).Scan(&state)
	if savedTicks != 1255000000 || state != "stopped" {
		t.Fatalf("expected savedTicks=1255000000 state=stopped, got ticks=%d state=%q", savedTicks, state)
	}
}

func TestBuildQualityPresetsWidescreen1080pAnd4K(t *testing.T) {
	labelsOf := func(presets []playerQualityPreset) []string {
		out := make([]string, 0, len(presets))
		for _, p := range presets {
			out = append(out, p.Label)
		}
		return out
	}

	// 1920x800 HEVC 3.2 Mbps -> 自动 / 原画 / 1080p / 720p / 480p
	p1080 := buildQualityPresets(1920, 800, 3_200_000)
	got1080 := strings.Join(labelsOf(p1080), " / ")
	if got1080 != "自动 / 原画 / 1080p / 720p / 480p" {
		t.Fatalf("1920x800 HEVC 3.2Mbps presets = %q, want %q", got1080, "自动 / 原画 / 1080p / 720p / 480p")
	}

	// 3840x1600 widescreen 4K -> 自动 / 原画 / 4K / 1080p / 720p / 480p
	p4k := buildQualityPresets(3840, 1600, 12_000_000)
	got4k := strings.Join(labelsOf(p4k), " / ")
	if got4k != "自动 / 原画 / 4K / 1080p / 720p / 480p" {
		t.Fatalf("3840x1600 4K presets = %q, want %q", got4k, "自动 / 原画 / 4K / 1080p / 720p / 480p")
	}
	if p4k[2].ID != "2160p" || p4k[2].Width != 3840 || p4k[2].Height != 1600 {
		t.Fatalf("unexpected 4K preset entry: %+v", p4k[2])
	}
}

func TestPlayerVirtualCloudSourceWithCustomHeadersAndUA(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "Pan115UA/1.0" || r.Header.Get("Cookie") != "UID=abc" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("PAN115_MKV_STREAM"))
	}))
	defer upstream.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(d.DB, bus)
	delEng := delivery.NewEngine(delivery.Options{
		DB: d.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfg.Get().AllowedLANHosts },
		},
		Resolver: stubPlayerStreamResolver(func(_ context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
			return &delivery.ResolvedStream{
				URL:       upstream.URL + "/movie.mkv",
				Headers:   map[string]string{"User-Agent": "Pan115UA/1.0", "Cookie": "UID=abc"},
				Mode:      delivery.ModeProxy,
				ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, nil
		}),
	})
	defer func() { _ = delEng.Close() }()

	_, err = authSvc.CreateUser(ctx, "cloudplayer", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "cloudplayer", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "CloudMovies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Cloud Movie",
		Year:          2025,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "999901"},
	})
	if err != nil {
		t.Fatal(err)
	}
	vSrc, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "pan115-storage",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pc_115_mkv",
		Priority:   100,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			VideoCodec: "hevc",
			AudioCodec: "aac",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		return nil
	})
	tm := transcode.NewManager(d.DB, cfg, events, nil)
	defer tm.ShutdownAll()
	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Events: events, WorkGraph: wg, Delivery: delEng, Transcode: tm})

	// 1. Player session for pan115 cloud source MUST disable transcoding and expose only "original" preset.
	sessReq := httptest.NewRequest(http.MethodPost, "/api/v1/player/items/"+vSrc.ItemID+"/session", bytes.NewBufferString(`{"source_id":"`+vSrc.ID+`"}`))
	sessReq.Header.Set("Content-Type", "application/json")
	sessReq.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: adminTok})
	sessRec := httptest.NewRecorder()
	srv.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("player session failed: code=%d body=%s", sessRec.Code, sessRec.Body.String())
	}
	var sessOut struct {
		TranscodeAllowed bool                  `json:"transcode_allowed"`
		QualityPresets   []playerQualityPreset `json:"quality_presets"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sessOut); err != nil {
		t.Fatal(err)
	}
	if sessOut.TranscodeAllowed {
		t.Fatalf("expected transcode_allowed=false for pan115 cloud source")
	}
	if len(sessOut.QualityPresets) != 1 || sessOut.QualityPresets[0].ID != "original" {
		t.Fatalf("expected only original quality preset for cloud source, got %+v", sessOut.QualityPresets)
	}

	// 2. HLS master/main transcode endpoints MUST reject cloud sources with 400.
	for _, ep := range []string{"master.m3u8", "main.m3u8"} {
		tReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/items/"+vSrc.ItemID+"/"+ep+"?source_id="+vSrc.ID, nil)
		tReq.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: adminTok})
		tRec := httptest.NewRecorder()
		srv.ServeHTTP(tRec, tReq)
		if tRec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for cloud %s, got code=%d body=%q", ep, tRec.Code, tRec.Body.String())
		}
	}

	// 3. Direct stream endpoint still delivers pan115 MKV with video/x-matroska Content-Type.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/items/"+vSrc.ItemID+"/stream?source_id="+vSrc.ID, nil)
	req.AddCookie(&http.Cookie{Name: "yijie_admin_token", Value: adminTok})
	req.Header.Set("User-Agent", "BrowserUA/1.0")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "PAN115_MKV_STREAM" {
		t.Fatalf("expected 200 PAN115_MKV_STREAM, got code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("expected video/x-matroska Content-Type, got %q", rec.Header().Get("Content-Type"))
	}
}
