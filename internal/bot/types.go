package bot

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"yijie/internal/delivery"
)

const (
	PlatformTelegram = "telegram"
	PlatformFeishu   = "feishu"
	PlatformDingTalk = "dingtalk"
	PlatformWeCom    = "wecom"

	TransportLongPoll = "long_poll"
	TransportStream   = "stream"
	TransportWebhook  = "webhook"

	StatusConnected  = "connected"
	StatusConnecting = "connecting"
	StatusStopped    = "stopped"
	StatusError      = "error"
)

// ValidPlatform reports whether p is a supported IM bot platform.
func ValidPlatform(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case PlatformTelegram, PlatformFeishu, PlatformDingTalk, PlatformWeCom:
		return true
	default:
		return false
	}
}

// DefaultTransport returns the preferred transport for a platform.
func DefaultTransport(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case PlatformTelegram:
		return TransportLongPoll
	case PlatformFeishu, PlatformDingTalk:
		return TransportStream
	case PlatformWeCom:
		return TransportWebhook
	default:
		return ""
	}
}

// ValidTransportForPlatform reports whether transport is supported on platform.
func ValidTransportForPlatform(platform, transport string) bool {
	p := strings.ToLower(strings.TrimSpace(platform))
	t := strings.ToLower(strings.TrimSpace(transport))
	switch p {
	case PlatformTelegram:
		return t == TransportLongPoll || t == TransportWebhook
	case PlatformFeishu, PlatformDingTalk:
		return t == TransportStream || t == TransportWebhook
	case PlatformWeCom:
		return t == TransportWebhook
	default:
		return false
	}
}

// BotCredentials stores platform-specific credentials encrypted at rest in SQLite.
type BotCredentials struct {
	BotToken          string `json:"bot_token,omitempty"`
	WebhookSecret     string `json:"webhook_secret,omitempty"`
	AppID             string `json:"app_id,omitempty"`
	AppSecret         string `json:"app_secret,omitempty"`
	VerificationToken string `json:"verification_token,omitempty"`
	EncryptKey        string `json:"encrypt_key,omitempty"`
	ClientID          string `json:"client_id,omitempty"`
	ClientSecret      string `json:"client_secret,omitempty"`
	RobotCode         string `json:"robot_code,omitempty"`
	CorpID            string `json:"corp_id,omitempty"`
	AgentID           string `json:"agent_id,omitempty"`
	CorpSecret        string `json:"corp_secret,omitempty"`
	Token             string `json:"token,omitempty"`
	EncodingAESKey    string `json:"encoding_aes_key,omitempty"`
	APIBase           string `json:"api_base,omitempty"`
}

// BotSettings stores bot-level subscription defaults (private chat only).
type BotSettings struct {
	DefaultAutonomyMode     string `json:"default_autonomy_mode,omitempty"` // "auto" | "manual"
	DefaultQualityProfileID string `json:"default_quality_profile_id,omitempty"`
	DefaultTargetProviderID string `json:"default_target_provider_id,omitempty"`
	DefaultTargetLibraryID  string `json:"default_target_library_id,omitempty"`
}

func normalizeSettings(s BotSettings) BotSettings {
	mode := strings.ToLower(strings.TrimSpace(s.DefaultAutonomyMode))
	if mode != "manual" {
		mode = "auto"
	}
	return BotSettings{
		DefaultAutonomyMode:     mode,
		DefaultQualityProfileID: strings.TrimSpace(s.DefaultQualityProfileID),
		DefaultTargetProviderID: strings.TrimSpace(s.DefaultTargetProviderID),
		DefaultTargetLibraryID:  strings.TrimSpace(s.DefaultTargetLibraryID),
	}
}

// BotView is the safe external representation returned to API callers (never includes plaintext secrets).
type BotView struct {
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	Platform          string      `json:"platform"`
	Transport         string      `json:"transport"`
	Settings          BotSettings `json:"settings"`
	Enabled           bool        `json:"enabled"`
	Status            string      `json:"status"`
	LastError         string      `json:"last_error,omitempty"`
	HasCredentials    bool        `json:"has_credentials"`
	CredentialSummary string      `json:"credential_summary,omitempty"`
	BindingCount      int         `json:"binding_count"`
	WebhookPath       string      `json:"webhook_path,omitempty"`
	CreatedAt         string      `json:"created_at"`
	UpdatedAt         string      `json:"updated_at"`
}

// CreateBotInput creates a new IM bot.
type CreateBotInput struct {
	Name        string         `json:"name"`
	Platform    string         `json:"platform"`
	Transport   string         `json:"transport,omitempty"`
	Credentials BotCredentials `json:"credentials"`
	Settings    BotSettings    `json:"settings"`
	Enabled     *bool          `json:"enabled,omitempty"`
}

// UpdateBotInput updates an existing IM bot; non-empty credential fields overwrite while empty fields preserve existing secrets.
type UpdateBotInput struct {
	Name        string         `json:"name"`
	Transport   string         `json:"transport,omitempty"`
	Credentials BotCredentials `json:"credentials"`
	Settings    *BotSettings   `json:"settings,omitempty"`
	Enabled     *bool          `json:"enabled,omitempty"`
}

// BindingView represents one IM user <-> YiJie user binding.
type BindingView struct {
	ID             string `json:"id"`
	BotID          string `json:"bot_id"`
	BotName        string `json:"bot_name,omitempty"`
	Platform       string `json:"platform"`
	ExternalUserID string `json:"external_user_id"`
	ExternalChatID string `json:"external_chat_id,omitempty"`
	ExternalName   string `json:"external_name,omitempty"`
	YijieUserID    string `json:"yijie_user_id"`
	YijieUsername  string `json:"yijie_username,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// BindCodeView returns a short-lived 6-digit binding code generated on Web for `/bind <code>`.
type BindCodeView struct {
	Code         string `json:"code"`
	ExpiresAt    string `json:"expires_at"`
	ExpiresInSec int    `json:"expires_in_sec"`
}

type botRecord struct {
	ID             string
	Name           string
	Platform       string
	Transport      string
	CredentialsEnc string
	Settings       BotSettings
	Enabled        bool
	Status         string
	LastError      string
	CreatedAt      string
	UpdatedAt      string
}

// IncomingEvent normalizes a private-chat message or interactive action callback across platforms.
type IncomingEvent struct {
	BotID          string
	Platform       string
	ExternalUserID string
	ExternalChatID string
	ExternalName   string
	Text           string
	ActionToken    string
	CallbackID     string
	SessionWebhook string
	MessageID      string
}

// ActionButton represents an interactive button rendered in cards / inline keyboards.
type ActionButton struct {
	Label string
	Token string
}

// ReplyMessage is the platform-agnostic response sent back to a private chat.
type ReplyMessage struct {
	Title         string
	Body          string
	Buttons       [][]ActionButton
	NumberedHint  string
	CallbackID    string
	EditMessageID string
	SessionHook   string
}

// ActionKind enumerates interactive button / numeric shortcut callbacks stored in ActionStore.
type ActionKind string

const (
	ActionSubscribe        ActionKind = "sub"
	ActionConfirmCandidate ActionKind = "confirm"
	ActionSelectIntent     ActionKind = "pick_intent"
	ActionRetryIntent      ActionKind = "retry"
	ActionDeleteIntent     ActionKind = "del"
)

// ActionPayload stores the deferred server-side context for a short callback token.
type ActionPayload struct {
	Kind          ActionKind
	OwnerUserID   string
	Title         string
	OriginalTitle string
	Year          int
	MediaType     string
	TMDBID        string
	DoubanID      string
	IMDBID        string
	BangumiID     string
	PosterURL     string
	Overview      string
	TargetSeason  int
	QualityHint   string
	IntentID      string
	CandidateID   string
	CreatedAt     time.Time
}

// Adapter encapsulates platform-specific transport and message formatting.
type Adapter interface {
	Run(ctx context.Context, onEvent func(context.Context, IncomingEvent)) error
	Send(ctx context.Context, chatID, userID string, msg ReplyMessage) error
	HandleWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request, onEvent func(context.Context, IncomingEvent))
	Test(ctx context.Context) error
}

// StatusAware is optionally implemented by streaming/long-polling adapters to report live connection state transitions.
type StatusAware interface {
	SetStatusHook(fn func(status, lastErr string))
}

func validateCredentials(platform, transport string, c BotCredentials) error {
	if strings.TrimSpace(c.APIBase) != "" {
		u, err := url.Parse(strings.TrimSpace(c.APIBase))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errInvalid("APIBase 必须是合法的 http/https 地址")
		}
	}
	switch platform {
	case PlatformTelegram:
		if strings.TrimSpace(c.BotToken) == "" {
			return errInvalid("Telegram Bot Token 不能为空")
		}
	case PlatformFeishu:
		if strings.TrimSpace(c.AppID) == "" || strings.TrimSpace(c.AppSecret) == "" {
			return errInvalid("飞书 App ID 与 App Secret 不能为空")
		}
	case PlatformDingTalk:
		if strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.ClientSecret) == "" {
			return errInvalid("钉钉 Client ID 与 Client Secret 不能为空")
		}
	case PlatformWeCom:
		if strings.TrimSpace(c.CorpID) == "" || strings.TrimSpace(c.AgentID) == "" || strings.TrimSpace(c.CorpSecret) == "" {
			return errInvalid("企业微信 CorpID、AgentID 与 Secret 不能为空")
		}
		if transport == TransportWebhook && (strings.TrimSpace(c.Token) == "" || len(strings.TrimSpace(c.EncodingAESKey)) != 43) {
			return errInvalid("企业微信回调模式需要 Token 与 43 位 EncodingAESKey")
		}
	}
	return nil
}

func mergeCredentials(base, patch BotCredentials) BotCredentials {
	pick := func(oldVal, newVal string) string {
		if strings.TrimSpace(newVal) != "" {
			return strings.TrimSpace(newVal)
		}
		return strings.TrimSpace(oldVal)
	}
	return BotCredentials{
		BotToken:          pick(base.BotToken, patch.BotToken),
		WebhookSecret:     pick(base.WebhookSecret, patch.WebhookSecret),
		AppID:             pick(base.AppID, patch.AppID),
		AppSecret:         pick(base.AppSecret, patch.AppSecret),
		VerificationToken: pick(base.VerificationToken, patch.VerificationToken),
		EncryptKey:        pick(base.EncryptKey, patch.EncryptKey),
		ClientID:          pick(base.ClientID, patch.ClientID),
		ClientSecret:      pick(base.ClientSecret, patch.ClientSecret),
		RobotCode:         pick(base.RobotCode, patch.RobotCode),
		CorpID:            pick(base.CorpID, patch.CorpID),
		AgentID:           pick(base.AgentID, patch.AgentID),
		CorpSecret:        pick(base.CorpSecret, patch.CorpSecret),
		Token:             pick(base.Token, patch.Token),
		EncodingAESKey:    pick(base.EncodingAESKey, patch.EncodingAESKey),
		APIBase:           pick(base.APIBase, patch.APIBase),
	}
}

func summarizeCredentials(platform string, c BotCredentials) (bool, string) {
	switch platform {
	case PlatformTelegram:
		tok := strings.TrimSpace(c.BotToken)
		if tok == "" {
			return false, ""
		}
		if idx := strings.IndexByte(tok, ':'); idx > 0 {
			return true, "Bot " + tok[:idx] + ":***"
		}
		return true, "已配置 Bot Token"
	case PlatformFeishu:
		if c.AppID == "" && c.AppSecret == "" {
			return false, ""
		}
		return true, "AppID: " + maskTail(c.AppID, 6)
	case PlatformDingTalk:
		if c.ClientID == "" && c.ClientSecret == "" {
			return false, ""
		}
		return true, "ClientID: " + maskTail(c.ClientID, 6)
	case PlatformWeCom:
		if c.CorpID == "" && c.CorpSecret == "" {
			return false, ""
		}
		return true, "CorpID: " + maskTail(c.CorpID, 4) + " / AgentID: " + c.AgentID
	default:
		return false, ""
	}
}

func maskTail(s string, keep int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	if len(s) <= keep {
		return s + "***"
	}
	return s[:keep] + "***"
}

func scrubSecretValues(msg string, c BotCredentials) string {
	if msg == "" {
		return ""
	}
	for _, s := range []string{
		c.BotToken, c.WebhookSecret, c.AppSecret, c.VerificationToken, c.EncryptKey,
		c.ClientSecret, c.CorpSecret, c.Token, c.EncodingAESKey,
	} {
		s = strings.TrimSpace(s)
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "[REDACTED]")
		}
	}
	return delivery.RedactText(msg)
}
