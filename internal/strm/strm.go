package strm

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
)

type StrmTask struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	PluginID           string `json:"plugin_id"`
	RemotePath         string `json:"remote_path"`
	TargetLibraryID    string `json:"target_library_id"`
	TargetDir          string `json:"target_dir"`
	CronExpr           string `json:"cron_expr,omitempty"`
	Enabled            bool   `json:"enabled"`
	LastRunAt          string `json:"last_run_at,omitempty"`
	LastStatus         string `json:"last_status,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	LastGeneratedCount int    `json:"last_generated_count"`
	CheckpointCursor   string `json:"checkpoint_cursor,omitempty"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
}

type DirectLinkCacheEntry struct {
	CacheKey  string            `json:"cache_key"`
	PluginID  string            `json:"plugin_id"`
	FileID    string            `json:"file_id"`
	URLMasked string            `json:"url_masked"` // SEC-02: never expose full direct link with query tokens in admin API
	Mode      string            `json:"mode"`
	Kind      string            `json:"kind"`
	ExpiresAt string            `json:"expires_at"`
	Status    string            `json:"status"`
	LastError string            `json:"last_error,omitempty"`
	UpdatedAt string            `json:"updated_at"`
}

type cachedLink struct {
	URL       string
	Headers   map[string]string
	Mode      string
	Kind      string
	ExpiresAt time.Time
}

type flight struct {
	wg  sync.WaitGroup
	val *cachedLink
	err error
}

// Service implements strm direct-link resolution, caching, 302/proxy delivery, and strm generation tasks (D11/D12).
type Service struct {
	db      *sql.DB
	cfg     *config.Manager
	plugins *pluginmgr.Manager
	libSvc  *library.Service
	events  *telemetry.EventStore
	httpCli *http.Client
	now     func() time.Time

	sfMu      sync.Mutex
	flights   map[string]*flight
	taskMu    sync.Mutex
	running   map[string]bool
	lastFired map[string]time.Time
}

func NewService(db *sql.DB, cfg *config.Manager, plugins *pluginmgr.Manager, libSvc *library.Service, events *telemetry.EventStore) *Service {
	s := &Service{
		db:        db,
		cfg:       cfg,
		plugins:   plugins,
		libSvc:    libSvc,
		events:    events,
		now:       func() time.Time { return time.Now().UTC() },
		flights:   make(map[string]*flight),
		running:   make(map[string]bool),
		lastFired: make(map[string]time.Time),
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return s.safeDialContext(ctx, dialer, network, addr)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second, // No total Client.Timeout so long streams aren't cut off at 30s (V0.1-FUNC-04)
	}
	s.httpCli = &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if err := s.validateRemoteURL(req.URL.String()); err != nil {
				return err
			}
			// Strip sensitive headers on cross-host redirects.
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Cookie")
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
	return s
}

func (s *Service) WithClock(fn func() time.Time) { s.now = fn }

// DeliverHTTPStrm validates scheme and redirects 302 to an http(s) strm target (FR-27).
func (s *Service) DeliverHTTPStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error {
	if err := s.validateRemoteURL(targetURL); err != nil {
		return err
	}
	http.Redirect(w, r, targetURL, http.StatusFound)
	return nil
}

// ResolveTranscodeInput validates or resolves http_strm / virtual_strm URLs before passing to ffmpeg (FR-51 / V0.1-SEC-02).
func (s *Service) ResolveTranscodeInput(ctx context.Context, kind, strmTarget, pluginID, fileID, clientName string) (string, error) {
	switch kind {
	case "http_strm":
		if err := s.validateRemoteURL(strmTarget); err != nil {
			return "", err
		}
		return strmTarget, nil
	case "virtual_strm":
		cacheKey := crypto.StableGUID("dlink", pluginID+"|"+fileID+"|"+clientName)
		link, _, err := s.resolveWithCoalesce(ctx, cacheKey, pluginID, fileID, clientName, false)
		if err != nil {
			return "", err
		}
		if err := s.validateRemoteURL(link.URL); err != nil {
			return "", err
		}
		if len(link.Headers) > 0 {
			return "", errors.New("plugin source requires non-forwardable custom headers and cannot be directly read by ffmpeg")
		}
		return link.URL, nil
	default:
		return "", fmt.Errorf("unsupported remote kind %q", kind)
	}
}

// DeliverVirtualStrm resolves a plugin:// virtual strm via TTL cache + singleflight + 302/proxy + 403 retry (FR-28~30 / DEC-03).
func (s *Service) DeliverVirtualStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error {
	cacheKey := crypto.StableGUID("dlink", pluginID+"|"+fileID+"|"+clientName)

	// Up to 3 total attempts: initial + max 2 refreshes on proxy 403 (FR-29 / DEC-03).
	for attempt := 0; attempt < 3; attempt++ {
		forceRefresh := attempt > 0
		link, cacheHit, err := s.resolveWithCoalesce(ctx, cacheKey, pluginID, fileID, clientName, forceRefresh)
		if err != nil {
			if s.events != nil {
				s.events.RecordEvent(ctx, "directlink_resolved", map[string]any{
					"plugin_id": pluginID,
					"cache_hit": cacheHit,
					"refreshed": forceRefresh,
					"success":   false,
				})
			}
			return fmt.Errorf("插件 %s 解析直链失败: %s", pluginID, telemetry.RedactURLsInText(err.Error()))
		}

		if s.events != nil {
			s.events.RecordEvent(ctx, "directlink_resolved", map[string]any{
				"plugin_id": pluginID,
				"cache_hit": cacheHit,
				"refreshed": forceRefresh,
				"mode":      link.Mode,
				"success":   true,
			})
		}

		if err := s.validateRemoteURL(link.URL); err != nil {
			return fmt.Errorf("直链校验失败: %s", telemetry.RedactURLsInText(err.Error()))
		}

		// FR-30: force proxy when mode == "proxy" or required headers cannot be forwarded to client (e.g. Cookie/Authorization).
		mustProxy := link.Mode == "proxy" || len(link.Headers) > 0
		if !mustProxy {
			http.Redirect(w, r, link.URL, http.StatusFound)
			return nil
		}

		upstreamStatus, err := s.proxyStream(ctx, w, r, link)
		if err == nil {
			return nil
		}
		if upstreamStatus == http.StatusForbidden && attempt < 2 {
			// DEC-03 / FR-29: invalidate cache and refresh up to 2 times on proxy 403.
			s.invalidateCache(ctx, cacheKey, "upstream 403, refreshing")
			continue
		}
		return fmt.Errorf("插件 %s 中转取流失败 (status=%d): %s", pluginID, upstreamStatus, telemetry.RedactURLsInText(err.Error()))
	}
	return fmt.Errorf("插件 %s 直链刷新重试耗尽", pluginID)
}

func (s *Service) resolveWithCoalesce(ctx context.Context, cacheKey, pluginID, fileID, clientName string, forceRefresh bool) (*cachedLink, bool, error) {
	if !forceRefresh {
		if c, ok := s.getCachedLink(ctx, cacheKey); ok {
			return c, true, nil
		}
	}

	s.sfMu.Lock()
	if f, inFlight := s.flights[cacheKey]; inFlight && !forceRefresh {
		s.sfMu.Unlock()
		f.wg.Wait()
		return f.val, false, f.err
	}
	f := &flight{}
	f.wg.Add(1)
	s.flights[cacheKey] = f
	s.sfMu.Unlock()

	defer func() {
		f.wg.Done()
		s.sfMu.Lock()
		delete(s.flights, cacheKey)
		s.sfMu.Unlock()
	}()

	cli, err := s.plugins.GetClient(pluginID)
	if err != nil {
		f.err = err
		return nil, false, err
	}

	timeoutSec := s.cfg.Get().PluginTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	callStart := time.Now()
	resp, err := cli.GetPlayURL(callCtx, plugin.GetPlayURLRequest{
		FileID:     fileID,
		ClientName: clientName,
	})
	s.plugins.RecordPluginCall(ctx, pluginID, "L1", "GetPlayURL", err == nil, time.Since(callStart))
	if err != nil {
		s.markCacheInvalid(ctx, cacheKey, pluginID, fileID, err.Error())
		f.err = err
		return nil, false, err
	}

	now := s.now().UTC()
	maxTTL := time.Duration(s.cfg.Get().DirectLinkMaxTTLSec) * time.Second
	if maxTTL <= 0 {
		maxTTL = 3600 * time.Second
	}
	exp := now.Add(maxTTL)
	if resp.ExpiresAtUnix > 0 {
		pluginExp := time.Unix(resp.ExpiresAtUnix, 0).UTC()
		if pluginExp.Before(exp) {
			exp = pluginExp
		}
	}
	if !exp.After(now) {
		exp = now.Add(30 * time.Second)
	}

	mode := resp.Mode
	if mode != "proxy" {
		mode = "redirect"
	}
	if len(resp.Headers) > 0 {
		mode = "proxy"
	}
	kind := resp.Kind
	if kind != "transcoded" {
		kind = "original"
	}

	cl := &cachedLink{
		URL:       resp.URL,
		Headers:   resp.Headers,
		Mode:      mode,
		Kind:      kind,
		ExpiresAt: exp,
	}
	s.saveCache(ctx, cacheKey, pluginID, fileID, cl)
	f.val = cl
	return cl, false, nil
}

func (s *Service) getCachedLink(ctx context.Context, cacheKey string) (*cachedLink, bool) {
	var u, hdrRaw, mode, kind, expRaw, status string
	err := s.db.QueryRowContext(ctx,
		`SELECT url, headers_json, mode, kind, expires_at, status FROM direct_link_cache WHERE cache_key = ?`,
		cacheKey,
	).Scan(&u, &hdrRaw, &mode, &kind, &expRaw, &status)
	if err != nil || status != "valid" {
		return nil, false
	}
	exp, err := time.Parse(time.RFC3339Nano, expRaw)
	if err != nil || !s.now().UTC().Before(exp) {
		return nil, false
	}
	var hdrs map[string]string
	_ = json.Unmarshal([]byte(hdrRaw), &hdrs)
	return &cachedLink{URL: u, Headers: hdrs, Mode: mode, Kind: kind, ExpiresAt: exp}, true
}

func (s *Service) saveCache(ctx context.Context, cacheKey, pluginID, fileID string, cl *cachedLink) {
	hdrRaw, _ := json.Marshal(cl.Headers)
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO direct_link_cache(cache_key, plugin_id, file_id, url, headers_json, mode, kind, expires_at, status, last_error, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, 'valid', '', ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			url = excluded.url,
			headers_json = excluded.headers_json,
			mode = excluded.mode,
			kind = excluded.kind,
			expires_at = excluded.expires_at,
			status = 'valid',
			last_error = '',
			updated_at = excluded.updated_at
	`, cacheKey, pluginID, fileID, cl.URL, string(hdrRaw), cl.Mode, cl.Kind, cl.ExpiresAt.Format(time.RFC3339Nano), now)
}

func (s *Service) invalidateCache(ctx context.Context, cacheKey, reason string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE direct_link_cache SET status = 'invalid', last_error = ?, updated_at = ? WHERE cache_key = ?`,
		telemetry.RedactSensitive(reason), s.now().UTC().Format(time.RFC3339Nano), cacheKey)
}

func (s *Service) markCacheInvalid(ctx context.Context, cacheKey, pluginID, fileID, reason string) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO direct_link_cache(cache_key, plugin_id, file_id, url, headers_json, mode, kind, expires_at, status, last_error, updated_at)
		VALUES(?, ?, ?, '', '{}', 'redirect', 'original', ?, 'invalid', ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET status = 'invalid', last_error = excluded.last_error, updated_at = excluded.updated_at
	`, cacheKey, pluginID, fileID, now, telemetry.RedactSensitive(reason), now)
}

func (s *Service) proxyStream(ctx context.Context, w http.ResponseWriter, r *http.Request, link *cachedLink) (int, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, link.URL, nil)
	if err != nil {
		return 0, err
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	for k, v := range link.Headers {
		// Allowlist safe upstream headers only (no hop-by-hop injection).
		lk := strings.ToLower(k)
		if lk == "cookie" || lk == "authorization" || lk == "referer" || lk == "user-agent" {
			req.Header.Set(k, v)
		}
	}

	resp, err := s.httpCli.Do(req)
	if err != nil {
		return http.StatusBadGateway, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return http.StatusForbidden, errors.New("upstream returned 403 Forbidden")
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}

	// Copy only safe content headers to client; NEVER leak Set-Cookie, Location, or upstream tokens (FR-30 / SEC-02).
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return resp.StatusCode, nil
	}
	_, copyErr := io.Copy(w, resp.Body)
	return resp.StatusCode, copyErr
}

// validateRemoteURL blocks non-http(s) schemes, cloud metadata endpoints, and unapproved private/loopback hosts (V0.1-SEC-02).
func (s *Service) validateRemoteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("非法远程地址")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("不支持的 URL scheme %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("缺少远程主机名")
	}
	// Block cloud metadata hosts unconditionally.
	if host == "169.254.169.254" || host == "metadata.google.internal" || host == "metadata.goog" {
		return errors.New("禁止访问云元数据端点")
	}
	allowed := s.cfg.Get().AllowedLANHosts
	if ip := net.ParseIP(host); ip != nil {
		return checkRemoteIP(host, ip, allowed)
	}
	if host == "localhost" && !hostInAllowlist(host, allowed) {
		return errors.New("禁止访问未授权的本地回环地址")
	}
	return nil
}

func (s *Service) safeDialContext(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	allowed := s.cfg.Get().AllowedLANHosts
	if ip := net.ParseIP(host); ip != nil {
		if err := checkRemoteIP(host, ip, allowed); err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, addr)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("DNS 解析失败: %s", host)
	}
	for _, ipa := range ips {
		if err := checkRemoteIP(host, ipa.IP, allowed); err != nil {
			return nil, err
		}
	}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

func checkRemoteIP(host string, ip net.IP, allowedLAN []string) error {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return errors.New("禁止访问链路本地或保留地址")
	}
	if len(ip) == 4 && ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127 {
		return errors.New("禁止访问 CGNAT 保留地址 (SSRF 防护)")
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		if hostInAllowlist(host, allowedLAN) || hostInAllowlist(ip.String(), allowedLAN) || ipInAllowedCIDR(ip, allowedLAN) {
			return nil
		}
		return errors.New("禁止访问未授权的私网或回环地址 (SSRF 防护)")
	}
	return nil
}

func hostInAllowlist(host string, allowlist []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, a := range allowlist {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if a == h || (strings.HasPrefix(a, "*.") && strings.HasSuffix(h, a[1:])) {
			return true
		}
	}
	return false
}

func ipInAllowedCIDR(ip net.IP, allowlist []string) bool {
	for _, a := range allowlist {
		if strings.Contains(a, "/") {
			if _, cidr, err := net.ParseCIDR(strings.TrimSpace(a)); err == nil && cidr.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// --- Strm Generation Tasks (D12 / FR-31) ---

func (s *Service) CreateStrmTask(ctx context.Context, t StrmTask) (*StrmTask, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.TargetDir = filepath.Clean(strings.TrimSpace(t.TargetDir))
	t.CronExpr = strings.TrimSpace(t.CronExpr)
	if t.Name == "" || t.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}
	if err := ValidateCron(t.CronExpr); err != nil {
		return nil, fmt.Errorf("无效定时表达式: %w", err)
	}
	if err := library.ValidateDirAccessible(t.TargetDir, true); err != nil {
		return nil, err
	}
	t.ID = crypto.StableGUID("strmtask", t.PluginID+":"+t.RemotePath+":"+t.TargetDir)
	t.Enabled = true
	now := s.now().UTC().Format(time.RFC3339Nano)
	t.CreatedAt = now
	t.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO strm_tasks(id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
	`, t.ID, t.Name, t.PluginID, t.RemotePath, t.TargetLibraryID, t.TargetDir, t.CronExpr, now, now)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Service) ListStrmTasks(ctx context.Context) ([]StrmTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, COALESCE(last_run_at,''), last_status, last_error, last_generated_count, checkpoint_cursor, created_at, updated_at
		FROM strm_tasks ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrmTask
	for rows.Next() {
		var t StrmTask
		var en int
		if err := rows.Scan(&t.ID, &t.Name, &t.PluginID, &t.RemotePath, &t.TargetLibraryID, &t.TargetDir, &t.CronExpr, &en, &t.LastRunAt, &t.LastStatus, &t.LastError, &t.LastGeneratedCount, &t.CheckpointCursor, &t.CreatedAt, &t.UpdatedAt); err == nil {
			t.Enabled = en != 0
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

func (s *Service) DeleteStrmTask(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM strm_tasks WHERE id = ?`, id)
	return err
}

func (s *Service) UpdateStrmTask(ctx context.Context, id string, t StrmTask) (*StrmTask, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.TargetDir = filepath.Clean(strings.TrimSpace(t.TargetDir))
	t.CronExpr = strings.TrimSpace(t.CronExpr)
	if t.Name == "" || t.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}
	if err := ValidateCron(t.CronExpr); err != nil {
		return nil, fmt.Errorf("无效定时表达式: %w", err)
	}
	if err := library.ValidateDirAccessible(t.TargetDir, true); err != nil {
		return nil, err
	}
	enVal := 0
	if t.Enabled {
		enVal = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		UPDATE strm_tasks
		SET name = ?, plugin_id = ?, remote_path = ?, target_library_id = ?, target_dir = ?, cron_expr = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, t.Name, t.PluginID, t.RemotePath, t.TargetLibraryID, t.TargetDir, t.CronExpr, enVal, now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("strm 任务不存在")
	}
	t.ID = id
	t.UpdatedAt = now
	return &t, nil
}

// RunStrmTask fetches directory entries via L1 ListDir (paginated, non-overlapping) and creates virtual strm files without overwriting (FR-31).
func (s *Service) RunStrmTask(ctx context.Context, taskID string) (int, error) {
	s.taskMu.Lock()
	if s.running[taskID] {
		s.taskMu.Unlock()
		return 0, errors.New("该 strm 生成任务正在运行中")
	}
	s.running[taskID] = true
	s.taskMu.Unlock()
	defer func() {
		s.taskMu.Lock()
		delete(s.running, taskID)
		s.taskMu.Unlock()
	}()

	var t StrmTask
	var en int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, checkpoint_cursor
		FROM strm_tasks WHERE id = ?
	`, taskID).Scan(&t.ID, &t.Name, &t.PluginID, &t.RemotePath, &t.TargetLibraryID, &t.TargetDir, &t.CronExpr, &en, &t.CheckpointCursor)
	if err != nil {
		return 0, err
	}

	cli, err := s.plugins.GetClient(t.PluginID)
	if err != nil {
		s.updateStrmTaskResult(ctx, taskID, "failed", err.Error(), 0, t.CheckpointCursor)
		return 0, err
	}

	generated := 0
	type dirWork struct {
		remotePath string
		relLocal   string
		depth      int
	}
	const maxStrmDepth = 16
	queue := []dirWork{{remotePath: t.RemotePath, relLocal: "", depth: 0}}
	visited := map[string]bool{t.RemotePath: true}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		cursor := ""
		if cur.depth == 0 {
			cursor = t.CheckpointCursor
		}
		for {
			if ctx.Err() != nil {
				saveCursor := ""
				if cur.depth == 0 {
					saveCursor = cursor
				}
				s.updateStrmTaskResult(context.Background(), taskID, "cancelled", ctx.Err().Error(), generated, saveCursor)
				return generated, ctx.Err()
			}
			dirStart := time.Now()
			resp, err := cli.ListDir(ctx, plugin.ListDirRequest{
				Path:     cur.remotePath,
				Cursor:   cursor,
				PageSize: 100,
			})
			s.plugins.RecordPluginCall(ctx, t.PluginID, "L1", "ListDir", err == nil, time.Since(dirStart))
			if err != nil {
				// FR-31: upstream failure must NOT delete existing local .strm files.
				saveCursor := ""
				if cur.depth == 0 {
					saveCursor = cursor
				}
				s.updateStrmTaskResult(ctx, taskID, "failed", err.Error(), generated, saveCursor)
				return generated, err
			}

			for _, e := range resp.Entries {
				if e.IsDir {
					safeDir := filepath.Base(strings.ReplaceAll(strings.TrimSpace(e.Name), "..", "_"))
					if safeDir == "" || safeDir == "." || safeDir == string(filepath.Separator) || safeDir == "/" {
						continue
					}
					if cur.depth >= maxStrmDepth {
						continue
					}
					cleanName := strings.TrimPrefix(strings.TrimSpace(e.Name), "/")
					if cleanName == "" {
						continue
					}
					var childRemote string
					if strings.TrimSpace(cur.remotePath) == "" || cur.remotePath == "/" {
						childRemote = "/" + cleanName
					} else {
						childRemote = path.Join(cur.remotePath, cleanName)
					}
					if !visited[childRemote] {
						visited[childRemote] = true
						queue = append(queue, dirWork{
							remotePath: childRemote,
							relLocal:   filepath.Join(cur.relLocal, safeDir),
							depth:      cur.depth + 1,
						})
					}
					continue
				}

				safeName := filepath.Base(strings.ReplaceAll(e.Name, "..", "_"))
				if safeName == "" || safeName == "." || safeName == ".." {
					continue
				}
				outDir := t.TargetDir
				if cur.relLocal != "" {
					outDir = filepath.Join(t.TargetDir, cur.relLocal)
				}
				relCheck, relErr := filepath.Rel(t.TargetDir, outDir)
				if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
					continue
				}
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					continue
				}

				strmPath := filepath.Join(outDir, safeName+".strm")
				// Do not overwrite existing strm files or dangling symlinks (FR-31 / V0.1-SEC-01).
				if _, statErr := os.Lstat(strmPath); statErr == nil {
					continue
				}
				content := fmt.Sprintf("plugin://%s/%s\n", t.PluginID, strings.TrimLeft(e.FileID, "/"))
				// Use os.CreateTemp (O_CREATE|O_EXCL) so pre-planted .strm.tmp symlinks cannot be followed (V0.1-SEC-01).
				tmpFile, err := os.CreateTemp(outDir, ".yijie-strm-*.tmp")
				if err != nil {
					continue
				}
				tmpName := tmpFile.Name()
				_, wErr := tmpFile.WriteString(content)
				cErr := tmpFile.Close()
				if wErr != nil || cErr != nil {
					_ = os.Remove(tmpName)
					continue
				}
				if err := os.Chmod(tmpName, 0o644); err != nil {
					_ = os.Remove(tmpName)
					continue
				}
				if err := os.Rename(tmpName, strmPath); err == nil {
					generated++
				} else {
					_ = os.Remove(tmpName)
				}
			}

			if !resp.HasMore || resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
			if cur.depth == 0 {
				_, _ = s.db.ExecContext(ctx, `UPDATE strm_tasks SET checkpoint_cursor = ? WHERE id = ?`, cursor, taskID)
			}
		}
	}

	s.updateStrmTaskResult(ctx, taskID, "completed", "", generated, "")
	if s.libSvc != nil && t.TargetLibraryID != "" {
		_, _ = s.libSvc.ScanLibrary(ctx, t.TargetLibraryID, false)
	}
	return generated, nil
}

// RunScheduledTasks evaluates enabled strm_tasks with cron_expr and triggers non-overlapping runs once per matched minute (FR-31).
func (s *Service) RunScheduledTasks(ctx context.Context, now time.Time) int {
	tasks, err := s.ListStrmTasks(ctx)
	if err != nil {
		return 0
	}
	nowUTC := now.UTC()
	minuteBucket := nowUTC.Truncate(time.Minute)
	triggered := 0

	for _, t := range tasks {
		if ctx.Err() != nil {
			break
		}
		if !t.Enabled || strings.TrimSpace(t.CronExpr) == "" {
			continue
		}

		s.taskMu.Lock()
		isRunning := s.running[t.ID]
		prevBucket, hasPrev := s.lastFired[t.ID]
		s.taskMu.Unlock()
		if isRunning {
			continue
		}

		due, err := isCronDue(t.CronExpr, nowUTC, t.LastRunAt, prevBucket, hasPrev, minuteBucket)
		if err != nil || !due {
			continue
		}

		s.taskMu.Lock()
		s.lastFired[t.ID] = minuteBucket
		s.taskMu.Unlock()

		triggered++
		_, _ = s.RunStrmTask(ctx, t.ID)
	}
	return triggered
}

// ValidateCron validates empty (manual), @hourly/@daily/@midnight/@every <dur>, or 5-field cron expressions.
func ValidateCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	_, err := isCronDue(expr, time.Now().UTC(), "", time.Time{}, false, time.Now().UTC().Truncate(time.Minute))
	return err
}

func isCronDue(expr string, now time.Time, lastRunRaw string, prevBucket time.Time, hasPrev bool, minuteBucket time.Time) (bool, error) {
	expr = strings.TrimSpace(expr)
	lower := strings.ToLower(expr)
	if strings.HasPrefix(lower, "@every ") {
		durStr := strings.TrimSpace(expr[7:])
		dur, err := time.ParseDuration(durStr)
		if err != nil || dur < time.Minute {
			return false, errors.New("@every 间隔必须为有效时长且不少于 1m")
		}
		if hasPrev && !minuteBucket.After(prevBucket) {
			return false, nil
		}
		if lastRunRaw != "" {
			if lastT, err := time.Parse(time.RFC3339Nano, lastRunRaw); err == nil {
				return !now.Before(lastT.Add(dur)), nil
			}
		}
		return true, nil
	}

	if hasPrev && !minuteBucket.After(prevBucket) {
		return false, nil
	}
	if lastRunRaw != "" {
		if lastT, err := time.Parse(time.RFC3339Nano, lastRunRaw); err == nil {
			if !minuteBucket.After(lastT.UTC().Truncate(time.Minute)) {
				return false, nil
			}
		}
	}

	switch lower {
	case "@hourly":
		return now.Minute() == 0, nil
	case "@daily", "@midnight":
		return now.Hour() == 0 && now.Minute() == 0, nil
	}

	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false, errors.New("cron 表达式需为 5 段格式（分 时 日 月 周）或 @hourly/@daily/@every 10m")
	}
	checks := []struct {
		field string
		val   int
		min   int
		max   int
	}{
		{fields[0], now.Minute(), 0, 59},
		{fields[1], now.Hour(), 0, 23},
		{fields[2], now.Day(), 1, 31},
		{fields[3], int(now.Month()), 1, 12},
		{fields[4], int(now.Weekday()), 0, 6},
	}
	for _, c := range checks {
		ok, err := matchCronField(c.field, c.val, c.min, c.max)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchCronField(field string, val, minV, maxV int) (bool, error) {
	matched := false
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false, fmt.Errorf("empty cron segment in %q", field)
		}
		step := 1
		rangeStr := part
		if strings.Contains(part, "/") {
			halves := strings.SplitN(part, "/", 2)
			rangeStr = halves[0]
			var err error
			step, err = parseIntStrict(halves[1])
			if err != nil || step <= 0 {
				return false, fmt.Errorf("invalid cron step in %q", part)
			}
		}
		var lo, hi int
		if rangeStr == "*" {
			lo, hi = minV, maxV
		} else if strings.Contains(rangeStr, "-") {
			bounds := strings.SplitN(rangeStr, "-", 2)
			var err error
			lo, err = parseIntStrict(bounds[0])
			if err != nil {
				return false, fmt.Errorf("invalid cron range %q", part)
			}
			hi, err = parseIntStrict(bounds[1])
			if err != nil || lo > hi || lo < minV || hi > maxV {
				return false, fmt.Errorf("invalid cron range %q", part)
			}
		} else {
			v, err := parseIntStrict(rangeStr)
			if err != nil || v < minV || v > maxV {
				return false, fmt.Errorf("invalid cron value %q", part)
			}
			lo, hi = v, v
		}
		if val >= lo && val <= hi && (val-lo)%step == 0 {
			matched = true
		}
	}
	return matched, nil
}

func parseIntStrict(s string) (int, error) {
	var v int
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, errors.New("not int")
		}
		v = v*10 + int(ch-'0')
	}
	return v, nil
}

func (s *Service) updateStrmTaskResult(ctx context.Context, taskID, status, errMsg string, count int, cursor string) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE strm_tasks
		SET last_run_at = ?, last_status = ?, last_error = ?, last_generated_count = ?, checkpoint_cursor = ?, updated_at = ?
		WHERE id = ?
	`, now, status, telemetry.RedactSensitive(errMsg), count, cursor, now, taskID)
}

func (s *Service) ListDirectLinkCache(ctx context.Context, limit int) ([]DirectLinkCacheEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT cache_key, plugin_id, file_id, url, mode, kind, expires_at, status, last_error, updated_at
		FROM direct_link_cache ORDER BY updated_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DirectLinkCacheEntry
	for rows.Next() {
		var e DirectLinkCacheEntry
		var rawURL string
		if err := rows.Scan(&e.CacheKey, &e.PluginID, &e.FileID, &rawURL, &e.Mode, &e.Kind, &e.ExpiresAt, &e.Status, &e.LastError, &e.UpdatedAt); err == nil {
			if rawURL != "" {
				e.URLMasked = telemetry.RedactURL(rawURL)
			}
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// ClearDirectLinkCache deletes all persisted direct-link cache entries.
func (s *Service) ClearDirectLinkCache(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM direct_link_cache`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
