package bot

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/delivery"
)

const defaultWeComAPIBase = "https://qyapi.weixin.qq.com"

type wecomAdapter struct {
	botID   string
	creds   BotCredentials
	guard   *delivery.Guard
	replay  *ReplayGuard
	httpCli *http.Client

	tokMu    sync.Mutex
	token    string
	tokenExp time.Time
}

func newWeComAdapter(rec botRecord, creds BotCredentials, guard *delivery.Guard, replay ...*ReplayGuard) *wecomAdapter {
	rg := defaultReplayGuard
	if len(replay) > 0 && replay[0] != nil {
		rg = replay[0]
	}
	return &wecomAdapter{
		botID:   rec.ID,
		creds:   creds,
		guard:   guard,
		replay:  rg,
		httpCli: guard.HTTPClient(15 * time.Second),
	}
}

func verifyWeComTimestampFreshnessAt(ts string, now time.Time) bool {
	sec, err := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
	if err != nil {
		return false
	}
	diff := now.Unix() - sec
	if diff < 0 {
		diff = -diff
	}
	return diff <= 300
}

func (a *wecomAdapter) apiBase() string {
	base := strings.TrimRight(strings.TrimSpace(a.creds.APIBase), "/")
	if base == "" {
		return defaultWeComAPIBase
	}
	return base
}

func (a *wecomAdapter) getAccessToken(ctx context.Context) (string, error) {
	a.tokMu.Lock()
	if a.token != "" && time.Now().Before(a.tokenExp) {
		tok := a.token
		a.tokMu.Unlock()
		return tok, nil
	}
	a.tokMu.Unlock()

	target := fmt.Sprintf("%s/cgi-bin/gettoken?corpid=%s&corpsecret=%s",
		a.apiBase(),
		url.QueryEscape(strings.TrimSpace(a.creds.CorpID)),
		url.QueryEscape(strings.TrimSpace(a.creds.CorpSecret)),
	)
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return "", fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取企业微信 token 失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var out struct {
		ErrCode     int    `json:"errcode"`
		ErrMsg      string `json:"errmsg"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.ErrCode != 0 || out.AccessToken == "" {
		return "", fmt.Errorf("企业微信鉴权失败 (%d): %s", out.ErrCode, scrubSecretValues(out.ErrMsg, a.creds))
	}

	ttl := time.Duration(out.ExpiresIn-120) * time.Second
	if ttl < time.Minute {
		ttl = 30 * time.Minute
	}
	a.tokMu.Lock()
	a.token = out.AccessToken
	a.tokenExp = time.Now().Add(ttl)
	a.tokMu.Unlock()
	return out.AccessToken, nil
}

func (a *wecomAdapter) Test(ctx context.Context) error {
	_, err := a.getAccessToken(ctx)
	return err
}

func (a *wecomAdapter) Run(_ context.Context, _ func(context.Context, IncomingEvent)) error {
	return nil
}

func (a *wecomAdapter) HandleWebhook(_ context.Context, w http.ResponseWriter, r *http.Request, onEvent func(context.Context, IncomingEvent)) {
	q := r.URL.Query()
	msgSig := strings.TrimSpace(q.Get("msg_signature"))
	ts := strings.TrimSpace(q.Get("timestamp"))
	nonce := strings.TrimSpace(q.Get("nonce"))
	if !verifyWeComTimestampFreshnessAt(ts, time.Now().UTC()) {
		http.Error(w, "stale timestamp", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		echostr := strings.TrimSpace(q.Get("echostr"))
		if !wecomVerifySignature(a.creds.Token, ts, nonce, echostr, msgSig) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		plain, err := wecomDecrypt(a.creds.EncodingAESKey, a.creds.CorpID, echostr)
		if err != nil {
			http.Error(w, "decrypt failed", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(plain)
		return

	case http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var encEnvelope struct {
			Encrypt string `xml:"Encrypt"`
		}
		if err := xml.Unmarshal(body, &encEnvelope); err != nil || strings.TrimSpace(encEnvelope.Encrypt) == "" {
			http.Error(w, "invalid xml", http.StatusBadRequest)
			return
		}
		if !wecomVerifySignature(a.creds.Token, ts, nonce, encEnvelope.Encrypt, msgSig) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		plainXML, err := wecomDecrypt(a.creds.EncodingAESKey, a.creds.CorpID, encEnvelope.Encrypt)
		if err != nil {
			http.Error(w, "decrypt failed", http.StatusBadRequest)
			return
		}

		var msg struct {
			FromUserName string `xml:"FromUserName"`
			MsgType      string `xml:"MsgType"`
			Content      string `xml:"Content"`
			MsgID        string `xml:"MsgId"`
			ChatID       string `xml:"ChatId"`
			Event        string `xml:"Event"`
			EventKey     string `xml:"EventKey"`
		}
		if err := xml.Unmarshal(plainXML, &msg); err != nil {
			http.Error(w, "invalid inner xml", http.StatusBadRequest)
			return
		}

		_, _ = w.Write([]byte("success"))

		// Private-chat only: ignore messages tied to a group ChatId.
		if strings.TrimSpace(msg.ChatID) != "" || strings.TrimSpace(msg.FromUserName) == "" {
			return
		}
		var ev IncomingEvent
		switch strings.ToLower(strings.TrimSpace(msg.MsgType)) {
		case "text":
			if strings.TrimSpace(msg.Content) == "" {
				return
			}
			ev = IncomingEvent{
				BotID:          a.botID,
				Platform:       PlatformWeCom,
				ExternalUserID: strings.TrimSpace(msg.FromUserName),
				ExternalChatID: strings.TrimSpace(msg.FromUserName),
				Text:           strings.TrimSpace(msg.Content),
				MessageID:      strings.TrimSpace(msg.MsgID),
			}
		case "event":
			if strings.TrimSpace(msg.EventKey) == "" {
				return
			}
			ev = IncomingEvent{
				BotID:          a.botID,
				Platform:       PlatformWeCom,
				ExternalUserID: strings.TrimSpace(msg.FromUserName),
				ExternalChatID: strings.TrimSpace(msg.FromUserName),
				ActionToken:    strings.TrimSpace(msg.EventKey),
			}
		default:
			return
		}

		eventID := strings.TrimSpace(ev.MessageID)
		if eventID == "" {
			// Derive the fallback key only from signature-authenticated fields
			// (encrypted envelope + ts/nonce/msg_signature). The unauthenticated
			// outer XML wrapper and Content-Type header must not change the key.
			eventID = fallbackReplayEventID([]byte(strings.TrimSpace(encEnvelope.Encrypt)), ts, nonce, msgSig)
		}
		if !a.replay.Claim(ev.Platform, a.botID, eventID) {
			return
		}
		go func(event IncomingEvent) {
			dCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			onEvent(dCtx, event)
		}(ev)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *wecomAdapter) Send(ctx context.Context, _ string, userID string, msg ReplyMessage) error {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return errors.New("wecom: missing touser")
	}
	tok, err := a.getAccessToken(ctx)
	if err != nil {
		return err
	}
	target := fmt.Sprintf("%s/cgi-bin/message/send?access_token=%s", a.apiBase(), url.QueryEscape(tok))
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}

	var agentID any = strings.TrimSpace(a.creds.AgentID)
	if idNum, err := strconv.Atoi(strings.TrimSpace(a.creds.AgentID)); err == nil {
		agentID = idNum
	}

	payload, _ := json.Marshal(map[string]any{
		"touser":  uid,
		"msgtype": "text",
		"agentid": agentID,
		"text": map[string]string{
			"content": formatReplyText(msg, false),
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("发送企业微信消息失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var res struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if json.Unmarshal(body, &res) == nil && res.ErrCode != 0 {
		return fmt.Errorf("企业微信发送失败 (%d): %s", res.ErrCode, scrubSecretValues(res.ErrMsg, a.creds))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("企业微信 HTTP %d: %s", resp.StatusCode, scrubSecretValues(string(body), a.creds))
	}
	return nil
}

func wecomVerifySignature(token, timestamp, nonce, msgEncrypt, wantSig string) bool {
	if token == "" || timestamp == "" || nonce == "" || msgEncrypt == "" || wantSig == "" {
		return false
	}
	parts := []string{strings.TrimSpace(token), timestamp, nonce, msgEncrypt}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	got := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(wantSig))) == 1
}

func wecomDecodeAESKey(encodingAESKey string) ([]byte, error) {
	k := strings.TrimSpace(encodingAESKey)
	if len(k) != 43 {
		return nil, errors.New("encoding_aes_key must be 43 chars")
	}
	return base64.StdEncoding.DecodeString(k + "=")
}

func wecomDecrypt(encodingAESKey, corpID, cipherB64 string) ([]byte, error) {
	aesKey, err := wecomDecodeAESKey(encodingAESKey)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherB64))
	if err != nil {
		return nil, err
	}
	if len(raw) < aes.BlockSize || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("invalid ciphertext length")
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	iv := aesKey[:aes.BlockSize]
	pt := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, raw)
	unpadded, err := pkcs7Unpad(pt, 32)
	if err != nil {
		return nil, err
	}
	if len(unpadded) < 20 {
		return nil, errors.New("decrypted payload too short")
	}
	msgLen := int(binary.BigEndian.Uint32(unpadded[16:20]))
	if msgLen < 0 || 20+msgLen > len(unpadded) {
		return nil, errors.New("invalid decrypted message length")
	}
	msg := unpadded[20 : 20+msgLen]
	recvCorp := string(unpadded[20+msgLen:])
	if wantCorp := strings.TrimSpace(corpID); wantCorp != "" && recvCorp != wantCorp {
		return nil, errors.New("corp_id mismatch")
	}
	return msg, nil
}

func wecomEncrypt(encodingAESKey, corpID string, plain []byte) (string, error) {
	aesKey, err := wecomDecodeAESKey(encodingAESKey)
	if err != nil {
		return "", err
	}
	var rnd [16]byte
	_, _ = rand.Read(rnd[:])
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(plain)))

	var buf bytes.Buffer
	buf.Write(rnd[:])
	buf.Write(lenBuf[:])
	buf.Write(plain)
	buf.WriteString(strings.TrimSpace(corpID))

	padded := pkcs7Pad(buf.Bytes(), 32)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return "", err
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, aesKey[:aes.BlockSize]).CryptBlocks(ct, padded)
	return base64.StdEncoding.EncodeToString(ct), nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	if pad == 0 {
		pad = blockSize
	}
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty plaintext")
	}
	pad := int(data[len(data)-1])
	if pad <= 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid pkcs7 padding")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("corrupt pkcs7 padding")
		}
	}
	return data[:len(data)-pad], nil
}
