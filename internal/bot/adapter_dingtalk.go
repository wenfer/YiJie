package bot

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"yijie/internal/delivery"
)

const defaultDingTalkAPIBase = "https://api.dingtalk.com"

type dingTalkAdapter struct {
	botID     string
	transport string
	creds     BotCredentials
	guard     *delivery.Guard
	replay    *ReplayGuard
	httpCli   *http.Client

	tokMu      sync.Mutex
	token      string
	tokenExp   time.Time
	statusMu   sync.RWMutex
	statusHook func(status, lastErr string)
}

func newDingTalkAdapter(rec botRecord, creds BotCredentials, guard *delivery.Guard, replay ...*ReplayGuard) *dingTalkAdapter {
	rg := defaultReplayGuard
	if len(replay) > 0 && replay[0] != nil {
		rg = replay[0]
	}
	return &dingTalkAdapter{
		botID:     rec.ID,
		transport: rec.Transport,
		creds:     creds,
		guard:     guard,
		replay:    rg,
		httpCli:   guard.HTTPClient(15 * time.Second),
	}
}

func (a *dingTalkAdapter) SetStatusHook(fn func(status, lastErr string)) {
	a.statusMu.Lock()
	a.statusHook = fn
	a.statusMu.Unlock()
}

func (a *dingTalkAdapter) reportStatus(st, lastErr string) {
	a.statusMu.RLock()
	fn := a.statusHook
	a.statusMu.RUnlock()
	if fn != nil {
		fn(st, lastErr)
	}
}

func (a *dingTalkAdapter) apiBase() string {
	base := strings.TrimRight(strings.TrimSpace(a.creds.APIBase), "/")
	if base == "" {
		return defaultDingTalkAPIBase
	}
	return base
}

func (a *dingTalkAdapter) getAccessToken(ctx context.Context) (string, error) {
	a.tokMu.Lock()
	if a.token != "" && time.Now().Before(a.tokenExp) {
		tok := a.token
		a.tokMu.Unlock()
		return tok, nil
	}
	a.tokMu.Unlock()

	target := a.apiBase() + "/v1.0/oauth2/accessToken"
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return "", fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	raw, _ := json.Marshal(map[string]string{
		"appKey":    strings.TrimSpace(a.creds.ClientID),
		"appSecret": strings.TrimSpace(a.creds.ClientSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取钉钉 token 失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var out struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int    `json:"expireIn"`
		Message     string `json:"message"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || out.AccessToken == "" {
		msg := strings.TrimSpace(out.Message)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return "", fmt.Errorf("钉钉鉴权失败: %s", scrubSecretValues(msg, a.creds))
	}

	ttl := time.Duration(out.ExpireIn-120) * time.Second
	if ttl < time.Minute {
		ttl = 30 * time.Minute
	}
	a.tokMu.Lock()
	a.token = out.AccessToken
	a.tokenExp = time.Now().Add(ttl)
	a.tokMu.Unlock()
	return out.AccessToken, nil
}

func (a *dingTalkAdapter) Test(ctx context.Context) error {
	_, err := a.getAccessToken(ctx)
	return err
}

type dingStreamFrame struct {
	SpecVersion string            `json:"specVersion"`
	Type        string            `json:"type"`
	Headers     map[string]string `json:"headers"`
	Data        string            `json:"data"`
}

func (a *dingTalkAdapter) Run(ctx context.Context, onEvent func(context.Context, IncomingEvent)) error {
	if a.transport == TransportWebhook {
		return nil
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		wasConnected, err := a.runStreamOnce(ctx, onEvent)
		if ctx.Err() != nil {
			return nil
		}
		if wasConnected {
			backoff = time.Second
		}
		if err != nil {
			a.reportStatus(StatusError, scrubSecretValues(err.Error(), a.creds))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (a *dingTalkAdapter) runStreamOnce(ctx context.Context, onEvent func(context.Context, IncomingEvent)) (bool, error) {
	openURL := a.apiBase() + "/v1.0/gateway/connections/open"
	if err := a.guard.ValidateHTTPURL(openURL); err != nil {
		return false, fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	raw, _ := json.Marshal(map[string]any{
		"clientId":     strings.TrimSpace(a.creds.ClientID),
		"clientSecret": strings.TrimSpace(a.creds.ClientSecret),
		"subscriptions": []map[string]string{
			{"type": "CALLBACK", "topic": "/v1.0/im/bot/messages/get"},
		},
		"ua": "YiJie-Bot/1.0",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openURL, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	var connInfo struct {
		Endpoint string `json:"endpoint"`
		Ticket   string `json:"ticket"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(body, &connInfo); err != nil {
		return false, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || connInfo.Endpoint == "" || connInfo.Ticket == "" {
		return false, fmt.Errorf("钉钉 Stream 建连失败: %s", scrubSecretValues(connInfo.Message, a.creds))
	}

	sep := "?"
	if strings.Contains(connInfo.Endpoint, "?") {
		sep = "&"
	}
	wsURL := connInfo.Endpoint + sep + "ticket=" + url.QueryEscape(connInfo.Ticket)
	ws, err := dialWebSocket(ctx, a.guard, wsURL, nil)
	if err != nil {
		return false, err
	}
	defer ws.Close()
	a.reportStatus(StatusConnected, "")

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = ws.Close()
		case <-done:
		}
	}()

	for {
		var textFrame string
		if err := websocket.Message.Receive(ws, &textFrame); err != nil {
			return true, err
		}
		var frame dingStreamFrame
		if err := json.Unmarshal([]byte(textFrame), &frame); err != nil {
			continue
		}
		topic := frame.Headers["topic"]
		if frame.Type == "SYSTEM" {
			if topic == "ping" {
				ack, _ := json.Marshal(map[string]any{
					"code":    200,
					"headers": frame.Headers,
					"message": "OK",
					"data":    frame.Data,
				})
				_ = websocket.Message.Send(ws, string(ack))
			} else if topic == "disconnect" {
				return true, errWSDisconnected
			}
			continue
		}
		if frame.Type == "CALLBACK" {
			ack, _ := json.Marshal(map[string]any{
				"code": 200,
				"headers": map[string]string{
					"messageId":   frame.Headers["messageId"],
					"contentType": "application/json",
				},
				"message": "OK",
				"data":    `{"response":null}`,
			})
			_ = websocket.Message.Send(ws, string(ack))
			if ev, ok := a.parseDingTalkMessageJSON([]byte(frame.Data)); ok {
				go func(event IncomingEvent) {
					dCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
					defer cancel()
					onEvent(dCtx, event)
				}(ev)
			}
		}
	}
}

func (a *dingTalkAdapter) HandleWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request, onEvent func(context.Context, IncomingEvent)) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ts := strings.TrimSpace(r.Header.Get("timestamp"))
	sig := strings.TrimSpace(r.Header.Get("sign"))
	if ts == "" || sig == "" || !verifyDingTalkCallbackSign(ts, a.creds.ClientSecret, sig) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"msgtype":"empty"}`))
	if ev, ok := a.parseDingTalkMessageJSON(body); ok {
		// DingTalk's callback signature binds only timestamp + secret, not the body.
		// Claim the signed (timestamp, sign) tuple once so a captured request cannot
		// be replayed with a mutated body or msgId, and keep msgId dedup for retries.
		sigEventID := fallbackReplayEventID(nil, "dingtalk-sig", ts, sig)
		eventID := strings.TrimSpace(ev.MessageID)
		if eventID == "" {
			eventID = sigEventID
		}
		if !a.replay.Claim(ev.Platform, a.botID, eventID) {
			return
		}
		if eventID != sigEventID && !a.replay.Claim(ev.Platform, a.botID, sigEventID) {
			return
		}
		go func() {
			dCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			onEvent(dCtx, ev)
		}()
	}
}

func verifyDingTalkCallbackSign(ts, secret, gotSig string) bool {
	return verifyDingTalkCallbackSignAt(ts, secret, gotSig, time.Now())
}

func verifyDingTalkCallbackSignAt(ts, secret, gotSig string, now time.Time) bool {
	ts = strings.TrimSpace(ts)
	secret = strings.TrimSpace(secret)
	gotSig = strings.TrimSpace(gotSig)
	if ts == "" || secret == "" || gotSig == "" {
		return false
	}
	tsMs, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	diffMs := now.UnixMilli() - tsMs
	if diffMs < 0 {
		diffMs = -diffMs
	}
	if diffMs > int64(5*time.Minute/time.Millisecond) {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(gotSig)) == 1
}

func (a *dingTalkAdapter) parseDingTalkMessageJSON(raw []byte) (IncomingEvent, bool) {
	var msg struct {
		ConversationType string `json:"conversationType"` // "1" = private chat, "2" = group chat
		ConversationID   string `json:"conversationId"`
		SenderStaffID    string `json:"senderStaffId"`
		SenderID         string `json:"senderId"`
		SenderNick       string `json:"senderNick"`
		SessionWebhook   string `json:"sessionWebhook"`
		MsgID            string `json:"msgId"`
		Text             struct {
			Content string `json:"content"`
		} `json:"text"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return IncomingEvent{}, false
	}
	// Private-chat only: ignore group chats (conversationType != "1").
	if msg.ConversationType != "1" {
		return IncomingEvent{}, false
	}
	uid := strings.TrimSpace(msg.SenderStaffID)
	if uid == "" {
		uid = strings.TrimSpace(msg.SenderID)
	}
	text := strings.TrimSpace(msg.Text.Content)
	if uid == "" || text == "" {
		return IncomingEvent{}, false
	}
	return IncomingEvent{
		BotID:          a.botID,
		Platform:       PlatformDingTalk,
		ExternalUserID: uid,
		ExternalChatID: msg.ConversationID,
		ExternalName:   strings.TrimSpace(msg.SenderNick),
		Text:           text,
		SessionWebhook: strings.TrimSpace(msg.SessionWebhook),
		MessageID:      msg.MsgID,
	}, true
}

func (a *dingTalkAdapter) Send(ctx context.Context, _ string, userID string, msg ReplyMessage) error {
	mdTitle := strings.TrimSpace(msg.Title)
	if mdTitle == "" {
		mdTitle = "yijie 影音助手"
	}
	mdText := formatReplyText(msg, true)
	if img := strings.TrimSpace(msg.ImageURL); img != "" {
		mdText = fmt.Sprintf("![海报](%s)\n\n%s", img, mdText)
	}

	if hook := strings.TrimSpace(msg.SessionHook); hook != "" {
		if err := a.guard.ValidateHTTPURL(hook); err == nil {
			payload, _ := json.Marshal(map[string]any{
				"msgtype": "markdown",
				"markdown": map[string]string{
					"title": mdTitle,
					"text":  mdText,
				},
			})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(payload))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
				resp, dErr := a.httpCli.Do(req)
				if dErr == nil {
					resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						return nil
					}
				}
			}
		}
	}

	uid := strings.TrimSpace(userID)
	if uid == "" {
		return errors.New("dingtalk: missing user_id")
	}
	tok, err := a.getAccessToken(ctx)
	if err != nil {
		return err
	}
	target := a.apiBase() + "/v1.0/robot/oToMessages/batchSend"
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	robotCode := strings.TrimSpace(a.creds.RobotCode)
	if robotCode == "" {
		robotCode = strings.TrimSpace(a.creds.ClientID)
	}
	msgParam, _ := json.Marshal(map[string]string{
		"title": mdTitle,
		"text":  mdText,
	})
	payload, _ := json.Marshal(map[string]any{
		"robotCode": robotCode,
		"userIds":   []string{uid},
		"msgKey":    "sampleMarkdown",
		"msgParam":  string(msgParam),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", tok)
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("发送钉钉消息失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("钉钉消息 HTTP %d: %s", resp.StatusCode, scrubSecretValues(string(body), a.creds))
	}
	return nil
}
