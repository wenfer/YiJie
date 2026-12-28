package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
)

func setupNotifyTestDB(t *testing.T) (*config.Manager, *db.DB) {
	t.Helper()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return cfgMgr, database
}

func TestEncryptionAtRestMaskingAndZeroSecretLeakInErrors(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)

	// Allow 127.0.0.1 for local httptest server.
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	const botSecret = "987654321:SUPER_SECRET_TELEGRAM_TOKEN"
	const signingSecret = "my_ultra_secret_signing_key"

	// Upstream returns HTTP 500 and echoes back sensitive strings to prove scrubbing.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rejected token="+signingSecret+" path=bot"+botSecret, http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	svc := NewService(database.DB, cfgMgr, nil, nil)
	rawEndpoint := failSrv.URL + "/bot" + botSecret + "/sendMessage?chat_id=-100999&api_key=leak_query_val"

	ch, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "Ops Telegram",
		Kind:     KindTelegram,
		Endpoint: rawEndpoint,
		Secret:   signingSecret,
		Events:   []string{EventIntentFulfilled},
	})
	if err != nil {
		t.Fatalf("CreateChannel failed: %v", err)
	}

	// Verify returned channel masks bot token and query string, and reports has_secret=true.
	if !ch.HasSecret {
		t.Fatalf("expected has_secret=true")
	}
	for _, secret := range []string{botSecret, signingSecret, "leak_query_val", "-100999"} {
		if strings.Contains(ch.EndpointMasked, secret) {
			t.Fatalf("secret %q leaked in EndpointMasked: %q", secret, ch.EndpointMasked)
		}
	}
	if !strings.Contains(ch.EndpointMasked, "bot***") {
		t.Fatalf("expected bot*** in EndpointMasked, got %q", ch.EndpointMasked)
	}

	// Verify SQLite stores AES-256-GCM ciphertext, never plaintext.
	var epEnc, secEnc string
	if err := database.DB.QueryRowContext(ctx, `SELECT endpoint_enc, secret_enc FROM notification_channels WHERE id = ?`, ch.ID).Scan(&epEnc, &secEnc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(epEnc, "enc:v1:") || !strings.HasPrefix(secEnc, "enc:v1:") {
		t.Fatalf("expected enc:v1: ciphertext in DB, got ep=%q sec=%q", epEnc, secEnc)
	}
	if strings.Contains(epEnc, botSecret) || strings.Contains(secEnc, signingSecret) {
		t.Fatalf("plaintext secret stored in SQLite!")
	}

	// Update metadata without touching endpoint/secret -> both preserved.
	updated, err := svc.UpdateChannel(ctx, ch.ID, UpdateChannelInput{
		Name: "Ops Telegram Renamed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.HasSecret || updated.Name != "Ops Telegram Renamed" {
		t.Fatalf("unexpected updated channel: %+v", updated)
	}

	// TestChannel fails against failSrv -> neither returned error nor persisted last_error may leak secrets.
	testErr := svc.TestChannel(ctx, ch.ID)
	if testErr == nil {
		t.Fatalf("expected TestChannel failure on HTTP 500")
	}
	for _, secret := range []string{botSecret, signingSecret, "leak_query_val"} {
		if strings.Contains(testErr.Error(), secret) {
			t.Fatalf("secret %q leaked in TestChannel error: %q", secret, testErr.Error())
		}
	}

	list, err := svc.ListChannels(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListChannels failed: len=%d err=%v", len(list), err)
	}
	for _, secret := range []string{botSecret, signingSecret, "leak_query_val"} {
		if strings.Contains(list[0].LastError, secret) || strings.Contains(list[0].EndpointMasked, secret) {
			t.Fatalf("secret %q leaked in ListChannels: %+v", secret, list[0])
		}
	}

	// Clearing secret with empty string pointer sets has_secret=false.
	empty := ""
	cleared, err := svc.UpdateChannel(ctx, ch.ID, UpdateChannelInput{Secret: &empty})
	if err != nil || cleared.HasSecret {
		t.Fatalf("expected secret cleared, got %+v err=%v", cleared, err)
	}
}

func TestSSRFBlockingOnCreateUpdateAndDispatch(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)
	svc := NewService(database.DB, cfgMgr, nil, nil)

	blocked := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://100.64.0.1/webhook",
		"http://127.0.0.1:8080/hook",
		"http://192.168.1.50/hook",
		"http://10.0.0.5/hook",
		"file:///etc/passwd",
	}
	for _, u := range blocked {
		_, err := svc.CreateChannel(ctx, CreateChannelInput{
			Name:     "bad",
			Kind:     KindWebhook,
			Endpoint: u,
		})
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked for %q, got %v", u, err)
		}
	}

	// Runtime SSRF enforcement: allow 127.0.0.1 to create channel, then revoke LAN allowlist -> dispatch must be blocked!
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})
	ch, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "local-hook",
		Kind:     KindWebhook,
		Endpoint: srv.URL + "/hook",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = nil
		return nil
	})
	if err := svc.TestChannel(ctx, ch.ID); err == nil || !strings.Contains(err.Error(), "SSRF") {
		t.Fatalf("expected SSRF block after revoking LAN allowlist, got %v", err)
	}
}

func TestWebhookHMACAndPlatformPayloads(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	type captured struct {
		path    string
		query   string
		headers http.Header
		body    []byte
	}
	var mu sync.Mutex
	got := make(map[string]captured)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path] = captured{path: r.URL.Path, query: r.URL.RawQuery, headers: r.Header.Clone(), body: b}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	fixedNow := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	guard := delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: func() []string { return cfgMgr.Get().AllowedLANHosts },
	})
	svc := NewService(database.DB, cfgMgr, guard, nil)
	svc.WithClock(func() time.Time { return fixedNow })

	const webhookSecret = "whsec_test_12345"
	const feishuSecret = "feishu_sign_key_abc"
	const dingSecret = "SEC_ding_secret_xyz"

	chWebhook, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "Webhook",
		Kind:     KindWebhook,
		Endpoint: srv.URL + "/webhook",
		Secret:   webhookSecret,
		Events:   []string{EventIntentFulfilled},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "Telegram",
		Kind:     KindTelegram,
		Endpoint: srv.URL + "/bot111:AAA/sendMessage?chat_id=-100777",
		Events:   []string{EventIntentFulfilled},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "Feishu",
		Kind:     KindFeishu,
		Endpoint: srv.URL + "/open-apis/bot/v2/hook/secret-hook-id",
		Secret:   feishuSecret,
		Events:   []string{EventIntentFulfilled},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "WeCom",
		Kind:     KindWeCom,
		Endpoint: srv.URL + "/wecom/send?key=wecom_secret",
		Events:   []string{EventIntentFulfilled},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "DingTalk",
		Kind:     KindDingTalk,
		Endpoint: srv.URL + "/robot/send?access_token=ding_tok_123",
		Secret:   dingSecret,
		Events:   []string{EventIntentFulfilled},
	}); err != nil {
		t.Fatal(err)
	}

	res := svc.DispatchEvent(ctx, EventIntentFulfilled, "入库完成", "《沙丘2》已可播", map[string]any{"work_id": "wrk_1"})
	if res.Attempted != 5 || res.Succeeded != 5 || res.Failed != 0 {
		t.Fatalf("unexpected dispatch result: %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()

	// 1. Verify Webhook V1 & V2 HMAC-SHA256 signatures, timestamp binding & JSON body
	wh := got["/webhook"]
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write(wh.body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if wh.headers.Get("X-YiJie-Signature") != wantSig {
		t.Fatalf("webhook V1 HMAC mismatch: got %q want %q", wh.headers.Get("X-YiJie-Signature"), wantSig)
	}
	if wh.headers.Get("X-YiJie-Event") != EventIntentFulfilled {
		t.Fatalf("missing X-YiJie-Event header: %q", wh.headers.Get("X-YiJie-Event"))
	}
	var whPayload map[string]any
	if err := json.Unmarshal(wh.body, &whPayload); err != nil || whPayload["event"] != EventIntentFulfilled || whPayload["title"] != "入库完成" {
		t.Fatalf("unexpected webhook payload: %s", string(wh.body))
	}
	tsHeader := wh.headers.Get("X-YiJie-Timestamp")
	if tsHeader == "" || tsHeader != whPayload["timestamp"] {
		t.Fatalf("X-YiJie-Timestamp must match body timestamp: header=%q body=%v", tsHeader, whPayload["timestamp"])
	}
	if _, err := time.Parse(time.RFC3339, tsHeader); err != nil {
		t.Fatalf("X-YiJie-Timestamp not RFC3339: %q err=%v", tsHeader, err)
	}
	macV2 := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = macV2.Write([]byte(tsHeader))
	_, _ = macV2.Write([]byte("."))
	_, _ = macV2.Write(wh.body)
	wantSigV2 := "sha256=" + hex.EncodeToString(macV2.Sum(nil))
	if wh.headers.Get("X-YiJie-Signature-V2") != wantSigV2 {
		t.Fatalf("webhook V2 HMAC mismatch: got %q want %q", wh.headers.Get("X-YiJie-Signature-V2"), wantSigV2)
	}

	// 2. Verify Telegram JSON payload
	tg := got["/bot111:AAA/sendMessage"]
	var tgPayload map[string]any
	if err := json.Unmarshal(tg.body, &tgPayload); err != nil || tgPayload["chat_id"] != "-100777" || !strings.Contains(tgPayload["text"].(string), "《沙丘2》已可播") {
		t.Fatalf("unexpected telegram payload: %s", string(tg.body))
	}

	// 3. Verify Feishu payload + official timestamp/HMAC sign
	fs := got["/open-apis/bot/v2/hook/secret-hook-id"]
	var fsPayload map[string]any
	if err := json.Unmarshal(fs.body, &fsPayload); err != nil || fsPayload["msg_type"] != "text" {
		t.Fatalf("unexpected feishu payload: %s", string(fs.body))
	}
	wantTS := "1796731200"
	fsMac := hmac.New(sha256.New, []byte(wantTS+"\n"+feishuSecret))
	wantFeishuSign := base64.StdEncoding.EncodeToString(fsMac.Sum(nil))
	if fsPayload["timestamp"] != wantTS || fsPayload["sign"] != wantFeishuSign {
		t.Fatalf("feishu sign mismatch: got ts=%v sign=%v want ts=%s sign=%s", fsPayload["timestamp"], fsPayload["sign"], wantTS, wantFeishuSign)
	}

	// 4. Verify WeCom markdown payload
	wc := got["/wecom/send"]
	var wcPayload struct {
		MsgType  string `json:"msgtype"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
	}
	if err := json.Unmarshal(wc.body, &wcPayload); err != nil || wcPayload.MsgType != "markdown" || !strings.HasPrefix(wcPayload.Markdown.Content, "**入库完成**\n") {
		t.Fatalf("unexpected wecom payload: %s", string(wc.body))
	}

	// 5. Verify DingTalk markdown payload + timestamp/HMAC sign query params
	dt := got["/robot/send"]
	dtQuery, err := url.ParseQuery(dt.query)
	if err != nil {
		t.Fatalf("parse dingtalk query: %v", err)
	}
	wantDingTS := strconv.FormatInt(fixedNow.UTC().UnixMilli(), 10)
	dtMac := hmac.New(sha256.New, []byte(dingSecret))
	_, _ = dtMac.Write([]byte(wantDingTS + "\n" + dingSecret))
	wantDingSign := base64.StdEncoding.EncodeToString(dtMac.Sum(nil))
	if dtQuery.Get("timestamp") != wantDingTS || dtQuery.Get("sign") != wantDingSign || dtQuery.Get("access_token") != "ding_tok_123" {
		t.Fatalf("dingtalk query/sign mismatch: got=%v wantTS=%s wantSign=%s", dtQuery, wantDingTS, wantDingSign)
	}
	var dtPayload struct {
		MsgType  string `json:"msgtype"`
		Markdown struct {
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"markdown"`
	}
	if err := json.Unmarshal(dt.body, &dtPayload); err != nil || dtPayload.MsgType != "markdown" || dtPayload.Markdown.Title != "入库完成" || !strings.Contains(dtPayload.Markdown.Text, "《沙丘2》已可播") {
		t.Fatalf("unexpected dingtalk payload: %s", string(dt.body))
	}

	// Delete channel works and returns ErrNotFound on second delete.
	if err := svc.DeleteChannel(ctx, chWebhook.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteChannel(ctx, chWebhook.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on duplicate delete, got %v", err)
	}
}

func TestEventBusListenerDispatchesIntentAndSourceEvents(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupNotifyTestDB(t)
	_ = cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})

	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(database.DB, bus)
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Oppenheimer",
		Year:          2023,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "872585"},
	})
	if err != nil {
		t.Fatal(err)
	}

	received := make(chan map[string]any, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		received <- p
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewService(database.DB, cfgMgr, nil, bus)
	if _, err := svc.CreateChannel(ctx, CreateChannelInput{
		Name:     "AllIntentEvents",
		Kind:     KindWebhook,
		Endpoint: srv.URL + "/events",
		Events:   []string{EventIntentFulfilled, EventIntentAwaitingConfirm, EventIntentFailed},
	}); err != nil {
		t.Fatal(err)
	}

	stop := svc.StartEventListener(ctx)
	defer stop()

	// Publish wanted (ignored), awaiting_confirm, fulfilled, failed
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: "int_1", UserID: "u1", WorkID: work.ID, State: kernel.IntentStateWanted,
	})
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: "int_1", UserID: "u1", WorkID: work.ID, State: kernel.IntentStateAwaitingConfirm, Reason: "manual mode",
	})
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: "int_1", UserID: "u1", WorkID: work.ID, State: kernel.IntentStateFulfilled,
	})
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{
		IntentID: "int_2", UserID: "u1", WorkID: work.ID, State: kernel.IntentStateFailed, Reason: "quota exceeded",
	})

	seen := make(map[string]map[string]any)
	deadline := time.After(3 * time.Second)
	for len(seen) < 3 {
		select {
		case p := <-received:
			ev, _ := p["event"].(string)
			seen[ev] = p
		case <-deadline:
			t.Fatalf("timed out waiting for 3 notifications, got %d: %+v", len(seen), seen)
		}
	}

	for _, ev := range []string{EventIntentAwaitingConfirm, EventIntentFulfilled, EventIntentFailed} {
		p, ok := seen[ev]
		if !ok {
			t.Fatalf("missing event %q", ev)
		}
		title, _ := p["title"].(string)
		if !strings.Contains(title, "Oppenheimer") {
			t.Fatalf("expected hydrated work title 'Oppenheimer' in %q, got %q", ev, title)
		}
	}

	// Ensure clean shutdown and last_sent_at recorded.
	stop()
	var lastSent sql.NullString
	if err := database.DB.QueryRowContext(ctx, `SELECT last_sent_at FROM notification_channels LIMIT 1`).Scan(&lastSent); err != nil || !lastSent.Valid || lastSent.String == "" {
		t.Fatalf("expected non-empty last_sent_at after delivery, got %+v err=%v", lastSent, err)
	}
}

func TestWebhookSignatureV2TimestampBindingAndReplayPrevention(t *testing.T) {
	// Mirror the documented receiver verification contract in docs/notification-webhook.md.
	verifyDocContract := func(secret string, rawBody []byte, tsHeader, sigV2Header string, now time.Time) error {
		ts, err := time.Parse(time.RFC3339, tsHeader)
		if err != nil {
			return errors.New("invalid timestamp")
		}
		if d := now.Sub(ts); d > 5*time.Minute || d < -5*time.Minute {
			return errors.New("timestamp outside 5m window")
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(tsHeader))
		_, _ = mac.Write([]byte("."))
		_, _ = mac.Write(rawBody)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(want), []byte(sigV2Header)) {
			return errors.New("signature mismatch")
		}
		var env struct {
			Timestamp string `json:"timestamp"`
		}
		if err := json.Unmarshal(rawBody, &env); err != nil {
			return errors.New("invalid json body")
		}
		if env.Timestamp != tsHeader {
			return errors.New("body timestamp mismatch")
		}
		return nil
	}

	const secret = "whsec_v2_binding_secret"
	sentAt := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	out, err := buildOutboundPayload(KindWebhook, "https://example.com/hook", secret, EventIntentFulfilled, "Title", "Body", map[string]any{"k": "v"}, sentAt)
	if err != nil {
		t.Fatalf("buildOutboundPayload failed: %v", err)
	}

	tsHdr := out.headers["X-YiJie-Timestamp"]
	sigV1 := out.headers["X-YiJie-Signature"]
	sigV2 := out.headers["X-YiJie-Signature-V2"]
	if tsHdr == "" || sigV1 == "" || sigV2 == "" {
		t.Fatalf("expected timestamp, V1, and V2 signature headers, got %+v", out.headers)
	}
	if sigV1 == sigV2 {
		t.Fatalf("V2 signature must differ from V1 signature because it covers timestamp")
	}

	// 1. Valid request within +-5m passes.
	if err := verifyDocContract(secret, out.body, tsHdr, sigV2, sentAt.Add(2*time.Minute)); err != nil {
		t.Fatalf("expected valid webhook to pass verification, got: %v", err)
	}

	// 2. Replaying an old body by rewriting X-YiJie-Timestamp to "now" must fail V2 verification.
	replayNow := sentAt.Add(30 * time.Minute)
	forgedTS := replayNow.UTC().Format(time.RFC3339)
	if err := verifyDocContract(secret, out.body, forgedTS, sigV2, replayNow); err == nil {
		t.Fatalf("expected forged X-YiJie-Timestamp with original V2 signature to fail")
	}

	// 3. Even if an attacker somehow had a signature over (forgedTS + "." + oldBody),
	// post-verification body.timestamp == X-YiJie-Timestamp check must still reject it.
	forgedSigV2 := "sha256=" + computeWebhookHMACV2(secret, forgedTS, out.body)
	if err := verifyDocContract(secret, out.body, forgedTS, forgedSigV2, replayNow); err == nil || !strings.Contains(err.Error(), "body timestamp mismatch") {
		t.Fatalf("expected body timestamp mismatch error, got: %v", err)
	}

	// 4. Stale timestamp (>5m) rejected.
	if err := verifyDocContract(secret, out.body, tsHdr, sigV2, sentAt.Add(6*time.Minute)); err == nil {
		t.Fatalf("expected stale timestamp to be rejected")
	}

	// 5. Empty secret omits both V1 and V2 signature headers.
	noSec, err := buildOutboundPayload(KindWebhook, "https://example.com/hook", "", EventIntentFulfilled, "Title", "Body", nil, sentAt)
	if err != nil {
		t.Fatalf("buildOutboundPayload without secret failed: %v", err)
	}
	if noSec.headers["X-YiJie-Signature"] != "" || noSec.headers["X-YiJie-Signature-V2"] != "" {
		t.Fatalf("expected no signature headers when secret is empty, got %+v", noSec.headers)
	}
}
