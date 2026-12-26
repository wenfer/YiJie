package livetv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

// R-G02: LiveTV HLS segment proxy must not forward channel Cookie/Authorization/Referer
// credentials to a segment host different from the playlist host.
func TestB1RG02CrossHostSegmentStripsCredentials(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	var mu sync.Mutex
	var playlistCookie, attackerCookie, attackerAuth, attackerReferer string
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attackerCookie = r.Header.Get("Cookie")
		attackerAuth = r.Header.Get("Authorization")
		attackerReferer = r.Header.Get("Referer")
		mu.Unlock()
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte{0x47, 0x40, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	}))
	defer attacker.Close()

	playlist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		playlistCookie = r.Header.Get("Cookie")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4,\n" + attacker.URL + "/seg.ts\n"))
	}))
	defer playlist.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := database.Exec(`INSERT INTO live_sources(id, name, source_type, url, proxy_mode, enabled, created_at, updated_at)
		VALUES('src-b1', 'B1', 'url', ?, 'proxy', 1, ?, ?)`, playlist.URL+"/list.m3u", now, now); err != nil {
		t.Fatal(err)
	}
	hdrs := `{"Cookie":"sid=SECRET_COOKIE","Authorization":"Bearer SECRET_TOKEN","Referer":"https://tv.example.com/live","User-Agent":"LiveUA/1.0"}`
	if _, err := database.Exec(`INSERT INTO live_channels(id, source_id, name, stream_url, headers_json, enabled, created_at, updated_at)
		VALUES('ch-b1', 'src-b1', 'B1-Channel', ?, ?, 1, ?, ?)`, playlist.URL+"/c.m3u8", hdrs, now, now); err != nil {
		t.Fatal(err)
	}

	svc := NewService(database.DB, cfgMgr, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cinema/livetv/channels/ch-b1/stream", nil)
	if err := svc.StreamChannelProxySegment(ctx, rec, req, "ch-b1", "LiveTV", ""); err != nil {
		t.Fatalf("playlist request failed: %v", err)
	}
	body := rec.Body.String()
	idx := strings.Index(body, "seg=")
	if idx < 0 {
		t.Fatalf("expected rewritten segment token in playlist, got %q", body)
	}
	rawTok := strings.TrimSpace(strings.SplitN(body[idx+4:], "&", 2)[0])
	tok, err := url.QueryUnescape(rawTok)
	if err != nil {
		t.Fatal(err)
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/cinema/livetv/channels/ch-b1/stream?seg="+url.QueryEscape(tok), nil)
	if err := svc.StreamChannelProxySegment(ctx, rec2, req2, "ch-b1", "LiveTV", tok); err != nil {
		t.Fatalf("cross-host segment request failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if playlistCookie != "sid=SECRET_COOKIE" {
		t.Fatalf("same-origin playlist should receive channel Cookie, got %q", playlistCookie)
	}
	if attackerCookie != "" || attackerAuth != "" || attackerReferer != "" {
		t.Fatalf("B1 R-G02 regression: cross-host segment leaked credentials (cookie=%q auth=%q referer=%q)",
			attackerCookie, attackerAuth, attackerReferer)
	}
}
