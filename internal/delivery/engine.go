package delivery

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultResolveTimeout         = 10 * time.Second
	defaultMaxLinkTTL             = 1 * time.Hour
	defaultPreExpiryRefreshWindow = 60 * time.Second
	defaultMaxVirtualAttempts     = 3
	defaultLiveDialTimeout        = 5 * time.Second
	defaultLiveRespHeaderTimeout  = 6 * time.Second
	defaultLiveFirstByteTimeout   = 6 * time.Second
	defaultLiveReadIdleTimeout    = 20 * time.Second
	maxM3U8Bytes                  = 4 * 1024 * 1024
)

// Options configures a Unified Delivery Engine instance.
type Options struct {
	// DB optionally backs TraceStore with SQLiteTraceStore when TraceStore is nil.
	DB *sql.DB
	// TraceStore overrides trace persistence. If both TraceStore and DB are nil, MemoryTraceStore is used.
	TraceStore TraceStore
	// Resolver resolves virtual storage references (StoragePlugin.ResolveStream).
	Resolver StreamResolver
	// Guard optionally supplies a pre-configured SSRF guard; otherwise one is built from GuardOpts.
	Guard *Guard
	// GuardOpts configures the default Guard when Guard is nil.
	GuardOpts GuardOptions
	// ResolveTimeout returns the per-call timeout for StreamResolver.ResolveStream (default 10s).
	ResolveTimeout func() time.Duration
	// MaxLinkTTL returns the upper bound on cached direct-link lifetime (default 1h).
	MaxLinkTTL func() time.Duration
	// PreExpiryRefreshWindow proactively refreshes cached links within this window before expiry (default 60s).
	// Set to a negative duration to disable proactive pre-expiry refresh.
	PreExpiryRefreshWindow time.Duration
	// MaxAttempts bounds virtual delivery attempts on upstream 403 (default 3: initial + 2 refreshes).
	MaxAttempts int
	// LiveDialTimeout bounds TCP/TLS handshakes for LiveTV streams (default 5s).
	LiveDialTimeout time.Duration
	// LiveResponseHeaderTimeout bounds waiting for LiveTV response headers (default 6s).
	LiveResponseHeaderTimeout time.Duration
	// LiveFirstByteTimeout bounds waiting for the first media byte from a LiveTV stream (default 6s).
	LiveFirstByteTimeout time.Duration
	// LiveReadIdleTimeout bounds idle gaps while streaming LiveTV bytes (default 20s).
	LiveReadIdleTimeout time.Duration
	// Now overrides the UTC clock for deterministic tests.
	Now func() time.Time
	// OnTrace is optionally invoked after every recorded DeliveryTrace (e.g. kernel EventBus publish).
	OnTrace func(context.Context, DeliveryTrace)
}

type cachedEntry struct {
	ProviderID string
	RemoteRef  string
	ClientName string
	URL        string
	Headers    map[string]string
	Mode       string
	Kind       string
	ExpiresAt  time.Time
	UpdatedAt  time.Time
	TTL        time.Duration
}

type resolveFlight struct {
	wg           sync.WaitGroup
	entry        *cachedEntry
	err          error
	forceRefresh bool
}

type resolveMeta struct {
	CacheHit           bool
	ProactiveRefreshed bool
	UsedStaleFallback  bool
}

// Engine is the single Unified Delivery Engine for local direct play, virtual cloud 302/proxy,
// remote HTTP media, LiveTV infinite streams, SSRF protection, and delivery_traces diagnostics.
type Engine struct {
	guard       *Guard
	httpCli     *http.Client
	liveHTTPCli *http.Client
	traces      TraceStore
	resolver    StreamResolver

	resolveTimeoutFn     func() time.Duration
	maxLinkTTLFn         func() time.Duration
	preExpiryWindow      time.Duration
	maxAttempts          int
	liveFirstByteTimeout time.Duration
	liveReadIdleTimeout  time.Duration
	nowFn                func() time.Time
	onTrace              func(context.Context, DeliveryTrace)

	mu        sync.RWMutex
	cache     map[string]*cachedEntry
	cacheLRU  *list.List               // front = most recently used (R-M16 bounded cache)
	cacheElem map[string]*list.Element // cacheKey -> LRU element
	sfMu      sync.Mutex
	flights   map[string]*resolveFlight
	resMu     sync.RWMutex
	clockMu   sync.RWMutex

	tcSecret  [16]byte
	tcMu      sync.Mutex
	tcServer  *http.Server
	tcBaseURL string
	tcEntries map[string]*transcodeInputEntry
}

type transcodeInputEntry struct {
	req       DeliveryRequest
	remoteURL string
	createdAt time.Time
}

// NewEngine constructs a Unified Delivery Engine.
func NewEngine(opts Options) *Engine {
	guard := opts.Guard
	if guard == nil {
		guard = NewGuard(opts.GuardOpts)
	}
	traces := opts.TraceStore
	if traces == nil {
		if opts.DB != nil {
			traces = NewSQLiteTraceStore(opts.DB)
		} else {
			traces = NewMemoryTraceStore(2000)
		}
	}
	preExpiry := opts.PreExpiryRefreshWindow
	if preExpiry == 0 {
		preExpiry = defaultPreExpiryRefreshWindow
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxVirtualAttempts
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	liveDial := opts.LiveDialTimeout
	if liveDial <= 0 {
		liveDial = defaultLiveDialTimeout
	}
	liveRespHdr := opts.LiveResponseHeaderTimeout
	if liveRespHdr <= 0 {
		liveRespHdr = defaultLiveRespHeaderTimeout
	}
	liveFirstByte := opts.LiveFirstByteTimeout
	if liveFirstByte <= 0 {
		liveFirstByte = defaultLiveFirstByteTimeout
	}
	liveReadIdle := opts.LiveReadIdleTimeout
	if liveReadIdle <= 0 {
		liveReadIdle = defaultLiveReadIdleTimeout
	}
	eng := &Engine{
		guard:                guard,
		httpCli:              guard.HTTPClient(0), // No total Client.Timeout so long movies & infinite live streams never cut off.
		liveHTTPCli:          guard.HTTPClientWithTimeouts(0, liveDial, liveDial, liveRespHdr),
		traces:               traces,
		resolver:             opts.Resolver,
		resolveTimeoutFn:     opts.ResolveTimeout,
		maxLinkTTLFn:         opts.MaxLinkTTL,
		preExpiryWindow:      preExpiry,
		maxAttempts:          maxAttempts,
		liveFirstByteTimeout: liveFirstByte,
		liveReadIdleTimeout:  liveReadIdle,
		nowFn:                nowFn,
		onTrace:              opts.OnTrace,
		cache:                make(map[string]*cachedEntry),
		cacheLRU:             list.New(),
		cacheElem:            make(map[string]*list.Element),
		flights:              make(map[string]*resolveFlight),
		tcEntries:            make(map[string]*transcodeInputEntry),
	}
	_, _ = rand.Read(eng.tcSecret[:])
	return eng
}

// Close shuts down the internal loopback transcode input server, if started.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	e.tcMu.Lock()
	srv := e.tcServer
	e.tcServer = nil
	e.tcBaseURL = ""
	e.tcEntries = make(map[string]*transcodeInputEntry)
	e.tcMu.Unlock()
	if srv != nil {
		return srv.Close()
	}
	return nil
}

// Guard returns the canonical SSRF guard owned by this Engine so other modules share one guard.
func (e *Engine) Guard() *Guard {
	return e.guard
}

// WithClock overrides the engine clock (primarily for deterministic tests).
func (e *Engine) WithClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	e.clockMu.Lock()
	e.nowFn = fn
	e.clockMu.Unlock()
}

// SetResolver attaches or replaces the virtual StreamResolver.
func (e *Engine) SetResolver(r StreamResolver) {
	e.resMu.Lock()
	e.resolver = r
	e.resMu.Unlock()
}

func (e *Engine) getResolver() StreamResolver {
	e.resMu.RLock()
	defer e.resMu.RUnlock()
	return e.resolver
}

func (e *Engine) now() time.Time {
	e.clockMu.RLock()
	fn := e.nowFn
	e.clockMu.RUnlock()
	return fn().UTC()
}

func (e *Engine) resolveTimeout() time.Duration {
	if e.resolveTimeoutFn != nil {
		if d := e.resolveTimeoutFn(); d > 0 {
			return d
		}
	}
	return defaultResolveTimeout
}

func (e *Engine) maxLinkTTL() time.Duration {
	if e.maxLinkTTLFn != nil {
		if d := e.maxLinkTTLFn(); d > 0 {
			return d
		}
	}
	return defaultMaxLinkTTL
}

// InvalidateCache removes any cached direct link entries for the given provider/ref/client tuple.
func (e *Engine) InvalidateCache(providerID, remoteRef, clientName string) {
	prefix := makeCacheKeyPrefix(providerID, remoteRef, clientName)
	e.mu.Lock()
	for k := range e.cache {
		if k == prefix || strings.HasPrefix(k, prefix+"\x00") {
			e.removeCacheKeyLocked(k)
		}
	}
	e.mu.Unlock()
}

func (e *Engine) invalidateCacheKey(cacheKey string) {
	e.mu.Lock()
	e.removeCacheKeyLocked(cacheKey)
	e.mu.Unlock()
}

// removeCacheKeyLocked deletes one cache entry and its LRU bookkeeping.
// Caller must hold e.mu.
func (e *Engine) removeCacheKeyLocked(key string) {
	if _, ok := e.cache[key]; !ok {
		return
	}
	delete(e.cache, key)
	if elem := e.cacheElem[key]; elem != nil {
		e.cacheLRU.Remove(elem)
		delete(e.cacheElem, key)
	}
}

// ListCacheEntries returns safe, redacted snapshots of all in-memory cached direct links ordered newest-first.
func (e *Engine) ListCacheEntries() []CacheEntrySnapshot {
	now := e.now()
	e.mu.RLock()
	out := make([]CacheEntrySnapshot, 0, len(e.cache))
	for key, entry := range e.cache {
		if entry == nil {
			continue
		}
		status := "valid"
		if !now.Before(entry.ExpiresAt) {
			status = "expired"
		}
		displayKey := strings.ReplaceAll(key, "\x00", "|")
		out = append(out, CacheEntrySnapshot{
			CacheKey:  displayKey,
			PluginID:  entry.ProviderID,
			FileID:    entry.RemoteRef,
			URLMasked: RedactURL(entry.URL),
			Mode:      entry.Mode,
			Kind:      entry.Kind,
			ExpiresAt: entry.ExpiresAt.UTC().Format(time.RFC3339Nano),
			Status:    status,
			UpdatedAt: entry.UpdatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	e.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].CacheKey < out[j].CacheKey
	})
	return out
}

// ClearCache evicts all in-memory direct-link cache entries and returns the number of entries cleared.
func (e *Engine) ClearCache() int {
	e.mu.Lock()
	n := len(e.cache)
	clear(e.cache)
	e.cacheLRU.Init()
	clear(e.cacheElem)
	e.mu.Unlock()
	return n
}

// ListTraces queries recorded delivery traces for Console one-click playback diagnostics.
func (e *Engine) ListTraces(ctx context.Context, filter TraceFilter) ([]DeliveryTrace, error) {
	return e.traces.List(ctx, filter)
}

// PruneTraces trims persisted delivery_traces to the retention cap (default DefaultMaxDeliveryTraces = 100).
func (e *Engine) PruneTraces(ctx context.Context) error {
	if e == nil || e.traces == nil {
		return nil
	}
	type tracePruner interface {
		Prune(context.Context) error
	}
	if p, ok := e.traces.(tracePruner); ok {
		return p.Prune(ctx)
	}
	return nil
}

// RecordTrace persists a delivery trace (e.g. from external transcoding flows) and invokes OnTrace.
func (e *Engine) RecordTrace(ctx context.Context, trace DeliveryTrace) error {
	if strings.TrimSpace(trace.CreatedAt) == "" {
		trace.CreatedAt = e.now().Format(time.RFC3339Nano)
	}
	trace = normalizeTrace(trace)
	err := e.traces.Record(ctx, trace)
	if e.onTrace != nil {
		e.onTrace(ctx, trace)
	}
	return err
}

func (e *Engine) recordTraceBestEffort(ctx context.Context, req DeliveryRequest, decision, fallbackReason string, upstreamStatus int, started time.Time) {
	recCtx := ctx
	if recCtx == nil || recCtx.Err() != nil {
		// R-G07: never record with an unbounded background context — a hung
		// trace write must not leak goroutines past the 3s deadline.
		var cancel context.CancelFunc
		recCtx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}
	latency := time.Since(started).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	_ = e.RecordTrace(recCtx, DeliveryTrace{
		WorkID:         req.WorkID,
		SourceID:       req.SourceID,
		TargetRef:      req.TargetRef,
		ClientName:     req.ClientName,
		Decision:       decision,
		FallbackReason: fallbackReason,
		UpstreamStatus: upstreamStatus,
		LatencyMs:      latency,
		CreatedAt:      e.now().Format(time.RFC3339Nano),
	})
}

// DeliverLocal serves a local media file with Range (206) / HEAD / ETag / ModTime semantics
// without recording direct local stream traces into delivery_traces.
func (e *Engine) DeliverLocal(_ context.Context, w http.ResponseWriter, r *http.Request, req DeliveryRequest, filePath string) error {
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath == "" {
		return fmt.Errorf("local file path empty: %w", os.ErrNotExist)
	}

	f, err := os.Open(cleanPath)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return fmt.Errorf("local media unavailable: %w", os.ErrNotExist)
	}

	container := strings.TrimSpace(req.Container)
	if container == "" {
		container = strings.TrimPrefix(filepath.Ext(cleanPath), ".")
	}
	if ct := ContentTypeForContainer(container); ct != "" {
		w.Header().Set("Content-Type", ct)
	}

	http.ServeContent(w, r, filepath.Base(cleanPath), info.ModTime(), f)
	return nil
}

// DeliverVirtual resolves a virtual cloud MediaSource with singleflight coalescing,
// pre-expiry proactive refresh, 302 vs mandatory-proxy routing, and automatic 403 refresh + retry.
func (e *Engine) DeliverVirtual(ctx context.Context, w http.ResponseWriter, r *http.Request, req DeliveryRequest) error {
	started := time.Now()
	if e.getResolver() == nil {
		err := errors.New("stream resolver unavailable")
		e.recordTraceBestEffort(ctx, req, DecisionProxy, "resolver_unavailable", http.StatusBadGateway, started)
		return err
	}
	if strings.TrimSpace(req.ProviderID) == "" || strings.TrimSpace(req.RemoteRef) == "" {
		err := errors.New("provider_id and remote_ref are required for virtual delivery")
		e.recordTraceBestEffort(ctx, req, DecisionProxy, "invalid_virtual_request", http.StatusBadRequest, started)
		return err
	}

	if strings.TrimSpace(req.UserAgent) == "" && r != nil {
		req.UserAgent = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	cacheKey := makeCacheKey(req.ProviderID, req.RemoteRef, req.ClientName, req.UserAgent, req.ForceProxy)
	var recovered403Count int

	for attempt := 0; attempt < e.maxAttempts; attempt++ {
		forceRefresh := attempt > 0
		entry, _, err := e.resolveWithCoalesce(ctx, cacheKey, req, forceRefresh)
		if err != nil {
			redacted := RedactText(err.Error())
			e.recordTraceBestEffort(ctx, req, DecisionProxy, "resolve_failed: "+redacted, http.StatusBadGateway, started)
			return fmt.Errorf("provider %s resolve stream failed: %s", req.ProviderID, redacted)
		}

		if err := e.guard.ValidateHTTPURL(entry.URL); err != nil {
			redacted := RedactText(err.Error())
			decision := DecisionRedirect302
			if req.ForceProxy || entry.Mode == ModeProxy || len(entry.Headers) > 0 {
				decision = DecisionProxy
			}
			e.recordTraceBestEffort(ctx, req, decision, "ssrf_blocked: "+redacted, 0, started)
			return fmt.Errorf("resolved stream URL blocked: %s", redacted)
		}

		mergedHeaders := mergeHeaders(req.Headers, entry.Headers)
		var reasons []string
		mustProxy := false
		if req.ForceProxy {
			mustProxy = true
			reasons = append(reasons, "forced_proxy_caller")
		}
		if len(entry.Headers) > 0 {
			mustProxy = true
			reasons = append(reasons, "forced_proxy_headers")
		} else if len(req.Headers) > 0 {
			mustProxy = true
			reasons = append(reasons, "forced_proxy_request_headers")
		}
		if entry.Mode == ModeProxy {
			mustProxy = true
		}

		if !mustProxy {
			http.Redirect(w, r, entry.URL, http.StatusFound)
			if !req.SkipSuccessTrace {
				e.recordTraceBestEffort(ctx, req, DecisionRedirect302, "", http.StatusFound, started)
			}
			return nil
		}

		if req.UserAgent != "" && !hasHeaderFold(mergedHeaders, "user-agent") {
			if mergedHeaders == nil {
				mergedHeaders = map[string]string{"User-Agent": req.UserAgent}
			} else {
				mergedHeaders["User-Agent"] = req.UserAgent
			}
		}

		upstreamStatus, wroteHeader, proxyErr := e.proxyHTTPStream(ctx, w, r, entry.URL, mergedHeaders, req.IsLive, req.Container, nil)
		if proxyErr == nil {
			if recovered403Count > 0 {
				reasons = append(reasons, fmt.Sprintf("recovered_after_403_refresh_x%d", recovered403Count))
			}
			if !req.SkipSuccessTrace {
				e.recordTraceBestEffort(ctx, req, DecisionProxy, strings.Join(reasons, ";"), upstreamStatus, started)
			}
			return nil
		}

		if upstreamStatus == http.StatusForbidden && !wroteHeader && attempt < e.maxAttempts-1 {
			recovered403Count++
			e.invalidateCacheKey(cacheKey)
			e.recordTraceBestEffort(ctx, req, DecisionProxy, fmt.Sprintf("upstream_403_refresh_attempt_%d", attempt+1), http.StatusForbidden, started)
			continue
		}

		redacted := RedactText(proxyErr.Error())
		failReason := redacted
		if upstreamStatus == http.StatusForbidden && attempt == e.maxAttempts-1 {
			failReason = fmt.Sprintf("upstream_403_retries_exhausted: %s", redacted)
		}
		e.recordTraceBestEffort(ctx, req, DecisionProxy, failReason, upstreamStatus, started)
		return fmt.Errorf("provider %s proxy stream failed (status=%d): %s", req.ProviderID, upstreamStatus, redacted)
	}

	e.recordTraceBestEffort(ctx, req, DecisionProxy, "upstream_403_retries_exhausted", http.StatusForbidden, started)
	return fmt.Errorf("provider %s direct link refresh retries exhausted", req.ProviderID)
}

// DeliverRemoteStream delivers a remote HTTP media URL or LiveTV infinite stream through
// the exact same SSRF guard, header allowlist, proxy engine, and delivery_traces store.
func (e *Engine) DeliverRemoteStream(ctx context.Context, w http.ResponseWriter, r *http.Request, req DeliveryRequest, targetURL string, headers map[string]string, proxyMode string) error {
	started := time.Now()
	trimmedURL := strings.TrimSpace(targetURL)

	var valErr error
	if req.IsLive {
		valErr = e.guard.ValidateStreamURL(trimmedURL)
	} else {
		valErr = e.guard.ValidateHTTPURL(trimmedURL)
	}
	if valErr != nil {
		redacted := RedactText(valErr.Error())
		decision := DecisionRedirect302
		if strings.EqualFold(strings.TrimSpace(proxyMode), ModeProxy) || req.ForceProxy {
			decision = DecisionProxy
		}
		e.recordTraceBestEffort(ctx, req, decision, "ssrf_blocked: "+redacted, 0, started)
		return fmt.Errorf("remote stream URL blocked: %s", redacted)
	}

	lowerURL := strings.ToLower(trimmedURL)
	isHTTP := strings.HasPrefix(lowerURL, "http://") || strings.HasPrefix(lowerURL, "https://")
	if !isHTTP {
		// Non-HTTP live protocols (rtmp/rtsp/rtp/udp) are handed to client players via 302 redirect.
		http.Redirect(w, r, trimmedURL, http.StatusFound)
		e.recordTraceBestEffort(ctx, req, DecisionRedirect302, "", http.StatusFound, started)
		return nil
	}

	if strings.TrimSpace(req.UserAgent) == "" && r != nil {
		req.UserAgent = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	mergedHeaders := mergeHeaders(req.Headers, headers)
	mode := strings.ToLower(strings.TrimSpace(proxyMode))
	mustProxy := mode == ModeProxy || req.ForceProxy || len(mergedHeaders) > 0

	if !mustProxy {
		http.Redirect(w, r, trimmedURL, http.StatusFound)
		if !req.SkipSuccessTrace {
			e.recordTraceBestEffort(ctx, req, DecisionRedirect302, "", http.StatusFound, started)
		}
		return nil
	}
	if req.UserAgent != "" && !hasHeaderFold(mergedHeaders, "user-agent") {
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{"User-Agent": req.UserAgent}
		} else {
			mergedHeaders["User-Agent"] = req.UserAgent
		}
	}

	var reasons []string
	if mode != ModeProxy && req.ForceProxy {
		reasons = append(reasons, "forced_proxy_caller")
	}
	if mode != ModeProxy && len(mergedHeaders) > 0 {
		reasons = append(reasons, "forced_proxy_headers")
	}

	upstreamStatus, _, proxyErr := e.proxyHTTPStream(ctx, w, r, trimmedURL, mergedHeaders, req.IsLive, req.Container, req.M3U8URLRewriter)
	if proxyErr != nil {
		redacted := RedactText(proxyErr.Error())
		e.recordTraceBestEffort(ctx, req, DecisionProxy, redacted, upstreamStatus, started)
		return fmt.Errorf("remote stream proxy failed (status=%d): %s", upstreamStatus, redacted)
	}

	if !req.SkipSuccessTrace {
		e.recordTraceBestEffort(ctx, req, DecisionProxy, strings.Join(reasons, ";"), upstreamStatus, started)
	}
	return nil
}

// ResolveTranscodeInput validates a remote HTTP URL or resolves a virtual stream into a safe
// FFmpeg input URL, rejecting sources that require non-forwardable custom headers.
func (e *Engine) ResolveTranscodeInput(ctx context.Context, req DeliveryRequest, remoteURL string) (string, error) {
	if trimmed := strings.TrimSpace(remoteURL); trimmed != "" {
		if err := e.guard.ValidateHTTPURL(trimmed); err != nil {
			return "", err
		}
		return trimmed, nil
	}
	if strings.TrimSpace(req.ProviderID) == "" || strings.TrimSpace(req.RemoteRef) == "" {
		return "", errors.New("provider_id and remote_ref required")
	}
	if e.getResolver() == nil {
		return "", errors.New("stream resolver unavailable")
	}
	cacheKey := makeCacheKey(req.ProviderID, req.RemoteRef, req.ClientName, req.UserAgent, req.ForceProxy)
	entry, _, err := e.resolveWithCoalesce(ctx, cacheKey, req, false)
	if err != nil {
		return "", err
	}
	if err := e.guard.ValidateHTTPURL(entry.URL); err != nil {
		return "", err
	}
	if len(entry.Headers) > 0 {
		return "", errors.New("virtual source requires custom headers and cannot be passed directly to ffmpeg")
	}
	return entry.URL, nil
}

// ResolveProxyTranscodeInput validates or resolves a remote/virtual source for FFmpeg/FFprobe.
// When the source is virtual or requires custom headers / User-Agent binding, it returns an internal
// 127.0.0.1 loopback URL backed by this Engine so FFmpeg/FFprobe inherit headers, User-Agent,
// SSRF protection, and automatic 403 link refresh without exposing secrets in CLI arguments.
func (e *Engine) ResolveProxyTranscodeInput(ctx context.Context, req DeliveryRequest, remoteURL string) (string, error) {
	if trimmed := strings.TrimSpace(remoteURL); trimmed != "" {
		if err := e.guard.ValidateHTTPURL(trimmed); err != nil {
			return "", err
		}
		if len(req.Headers) == 0 && strings.TrimSpace(req.UserAgent) == "" {
			return trimmed, nil
		}
		proxyReq := req
		proxyReq.ForceProxy = true
		proxyReq.SkipSuccessTrace = true
		proxyReq.Headers = cloneHeaders(req.Headers)
		return e.registerTranscodeLoopback(proxyReq, trimmed)
	}
	if strings.TrimSpace(req.ProviderID) == "" || strings.TrimSpace(req.RemoteRef) == "" {
		return "", errors.New("provider_id and remote_ref required")
	}
	if e.getResolver() == nil {
		return "", errors.New("stream resolver unavailable")
	}
	proxyReq := req
	proxyReq.ForceProxy = true
	proxyReq.SkipSuccessTrace = true
	proxyReq.UserAgent = strings.TrimSpace(req.UserAgent)
	proxyReq.Headers = cloneHeaders(req.Headers)
	cacheKey := makeCacheKey(proxyReq.ProviderID, proxyReq.RemoteRef, proxyReq.ClientName, proxyReq.UserAgent, true)
	entry, _, err := e.resolveWithCoalesce(ctx, cacheKey, proxyReq, false)
	if err != nil {
		return "", err
	}
	if err := e.guard.ValidateHTTPURL(entry.URL); err != nil {
		return "", err
	}
	return e.registerTranscodeLoopback(proxyReq, "")
}

const transcodeLoopbackTTL = 6 * time.Hour

func (e *Engine) registerTranscodeLoopback(req DeliveryRequest, remoteURL string) (string, error) {
	baseURL, err := e.ensureTranscodeLoopback()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, e.tcSecret[:])
	_, _ = fmt.Fprintf(mac, "%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		req.ProviderID, req.RemoteRef, req.ClientName, req.UserAgent, remoteURL, req.Container)
	token := hex.EncodeToString(mac.Sum(nil))[:24]

	now := e.now()
	e.tcMu.Lock()
	if e.tcEntries == nil {
		e.tcEntries = make(map[string]*transcodeInputEntry)
	}
	for k, v := range e.tcEntries {
		if now.Sub(v.createdAt) > transcodeLoopbackTTL {
			delete(e.tcEntries, k)
		}
	}
	if len(e.tcEntries) >= 256 {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range e.tcEntries {
			if oldestKey == "" || v.createdAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.createdAt
			}
		}
		if oldestKey != "" {
			delete(e.tcEntries, oldestKey)
		}
	}
	e.tcEntries[token] = &transcodeInputEntry{
		req:       req,
		remoteURL: remoteURL,
		createdAt: now,
	}
	e.tcMu.Unlock()

	return baseURL + "/t/" + token + "/" + sanitizeMediaFilename(req.Container), nil
}

func (e *Engine) ensureTranscodeLoopback() (string, error) {
	e.tcMu.Lock()
	defer e.tcMu.Unlock()
	if e.tcBaseURL != "" {
		return e.tcBaseURL, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("start transcode loopback listener: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/t/", e.handleTranscodeLoopback)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	e.tcServer = srv
	e.tcBaseURL = "http://" + ln.Addr().String()
	go func() {
		_ = srv.Serve(ln)
	}()
	return e.tcBaseURL, nil
}

func (e *Engine) handleTranscodeLoopback(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/t/")
	token := rest
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		token = rest[:idx]
	}
	if token == "" {
		http.NotFound(w, r)
		return
	}
	e.tcMu.Lock()
	ent := e.tcEntries[token]
	if ent != nil && e.now().Sub(ent.createdAt) > transcodeLoopbackTTL {
		delete(e.tcEntries, token)
		ent = nil
	}
	e.tcMu.Unlock()
	if ent == nil {
		http.NotFound(w, r)
		return
	}

	req := ent.req
	req.ForceProxy = true
	req.SkipSuccessTrace = true
	req.Headers = cloneHeaders(ent.req.Headers)
	if ent.remoteURL != "" {
		if err := e.DeliverRemoteStream(r.Context(), w, r, req, ent.remoteURL, nil, ModeProxy); err != nil {
			http.Error(w, "upstream transcode input failed", http.StatusBadGateway)
		}
		return
	}
	if err := e.DeliverVirtual(r.Context(), w, r, req); err != nil {
		http.Error(w, "virtual transcode input failed", http.StatusBadGateway)
	}
}

func sanitizeMediaFilename(container string) string {
	ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(container), "."))
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			ext = ""
			break
		}
	}
	if ext == "" || ext == "strm" {
		return "media"
	}
	return "media." + ext
}

// GuardProxyURL reports the outbound proxy URL configured on this engine's
// SSRF guard (empty when none). Diagnostics accessor (R-G11).
func (e *Engine) GuardProxyURL() string {
	if e == nil || e.guard == nil {
		return ""
	}
	return e.guard.GuardProxyURL()
}

func (e *Engine) resolveWithCoalesce(ctx context.Context, cacheKey string, req DeliveryRequest, forceRefresh bool) (*cachedEntry, resolveMeta, error) {
	now := e.now()
	var staleFallback *cachedEntry

	if !forceRefresh {
		if entry, ok := e.getCachedEntry(cacheKey); ok && now.Before(entry.ExpiresAt) {
			remaining := entry.ExpiresAt.Sub(now)
			window := e.effectiveRefreshWindow(entry.TTL)
			if remaining > window {
				return entry, resolveMeta{CacheHit: true}, nil
			}
			// Entry is still valid but within the pre-expiry window: proactively refresh via singleflight.
			staleFallback = entry
		}
	}

	e.sfMu.Lock()
	if f, inFlight := e.flights[cacheKey]; inFlight && (!forceRefresh || f.forceRefresh) {
		e.sfMu.Unlock()
		// R-G11: wait for the in-flight resolve while observing our own
		// context. A plain wg.Wait() kept cancelled clients blocked in
		// goroutines until the upstream resolve finished.
		waitDone := make(chan struct{})
		go func() {
			f.wg.Wait()
			close(waitDone)
		}()
		select {
		case <-ctx.Done():
			return nil, resolveMeta{}, ctx.Err()
		case <-waitDone:
		}
		if f.err != nil && staleFallback != nil && e.now().Before(staleFallback.ExpiresAt) {
			return staleFallback, resolveMeta{CacheHit: true, UsedStaleFallback: true}, nil
		}
		return f.entry, resolveMeta{ProactiveRefreshed: staleFallback != nil && f.err == nil}, f.err
	}
	f := &resolveFlight{forceRefresh: forceRefresh}
	f.wg.Add(1)
	e.flights[cacheKey] = f
	e.sfMu.Unlock()

	defer func() {
		f.wg.Done()
		e.sfMu.Lock()
		if e.flights[cacheKey] == f {
			delete(e.flights, cacheKey)
		}
		e.sfMu.Unlock()
	}()

	resolver := e.getResolver()
	if resolver == nil {
		f.err = errors.New("stream resolver unavailable")
		return nil, resolveMeta{}, f.err
	}

	callCtx, cancel := context.WithTimeout(ctx, e.resolveTimeout())
	defer cancel()

	var extra map[string]string
	if req.ForceProxy {
		extra = map[string]string{"preferred_mode": ModeProxy}
	}
	resp, err := resolver.ResolveStream(callCtx, ResolveRequest{
		ProviderID: req.ProviderID,
		RemoteRef:  req.RemoteRef,
		ClientName: req.ClientName,
		ClientIP:   req.ClientIP,
		UserAgent:  strings.TrimSpace(req.UserAgent),
		Extra:      extra,
	})
	if err != nil {
		f.err = err
		if staleFallback != nil && e.now().Before(staleFallback.ExpiresAt) {
			return staleFallback, resolveMeta{CacheHit: true, UsedStaleFallback: true}, nil
		}
		return nil, resolveMeta{}, err
	}
	if resp == nil || strings.TrimSpace(resp.URL) == "" {
		f.err = errors.New("resolver returned empty stream URL")
		if staleFallback != nil && e.now().Before(staleFallback.ExpiresAt) {
			return staleFallback, resolveMeta{CacheHit: true, UsedStaleFallback: true}, nil
		}
		return nil, resolveMeta{}, f.err
	}

	resolvedAt := e.now()
	maxTTL := e.maxLinkTTL()
	exp := resolvedAt.Add(maxTTL)
	if !resp.ExpiresAt.IsZero() {
		pluginExp := resp.ExpiresAt.UTC()
		if pluginExp.Before(exp) {
			exp = pluginExp
		}
	}
	if !exp.After(resolvedAt) {
		exp = resolvedAt.Add(30 * time.Second)
	}
	ttl := exp.Sub(resolvedAt)

	mode := strings.ToLower(strings.TrimSpace(resp.Mode))
	if mode != ModeProxy {
		mode = ModeRedirect
	}
	if len(resp.Headers) > 0 {
		mode = ModeProxy
	}
	kind := strings.ToLower(strings.TrimSpace(resp.Kind))
	if kind != KindTranscoded {
		kind = KindOriginal
	}

	entry := &cachedEntry{
		ProviderID: req.ProviderID,
		RemoteRef:  req.RemoteRef,
		ClientName: req.ClientName,
		URL:        strings.TrimSpace(resp.URL),
		Headers:    cloneHeaders(resp.Headers),
		Mode:       mode,
		Kind:       kind,
		ExpiresAt:  exp,
		UpdatedAt:  resolvedAt,
		TTL:        ttl,
	}
	e.setCachedEntry(cacheKey, entry)
	f.entry = entry
	return entry, resolveMeta{ProactiveRefreshed: staleFallback != nil}, nil
}

func (e *Engine) effectiveRefreshWindow(ttl time.Duration) time.Duration {
	if e.preExpiryWindow <= 0 {
		return 0
	}
	if ttl > 0 {
		half := ttl / 2
		if e.preExpiryWindow > half {
			return half
		}
	}
	return e.preExpiryWindow
}

// maxDeliveryCacheEntries bounds the in-memory direct-link cache (R-M16).
// Keys embed the client UA, so an unbounded map grows without limit across
// heterogeneous clients; entries are small (~1KB) so a cap keeps the
// resident footprint well under a megabyte.
const maxDeliveryCacheEntries = 1024

func (e *Engine) getCachedEntry(cacheKey string) (*cachedEntry, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry, ok := e.cache[cacheKey]
	if !ok || entry == nil {
		return nil, false
	}
	if elem := e.cacheElem[cacheKey]; elem != nil {
		e.cacheLRU.MoveToFront(elem)
	}
	return &cachedEntry{
		ProviderID: entry.ProviderID,
		RemoteRef:  entry.RemoteRef,
		ClientName: entry.ClientName,
		URL:        entry.URL,
		Headers:    cloneHeaders(entry.Headers),
		Mode:       entry.Mode,
		Kind:       entry.Kind,
		ExpiresAt:  entry.ExpiresAt,
		UpdatedAt:  entry.UpdatedAt,
		TTL:        entry.TTL,
	}, true
}

func (e *Engine) setCachedEntry(cacheKey string, entry *cachedEntry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.cache[cacheKey]; !exists && len(e.cache) >= maxDeliveryCacheEntries {
		// R-M16: evict least-recently-used entries to stay bounded.
		for e.cacheLRU.Len() > 0 && len(e.cache) >= maxDeliveryCacheEntries {
			back := e.cacheLRU.Back()
			if back == nil {
				break
			}
			key := back.Value.(string)
			e.cacheLRU.Remove(back)
			delete(e.cacheElem, key)
			delete(e.cache, key)
		}
	}
	e.cache[cacheKey] = &cachedEntry{
		ProviderID: entry.ProviderID,
		RemoteRef:  entry.RemoteRef,
		ClientName: entry.ClientName,
		URL:        entry.URL,
		Headers:    cloneHeaders(entry.Headers),
		Mode:       entry.Mode,
		Kind:       entry.Kind,
		ExpiresAt:  entry.ExpiresAt,
		UpdatedAt:  entry.UpdatedAt,
		TTL:        entry.TTL,
	}
	if elem, exists := e.cacheElem[cacheKey]; exists {
		e.cacheLRU.MoveToFront(elem)
		elem.Value = cacheKey
	} else {
		e.cacheElem[cacheKey] = e.cacheLRU.PushFront(cacheKey)
	}
}

func (e *Engine) proxyHTTPStream(ctx context.Context, w http.ResponseWriter, r *http.Request, targetURL string, headers map[string]string, isLive bool, containerHint string, m3u8Rewriter func(string) string) (int, bool, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	upCtx, cancelUp := context.WithCancel(ctx)
	defer cancelUp()

	upReq, err := http.NewRequestWithContext(upCtx, method, targetURL, nil)
	if err != nil {
		return 0, false, err
	}
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	// Forward ONLY allowlisted upstream request headers (prevents hop-by-hop / header injection).
	// Credential headers (Cookie/Authorization/Referer) are only forwarded to the declared
	// credential origin host; cross-host HLS segments must never receive channel credentials (R-G02).
	credOrigin := ""
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), CredentialOriginHeader) {
			credOrigin = strings.TrimSpace(v)
			break
		}
	}
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch lk {
		case "cookie", "authorization", "referer":
			if credOrigin != "" && !SameHTTPOrigin(credOrigin, targetURL) {
				continue
			}
			upReq.Header.Set(k, v)
		case "user-agent":
			upReq.Header.Set(k, v)
		}
	}

	client := e.httpCli
	if isLive && e.liveHTTPCli != nil {
		client = e.liveHTTPCli
	}
	resp, err := client.Do(upReq)
	if err != nil {
		return http.StatusBadGateway, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return http.StatusForbidden, false, errors.New("upstream returned 403 Forbidden")
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, false, fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}

	ct := resp.Header.Get("Content-Type")
	if isLive && method != http.MethodHead {
		firstBuf := make([]byte, 4096)
		var firstTimedOut atomic.Bool
		firstTimer := time.AfterFunc(e.liveFirstByteTimeout, func() {
			firstTimedOut.Store(true)
			cancelUp()
		})
		n, rErr := resp.Body.Read(firstBuf)
		firstTimer.Stop()

		if firstTimedOut.Load() && n == 0 {
			return http.StatusGatewayTimeout, false, errors.New("live stream timed out waiting for first byte")
		}
		if n == 0 {
			if rErr != nil && !errors.Is(rErr, io.EOF) {
				return http.StatusBadGateway, false, rErr
			}
			return http.StatusBadGateway, false, errors.New("live stream returned empty body")
		}
		peek := firstBuf[:n]
		if looksLikeHTML(ct, peek) {
			return http.StatusBadGateway, false, errors.New("live stream returned HTML page instead of media")
		}

		if isM3U8Content(ct, targetURL, peek) {
			body := append([]byte(nil), peek...)
			if rErr == nil {
				var restTimedOut atomic.Bool
				restTimer := time.AfterFunc(e.liveFirstByteTimeout, func() {
					restTimedOut.Store(true)
					cancelUp()
				})
				rest, restErr := io.ReadAll(io.LimitReader(resp.Body, int64(maxM3U8Bytes-len(body))))
				restTimer.Stop()
				if restTimedOut.Load() {
					return http.StatusGatewayTimeout, false, errors.New("live M3U8 playlist timed out")
				}
				if restErr != nil {
					return resp.StatusCode, false, restErr
				}
				body = append(body, rest...)
			} else if !errors.Is(rErr, io.EOF) {
				return resp.StatusCode, false, rErr
			}

			trimmedBody := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xEF\xBB\xBF")))
			if !bytes.HasPrefix(trimmedBody, []byte("#EXTM3U")) && !bytes.Contains(trimmedBody, []byte("#EXTM3U")) {
				return http.StatusBadGateway, false, errors.New("invalid M3U8 playlist")
			}

			baseURL := resp.Request.URL
			rewritten := rewriteM3U8Playlist(body, baseURL, m3u8Rewriter)
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			} else {
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-YiJie-Stream-Format", "hls")
			w.WriteHeader(resp.StatusCode)
			_, wErr := w.Write(rewritten)
			return resp.StatusCode, true, wErr
		}

		streamFmt := sniffLiveStreamFormat(ct, targetURL, peek)
		copySafeStreamHeaders(w, resp)
		curCT := strings.ToLower(strings.TrimSpace(w.Header().Get("Content-Type")))
		if curCT == "" || curCT == "application/octet-stream" {
			switch streamFmt {
			case "mpegts":
				w.Header().Set("Content-Type", "video/mp2t")
			case "flv":
				w.Header().Set("Content-Type", "video/x-flv")
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-YiJie-Stream-Format", streamFmt)
		w.WriteHeader(resp.StatusCode)

		flusher, canFlush := w.(http.Flusher)
		if _, wErr := w.Write(peek); wErr != nil {
			return resp.StatusCode, true, wErr
		}
		if canFlush {
			flusher.Flush()
		}
		if errors.Is(rErr, io.EOF) {
			return resp.StatusCode, true, nil
		}
		if rErr != nil {
			return resp.StatusCode, true, rErr
		}

		buf := make([]byte, 32*1024)
		for {
			var idleTimedOut atomic.Bool
			idleTimer := time.AfterFunc(e.liveReadIdleTimeout, func() {
				idleTimedOut.Store(true)
				cancelUp()
			})
			rn, readErr := resp.Body.Read(buf)
			idleTimer.Stop()
			if rn > 0 {
				if _, wErr := w.Write(buf[:rn]); wErr != nil {
					return resp.StatusCode, true, wErr
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					return resp.StatusCode, true, nil
				}
				if idleTimedOut.Load() {
					return resp.StatusCode, true, errors.New("live stream read idle timeout")
				}
				return resp.StatusCode, true, readErr
			}
		}
	}

	copySafeStreamHeaders(w, resp)
	if !isLive && containerHint != "" {
		curCT := strings.ToLower(strings.TrimSpace(w.Header().Get("Content-Type")))
		if curCT == "" || curCT == "application/octet-stream" {
			if ctHint := ContentTypeForContainer(containerHint); ctHint != "" {
				w.Header().Set("Content-Type", ctHint)
			}
		}
	}
	if isLive {
		w.Header().Set("Cache-Control", "no-store")
		if fmtHint := DetectStreamFormatFromURL(targetURL); fmtHint != "auto" {
			w.Header().Set("X-YiJie-Stream-Format", fmtHint)
		} else if strings.Contains(strings.ToLower(ct), "mpegurl") {
			w.Header().Set("X-YiJie-Stream-Format", "hls")
		} else if strings.Contains(strings.ToLower(ct), "mp2t") {
			w.Header().Set("X-YiJie-Stream-Format", "mpegts")
		} else if strings.Contains(strings.ToLower(ct), "x-flv") {
			w.Header().Set("X-YiJie-Stream-Format", "flv")
		}
	}
	w.WriteHeader(resp.StatusCode)
	if method == http.MethodHead {
		return resp.StatusCode, true, nil
	}

	_, copyErr := io.Copy(w, resp.Body)
	return resp.StatusCode, true, copyErr
}

func copySafeStreamHeaders(w http.ResponseWriter, resp *http.Response) {
	// Copy ONLY safe content headers to client; NEVER leak Set-Cookie, Location, or upstream tokens.
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
}

// DetectStreamFormatFromURL infers a stream container hint from URL path extension.
func DetectStreamFormatFromURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "auto"
	}
	p := trimmed
	if u, err := url.Parse(trimmed); err == nil && u.Path != "" {
		p = u.Path
	} else {
		if idx := strings.IndexAny(p, "?#"); idx >= 0 {
			p = p[:idx]
		}
	}
	lower := strings.ToLower(strings.TrimSpace(p))
	switch {
	case strings.HasSuffix(lower, ".m3u8"), strings.HasSuffix(lower, ".m3u"):
		return "hls"
	case strings.HasSuffix(lower, ".ts"), strings.HasSuffix(lower, ".m2ts"):
		return "mpegts"
	case strings.HasSuffix(lower, ".flv"):
		return "flv"
	default:
		return "auto"
	}
}

func looksLikeHTML(ct string, peek []byte) bool {
	if strings.Contains(strings.ToLower(ct), "text/html") {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(string(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))))
	return strings.HasPrefix(trimmed, "<!doctype html") ||
		strings.HasPrefix(trimmed, "<html") ||
		strings.HasPrefix(trimmed, "<head") ||
		strings.HasPrefix(trimmed, "<body")
}

func isM3U8Content(ct, targetURL string, peek []byte) bool {
	if strings.Contains(strings.ToLower(ct), "mpegurl") || DetectStreamFormatFromURL(targetURL) == "hls" {
		return true
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xEF\xBB\xBF")))
	return bytes.HasPrefix(trimmed, []byte("#EXTM3U"))
}

func sniffLiveStreamFormat(ct, targetURL string, peek []byte) string {
	lowerCT := strings.ToLower(ct)
	urlFmt := DetectStreamFormatFromURL(targetURL)
	if len(peek) > 0 && peek[0] == 0x47 {
		if len(peek) < 189 || peek[188] == 0x47 || strings.Contains(lowerCT, "mp2t") || urlFmt == "mpegts" {
			return "mpegts"
		}
	}
	if strings.Contains(lowerCT, "video/mp2t") || urlFmt == "mpegts" {
		return "mpegts"
	}
	if bytes.HasPrefix(peek, []byte("FLV\x01")) || strings.Contains(lowerCT, "x-flv") || urlFmt == "flv" {
		return "flv"
	}
	return "raw"
}

func rewriteM3U8Playlist(raw []byte, base *url.URL, rewriter func(string) string) []byte {
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), maxM3U8Bytes)
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if strings.HasPrefix(trimmed, "#") {
				line = rewriteM3U8TagURI(line, base, rewriter)
			} else {
				abs := resolvePlaylistURL(trimmed, base)
				if rewriter != nil {
					line = rewriter(abs)
				} else if u, err := url.Parse(trimmed); err == nil && !u.IsAbs() {
					line = abs
				}
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func rewriteM3U8TagURI(line string, base *url.URL, rewriter func(string) string) string {
	idx := strings.Index(line, `URI="`)
	if idx < 0 {
		return line
	}
	start := idx + len(`URI="`)
	endRel := strings.IndexByte(line[start:], '"')
	if endRel <= 0 {
		return line
	}
	rawURI := strings.TrimSpace(line[start : start+endRel])
	if rawURI == "" {
		return line
	}
	abs := resolvePlaylistURL(rawURI, base)
	replacement := rawURI
	if rewriter != nil {
		replacement = rewriter(abs)
	} else if u, err := url.Parse(rawURI); err == nil && !u.IsAbs() {
		replacement = abs
	}
	if replacement == rawURI {
		return line
	}
	return line[:start] + replacement + line[start+endRel:]
}

func resolvePlaylistURL(rawRef string, base *url.URL) string {
	if base == nil {
		return rawRef
	}
	u, err := url.Parse(rawRef)
	if err != nil {
		return rawRef
	}
	if u.IsAbs() {
		return rawRef
	}
	return base.ResolveReference(u).String()
}

// ContentTypeForContainer returns a standard MIME type for common media containers.
func ContentTypeForContainer(container string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(container), ".")) {
	case "mp4", "m4v":
		return "video/mp4"
	case "mkv":
		return "video/x-matroska"
	case "webm":
		return "video/webm"
	case "mov":
		return "video/quicktime"
	case "avi":
		return "video/x-msvideo"
	case "ts", "m2ts":
		return "video/mp2t"
	case "flv":
		return "video/x-flv"
	case "m3u8":
		return "application/vnd.apple.mpegurl"
	case "mp3":
		return "audio/mpeg"
	case "flac":
		return "audio/flac"
	default:
		return ""
	}
}

func makeCacheKeyPrefix(providerID, remoteRef, clientName string) string {
	return providerID + "\x00" + remoteRef + "\x00" + clientName
}

func makeCacheKey(providerID, remoteRef, clientName, userAgent string, forceProxy bool) string {
	modeMarker := "auto"
	if forceProxy {
		modeMarker = "proxy"
	}
	return makeCacheKeyPrefix(providerID, remoteRef, clientName) + "\x00" + strings.TrimSpace(userAgent) + "\x00" + modeMarker
}

func hasHeaderFold(headers map[string]string, name string) bool {
	for k := range headers {
		if strings.EqualFold(strings.TrimSpace(k), name) {
			return true
		}
	}
	return false
}

func cloneHeaders(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	return maps.Clone(in)
}

func mergeHeaders(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytes       int64
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusCaptureWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}
