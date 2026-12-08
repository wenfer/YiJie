package delivery

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultResolveTimeout         = 10 * time.Second
	defaultMaxLinkTTL             = 1 * time.Hour
	defaultPreExpiryRefreshWindow = 60 * time.Second
	defaultMaxVirtualAttempts     = 3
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
	guard    *Guard
	httpCli  *http.Client
	traces   TraceStore
	resolver StreamResolver

	resolveTimeoutFn func() time.Duration
	maxLinkTTLFn     func() time.Duration
	preExpiryWindow  time.Duration
	maxAttempts      int
	nowFn            func() time.Time
	onTrace          func(context.Context, DeliveryTrace)

	mu       sync.RWMutex
	cache    map[string]*cachedEntry
	sfMu     sync.Mutex
	flights  map[string]*resolveFlight
	resMu    sync.RWMutex
	clockMu  sync.RWMutex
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
	return &Engine{
		guard:            guard,
		httpCli:          guard.HTTPClient(0), // No total Client.Timeout so long movies & infinite live streams never cut off.
		traces:           traces,
		resolver:         opts.Resolver,
		resolveTimeoutFn: opts.ResolveTimeout,
		maxLinkTTLFn:     opts.MaxLinkTTL,
		preExpiryWindow:  preExpiry,
		maxAttempts:      maxAttempts,
		nowFn:            nowFn,
		onTrace:          opts.OnTrace,
		cache:            make(map[string]*cachedEntry),
		flights:          make(map[string]*resolveFlight),
	}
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

// InvalidateCache removes a cached direct link entry for the given provider/ref/client tuple.
func (e *Engine) InvalidateCache(providerID, remoteRef, clientName string) {
	key := makeCacheKey(providerID, remoteRef, clientName)
	e.mu.Lock()
	delete(e.cache, key)
	e.mu.Unlock()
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
	e.mu.Unlock()
	return n
}

// ListTraces queries recorded delivery traces for Console one-click playback diagnostics.
func (e *Engine) ListTraces(ctx context.Context, filter TraceFilter) ([]DeliveryTrace, error) {
	return e.traces.List(ctx, filter)
}

// PruneTraces trims persisted delivery_traces to the retention cap (default DefaultMaxDeliveryTraces = 5).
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
		recCtx = context.Background()
	}
	latency := time.Since(started).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	_ = e.RecordTrace(recCtx, DeliveryTrace{
		WorkID:         req.WorkID,
		SourceID:       req.SourceID,
		ClientName:     req.ClientName,
		Decision:       decision,
		FallbackReason: fallbackReason,
		UpstreamStatus: upstreamStatus,
		LatencyMs:      latency,
		CreatedAt:      e.now().Format(time.RFC3339Nano),
	})
}

// DeliverLocal serves a local media file with Range (206) / HEAD / ETag / ModTime semantics
// and records a structured direct-delivery trace.
func (e *Engine) DeliverLocal(ctx context.Context, w http.ResponseWriter, r *http.Request, req DeliveryRequest, filePath string) error {
	started := time.Now()
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath == "" {
		err := fmt.Errorf("local file path empty: %w", os.ErrNotExist)
		e.recordTraceBestEffort(ctx, req, DecisionDirect, "local_path_empty", http.StatusNotFound, started)
		return err
	}

	f, err := os.Open(cleanPath)
	if err != nil {
		status := http.StatusInternalServerError
		reason := "local_open_failed"
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
			reason = "local_file_not_found"
		} else if errors.Is(err, os.ErrPermission) {
			status = http.StatusForbidden
			reason = "local_file_permission_denied"
		}
		e.recordTraceBestEffort(ctx, req, DecisionDirect, reason, status, started)
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		e.recordTraceBestEffort(ctx, req, DecisionDirect, "local_file_not_found", http.StatusNotFound, started)
		return fmt.Errorf("local media unavailable: %w", os.ErrNotExist)
	}

	container := strings.TrimSpace(req.Container)
	if container == "" {
		container = strings.TrimPrefix(filepath.Ext(cleanPath), ".")
	}
	if ct := ContentTypeForContainer(container); ct != "" {
		w.Header().Set("Content-Type", ct)
	}

	sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	http.ServeContent(sw, r, filepath.Base(cleanPath), info.ModTime(), f)

	fallback := ""
	if sw.status >= 400 {
		fallback = fmt.Sprintf("http_status_%d", sw.status)
	}
	e.recordTraceBestEffort(ctx, req, DecisionDirect, fallback, sw.status, started)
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

	cacheKey := makeCacheKey(req.ProviderID, req.RemoteRef, req.ClientName)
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
			e.recordTraceBestEffort(ctx, req, DecisionRedirect302, "", http.StatusFound, started)
			return nil
		}

		upstreamStatus, wroteHeader, proxyErr := e.proxyHTTPStream(ctx, w, r, entry.URL, mergedHeaders, req.IsLive)
		if proxyErr == nil {
			if recovered403Count > 0 {
				reasons = append(reasons, fmt.Sprintf("recovered_after_403_refresh_x%d", recovered403Count))
			}
			e.recordTraceBestEffort(ctx, req, DecisionProxy, strings.Join(reasons, ";"), upstreamStatus, started)
			return nil
		}

		if upstreamStatus == http.StatusForbidden && !wroteHeader && attempt < e.maxAttempts-1 {
			recovered403Count++
			e.InvalidateCache(req.ProviderID, req.RemoteRef, req.ClientName)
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

	mergedHeaders := mergeHeaders(req.Headers, headers)
	mode := strings.ToLower(strings.TrimSpace(proxyMode))
	mustProxy := mode == ModeProxy || req.ForceProxy || len(mergedHeaders) > 0

	if !mustProxy {
		http.Redirect(w, r, trimmedURL, http.StatusFound)
		e.recordTraceBestEffort(ctx, req, DecisionRedirect302, "", http.StatusFound, started)
		return nil
	}

	var reasons []string
	if mode != ModeProxy && req.ForceProxy {
		reasons = append(reasons, "forced_proxy_caller")
	}
	if mode != ModeProxy && len(mergedHeaders) > 0 {
		reasons = append(reasons, "forced_proxy_headers")
	}

	upstreamStatus, _, proxyErr := e.proxyHTTPStream(ctx, w, r, trimmedURL, mergedHeaders, req.IsLive)
	if proxyErr != nil {
		redacted := RedactText(proxyErr.Error())
		e.recordTraceBestEffort(ctx, req, DecisionProxy, redacted, upstreamStatus, started)
		return fmt.Errorf("remote stream proxy failed (status=%d): %s", upstreamStatus, redacted)
	}

	e.recordTraceBestEffort(ctx, req, DecisionProxy, strings.Join(reasons, ";"), upstreamStatus, started)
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
	cacheKey := makeCacheKey(req.ProviderID, req.RemoteRef, req.ClientName)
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
		f.wg.Wait()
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

	resp, err := resolver.ResolveStream(callCtx, ResolveRequest{
		ProviderID: req.ProviderID,
		RemoteRef:  req.RemoteRef,
		ClientName: req.ClientName,
		ClientIP:   req.ClientIP,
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

func (e *Engine) getCachedEntry(cacheKey string) (*cachedEntry, bool) {
	e.mu.RLock()
	entry, ok := e.cache[cacheKey]
	e.mu.RUnlock()
	if !ok || entry == nil {
		return nil, false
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
	e.mu.Unlock()
}

func (e *Engine) proxyHTTPStream(ctx context.Context, w http.ResponseWriter, r *http.Request, targetURL string, headers map[string]string, isLive bool) (int, bool, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	upReq, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return 0, false, err
	}
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	// Forward ONLY allowlisted upstream request headers (prevents hop-by-hop / header injection).
	for k, v := range headers {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "cookie", "authorization", "referer", "user-agent":
			upReq.Header.Set(k, v)
		}
	}

	resp, err := e.httpCli.Do(upReq)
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
	isM3U8 := isLive && (strings.Contains(strings.ToLower(ct), "mpegurl") || strings.Contains(strings.ToLower(targetURL), ".m3u8"))
	if isM3U8 && method != http.MethodHead {
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, maxM3U8Bytes))
		if rErr != nil {
			return resp.StatusCode, false, rErr
		}
		baseURL := resp.Request.URL
		rewritten := rewriteM3U8RelativeURLs(body, baseURL)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		}
		w.WriteHeader(resp.StatusCode)
		_, wErr := w.Write(rewritten)
		return resp.StatusCode, true, wErr
	}

	// Copy ONLY safe content headers to client; NEVER leak Set-Cookie, Location, or upstream tokens.
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if method == http.MethodHead {
		return resp.StatusCode, true, nil
	}

	if isLive {
		flusher, canFlush := w.(http.Flusher)
		buf := make([]byte, 32*1024)
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				if _, wErr := w.Write(buf[:n]); wErr != nil {
					return resp.StatusCode, true, wErr
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if rErr != nil {
				if errors.Is(rErr, io.EOF) {
					return resp.StatusCode, true, nil
				}
				return resp.StatusCode, true, rErr
			}
		}
	}

	_, copyErr := io.Copy(w, resp.Body)
	return resp.StatusCode, true, copyErr
}

func rewriteM3U8RelativeURLs(raw []byte, base *url.URL) []byte {
	if base == nil {
		return raw
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if u, err := url.Parse(trimmed); err == nil && !u.IsAbs() {
				line = base.ResolveReference(u).String()
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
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

func makeCacheKey(providerID, remoteRef, clientName string) string {
	return providerID + "\x00" + remoteRef + "\x00" + clientName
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
