package bot

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/encoding/protowire"

	"yijie/internal/delivery"
)

const defaultFeishuAPIBase = "https://open.feishu.cn"

type feishuAdapter struct {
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

func newFeishuAdapter(rec botRecord, creds BotCredentials, guard *delivery.Guard, replay ...*ReplayGuard) *feishuAdapter {
	rg := defaultReplayGuard
	if len(replay) > 0 && replay[0] != nil {
		rg = replay[0]
	}
	return &feishuAdapter{
		botID:     rec.ID,
		transport: rec.Transport,
		creds:     creds,
		guard:     guard,
		replay:    rg,
		httpCli:   guard.HTTPClient(15 * time.Second),
	}
}

func (a *feishuAdapter) SetStatusHook(fn func(status, lastErr string)) {
	a.statusMu.Lock()
	a.statusHook = fn
	a.statusMu.Unlock()
}

func (a *feishuAdapter) reportStatus(st, lastErr string) {
	a.statusMu.RLock()
	fn := a.statusHook
	a.statusMu.RUnlock()
	if fn != nil {
		fn(st, lastErr)
	}
}

func (a *feishuAdapter) apiBase() string {
	base := strings.TrimRight(strings.TrimSpace(a.creds.APIBase), "/")
	if base == "" {
		return defaultFeishuAPIBase
	}
	return base
}

func (a *feishuAdapter) getTenantToken(ctx context.Context) (string, error) {
	a.tokMu.Lock()
	if a.token != "" && time.Now().Before(a.tokenExp) {
		tok := a.token
		a.tokMu.Unlock()
		return tok, nil
	}
	a.tokMu.Unlock()

	target := a.apiBase() + "/open-apis/auth/v3/tenant_access_token/internal"
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return "", fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	raw, _ := json.Marshal(map[string]string{
		"app_id":     strings.TrimSpace(a.creds.AppID),
		"app_secret": strings.TrimSpace(a.creds.AppSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取飞书 token 失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.Code != 0 || out.TenantAccessToken == "" {
		return "", fmt.Errorf("飞书鉴权失败 (code=%d): %s", out.Code, scrubSecretValues(out.Msg, a.creds))
	}

	ttl := time.Duration(out.Expire-120) * time.Second
	if ttl < time.Minute {
		ttl = 30 * time.Minute
	}
	a.tokMu.Lock()
	a.token = out.TenantAccessToken
	a.tokenExp = time.Now().Add(ttl)
	a.tokMu.Unlock()
	return out.TenantAccessToken, nil
}

func (a *feishuAdapter) Test(ctx context.Context) error {
	_, err := a.getTenantToken(ctx)
	return err
}

func (a *feishuAdapter) Run(ctx context.Context, onEvent func(context.Context, IncomingEvent)) error {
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

func (a *feishuAdapter) runStreamOnce(ctx context.Context, onEvent func(context.Context, IncomingEvent)) (bool, error) {
	endpointURL := a.apiBase() + "/callback/ws/endpoint"
	if err := a.guard.ValidateHTTPURL(endpointURL); err != nil {
		return false, fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	raw, _ := json.Marshal(map[string]string{
		"AppID":     strings.TrimSpace(a.creds.AppID),
		"AppSecret": strings.TrimSpace(a.creds.AppSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	var ep struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			URL          string `json:"URL"`
			ClientConfig struct {
				PingInterval int `json:"PingInterval"`
			} `json:"ClientConfig"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &ep); err != nil {
		return false, err
	}
	if ep.Code != 0 || strings.TrimSpace(ep.Data.URL) == "" {
		return false, fmt.Errorf("飞书长连接获取地址失败 (code=%d): %s", ep.Code, ep.Msg)
	}

	ws, err := dialWebSocket(ctx, a.guard, ep.Data.URL, nil)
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

	pingSec := ep.Data.ClientConfig.PingInterval
	if pingSec <= 0 {
		pingSec = 90
	}
	go func() {
		ticker := time.NewTicker(time.Duration(pingSec) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_ = websocket.Message.Send(ws, encodeFeishuFrame(feishuFrame{
					Method:  0,
					Headers: []feishuHeader{{Key: "type", Value: "ping"}},
				}))
			}
		}
	}()

	for {
		var frameBytes []byte
		if err := websocket.Message.Receive(ws, &frameBytes); err != nil {
			return true, err
		}
		frame, err := decodeFeishuFrame(frameBytes)
		if err != nil {
			continue
		}
		frameType := frame.header("type")
		if frame.Method == 0 {
			if frameType == "ping" {
				pong := feishuFrame{
					SeqID:   frame.SeqID,
					LogID:   frame.LogID,
					Service: frame.Service,
					Method:  0,
					Headers: []feishuHeader{{Key: "type", Value: "pong"}},
				}
				_ = websocket.Message.Send(ws, encodeFeishuFrame(pong))
			}
			continue
		}
		if frame.Method == 1 {
			ack := feishuFrame{
				SeqID:    frame.SeqID,
				LogID:    frame.LogID,
				Service:  frame.Service,
				Method:   1,
				Headers:  frame.Headers,
				LogIDNew: frame.LogIDNew,
				Payload:  []byte(`{"code":200}`),
			}
			_ = websocket.Message.Send(ws, encodeFeishuFrame(ack))
			if ev, ok := a.parseFeishuEventJSON(frame.Payload); ok {
				go func(event IncomingEvent) {
					dCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
					defer cancel()
					onEvent(dCtx, event)
				}(ev)
			}
		}
	}
}

func (a *feishuAdapter) HandleWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request, onEvent func(context.Context, IncomingEvent)) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	rawBody := body

	encKey := strings.TrimSpace(a.creds.EncryptKey)
	wantTok := strings.TrimSpace(a.creds.VerificationToken)
	if encKey == "" && wantTok == "" {
		http.Error(w, "webhook verification not configured", http.StatusUnauthorized)
		return
	}
	// Feishu event-subscription signature: SHA256(timestamp + nonce + encrypt_key + rawBody) hex,
	// with a +-5min timestamp window. Mandatory when EncryptKey is configured, including
	// cases where VerificationToken is left empty (R-G03).
	if encKey != "" && !verifyFeishuSignatureAt(
		r.Header.Get("X-Lark-Request-Timestamp"), r.Header.Get("X-Lark-Request-Nonce"),
		encKey, r.Header.Get("X-Lark-Signature"), body, time.Now().UTC()) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	var envelope struct {
		Encrypt string `json:"encrypt"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Encrypt != "" {
		if encKey == "" {
			http.Error(w, "missing encrypt key", http.StatusBadRequest)
			return
		}
		plain, decErr := decryptFeishuPayload(envelope.Encrypt, encKey)
		if decErr != nil {
			http.Error(w, "decrypt failed", http.StatusBadRequest)
			return
		}
		body = plain
	} else if encKey != "" {
		http.Error(w, "encrypted payload required", http.StatusUnauthorized)
		return
	}

	var probe struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Token     string `json:"token"`
		Header    *struct {
			Token   string `json:"token"`
			EventID string `json:"event_id"`
		} `json:"header"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	tok := probe.Token
	if probe.Header != nil && probe.Header.Token != "" {
		tok = probe.Header.Token
	}
	if wantTok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(wantTok)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	eventID := ""
	if probe.Header != nil {
		eventID = strings.TrimSpace(probe.Header.EventID)
	}

	if probe.Type == "url_verification" && probe.Challenge != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": probe.Challenge})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"code":0}`))
	if ev, ok := a.parseFeishuEventJSON(body); ok {
		if eventID != "" {
			ev.MessageID = eventID
		}
		dedupID := strings.TrimSpace(ev.MessageID)
		if dedupID == "" {
			dedupID = fallbackReplayEventID(
				rawBody,
				r.Header.Get("X-Lark-Request-Timestamp"),
				r.Header.Get("X-Lark-Request-Nonce"),
				r.Header.Get("X-Lark-Signature"),
			)
		}
		if !a.replay.Claim(ev.Platform, a.botID, dedupID) {
			return
		}
		go func() {
			dCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			onEvent(dCtx, ev)
		}()
	}
}

func verifyFeishuSignatureAt(ts, nonce, encryptKey, gotSig string, body []byte, now time.Time) bool {
	ts = strings.TrimSpace(ts)
	nonce = strings.TrimSpace(nonce)
	gotSig = strings.TrimSpace(gotSig)
	if ts == "" || nonce == "" || gotSig == "" || encryptKey == "" {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	diff := now.Unix() - sec
	if diff < 0 {
		diff = -diff
	}
	if diff > 300 {
		return false
	}
	h := sha256.New()
	h.Write([]byte(ts))
	h.Write([]byte(nonce))
	h.Write([]byte(encryptKey))
	h.Write(body)
	want := hex.EncodeToString(h.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(gotSig))) == 1
}

func (a *feishuAdapter) parseFeishuEventJSON(raw []byte) (IncomingEvent, bool) {
	var msg struct {
		Header *struct {
			EventID   string `json:"event_id"`
			EventType string `json:"event_type"`
		} `json:"header"`
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Header == nil {
		return IncomingEvent{}, false
	}

	switch msg.Header.EventType {
	case "im.message.receive_v1":
		var ev struct {
			Sender struct {
				SenderID struct {
					OpenID string `json:"open_id"`
				} `json:"sender_id"`
			} `json:"sender"`
			Message struct {
				MessageID   string `json:"message_id"`
				ChatID      string `json:"chat_id"`
				ChatType    string `json:"chat_type"`
				MessageType string `json:"message_type"`
				Content     string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(msg.Event, &ev); err != nil {
			return IncomingEvent{}, false
		}
		// Private-chat only: ignore group chats.
		if ev.Message.ChatType != "p2p" || ev.Message.MessageType != "text" {
			return IncomingEvent{}, false
		}
		var content struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal([]byte(ev.Message.Content), &content)
		text := strings.TrimSpace(content.Text)
		if text == "" || ev.Sender.SenderID.OpenID == "" {
			return IncomingEvent{}, false
		}
		return IncomingEvent{
			BotID:          a.botID,
			Platform:       PlatformFeishu,
			ExternalUserID: ev.Sender.SenderID.OpenID,
			ExternalChatID: ev.Message.ChatID,
			Text:           text,
			MessageID:      ev.Message.MessageID,
		}, true

	case "card.action.trigger":
		var ev struct {
			Operator struct {
				OpenID string `json:"open_id"`
			} `json:"operator"`
			Action struct {
				Value map[string]any `json:"value"`
			} `json:"action"`
			Context struct {
				OpenChatID string `json:"open_chat_id"`
				ChatType   string `json:"chat_type"`
			} `json:"context"`
		}
		if err := json.Unmarshal(msg.Event, &ev); err != nil {
			return IncomingEvent{}, false
		}
		if ev.Context.ChatType != "" && ev.Context.ChatType != "p2p" {
			return IncomingEvent{}, false
		}
		tok, _ := ev.Action.Value["action_token"].(string)
		if strings.TrimSpace(tok) == "" || ev.Operator.OpenID == "" {
			return IncomingEvent{}, false
		}
		return IncomingEvent{
			BotID:          a.botID,
			Platform:       PlatformFeishu,
			ExternalUserID: ev.Operator.OpenID,
			ExternalChatID: ev.Context.OpenChatID,
			ActionToken:    strings.TrimSpace(tok),
		}, true
	}
	return IncomingEvent{}, false
}

func (a *feishuAdapter) Send(ctx context.Context, chatID string, userID string, msg ReplyMessage) error {
	dest := strings.TrimSpace(userID)
	if dest == "" {
		dest = strings.TrimSpace(chatID)
	}
	if dest == "" {
		return errors.New("feishu: missing receive_id")
	}
	tok, err := a.getTenantToken(ctx)
	if err != nil {
		return err
	}
	recvType := "open_id"
	if strings.HasPrefix(dest, "oc_") {
		recvType = "chat_id"
	}
	target := a.apiBase() + "/open-apis/im/v1/messages?receive_id_type=" + recvType
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}

	var imgKey string
	if img := strings.TrimSpace(msg.ImageURL); img != "" {
		imgKey = a.uploadImage(ctx, tok, img)
	}

	var msgType, contentJSON string
	if len(msg.Buttons) > 0 || imgKey != "" {
		msgType = "interactive"
		contentJSON = buildFeishuCardJSON(msg, imgKey)
	} else {
		msgType = "text"
		rawText, _ := json.Marshal(map[string]string{
			"text": formatReplyText(msg, false),
		})
		contentJSON = string(rawText)
	}

	payload, _ := json.Marshal(map[string]string{
		"receive_id": dest,
		"msg_type":   msgType,
		"content":    contentJSON,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := a.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("发送飞书消息失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("飞书消息 HTTP %d: %s", resp.StatusCode, scrubSecretValues(string(body), a.creds))
	}
	return nil
}

func (a *feishuAdapter) uploadImage(ctx context.Context, tok, imgURL string) string {
	data, filename, err := fetchPosterBytes(ctx, a.guard, a.httpCli, imgURL)
	if err != nil {
		return ""
	}
	target := a.apiBase() + "/open-apis/im/v1/images"
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return ""
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("image_type", "message"); err != nil {
		return ""
	}
	part, err := mw.CreateFormFile("image", filename)
	if err != nil {
		return ""
	}
	if _, err := part.Write(data); err != nil {
		return ""
	}
	if err := mw.Close(); err != nil {
		return ""
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &buf)
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var out struct {
		Code int `json:"code"`
		Data struct {
			ImageKey string `json:"image_key"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &out) == nil && out.Code == 0 {
		return strings.TrimSpace(out.Data.ImageKey)
	}
	return ""
}

func buildFeishuCardJSON(msg ReplyMessage, imgKey string) string {
	var bodyParts []string
	if strings.TrimSpace(msg.Body) != "" {
		bodyParts = append(bodyParts, strings.TrimSpace(msg.Body))
	}
	if strings.TrimSpace(msg.NumberedHint) != "" {
		bodyParts = append(bodyParts, strings.TrimSpace(msg.NumberedHint))
	}
	var elements []any
	if imgKey != "" {
		elements = append(elements, map[string]any{
			"tag":     "img",
			"img_key": imgKey,
			"mode":    "fit_horizontal",
			"alt": map[string]string{
				"tag":     "plain_text",
				"content": "海报",
			},
		})
	}
	elements = append(elements, map[string]any{
		"tag":     "markdown",
		"content": strings.Join(bodyParts, "\n\n"),
	})
	for _, row := range msg.Buttons {
		actions := make([]any, 0, len(row))
		for _, b := range row {
			actions = append(actions, map[string]any{
				"tag":  "button",
				"type": "primary",
				"text": map[string]string{
					"tag":     "plain_text",
					"content": b.Label,
				},
				"value": map[string]string{
					"action_token": b.Token,
				},
			})
		}
		if len(actions) > 0 {
			elements = append(elements, map[string]any{
				"tag":     "action",
				"actions": actions,
			})
		}
	}

	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "yijie 影音助手"
	}
	card := map[string]any{
		"header": map[string]any{
			"template": "blue",
			"title": map[string]string{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"elements": elements,
	}
	raw, _ := json.Marshal(card)
	return string(raw)
}

func decryptFeishuPayload(cipherB64, encryptKey string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return nil, err
	}
	if len(raw) < aes.BlockSize {
		return nil, errors.New("ciphertext too short")
	}
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	iv := raw[:aes.BlockSize]
	ct := raw[aes.BlockSize:]
	if len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext length")
	}
	mode := cipher.NewCBCDecrypter(block, iv)
	pt := make([]byte, len(ct))
	mode.CryptBlocks(pt, ct)
	return pkcs7Unpad(pt, aes.BlockSize)
}

// Feishu pbbp2.Frame protobuf wire encoding/decoding via protowire (zero extra deps).
type feishuHeader struct {
	Key   string
	Value string
}

type feishuFrame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []feishuHeader
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

func (f feishuFrame) header(key string) string {
	for _, h := range f.Headers {
		if strings.EqualFold(h.Key, key) {
			return h.Value
		}
	}
	return ""
}

func encodeFeishuFrame(f feishuFrame) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, f.SeqID)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, f.LogID)
	b = protowire.AppendTag(b, 3, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(f.Service))
	b = protowire.AppendTag(b, 4, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(f.Method))
	for _, h := range f.Headers {
		var hb []byte
		if h.Key != "" {
			hb = protowire.AppendTag(hb, 1, protowire.BytesType)
			hb = protowire.AppendString(hb, h.Key)
		}
		if h.Value != "" {
			hb = protowire.AppendTag(hb, 2, protowire.BytesType)
			hb = protowire.AppendString(hb, h.Value)
		}
		b = protowire.AppendTag(b, 5, protowire.BytesType)
		b = protowire.AppendBytes(b, hb)
	}
	if f.PayloadEncoding != "" {
		b = protowire.AppendTag(b, 6, protowire.BytesType)
		b = protowire.AppendString(b, f.PayloadEncoding)
	}
	if f.PayloadType != "" {
		b = protowire.AppendTag(b, 7, protowire.BytesType)
		b = protowire.AppendString(b, f.PayloadType)
	}
	if len(f.Payload) > 0 {
		b = protowire.AppendTag(b, 8, protowire.BytesType)
		b = protowire.AppendBytes(b, f.Payload)
	}
	if f.LogIDNew != "" {
		b = protowire.AppendTag(b, 9, protowire.BytesType)
		b = protowire.AppendString(b, f.LogIDNew)
	}
	return b
}

func decodeFeishuFrame(raw []byte) (feishuFrame, error) {
	var f feishuFrame
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return f, protowire.ParseError(n)
		}
		b = b[n:]
		switch num {
		case 1:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.SeqID = v
			b = b[m:]
		case 2:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.LogID = v
			b = b[m:]
		case 3:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Service = int32(v)
			b = b[m:]
		case 4:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Method = int32(v)
			b = b[m:]
		case 5:
			hb, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Headers = append(f.Headers, decodeFeishuHeader(hb))
			b = b[m:]
		case 6:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.PayloadEncoding = s
			b = b[m:]
		case 7:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.PayloadType = s
			b = b[m:]
		case 8:
			p, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.Payload = append([]byte(nil), p...)
			b = b[m:]
		case 9:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			f.LogIDNew = s
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return f, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return f, nil
}

func decodeFeishuHeader(b []byte) feishuHeader {
	var h feishuHeader
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch num {
		case 1:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return h
			}
			h.Key = s
			b = b[m:]
		case 2:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return h
			}
			h.Value = s
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return h
			}
			b = b[m:]
		}
	}
	return h
}
