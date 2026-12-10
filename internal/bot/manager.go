package bot

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
)

type runningBot struct {
	rec     botRecord
	adapter Adapter
	cancel  context.CancelFunc
	done    chan struct{}
}

// Manager orchestrates private-chat IM bot lifecycles, webhook routing, and EventBus pushbacks.
type Manager struct {
	store   *Store
	router  *CommandRouter
	deps    Deps
	guard   *delivery.Guard
	baseCtx context.Context

	mu      sync.RWMutex
	running map[string]*runningBot
	wg      sync.WaitGroup
}

// NewManager creates a Manager sharing canonical YiJie kernel services and delivery.Guard.
func NewManager(deps Deps) *Manager {
	guard := deps.Guard
	if guard == nil {
		guard = delivery.NewGuard(delivery.GuardOptions{
			AllowedLANHosts: func() []string {
				if deps.Cfg == nil {
					return nil
				}
				return deps.Cfg.Get().AllowedLANHosts
			},
			ProxyURL: func() string {
				if deps.Cfg == nil {
					return ""
				}
				return deps.Cfg.Get().ScrapeProxyURL
			},
		})
	}
	deps.Guard = guard
	store := NewStore(deps.DB, deps.Cfg)
	router := NewCommandRouter(store, deps)
	return &Manager{
		store:   store,
		router:  router,
		deps:    deps,
		guard:   guard,
		running: make(map[string]*runningBot),
	}
}

func (m *Manager) SetMasterKey(key []byte) {
	m.store.SetMasterKey(key)
}

func (m *Manager) Store() *Store {
	return m.store
}

func (m *Manager) Router() *CommandRouter {
	return m.router
}

func (m *Manager) guardOrConfigChanged(cfgMgr *config.Manager) *delivery.Guard {
	if m.guard != nil {
		return m.guard
	}
	return delivery.NewGuard(delivery.GuardOptions{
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

// StartAll launches all enabled bots persisted in SQLite.
func (m *Manager) StartAll(ctx context.Context) error {
	m.mu.Lock()
	m.baseCtx = ctx
	m.mu.Unlock()

	recs, err := m.store.listEnabledBotRecords(ctx)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		_ = m.startBotRecord(ctx, rec)
	}
	return nil
}

// Shutdown stops all running bot loops gracefully.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	items := make([]*runningBot, 0, len(m.running))
	for id, rb := range m.running {
		items = append(items, rb)
		delete(m.running, id)
	}
	m.mu.Unlock()

	for _, rb := range items {
		rb.cancel()
		<-rb.done
	}
	m.wg.Wait()
}

func (m *Manager) validateCredentialsAPIBase(creds BotCredentials) error {
	apiBase := strings.TrimSpace(creds.APIBase)
	if apiBase == "" {
		return nil
	}
	if err := m.guardOrConfigChanged(m.deps.Cfg).ValidateHTTPURL(apiBase); err != nil {
		return fmt.Errorf("%w: %s", ErrSSRFBlocked, scrubSecretValues(err.Error(), creds))
	}
	return nil
}

func (m *Manager) CreateBot(ctx context.Context, in CreateBotInput) (*BotView, error) {
	if err := m.validateCredentialsAPIBase(in.Credentials); err != nil {
		return nil, err
	}
	view, err := m.store.CreateBot(ctx, in)
	if err != nil {
		return nil, err
	}
	if view.Enabled {
		if rec, gErr := m.store.getBotRecord(ctx, view.ID); gErr == nil {
			_ = m.startBotRecord(m.effectiveParentCtx(ctx), *rec)
		}
	}
	return m.store.GetBotView(ctx, view.ID)
}

func (m *Manager) UpdateBot(ctx context.Context, id string, in UpdateBotInput) (*BotView, error) {
	if err := m.validateCredentialsAPIBase(in.Credentials); err != nil {
		return nil, err
	}
	view, err := m.store.UpdateBot(ctx, id, in)
	if err != nil {
		return nil, err
	}
	m.stopBot(view.ID)
	if view.Enabled {
		if rec, gErr := m.store.getBotRecord(ctx, view.ID); gErr == nil {
			_ = m.startBotRecord(m.effectiveParentCtx(ctx), *rec)
		}
	} else {
		m.store.UpdateBotStatus(ctx, view.ID, StatusStopped, "")
	}
	return m.store.GetBotView(ctx, view.ID)
}

func (m *Manager) DeleteBot(ctx context.Context, id string) error {
	m.stopBot(strings.TrimSpace(id))
	return m.store.DeleteBot(ctx, id)
}

func (m *Manager) ListBots(ctx context.Context) ([]BotView, error) {
	return m.store.ListBots(ctx)
}

func (m *Manager) TestBot(ctx context.Context, id string) error {
	rec, err := m.store.getBotRecord(ctx, id)
	if err != nil {
		return err
	}
	adapter, err := m.buildAdapter(*rec)
	if err != nil {
		m.store.UpdateBotStatus(ctx, rec.ID, StatusError, err.Error())
		return err
	}
	if err := adapter.Test(ctx); err != nil {
		m.store.UpdateBotStatus(ctx, rec.ID, StatusError, err.Error())
		return err
	}
	m.store.UpdateBotStatus(ctx, rec.ID, StatusConnected, "")
	return nil
}

func (m *Manager) CreateBindCode(userID string) (BindCodeView, error) {
	return m.store.CreateBindCode(userID)
}

func (m *Manager) ListAllBindings(ctx context.Context) ([]BindingView, error) {
	return m.store.ListAllBindings(ctx)
}

func (m *Manager) ListBindingsByUser(ctx context.Context, userID string) ([]BindingView, error) {
	return m.store.ListBindingsByUser(ctx, userID)
}

func (m *Manager) DeleteBinding(ctx context.Context, id string) error {
	return m.store.DeleteBinding(ctx, id)
}

func (m *Manager) DeleteUserBinding(ctx context.Context, userID, id string) error {
	return m.store.DeleteUserBinding(ctx, userID, id)
}

// HandleWebhook routes an inbound HTTP webhook callback for botID to its platform adapter.
func (m *Manager) HandleWebhook(w http.ResponseWriter, r *http.Request, botID string) {
	rec, err := m.store.getBotRecord(r.Context(), botID)
	if err != nil {
		http.Error(w, "bot not found", http.StatusNotFound)
		return
	}
	if !rec.Enabled {
		http.Error(w, "bot disabled", http.StatusServiceUnavailable)
		return
	}

	m.mu.RLock()
	rb := m.running[rec.ID]
	m.mu.RUnlock()

	var adapter Adapter
	if rb != nil {
		adapter = rb.adapter
	} else {
		built, bErr := m.buildAdapter(*rec)
		if bErr != nil {
			http.Error(w, "bot misconfigured", http.StatusInternalServerError)
			return
		}
		adapter = built
	}

	adapter.HandleWebhook(r.Context(), w, r, func(evCtx context.Context, ev IncomingEvent) {
		m.processEvent(*rec, adapter, evCtx, ev)
	})
}

func (m *Manager) effectiveParentCtx(fallback context.Context) context.Context {
	m.mu.RLock()
	base := m.baseCtx
	m.mu.RUnlock()
	if base != nil && base.Err() == nil {
		return base
	}
	if fallback != nil && fallback.Err() == nil {
		return fallback
	}
	return context.Background()
}

func (m *Manager) buildAdapter(rec botRecord) (Adapter, error) {
	creds, err := m.store.decryptCredentials(rec.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	guard := m.guardOrConfigChanged(m.deps.Cfg)
	switch rec.Platform {
	case PlatformTelegram:
		return newTelegramAdapter(rec, creds, guard), nil
	case PlatformFeishu:
		return newFeishuAdapter(rec, creds, guard), nil
	case PlatformDingTalk:
		return newDingTalkAdapter(rec, creds, guard), nil
	case PlatformWeCom:
		return newWeComAdapter(rec, creds, guard), nil
	default:
		return nil, fmt.Errorf("unsupported platform %q", rec.Platform)
	}
}

func (m *Manager) stopBot(id string) {
	m.mu.Lock()
	rb, ok := m.running[id]
	if ok {
		delete(m.running, id)
	}
	m.mu.Unlock()
	if ok && rb != nil {
		rb.cancel()
		<-rb.done
	}
}

func (m *Manager) startBotRecord(parentCtx context.Context, rec botRecord) error {
	m.stopBot(rec.ID)

	adapter, err := m.buildAdapter(rec)
	if err != nil {
		m.store.UpdateBotStatus(parentCtx, rec.ID, StatusError, err.Error())
		return err
	}

	if rec.Transport == TransportWebhook {
		m.mu.Lock()
		m.running[rec.ID] = &runningBot{
			rec:     rec,
			adapter: adapter,
			cancel:  func() {},
			done:    closedChan(),
		}
		m.mu.Unlock()
		m.store.UpdateBotStatus(parentCtx, rec.ID, StatusConnected, "")
		return nil
	}

	runCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	rb := &runningBot{
		rec:     rec,
		adapter: adapter,
		cancel:  cancel,
		done:    done,
	}
	m.mu.Lock()
	m.running[rec.ID] = rb
	m.mu.Unlock()
	m.store.UpdateBotStatus(parentCtx, rec.ID, StatusConnecting, "")

	if sa, ok := adapter.(StatusAware); ok {
		sa.SetStatusHook(func(st, lastErr string) {
			m.store.UpdateBotStatus(context.Background(), rec.ID, st, lastErr)
		})
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer close(done)
		runErr := adapter.Run(runCtx, func(evCtx context.Context, ev IncomingEvent) {
			m.processEvent(rec, adapter, evCtx, ev)
		})
		if runErr != nil && runCtx.Err() == nil {
			m.store.UpdateBotStatus(context.Background(), rec.ID, StatusError, runErr.Error())
		} else {
			m.store.UpdateBotStatus(context.Background(), rec.ID, StatusStopped, "")
		}
	}()
	return nil
}

func (m *Manager) processEvent(rec botRecord, adapter Adapter, ctx context.Context, ev IncomingEvent) {
	reply := m.router.HandleIncoming(ctx, rec, ev)
	if reply == nil {
		return
	}
	if reply.SessionHook == "" && ev.SessionWebhook != "" {
		reply.SessionHook = ev.SessionWebhook
	}
	if reply.CallbackID == "" && ev.CallbackID != "" {
		reply.CallbackID = ev.CallbackID
	}
	sendCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := adapter.Send(sendCtx, ev.ExternalChatID, ev.ExternalUserID, *reply); err != nil {
		m.store.UpdateBotStatus(sendCtx, rec.ID, StatusError, err.Error())
	}
}

// StartEventListener subscribes to kernel EventBus TopicIntentChanged and sends interactive private
// notifications (awaiting_confirm candidate cards, fulfilled notices, and failed retry prompts) to bound users.
func (m *Manager) StartEventListener(ctx context.Context) func() {
	if m.deps.EventBus == nil {
		return func() {}
	}
	listenCtx, cancel := context.WithCancel(ctx)
	ch, unsub := m.deps.EventBus.Subscribe(kernel.TopicIntentChanged, 64)
	sem := make(chan struct{}, 4)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-listenCtx.Done():
				return
			case evt, ok := <-ch:
				if !ok {
					return
				}
				ic, ok := evt.Payload.(kernel.IntentChangedEvent)
				if !ok {
					continue
				}
				switch ic.State {
				case kernel.IntentStateAwaitingConfirm, kernel.IntentStateFulfilled, kernel.IntentStateFailed:
				default:
					continue
				}
				wg.Add(1)
				go func(ev kernel.IntentChangedEvent) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-listenCtx.Done():
						return
					}
					dCtx, dCancel := context.WithTimeout(listenCtx, 15*time.Second)
					defer dCancel()
					m.pushIntentUpdateToUser(dCtx, ev)
				}(ic)
			}
		}
	}()

	return func() {
		cancel()
		unsub()
		wg.Wait()
	}
}

func (m *Manager) pushIntentUpdateToUser(ctx context.Context, ic kernel.IntentChangedEvent) {
	if m.deps.Reconciler == nil {
		return
	}
	intent, err := m.deps.Reconciler.GetIntent(ctx, ic.IntentID)
	if err != nil || intent.UserID == "" {
		return
	}
	bindings, err := m.store.ListBindingsByUser(ctx, intent.UserID)
	if err != nil || len(bindings) == 0 {
		return
	}
	workTitle := m.router.lookupWorkTitle(ctx, intent.WorkID)

	for _, b := range bindings {
		if m.store.IsIntentPushSuppressed(b.BotID, ic.IntentID) {
			continue
		}
		rec, rErr := m.store.getBotRecord(ctx, b.BotID)
		if rErr != nil || !rec.Enabled {
			continue
		}
		adapter := m.activeOrBuildAdapter(*rec)
		if adapter == nil {
			continue
		}

		var msg *ReplyMessage
		switch ic.State {
		case kernel.IntentStateAwaitingConfirm:
			if len(intent.Candidates) == 0 {
				continue
			}
			msg = m.router.BuildConfirmReply(b.BotID, b.ExternalUserID, workTitle, *intent)
		case kernel.IntentStateFulfilled:
			msg = &ReplyMessage{
				Title: fmt.Sprintf("《%s》已入库可播", workTitle),
				Body:  emptyFallback(ic.Reason, "媒体源已成功挂载至片库，可直接前往观看。"),
			}
		case kernel.IntentStateFailed:
			tok := m.store.PutAction(ActionPayload{
				Kind:        ActionRetryIntent,
				OwnerUserID: intent.UserID,
				IntentID:    intent.ID,
			})
			m.store.SetPromptActions(b.BotID, b.ExternalUserID, []string{tok})
			msg = &ReplyMessage{
				Title:        fmt.Sprintf("入库失败：《%s》", workTitle),
				Body:         emptyFallback(ic.Reason, "执行过程中出现异常，可点击重试或发送 /list 查看详情。"),
				Buttons:      [][]ActionButton{{{Label: "重试匹配", Token: tok}}},
				NumberedHint: "回复 1 重试匹配",
			}
		}
		if msg != nil {
			_ = adapter.Send(ctx, b.ExternalChatID, b.ExternalUserID, *msg)
		}
	}
}

func (m *Manager) activeOrBuildAdapter(rec botRecord) Adapter {
	m.mu.RLock()
	rb := m.running[rec.ID]
	m.mu.RUnlock()
	if rb != nil && rb.adapter != nil {
		return rb.adapter
	}
	a, err := m.buildAdapter(rec)
	if err != nil {
		return nil
	}
	return a
}

func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}
