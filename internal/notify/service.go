package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
)

const defaultHTTPTimeout = 10 * time.Second

// Service manages encrypted, SSRF-guarded notification channels and dispatches kernel events.
type Service struct {
	db      *sql.DB
	cfgMgr  *config.Manager
	guard   *delivery.Guard
	httpCli *http.Client
	bus     *kernel.EventBus

	keyMu     sync.RWMutex
	masterKey []byte

	clockMu sync.RWMutex
	nowFn   func() time.Time
}

// NewService constructs a notification service reusing the canonical delivery.Guard.
func NewService(db *sql.DB, cfgMgr *config.Manager, guard *delivery.Guard, bus *kernel.EventBus) *Service {
	if guard == nil {
		guard = delivery.NewGuard(delivery.GuardOptions{
			AllowedLANHosts: func() []string {
				if cfgMgr == nil {
					return nil
				}
				return cfgMgr.Get().AllowedLANHosts
			},
			ProxyURL: func() string {
				if cfgMgr == nil {
					return ""
				}
				return cfgMgr.Get().ScrapeProxyURL
			},
		})
	}
	return &Service{
		db:      db,
		cfgMgr:  cfgMgr,
		guard:   guard,
		httpCli: guard.HTTPClient(defaultHTTPTimeout),
		bus:     bus,
		nowFn:   func() time.Time { return time.Now().UTC() },
	}
}

// SetMasterKey overrides the 32-byte AES-256-GCM encryption key (useful in standalone tests when cfgMgr is nil).
func (s *Service) SetMasterKey(key []byte) {
	s.keyMu.Lock()
	s.masterKey = append([]byte(nil), key...)
	s.keyMu.Unlock()
}

// WithClock overrides the UTC clock for deterministic tests.
func (s *Service) WithClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.clockMu.Lock()
	s.nowFn = fn
	s.clockMu.Unlock()
}

func (s *Service) now() time.Time {
	s.clockMu.RLock()
	fn := s.nowFn
	s.clockMu.RUnlock()
	return fn().UTC()
}

func (s *Service) encryptionKey() ([]byte, error) {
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
	return nil, errors.New("notify: 32-byte master encryption key unavailable")
}

func (s *Service) encryptValue(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	key, err := s.encryptionKey()
	if err != nil {
		return "", err
	}
	return crypto.EncryptAESGCM(key, []byte(plaintext))
}

func (s *Service) decryptValue(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	key, err := s.encryptionKey()
	if err != nil {
		return "", err
	}
	raw, err := crypto.DecryptAESGCM(key, ciphertext)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

type channelRecord struct {
	id          string
	name        string
	kind        string
	endpointEnc string
	secretEnc   string
	events      []string
	enabled     bool
	lastSentAt  string
	lastError   string
	createdAt   string
	updatedAt   string
}

// CreateChannel validates SSRF rules, encrypts endpoint & secret at rest, and persists a channel.
func (s *Service) CreateChannel(ctx context.Context, in CreateChannelInput) (*Channel, error) {
	name := strings.TrimSpace(in.Name)
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	endpoint := strings.TrimSpace(in.Endpoint)
	secret := strings.TrimSpace(in.Secret)

	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	if !ValidKind(kind) {
		return nil, fmt.Errorf("%w: unsupported kind %q", ErrInvalidInput, in.Kind)
	}
	if endpoint == "" {
		return nil, fmt.Errorf("%w: endpoint is required", ErrInvalidInput)
	}
	if err := s.guard.ValidateHTTPURL(endpoint); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecrets(err.Error(), endpoint, secret))
	}

	events, err := normalizeEvents(in.Events)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
	}
	if len(events) == 0 {
		events = AllEvents()
	}

	endpointEnc, err := s.encryptValue(endpoint)
	if err != nil {
		return nil, err
	}
	secretEnc, err := s.encryptValue(secret)
	if err != nil {
		return nil, err
	}

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	eventsJSON, _ := json.Marshal(events)
	now := s.now().Format(time.RFC3339Nano)
	id := "ntf_" + crypto.RandomGUID()[:16]

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO notification_channels(id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, NULL, '', ?, ?)
	`, id, name, kind, endpointEnc, secretEnc, string(eventsJSON), boolToInt(enabled), now, now)
	if err != nil {
		return nil, err
	}

	return &Channel{
		ID:             id,
		Name:           name,
		Kind:           kind,
		EndpointMasked: MaskEndpoint(endpoint),
		HasSecret:      secret != "",
		Events:         events,
		Enabled:        enabled,
		CreatedAt:      now,
		UpdatedAt:      now,
	}, nil
}

// UpdateChannel updates channel metadata, event filters, and optionally rotates encrypted endpoint/secret.
func (s *Service) UpdateChannel(ctx context.Context, id string, in UpdateChannelInput) (*Channel, error) {
	rec, err := s.loadRecord(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = rec.name
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = rec.kind
	}
	if !ValidKind(kind) {
		return nil, fmt.Errorf("%w: unsupported kind %q", ErrInvalidInput, in.Kind)
	}

	endpointEnc := rec.endpointEnc
	plainEndpoint := ""
	if trimmedEp := strings.TrimSpace(in.Endpoint); trimmedEp != "" {
		if err := s.guard.ValidateHTTPURL(trimmedEp); err != nil {
			secVal := ""
			if in.Secret != nil {
				secVal = *in.Secret
			}
			return nil, fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecrets(err.Error(), trimmedEp, secVal))
		}
		enc, err := s.encryptValue(trimmedEp)
		if err != nil {
			return nil, err
		}
		endpointEnc = enc
		plainEndpoint = trimmedEp
	} else {
		plainEndpoint, _ = s.decryptValue(rec.endpointEnc)
	}

	secretEnc := rec.secretEnc
	if in.Secret != nil {
		sec := strings.TrimSpace(*in.Secret)
		if sec == "" {
			secretEnc = ""
		} else {
			enc, err := s.encryptValue(sec)
			if err != nil {
				return nil, err
			}
			secretEnc = enc
		}
	}

	events := rec.events
	if in.Events != nil {
		norm, err := normalizeEvents(in.Events)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
		}
		events = norm
	}
	enabled := rec.enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	eventsJSON, _ := json.Marshal(events)
	now := s.now().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE notification_channels
		SET name = ?, kind = ?, endpoint_enc = ?, secret_enc = ?, events_json = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, name, kind, endpointEnc, secretEnc, string(eventsJSON), boolToInt(enabled), now, rec.id)
	if err != nil {
		return nil, err
	}

	return &Channel{
		ID:             rec.id,
		Name:           name,
		Kind:           kind,
		EndpointMasked: MaskEndpoint(plainEndpoint),
		HasSecret:      secretEnc != "",
		Events:         events,
		Enabled:        enabled,
		LastSentAt:     rec.lastSentAt,
		LastError:      rec.lastError,
		CreatedAt:      rec.createdAt,
		UpdatedAt:      now,
	}, nil
}

// DeleteChannel removes a notification channel by ID.
func (s *Service) DeleteChannel(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListChannels returns all configured channels with masked endpoints and zero plaintext secrets.
func (s *Service) ListChannels(ctx context.Context) ([]Channel, error) {
	recs, err := s.listRecords(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]Channel, 0, len(recs))
	for _, r := range recs {
		ep, _ := s.decryptValue(r.endpointEnc)
		out = append(out, Channel{
			ID:             r.id,
			Name:           r.name,
			Kind:           r.kind,
			EndpointMasked: MaskEndpoint(ep),
			HasSecret:      r.secretEnc != "",
			Events:         r.events,
			Enabled:        r.enabled,
			LastSentAt:     r.lastSentAt,
			LastError:      r.lastError,
			CreatedAt:      r.createdAt,
			UpdatedAt:      r.updatedAt,
		})
	}
	return out, nil
}

// TestChannel sends a synthetic test notification to a single channel and persists delivery status.
func (s *Service) TestChannel(ctx context.Context, id string) error {
	rec, err := s.loadRecord(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	return s.deliverToRecord(ctx, rec, "system.test", "YiJie 通知测试", "这是一条来自 YiJie（亦界）的渠道连通性测试消息。", map[string]any{
		"channel_id": rec.id,
		"kind":       rec.kind,
		"test":       true,
	})
}

// DispatchEvent sends a notification to all enabled channels subscribed to eventName.
func (s *Service) DispatchEvent(ctx context.Context, eventName, title, body string, metadata map[string]any) DispatchResult {
	var res DispatchResult
	recs, err := s.listRecords(ctx, true)
	if err != nil {
		return res
	}
	for _, rec := range recs {
		if len(rec.events) > 0 && !slices.Contains(rec.events, eventName) {
			continue
		}
		res.Attempted++
		if err := s.deliverToRecord(ctx, rec, eventName, title, body, metadata); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %s", rec.name, err.Error()))
		} else {
			res.Succeeded++
		}
	}
	return res
}

func (s *Service) deliverToRecord(ctx context.Context, rec channelRecord, eventName, title, body string, metadata map[string]any) error {
	endpoint, err := s.decryptValue(rec.endpointEnc)
	if err != nil {
		errMsg := "decrypt endpoint failed"
		s.recordChannelOutcome(ctx, rec.id, false, errMsg)
		return errors.New(errMsg)
	}
	secret, err := s.decryptValue(rec.secretEnc)
	if err != nil {
		errMsg := "decrypt secret failed"
		s.recordChannelOutcome(ctx, rec.id, false, errMsg)
		return errors.New(errMsg)
	}

	sendErr := s.sendChannelRequest(ctx, rec.kind, endpoint, secret, eventName, title, body, metadata)
	if sendErr != nil {
		safeErr := scrubSecrets(sendErr.Error(), endpoint, secret)
		s.recordChannelOutcome(ctx, rec.id, false, safeErr)
		return errors.New(safeErr)
	}
	s.recordChannelOutcome(ctx, rec.id, true, "")
	return nil
}

func (s *Service) recordChannelOutcome(ctx context.Context, id string, ok bool, lastErr string) {
	if s.db == nil {
		return
	}
	writeCtx := ctx
	if writeCtx == nil || writeCtx.Err() != nil {
		writeCtx = context.Background()
	}
	now := s.now().Format(time.RFC3339Nano)
	if ok {
		_, _ = s.db.ExecContext(writeCtx,
			`UPDATE notification_channels SET last_sent_at = ?, last_error = '', updated_at = ? WHERE id = ?`,
			now, now, id,
		)
		return
	}
	_, _ = s.db.ExecContext(writeCtx,
		`UPDATE notification_channels SET last_error = ?, updated_at = ? WHERE id = ?`,
		lastErr, now, id,
	)
}

// StartEventListener subscribes to kernel EventBus TopicIntentChanged and TopicSourceMounted
// and dispatches matching notifications asynchronously without blocking EventBus publishers.
func (s *Service) StartEventListener(ctx context.Context) func() {
	if s.bus == nil {
		return func() {}
	}
	listenCtx, cancel := context.WithCancel(ctx)
	intentCh, unsubIntent := s.bus.Subscribe(kernel.TopicIntentChanged, 64)
	sourceCh, unsubSource := s.bus.Subscribe(kernel.TopicSourceMounted, 64)

	var wg sync.WaitGroup
	// Bounded concurrency semaphore so bursts never spawn unbounded outbound goroutines.
	sem := make(chan struct{}, 4)

	dispatchAsync := func(eventName, title, body string, meta map[string]any) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-listenCtx.Done():
				return
			}
			dCtx, dCancel := context.WithTimeout(listenCtx, 15*time.Second)
			defer dCancel()
			s.DispatchEvent(dCtx, eventName, title, body, meta)
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-listenCtx.Done():
				return
			case evt, ok := <-intentCh:
				if !ok {
					return
				}
				ic, ok := evt.Payload.(kernel.IntentChangedEvent)
				if !ok {
					continue
				}
				var eventName, title, body string
				workTitle := s.lookupWorkTitle(listenCtx, ic.WorkID)
				if workTitle == "" {
					workTitle = ic.WorkID
				}
				switch ic.State {
				case kernel.IntentStateFulfilled:
					eventName = EventIntentFulfilled
					title = "入库已完成：" + workTitle
					body = fmt.Sprintf("作品《%s》已入库并可直接播放。", workTitle)
				case kernel.IntentStateAwaitingConfirm:
					eventName = EventIntentAwaitingConfirm
					title = "待人工确认选源：" + workTitle
					body = fmt.Sprintf("作品《%s》已找到候选资源，请前往运维台确认入库。", workTitle)
				case kernel.IntentStateFailed:
					eventName = EventIntentFailed
					title = "入库任务失败：" + workTitle
					reason := strings.TrimSpace(ic.Reason)
					if reason == "" {
						reason = "请前往运维台查看详情"
					}
					body = fmt.Sprintf("作品《%s》入库失败：%s", workTitle, reason)
				default:
					continue
				}
				dispatchAsync(eventName, title, body, map[string]any{
					"intent_id": ic.IntentID,
					"work_id":   ic.WorkID,
					"user_id":   ic.UserID,
					"state":     string(ic.State),
					"reason":    ic.Reason,
				})

			case evt, ok := <-sourceCh:
				if !ok {
					return
				}
				sm, ok := evt.Payload.(kernel.SourceMountedEvent)
				if !ok {
					continue
				}
				workTitle := s.lookupWorkTitle(listenCtx, sm.WorkID)
				if workTitle == "" {
					workTitle = sm.WorkID
				}
				title := "新片源已挂载：" + workTitle
				body := fmt.Sprintf("已为《%s》挂载 %s 片源（提供方：%s）。", workTitle, string(sm.SourceKind), sm.ProviderID)
				dispatchAsync(EventSourceMounted, title, body, map[string]any{
					"source_id":   sm.SourceID,
					"work_id":     sm.WorkID,
					"provider_id": sm.ProviderID,
					"source_kind": string(sm.SourceKind),
					"item_id":     sm.ItemID,
				})
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			unsubIntent()
			unsubSource()
			wg.Wait()
		})
	}
}

func (s *Service) lookupWorkTitle(ctx context.Context, workID string) string {
	if s.db == nil || strings.TrimSpace(workID) == "" {
		return ""
	}
	var title string
	_ = s.db.QueryRowContext(ctx, `SELECT title FROM media_works WHERE id = ?`, workID).Scan(&title)
	return strings.TrimSpace(title)
}

func (s *Service) loadRecord(ctx context.Context, id string) (channelRecord, error) {
	var r channelRecord
	var eventsRaw string
	var en int
	var lastSent sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at
		FROM notification_channels WHERE id = ?
	`, id).Scan(&r.id, &r.name, &r.kind, &r.endpointEnc, &r.secretEnc, &eventsRaw, &en, &lastSent, &r.lastError, &r.createdAt, &r.updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return channelRecord{}, ErrNotFound
		}
		return channelRecord{}, err
	}
	r.enabled = en != 0
	r.lastSentAt = lastSent.String
	_ = json.Unmarshal([]byte(eventsRaw), &r.events)
	if r.events == nil {
		r.events = []string{}
	}
	return r, nil
}

func (s *Service) listRecords(ctx context.Context, onlyEnabled bool) ([]channelRecord, error) {
	query := `SELECT id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_sent_at, last_error, created_at, updated_at FROM notification_channels`
	if onlyEnabled {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY created_at ASC`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]channelRecord, 0)
	for rows.Next() {
		var r channelRecord
		var eventsRaw string
		var en int
		var lastSent sql.NullString
		if err := rows.Scan(&r.id, &r.name, &r.kind, &r.endpointEnc, &r.secretEnc, &eventsRaw, &en, &lastSent, &r.lastError, &r.createdAt, &r.updatedAt); err != nil {
			return nil, err
		}
		r.enabled = en != 0
		r.lastSentAt = lastSent.String
		_ = json.Unmarshal([]byte(eventsRaw), &r.events)
		if r.events == nil {
			r.events = []string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
