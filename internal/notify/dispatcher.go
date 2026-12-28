package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type outboundPayload struct {
	targetURL string
	body      []byte
	headers   map[string]string
}

func buildOutboundPayload(kind, endpoint, secret, eventName, title, body string, metadata map[string]any, now time.Time) (*outboundPayload, error) {
	headers := map[string]string{
		"Content-Type": "application/json; charset=utf-8",
		"User-Agent":   "YiJie-Notify/1.0",
	}

	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindWebhook:
		ts := now.UTC().Format(time.RFC3339)
		payload := map[string]any{
			"event":     eventName,
			"title":     title,
			"body":      body,
			"metadata":  metadata,
			"timestamp": ts,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		headers["X-YiJie-Event"] = eventName
		// R-O3 / V2: 显式时间戳头便于接收方做 ±5min 新鲜度检查与重放去重，与 body.timestamp 使用同一 RFC3339 值。
		// X-YiJie-Signature-V2 将 ts 与 rawBody 共同入签（HMAC-SHA256(secret, ts + "." + rawBody)），
		// 接收方必须优先校验 V2 签名并在验签后强制核对 body.timestamp == X-YiJie-Timestamp；
		// 保留 X-YiJie-Signature（V1，仅签 rawBody）用于向后兼容旧接收方。
		headers["X-YiJie-Timestamp"] = ts
		if secret != "" {
			headers["X-YiJie-Signature"] = "sha256=" + computeWebhookHMAC(secret, raw)
			headers["X-YiJie-Signature-V2"] = "sha256=" + computeWebhookHMACV2(secret, ts, raw)
		}
		return &outboundPayload{
			targetURL: endpoint,
			body:      raw,
			headers:   headers,
		}, nil

	case KindTelegram:
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid telegram endpoint", ErrInvalidInput)
		}
		chatID := strings.TrimSpace(u.Query().Get("chat_id"))
		if chatID == "" && strings.TrimSpace(secret) != "" {
			chatID = strings.TrimSpace(secret)
		}
		// Keep clean endpoint without duplicating chat_id in query string if present.
		postURL := endpoint
		if u.RawQuery != "" {
			q := u.Query()
			q.Del("chat_id")
			u.RawQuery = q.Encode()
			postURL = u.String()
		}
		text := formatPlainText(title, body)
		payload := map[string]any{
			"text":                     text,
			"disable_web_page_preview": true,
		}
		if chatID != "" {
			payload["chat_id"] = chatID
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &outboundPayload{
			targetURL: postURL,
			body:      raw,
			headers:   headers,
		}, nil

	case KindFeishu:
		payload := map[string]any{
			"msg_type": "text",
			"content": map[string]string{
				"text": formatPlainText(title, body),
			},
		}
		if secret != "" {
			ts := strconv.FormatInt(now.UTC().Unix(), 10)
			payload["timestamp"] = ts
			payload["sign"] = computeFeishuSign(ts, secret)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &outboundPayload{
			targetURL: endpoint,
			body:      raw,
			headers:   headers,
		}, nil

	case KindWeCom:
		md := formatMarkdownText(title, body)
		payload := map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"content": md,
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &outboundPayload{
			targetURL: endpoint,
			body:      raw,
			headers:   headers,
		}, nil

	case KindDingTalk:
		postURL := endpoint
		if secret != "" {
			u, err := url.Parse(endpoint)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid dingtalk endpoint", ErrInvalidInput)
			}
			ts := strconv.FormatInt(now.UTC().UnixMilli(), 10)
			q := u.Query()
			q.Set("timestamp", ts)
			q.Set("sign", computeDingTalkSign(ts, secret))
			u.RawQuery = q.Encode()
			postURL = u.String()
		}
		mdTitle := strings.TrimSpace(title)
		if mdTitle == "" {
			mdTitle = "yijie 通知"
		}
		payload := map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"title": mdTitle,
				"text":  formatMarkdownText(title, body),
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &outboundPayload{
			targetURL: postURL,
			body:      raw,
			headers:   headers,
		}, nil

	default:
		return nil, fmt.Errorf("%w: unsupported channel kind %q", ErrInvalidInput, kind)
	}
}

func computeWebhookHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func computeWebhookHMACV2(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func computeFeishuSign(timestamp, secret string) string {
	key := timestamp + "\n" + secret
	mac := hmac.New(sha256.New, []byte(key))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func computeDingTalkSign(timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func formatPlainText(title, body string) string {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" {
		return body
	}
	if body == "" {
		return title
	}
	return title + "\n" + body
}

func formatMarkdownText(title, body string) string {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" {
		return body
	}
	if body == "" {
		return "**" + title + "**"
	}
	return "**" + title + "**\n" + body
}

func (s *Service) sendChannelRequest(ctx context.Context, kind, endpoint, secret, eventName, title, body string, metadata map[string]any) error {
	if err := s.guard.ValidateHTTPURL(endpoint); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecrets(err.Error(), endpoint, secret))
	}

	out, err := buildOutboundPayload(kind, endpoint, secret, eventName, title, body, metadata, s.now())
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, out.targetURL, bytes.NewReader(out.body))
	if err != nil {
		return fmt.Errorf("build notify request failed: %s", scrubSecrets(err.Error(), endpoint, secret))
	}
	for k, v := range out.headers {
		req.Header.Set(k, v)
	}

	resp, err := s.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("notify request failed: %s", scrubSecrets(err.Error(), endpoint, secret))
	}
	defer resp.Body.Close()

	// Drain small response body for connection reuse and diagnostics without leaking secrets.
	respSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(respSnippet))
		if msg != "" {
			return fmt.Errorf("upstream returned HTTP %d: %s", resp.StatusCode, scrubSecrets(msg, endpoint, secret))
		}
		return fmt.Errorf("upstream returned HTTP %d", resp.StatusCode)
	}
	return nil
}
