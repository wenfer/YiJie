package notify

import (
	"errors"
	"net/url"
	"regexp"
	"strings"

	"yijie/internal/delivery"
)

// Supported notification channel kinds.
const (
	KindWebhook  = "webhook"
	KindTelegram = "telegram"
	KindFeishu   = "feishu"
	KindWeCom    = "wecom"
	KindDingTalk = "dingtalk"
)

// Supported domain notification event names.
const (
	EventIntentFulfilled       = "intent.fulfilled"
	EventIntentAwaitingConfirm = "intent.awaiting_confirm"
	EventIntentFailed          = "intent.failed"
	EventSourceMounted         = "source.mounted"
	EventProviderRateLimited   = "provider.rate_limited"
)

// Common errors returned by the notification service.
var (
	ErrNotFound     = errors.New("notify: channel not found")
	ErrInvalidInput = errors.New("notify: invalid input")
	ErrSSRFBlocked  = errors.New("notify: endpoint blocked by SSRF guard")
)

// Channel is the safe external representation of a notification channel.
// Plaintext endpoints and signing secrets are NEVER included.
type Channel struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Kind           string   `json:"kind"`
	EndpointMasked string   `json:"endpoint_masked"`
	HasSecret      bool     `json:"has_secret"`
	Events         []string `json:"events"`
	Enabled        bool     `json:"enabled"`
	LastSentAt     string   `json:"last_sent_at,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

// CreateChannelInput defines parameters for creating a notification channel.
type CreateChannelInput struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Endpoint string   `json:"endpoint"`
	Secret   string   `json:"secret,omitempty"`
	Events   []string `json:"events"`
	Enabled  *bool    `json:"enabled,omitempty"`
}

// UpdateChannelInput defines parameters for updating an existing notification channel.
// Empty Endpoint preserves the existing encrypted endpoint; nil Secret preserves the existing secret.
type UpdateChannelInput struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Endpoint string   `json:"endpoint,omitempty"`
	Secret   *string  `json:"secret,omitempty"`
	Events   []string `json:"events"`
	Enabled  *bool    `json:"enabled,omitempty"`
}

// DispatchResult reports per-channel delivery outcomes for a DispatchEvent call.
type DispatchResult struct {
	Attempted int      `json:"attempted"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors,omitempty"`
}

// ValidKind reports whether kind is a supported notification channel kind.
func ValidKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindWebhook, KindTelegram, KindFeishu, KindWeCom, KindDingTalk:
		return true
	default:
		return false
	}
}

// ValidEvent reports whether ev is a supported notification event filter.
func ValidEvent(ev string) bool {
	switch strings.TrimSpace(ev) {
	case EventIntentFulfilled, EventIntentAwaitingConfirm, EventIntentFailed, EventSourceMounted, EventProviderRateLimited:
		return true
	default:
		return false
	}
}

// AllEvents returns the default list of all supported notification event names.
func AllEvents() []string {
	return []string{
		EventIntentFulfilled,
		EventIntentAwaitingConfirm,
		EventIntentFailed,
		EventSourceMounted,
		EventProviderRateLimited,
	}
}

func normalizeEvents(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		ev := strings.TrimSpace(raw)
		if ev == "" {
			continue
		}
		if !ValidEvent(ev) {
			return nil, errors.New("unsupported notification event: " + ev)
		}
		if _, dup := seen[ev]; dup {
			continue
		}
		seen[ev] = struct{}{}
		out = append(out, ev)
	}
	return out, nil
}

var telegramBotSegRe = regexp.MustCompile(`(?i)^bot\d+:.+$`)

// MaskEndpoint masks userinfo, query parameters, fragments, Telegram bot tokens,
// and webhook hook token path segments so secrets never leak in UI or logs.
func MaskEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return delivery.RedactText(trimmed)
	}
	if u.User != nil {
		u.User = url.User("REDACTED")
	}
	hasQuery := u.RawQuery != ""
	u.RawQuery = ""
	u.Fragment = ""

	if u.Path != "" {
		segs := strings.Split(u.Path, "/")
		maskNext := false
		for i, seg := range segs {
			if seg == "" {
				continue
			}
			lower := strings.ToLower(seg)
			if telegramBotSegRe.MatchString(seg) {
				segs[i] = "bot***"
				continue
			}
			if maskNext {
				segs[i] = "***"
				maskNext = false
				continue
			}
			if lower == "hook" || lower == "hooks" || lower == "webhooks" {
				maskNext = true
				continue
			}
			// Mask long opaque token-like trailing segments (UUIDs / random keys).
			if i == len(segs)-1 && len(seg) >= 16 && lower != "sendmessage" {
				segs[i] = "***"
			}
		}
		u.Path = strings.Join(segs, "/")
	}

	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString("://")
	}
	if u.User != nil {
		b.WriteString("REDACTED@")
	}
	b.WriteString(u.Host)
	b.WriteString(u.Path)
	if hasQuery {
		b.WriteString("?***")
	}
	return b.String()
}

// scrubSecrets ensures plaintext endpoints, bot tokens, and signing secrets never appear in errors or logs.
func scrubSecrets(msg, endpoint, secret string) string {
	if msg == "" {
		return ""
	}
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
	}
	if endpoint != "" {
		masked := MaskEndpoint(endpoint)
		msg = strings.ReplaceAll(msg, endpoint, masked)
		if u, err := url.Parse(endpoint); err == nil {
			for _, seg := range strings.Split(u.Path, "/") {
				if telegramBotSegRe.MatchString(seg) || len(seg) >= 16 {
					msg = strings.ReplaceAll(msg, seg, "***")
				}
			}
			if u.RawQuery != "" {
				msg = strings.ReplaceAll(msg, u.RawQuery, "redacted=1")
			}
		}
	}
	return delivery.RedactText(msg)
}
