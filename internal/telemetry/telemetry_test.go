package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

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

func TestCollectAndRenderKernelMetricsPrometheus(t *testing.T) {
	ctx := context.Background()

	// 1. Graceful nil DB behavior
	nilText := RenderKernelMetricsPrometheus(CollectKernelMetrics(ctx, nil))
	if !strings.Contains(nilText, `yijie_works_total{kind="movie"} 0`) ||
		!strings.Contains(nilText, `yijie_delivery_fallbacks_total 0`) ||
		!strings.Contains(nilText, `yijie_notification_channels_total{kind="webhook",enabled="true"} 0`) {
		t.Fatalf("unexpected nil DB Prometheus output:\n%s", nilText)
	}

	// 2. Populated M1-M3 SQLite database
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

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `INSERT INTO users(id, username, password_hash, role, role_id, disabled, created_at, updated_at) VALUES('u1','admin','h','admin','admin',0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	// Works: 2 movies (1 basic, 1 enriched) + 1 series (failed)
	for _, q := range []struct {
		id, kind, title, enrich string
	}{
		{"w1", "movie", "Dune", "enriched"},
		{"w2", "movie", "Arrival", "basic"},
		{"w3", "series", "Andor", "failed"},
	} {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO media_works(id, kind, title, enrichment_state, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
			q.id, q.kind, q.title, q.enrich, now, now); err != nil {
			t.Fatal(err)
		}
	}
	// Sources: 1 local healthy, 1 virtual degraded, 1 missing (must be excluded!)
	for _, s := range []struct {
		id, workID, path, sk, health string
		missing                      int
	}{
		{"s1", "w1", "/media/dune.mkv", "local", "healthy", 0},
		{"s2", "w1", "virtual://pan115/dune.mkv", "virtual", "degraded", 0},
		{"s3", "w2", "/media/gone.mkv", "local", "unavailable", 1},
	} {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO media_sources(id, work_id, provider_id, source_kind, remote_ref, file_path, kind, health_state, missing, created_at, updated_at) VALUES(?,?,'p',?,'ref',?,'local',?,?,?,?)`,
			s.id, s.workID, s.sk, s.path, s.health, s.missing, now, now); err != nil {
			t.Fatal(err)
		}
	}
	// Intents: 1 fulfilled, 1 awaiting_confirm
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO work_intents(id, user_id, work_id, intent_type, autonomy_mode, state, created_at, updated_at) VALUES('i1','u1','w1','want','auto','fulfilled',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO work_intents(id, user_id, work_id, intent_type, autonomy_mode, state, created_at, updated_at) VALUES('i2','u1','w2','want','manual','awaiting_confirm',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	// Acquisitions: 1 completed, 1 running
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO acquisition_tasks(id, intent_id, work_id, state, created_at, updated_at) VALUES('a1','i1','w1','completed',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO acquisition_tasks(id, intent_id, work_id, state, created_at, updated_at) VALUES('a2','i2','w2','running',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	// Delivery traces: 1 direct 200, 1 proxy 200 (normal), 1 proxy 403 fallback
	for _, tr := range []struct {
		id, decision, fallback string
		status                 int
	}{
		{"t1", "direct", "", 200},
		{"t2", "proxy", "", 200},
		{"t3", "proxy", "upstream_403_refresh_attempt_1", 403},
	} {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO delivery_traces(id, work_id, source_id, client_name, decision, fallback_reason, upstream_status, latency_ms, created_at) VALUES(?, 'w1', 's1', 'Infuse', ?, ?, ?, 15, ?)`,
			tr.id, tr.decision, tr.fallback, tr.status, now); err != nil {
			t.Fatal(err)
		}
	}
	// Virtual mounts: 1 enabled, 1 disabled
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO virtual_mounts(id, name, plugin_id, remote_path, enabled, created_at, updated_at) VALUES('vm1','Pan115','pan115','/movies',1,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO virtual_mounts(id, name, plugin_id, remote_path, enabled, created_at, updated_at) VALUES('vm2','OldMount','openlist','/old',0,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	// Notification channels: 1 enabled webhook + 1 disabled telegram with sensitive strings
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO notification_channels(id, name, kind, endpoint_enc, secret_enc, events_json, enabled, created_at, updated_at) VALUES('nc1','SecretChannelName','webhook','enc:v1:https://secret.example.com/hook?token=LEAK1','enc:v1:SECRET_KEY_1','[]',1,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO notification_channels(id, name, kind, endpoint_enc, secret_enc, events_json, enabled, created_at, updated_at) VALUES('nc2','BotAlerts','telegram','enc:v1:bot999:SECRET_TG','enc:v1:SECRET_KEY_2','[]',0,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}

	out := RenderKernelMetricsPrometheus(CollectKernelMetrics(ctx, d.DB))

	expectedLines := []string{
		`yijie_works_total{kind="movie"} 2`,
		`yijie_works_total{kind="series"} 1`,
		`yijie_enrichment_works_total{state="enriched"} 1`,
		`yijie_enrichment_works_total{state="basic"} 1`,
		`yijie_enrichment_works_total{state="failed"} 1`,
		`yijie_sources_total{kind="local",health="healthy"} 1`,
		`yijie_sources_total{kind="virtual",health="degraded"} 1`,
		`yijie_intents_total{state="fulfilled"} 1`,
		`yijie_intents_total{state="awaiting_confirm"} 1`,
		`yijie_acquisitions_total{state="completed"} 1`,
		`yijie_acquisitions_total{state="running"} 1`,
		`yijie_delivery_traces_total{decision="direct"} 1`,
		`yijie_delivery_traces_total{decision="proxy"} 2`,
		`yijie_delivery_fallbacks_total 1`,
		`yijie_virtual_mounts_total{enabled="true"} 1`,
		`yijie_virtual_mounts_total{enabled="false"} 1`,
		`yijie_notification_channels_total{kind="webhook",enabled="true"} 1`,
		`yijie_notification_channels_total{kind="telegram",enabled="false"} 1`,
	}
	for _, want := range expectedLines {
		if !strings.Contains(out, want) {
			t.Fatalf("missing expected metric line %q in:\n%s", want, out)
		}
	}

	// Missing source s3 (unavailable) must NOT be counted.
	if strings.Contains(out, `health="unavailable"`) {
		t.Fatalf("missing source was unexpectedly counted in yijie_sources_total:\n%s", out)
	}

	// Zero secret, URL, or channel-name leakage in Prometheus output.
	for _, forbidden := range []string{"SecretChannelName", "BotAlerts", "secret.example.com", "LEAK1", "SECRET_KEY", "SECRET_TG", "enc:v1:"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("sensitive string %q leaked in Prometheus metrics:\n%s", forbidden, out)
		}
	}

	// Validate strict Prometheus 0.0.4 line syntax for every line.
	metricLineRe := regexp.MustCompile(`^[a-z_][a-z0-9_]*(\{[a-z_]+="[^"\n\\]*"(,[a-z_]+="[^"\n\\]*")*\})? [0-9]+$`)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "# HELP ") || strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		if !metricLineRe.MatchString(line) {
			t.Fatalf("invalid Prometheus 0.0.4 metric line: %q", line)
		}
	}
}

func TestRecordAlertDeduplicatesAndRespectsFallbackCooldown(t *testing.T) {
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

	es := NewEventStore(d.DB, nil)
	for i := 1; i <= 5; i++ {
		es.RecordAlert(ctx, "warning", "transcode", "TRANSCODE_HW_FALLBACK",
			"fallback attempt "+string(rune('0'+i)))
	}

	var cnt int
	var latestMsg string
	if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE module = 'transcode' AND code = 'TRANSCODE_HW_FALLBACK'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("expected 1 deduplicated TRANSCODE_HW_FALLBACK row, got %d", cnt)
	}
	_ = d.DB.QueryRowContext(ctx, `SELECT message FROM system_alerts WHERE module = 'transcode' AND code = 'TRANSCODE_HW_FALLBACK'`).Scan(&latestMsg)
	if latestMsg != "fallback attempt 5" {
		t.Fatalf("expected updated latest alert message, got %q", latestMsg)
	}

	if _, err := d.DB.ExecContext(ctx, `UPDATE system_alerts SET acknowledged = 1 WHERE code = 'TRANSCODE_HW_FALLBACK'`); err != nil {
		t.Fatal(err)
	}
	es.RecordAlert(ctx, "warning", "transcode", "TRANSCODE_HW_FALLBACK", "fallback attempt 6")
	var unackCnt int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE acknowledged = 0 AND code = 'TRANSCODE_HW_FALLBACK'`).Scan(&unackCnt)
	if unackCnt != 0 {
		t.Fatalf("expected 0 unacknowledged TRANSCODE_HW_FALLBACK alerts during 30m cooldown, got %d", unackCnt)
	}

	// Other alert codes deduplicate while unacknowledged, then re-open cleanly after acknowledgment.
	es.RecordAlert(ctx, "error", "library", "MOUNT_UNAVAILABLE", "first err")
	es.RecordAlert(ctx, "error", "library", "MOUNT_UNAVAILABLE", "second err")
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE acknowledged = 0 AND code = 'MOUNT_UNAVAILABLE'`).Scan(&unackCnt)
	if unackCnt != 1 {
		t.Fatalf("expected 1 unacknowledged MOUNT_UNAVAILABLE alert, got %d", unackCnt)
	}
	_, _ = d.DB.ExecContext(ctx, `UPDATE system_alerts SET acknowledged = 1 WHERE code = 'MOUNT_UNAVAILABLE'`)
	es.RecordAlert(ctx, "error", "library", "MOUNT_UNAVAILABLE", "third err")
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE acknowledged = 0 AND code = 'MOUNT_UNAVAILABLE'`).Scan(&unackCnt)
	if unackCnt != 1 {
		t.Fatalf("expected fresh unacknowledged MOUNT_UNAVAILABLE alert after ack, got %d", unackCnt)
	}
}
