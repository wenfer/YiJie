package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
)

func TestRedactSensitiveJSONCookiesHeadersAndURLs(t *testing.T) {
	samples := []struct {
		in     string
		secret string
	}{
		{`{"token":"tok_abc123","user":"alice"}`, "tok_abc123"},
		{`{"access_token": "acc_999", "cookie": "SID=xyz; UID=1"}`, "acc_999"},
		{`{"cookie": "SID=xyz; UID=1"}`, "SID=xyz"},
		{`{"api_key":"tmdb_secret_key","password":"pw123"}`, "tmdb_secret_key"},
		{`Cookie: session=supersecret_cookie`, "supersecret_cookie"},
		{`Authorization: MediaBrowser Token="mb_tok_456"`, "mb_tok_456"},
		{`GET https://cdn.example.com/v.mp4?sig=deadbeef&token=t123`, "deadbeef"},
	}

	for _, s := range samples {
		out := RedactURLsInText(s.in)
		if strings.Contains(out, s.secret) {
			t.Fatalf("secret %q leaked in %q -> %q", s.secret, s.in, out)
		}
	}
}

func TestLoggerAndEventStorePrune(t *testing.T) {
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

	lg, err := NewLogger(cfg.LogsDir(), "info")
	if err != nil {
		t.Fatal(err)
	}
	lg.Slog().Info("login attempt", "payload", `{"token":"secret_tok","cookie":"c=123"}`)
	_ = lg.Close()

	rawLog, err := os.ReadFile(filepath.Join(cfg.LogsDir(), "yijie.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawLog), "secret_tok") || !strings.Contains(string(rawLog), "c=123") {
		t.Fatalf("expected unredacted runtime log file to retain full payload: %s", string(rawLog))
	}

	es := NewEventStore(d.DB, lg.Slog())
	for i := 0; i < 5; i++ {
		es.RecordEvent(ctx, "test_evt", map[string]any{"idx": i, "token": "must_strip", "url": "https://x.com/a?t=1"})
	}
	if err := es.PruneOld(ctx, 30, 3); err != nil {
		t.Fatal(err)
	}
	list, err := es.ListEvents(ctx, "test_evt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 events after prune, got %d", len(list))
	}
	payload := list[0]["payload"].(map[string]any)
	if _, exists := payload["token"]; exists {
		t.Fatalf("token must be stripped from telemetry payload")
	}
}
