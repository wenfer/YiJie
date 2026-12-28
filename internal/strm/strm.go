package strm

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
)

const (
	defaultMinVideoBytes   int64 = 10 << 20 // 10 MiB
	defaultMaxPagesPerPass int   = 200
	defaultDirPageSize     int32 = 500
)

type DirectLinkCacheEntry struct {
	CacheKey  string `json:"cache_key"`
	PluginID  string `json:"plugin_id"`
	FileID    string `json:"file_id"`
	URLMasked string `json:"url_masked"` // SEC-02: never expose full direct link with query tokens in admin API
	Mode      string `json:"mode"`
	Kind      string `json:"kind"`
	ExpiresAt string `json:"expires_at"`
	Status    string `json:"status"`
	LastError string `json:"last_error,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Service manages unified cloud mounts (local .strm mirror and virtual modes)
// and delegates all HTTP/virtual stream delivery and SSRF checks to the Unified Delivery Engine.
type Service struct {
	db              *sql.DB
	cfg             *config.Manager
	plugins         *pluginmgr.Manager
	storageOverride StorageBrowser
	libSvc          *library.Service
	events          *telemetry.EventStore
	delivery        *delivery.Engine
	workGraph       *kernel.WorkGraph
	budget          *kernel.RateBudget
	bus             *kernel.EventBus
	now             func() time.Time
	minVideoBytes   int64
	maxPagesPerPass int

	mu          sync.RWMutex
	taskMu      sync.Mutex
	running     map[string]bool
	cancels     map[string]context.CancelFunc
	pluginLocks map[string]*sync.Mutex

	// pluginLockHeldSince tracks which plugin sync locks are currently held
	// and since when, for the deep health check (R-M15). Guarded by taskMu.
	pluginLockHeldSince map[string]time.Time

	// fallbackWorkGraph is the lazily-created shared-instance WorkGraph used
	// when SetWorkGraph was never called (R-G11). Guarded by mu.
	fallbackWorkGraph *kernel.WorkGraph

	// checkpointPersistHook counts checkpoint persistence calls (R-G14 test
	// instrumentation; nil in production).
	checkpointPersistHook func()
}

func NewService(db *sql.DB, cfg *config.Manager, plugins *pluginmgr.Manager, libSvc *library.Service, events *telemetry.EventStore) *Service {
	s := &Service{
		db:                  db,
		cfg:                 cfg,
		plugins:             plugins,
		libSvc:              libSvc,
		events:              events,
		now:                 func() time.Time { return time.Now().UTC() },
		minVideoBytes:       defaultMinVideoBytes,
		maxPagesPerPass:     defaultMaxPagesPerPass,
		running:             make(map[string]bool),
		cancels:             make(map[string]context.CancelFunc),
		pluginLocks:         make(map[string]*sync.Mutex),
		pluginLockHeldSince: make(map[string]time.Time),
	}
	s.delivery = delivery.NewEngine(delivery.Options{
		DB:       db,
		Resolver: pluginmgr.NewStreamResolverAdapter(plugins),
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string {
				if cfg == nil {
					return nil
				}
				return cfg.Get().AllowedLANHosts
			},
			// R-G11: the fallback engine must honor the same outbound proxy as
			// the shared engine, otherwise fallback playback bypasses egress policy.
			ProxyURL: func() string {
				if cfg == nil {
					return ""
				}
				return cfg.Get().ScrapeProxyURL
			},
		},
		ResolveTimeout: func() time.Duration {
			if cfg == nil {
				return 10 * time.Second
			}
			sec := cfg.Get().PluginTimeoutSec
			if sec <= 0 {
				sec = 10
			}
			return time.Duration(sec) * time.Second
		},
		MaxLinkTTL: func() time.Duration {
			if cfg == nil {
				return time.Hour
			}
			sec := cfg.Get().DirectLinkMaxTTLSec
			if sec <= 0 {
				sec = 3600
			}
			return time.Duration(sec) * time.Second
		},
		Now: s.now,
	})
	return s
}

func (s *Service) WithClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.now = fn
	eng := s.delivery
	s.mu.Unlock()
	if eng != nil {
		eng.WithClock(fn)
	}
}

// SetDeliveryEngine attaches the shared Unified Delivery Engine so all modules share one cache, guard, and trace store.
func (s *Service) SetDeliveryEngine(eng *delivery.Engine) {
	if eng == nil {
		return
	}
	s.mu.Lock()
	s.delivery = eng
	s.mu.Unlock()
}

// SetWorkGraph attaches the canonical WorkGraph used by SyncVirtualMount to mount virtual sources directly.
func (s *Service) SetWorkGraph(wg *kernel.WorkGraph) {
	s.mu.Lock()
	s.workGraph = wg
	s.mu.Unlock()
}

// SetRateBudget attaches the shared per-provider RateBudget enforcing cloud sync throttling and backoff.
func (s *Service) SetRateBudget(rb *kernel.RateBudget) {
	s.mu.Lock()
	s.budget = rb
	s.mu.Unlock()
}

// SetEventBus attaches the kernel EventBus for rate-limit and sync events.
func (s *Service) SetEventBus(bus *kernel.EventBus) {
	s.mu.Lock()
	s.bus = bus
	s.mu.Unlock()
}

// SetStorageBrowser overrides the v2 StoragePlugin RPC target (primarily for deterministic tests).
func (s *Service) SetStorageBrowser(b StorageBrowser) {
	s.mu.Lock()
	s.storageOverride = b
	s.mu.Unlock()
}

// SetMinVideoBytes configures the minimum file size threshold (in bytes) for .strm generation; 0 disables size filtering.
func (s *Service) SetMinVideoBytes(minBytes int64) {
	s.mu.Lock()
	if minBytes < 0 {
		minBytes = 0
	}
	s.minVideoBytes = minBytes
	s.mu.Unlock()
}

// SetMaxPagesPerPass caps ListDir calls per BFS pass before checkpointing and yielding.
func (s *Service) SetMaxPagesPerPass(maxPages int) {
	s.mu.Lock()
	if maxPages <= 0 {
		maxPages = defaultMaxPagesPerPass
	}
	s.maxPagesPerPass = maxPages
	s.mu.Unlock()
}

// CancelVirtualMountSync cancels an in-progress virtual mount sync task by mount ID.
func (s *Service) CancelVirtualMountSync(mountID string) bool {
	s.taskMu.Lock()
	cancel, ok := s.cancels["vmount:"+mountID]
	s.taskMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

func (s *Service) getRateBudget() *kernel.RateBudget {
	s.mu.RLock()
	rb := s.budget
	s.mu.RUnlock()
	return rb
}

func (s *Service) getEventBus() *kernel.EventBus {
	s.mu.RLock()
	bus := s.bus
	s.mu.RUnlock()
	return bus
}

func (s *Service) getStorageBrowser() StorageBrowser {
	s.mu.RLock()
	ovr := s.storageOverride
	pm := s.plugins
	s.mu.RUnlock()
	if ovr != nil {
		return ovr
	}
	if pm != nil {
		return pm
	}
	return nil
}

func (s *Service) getMinVideoBytes() int64 {
	s.mu.RLock()
	v := s.minVideoBytes
	s.mu.RUnlock()
	return v
}

func (s *Service) getMaxPagesPerPass() int {
	s.mu.RLock()
	v := s.maxPagesPerPass
	s.mu.RUnlock()
	return v
}

func (s *Service) lockPlugin(pluginID string) func() {
	key := strings.ToLower(strings.TrimSpace(pluginID))
	if key == "" {
		key = "default"
	}
	s.taskMu.Lock()
	if s.pluginLocks == nil {
		s.pluginLocks = make(map[string]*sync.Mutex)
	}
	if s.pluginLockHeldSince == nil {
		s.pluginLockHeldSince = make(map[string]time.Time)
	}
	mu := s.pluginLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		s.pluginLocks[key] = mu
	}
	s.taskMu.Unlock()
	mu.Lock()
	s.taskMu.Lock()
	s.pluginLockHeldSince[key] = s.now().UTC()
	s.taskMu.Unlock()
	return func() {
		s.taskMu.Lock()
		delete(s.pluginLockHeldSince, key)
		s.taskMu.Unlock()
		mu.Unlock()
	}
}

// PluginLockHealth reports per-plugin sync locks currently held longer than
// threshold, for the deep health endpoint (R-M15). A lock held for hours
// means a wedged plugin RPC is blocking every sync of that provider.
func (s *Service) PluginLockHealth(threshold time.Duration) map[string]time.Duration {
	s.taskMu.Lock()
	held := make(map[string]time.Time, len(s.pluginLockHeldSince))
	for k, v := range s.pluginLockHeldSince {
		held[k] = v
	}
	s.taskMu.Unlock()

	now := s.now().UTC()
	out := make(map[string]time.Duration)
	for k, since := range held {
		if d := now.Sub(since); d > threshold {
			out[k] = d
		}
	}
	return out
}

// SetPluginLockHeldForTest injects a synthetic held-lock timestamp (deep
// health fixture support; not for production use).
func (s *Service) SetPluginLockHeldForTest(pluginID string, since time.Time) {
	s.taskMu.Lock()
	if s.pluginLockHeldSince == nil {
		s.pluginLockHeldSince = make(map[string]time.Time)
	}
	s.pluginLockHeldSince[pluginID] = since
	s.taskMu.Unlock()
}

func (s *Service) deliveryEngine() *delivery.Engine {
	s.mu.RLock()
	eng := s.delivery
	s.mu.RUnlock()
	return eng
}

func (s *Service) getWorkGraph() *kernel.WorkGraph {
	s.mu.RLock()
	wg := s.workGraph
	bus := s.bus
	s.mu.RUnlock()
	if wg != nil {
		return wg
	}
	// R-G11: build the fallback WorkGraph exactly once and wire the shared
	// EventBus. Constructing a fresh nil-bus graph per call dropped sync
	// events and rebuilt state on every invocation.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workGraph != nil {
		return s.workGraph
	}
	if s.fallbackWorkGraph == nil {
		s.fallbackWorkGraph = kernel.NewWorkGraph(s.db, bus)
	}
	return s.fallbackWorkGraph
}

// DeliverHTTPStrm validates scheme and redirects 302 to an http(s) strm target via Delivery Engine.
func (s *Service) DeliverHTTPStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error {
	return s.deliveryEngine().DeliverRemoteStream(ctx, w, r, delivery.DeliveryRequest{
		TargetRef: itemID,
	}, targetURL, nil, delivery.ModeRedirect)
}

// DeliverHTTPStrmProxy validates scheme and streams an http(s) strm target through the server via Delivery Engine.
func (s *Service) DeliverHTTPStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error {
	return s.deliveryEngine().DeliverRemoteStream(ctx, w, r, delivery.DeliveryRequest{
		TargetRef: itemID,
		ForceProxy: true,
	}, targetURL, nil, delivery.ModeProxy)
}

// DeliverVirtualStrmProxy resolves a plugin:// virtual source and always proxies through the Delivery Engine.
func (s *Service) DeliverVirtualStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error {
	ua := ""
	if r != nil {
		ua = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	return s.deliveryEngine().DeliverVirtual(ctx, w, r, delivery.DeliveryRequest{
		TargetRef: itemID,
		SourceID:   sourceID,
		ProviderID: pluginID,
		RemoteRef:  fileID,
		ClientName: clientName,
		UserAgent:  ua,
		ForceProxy: true,
	})
}

// DeliverVirtualStrm resolves a plugin:// virtual source via the Unified Delivery Engine (singleflight + 302/proxy + 403 retry).
func (s *Service) DeliverVirtualStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error {
	ua := ""
	if r != nil {
		ua = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	return s.deliveryEngine().DeliverVirtual(ctx, w, r, delivery.DeliveryRequest{
		TargetRef: itemID,
		SourceID:   sourceID,
		ProviderID: pluginID,
		RemoteRef:  fileID,
		ClientName: clientName,
		UserAgent:  ua,
	})
}

// ResolveTranscodeInput validates or resolves http_strm / virtual_strm / virtual URLs via the Unified Delivery Engine.
func (s *Service) ResolveTranscodeInput(ctx context.Context, kind, strmTarget, pluginID, fileID, clientName string) (string, error) {
	switch kind {
	case "http_strm":
		return s.deliveryEngine().ResolveTranscodeInput(ctx, delivery.DeliveryRequest{}, strmTarget)
	case "virtual_strm", "virtual":
		return s.deliveryEngine().ResolveTranscodeInput(ctx, delivery.DeliveryRequest{
			ProviderID: pluginID,
			RemoteRef:  fileID,
			ClientName: clientName,
		}, "")
	default:
		return "", fmt.Errorf("unsupported remote kind %q", kind)
	}
}

func (s *Service) validateRemoteURL(raw string) error {
	return s.deliveryEngine().Guard().ValidateHTTPURL(raw)
}

// ListDirectLinkCache returns live in-memory cached direct links from the Unified Delivery Engine.
func (s *Service) ListDirectLinkCache(ctx context.Context, limit int) ([]DirectLinkCacheEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	eng := s.deliveryEngine()
	if eng == nil {
		return nil, nil
	}
	snaps := eng.ListCacheEntries()
	if len(snaps) > limit {
		snaps = snaps[:limit]
	}
	out := make([]DirectLinkCacheEntry, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, DirectLinkCacheEntry{
			CacheKey:  snap.CacheKey,
			PluginID:  snap.PluginID,
			FileID:    snap.FileID,
			URLMasked: snap.URLMasked,
			Mode:      snap.Mode,
			Kind:      snap.Kind,
			ExpiresAt: snap.ExpiresAt,
			Status:    snap.Status,
			UpdatedAt: snap.UpdatedAt,
		})
	}
	return out, nil
}

// ClearDirectLinkCache evicts all live in-memory direct-link cache entries in the Unified Delivery Engine.
func (s *Service) ClearDirectLinkCache(ctx context.Context) (int64, error) {
	var cleared int64
	if eng := s.deliveryEngine(); eng != nil {
		cleared = int64(eng.ClearCache())
	}
	// Best-effort cleanup of any legacy rows in SQLite direct_link_cache.
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM direct_link_cache`)
	}
	return cleared, nil
}
