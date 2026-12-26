package bot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
)

var (
	ErrNotFound     = errors.New("bot: not found")
	ErrInvalidInput = errors.New("bot: invalid input")
	ErrSSRFBlocked  = errors.New("bot: endpoint blocked by SSRF guard")
)

func errInvalid(msg string) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, msg)
}

const (
	bindCodeTTL       = 5 * time.Minute
	actionTokenTTL    = 24 * time.Hour
	sessionPromptTTL  = 15 * time.Minute
	pushSuppressTTL   = 5 * time.Second
	maxActionEntries  = 4096
	maxSearchSessions = 512
)

type bindCodeEntry struct {
	userID    string
	expiresAt time.Time
}

type sessionPrompt struct {
	tokens    []string
	intentIDs []string
	expiresAt time.Time
}

// Store persists encrypted IM bot configs, user bindings, short-lived bind codes, and interactive action tokens.
type Store struct {
	db     *sql.DB
	cfgMgr *config.Manager

	keyMu     sync.RWMutex
	masterKey []byte

	clockMu sync.RWMutex
	nowFn   func() time.Time

	bindMu    sync.Mutex
	bindCodes map[string]bindCodeEntry

	actionMu sync.Mutex
	actions  map[string]ActionPayload

	promptMu sync.Mutex
	prompts  map[string]sessionPrompt

	suppressMu   sync.Mutex
	pushSuppress map[string]time.Time

	searchMu       sync.Mutex
	searchSessions map[string]SearchSession
}

// NewStore creates a bot Store backed by SQLite + master-key AES-256-GCM encryption.
func NewStore(db *sql.DB, cfgMgr *config.Manager) *Store {
	return &Store{
		db:             db,
		cfgMgr:         cfgMgr,
		nowFn:          func() time.Time { return time.Now().UTC() },
		bindCodes:      make(map[string]bindCodeEntry),
		actions:        make(map[string]ActionPayload),
		prompts:        make(map[string]sessionPrompt),
		pushSuppress:   make(map[string]time.Time),
		searchSessions: make(map[string]SearchSession),
	}
}

func (s *Store) SetMasterKey(key []byte) {
	s.keyMu.Lock()
	s.masterKey = append([]byte(nil), key...)
	s.keyMu.Unlock()
}

func (s *Store) WithClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.clockMu.Lock()
	s.nowFn = fn
	s.clockMu.Unlock()
}

func (s *Store) now() time.Time {
	s.clockMu.RLock()
	fn := s.nowFn
	s.clockMu.RUnlock()
	return fn().UTC()
}

func (s *Store) encryptionKey() ([]byte, error) {
	s.keyMu.RLock()
	k := s.masterKey
	s.keyMu.RUnlock()
	if len(k) == 32 {
		return k, nil
	}
	if s.cfgMgr != nil {
		mk := s.cfgMgr.MasterKey()
		if len(mk) == 32 {
			return mk, nil
		}
	}
	return nil, errors.New("bot: 32-byte master encryption key unavailable")
}

func (s *Store) encryptCredentials(c BotCredentials) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	key, err := s.encryptionKey()
	if err != nil {
		return "", err
	}
	return crypto.EncryptAESGCM(key, raw)
}

func (s *Store) decryptCredentials(enc string) (BotCredentials, error) {
	if strings.TrimSpace(enc) == "" {
		return BotCredentials{}, nil
	}
	key, err := s.encryptionKey()
	if err != nil {
		return BotCredentials{}, err
	}
	plain, err := crypto.DecryptAESGCM(key, enc)
	if err != nil {
		return BotCredentials{}, err
	}
	var c BotCredentials
	if err := json.Unmarshal(plain, &c); err != nil {
		return BotCredentials{}, err
	}
	return c, nil
}

// CreateBot validates, encrypts credentials, and inserts a new IM bot record.
func (s *Store) CreateBot(ctx context.Context, in CreateBotInput) (*BotView, error) {
	if s.db == nil {
		return nil, errors.New("bot: database unavailable")
	}
	name := strings.TrimSpace(in.Name)
	platform := strings.ToLower(strings.TrimSpace(in.Platform))
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" {
		transport = DefaultTransport(platform)
	}
	if name == "" {
		return nil, errInvalid("机器人名称不能为空")
	}
	if !ValidPlatform(platform) {
		return nil, errInvalid("不支持的机器人平台: " + in.Platform)
	}
	if !ValidTransportForPlatform(platform, transport) {
		return nil, errInvalid("平台 " + platform + " 不支持传输方式 " + transport)
	}
	settings, err := normalizeSettings(in.Settings)
	if err != nil {
		return nil, err
	}
	if err := validateCredentials(platform, transport, in.Credentials, settings.InteractiveEnabled()); err != nil {
		return nil, err
	}

	enc, err := s.encryptCredentials(in.Credentials)
	if err != nil {
		return nil, err
	}
	settingsRaw, _ := json.Marshal(settings)
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	status := StatusStopped
	if enabled && transport == TransportWebhook {
		status = StatusConnected
	}

	now := s.now().Format(time.RFC3339Nano)
	id := "bot_" + crypto.RandomGUID()[:16]
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO im_bots(id, name, platform, transport, credentials_enc, settings_json, enabled, status, last_error, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)
	`, id, name, platform, transport, enc, string(settingsRaw), boolToInt(enabled), status, now, now)
	if err != nil {
		return nil, err
	}
	return s.GetBotView(ctx, id)
}

// UpdateBot updates bot fields while preserving existing encrypted credentials when omitted.
func (s *Store) UpdateBot(ctx context.Context, id string, in UpdateBotInput) (*BotView, error) {
	rec, err := s.getBotRecord(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = rec.Name
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" {
		transport = rec.Transport
	}
	if !ValidTransportForPlatform(rec.Platform, transport) {
		return nil, errInvalid("平台 " + rec.Platform + " 不支持传输方式 " + transport)
	}

	settings := rec.Settings
	if in.Settings != nil {
		var sErr error
		settings, sErr = normalizeSettings(*in.Settings)
		if sErr != nil {
			return nil, sErr
		}
	}
	curCreds, err := s.decryptCredentials(rec.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	mergedCreds := mergeCredentials(curCreds, in.Credentials)
	if err := validateCredentials(rec.Platform, transport, mergedCreds, settings.InteractiveEnabled()); err != nil {
		return nil, err
	}
	enc, err := s.encryptCredentials(mergedCreds)
	if err != nil {
		return nil, err
	}

	settingsRaw, _ := json.Marshal(settings)
	enabled := rec.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	now := s.now().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE im_bots
		SET name = ?, transport = ?, credentials_enc = ?, settings_json = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, name, transport, enc, string(settingsRaw), boolToInt(enabled), now, rec.ID)
	if err != nil {
		return nil, err
	}
	return s.GetBotView(ctx, rec.ID)
}

func (s *Store) DeleteBot(ctx context.Context, id string) error {
	if s.db == nil {
		return errors.New("bot: database unavailable")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM im_bots WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateBotStatus(ctx context.Context, id, status, lastError string) {
	if s.db == nil || strings.TrimSpace(id) == "" {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE im_bots SET status = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		status, lastError, s.now().Format(time.RFC3339Nano), id)
}

func (s *Store) GetBotView(ctx context.Context, id string) (*BotView, error) {
	rec, err := s.getBotRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.recordToView(ctx, *rec), nil
}

func (s *Store) ListBots(ctx context.Context) ([]BotView, error) {
	recs, err := s.listBotRecords(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]BotView, 0, len(recs))
	for _, r := range recs {
		out = append(out, *s.recordToView(ctx, r))
	}
	return out, nil
}

func (s *Store) listEnabledBotRecords(ctx context.Context) ([]botRecord, error) {
	return s.listBotRecords(ctx, true)
}

func (s *Store) getBotRecord(ctx context.Context, id string) (*botRecord, error) {
	if s.db == nil {
		return nil, errors.New("bot: database unavailable")
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, platform, transport, credentials_enc, settings_json, enabled, status, last_error, created_at, updated_at
		FROM im_bots WHERE id = ?
	`, strings.TrimSpace(id))
	r, err := scanBotRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &r, nil
}

func (s *Store) listBotRecords(ctx context.Context, onlyEnabled bool) ([]botRecord, error) {
	if s.db == nil {
		return nil, nil
	}
	q := `
		SELECT id, name, platform, transport, credentials_enc, settings_json, enabled, status, last_error, created_at, updated_at
		FROM im_bots
	`
	if onlyEnabled {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []botRecord
	for rows.Next() {
		r, err := scanBotRow(rows)
		if err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBotRow(sc rowScanner) (botRecord, error) {
	var r botRecord
	var settingsJSON string
	var en int
	err := sc.Scan(&r.ID, &r.Name, &r.Platform, &r.Transport, &r.CredentialsEnc, &settingsJSON, &en, &r.Status, &r.LastError, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return r, err
	}
	r.Enabled = en != 0
	var st BotSettings
	if json.Unmarshal([]byte(settingsJSON), &st) == nil {
		if norm, nErr := normalizeSettings(st); nErr == nil {
			r.Settings = norm
		} else {
			r.Settings = st
		}
	} else {
		r.Settings, _ = normalizeSettings(BotSettings{})
	}
	return r, nil
}

func (s *Store) recordToView(ctx context.Context, r botRecord) *BotView {
	creds, _ := s.decryptCredentials(r.CredentialsEnc)
	hasCreds, summary := summarizeCredentials(r.Platform, creds)
	var bindCnt int
	if s.db != nil {
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM im_user_bindings WHERE bot_id = ?`, r.ID).Scan(&bindCnt)
	}
	v := &BotView{
		ID:                r.ID,
		Name:              r.Name,
		Platform:          r.Platform,
		Transport:         r.Transport,
		Settings:          r.Settings,
		Enabled:           r.Enabled,
		Status:            r.Status,
		LastError:         r.LastError,
		HasCredentials:    hasCreds,
		CredentialSummary: summary,
		BindingCount:      bindCnt,
		CreatedAt:         r.CreatedAt,
		UpdatedAt:         r.UpdatedAt,
	}
	if r.Transport == TransportWebhook && r.Settings.InteractiveEnabled() {
		v.WebhookPath = "/api/v1/im/webhook/" + r.ID
	}
	return v
}

// CreateBindCode issues a single-use 6-digit bind code valid for 5 minutes.
func (s *Store) CreateBindCode(userID string) (BindCodeView, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return BindCodeView{}, errInvalid("user_id 不能为空")
	}
	now := s.now()

	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	for k, v := range s.bindCodes {
		if now.After(v.expiresAt) || v.userID == userID {
			delete(s.bindCodes, k)
		}
	}

	var code string
	for i := 0; i < 8; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(1000000))
		if err != nil {
			return BindCodeView{}, err
		}
		cand := fmt.Sprintf("%06d", n.Int64())
		if _, exists := s.bindCodes[cand]; !exists {
			code = cand
			break
		}
	}
	if code == "" {
		return BindCodeView{}, errors.New("bot: failed to allocate bind code")
	}

	exp := now.Add(bindCodeTTL)
	s.bindCodes[code] = bindCodeEntry{userID: userID, expiresAt: exp}
	return BindCodeView{
		Code:         code,
		ExpiresAt:    exp.Format(time.RFC3339),
		ExpiresInSec: int(bindCodeTTL.Seconds()),
	}, nil
}

// ConsumeBindCode atomically validates and invalidates a 6-digit bind code.
func (s *Store) ConsumeBindCode(code string) (string, bool) {
	code = strings.TrimSpace(code)
	if code == "" {
		return "", false
	}
	now := s.now()
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	entry, ok := s.bindCodes[code]
	if !ok {
		return "", false
	}
	delete(s.bindCodes, code)
	if now.After(entry.expiresAt) {
		return "", false
	}
	return entry.userID, true
}

func (s *Store) UpsertBinding(ctx context.Context, botID, platform, extUserID, extChatID, extName, yijieUserID string) (*BindingView, error) {
	if s.db == nil {
		return nil, errors.New("bot: database unavailable")
	}
	now := s.now().Format(time.RFC3339Nano)
	id := "imb_" + crypto.RandomGUID()[:16]
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO im_user_bindings(id, bot_id, platform, external_user_id, external_chat_id, external_name, yijie_user_id, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bot_id, external_user_id) DO UPDATE SET
			external_chat_id = excluded.external_chat_id,
			external_name = CASE WHEN excluded.external_name <> '' THEN excluded.external_name ELSE im_user_bindings.external_name END,
			yijie_user_id = excluded.yijie_user_id
	`, id, botID, platform, extUserID, extChatID, extName, yijieUserID, now)
	if err != nil {
		return nil, err
	}
	return s.FindBinding(ctx, botID, extUserID)
}

func (s *Store) FindBinding(ctx context.Context, botID, extUserID string) (*BindingView, error) {
	if s.db == nil {
		return nil, ErrNotFound
	}
	var b BindingView
	err := s.db.QueryRowContext(ctx, `
		SELECT b.id, b.bot_id, COALESCE(m.name, ''), b.platform, b.external_user_id, b.external_chat_id, b.external_name, b.yijie_user_id, COALESCE(u.username, ''), b.created_at
		FROM im_user_bindings b
		LEFT JOIN im_bots m ON m.id = b.bot_id
		LEFT JOIN users u ON u.id = b.yijie_user_id
		WHERE b.bot_id = ? AND b.external_user_id = ?
	`, botID, extUserID).Scan(&b.ID, &b.BotID, &b.BotName, &b.Platform, &b.ExternalUserID, &b.ExternalChatID, &b.ExternalName, &b.YijieUserID, &b.YijieUsername, &b.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

func (s *Store) ListBindingsByUser(ctx context.Context, yijieUserID string) ([]BindingView, error) {
	return s.queryBindings(ctx, `WHERE b.yijie_user_id = ?`, yijieUserID)
}

func (s *Store) ListBindingsByBot(ctx context.Context, botID string) ([]BindingView, error) {
	return s.queryBindings(ctx, `WHERE b.bot_id = ?`, botID)
}

func (s *Store) ListAllBindings(ctx context.Context) ([]BindingView, error) {
	return s.queryBindings(ctx, ``)
}

func (s *Store) queryBindings(ctx context.Context, where string, args ...any) ([]BindingView, error) {
	if s.db == nil {
		return nil, nil
	}
	q := `
		SELECT b.id, b.bot_id, COALESCE(m.name, ''), b.platform, b.external_user_id, b.external_chat_id, b.external_name, b.yijie_user_id, COALESCE(u.username, ''), b.created_at
		FROM im_user_bindings b
		LEFT JOIN im_bots m ON m.id = b.bot_id
		LEFT JOIN users u ON u.id = b.yijie_user_id
	` + where + ` ORDER BY b.created_at DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BindingView, 0)
	for rows.Next() {
		var b BindingView
		if err := rows.Scan(&b.ID, &b.BotID, &b.BotName, &b.Platform, &b.ExternalUserID, &b.ExternalChatID, &b.ExternalName, &b.YijieUserID, &b.YijieUsername, &b.CreatedAt); err == nil {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

func (s *Store) DeleteBinding(ctx context.Context, id string) error {
	if s.db == nil {
		return ErrNotFound
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM im_user_bindings WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteUserBinding(ctx context.Context, yijieUserID, id string) error {
	if s.db == nil {
		return ErrNotFound
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM im_user_bindings WHERE id = ? AND yijie_user_id = ?`, strings.TrimSpace(id), strings.TrimSpace(yijieUserID))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PutAction stores an interactive payload under a compact callback token (safe for Telegram 64-byte callback_data).
func (s *Store) PutAction(p ActionPayload) string {
	now := s.now()
	p.CreatedAt = now

	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	tok := "a:" + hex.EncodeToString(rnd[:])

	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	if len(s.actions) >= maxActionEntries {
		for k, v := range s.actions {
			if now.Sub(v.CreatedAt) > actionTokenTTL {
				delete(s.actions, k)
			}
		}
		if len(s.actions) >= maxActionEntries {
			for k := range s.actions {
				delete(s.actions, k)
				if len(s.actions) < maxActionEntries/2 {
					break
				}
			}
		}
	}
	s.actions[tok] = p
	return tok
}

func (s *Store) PutSearchSession(sess SearchSession) string {
	now := s.now()
	sess.CreatedAt = now

	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	id := "s:" + hex.EncodeToString(rnd[:])

	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	if len(s.searchSessions) >= maxSearchSessions {
		for k, v := range s.searchSessions {
			if now.Sub(v.CreatedAt) > actionTokenTTL {
				delete(s.searchSessions, k)
			}
		}
		if len(s.searchSessions) >= maxSearchSessions {
			for k := range s.searchSessions {
				delete(s.searchSessions, k)
				if len(s.searchSessions) < maxSearchSessions/2 {
					break
				}
			}
		}
	}
	s.searchSessions[id] = sess
	return id
}

func (s *Store) GetSearchSession(id string) (SearchSession, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return SearchSession{}, false
	}
	now := s.now()
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	sess, ok := s.searchSessions[id]
	if !ok {
		return SearchSession{}, false
	}
	if now.Sub(sess.CreatedAt) > actionTokenTTL {
		delete(s.searchSessions, id)
		return SearchSession{}, false
	}
	return sess, true
}

func (s *Store) GetAction(tok string) (ActionPayload, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ActionPayload{}, false
	}
	now := s.now()
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	p, ok := s.actions[tok]
	if !ok {
		return ActionPayload{}, false
	}
	if now.Sub(p.CreatedAt) > actionTokenTTL {
		delete(s.actions, tok)
		return ActionPayload{}, false
	}
	return p, true
}

// ConsumeAction atomically retrieves and deletes an interactive action token so a
// write-type callback cannot be replayed by re-posting the same action (R-G03).
func (s *Store) ConsumeAction(tok string) (ActionPayload, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ActionPayload{}, false
	}
	now := s.now()
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	p, ok := s.actions[tok]
	if !ok {
		return ActionPayload{}, false
	}
	delete(s.actions, tok)
	if now.Sub(p.CreatedAt) > actionTokenTTL {
		return ActionPayload{}, false
	}
	return p, true
}

func actionIsWrite(kind ActionKind) bool {
	switch kind {
	case ActionSubscribe, ActionConfirmCandidate, ActionRetryIntent, ActionDeleteIntent:
		return true
	default:
		return false
	}
}

func promptKey(botID, extUserID string) string {
	return botID + "|" + extUserID
}

// SetPromptActions saves ordered numbered shortcuts (1-based) for plain-text numeric replies.
func (s *Store) SetPromptActions(botID, extUserID string, tokens []string) {
	key := promptKey(botID, extUserID)
	now := s.now()
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	prev := s.prompts[key]
	prev.tokens = append([]string(nil), tokens...)
	prev.expiresAt = now.Add(sessionPromptTTL)
	s.prompts[key] = prev
}

func (s *Store) SetIntentList(botID, extUserID string, intentIDs []string) {
	key := promptKey(botID, extUserID)
	now := s.now()
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	prev := s.prompts[key]
	prev.intentIDs = append([]string(nil), intentIDs...)
	prev.expiresAt = now.Add(sessionPromptTTL)
	s.prompts[key] = prev
}

func (s *Store) ResolvePromptNumber(botID, extUserID string, idx1 int) (string, bool) {
	if idx1 <= 0 {
		return "", false
	}
	now := s.now()
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	p, ok := s.prompts[promptKey(botID, extUserID)]
	if !ok || now.After(p.expiresAt) || idx1 > len(p.tokens) {
		return "", false
	}
	tok := p.tokens[idx1-1]
	return tok, tok != ""
}

func (s *Store) ResolveIntentNumber(botID, extUserID string, idx1 int) (string, bool) {
	if idx1 <= 0 {
		return "", false
	}
	now := s.now()
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	p, ok := s.prompts[promptKey(botID, extUserID)]
	if !ok || now.After(p.expiresAt) || idx1 > len(p.intentIDs) {
		return "", false
	}
	id := p.intentIDs[idx1-1]
	return id, id != ""
}

// SuppressIntentPush briefly suppresses EventBus echo notifications to the same bot
// while it is handling a synchronous subscribe/confirm/retry reply.
func (s *Store) SuppressIntentPush(botID, intentID string) {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(intentID) == "" {
		return
	}
	now := s.now()
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	for k, exp := range s.pushSuppress {
		if now.After(exp) {
			delete(s.pushSuppress, k)
		}
	}
	s.pushSuppress[promptKey(botID, intentID)] = now.Add(pushSuppressTTL)
}

// IsIntentPushSuppressed reports whether EventBus pushback for (botID, intentID) is within the suppression window.
func (s *Store) IsIntentPushSuppressed(botID, intentID string) bool {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(intentID) == "" {
		return false
	}
	now := s.now()
	key := promptKey(botID, intentID)
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	exp, ok := s.pushSuppress[key]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(s.pushSuppress, key)
		return false
	}
	return true
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
