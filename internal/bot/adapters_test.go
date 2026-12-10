package bot

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"yijie/internal/delivery"
)

func testGuard() *delivery.Guard {
	return delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
	})
}

func TestTelegramAdapterPollWebhookSendAndPrivateFilter(t *testing.T) {
	var mu sync.Mutex
	var gotSend map[string]any
	var answeredCallback string
	pollCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"username":"yijie_test_bot"}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			mu.Lock()
			pollCount++
			n := pollCount
			mu.Unlock()
			if n == 1 {
				// Update 10 is a group message (must be ignored), Update 11 is a private message (must be accepted).
				_, _ = w.Write([]byte(`{
					"ok": true,
					"result": [
						{"update_id":10,"message":{"message_id":1,"from":{"id":111,"first_name":"GroupUser"},"chat":{"id":-999,"type":"group"},"text":"沙丘"}},
						{"update_id":11,"message":{"message_id":2,"from":{"id":222,"first_name":"Bob","username":"bob_im"},"chat":{"id":222,"type":"private"},"text":"沙丘"}}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			mu.Lock()
			_ = json.Unmarshal(raw, &gotSend)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			var cb map[string]any
			_ = json.Unmarshal(raw, &cb)
			mu.Lock()
			answeredCallback, _ = cb["callback_query_id"].(string)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := newTelegramAdapter(botRecord{ID: "bot_tg", Transport: TransportLongPoll}, BotCredentials{
		BotToken:      "111:TOKEN",
		WebhookSecret: "tg-wh-sec",
		APIBase:       srv.URL,
	}, testGuard())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := adapter.Test(ctx); err != nil {
		t.Fatalf("Telegram Test failed: %v", err)
	}

	var statuses []string
	var statusMu sync.Mutex
	adapter.SetStatusHook(func(st, _ string) {
		statusMu.Lock()
		statuses = append(statuses, st)
		statusMu.Unlock()
	})

	gotEvents := make(chan IncomingEvent, 4)
	go func() {
		_ = adapter.Run(ctx, func(_ context.Context, ev IncomingEvent) {
			gotEvents <- ev
		})
	}()

	select {
	case ev := <-gotEvents:
		if ev.ExternalUserID != "222" || ev.ExternalName != "@bob_im" || ev.Text != "沙丘" {
			t.Fatalf("unexpected telegram event (group should be filtered): %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Telegram private update")
	}
	cancel()

	statusMu.Lock()
	hasConnected := false
	for _, st := range statuses {
		if st == StatusConnected {
			hasConnected = true
		}
	}
	statusMu.Unlock()
	if !hasConnected {
		t.Fatalf("expected Telegram SetStatusHook to report StatusConnected, got %v", statuses)
	}

	// Send message with inline keyboard + callback query answer.
	if err := adapter.Send(context.Background(), "222", "222", ReplyMessage{
		Title:      "搜索结果",
		Body:       "1. 沙丘",
		CallbackID: "cb-99",
		Buttons:    [][]ActionButton{{{Label: "订阅 1", Token: "a:123456"}}},
	}); err != nil {
		t.Fatalf("Telegram Send failed: %v", err)
	}
	mu.Lock()
	if answeredCallback != "cb-99" || gotSend == nil || gotSend["reply_markup"] == nil {
		t.Fatalf("expected inline keyboard & callback answer, gotSend=%v cb=%q", gotSend, answeredCallback)
	}
	mu.Unlock()

	// Webhook secret rejection + private callback acceptance.
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(`{"update_id":1}`))
	adapter.HandleWebhook(context.Background(), recBad, reqBad, func(context.Context, IncomingEvent) {})
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing TG secret token, got %d", recBad.Code)
	}

	cbCh := make(chan IncomingEvent, 1)
	reqOK := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(`{
		"update_id": 12,
		"callback_query": {
			"id": "cb-ok",
			"from": {"id": 222, "first_name": "Bob"},
			"data": "a:abcdef",
			"message": {"message_id": 9, "chat": {"id": 222, "type": "private"}}
		}
	}`))
	reqOK.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-wh-sec")
	recOK := httptest.NewRecorder()
	adapter.HandleWebhook(context.Background(), recOK, reqOK, func(_ context.Context, ev IncomingEvent) {
		cbCh <- ev
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid TG webhook, got %d", recOK.Code)
	}
	select {
	case ev := <-cbCh:
		if ev.ActionToken != "a:abcdef" || ev.CallbackID != "cb-ok" {
			t.Fatalf("unexpected TG callback event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for TG webhook callback")
	}
}

func TestFeishuAdapterFrameWSWebhookAndInteractiveCard(t *testing.T) {
	// 1. Verify pbbp2.Frame protobuf encode/decode round-trip.
	orig := feishuFrame{
		SeqID:   7,
		LogID:   99,
		Service: 3,
		Method:  1,
		Headers: []feishuHeader{{Key: "type", Value: "event"}},
		Payload: []byte(`{"ok":true}`),
	}
	decoded, err := decodeFeishuFrame(encodeFeishuFrame(orig))
	if err != nil || decoded.SeqID != 7 || decoded.header("type") != "event" || string(decoded.Payload) != `{"ok":true}` {
		t.Fatalf("feishu frame roundtrip failed: %+v err=%v", decoded, err)
	}

	var mu sync.Mutex
	var sentCardBody map[string]any
	wsAcked := make(chan []byte, 2)

	mux := http.NewServeMux()
	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"t-feishu-1","expire":7200}`))
	})
	mux.HandleFunc("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &sentCardBody)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0}`))
	})
	var srvURL string
	mux.HandleFunc("/callback/ws/endpoint", func(w http.ResponseWriter, r *http.Request) {
		wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/ws"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"URL":          wsURL,
				"ClientConfig": map[string]any{"PingInterval": 60},
			},
		})
	})
	mux.Handle("/ws", websocket.Server{
		Handshake: func(_ *websocket.Config, _ *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			defer ws.Close()
			// Send one group event (must be dropped) + one p2p event (must be delivered).
			groupPayload := []byte(`{"header":{"event_type":"im.message.receive_v1"},"event":{"sender":{"sender_id":{"open_id":"ou_g"}},"message":{"chat_id":"oc_g","chat_type":"group","message_type":"text","content":"{\"text\":\"ignore\"}"}}}`)
			p2pPayload := []byte(`{"header":{"event_type":"im.message.receive_v1"},"event":{"sender":{"sender_id":{"open_id":"ou_123"}},"message":{"chat_id":"oc_p2p","chat_type":"p2p","message_type":"text","content":"{\"text\":\"/list\"}"}}}`)
			_ = websocket.Message.Send(ws, encodeFeishuFrame(feishuFrame{SeqID: 1, Method: 1, Headers: []feishuHeader{{Key: "type", Value: "event"}}, Payload: groupPayload}))
			_ = websocket.Message.Send(ws, encodeFeishuFrame(feishuFrame{SeqID: 2, Method: 1, Headers: []feishuHeader{{Key: "type", Value: "event"}}, Payload: p2pPayload}))
			for i := 0; i < 2; i++ {
				var ack []byte
				if err := websocket.Message.Receive(ws, &ack); err != nil {
					return
				}
				wsAcked <- ack
			}
			time.Sleep(200 * time.Millisecond)
		},
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	adapter := newFeishuAdapter(botRecord{ID: "bot_fs", Transport: TransportStream}, BotCredentials{
		AppID:             "cli_test",
		AppSecret:         "fs-secret",
		VerificationToken: "fs-ver",
		APIBase:           srv.URL,
	}, testGuard())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Test(ctx); err != nil {
		t.Fatalf("Feishu Test failed: %v", err)
	}

	evCh := make(chan IncomingEvent, 4)
	go func() {
		_ = adapter.Run(ctx, func(_ context.Context, ev IncomingEvent) {
			evCh <- ev
		})
	}()

	select {
	case ev := <-evCh:
		if ev.ExternalUserID != "ou_123" || ev.Text != "/list" {
			t.Fatalf("unexpected Feishu WS event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Feishu WS event")
	}
	cancel()

	// Send Interactive Card.
	if err := adapter.Send(context.Background(), "oc_p2p", "ou_123", ReplyMessage{
		Title:   "请选源",
		Body:    "1. 沙丘2 4K",
		Buttons: [][]ActionButton{{{Label: "选第 1 项", Token: "a:fs1"}}},
	}); err != nil {
		t.Fatalf("Feishu Send failed: %v", err)
	}
	mu.Lock()
	if sentCardBody == nil || sentCardBody["msg_type"] != "interactive" || !strings.Contains(fmt.Sprint(sentCardBody["content"]), "a:fs1") {
		t.Fatalf("expected Feishu interactive card payload, got %v", sentCardBody)
	}
	mu.Unlock()

	// Webhook url_verification + card.action.trigger.
	recVer := httptest.NewRecorder()
	reqVer := httptest.NewRequest(http.MethodPost, "/wh", strings.NewReader(`{"type":"url_verification","challenge":"ch-999","token":"fs-ver"}`))
	adapter.HandleWebhook(context.Background(), recVer, reqVer, func(context.Context, IncomingEvent) {})
	if recVer.Code != http.StatusOK || !strings.Contains(recVer.Body.String(), "ch-999") {
		t.Fatalf("Feishu url_verification failed: code=%d body=%s", recVer.Code, recVer.Body.String())
	}
}

func TestDingTalkAdapterStreamWebhookAndReply(t *testing.T) {
	var mu sync.Mutex
	var batchSent map[string]any
	var hookSent map[string]any
	pingAcked := make(chan bool, 1)

	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &hookSent)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer hookSrv.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessToken":"dt-tok-1","expireIn":7200}`))
	})
	mux.HandleFunc("/v1.0/robot/oToMessages/batchSend", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &batchSent)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"processQueryKey":"pqk-1"}`))
	})
	var srvURL string
	mux.HandleFunc("/v1.0/gateway/connections/open", func(w http.ResponseWriter, r *http.Request) {
		wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + "/dt-ws"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"endpoint": wsURL,
			"ticket":   "tick-1",
		})
	})
	mux.Handle("/dt-ws", websocket.Server{
		Handshake: func(_ *websocket.Config, _ *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			defer ws.Close()
			_ = websocket.Message.Send(ws, `{"specVersion":"1.0","type":"SYSTEM","headers":{"topic":"ping","messageId":"m-ping"},"data":"{\"opaque\":\"x\"}"}`)
			var pingAck string
			if err := websocket.Message.Receive(ws, &pingAck); err == nil && strings.Contains(pingAck, `"code":200`) {
				pingAcked <- true
			}
			// Drop group ("2"), process private ("1").
			_ = websocket.Message.Send(ws, `{"specVersion":"1.0","type":"CALLBACK","headers":{"messageId":"m-grp"},"data":"{\"conversationType\":\"2\",\"senderStaffId\":\"u_grp\",\"text\":{\"content\":\"grp\"}}"}`)
			var grpAck string
			_, _ = grpAck, websocket.Message.Receive(ws, &grpAck)

			_ = websocket.Message.Send(ws, `{"specVersion":"1.0","type":"CALLBACK","headers":{"messageId":"m-dm"},"data":"{\"conversationType\":\"1\",\"conversationId\":\"c1\",\"senderStaffId\":\"staff_1\",\"senderNick\":\"Tom\",\"text\":{\"content\":\"奥本海默\"}}"}`)
			var dmAck string
			_ = websocket.Message.Receive(ws, &dmAck)
			time.Sleep(150 * time.Millisecond)
		},
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	adapter := newDingTalkAdapter(botRecord{ID: "bot_dt", Transport: TransportStream}, BotCredentials{
		ClientID:     "ding_app",
		ClientSecret: "ding_sec",
		APIBase:      srv.URL,
	}, testGuard())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Test(ctx); err != nil {
		t.Fatalf("DingTalk Test failed: %v", err)
	}

	evCh := make(chan IncomingEvent, 2)
	go func() {
		_ = adapter.Run(ctx, func(_ context.Context, ev IncomingEvent) {
			evCh <- ev
		})
	}()

	select {
	case <-pingAcked:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for DingTalk ping ACK")
	}
	select {
	case ev := <-evCh:
		if ev.ExternalUserID != "staff_1" || ev.ExternalName != "Tom" || ev.Text != "奥本海默" {
			t.Fatalf("unexpected DingTalk DM event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for DingTalk DM event")
	}
	cancel()

	// Test sessionWebhook path + batchSend fallback.
	if err := adapter.Send(context.Background(), "c1", "staff_1", ReplyMessage{
		Title:       "回复",
		Body:        "内容",
		SessionHook: hookSrv.URL + "/dt-reply",
	}); err != nil {
		t.Fatalf("DingTalk sessionWebhook Send failed: %v", err)
	}
	if err := adapter.Send(context.Background(), "c1", "staff_1", ReplyMessage{
		Title: "主动推送",
		Body:  "完成",
	}); err != nil {
		t.Fatalf("DingTalk batchSend failed: %v", err)
	}
	mu.Lock()
	if hookSent == nil || batchSent == nil || batchSent["msgKey"] != "sampleMarkdown" {
		t.Fatalf("expected DingTalk hook & batchSend, hook=%v batch=%v", hookSent, batchSent)
	}
	mu.Unlock()

	// Verify DingTalk webhook HMAC signature validation.
	ts := "1700000000000"
	mac := hmac.New(sha256.New, []byte("ding_sec"))
	_, _ = mac.Write([]byte(ts + "\nding_sec"))
	goodSig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	whCh := make(chan IncomingEvent, 1)
	reqDT := httptest.NewRequest(http.MethodPost, "/wh", strings.NewReader(`{"conversationType":"1","senderStaffId":"staff_9","text":{"content":"/list"}}`))
	reqDT.Header.Set("timestamp", ts)
	reqDT.Header.Set("sign", goodSig)
	recDT := httptest.NewRecorder()
	adapter.HandleWebhook(context.Background(), recDT, reqDT, func(_ context.Context, ev IncomingEvent) {
		whCh <- ev
	})
	if recDT.Code != http.StatusOK {
		t.Fatalf("expected 200 for DingTalk signed webhook, got %d", recDT.Code)
	}
	select {
	case ev := <-whCh:
		if ev.ExternalUserID != "staff_9" || ev.Text != "/list" {
			t.Fatalf("unexpected DingTalk webhook event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for DingTalk webhook event")
	}
}

func TestWeComAdapterCryptoWebhookAndSend(t *testing.T) {
	// 43-char valid base64 AES key (32 bytes = 43 chars without trailing '=').
	aesKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x2a}, 32))
	const corpID = "ww_test_corp"
	const cbToken = "wecom_cb_tok"

	signFn := func(ts, nonce, enc string) string {
		parts := []string{cbToken, ts, nonce, enc}
		sort.Strings(parts)
		sum := sha1.Sum([]byte(strings.Join(parts, "")))
		return hex.EncodeToString(sum[:])
	}

	var mu sync.Mutex
	var sentBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/cgi-bin/gettoken"):
			_, _ = w.Write([]byte(`{"errcode":0,"access_token":"wc-tok-1","expires_in":7200}`))
		case strings.HasSuffix(r.URL.Path, "/cgi-bin/message/send"):
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			_ = json.Unmarshal(raw, &sentBody)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := newWeComAdapter(botRecord{ID: "bot_wc", Transport: TransportWebhook}, BotCredentials{
		CorpID:         corpID,
		AgentID:        "1000002",
		CorpSecret:     "wc_secret",
		Token:          cbToken,
		EncodingAESKey: aesKey,
		APIBase:        srv.URL,
	}, testGuard())

	if err := adapter.Test(context.Background()); err != nil {
		t.Fatalf("WeCom Test failed: %v", err)
	}

	// GET echostr verification round-trip.
	echoEnc, err := wecomEncrypt(aesKey, corpID, []byte("echo-hello-123"))
	if err != nil {
		t.Fatalf("wecomEncrypt failed: %v", err)
	}
	ts, nonce := "1700000100", "nonce1"
	sigEcho := signFn(ts, nonce, echoEnc)
	reqGet := httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/wh?msg_signature=%s&timestamp=%s&nonce=%s&echostr=%s", sigEcho, ts, nonce, strings.ReplaceAll(strings.ReplaceAll(echoEnc, "+", "%2B"), "/", "%2F")),
		nil)
	recGet := httptest.NewRecorder()
	adapter.HandleWebhook(context.Background(), recGet, reqGet, func(context.Context, IncomingEvent) {})
	if recGet.Code != http.StatusOK || recGet.Body.String() != "echo-hello-123" {
		t.Fatalf("WeCom GET verify failed: code=%d body=%q", recGet.Code, recGet.Body.String())
	}

	// POST encrypted XML DM + group ChatId drop.
	dmXML := `<xml><ToUserName><![CDATA[ww_test_corp]]></ToUserName><FromUserName><![CDATA[zhangsan]]></FromUserName><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[流浪地球]]></Content><MsgId>123</MsgId></xml>`
	dmEnc, _ := wecomEncrypt(aesKey, corpID, []byte(dmXML))
	sigDM := signFn(ts, nonce, dmEnc)
	evCh := make(chan IncomingEvent, 2)
	reqPost := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/wh?msg_signature=%s&timestamp=%s&nonce=%s", sigDM, ts, nonce),
		strings.NewReader("<xml><Encrypt><![CDATA["+dmEnc+"]]></Encrypt></xml>"))
	recPost := httptest.NewRecorder()
	adapter.HandleWebhook(context.Background(), recPost, reqPost, func(_ context.Context, ev IncomingEvent) {
		evCh <- ev
	})
	if recPost.Code != http.StatusOK || recPost.Body.String() != "success" {
		t.Fatalf("WeCom POST failed: code=%d body=%s", recPost.Code, recPost.Body.String())
	}
	select {
	case ev := <-evCh:
		if ev.ExternalUserID != "zhangsan" || ev.Text != "流浪地球" {
			t.Fatalf("unexpected WeCom DM event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for WeCom DM event")
	}

	// Send via WeCom API.
	if err := adapter.Send(context.Background(), "zhangsan", "zhangsan", ReplyMessage{
		Title: "通知",
		Body:  "已入库",
	}); err != nil {
		t.Fatalf("WeCom Send failed: %v", err)
	}
	mu.Lock()
	if sentBody == nil || sentBody["touser"] != "zhangsan" {
		t.Fatalf("unexpected WeCom sent body: %v", sentBody)
	}
	mu.Unlock()
}
