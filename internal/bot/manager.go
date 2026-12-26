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
	"yijie/internal/notify"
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

	mu               sync.RWMutex
	running          map[string]*runningBot
	coalesceDebounce time.Duration
	coalesceMaxWait  time.Duration
	wg               sync.WaitGroup
}

// NewManager creates a Manager sharing canonical yijie kernel services and delivery.Guard.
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
		store:            store,
		router:           router,
		deps:             deps,
		guard:            guard,
		running:          make(map[string]*runningBot),
		coalesceDebounce: notify.DefaultCoalesceDebounce,
		coalesceMaxWait:  notify.DefaultCoalesceMaxWait,
	}
}

// SetSourceMountCoalesceWindow overrides the sliding debounce and max-wait windows used to aggregate source.mounted events.
func (m *Manager) SetSourceMountCoalesceWindow(debounce, maxWait time.Duration) {
	m.mu.Lock()
	if debounce > 0 {
		m.coalesceDebounce = debounce
	}
	if maxWait > 0 {
		m.coalesceMaxWait = maxWait
	}
	m.mu.Unlock()
}

func (m *Manager) coalesceWindow() (time.Duration, time.Duration) {
	m.mu.RLock()
	d, mx := m.coalesceDebounce, m.coalesceMaxWait
	m.mu.RUnlock()
	return d, mx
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
	if rec.Settings.EventPushEnabled() {
		type sendTarget struct {
			chatID string
			userID string
		}
		seen := make(map[string]bool)
		var targets []sendTarget
		if pt := strings.TrimSpace(rec.Settings.PushTarget); pt != "" {
			seen[pt] = true
			targets = append(targets, sendTarget{chatID: pt, userID: pt})
		}
		if bindings, bErr := m.store.ListBindingsByBot(ctx, rec.ID); bErr == nil {
			for _, b := range bindings {
				key := strings.TrimSpace(b.ExternalChatID)
				if key == "" {
					key = strings.TrimSpace(b.ExternalUserID)
				}
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				targets = append(targets, sendTarget{chatID: b.ExternalChatID, userID: b.ExternalUserID})
			}
		}
		testMsg := ReplyMessage{
			Title: "yijie 通知测试",
			Body:  "这是一条来自 yijie 的渠道连通性与事件推送测试消息。",
		}
		for _, tgt := range targets {
			if err := adapter.Send(ctx, tgt.chatID, tgt.userID, testMsg); err != nil {
				m.store.UpdateBotStatus(ctx, rec.ID, StatusError, err.Error())
				return err
			}
		}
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
	if !rec.Settings.InteractiveEnabled() && strings.TrimSpace(rec.Settings.PushTarget) != "" {
		http.Error(w, "bot interactive mode disabled", http.StatusServiceUnavailable)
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
	rg := m.store.ReplayGuard()
	switch rec.Platform {
	case PlatformTelegram:
		return newTelegramAdapter(rec, creds, guard, rg), nil
	case PlatformFeishu:
		return newFeishuAdapter(rec, creds, guard, rg), nil
	case PlatformDingTalk:
		return newDingTalkAdapter(rec, creds, guard, rg), nil
	case PlatformWeCom:
		return newWeComAdapter(rec, creds, guard, rg), nil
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

	if rec.Transport == TransportWebhook || (!rec.Settings.InteractiveEnabled() && strings.TrimSpace(rec.Settings.PushTarget) != "") {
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

// StartEventListener subscribes to kernel EventBus TopicIntentChanged, TopicSourceMounted (coalesced),
// TopicBatchSyncFinished, and TopicProviderRateLimited and dispatches notifications across unified channels.
func (m *Manager) StartEventListener(ctx context.Context) func() {
	if m.deps.EventBus == nil {
		return func() {}
	}
	listenCtx, cancel := context.WithCancel(ctx)
	intentCh, unsubIntent := m.deps.EventBus.Subscribe(kernel.TopicIntentChanged, 64)
	sourceCh, unsubSource := m.deps.EventBus.Subscribe(kernel.TopicSourceMounted, 4096)
	batchCh, unsubBatch := m.deps.EventBus.Subscribe(kernel.TopicBatchSyncFinished, 64)
	rlCh, unsubRL := m.deps.EventBus.Subscribe(kernel.TopicProviderRateLimited, 32)
	sem := make(chan struct{}, 4)

	var wg sync.WaitGroup
	runAsync := func(fn func(context.Context)) {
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
			fn(dCtx)
		}()
	}

	debounce, maxWait := m.coalesceWindow()
	coalescer := notify.NewSourceMountCoalescer(debounce, maxWait, func(_ context.Context, batch notify.SourceMountBatch) {
		runAsync(func(dCtx context.Context) {
			m.pushSourceMountedBatch(dCtx, batch)
		})
	})

	var rlMu sync.Mutex
	rlLastSent := make(map[string]time.Time)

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
				switch ic.State {
				case kernel.IntentStateAwaitingConfirm, kernel.IntentStateFulfilled, kernel.IntentStateFailed:
				default:
					continue
				}
				runAsync(func(dCtx context.Context) {
					m.pushIntentUpdate(dCtx, ic)
				})
			case evt, ok := <-sourceCh:
				if !ok {
					return
				}
				sm, ok := evt.Payload.(kernel.SourceMountedEvent)
				if !ok || sm.UpdatedOnly {
					continue
				}
				coalescer.Add(listenCtx, sm)
			case evt, ok := <-batchCh:
				if !ok {
					return
				}
				bf, ok := evt.Payload.(kernel.BatchSyncFinishedEvent)
				if !ok {
					continue
				}
				// Drain already-queued source mount events before flushing so a single batch never splits across select ticks.
				for drain := true; drain; {
					select {
					case sEvt, sOk := <-sourceCh:
						if !sOk {
							drain = false
							break
						}
						if sm, isSM := sEvt.Payload.(kernel.SourceMountedEvent); isSM && !sm.UpdatedOnly {
							coalescer.Add(listenCtx, sm)
						}
					default:
						drain = false
					}
				}
				coalescer.FlushMatching(listenCtx, bf.LibraryID, bf.ProviderID)
			case evt, ok := <-rlCh:
				if !ok {
					return
				}
				rl, ok := evt.Payload.(kernel.ProviderRateLimitedEvent)
				if !ok || rl.ProviderID == "" {
					continue
				}
				now := time.Now().UTC()
				rlMu.Lock()
				last := rlLastSent[rl.ProviderID]
				if !last.IsZero() && now.Sub(last) < 10*time.Minute {
					rlMu.Unlock()
					continue
				}
				rlLastSent[rl.ProviderID] = now
				rlMu.Unlock()
				runAsync(func(dCtx context.Context) {
					m.pushRateLimited(dCtx, rl)
				})
			}
		}
	}()

	return func() {
		coalescer.Stop(listenCtx, false)
		cancel()
		unsubIntent()
		unsubSource()
		unsubBatch()
		unsubRL()
		wg.Wait()
	}
}

func (m *Manager) pushIntentUpdate(ctx context.Context, ic kernel.IntentChangedEvent) {
	var eventName string
	switch ic.State {
	case kernel.IntentStateAwaitingConfirm:
		eventName = EventIntentAwaitingConfirm
	case kernel.IntentStateFulfilled:
		eventName = EventIntentFulfilled
	case kernel.IntentStateFailed:
		eventName = EventIntentFailed
	default:
		return
	}

	var intent *kernel.WorkIntent
	if m.deps.Reconciler != nil && strings.TrimSpace(ic.IntentID) != "" {
		if got, err := m.deps.Reconciler.GetIntent(ctx, ic.IntentID); err == nil {
			intent = got
		}
	}
	userID := strings.TrimSpace(ic.UserID)
	workID := strings.TrimSpace(ic.WorkID)
	if intent != nil {
		if userID == "" {
			userID = strings.TrimSpace(intent.UserID)
		}
		if workID == "" {
			workID = strings.TrimSpace(intent.WorkID)
		}
	}
	if ic.State == kernel.IntentStateAwaitingConfirm && (intent == nil || len(intent.Candidates) == 0) {
		return
	}

	recs, err := m.store.listEnabledBotRecords(ctx)
	if err != nil || len(recs) == 0 {
		return
	}
	workTitle := m.router.lookupWorkTitle(ctx, workID)
	if workTitle == "" {
		workTitle = workID
	}

	var userBindings []BindingView
	if userID != "" {
		userBindings, _ = m.store.ListBindingsByUser(ctx, userID)
	}

	buildPlainMsg := func() *ReplyMessage {
		switch ic.State {
		case kernel.IntentStateAwaitingConfirm:
			cnt := 0
			if intent != nil {
				cnt = len(intent.Candidates)
			}
			return &ReplyMessage{
				Title: fmt.Sprintf("待人工确认选源：《%s》", workTitle),
				Body:  fmt.Sprintf("已找到 %d 个候选资源，请前往控制台确认入库。", cnt),
			}
		case kernel.IntentStateFulfilled:
			return &ReplyMessage{
				Title: fmt.Sprintf("《%s》已入库可播", workTitle),
				Body:  emptyFallback(ic.Reason, "媒体源已成功挂载至片库，可直接前往观看。"),
			}
		case kernel.IntentStateFailed:
			return &ReplyMessage{
				Title: fmt.Sprintf("入库失败：《%s》", workTitle),
				Body:  emptyFallback(ic.Reason, "执行过程中出现异常，请前往控制台查看详情。"),
			}
		default:
			return nil
		}
	}

	for _, rec := range recs {
		if !rec.Settings.SubscribedTo(eventName) {
			continue
		}
		if ic.IntentID != "" && m.store.IsIntentPushSuppressed(rec.ID, ic.IntentID) {
			continue
		}
		adapter := m.activeOrBuildAdapter(rec)
		if adapter == nil {
			continue
		}

		sentTargets := make(map[string]bool)
		for _, b := range userBindings {
			if b.BotID != rec.ID {
				continue
			}
			var msg *ReplyMessage
			if rec.Settings.InteractiveEnabled() {
				switch ic.State {
				case kernel.IntentStateAwaitingConfirm:
					msg = m.router.BuildConfirmReply(b.BotID, b.ExternalUserID, workTitle, *intent)
				case kernel.IntentStateFulfilled:
					msg = buildPlainMsg()
				case kernel.IntentStateFailed:
					tok := m.store.PutAction(ActionPayload{
						Kind:        ActionRetryIntent,
						OwnerUserID: userID,
						IntentID:    ic.IntentID,
					})
					m.store.SetPromptActions(b.BotID, b.ExternalUserID, []string{tok})
					msg = &ReplyMessage{
						Title:        fmt.Sprintf("入库失败：《%s》", workTitle),
						Body:         emptyFallback(ic.Reason, "执行过程中出现异常，可点击重试或发送 /list 查看详情。"),
						Buttons:      [][]ActionButton{{{Label: "重试匹配", Token: tok}}},
						NumberedHint: "回复 1 重试匹配",
					}
				}
			} else {
				msg = buildPlainMsg()
			}
			if msg != nil {
				_ = adapter.Send(ctx, b.ExternalChatID, b.ExternalUserID, *msg)
				if cid := strings.TrimSpace(b.ExternalChatID); cid != "" {
					sentTargets[cid] = true
				}
				if uid := strings.TrimSpace(b.ExternalUserID); uid != "" {
					sentTargets[uid] = true
				}
			}
		}

		if pt := strings.TrimSpace(rec.Settings.PushTarget); pt != "" && !sentTargets[pt] {
			if msg := buildPlainMsg(); msg != nil {
				_ = adapter.Send(ctx, pt, pt, *msg)
			}
		}
	}
}

func (m *Manager) pushSourceMountedBatch(ctx context.Context, batch notify.SourceMountBatch) {
	recs, err := m.store.listEnabledBotRecords(ctx)
	if err != nil || len(recs) == 0 {
		return
	}
	title, body, _ := notify.FormatMountedBatch(batch,
		func(workID string) string { return m.router.lookupWorkTitle(ctx, workID) },
		func(libID string) string {
			if m.deps.DB == nil || strings.TrimSpace(libID) == "" {
				return ""
			}
			var name string
			_ = m.deps.DB.QueryRowContext(ctx, `SELECT name FROM libraries WHERE id = ?`, libID).Scan(&name)
			return strings.TrimSpace(name)
		},
	)
	msg := ReplyMessage{
		Title: title,
		Body:  body,
	}

	for _, rec := range recs {
		if !rec.Settings.SubscribedTo(EventSourceMounted) {
			continue
		}
		adapter := m.activeOrBuildAdapter(rec)
		if adapter == nil {
			continue
		}
		sentTargets := make(map[string]bool)
		if bindings, bErr := m.store.ListBindingsByBot(ctx, rec.ID); bErr == nil {
			for _, b := range bindings {
				if m.deps.Auth != nil {
					user, uErr := m.deps.Auth.GetUser(ctx, b.YijieUserID)
					if uErr != nil || user == nil || user.Disabled {
						continue
					}
					if batch.LibraryID != "" && !user.CanAccessLibrary(batch.LibraryID) {
						continue
					}
				}
				_ = adapter.Send(ctx, b.ExternalChatID, b.ExternalUserID, msg)
				if cid := strings.TrimSpace(b.ExternalChatID); cid != "" {
					sentTargets[cid] = true
				}
				if uid := strings.TrimSpace(b.ExternalUserID); uid != "" {
					sentTargets[uid] = true
				}
			}
		}
		if pt := strings.TrimSpace(rec.Settings.PushTarget); pt != "" && !sentTargets[pt] {
			_ = adapter.Send(ctx, pt, pt, msg)
		}
	}
}

func (m *Manager) pushRateLimited(ctx context.Context, rl kernel.ProviderRateLimitedEvent) {
	recs, err := m.store.listEnabledBotRecords(ctx)
	if err != nil || len(recs) == 0 {
		return
	}
	mountLabel := rl.MountName
	if mountLabel == "" {
		mountLabel = rl.ProviderID
	}
	msg := ReplyMessage{
		Title: "网盘风控暂停：" + mountLabel,
		Body: fmt.Sprintf("%s 已暂停同步，冷却至 %s。原因：%s",
			mountLabel, rl.BackoffUntil.Local().Format("2006-01-02 15:04"), rl.Reason),
	}
	for _, rec := range recs {
		if !rec.Settings.SubscribedTo(EventProviderRateLimited) {
			continue
		}
		adapter := m.activeOrBuildAdapter(rec)
		if adapter == nil {
			continue
		}
		sentTargets := make(map[string]bool)
		if bindings, bErr := m.store.ListBindingsByBot(ctx, rec.ID); bErr == nil {
			for _, b := range bindings {
				if m.deps.Auth != nil {
					user, uErr := m.deps.Auth.GetUser(ctx, b.YijieUserID)
					if uErr != nil || user == nil || user.Disabled || !user.IsAdmin() {
						continue
					}
				}
				_ = adapter.Send(ctx, b.ExternalChatID, b.ExternalUserID, msg)
				if cid := strings.TrimSpace(b.ExternalChatID); cid != "" {
					sentTargets[cid] = true
				}
				if uid := strings.TrimSpace(b.ExternalUserID); uid != "" {
					sentTargets[uid] = true
				}
			}
		}
		if pt := strings.TrimSpace(rec.Settings.PushTarget); pt != "" && !sentTargets[pt] {
			_ = adapter.Send(ctx, pt, pt, msg)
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
