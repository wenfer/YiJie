package bot

import (
	"bytes"
	"context"
	"crypto/subtle"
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

	"yijie/internal/delivery"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

type telegramAdapter struct {
	botID     string
	transport string
	creds     BotCredentials
	guard     *delivery.Guard
	replay    *ReplayGuard
	shortCli  *http.Client
	pollCli   *http.Client

	statusMu   sync.RWMutex
	statusHook func(status, lastErr string)
}

func newTelegramAdapter(rec botRecord, creds BotCredentials, guard *delivery.Guard, replay ...*ReplayGuard) *telegramAdapter {
	rg := defaultReplayGuard
	if len(replay) > 0 && replay[0] != nil {
		rg = replay[0]
	}
	return &telegramAdapter{
		botID:     rec.ID,
		transport: rec.Transport,
		creds:     creds,
		guard:     guard,
		replay:    rg,
		shortCli:  guard.HTTPClient(15 * time.Second),
		pollCli:   guard.HTTPClient(40 * time.Second),
	}
}

func (a *telegramAdapter) SetStatusHook(fn func(status, lastErr string)) {
	a.statusMu.Lock()
	a.statusHook = fn
	a.statusMu.Unlock()
}

func (a *telegramAdapter) reportStatus(st, lastErr string) {
	a.statusMu.RLock()
	fn := a.statusHook
	a.statusMu.RUnlock()
	if fn != nil {
		fn(st, lastErr)
	}
}

func (a *telegramAdapter) apiURL(method string) string {
	base := strings.TrimRight(strings.TrimSpace(a.creds.APIBase), "/")
	if base == "" {
		base = defaultTelegramAPIBase
	}
	return fmt.Sprintf("%s/bot%s/%s", base, strings.TrimSpace(a.creds.BotToken), method)
}

func (a *telegramAdapter) Test(ctx context.Context) error {
	target := a.apiURL("getMe")
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("构造请求失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	resp, err := a.shortCli.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Telegram 失败: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var res struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(body, &res); err != nil || !res.OK {
		msg := strings.TrimSpace(res.Description)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("Telegram 验证失败: %s", scrubSecretValues(msg, a.creds))
	}
	return nil
}

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		MessageID int64 `json:"message_id"`
		From      *struct {
			ID        int64  `json:"id"`
			FirstName string `json:"first_name"`
			Username  string `json:"username"`
		} `json:"from"`
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		Text string `json:"text"`
	} `json:"message"`
	CallbackQuery *struct {
		ID   string `json:"id"`
		From struct {
			ID        int64  `json:"id"`
			FirstName string `json:"first_name"`
			Username  string `json:"username"`
		} `json:"from"`
		Data    string `json:"data"`
		Message *struct {
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

func (a *telegramAdapter) updateToEvent(u tgUpdate) (IncomingEvent, bool) {
	if u.CallbackQuery != nil && u.CallbackQuery.Message != nil {
		// Private-chat only: ignore group/supergroup/channel callbacks.
		if u.CallbackQuery.Message.Chat.Type != "private" {
			return IncomingEvent{}, false
		}
		name := strings.TrimSpace(u.CallbackQuery.From.FirstName)
		if u.CallbackQuery.From.Username != "" {
			name = "@" + u.CallbackQuery.From.Username
		}
		return IncomingEvent{
			BotID:          a.botID,
			Platform:       PlatformTelegram,
			ExternalUserID: fmt.Sprintf("%d", u.CallbackQuery.From.ID),
			ExternalChatID: fmt.Sprintf("%d", u.CallbackQuery.Message.Chat.ID),
			ExternalName:   name,
			ActionToken:    strings.TrimSpace(u.CallbackQuery.Data),
			CallbackID:     u.CallbackQuery.ID,
			MessageID:      fmt.Sprintf("%d", u.CallbackQuery.Message.MessageID),
		}, true
	}
	if u.Message != nil && u.Message.From != nil {
		// Private-chat only: ignore group/supergroup/channel messages.
		if u.Message.Chat.Type != "private" {
			return IncomingEvent{}, false
		}
		text := strings.TrimSpace(u.Message.Text)
		if text == "" {
			return IncomingEvent{}, false
		}
		name := strings.TrimSpace(u.Message.From.FirstName)
		if u.Message.From.Username != "" {
			name = "@" + u.Message.From.Username
		}
		return IncomingEvent{
			BotID:          a.botID,
			Platform:       PlatformTelegram,
			ExternalUserID: fmt.Sprintf("%d", u.Message.From.ID),
			ExternalChatID: fmt.Sprintf("%d", u.Message.Chat.ID),
			ExternalName:   name,
			Text:           text,
			MessageID:      fmt.Sprintf("%d", u.Message.MessageID),
		}, true
	}
	return IncomingEvent{}, false
}

func (a *telegramAdapter) Run(ctx context.Context, onEvent func(context.Context, IncomingEvent)) error {
	if a.transport == TransportWebhook {
		return nil
	}
	var offset int64
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		updates, err := a.getUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			a.reportStatus(StatusError, scrubSecretValues(err.Error(), a.creds))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		a.reportStatus(StatusConnected, "")
		backoff = time.Second
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			if ev, ok := a.updateToEvent(upd); ok {
				onEvent(ctx, ev)
			}
		}
	}
}

func (a *telegramAdapter) getUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	target := a.apiURL("getUpdates")
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	payload, _ := json.Marshal(map[string]any{
		"offset":          offset,
		"timeout":         25,
		"allowed_updates": []string{"message", "callback_query"},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.pollCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("getUpdates failed: %s", scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		OK          bool       `json:"ok"`
		Description string     `json:"description"`
		Result      []tgUpdate `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if !out.OK {
		return nil, errors.New(scrubSecretValues(out.Description, a.creds))
	}
	return out.Result, nil
}

func (a *telegramAdapter) HandleWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request, onEvent func(context.Context, IncomingEvent)) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sec := strings.TrimSpace(a.creds.WebhookSecret)
	if sec == "" {
		http.Error(w, "webhook secret not configured", http.StatusUnauthorized)
		return
	}
	got := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
	if subtle.ConstantTimeCompare([]byte(got), []byte(sec)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var upd tgUpdate
	if err := json.Unmarshal(body, &upd); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if upd.UpdateID <= 0 {
		http.Error(w, "invalid update_id", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
	if !a.replay.Claim(PlatformTelegram, a.botID, strconv.FormatInt(upd.UpdateID, 10)) {
		return
	}
	if ev, ok := a.updateToEvent(upd); ok {
		go func() {
			dCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			onEvent(dCtx, ev)
		}()
	}
}

func (a *telegramAdapter) Send(ctx context.Context, chatID, userID string, msg ReplyMessage) error {
	if msg.CallbackID != "" {
		_ = a.answerCallback(ctx, msg.CallbackID)
	}
	dest := strings.TrimSpace(chatID)
	if dest == "" {
		dest = strings.TrimSpace(userID)
	}
	if dest == "" {
		return errors.New("telegram: missing chat_id")
	}

	text := formatReplyText(msg, false)
	replyMarkup := buildInlineKeyboard(msg.Buttons)
	imgURL := strings.TrimSpace(msg.ImageURL)

	if editID, err := strconv.ParseInt(strings.TrimSpace(msg.EditMessageID), 10, 64); err == nil && editID > 0 {
		if imgURL != "" {
			if a.tryEditMedia(ctx, dest, editID, imgURL, truncateCaption(text, 1000), replyMarkup) == nil {
				return nil
			}
		} else {
			payload := map[string]any{
				"chat_id":                  dest,
				"message_id":               editID,
				"text":                     text,
				"disable_web_page_preview": true,
			}
			if replyMarkup != nil {
				payload["reply_markup"] = replyMarkup
			}
			if a.postJSON(ctx, "editMessageText", payload) == nil {
				return nil
			}
		}
	}

	if imgURL != "" && a.trySendPhoto(ctx, dest, imgURL, truncateCaption(text, 1000), replyMarkup) == nil {
		return nil
	}

	payload := map[string]any{
		"chat_id":                  dest,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	return a.postJSON(ctx, "sendMessage", payload)
}

func buildInlineKeyboard(buttons [][]ActionButton) map[string]any {
	if len(buttons) == 0 {
		return nil
	}
	kb := make([][]map[string]string, 0, len(buttons))
	for _, row := range buttons {
		var kRow []map[string]string
		for _, b := range row {
			kRow = append(kRow, map[string]string{
				"text":          b.Label,
				"callback_data": b.Token,
			})
		}
		if len(kRow) > 0 {
			kb = append(kb, kRow)
		}
	}
	if len(kb) == 0 {
		return nil
	}
	return map[string]any{"inline_keyboard": kb}
}

func truncateCaption(text string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(text))
	if len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes-1]) + "…"
}

func (a *telegramAdapter) trySendPhoto(ctx context.Context, dest, imgURL, caption string, replyMarkup map[string]any) error {
	if !isDoubanImageURL(imgURL) {
		payload := map[string]any{
			"chat_id": dest,
			"photo":   imgURL,
			"caption": caption,
		}
		if replyMarkup != nil {
			payload["reply_markup"] = replyMarkup
		}
		if err := a.postJSON(ctx, "sendPhoto", payload); err == nil {
			return nil
		}
	}

	data, filename, err := fetchPosterBytes(ctx, a.guard, a.shortCli, imgURL)
	if err != nil {
		return err
	}
	fields := map[string]string{
		"chat_id": dest,
		"caption": caption,
	}
	if replyMarkup != nil {
		raw, _ := json.Marshal(replyMarkup)
		fields["reply_markup"] = string(raw)
	}
	return a.postMultipart(ctx, "sendPhoto", fields, "photo", filename, data)
}

func (a *telegramAdapter) tryEditMedia(ctx context.Context, dest string, messageID int64, imgURL, caption string, replyMarkup map[string]any) error {
	if !isDoubanImageURL(imgURL) {
		payload := map[string]any{
			"chat_id":    dest,
			"message_id": messageID,
			"media": map[string]any{
				"type":    "photo",
				"media":   imgURL,
				"caption": caption,
			},
		}
		if replyMarkup != nil {
			payload["reply_markup"] = replyMarkup
		}
		if err := a.postJSON(ctx, "editMessageMedia", payload); err == nil {
			return nil
		}
	}

	data, filename, err := fetchPosterBytes(ctx, a.guard, a.shortCli, imgURL)
	if err != nil {
		return err
	}
	mediaJSON, _ := json.Marshal(map[string]any{
		"type":    "photo",
		"media":   "attach://photo",
		"caption": caption,
	})
	fields := map[string]string{
		"chat_id":    dest,
		"message_id": strconv.FormatInt(messageID, 10),
		"media":      string(mediaJSON),
	}
	if replyMarkup != nil {
		raw, _ := json.Marshal(replyMarkup)
		fields["reply_markup"] = string(raw)
	}
	return a.postMultipart(ctx, "editMessageMedia", fields, "photo", filename, data)
}

func (a *telegramAdapter) postMultipart(ctx context.Context, method string, fields map[string]string, fileField, filename string, fileData []byte) error {
	target := a.apiURL(method)
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return err
		}
	}
	part, err := mw.CreateFormFile(fileField, filename)
	if err != nil {
		return err
	}
	if _, err := part.Write(fileData); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := a.shortCli.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s failed: %s", method, scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram %s HTTP %d: %s", method, resp.StatusCode, scrubSecretValues(string(respBody), a.creds))
	}
	return nil
}

func (a *telegramAdapter) answerCallback(ctx context.Context, callbackID string) error {
	return a.postJSON(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID,
	})
}

func (a *telegramAdapter) postJSON(ctx context.Context, method string, body any) error {
	target := a.apiURL(method)
	if err := a.guard.ValidateHTTPURL(target); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), a.creds))
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.shortCli.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s failed: %s", method, scrubSecretValues(err.Error(), a.creds))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram %s HTTP %d: %s", method, resp.StatusCode, scrubSecretValues(string(respBody), a.creds))
	}
	return nil
}

func formatReplyText(msg ReplyMessage, markdown bool) string {
	var parts []string
	title := strings.TrimSpace(msg.Title)
	body := strings.TrimSpace(msg.Body)
	hint := strings.TrimSpace(msg.NumberedHint)
	if title != "" {
		if markdown {
			parts = append(parts, "**"+title+"**")
		} else {
			parts = append(parts, title)
		}
	}
	if body != "" {
		parts = append(parts, body)
	}
	if hint != "" {
		parts = append(parts, hint)
	}
	return strings.Join(parts, "\n\n")
}
