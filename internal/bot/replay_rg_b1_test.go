package bot

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/delivery"
)

func b1DingTalkSign(ts, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func b1FeishuEncryptForTest(t *testing.T, plain, encryptKey string) string {
	t.Helper()
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	pt := []byte(plain)
	pad := aes.BlockSize - len(pt)%aes.BlockSize
	for i := 0; i < pad; i++ {
		pt = append(pt, byte(pad))
	}
	ct := make([]byte, len(pt))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, pt)
	return base64.StdEncoding.EncodeToString(append(iv, ct...))
}

// R-G03: Feishu webhook with EncryptKey but empty VerificationToken must still enforce
// X-Lark-Signature and a +-5min timestamp window (official SHA256(ts+nonce+encryptKey+body)).
func TestB1RG03FeishuSignatureAndWindow(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newFeishuAdapter(botRecord{ID: "b-feishu-rg"}, BotCredentials{
		AppID: "cli", AppSecret: "sec", EncryptKey: "my-encrypt-key", VerificationToken: "",
	}, guard)

	plain := `{"type":"url_verification","challenge":"c-rg"}`
	body, _ := json.Marshal(map[string]string{"encrypt": b1FeishuEncryptForTest(t, plain, "my-encrypt-key")})
	sign := func(ts, nonce string) string {
		h := sha256.New()
		h.Write([]byte(ts))
		h.Write([]byte(nonce))
		h.Write([]byte("my-encrypt-key"))
		h.Write(body)
		return hex.EncodeToString(h.Sum(nil))
	}
	now := time.Now().UTC()
	tsNow := strconv.FormatInt(now.Unix(), 10)
	tsOld := strconv.FormatInt(now.Add(-20*time.Minute).Unix(), 10)

	call := func(ts, nonce, sig string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-feishu-rg", strings.NewReader(string(body)))
		req.Header.Set("X-Lark-Request-Timestamp", ts)
		req.Header.Set("X-Lark-Request-Nonce", nonce)
		req.Header.Set("X-Lark-Signature", sig)
		a.HandleWebhook(ctx, rec, req, func(context.Context, IncomingEvent) {})
		return rec.Code
	}

	if code := call(tsNow, "nonce-bad", "deadbeef"); code != http.StatusUnauthorized {
		t.Errorf("B1 R-G03 regression: invalid Feishu signature accepted (code=%d)", code)
	}
	if code := call(tsOld, "nonce-old", sign(tsOld, "nonce-old")); code != http.StatusUnauthorized {
		t.Errorf("B1 R-G03 regression: stale Feishu timestamp accepted (code=%d)", code)
	}
	if code := call(tsNow, "nonce-ok", sign(tsNow, "nonce-ok")); code != http.StatusOK {
		t.Fatalf("expected valid Feishu signature+timestamp to pass, got %d", code)
	}
}

// R-G03: DingTalk callback duplicate msgId must be deduplicated (24h replay window).
func TestB1RG03DingTalkReplayDedup(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newDingTalkAdapter(botRecord{ID: "b-dt-rg"}, BotCredentials{ClientSecret: "dt-sec"}, guard)

	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := b1DingTalkSign(ts, "dt-sec")
	payload := fmt.Sprintf(`{"conversationType":"1","conversationId":"cid","senderStaffId":"u1","msgId":"msg-rg-001","text":{"content":"/start"}}`)

	got := make(chan IncomingEvent, 4)
	send := func() int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-dt-rg", strings.NewReader(payload))
		req.Header.Set("timestamp", ts)
		req.Header.Set("sign", mac)
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected first DingTalk callback OK, got %d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first DingTalk event delivered")
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected duplicate DingTalk callback OK, got %d", code)
	}
	select {
	case <-got:
		t.Fatal("B1 R-G03 regression: duplicate DingTalk msgId was processed twice")
	case <-time.After(350 * time.Millisecond):
	}
}

// R-G03: write-type action tokens must be consumed atomically (one-time use).
func TestB1RG03ActionTokenOneTimeConsume(t *testing.T) {
	cfgMgr, database := setupBotTestDB(t)
	store := NewStore(database.DB, cfgMgr)
	router := NewCommandRouter(store, Deps{})
	tok := store.PutAction(ActionPayload{Kind: ActionRetryIntent, OwnerUserID: "u-rg"})
	bot := botRecord{ID: "b-rg"}
	user := auth.User{ID: "u-rg", Role: auth.RoleUser}

	first := router.handleActionToken(context.Background(), bot, user, "ext-1", tok, "")
	second := router.handleActionToken(context.Background(), bot, user, "ext-1", tok, "")
	if first.Title == "操作已过期" {
		t.Fatalf("expected first write action to execute, got %q", first.Title)
	}
	if second.Title != "操作已过期" {
		t.Fatalf("B1 R-G03 regression: write action token replayed (first=%q, second=%q)", first.Title, second.Title)
	}
}

// R-G03: DB-backed replay guard survives process restart and enforces the 24h dedup window.
func TestB1RG03DBReplayGuardPersistence(t *testing.T) {
	cfgMgr, database := setupBotTestDB(t)
	store := NewStore(database.DB, cfgMgr)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := now
	nowFn := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	store.WithClock(nowFn)

	g1 := newDBReplayGuard(database.DB, nowFn)
	if !g1.Claim(PlatformDingTalk, "b1", "msg-persist-1") {
		t.Fatal("expected first claim to succeed")
	}
	if g1.Claim(PlatformDingTalk, "b1", "msg-persist-1") {
		t.Fatal("expected duplicate claim to be rejected")
	}
	// Simulate restart: a fresh guard over the same DB still rejects the replay.
	g2 := newDBReplayGuard(database.DB, nowFn)
	if g2.Claim(PlatformDingTalk, "b1", "msg-persist-1") {
		t.Fatal("expected duplicate claim rejected after restart")
	}
	// After 24h the event leaves the replay window.
	clockMu.Lock()
	clock = now.Add(25 * time.Hour)
	clockMu.Unlock()
	if !g2.Claim(PlatformDingTalk, "b1", "msg-persist-1") {
		t.Fatal("expected event outside 24h window to be claimable again")
	}
}

// R-G03: WeCom timestamp freshness window is +-5min.
func TestB1RG03WeComTimestampWindow(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ts := strconv.FormatInt(now.Unix(), 10)
	if !verifyWeComTimestampFreshnessAt(ts, now) {
		t.Fatal("expected current WeCom timestamp to be fresh")
	}
	if verifyWeComTimestampFreshnessAt(strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10), now) {
		t.Fatal("expected stale WeCom timestamp rejected")
	}
	if verifyWeComTimestampFreshnessAt(strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10), now) {
		t.Fatal("expected future WeCom timestamp rejected")
	}
	if verifyWeComTimestampFreshnessAt("not-a-ts", now) {
		t.Fatal("expected malformed WeCom timestamp rejected")
	}
}

// R-G03: Telegram update_id deduplication.
func TestB1RG03TelegramUpdateIDDedup(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newTelegramAdapter(botRecord{ID: "b-tg-rg"}, BotCredentials{BotToken: "1:A", WebhookSecret: "sec"}, guard)
	body := `{"update_id":987654,"message":{"message_id":1,"from":{"id":42,"first_name":"A"},"chat":{"id":42,"type":"private"},"text":"/start"}}`
	got := make(chan IncomingEvent, 4)
	send := func() int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-tg-rg", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "sec")
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected first Telegram callback OK, got %d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first Telegram event delivered")
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected duplicate Telegram callback OK, got %d", code)
	}
	select {
	case <-got:
		t.Fatal("B1 R-G03 regression: duplicate Telegram update_id processed twice")
	case <-time.After(350 * time.Millisecond):
	}
}

func TestReplayGuardEmptyEventIDFailClosed(t *testing.T) {
	mem := newMemoryReplayGuard(nil)
	if mem.Claim(PlatformDingTalk, "b1", "") || mem.Claim(PlatformDingTalk, "b1", "   ") {
		t.Fatal("memory ReplayGuard must fail closed on empty eventID")
	}

	cfgMgr, database := setupBotTestDB(t)
	store := NewStore(database.DB, cfgMgr)
	dbg := store.ReplayGuard()
	if dbg.Claim(PlatformFeishu, "b1", "") || dbg.Claim(PlatformFeishu, "b1", "  ") {
		t.Fatal("DB ReplayGuard must fail closed on empty eventID")
	}
}

func TestTelegramRejectsNonPositiveUpdateID(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newTelegramAdapter(botRecord{ID: "b-tg-zero"}, BotCredentials{BotToken: "1:A", WebhookSecret: "sec"}, guard)

	for _, body := range []string{
		`{"update_id":0,"message":{"message_id":1,"from":{"id":42,"first_name":"A"},"chat":{"id":42,"type":"private"},"text":"/start"}}`,
		`{"update_id":-5,"message":{"message_id":1,"from":{"id":42,"first_name":"A"},"chat":{"id":42,"type":"private"},"text":"/start"}}`,
		`{"message":{"message_id":1,"from":{"id":42,"first_name":"A"},"chat":{"id":42,"type":"private"},"text":"/start"}}`,
	} {
		called := make(chan IncomingEvent, 1)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-tg-zero", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "sec")
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { called <- ev })
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid update_id payload %s, got %d", body, rec.Code)
		}
		select {
		case ev := <-called:
			t.Fatalf("expected onEvent NOT called for invalid update_id, got %+v", ev)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func TestDingTalkEmptyMsgIDFallbackDigestDedup(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newDingTalkAdapter(botRecord{ID: "b-dt-empty"}, BotCredentials{ClientSecret: "dt-sec"}, guard, newMemoryReplayGuard(nil))

	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := b1DingTalkSign(ts, "dt-sec")
	payload := `{"conversationType":"1","conversationId":"cid","senderStaffId":"u1","msgId":"","text":{"content":"/start"}}`

	got := make(chan IncomingEvent, 4)
	send := func() int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-dt-empty", strings.NewReader(payload))
		req.Header.Set("timestamp", ts)
		req.Header.Set("sign", mac)
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected first callback 200, got %d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first DingTalk event with empty msgId delivered")
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected duplicate callback 200, got %d", code)
	}
	select {
	case <-got:
		t.Fatal("replayed DingTalk callback with empty msgId was processed twice")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestWeComEmptyMsgIDFallbackDigestDedup(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	aesKey := strings.Repeat("A", 43)
	a := newWeComAdapter(botRecord{ID: "b-wc-empty"}, BotCredentials{
		CorpID:         "corp-1",
		Token:          "wc-tok",
		EncodingAESKey: aesKey,
	}, guard, newMemoryReplayGuard(nil))

	plainXML := `<xml><FromUserName>user1</FromUserName><MsgType>text</MsgType><Content>/help</Content><MsgId></MsgId></xml>`
	enc, err := wecomEncrypt(aesKey, "corp-1", []byte(plainXML))
	if err != nil {
		t.Fatal(err)
	}
	rawBody := fmt.Sprintf(`<xml><Encrypt><![CDATA[%s]]></Encrypt></xml>`, enc)
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonce := "nonce-empty-1"
	parts := []string{"wc-tok", ts, nonce, enc}
	// Compute WeCom SHA1 signature.
	wecomSign := func() string {
		p := append([]string(nil), parts...)
		for i := 0; i < len(p); i++ {
			for j := i + 1; j < len(p); j++ {
				if p[j] < p[i] {
					p[i], p[j] = p[j], p[i]
				}
			}
		}
		sum := sha1.Sum([]byte(strings.Join(p, "")))
		return hex.EncodeToString(sum[:])
	}()

	got := make(chan IncomingEvent, 4)
	send := func() int {
		rec := httptest.NewRecorder()
		u := fmt.Sprintf("/api/v1/im/webhook/b-wc-empty?msg_signature=%s&timestamp=%s&nonce=%s", wecomSign, ts, nonce)
		req := httptest.NewRequest(http.MethodPost, u, strings.NewReader(rawBody))
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected first WeCom callback 200, got %d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first WeCom event with empty MsgId delivered")
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected duplicate WeCom callback 200, got %d", code)
	}
	select {
	case <-got:
		t.Fatal("replayed WeCom callback with empty MsgId was processed twice")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestFeishuEmptyEventIDFallbackDigestDedup(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	a := newFeishuAdapter(botRecord{ID: "b-fs-empty"}, BotCredentials{
		AppID:      "cli",
		AppSecret:  "sec",
		EncryptKey: "fs-enc-key",
	}, guard, newMemoryReplayGuard(nil))

	// Both header.event_id and message.message_id are empty.
	plain := `{"header":{"event_id":"","event_type":"im.message.receive_v1"},"event":{"sender":{"sender_id":{"open_id":"ou_1"}},"message":{"message_id":"","chat_id":"oc_1","chat_type":"p2p","message_type":"text","content":"{\"text\":\"/start\"}"}}}`
	body, _ := json.Marshal(map[string]string{"encrypt": b1FeishuEncryptForTest(t, plain, "fs-enc-key")})
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonce := "fs-nonce-empty"
	h := sha256.New()
	h.Write([]byte(ts))
	h.Write([]byte(nonce))
	h.Write([]byte("fs-enc-key"))
	h.Write(body)
	sig := hex.EncodeToString(h.Sum(nil))

	got := make(chan IncomingEvent, 4)
	send := func() int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-fs-empty", strings.NewReader(string(body)))
		req.Header.Set("X-Lark-Request-Timestamp", ts)
		req.Header.Set("X-Lark-Request-Nonce", nonce)
		req.Header.Set("X-Lark-Signature", sig)
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected first Feishu callback 200, got %d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("expected first Feishu event with empty event_id delivered")
	}
	if code := send(); code != http.StatusOK {
		t.Fatalf("expected duplicate Feishu callback 200, got %d", code)
	}
	select {
	case <-got:
		t.Fatal("replayed Feishu callback with empty event_id was processed twice")
	case <-time.After(300 * time.Millisecond):
	}
}

// Second review: WeCom fallback replay key must derive only from
// signature-authenticated fields; changing the unauthenticated outer XML
// wrapper or Content-Type must not bypass replay deduplication.
func TestWeComEmptyMsgIDReplayIgnoresUnauthenticatedWrapper(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	aesKey := strings.Repeat("B", 43)
	a := newWeComAdapter(botRecord{ID: "b-wc-wrapper"}, BotCredentials{
		CorpID:         "corp-1",
		Token:          "wc-tok",
		EncodingAESKey: aesKey,
	}, guard, newMemoryReplayGuard(nil))

	plainXML := `<xml><FromUserName>user1</FromUserName><MsgType>text</MsgType><Content>/help</Content><MsgId></MsgId></xml>`
	enc, err := wecomEncrypt(aesKey, "corp-1", []byte(plainXML))
	if err != nil {
		t.Fatal(err)
	}
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonce := "nonce-wrapper-1"
	parts := []string{"wc-tok", ts, nonce, enc}
	for i := 0; i < len(parts); i++ {
		for j := i + 1; j < len(parts); j++ {
			if parts[j] < parts[i] {
				parts[i], parts[j] = parts[j], parts[i]
			}
		}
	}
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	sig := hex.EncodeToString(sum[:])

	got := make(chan IncomingEvent, 4)
	send := func(body, contentType string) int {
		rec := httptest.NewRecorder()
		u := fmt.Sprintf("/api/v1/im/webhook/b-wc-wrapper?msg_signature=%s&timestamp=%s&nonce=%s", sig, ts, nonce)
		req := httptest.NewRequest(http.MethodPost, u, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	bodyA := fmt.Sprintf(`<xml><Encrypt><![CDATA[%s]]></Encrypt></xml>`, enc)
	if code := send(bodyA, "application/xml"); code != http.StatusOK {
		t.Fatalf("first callback code=%d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("first WeCom event not delivered")
	}
	// Same authenticated envelope but different outer whitespace/Content-Type.
	bodyB := fmt.Sprintf("<xml>\n  <Encrypt><![CDATA[%s]]></Encrypt>\n</xml>", enc)
	if code := send(bodyB, "text/xml; charset=utf-8"); code != http.StatusOK {
		t.Fatalf("mutated-wrapper callback code=%d", code)
	}
	select {
	case <-got:
		t.Fatal("WeCom replay with mutated unauthenticated wrapper/Content-Type was processed twice")
	case <-time.After(350 * time.Millisecond):
	}
}

// Second review: DingTalk signature binds only timestamp+secret, so a captured
// (ts, sign) must not be reusable with a mutated body/msgId.
func TestDingTalkSignatureOnceClaimBlocksBodyAndMsgIDMutation(t *testing.T) {
	ctx := context.Background()
	guard := delivery.NewGuard(delivery.GuardOptions{})
	dtNext := time.Now().UnixMilli()
	ts := strconv.FormatInt(dtNext, 10)
	sig := b1DingTalkSign(ts, "dt-sec")
	a := newDingTalkAdapter(botRecord{ID: "b-dt-mut"}, BotCredentials{ClientSecret: "dt-sec"}, guard, newMemoryReplayGuard(nil))

	got := make(chan IncomingEvent, 4)
	send := func(body string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/im/webhook/b-dt-mut", strings.NewReader(body))
		req.Header.Set("timestamp", ts)
		req.Header.Set("sign", sig)
		a.HandleWebhook(ctx, rec, req, func(_ context.Context, ev IncomingEvent) { got <- ev })
		return rec.Code
	}
	body1 := `{"conversationType":"1","conversationId":"cid","senderStaffId":"u1","msgId":"msg-one","text":{"content":"/start"}}`
	if code := send(body1); code != http.StatusOK {
		t.Fatalf("first callback code=%d", code)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("first DingTalk event not delivered")
	}
	// Same (ts, sign) with a different msgId must be rejected.
	body2 := `{"conversationType":"1","conversationId":"cid","senderStaffId":"u1","msgId":"msg-two","text":{"content":"/start"}}`
	if code := send(body2); code != http.StatusOK {
		t.Fatalf("mutated msgId callback code=%d", code)
	}
	select {
	case <-got:
		t.Fatal("DingTalk reused (ts, sign) with mutated msgId")
	case <-time.After(300 * time.Millisecond):
	}
	// Same (ts, sign, msgId?) with different text must be rejected as well.
	body3 := `{"conversationType":"1","conversationId":"cid","senderStaffId":"u1","msgId":"msg-one","text":{"content":"/delete"}}`
	_ = send(body3)
	select {
	case <-got:
		t.Fatal("DingTalk reused (ts, sign) with mutated body")
	case <-time.After(300 * time.Millisecond):
	}
}
