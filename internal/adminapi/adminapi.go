package adminapi

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/auth"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/organize"
	"yijie/internal/pluginmgr"
	"yijie/internal/probe"
	"yijie/internal/scraper"
	"yijie/internal/strm"
	"yijie/internal/tasks"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
	"yijie/sdk/plugin"
)

type ContractRunner interface {
	RunReport(ctx context.Context) (any, error)
}

type Server struct {
	db        *sql.DB
	cfg       *config.Manager
	auth      *auth.Service
	lib       *library.Service
	org       *organize.Service
	scr       *scraper.Service
	plugins   *pluginmgr.Manager
	strm      *strm.Service
	transcode *transcode.Manager
	thumbs    *thumbs.Service
	cfgpkg    *cfgpkg.Service
	tasks     *tasks.Manager
	events    *telemetry.EventStore
	logger    *telemetry.Logger
	slog      *slog.Logger
	probeData        probe.SystemProbeReport
	contract         ContractRunner
	onLibraryChanged      func(libraryID string, itemIDs []string)
	onLibraryItemsRemoved func(libraryID string, itemIDs []string)
	mux                   *http.ServeMux
	setupMu               sync.Mutex
}

type Deps struct {
	DB                    *sql.DB
	Cfg                   *config.Manager
	Auth                  *auth.Service
	Lib                   *library.Service
	Org                   *organize.Service
	Scr                   *scraper.Service
	Plugins               *pluginmgr.Manager
	Strm                  *strm.Service
	Transcode             *transcode.Manager
	Thumbs                *thumbs.Service
	CfgPkg                *cfgpkg.Service
	Tasks                 *tasks.Manager
	Events                *telemetry.EventStore
	Logger                *telemetry.Logger
	Contract              ContractRunner
	OnLibraryChanged      func(libraryID string, itemIDs []string)
	OnLibraryItemsRemoved func(libraryID string, itemIDs []string)
}

func NewServer(d Deps) *Server {
	var sl *slog.Logger
	if d.Logger != nil {
		sl = d.Logger.Slog()
	}
	c := d.Cfg.Get()
	cp := d.CfgPkg
	if cp == nil && d.DB != nil && d.Cfg != nil {
		cp = cfgpkg.NewService(d.DB, d.Cfg, d.Plugins, d.Events)
	}
	s := &Server{
		db:        d.DB,
		cfg:       d.Cfg,
		auth:      d.Auth,
		lib:       d.Lib,
		org:       d.Org,
		scr:       d.Scr,
		plugins:   d.Plugins,
		strm:      d.Strm,
		transcode: d.Transcode,
		thumbs:    d.Thumbs,
		cfgpkg:    cp,
		tasks:     d.Tasks,
		events:    d.Events,
		logger:    d.Logger,
		slog:             sl,
		contract:              d.Contract,
		onLibraryChanged:      d.OnLibraryChanged,
		onLibraryItemsRemoved: d.OnLibraryItemsRemoved,
		probeData:             probe.DetectSystem(context.Background(), c.FFprobePath, c.FFmpegPath),
		mux:       http.NewServeMux(),
	}
	if s.org != nil && s.scr != nil {
		s.org.SetOnNewItems(func(ctx context.Context, ids []string) {
			s.triggerAutoScrape(ids)
		})
	}
	s.registerRoutes()
	return s
}

func (s *Server) triggerAutoScrape(itemIDs []string) {
	if s.scr == nil || len(itemIDs) == 0 || s.scr.IsAutoScrapeStopped() {
		return
	}
	_, _ = s.tasks.Start(context.Background(), "autoscrape:"+itemIDs[0], "auto_scrape", func(ctx context.Context, update func(string)) error {
		update("正在自动刮削新入库条目")
		for _, id := range itemIDs {
			if ctx.Err() != nil || s.scr.IsAutoScrapeStopped() {
				break
			}
			_ = s.scr.ScrapeItem(ctx, id, "", false, false)
		}
		return nil
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Setup Wizard (FR-39 / FR-54)
	s.mux.HandleFunc("GET /api/v1/setup/status", s.handleSetupStatus)
	s.mux.HandleFunc("GET /api/v1/setup/browse-dirs", s.handleSetupBrowseDirs)
	s.mux.HandleFunc("POST /api/v1/setup/validate-dir", s.handleSetupValidateDir)
	s.mux.HandleFunc("GET /api/v1/setup/probe", s.handleSetupProbe)
	s.mux.HandleFunc("POST /api/v1/setup/config-preflight", s.handleSetupConfigPreflight)
	s.mux.HandleFunc("POST /api/v1/setup/config-import", s.handleSetupConfigImport)
	s.mux.HandleFunc("POST /api/v1/setup/complete", s.handleSetupComplete)

	// Admin Auth
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.requireAdmin(s.handleLogout))
	s.mux.HandleFunc("GET /api/v1/auth/me", s.requireAdmin(s.handleMe))

	// Dashboard & Metrics (FR-40 / NFR-09)
	s.mux.HandleFunc("GET /api/v1/dashboard", s.requireAdmin(s.handleDashboard))
	s.mux.HandleFunc("GET /api/v1/metrics", s.requireAdmin(s.handlePrometheusMetrics))
	s.mux.HandleFunc("GET /metrics", s.requireAdmin(s.handlePrometheusMetrics))
	s.mux.HandleFunc("POST /api/v1/alerts/{id}/ack", s.requireAdmin(s.handleAckAlert))

	// Libraries & Media Items (D04/D06/D14)
	s.mux.HandleFunc("GET /api/v1/libraries", s.requireAdmin(s.handleListLibraries))
	s.mux.HandleFunc("POST /api/v1/libraries", s.requireAdmin(s.handleCreateLibrary))
	s.mux.HandleFunc("DELETE /api/v1/libraries/{id}", s.requireAdmin(s.handleDeleteLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/scan", s.requireAdmin(s.handleScanLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cleanup-missing", s.requireAdmin(s.handleCleanupMissing))

	s.mux.HandleFunc("GET /api/v1/items", s.requireAdmin(s.handleAdminItems))
	s.mux.HandleFunc("GET /api/v1/items/{id}", s.requireAdmin(s.handleAdminItemDetail))
	s.mux.HandleFunc("PATCH /api/v1/items/{id}", s.requireAdmin(s.handleEditItemMetadata))
	s.mux.HandleFunc("DELETE /api/v1/items/{id}", s.requireAdmin(s.handleDeleteAdminItem))
	s.mux.HandleFunc("POST /api/v1/items/{id}/scrape", s.requireAdmin(s.handleScrapeItem))
	s.mux.HandleFunc("GET /api/v1/items/{id}/thumbnails", s.requireAdmin(s.handleListItemThumbnails))
	s.mux.HandleFunc("POST /api/v1/items/{id}/thumbnails", s.requireAdmin(s.handleGenerateItemThumbnails))
	s.mux.HandleFunc("GET /api/v1/scrape/search", s.requireAdmin(s.handleScrapeSearch))
	s.mux.HandleFunc("POST /api/v1/scrape/test", s.requireAdmin(s.handleScrapeTest))

	// Watch & Organize (D05/D14)
	s.mux.HandleFunc("GET /api/v1/watch-dirs", s.requireAdmin(s.handleListWatchDirs))
	s.mux.HandleFunc("POST /api/v1/watch-dirs", s.requireAdmin(s.handleCreateWatchDir))
	s.mux.HandleFunc("DELETE /api/v1/watch-dirs/{id}", s.requireAdmin(s.handleDeleteWatchDir))
	s.mux.HandleFunc("GET /api/v1/watch-dirs/{id}/preview", s.requireAdmin(s.handlePreviewWatchDir))
	s.mux.HandleFunc("POST /api/v1/watch-dirs/poll", s.requireAdmin(s.handlePollWatchDirs))
	s.mux.HandleFunc("GET /api/v1/organize/tasks", s.requireAdmin(s.handleListOrganizeTasks))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/confirm", s.requireAdmin(s.handleConfirmOrganizeTask))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/execute", s.requireAdmin(s.handleExecuteOrganizeTask))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/rollback", s.requireAdmin(s.handleRollbackOrganizeTask))

	// Strm & DirectLink (D11/D12/D15)
	s.mux.HandleFunc("GET /api/v1/strm/tasks", s.requireAdmin(s.handleListStrmTasks))
	s.mux.HandleFunc("POST /api/v1/strm/tasks", s.requireAdmin(s.handleCreateStrmTask))
	s.mux.HandleFunc("DELETE /api/v1/strm/tasks/{id}", s.requireAdmin(s.handleDeleteStrmTask))
	s.mux.HandleFunc("POST /api/v1/strm/tasks/{id}/run", s.requireAdmin(s.handleRunStrmTask))
	s.mux.HandleFunc("GET /api/v1/strm/cache", s.requireAdmin(s.handleListStrmCache))

	// Plugins (D10/D15/D29/D31/D46)
	s.mux.HandleFunc("GET /api/v1/plugins", s.requireAdmin(s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugins/stats", s.requireAdmin(s.handlePluginStats))
	s.mux.HandleFunc("GET /api/v1/plugins/sandbox", s.requireAdmin(s.handlePluginSandbox))
	s.mux.HandleFunc("POST /api/v1/plugins/install", s.requireAdmin(s.handleInstallPlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/upgrade", s.requireAdmin(s.handleUpgradePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/enable", s.requireAdmin(s.handleEnablePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/disable", s.requireAdmin(s.handleDisablePlugin))
	s.mux.HandleFunc("DELETE /api/v1/plugins/{id}", s.requireAdmin(s.handleUninstallPlugin))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/config", s.requireAdmin(s.handleGetPluginConfig))
	s.mux.HandleFunc("PUT /api/v1/plugins/{id}/config", s.requireAdmin(s.handleSetPluginConfig))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/browse-dirs", s.requireAdmin(s.handleBrowsePluginDirs))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/auth/qr/start", s.requireAdmin(s.handleStartPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/auth/qr/status", s.requireAdmin(s.handlePollPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/logs", s.requireAdmin(s.handleGetPluginLogs))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/search", s.requireAdmin(s.handlePluginL2Search))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/offline", s.requireAdmin(s.handlePluginL2AddOffline))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/download", s.requireAdmin(s.handlePluginL2Download))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/l2/tasks/{taskId}", s.requireAdmin(s.handlePluginL2TaskStatus))

	// Users & Devices (D03/D16)
	s.mux.HandleFunc("GET /api/v1/users", s.requireAdmin(s.handleListUsers))
	s.mux.HandleFunc("POST /api/v1/users", s.requireAdmin(s.handleCreateUser))
	s.mux.HandleFunc("POST /api/v1/users/{id}/disable", s.requireAdmin(s.handleDisableUser))
	s.mux.HandleFunc("POST /api/v1/users/{id}/delete-permission", s.requireAdmin(s.handleSetUserDeletePermission))
	s.mux.HandleFunc("DELETE /api/v1/users/{id}", s.requireAdmin(s.handleDeleteUser))
	s.mux.HandleFunc("GET /api/v1/devices", s.requireAdmin(s.handleListDevices))
	s.mux.HandleFunc("POST /api/v1/devices/{tokenId}/revoke", s.requireAdmin(s.handleRevokeDevice))

	// Probe, Transcode, Settings, Tasks, Logs, Backup, ContractTest (V0.1/V0.2)
	s.mux.HandleFunc("GET /api/v1/system/probe", s.requireAdmin(s.handleGetProbe))
	s.mux.HandleFunc("POST /api/v1/system/probe", s.requireAdmin(s.handleRunProbe))
	s.mux.HandleFunc("POST /api/v1/system/transcode/benchmark", s.requireAdmin(s.handleTranscodeBenchmark))
	s.mux.HandleFunc("GET /api/v1/transcode/sessions", s.requireAdmin(s.handleListTranscodeSessions))
	s.mux.HandleFunc("POST /api/v1/transcode/sessions/{id}/stop", s.requireAdmin(s.handleStopTranscodeSession))
	s.mux.HandleFunc("GET /api/v1/system/settings", s.requireAdmin(s.handleGetSettings))
	s.mux.HandleFunc("PUT /api/v1/system/settings", s.requireAdmin(s.handleUpdateSettings))
	s.mux.HandleFunc("GET /api/v1/system/browse-dirs", s.requireAdmin(s.handleSystemBrowseDirs))
	s.mux.HandleFunc("GET /api/v1/system/tasks", s.requireAdmin(s.handleListBackgroundTasks))
	s.mux.HandleFunc("GET /api/v1/system/logs", s.requireAdmin(s.handleGetSystemLogs))
	s.mux.HandleFunc("GET /api/v1/system/backups", s.requireAdmin(s.handleListBackups))
	s.mux.HandleFunc("POST /api/v1/system/backup", s.requireAdmin(s.handleCreateBackup))
	s.mux.HandleFunc("POST /api/v1/system/backups/restore", s.requireAdmin(s.handleRestoreBackup))
	s.mux.HandleFunc("GET /api/v1/system/config-bundle/export", s.requireAdmin(s.handleExportConfigBundle))
	s.mux.HandleFunc("POST /api/v1/system/config-bundle/preflight", s.requireAdmin(s.handlePreflightConfigBundle))
	s.mux.HandleFunc("POST /api/v1/system/config-bundle/import", s.requireAdmin(s.handleImportConfigBundle))
	s.mux.HandleFunc("GET /api/v1/system/unified-backup/export", s.requireAdmin(s.handleExportUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/unified-backup/preflight", s.requireAdmin(s.handlePreflightUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/unified-backup/restore", s.requireAdmin(s.handleRestoreUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/contract-test", s.requireAdmin(s.handleRunContractTest))
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := extractAdminToken(r)
		ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
		sess, err := s.auth.ValidateToken(r.Context(), tok, ip)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		if sess.User.Role != auth.RoleAdmin {
			// FR-43 / PRD 11.1: Web management endpoints are admin-only.
			writeErr(w, http.StatusForbidden, "仅管理员可访问管理端接口")
			return
		}
		if sess.TokenKind != "admin" {
			// V0.1-FUNC-05: Jellyfin client tokens (30d) must NOT bypass admin session TTL policy (7d).
			writeErr(w, http.StatusUnauthorized, "请使用管理端会话重新登录")
			return
		}
		next(w, r)
	}
}

func extractAdminToken(r *http.Request) string {
	if c, err := r.Cookie("yijie_admin_token"); err == nil && c.Value != "" {
		return c.Value
	}
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": telemetry.RedactSensitive(msg)})
}

func normalizeMediaDirs(dirs []string, extra string) []string {
	out := make([]string, 0, len(dirs)+1)
	seen := make(map[string]bool)
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		clean := filepath.Clean(trimmed)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	for _, d := range dirs {
		add(d)
	}
	add(extra)
	return out
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// --- Setup Wizard (FR-39) ---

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

	if libName := strings.TrimSpace(req.LibraryName); libName != "" && len(boundDirs) > 0 {
		libType := library.LibraryType(req.LibraryType)
		if libType != library.TypeMovie && libType != library.TypeSeries && libType != library.TypeOther {
			libType = library.TypeMovie
		}
		if lib, lErr := s.lib.CreateLibrary(r.Context(), libName, libType, boundDirs); lErr == nil {
			_, _ = s.tasks.Start(context.Background(), "scan:"+lib.ID, "library_scan", func(ctx context.Context, _ func(string)) error {
				sum, err := s.lib.ScanLibrary(ctx, lib.ID, false)
				if err == nil && s.onLibraryChanged != nil && sum != nil {
					s.onLibraryChanged(lib.ID, sum.NewItemIDs)
				}
				return err
			})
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
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	if sess.User.Role != auth.RoleAdmin {
		_ = s.auth.RevokeRawToken(r.Context(), rawToken)
		writeErr(w, http.StatusForbidden, "仅管理员可登录 Web 管理端")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "yijie_admin_token",
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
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
	http.SetCookie(w, &http.Cookie{Name: "yijie_admin_token", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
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
	MovieCount           int
	SeriesCount          int
	EpisodeCount         int
	MissingCount         int
	NeedsConfirmCount    int
	ScrapeCompleteRate   float64
	OrganizeSuccessRate  float64
	FirstByteP50Ms       int64
	ActivePlaybackCount  int
	UnackAlertsCount     int
	PluginAlerts         int
	TranscodeStatus      string
	ActiveTranscodes     int
	TranscodeFallbacks   int
	PluginStats          telemetry.PluginStatsSummary
	StaleCutoff          string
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

func (s *Server) handleListLibraries(w http.ResponseWriter, r *http.Request) {
	list, err := s.lib.ListLibraries(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string              `json:"name"`
		Type  library.LibraryType `json:"type"`
		Paths []string            `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	lib, err := s.lib.CreateLibrary(r.Context(), req.Name, req.Type, req.Paths)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, lib)
}

func (s *Server) handleDeleteLibrary(w http.ResponseWriter, r *http.Request) {
	if err := s.lib.DeleteLibrary(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScanLibrary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	full := r.URL.Query().Get("full") == "true"
	jobID, err := s.tasks.Start(context.Background(), "scan:"+id, "library_scan", func(ctx context.Context, update func(string)) error {
		update("正在扫描媒体库")
		sum, err := s.lib.ScanLibrary(ctx, id, full)
		if err == nil && sum != nil {
			if len(sum.NewItemIDs) > 0 {
				s.triggerAutoScrape(sum.NewItemIDs)
			}
			if s.onLibraryChanged != nil {
				s.onLibraryChanged(id, sum.NewItemIDs)
			}
		}
		return err
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (s *Server) handleCleanupMissing(w http.ResponseWriter, r *http.Request) {
	n, err := s.lib.CleanupMissing(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"removed": n})
}

func (s *Server) handleAdminItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	libID := q.Get("library_id")
	typ := q.Get("type")
	missing := q.Get("missing")
	search := strings.TrimSpace(q.Get("q"))

	where := []string{"1=1"}
	args := []any{}
	if libID != "" {
		where = append(where, "library_id = ?")
		args = append(args, libID)
	}
	if typ != "" {
		where = append(where, "type = ?")
		args = append(args, typ)
	} else {
		where = append(where, "type IN ('Movie','Series','Video')")
	}
	if missing == "1" || missing == "true" {
		where = append(where, "missing = 1")
	}
	if search != "" {
		where = append(where, "(title LIKE ? OR original_title LIKE ?)")
		args = append(args, "%"+search+"%", "%"+search+"%")
	}

	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, library_id, type, title, original_title, overview, COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0),
		       runtime_ticks, tmdb_id, poster_path, scrape_status, scrape_error, missing, created_at, updated_at
		FROM media_items
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY created_at DESC LIMIT 200
	`, args...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, lid, ityp, title, orig, overview, tmdbID, poster, scStat, scErr, cat, uat string
		var year, sea, ep, miss int
		var ticks int64
		if rows.Scan(&id, &lid, &ityp, &title, &orig, &overview, &year, &sea, &ep, &ticks, &tmdbID, &poster, &scStat, &scErr, &miss, &cat, &uat) == nil {
			out = append(out, map[string]any{
				"id": id, "library_id": lid, "type": ityp, "title": title, "original_title": orig,
				"overview": overview, "year": year, "season_number": sea, "episode_number": ep,
				"runtime_ticks": ticks, "tmdb_id": tmdbID, "has_poster": poster != "",
				"scrape_status": scStat, "scrape_error": scErr, "missing": miss != 0,
				"created_at": cat, "updated_at": uat,
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAdminItemDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var (
		lid, ityp, title, orig, overview, tmdbID, doubanID, imdbID, genresJSON, lockedJSON, nfoPath, poster, scStat, scErr, cat, uat string
		year, sea, ep, miss                                                                                                         int
		ticks                                                                                                                       int64
	)
	err := s.db.QueryRowContext(r.Context(), `
		SELECT library_id, type, title, original_title, overview, COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0),
		       runtime_ticks, tmdb_id, COALESCE(douban_id,''), imdb_id, genres_json, locked_fields_json, nfo_path, poster_path, scrape_status, scrape_error, missing, created_at, updated_at
		FROM media_items WHERE id = ?
	`, id).Scan(&lid, &ityp, &title, &orig, &overview, &year, &sea, &ep, &ticks, &tmdbID, &doubanID, &imdbID, &genresJSON, &lockedJSON, &nfoPath, &poster, &scStat, &scErr, &miss, &cat, &uat)
	if err != nil {
		writeErr(w, http.StatusNotFound, "条目不存在")
		return
	}

	var genres, locked []string
	_ = json.Unmarshal([]byte(genresJSON), &genres)
	_ = json.Unmarshal([]byte(lockedJSON), &locked)

	sources := []map[string]any{}
	sRows, err := s.db.QueryContext(r.Context(), `
		SELECT id, file_path, kind, strm_target, container, video_codec, audio_codec, width, height, size_bytes, probe_status, probe_error, missing
		FROM media_sources WHERE item_id = ?
	`, id)
	if err == nil {
		for sRows.Next() {
			var sid, fp, kind, st, cont, vc, ac, ps, pe string
			var wPx, hPx, sMiss int
			var sz int64
			if sRows.Scan(&sid, &fp, &kind, &st, &cont, &vc, &ac, &wPx, &hPx, &sz, &ps, &pe, &sMiss) == nil {
				sources = append(sources, map[string]any{
					"id": sid, "file_path": fp, "kind": kind, "strm_target": telemetry.RedactURL(st),
					"container": cont, "video_codec": vc, "audio_codec": ac, "width": wPx, "height": hPx,
					"size_bytes": sz, "probe_status": ps, "probe_error": pe, "missing": sMiss != 0,
				})
			}
		}
		_ = sRows.Close()
	}

	subtitles := []map[string]any{}
	subRows, _ := s.db.QueryContext(r.Context(), `SELECT id, source_id, stream_index, file_path, language, title, codec FROM external_subtitles WHERE item_id = ? ORDER BY stream_index ASC`, id)
	if subRows != nil {
		for subRows.Next() {
			var subID, subSrcID, sfp, slang, stitle, scodec string
			var sidx int
			if subRows.Scan(&subID, &subSrcID, &sidx, &sfp, &slang, &stitle, &scodec) == nil {
				subtitles = append(subtitles, map[string]any{
					"id": subID, "source_id": subSrcID, "stream_index": sidx, "file_path": sfp,
					"language": slang, "title": stitle, "codec": scodec,
				})
			}
		}
		_ = subRows.Close()
	}

	var thumbsList []thumbs.ThumbnailRecord
	if s.thumbs != nil {
		thumbsList, _ = s.thumbs.ListThumbnails(r.Context(), id, "")
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "library_id": lid, "type": ityp, "title": title, "original_title": orig,
		"overview": overview, "year": year, "season_number": sea, "episode_number": ep,
		"runtime_ticks": ticks, "tmdb_id": tmdbID, "douban_id": doubanID, "imdb_id": imdbID, "genres": genres,
		"locked_fields": locked, "nfo_path": nfoPath, "has_poster": poster != "",
		"scrape_status": scStat, "scrape_error": scErr, "missing": miss != 0,
		"sources": sources, "subtitles": subtitles, "thumbnails": thumbsList, "created_at": cat, "updated_at": uat,
	})
}

func (s *Server) handleListItemThumbnails(w http.ResponseWriter, r *http.Request) {
	if s.thumbs == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.thumbs.ListThumbnails(r.Context(), r.PathValue("id"), r.URL.Query().Get("kind"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGenerateItemThumbnails(w http.ResponseWriter, r *http.Request) {
	if s.thumbs == nil {
		writeErr(w, http.StatusNotImplemented, "预览图服务未启用")
		return
	}
	var req struct {
		Kind        string `json:"kind"`
		IntervalSec int    `json:"interval_sec"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	list, err := s.thumbs.GenerateItemThumbnails(r.Context(), r.PathValue("id"), req.Kind, req.IntervalSec)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, thumbs.ErrThrottledByPlayback) {
			code = http.StatusTooManyRequests
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDeleteAdminItem(w http.ResponseWriter, r *http.Request) {
	if s.lib == nil {
		writeErr(w, http.StatusNotImplemented, "媒体库服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少条目 ID")
		return
	}
	q := r.URL.Query()
	deleteFiles := parseAdminBoolDefault(q.Get("delete_files"), true)
	deleteFolder := parseAdminBoolDefault(q.Get("delete_folder"), true)

	if s.transcode != nil {
		s.transcode.StopByItemID(id)
	}
	res, err := s.lib.DeleteItem(r.Context(), id, library.DeleteOptions{
		DeleteFiles:  deleteFiles,
		DeleteFolder: deleteFolder,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "媒体条目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if res != nil {
		if s.onLibraryItemsRemoved != nil {
			s.onLibraryItemsRemoved(res.LibraryID, res.DeletedItemIDs)
		} else if s.onLibraryChanged != nil {
			s.onLibraryChanged(res.LibraryID, nil)
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func parseAdminBoolDefault(raw string, def bool) bool {
	if raw = strings.TrimSpace(raw); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return def
}

func (s *Server) handleEditItemMetadata(w http.ResponseWriter, r *http.Request) {
	var edit scraper.EditableMetadata
	if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.scr.EditMetadata(r.Context(), r.PathValue("id"), edit); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScrapeItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExternalID      string `json:"external_id"`
		Provider        string `json:"provider"`
		ForceRemote     bool   `json:"force_remote"`
		OverwriteLocked bool   `json:"overwrite_locked"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.scr.ScrapeItemWithProvider(r.Context(), r.PathValue("id"), req.ExternalID, req.Provider, req.ForceRemote || req.ExternalID != "", req.OverwriteLocked); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScrapeSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	mediaType := r.URL.Query().Get("type")
	provider := r.URL.Query().Get("provider")
	cands, err := s.scr.SearchWithProvider(r.Context(), q, 0, mediaType, provider)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cands)
}

func (s *Server) handleScrapeTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider      string `json:"provider"`
		Query         string `json:"query"`
		TMDBAPIKey    string `json:"tmdb_api_key"`
		TMDBBaseURL   string `json:"tmdb_base_url"`
		DoubanCookie  string `json:"douban_cookie"`
		DoubanBaseURL string `json:"douban_base_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cfgSnap := s.cfg.Get()
	if strings.TrimSpace(req.TMDBAPIKey) != "" && req.TMDBAPIKey != "********" {
		cfgSnap.TMDBAPIKey = strings.TrimSpace(req.TMDBAPIKey)
	}
	if strings.TrimSpace(req.TMDBBaseURL) != "" {
		cfgSnap.TMDBBaseURL = strings.TrimSpace(req.TMDBBaseURL)
	}
	if strings.TrimSpace(req.DoubanCookie) != "" && req.DoubanCookie != "********" {
		cfgSnap.DoubanCookie = strings.TrimSpace(req.DoubanCookie)
	}
	if strings.TrimSpace(req.DoubanBaseURL) != "" {
		cfgSnap.DoubanBaseURL = strings.TrimSpace(req.DoubanBaseURL)
	}
	start := time.Now()
	cands, err := scraper.TestProvider(r.Context(), cfgSnap, req.Provider, req.Query)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sampleTitle, sampleID := "", ""
	if len(cands) > 0 {
		sampleTitle = cands[0].Title
		sampleID = cands[0].ExternalID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"provider":     strings.ToLower(strings.TrimSpace(req.Provider)),
		"count":        len(cands),
		"sample_title": sampleTitle,
		"sample_id":    sampleID,
		"latency_ms":   latency,
	})
}

// --- Watch & Organize ---

func (s *Server) handleListWatchDirs(w http.ResponseWriter, r *http.Request) {
	list, err := s.org.ListWatchDirs(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateWatchDir(w http.ResponseWriter, r *http.Request) {
	var req organize.WatchDir
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	wd, err := s.org.CreateWatchDir(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, wd)
}

func (s *Server) handleDeleteWatchDir(w http.ResponseWriter, r *http.Request) {
	if err := s.org.DeleteWatchDir(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePreviewWatchDir(w http.ResponseWriter, r *http.Request) {
	items, err := s.org.PreviewWatchDir(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handlePollWatchDirs(w http.ResponseWriter, r *http.Request) {
	n, err := s.org.PollOnce(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"created": n})
}

func (s *Server) handleListOrganizeTasks(w http.ResponseWriter, r *http.Request) {
	list, err := s.org.ListTasks(r.Context(), r.URL.Query().Get("status"), 200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleConfirmOrganizeTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title   string `json:"title"`
		Year    int    `json:"year"`
		Season  int    `json:"season"`
		Episode int    `json:"episode"`
		Type    string `json:"type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	t, err := s.org.ConfirmTask(r.Context(), r.PathValue("id"), req.Title, req.Year, req.Season, req.Episode, req.Type)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleExecuteOrganizeTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.org.ExecuteTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleRollbackOrganizeTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.org.RollbackTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// --- Strm & Plugins ---

func (s *Server) handleListStrmTasks(w http.ResponseWriter, r *http.Request) {
	list, err := s.strm.ListStrmTasks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateStrmTask(w http.ResponseWriter, r *http.Request) {
	var req strm.StrmTask
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	t, err := s.strm.CreateStrmTask(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleDeleteStrmTask(w http.ResponseWriter, r *http.Request) {
	if err := s.strm.DeleteStrmTask(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRunStrmTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	count, err := s.strm.RunStrmTask(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"generated": count})
}

func (s *Server) handleListStrmCache(w http.ResponseWriter, r *http.Request) {
	list, err := s.strm.ListDirectLinkCache(r.Context(), 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleListPlugins(w http.ResponseWriter, r *http.Request) {
	list, err := s.plugins.ListPlugins(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

const maxPluginUploadBytes int64 = 256 << 20

func pluginArchiveExt(filename string) string {
	lower := strings.ToLower(strings.TrimSpace(filename))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return ".tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return ".tgz"
	case strings.HasSuffix(lower, ".zip"):
		return ".zip"
	default:
		return ""
	}
}

func saveUploadedPluginArchive(w http.ResponseWriter, r *http.Request) (string, func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPluginUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return "", nil, fmt.Errorf("解析上传表单失败（单文件上限 256MB）: %w", err)
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		file, hdr, err = r.FormFile("archive")
		if err != nil {
			return "", nil, fmt.Errorf("请上传插件安装包文件（表单字段 file）")
		}
	}
	defer file.Close()

	ext := pluginArchiveExt(hdr.Filename)
	if ext == "" {
		return "", nil, fmt.Errorf("不支持的插件包格式 %q，仅支持 .tar.gz / .tgz / .zip", hdr.Filename)
	}

	tmp, err := os.CreateTemp("", "yijie-plugin-upload-*"+ext)
	if err != nil {
		return "", nil, fmt.Errorf("创建临时上传文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	written, copyErr := io.Copy(tmp, io.LimitReader(file, maxPluginUploadBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("写入插件安装包失败: %w", copyErr)
	}
	if closeErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("关闭临时文件失败: %w", closeErr)
	}
	if written == 0 {
		cleanup()
		return "", nil, fmt.Errorf("上传的插件安装包为空")
	}
	if written > maxPluginUploadBytes {
		cleanup()
		return "", nil, fmt.Errorf("插件安装包超过 256MB 大小限制")
	}
	return tmpPath, cleanup, nil
}

func (s *Server) handleInstallPlugin(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		tmpPath, cleanup, err := saveUploadedPluginArchive(w, r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		defer cleanup()
		rec, err := s.plugins.InstallFromArchive(r.Context(), tmpPath)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rec)
		return
	}

	var req struct {
		ArchivePath string          `json:"archive_path"`
		BinaryPath  string          `json:"binary_path"`
		Manifest    plugin.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	var (
		rec *pluginmgr.PluginRecord
		err error
	)
	if req.ArchivePath != "" {
		rec, err = s.plugins.InstallFromArchive(r.Context(), req.ArchivePath)
	} else {
		rec, err = s.plugins.InstallFromBinary(r.Context(), req.Manifest, req.BinaryPath)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleUpgradePlugin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		tmpPath, cleanup, err := saveUploadedPluginArchive(w, r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		defer cleanup()
		if err := s.plugins.UpgradeFromArchive(r.Context(), id, tmpPath); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	var req struct {
		ArchivePath string          `json:"archive_path"`
		BinaryPath  string          `json:"binary_path"`
		Manifest    plugin.Manifest `json:"manifest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	var err error
	if req.ArchivePath != "" {
		err = s.plugins.UpgradeFromArchive(r.Context(), id, req.ArchivePath)
	} else {
		err = s.plugins.Upgrade(r.Context(), id, req.Manifest, req.BinaryPath)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePluginSandbox(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.plugins.SandboxReport())
}

func (s *Server) handleEnablePlugin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RiskConfirmed     bool `json:"risk_confirmed"`
		DegradedConfirmed bool `json:"degraded_confirmed"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.plugins.Enable(r.Context(), r.PathValue("id"), req.RiskConfirmed, req.DegradedConfirmed); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDisablePlugin(w http.ResponseWriter, r *http.Request) {
	if err := s.plugins.Disable(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUninstallPlugin(w http.ResponseWriter, r *http.Request) {
	purge := r.URL.Query().Get("purge") == "true"
	if err := s.plugins.Uninstall(r.Context(), r.PathValue("id"), purge); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetPluginConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.plugins.GetMaskedConfig(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSetPluginConfig(w http.ResponseWriter, r *http.Request) {
	var cfgMap map[string]string
	if err := json.NewDecoder(r.Body).Decode(&cfgMap); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.plugins.SetConfig(r.Context(), r.PathValue("id"), cfgMap); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func cleanVirtualDirPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "/"
	}
	return "/" + strings.Join(out, "/")
}

func parentVirtualDirPath(clean string) string {
	if clean == "/" {
		return ""
	}
	idx := strings.LastIndexByte(clean, '/')
	if idx <= 0 {
		return "/"
	}
	return clean[:idx]
}

func (s *Server) handleBrowsePluginDirs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cli, err := s.plugins.GetClient(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "插件未运行，请先启用插件并确保配置有效")
		return
	}
	target := cleanVirtualDirPath(r.URL.Query().Get("path"))
	resp, err := cli.ListDir(r.Context(), plugin.ListDirRequest{
		Path:     target,
		PageSize: 500,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	type dirItem struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		FileID string `json:"file_id,omitempty"`
	}
	entries := make([]dirItem, 0)
	for _, e := range resp.Entries {
		if !e.IsDir || strings.TrimSpace(e.Name) == "" {
			continue
		}
		childPath := "/" + strings.TrimPrefix(e.Name, "/")
		if target != "/" {
			childPath = target + "/" + strings.TrimPrefix(e.Name, "/")
		}
		entries = append(entries, dirItem{
			Name:   e.Name,
			Path:   cleanVirtualDirPath(childPath),
			FileID: e.FileID,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"path":    target,
		"parent":  parentVirtualDirPath(target),
		"entries": entries,
	})
}

func (s *Server) handleStartPluginQRAuth(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		App string `json:"app"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	resp, err := s.plugins.StartQRAuth(r.Context(), id, req.App)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePollPluginQRAuth(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		writeErr(w, http.StatusBadRequest, "缺少 session_id")
		return
	}
	resp, err := s.plugins.PollQRAuth(r.Context(), id, sessionID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetPluginLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"lines": s.plugins.GetLogs(r.PathValue("id"))})
}

func (s *Server) handlePluginStats(w http.ResponseWriter, r *http.Request) {
	if s.events == nil {
		writeJSON(w, http.StatusOK, telemetry.PluginStatsSummary{})
		return
	}
	summary, err := s.events.GetPluginStats(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handlePluginL2Search(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keyword   string `json:"keyword"`
		MediaType string `json:"media_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2Search(r.Context(), r.PathValue("id"), req.Keyword, req.MediaType)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2AddOffline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Resource  string `json:"resource"`
		TargetDir string `json:"target_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2AddOffline(r.Context(), r.PathValue("id"), req.Resource, req.TargetDir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2Download(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Resource  string `json:"resource"`
		TargetDir string `json:"target_dir"`
		Filename  string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	resp, err := s.plugins.L2Download(r.Context(), r.PathValue("id"), req.Resource, req.TargetDir, req.Filename)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePluginL2TaskStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := s.plugins.L2TaskStatus(r.Context(), r.PathValue("id"), r.PathValue("taskId"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Users & Devices ---

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username  string    `json:"username"`
		Password  string    `json:"password"`
		Role      auth.Role `json:"role"`
		CanDelete *bool     `json:"can_delete"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	u, err := s.auth.CreateUser(r.Context(), req.Username, req.Password, req.Role)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.CanDelete != nil && *req.CanDelete != u.AllowsDelete() {
		if err := s.auth.SetUserCanDelete(r.Context(), u.ID, *req.CanDelete); err == nil {
			u.CanDelete = u.Role == auth.RoleAdmin || *req.CanDelete
		}
	}
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleSetUserDeletePermission(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CanDelete bool `json:"can_delete"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.auth.SetUserCanDelete(r.Context(), r.PathValue("id"), req.CanDelete); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "can_delete": req.CanDelete})
}

func (s *Server) handleDisableUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disabled bool `json:"disabled"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.auth.SetUserDisabled(r.Context(), r.PathValue("id"), req.Disabled); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.DeleteUser(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListActiveTokens(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.RevokeTokenByID(r.Context(), r.PathValue("tokenId")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- System Probe, Settings, Tasks, Logs, Backup, ContractTest ---

func (s *Server) handleGetProbe(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.probeData)
}

func (s *Server) handleRunProbe(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	s.probeData = probe.DetectSystem(r.Context(), c.FFprobePath, c.FFmpegPath)
	writeJSON(w, http.StatusOK, s.probeData)
}

func (s *Server) handleTranscodeBenchmark(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	var req struct {
		Backend    string `json:"backend"`
		DevicePath string `json:"device_path"`
		Preset     string `json:"preset"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Backend == "" {
		req.Backend = c.TranscodeBackend
	}
	if req.DevicePath == "" {
		req.DevicePath = c.TranscodeDevice
	}
	if req.Preset == "" {
		req.Preset = c.TranscodePreset
	}
	res := probe.RunHardwareBenchmark(r.Context(), c.FFmpegPath, req.Backend, req.DevicePath, req.Preset)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListTranscodeSessions(w http.ResponseWriter, r *http.Request) {
	out := []transcode.SessionInfo{}
	if s.transcode != nil {
		out = s.transcode.ListActive()
	}
	// Also append recent stopped/failed DB sessions not already in memory.
	seen := make(map[string]bool, len(out))
	for _, x := range out {
		seen[x.ID] = true
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, play_session_id, user_id, item_id, media_source_id, format, requested_backend, actual_backend, fallback_reason, bitrate, start_ticks, subtitle_method, status, temp_dir, started_at
		FROM transcode_sessions ORDER BY started_at DESC LIMIT 30
	`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var x transcode.SessionInfo
			if rows.Scan(&x.ID, &x.PlaySessionID, &x.UserID, &x.ItemID, &x.MediaSourceID, &x.Format, &x.RequestedBackend, &x.ActualBackend, &x.FallbackReason, &x.Bitrate, &x.StartTicks, &x.SubtitleMethod, &x.Status, &x.TempDir, &x.StartedAt) == nil {
				if !seen[x.ID] {
					out = append(out, x)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStopTranscodeSession(w http.ResponseWriter, r *http.Request) {
	if s.transcode == nil {
		writeErr(w, http.StatusNotImplemented, "转码服务未启用")
		return
	}
	ok := s.transcode.StopSession(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"stopped": ok})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	// SEC-02: mask TMDB API key & Douban cookie in GET response.
	maskedKey := ""
	if c.TMDBAPIKey != "" {
		maskedKey = "********"
	}
	maskedDoubanCookie := ""
	if c.DoubanCookie != "" {
		maskedDoubanCookie = "********"
	}
	primaryProv := c.ScrapePrimaryProvider
	if primaryProv == "" {
		primaryProv = "tmdb"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"server_id":                      c.ServerID,
		"server_name":                    c.ServerName,
		"language":                       c.Language,
		"media_dirs":                     nonNilStrings(c.MediaDirs),
		"scrape_primary_provider":        primaryProv,
		"scrape_fallback_enabled":        c.ScrapeFallbackEnabled,
		"enable_tmdb":                    c.EnableTMDB,
		"has_tmdb_api_key":               c.TMDBAPIKey != "",
		"tmdb_api_key_masked":            maskedKey,
		"tmdb_base_url":                  c.TMDBBaseURL,
		"tmdb_image_base_url":            c.TMDBImageBaseURL,
		"enable_douban":                  c.EnableDouban,
		"has_douban_cookie":              c.DoubanCookie != "",
		"douban_cookie_masked":           maskedDoubanCookie,
		"douban_base_url":                c.DoubanBaseURL,
		"metadata_languages":             c.MetadataLanguages,
		"min_free_space_mb":        c.MinFreeSpaceMB,
		"watch_stable_seconds":     c.WatchStableSeconds,
		"watch_min_size_mb":        c.WatchMinSizeMB,
		"direct_link_max_ttl_sec":  c.DirectLinkMaxTTLSec,
		"plugin_timeout_sec":       c.PluginTimeoutSec,
		"login_max_failures":       c.LoginMaxFailures,
		"login_lock_minutes":       c.LoginLockMinutes,
		"admin_session_days":       c.AdminSessionDays,
		"played_threshold_pct":     c.PlayedThresholdPct,
		"resume_min_pct":           c.ResumeMinPct,
		"resume_min_rem_minutes":   c.ResumeMinRemMinutes,
		"log_level":                c.LogLevel,
		"telemetry_retention_days": c.TelemetryRetention,
		"trusted_proxies":          c.TrustedProxies,
		"allowed_lan_hosts":        c.AllowedLANHosts,
		"enable_transcoding":              c.EnableTranscoding,
		"enable_adaptive_transcoding":     c.EnableAdaptiveTranscoding,
		"enable_experimental_hw_backends": c.EnableExperimentalHWBackends,
		"transcode_backend":              c.TranscodeBackend,
		"transcode_device":         c.TranscodeDevice,
		"transcode_format":         c.TranscodeFormat,
		"transcode_preset":         c.TranscodePreset,
		"transcode_max_concurrent": c.TranscodeMaxConcurrent,
		"transcode_throttle_secs":  c.TranscodeThrottleSecs,
		"transcode_min_free_mb":    c.TranscodeMinFreeMB,
		"enable_preview_thumbnails": c.EnablePreviewThumbnails,
		"config_dir":               s.cfg.ConfigDir(),
		"data_dir":                 s.cfg.DataDir(),
		"backups_dir":              s.cfg.BackupsDir(),
		"transcode_dir":            s.cfg.TranscodeDir(),
		"app_name":                 config.AppName,
		"app_version":              config.AppVersion,
		"git_commit":               config.GitCommit,
		"build_time":               config.BuildTime,
		"jellyfin_version":         config.JellyfinVer,
		"sandbox_status":           s.plugins.SandboxReport(),
	})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerName              *string   `json:"server_name"`
		Language                *string   `json:"language"`
		MediaDirs               *[]string `json:"media_dirs"`
		ScrapePrimaryProvider   *string   `json:"scrape_primary_provider"`
		ScrapeFallbackEnabled   *bool     `json:"scrape_fallback_enabled"`
		EnableTMDB              *bool     `json:"enable_tmdb"`
		TMDBAPIKey              *string   `json:"tmdb_api_key"`
		TMDBBaseURL             *string   `json:"tmdb_base_url"`
		TMDBImageBaseURL        *string   `json:"tmdb_image_base_url"`
		EnableDouban            *bool     `json:"enable_douban"`
		DoubanCookie            *string   `json:"douban_cookie"`
		DoubanBaseURL           *string   `json:"douban_base_url"`
		MetadataLanguages       []string `json:"metadata_languages"`
		MinFreeSpaceMB          *int64   `json:"min_free_space_mb"`
		WatchStableSeconds      *int     `json:"watch_stable_seconds"`
		WatchMinSizeMB          *int64   `json:"watch_min_size_mb"`
		DirectLinkMaxTTLSec     *int     `json:"direct_link_max_ttl_sec"`
		PluginTimeoutSec        *int     `json:"plugin_timeout_sec"`
		LogLevel                *string  `json:"log_level"`
		PlayedThresholdPct      *float64 `json:"played_threshold_pct"`
		ResumeMinPct            *float64 `json:"resume_min_pct"`
		EnableTranscoding            *bool    `json:"enable_transcoding"`
		EnableAdaptiveTranscoding    *bool    `json:"enable_adaptive_transcoding"`
		EnableExperimentalHWBackends *bool    `json:"enable_experimental_hw_backends"`
		TranscodeBackend             *string  `json:"transcode_backend"`
		TranscodeDevice         *string  `json:"transcode_device"`
		TranscodeFormat         *string  `json:"transcode_format"`
		TranscodePreset         *string  `json:"transcode_preset"`
		TranscodeMaxConcurrent  *int     `json:"transcode_max_concurrent"`
		TranscodeThrottleSecs   *int     `json:"transcode_throttle_secs"`
		TranscodeMinFreeMB      *int64   `json:"transcode_min_free_mb"`
		EnablePreviewThumbnails *bool    `json:"enable_preview_thumbnails"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	err := s.cfg.Update(func(c *config.Config) error {
		if req.ServerName != nil && strings.TrimSpace(*req.ServerName) != "" {
			c.ServerName = strings.TrimSpace(*req.ServerName)
		}
		if req.Language != nil && *req.Language != "" {
			c.Language = *req.Language
		}
		if req.MediaDirs != nil {
			dirs := normalizeMediaDirs(*req.MediaDirs, "")
			for _, d := range dirs {
				if err := library.ValidateDirAccessible(d, false); err != nil {
					return err
				}
			}
			c.MediaDirs = dirs
		}
		if req.ScrapePrimaryProvider != nil && strings.TrimSpace(*req.ScrapePrimaryProvider) != "" {
			sp := strings.ToLower(strings.TrimSpace(*req.ScrapePrimaryProvider))
			if sp != "tmdb" && sp != "douban" {
				return fmt.Errorf("不支持的主刮削源: %s", sp)
			}
			c.ScrapePrimaryProvider = sp
		}
		if req.ScrapeFallbackEnabled != nil {
			c.ScrapeFallbackEnabled = *req.ScrapeFallbackEnabled
		}
		if req.EnableTMDB != nil {
			c.EnableTMDB = *req.EnableTMDB
		}
		if req.TMDBAPIKey != nil && *req.TMDBAPIKey != "********" {
			c.TMDBAPIKey = strings.TrimSpace(*req.TMDBAPIKey)
			s.scr.ResumeAutoScrape()
		}
		if req.TMDBBaseURL != nil {
			c.TMDBBaseURL = strings.TrimSpace(*req.TMDBBaseURL)
		}
		if req.TMDBImageBaseURL != nil {
			c.TMDBImageBaseURL = strings.TrimSpace(*req.TMDBImageBaseURL)
		}
		if req.EnableDouban != nil {
			c.EnableDouban = *req.EnableDouban
		}
		if req.DoubanCookie != nil && *req.DoubanCookie != "********" {
			c.DoubanCookie = strings.TrimSpace(*req.DoubanCookie)
			s.scr.ResumeAutoScrape()
		}
		if req.DoubanBaseURL != nil {
			c.DoubanBaseURL = strings.TrimSpace(*req.DoubanBaseURL)
		}
		if len(req.MetadataLanguages) > 0 {
			c.MetadataLanguages = req.MetadataLanguages
		}
		if req.MinFreeSpaceMB != nil && *req.MinFreeSpaceMB > 0 {
			c.MinFreeSpaceMB = *req.MinFreeSpaceMB
		}
		if req.WatchStableSeconds != nil && *req.WatchStableSeconds > 0 {
			c.WatchStableSeconds = *req.WatchStableSeconds
		}
		if req.WatchMinSizeMB != nil && *req.WatchMinSizeMB >= 0 {
			c.WatchMinSizeMB = *req.WatchMinSizeMB
		}
		if req.DirectLinkMaxTTLSec != nil && *req.DirectLinkMaxTTLSec > 0 {
			c.DirectLinkMaxTTLSec = *req.DirectLinkMaxTTLSec
		}
		if req.PluginTimeoutSec != nil && *req.PluginTimeoutSec > 0 {
			c.PluginTimeoutSec = *req.PluginTimeoutSec
		}
		if req.LogLevel != nil {
			c.LogLevel = *req.LogLevel
			if s.logger != nil {
				s.logger.SetLevel(*req.LogLevel)
			}
		}
		if req.PlayedThresholdPct != nil && *req.PlayedThresholdPct > 0 && *req.PlayedThresholdPct <= 100 {
			c.PlayedThresholdPct = *req.PlayedThresholdPct
		}
		if req.ResumeMinPct != nil && *req.ResumeMinPct >= 0 && *req.ResumeMinPct < 100 {
			c.ResumeMinPct = *req.ResumeMinPct
		}
		if req.EnableTranscoding != nil {
			c.EnableTranscoding = *req.EnableTranscoding
		}
		if req.EnableAdaptiveTranscoding != nil {
			c.EnableAdaptiveTranscoding = *req.EnableAdaptiveTranscoding
		}
		if req.EnableExperimentalHWBackends != nil {
			c.EnableExperimentalHWBackends = *req.EnableExperimentalHWBackends
		}
		if req.TranscodeBackend != nil && strings.TrimSpace(*req.TranscodeBackend) != "" {
			bk := strings.ToLower(strings.TrimSpace(*req.TranscodeBackend))
			if (bk == "qsv" || bk == "nvenc" || bk == "rkmpp" || bk == "v4l2") && !c.EnableExperimentalHWBackends {
				return fmt.Errorf("实验级硬解后端（%s）默认关闭，请先开启实验级后端选项", bk)
			}
			c.TranscodeBackend = bk
		}
		if req.TranscodeDevice != nil {
			c.TranscodeDevice = strings.TrimSpace(*req.TranscodeDevice)
		}
		if req.TranscodeFormat != nil && (*req.TranscodeFormat == "ts" || *req.TranscodeFormat == "fmp4") {
			c.TranscodeFormat = *req.TranscodeFormat
		}
		if req.TranscodePreset != nil && strings.TrimSpace(*req.TranscodePreset) != "" {
			c.TranscodePreset = strings.TrimSpace(*req.TranscodePreset)
		}
		if req.TranscodeMaxConcurrent != nil && *req.TranscodeMaxConcurrent > 0 && *req.TranscodeMaxConcurrent <= 16 {
			c.TranscodeMaxConcurrent = *req.TranscodeMaxConcurrent
		}
		if req.TranscodeThrottleSecs != nil && *req.TranscodeThrottleSecs > 0 {
			c.TranscodeThrottleSecs = *req.TranscodeThrottleSecs
		}
		if req.TranscodeMinFreeMB != nil && *req.TranscodeMinFreeMB >= 100 {
			c.TranscodeMinFreeMB = *req.TranscodeMinFreeMB
		}
		if req.EnablePreviewThumbnails != nil {
			c.EnablePreviewThumbnails = *req.EnablePreviewThumbnails
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListBackgroundTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.tasks.List())
}

func (s *Server) handleGetSystemLogs(w http.ResponseWriter, _ *http.Request) {
	logFile := filepath.Join(s.cfg.LogsDir(), "yijie.log")
	f, err := os.Open(logFile)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"lines": []string{}})
		return
	}
	defer f.Close()
	raw, _ := io.ReadAll(io.LimitReader(f, 256*1024))
	allLines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(allLines) > 150 {
		allLines = allLines[len(allLines)-150:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": allLines})
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	list, err := db.ListBackups(r.Context(), s.cfg.BackupsDir(), true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	ts := time.Now().UTC().Format("20060102-150405")
	dest := filepath.Join(s.cfg.BackupsDir(), "yijie-backup-"+ts+".db")
	escaped := strings.ReplaceAll(dest, "'", "''")
	if _, err := s.db.ExecContext(r.Context(), "VACUUM INTO '"+escaped+"'"); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"backup_path": dest})
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BackupName string `json:"backup_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := filepath.Base(strings.TrimSpace(req.BackupName))
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(name, ".db") {
		writeErr(w, http.StatusBadRequest, "无效的备份文件名")
		return
	}
	bakPath := filepath.Join(s.cfg.BackupsDir(), name)
	if err := db.VerifyBackupIntegrity(r.Context(), bakPath); err != nil {
		writeErr(w, http.StatusBadRequest, "备份完整性校验失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"verified":    true,
		"backup_path": bakPath,
		"target_db":   s.cfg.DBPath(),
		"message":     "备份完整性检查通过。出于安全考虑，请先停止 YiJie 服务进程，再恢复该备份副本并配合原配置/密钥启动目标版本。",
	})
}

func (s *Server) handleRunContractTest(w http.ResponseWriter, r *http.Request) {
	if s.contract == nil {
		writeErr(w, http.StatusNotImplemented, "契约测试未挂载")
		return
	}
	rep, err := s.contract.RunReport(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleExportUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未挂载")
		return
	}
	archive, man, err := s.cfgpkg.ExportUnifiedBackup(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if r.URL.Query().Get("format") == "json" {
		writeJSON(w, http.StatusOK, map[string]any{
			"filename":       "yijie-unified-backup.tar.gz",
			"archive_base64": base64.StdEncoding.EncodeToString(archive),
			"manifest":       man,
		})
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="yijie-unified-backup.tar.gz"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) handlePreflightUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未挂载")
		return
	}
	var req struct {
		ArchiveBase64 string `json:"archive_base64"`
		ValidateDirs  bool   `json:"validate_dirs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.ArchiveBase64))
	if err != nil || len(raw) == 0 {
		writeErr(w, http.StatusBadRequest, "无效的备份包 base64 内容")
		return
	}
	rep, err := s.cfgpkg.PreflightUnifiedBackup(r.Context(), raw, req.ValidateDirs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleRestoreUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未挂载")
		return
	}
	var req struct {
		ArchiveBase64 string            `json:"archive_base64"`
		ValidateDirs  bool              `json:"validate_dirs"`
		Refills       map[string]string `json:"refills"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.ArchiveBase64))
	if err != nil || len(raw) == 0 {
		writeErr(w, http.StatusBadRequest, "无效的备份包 base64 内容")
		return
	}
	rep, err := s.cfgpkg.RestoreUnifiedBackup(r.Context(), raw, cfgpkg.ImportOptions{
		ValidateDirs: req.ValidateDirs,
		Refills:      req.Refills,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleExportConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未挂载")
		return
	}
	bundle, err := s.cfgpkg.Export(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

func (s *Server) handleSetupConfigPreflight(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	s.handlePreflightConfigBundle(w, r)
}

func (s *Server) handleSetupConfigImport(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	s.handleImportConfigBundle(w, r)
}

func (s *Server) handlePreflightConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未挂载")
		return
	}
	var req struct {
		Bundle       cfgpkg.ConfigBundle `json:"bundle"`
		ValidateDirs bool                `json:"validate_dirs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "配置包 JSON 格式错误")
		return
	}
	rep := s.cfgpkg.Preflight(r.Context(), req.Bundle, req.ValidateDirs)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleImportConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未挂载")
		return
	}
	var req struct {
		Bundle       cfgpkg.ConfigBundle `json:"bundle"`
		ValidateDirs bool                `json:"validate_dirs"`
		Refills      map[string]string   `json:"refills"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "配置包 JSON 格式错误")
		return
	}
	rep, err := s.cfgpkg.Import(r.Context(), req.Bundle, cfgpkg.ImportOptions{
		ValidateDirs: req.ValidateDirs,
		Refills:      req.Refills,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
