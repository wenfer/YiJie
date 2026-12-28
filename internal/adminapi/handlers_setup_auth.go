package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/probe"
	"yijie/internal/telemetry"
)

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	hasAdmin, _ := s.auth.HasAnyAdmin(r.Context())
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"setup_completed": c.SetupCompleted,
		"has_admin":       hasAdmin,
		"language":        c.Language,
		"server_name":     c.ServerName,
		"server_id":       c.ServerID,
		"app_name":        config.AppName,
		"app_version":     config.AppVersion,
		"jellyfin_ver":    config.JellyfinVer,
	})
}

func (s *Server) handleSetupValidateDir(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	var req struct {
		Path         string `json:"path"`
		RequireWrite bool   `json:"require_write"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := library.ValidateDirAccessible(req.Path, req.RequireWrite); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetupBrowseDirs(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	s.serveBrowseDirs(w, r)
}

func (s *Server) handleSystemBrowseDirs(w http.ResponseWriter, r *http.Request) {
	s.serveBrowseDirs(w, r)
}

type dirEntryInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (s *Server) serveBrowseDirs(w http.ResponseWriter, r *http.Request) {
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	showHidden := r.URL.Query().Get("show_hidden") == "1"

	if rawPath == "" {
		rawPath = "/"
	}
	if strings.Contains(rawPath, "..") {
		writeErr(w, http.StatusBadRequest, "目录路径不允许包含 ..")
		return
	}
	clean := filepath.Clean(rawPath)
	if !filepath.IsAbs(clean) {
		writeErr(w, http.StatusBadRequest, "目录路径必须为绝对路径: "+rawPath)
		return
	}

	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			writeErr(w, http.StatusBadRequest, "目录不存在: "+clean)
			return
		}
		writeErr(w, http.StatusBadRequest, "无法访问目录: "+err.Error())
		return
	}
	if !info.IsDir() {
		writeErr(w, http.StatusBadRequest, "目标不是目录: "+clean)
		return
	}

	rawEntries, err := os.ReadDir(clean)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "目录不可读: "+err.Error())
		return
	}

	entries := make([]dirEntryInfo, 0, len(rawEntries))
	for _, de := range rawEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(clean, name)
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if targetInfo, sErr := os.Stat(full); sErr == nil && targetInfo.IsDir() {
				isDir = true
			}
		}
		if isDir {
			entries = append(entries, dirEntryInfo{Name: name, Path: full})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	if len(entries) > 500 {
		entries = entries[:500]
	}

	parent := ""
	if clean != "/" {
		parent = filepath.Dir(clean)
	}

	roots := make([]string, 0, 8)
	seenRoot := make(map[string]bool)
	addRoot := func(p string) {
		cp := filepath.Clean(strings.TrimSpace(p))
		if cp == "" || seenRoot[cp] {
			return
		}
		if st, sErr := os.Stat(cp); sErr == nil && st.IsDir() {
			seenRoot[cp] = true
			roots = append(roots, cp)
		}
	}
	addRoot("/")
	for _, d := range s.cfg.Get().MediaDirs {
		addRoot(d)
	}
	for _, std := range []string{"/media", "/mnt", "/data", "/home"} {
		addRoot(std)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":    clean,
		"parent":  parent,
		"roots":   roots,
		"entries": entries,
	})
}

func (s *Server) handleSetupProbe(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成")
		return
	}
	c := s.cfg.Get()
	s.probeData = probe.DetectSystem(r.Context(), c.FFprobePath, c.FFmpegPath)
	writeJSON(w, http.StatusOK, s.probeData)
}

func (s *Server) handleSetupComplete(w http.ResponseWriter, r *http.Request) {
	// V0.1-FUNC-03: serialize setup completion to prevent concurrent duplicate admin creation.
	s.setupMu.Lock()
	defer s.setupMu.Unlock()

	// FR-39: admin creation endpoint closes permanently once setup is completed!
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "系统已完成初始化，禁止重复创建初始管理员")
		return
	}
	hasAdmin, err := s.auth.HasAnyAdmin(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if hasAdmin {
		writeErr(w, http.StatusForbidden, "管理员已存在")
		return
	}

	var req struct {
		Language    string   `json:"language"`
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		MediaDirs   []string `json:"media_dirs"`
		LibraryName string   `json:"library_name"`
		LibraryType string   `json:"library_type"`
		MediaPath   string   `json:"media_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	boundDirs := normalizeMediaDirs(req.MediaDirs, req.MediaPath)
	for _, dir := range boundDirs {
		if err := library.ValidateDirAccessible(dir, false); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	u, err := s.auth.CreateUser(r.Context(), req.Username, req.Password, auth.RoleAdmin)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if len(boundDirs) > 0 && s.lib != nil &&
		(strings.TrimSpace(req.LibraryName) != "" || strings.TrimSpace(req.LibraryType) != "" || strings.TrimSpace(req.MediaPath) != "") {
		existingLibs, _ := s.lib.ListLibraries(r.Context())
		if len(existingLibs) == 0 {
			libName := strings.TrimSpace(req.LibraryName)
			if libName == "" {
				libName = "电影"
			}
			libType := library.LibraryType(req.LibraryType)
			if libType != library.TypeMovie && libType != library.TypeSeries && libType != library.TypeOther {
				libType = library.TypeMovie
			}
			if lib, lErr := s.lib.CreateLibrary(r.Context(), libName, libType, boundDirs); lErr == nil && s.tasks != nil {
				_, _ = s.tasks.Start(context.Background(), "scan:"+lib.ID, "library_scan", func(ctx context.Context, _ func(string)) error {
					_, err := s.lib.ScanLibrary(ctx, lib.ID, false)
					return err
				})
			}
		}
	}

	lang := strings.TrimSpace(req.Language)
	if lang == "" {
		lang = "zh-CN"
	}
	_ = s.cfg.Update(func(c *config.Config) error {
		c.Language = lang
		c.MediaDirs = boundDirs
		c.SetupCompleted = true
		return nil
	})

	if s.events != nil {
		var detected []string
		for _, h := range s.probeData.HardwareResults {
			if h.Detected {
				detected = append(detected, h.Backend)
			}
		}
		s.events.RecordEvent(r.Context(), "setup_completed", map[string]any{
			"detected_backends": detected,
			"has_dri":           len(detected) > 0,
		})
	}

	// Issue admin session immediately for seamless redirect to Dashboard.
	clientInfo := auth.ExtractClientInfo(r, s.cfg.Get().TrustedProxies)
	_, rawToken, err := s.auth.Authenticate(r.Context(), u.Username, req.Password, "admin", clientInfo)
	if err == nil {
		http.SetCookie(w, &http.Cookie{
			Name:     "yijie_admin_token",
			Value:    rawToken,
			Path:     "/",
			HttpOnly: true,
			Secure:   s.isSecureRequest(r),
			SameSite: http.SameSiteLaxMode,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"token": rawToken,
		"user":  u,
	})
}

// --- Auth ---

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	clientInfo := auth.ExtractClientInfo(r, s.cfg.Get().TrustedProxies)
	sess, rawToken, err := s.auth.Authenticate(r.Context(), req.Username, req.Password, "admin", clientInfo)
	if err != nil {
		if errors.Is(err, auth.ErrAccountLocked) {
			writeErr(w, http.StatusTooManyRequests, "连续登录失败次数过多，账号已临时锁定")
			return
		}
		if errors.Is(err, auth.ErrAccountDisabled) {
			writeErr(w, http.StatusForbidden, "账号已被禁用")
			return
		}
		if errors.Is(err, auth.ErrAccountExpired) {
			writeErr(w, http.StatusForbidden, "账号授权已过期")
			return
		}
		if errors.Is(err, auth.ErrSessionLimitExceeded) {
			writeErr(w, http.StatusTooManyRequests, "已达到最大同时在线设备数限制")
			return
		}
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	if !sess.User.AllowsAdminPortal() && !sess.User.AllowsPlay() && !sess.User.AllowsLiveTV() {
		_ = s.auth.RevokeRawToken(r.Context(), rawToken)
		writeErr(w, http.StatusForbidden, "当前角色无权登录 Web 端")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "yijie_admin_token",
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"token": rawToken,
		"user":  sess.User,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	tok := extractAdminToken(r)
	_ = s.auth.RevokeRawToken(r.Context(), tok)
	http.SetCookie(w, &http.Cookie{Name: "yijie_admin_token", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.isSecureRequest(r), SameSite: http.SameSiteLaxMode})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	tok := extractAdminToken(r)
	sess, err := s.auth.ValidateToken(r.Context(), tok, "")
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	writeJSON(w, http.StatusOK, sess.User)
}

// --- Dashboard (FR-40) ---

type dashboardMetrics struct {
	MovieCount          int
	SeriesCount         int
	EpisodeCount        int
	MissingCount        int
	NeedsConfirmCount   int
	ScrapeCompleteRate  float64
	OrganizeSuccessRate float64
	FirstByteP50Ms      int64
	ActivePlaybackCount int
	UnackAlertsCount    int
	PluginAlerts        int
	TranscodeStatus     string
	ActiveTranscodes    int
	TranscodeFallbacks  int
	PluginStats         telemetry.PluginStatsSummary
	StaleCutoff         string
}

func (s *Server) collectDashboardMetrics(ctx context.Context) dashboardMetrics {
	var m dashboardMetrics
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE type='Movie' AND missing=0`).Scan(&m.MovieCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE type='Series' AND missing=0`).Scan(&m.SeriesCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE type='Episode' AND missing=0`).Scan(&m.EpisodeCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE missing=1`).Scan(&m.MissingCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM organize_tasks WHERE status='needs_confirm'`).Scan(&m.NeedsConfirmCount)

	// Scrape completeness rate (PRD 10.4)
	var totalPlayable, scrapedComplete int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE missing=0 AND type IN ('Movie','Series')`).Scan(&totalPlayable)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE missing=0 AND type IN ('Movie','Series') AND overview != '' AND poster_path != ''`).Scan(&scrapedComplete)
	if totalPlayable > 0 {
		m.ScrapeCompleteRate = float64(scrapedComplete) / float64(totalPlayable) * 100
	}

	// Organize success rate
	var orgTotal, orgOK int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM organize_tasks WHERE status IN ('completed','failed')`).Scan(&orgTotal)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM organize_tasks WHERE status = 'completed'`).Scan(&orgOK)
	if orgTotal > 0 {
		m.OrganizeSuccessRate = float64(orgOK) / float64(orgTotal) * 100
	}

	m.FirstByteP50Ms = s.computeFirstByteP50(ctx)

	// Self-reap stale abandoned playback sessions older than 3 minutes.
	nowUTC := time.Now().UTC()
	m.StaleCutoff = nowUTC.Add(-3 * time.Minute).Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE playback_sessions SET state = 'stopped', stopped_at = ?
		WHERE state = 'playing' AND julianday(last_activity_at) < julianday(?)
	`, nowUTC.Format(time.RFC3339Nano), m.StaleCutoff)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM playback_sessions WHERE state = 'playing' AND julianday(last_activity_at) >= julianday(?)`, m.StaleCutoff).Scan(&m.ActivePlaybackCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE acknowledged = 0`).Scan(&m.UnackAlertsCount)

	if s.plugins != nil {
		plugins, _ := s.plugins.ListPlugins(ctx)
		for _, p := range plugins {
			if p.Status == "error" || p.Status == "disabled" {
				m.PluginAlerts++
			}
		}
	}

	m.TranscodeStatus = "disabled"
	if s.transcode != nil && s.cfg.Get().EnableTranscoding {
		m.TranscodeStatus = "enabled_v02"
	}
	if s.transcode != nil {
		m.ActiveTranscodes = s.transcode.ActiveCount()
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM transcode_sessions WHERE fallback_reason != ''`).Scan(&m.TranscodeFallbacks)

	if s.events != nil {
		m.PluginStats, _ = s.events.GetPluginStats(ctx)
	}
	return m
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := s.collectDashboardMetrics(ctx)

	activeSessions := []map[string]any{}
	sRows, err := s.db.QueryContext(ctx, `
		SELECT p.play_session_id, u.username, m.title, p.client_name, p.device_name, p.remote_ip, p.play_method, p.position_ticks, p.last_activity_at
		FROM playback_sessions p
		JOIN users u ON u.id = p.user_id
		JOIN media_items m ON m.id = p.item_id
		WHERE p.state = 'playing' AND julianday(p.last_activity_at) >= julianday(?)
		ORDER BY p.last_activity_at DESC LIMIT 20
	`, m.StaleCutoff)
	if err == nil {
		for sRows.Next() {
			var id, uname, title, cli, dev, ip, pm, act string
			var pos int64
			if sRows.Scan(&id, &uname, &title, &cli, &dev, &ip, &pm, &pos, &act) == nil {
				activeSessions = append(activeSessions, map[string]any{
					"play_session_id": id, "username": uname, "title": title,
					"client_name": cli, "device_name": dev, "remote_ip": ip,
					"play_method": pm, "position_ticks": pos, "last_activity_at": act,
				})
			}
		}
		_ = sRows.Close()
	}

	// Unacknowledged alerts
	alerts := []map[string]any{}
	aRows, err := s.db.QueryContext(ctx, `SELECT id, level, module, code, message, created_at FROM system_alerts WHERE acknowledged = 0 ORDER BY created_at DESC LIMIT 20`)
	if err == nil {
		for aRows.Next() {
			var id, lvl, mod, code, msg, cat string
			if aRows.Scan(&id, &lvl, &mod, &code, &msg, &cat) == nil {
				alerts = append(alerts, map[string]any{
					"id": id, "level": lvl, "module": mod, "code": code, "message": msg, "created_at": cat,
				})
			}
		}
		_ = aRows.Close()
	}

	recentOrg, _ := s.org.ListTasks(ctx, "", 10)

	writeJSON(w, http.StatusOK, map[string]any{
		"stats": map[string]any{
			"movies":        m.MovieCount,
			"series":        m.SeriesCount,
			"episodes":      m.EpisodeCount,
			"missing":       m.MissingCount,
			"needs_confirm": m.NeedsConfirmCount,
			"plugin_alerts": m.PluginAlerts,
		},
		"metrics": map[string]any{
			"first_byte_p50_ms":     m.FirstByteP50Ms,
			"organize_success_rate": m.OrganizeSuccessRate,
			"scrape_complete_rate":  m.ScrapeCompleteRate,
			"transcode_status":      m.TranscodeStatus,
			"active_transcodes":     m.ActiveTranscodes,
			"transcode_fallbacks":   m.TranscodeFallbacks,
		},
		"plugin_stats":     m.PluginStats,
		"active_sessions":  activeSessions,
		"recent_organizes": recentOrg,
		"alerts":           alerts,
		"running_tasks":    s.tasks.List(),
	})
}

// handlePrometheusMetrics exposes local operational metrics in Prometheus text exposition 0.0.4 format (NFR-09).
func (s *Server) handlePrometheusMetrics(w http.ResponseWriter, r *http.Request) {
	m := s.collectDashboardMetrics(r.Context())
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	b.WriteString("# HELP yijie_media_items Count of media items by type/state.\n")
	b.WriteString("# TYPE yijie_media_items gauge\n")
	fmt.Fprintf(&b, "yijie_media_items{type=\"movie\"} %d\n", m.MovieCount)
	fmt.Fprintf(&b, "yijie_media_items{type=\"series\"} %d\n", m.SeriesCount)
	fmt.Fprintf(&b, "yijie_media_items{type=\"episode\"} %d\n", m.EpisodeCount)
	fmt.Fprintf(&b, "yijie_media_items{type=\"missing\"} %d\n", m.MissingCount)
	b.WriteString("# HELP yijie_organize_needs_confirm Organize tasks awaiting manual confirmation.\n")
	b.WriteString("# TYPE yijie_organize_needs_confirm gauge\n")
	fmt.Fprintf(&b, "yijie_organize_needs_confirm %d\n", m.NeedsConfirmCount)
	b.WriteString("# HELP yijie_organize_success_rate_percent Percentage of completed organize tasks.\n")
	b.WriteString("# TYPE yijie_organize_success_rate_percent gauge\n")
	fmt.Fprintf(&b, "yijie_organize_success_rate_percent %.2f\n", m.OrganizeSuccessRate)
	b.WriteString("# HELP yijie_scrape_complete_rate_percent Percentage of playable items with overview and poster.\n")
	b.WriteString("# TYPE yijie_scrape_complete_rate_percent gauge\n")
	fmt.Fprintf(&b, "yijie_scrape_complete_rate_percent %.2f\n", m.ScrapeCompleteRate)
	b.WriteString("# HELP yijie_stream_first_byte_p50_ms Median stream first-byte latency in milliseconds.\n")
	b.WriteString("# TYPE yijie_stream_first_byte_p50_ms gauge\n")
	fmt.Fprintf(&b, "yijie_stream_first_byte_p50_ms %d\n", m.FirstByteP50Ms)
	b.WriteString("# HELP yijie_playback_sessions_active Currently active playback sessions.\n")
	b.WriteString("# TYPE yijie_playback_sessions_active gauge\n")
	fmt.Fprintf(&b, "yijie_playback_sessions_active %d\n", m.ActivePlaybackCount)
	b.WriteString("# HELP yijie_transcode_sessions_active Currently active ffmpeg transcode sessions.\n")
	b.WriteString("# TYPE yijie_transcode_sessions_active gauge\n")
	fmt.Fprintf(&b, "yijie_transcode_sessions_active %d\n", m.ActiveTranscodes)
	b.WriteString("# HELP yijie_transcode_fallbacks_total Recorded hardware-to-software transcode fallbacks.\n")
	b.WriteString("# TYPE yijie_transcode_fallbacks_total counter\n")
	fmt.Fprintf(&b, "yijie_transcode_fallbacks_total %d\n", m.TranscodeFallbacks)
	b.WriteString("# HELP yijie_plugins_installed Installed plugins count.\n")
	b.WriteString("# TYPE yijie_plugins_installed gauge\n")
	fmt.Fprintf(&b, "yijie_plugins_installed %d\n", m.PluginStats.InstalledCount)
	b.WriteString("# HELP yijie_plugins_running Running plugins count.\n")
	b.WriteString("# TYPE yijie_plugins_running gauge\n")
	fmt.Fprintf(&b, "yijie_plugins_running %d\n", m.PluginStats.RunningCount)
	b.WriteString("# HELP yijie_plugins_calls_total Total local plugin RPC calls recorded.\n")
	b.WriteString("# TYPE yijie_plugins_calls_total counter\n")
	fmt.Fprintf(&b, "yijie_plugins_calls_total %d\n", m.PluginStats.TotalCalls)
	b.WriteString("# HELP yijie_alerts_unacknowledged Unacknowledged system alerts count.\n")
	b.WriteString("# TYPE yijie_alerts_unacknowledged gauge\n")
	fmt.Fprintf(&b, "yijie_alerts_unacknowledged %d\n", m.UnackAlertsCount)
	b.WriteString("# HELP yijie_process_goroutines Current number of Go goroutines.\n")
	b.WriteString("# TYPE yijie_process_goroutines gauge\n")
	fmt.Fprintf(&b, "yijie_process_goroutines %d\n", runtime.NumGoroutine())
	b.WriteString("# HELP yijie_process_heap_alloc_bytes Current Go heap allocated bytes.\n")
	b.WriteString("# TYPE yijie_process_heap_alloc_bytes gauge\n")
	fmt.Fprintf(&b, "yijie_process_heap_alloc_bytes %d\n", ms.HeapAlloc)
	// R-G16: export per-topic EventBus dropped counters so silent loss is observable.
	if s.eventBus != nil {
		b.WriteString("# HELP yijie_eventbus_dropped_total Events dropped because a subscriber buffer was full.\n")
		b.WriteString("# TYPE yijie_eventbus_dropped_total counter\n")
		drops := s.eventBus.DroppedByTopic()
		topics := make([]string, 0, len(drops))
		for t := range drops {
			topics = append(topics, string(t))
		}
		sort.Strings(topics)
		for _, t := range topics {
			fmt.Fprintf(&b, "yijie_eventbus_dropped_total{topic=%q} %d\n", t, drops[kernel.EventTopic(t)])
		}
	}
	b.WriteString(telemetry.RenderKernelMetricsPrometheus(telemetry.CollectKernelMetrics(r.Context(), s.db)))
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) computeFirstByteP50(ctx context.Context) int64 {
	rows, err := s.db.QueryContext(ctx, `SELECT payload_json FROM telemetry_events WHERE event_name = 'stream_first_byte' ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var durs []int64
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) == nil {
			var m map[string]any
			if json.Unmarshal([]byte(raw), &m) == nil {
				if v, ok := m["duration_ms"].(float64); ok {
					durs = append(durs, int64(v))
				}
			}
		}
	}
	if len(durs) == 0 {
		return 0
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return durs[len(durs)/2]
}

func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, _ = s.db.ExecContext(r.Context(), `UPDATE system_alerts SET acknowledged = 1 WHERE id = ?`, id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Libraries & Media Items ---
