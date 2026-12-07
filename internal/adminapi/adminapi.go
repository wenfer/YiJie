package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"yijie/internal/auth"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/organize"
	"yijie/internal/pluginmgr"
	"yijie/internal/probe"
	"yijie/internal/scraper"
	"yijie/internal/strm"
	"yijie/internal/tasks"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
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
	livetv    *livetv.Service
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
	onAuthorizeQuickConnect func(code, userID string) error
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
	LiveTV                *livetv.Service
	Transcode             *transcode.Manager
	Thumbs                *thumbs.Service
	CfgPkg                *cfgpkg.Service
	Tasks                 *tasks.Manager
	Events                *telemetry.EventStore
	Logger                *telemetry.Logger
	Contract              ContractRunner
	OnLibraryChanged      func(libraryID string, itemIDs []string)
	OnLibraryItemsRemoved func(libraryID string, itemIDs []string)
	OnAuthorizeQuickConnect func(code, userID string) error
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
		livetv:    d.LiveTV,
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
		onAuthorizeQuickConnect: d.OnAuthorizeQuickConnect,
		probeData:             probe.DetectSystem(context.Background(), c.FFprobePath, c.FFmpegPath),
		mux:       http.NewServeMux(),
	}
	if s.org != nil && s.scr != nil {
		s.org.SetOnNewItems(func(ctx context.Context, ids []string) {
			s.TriggerAutoScrape(ids)
		})
	}
	s.registerRoutes()
	return s
}

// TriggerAutoScrape launches an async auto-scrape job for newly added media items.
func (s *Server) TriggerAutoScrape(itemIDs []string) {
	if s.scr == nil || len(itemIDs) == 0 || s.scr.IsAutoScrapeStopped() {
		return
	}
	_, _ = s.tasks.Start(context.Background(), "autoscrape:"+itemIDs[0], "auto_scrape", func(ctx context.Context, update func(string)) error {
		update("正在自动刮削新入库条目")
		touchedLibs := make(map[string]bool)
		for _, id := range itemIDs {
			if ctx.Err() != nil || s.scr.IsAutoScrapeStopped() {
				break
			}
			_ = s.scr.ScrapeItem(ctx, id, "", false, false)
			if s.db != nil {
				var libID string
				if s.db.QueryRowContext(ctx, `SELECT library_id FROM media_items WHERE id = ?`, id).Scan(&libID) == nil && libID != "" {
					touchedLibs[libID] = true
				}
			}
		}
		if s.lib != nil && ctx.Err() == nil {
			for libID := range touchedLibs {
				_, _, _ = s.lib.GenerateLibraryCover(ctx, libID, false)
			}
		}
		return nil
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	s.mux.ServeHTTP(w, r)
}

func isSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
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
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.requirePerm(auth.PermAdminAccess, s.handleLogout))
	s.mux.HandleFunc("GET /api/v1/auth/me", s.requirePerm(auth.PermAdminAccess, s.handleMe))

	// Dashboard & Metrics (FR-40 / NFR-09)
	s.mux.HandleFunc("GET /api/v1/dashboard", s.requirePerm(auth.PermAdminAccess, s.handleDashboard))
	s.mux.HandleFunc("GET /api/v1/metrics", s.requirePerm(auth.PermAdminSettings, s.handlePrometheusMetrics))
	s.mux.HandleFunc("GET /metrics", s.requirePerm(auth.PermAdminSettings, s.handlePrometheusMetrics))
	s.mux.HandleFunc("POST /api/v1/alerts/{id}/ack", s.requirePerm(auth.PermAdminAccess, s.handleAckAlert))

	// Libraries & Media Items (D04/D06/D14)
	s.mux.HandleFunc("GET /api/v1/libraries", s.requireAnyPerm([]string{auth.PermAdminLibraries, auth.PermAdminUsers, auth.PermAdminOrganize}, s.handleListLibraries))
	s.mux.HandleFunc("POST /api/v1/libraries", s.requirePerm(auth.PermAdminLibraries, s.handleCreateLibrary))
	s.mux.HandleFunc("PUT /api/v1/libraries/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleUpdateLibrary))
	s.mux.HandleFunc("DELETE /api/v1/libraries/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cover", s.requirePerm(auth.PermAdminLibraries, s.handleUploadLibraryCover))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cover/generate", s.requirePerm(auth.PermAdminLibraries, s.handleGenerateLibraryCover))
	s.mux.HandleFunc("DELETE /api/v1/libraries/{id}/cover", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteLibraryCover))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/scan", s.requirePerm(auth.PermAdminLibraries, s.handleScanLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/scrape", s.requirePerm(auth.PermAdminLibraries, s.handleScrapeLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cleanup-missing", s.requirePerm(auth.PermAdminLibraries, s.handleCleanupMissing))

	s.mux.HandleFunc("GET /api/v1/items", s.requirePerm(auth.PermAdminLibraries, s.handleAdminItems))
	s.mux.HandleFunc("GET /api/v1/items/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleAdminItemDetail))
	s.mux.HandleFunc("PATCH /api/v1/items/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleEditItemMetadata))
	s.mux.HandleFunc("DELETE /api/v1/items/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteAdminItem))
	s.mux.HandleFunc("POST /api/v1/items/{id}/probe", s.requirePerm(auth.PermAdminLibraries, s.handleReprobeItem))
	s.mux.HandleFunc("POST /api/v1/items/{id}/scrape", s.requirePerm(auth.PermAdminLibraries, s.handleScrapeItem))
	s.mux.HandleFunc("GET /api/v1/items/{id}/thumbnails", s.requirePerm(auth.PermAdminLibraries, s.handleListItemThumbnails))
	s.mux.HandleFunc("POST /api/v1/items/{id}/thumbnails", s.requirePerm(auth.PermAdminLibraries, s.handleGenerateItemThumbnails))
	s.mux.HandleFunc("GET /api/v1/items/{id}/subtitles/search", s.requirePerm(auth.PermAdminLibraries, s.handleSearchItemSubtitles))
	s.mux.HandleFunc("POST /api/v1/items/{id}/subtitles/download", s.requirePerm(auth.PermAdminLibraries, s.handleDownloadItemSubtitle))
	s.mux.HandleFunc("DELETE /api/v1/items/{id}/subtitles/{subId}", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteItemSubtitle))
	s.mux.HandleFunc("GET /api/v1/scrape/search", s.requirePerm(auth.PermAdminLibraries, s.handleScrapeSearch))
	s.mux.HandleFunc("POST /api/v1/scrape/test", s.requirePerm(auth.PermAdminLibraries, s.handleScrapeTest))

	// Watch & Organize (D05/D14)
	s.mux.HandleFunc("GET /api/v1/watch-dirs", s.requirePerm(auth.PermAdminOrganize, s.handleListWatchDirs))
	s.mux.HandleFunc("POST /api/v1/watch-dirs", s.requirePerm(auth.PermAdminOrganize, s.handleCreateWatchDir))
	s.mux.HandleFunc("PUT /api/v1/watch-dirs/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleUpdateWatchDir))
	s.mux.HandleFunc("DELETE /api/v1/watch-dirs/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleDeleteWatchDir))
	s.mux.HandleFunc("GET /api/v1/watch-dirs/{id}/preview", s.requirePerm(auth.PermAdminOrganize, s.handlePreviewWatchDir))
	s.mux.HandleFunc("POST /api/v1/watch-dirs/poll", s.requirePerm(auth.PermAdminOrganize, s.handlePollWatchDirs))
	s.mux.HandleFunc("GET /api/v1/organize/tasks", s.requirePerm(auth.PermAdminOrganize, s.handleListOrganizeTasks))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/execute-pending", s.requirePerm(auth.PermAdminOrganize, s.handleExecutePendingOrganizeTasks))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/confirm", s.requirePerm(auth.PermAdminOrganize, s.handleConfirmOrganizeTask))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/execute", s.requirePerm(auth.PermAdminOrganize, s.handleExecuteOrganizeTask))
	s.mux.HandleFunc("POST /api/v1/organize/tasks/{id}/rollback", s.requirePerm(auth.PermAdminOrganize, s.handleRollbackOrganizeTask))

	// Strm & DirectLink (D11/D12/D15)
	s.mux.HandleFunc("GET /api/v1/strm/tasks", s.requirePerm(auth.PermAdminOrganize, s.handleListStrmTasks))
	s.mux.HandleFunc("POST /api/v1/strm/tasks", s.requirePerm(auth.PermAdminOrganize, s.handleCreateStrmTask))
	s.mux.HandleFunc("PUT /api/v1/strm/tasks/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleUpdateStrmTask))
	s.mux.HandleFunc("DELETE /api/v1/strm/tasks/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleDeleteStrmTask))
	s.mux.HandleFunc("POST /api/v1/strm/tasks/{id}/run", s.requirePerm(auth.PermAdminOrganize, s.handleRunStrmTask))
	s.mux.HandleFunc("GET /api/v1/strm/cache", s.requirePerm(auth.PermAdminOrganize, s.handleListStrmCache))
	s.mux.HandleFunc("DELETE /api/v1/strm/cache", s.requirePerm(auth.PermAdminOrganize, s.handleClearStrmCache))

	// Live TV (IPTV)
	s.mux.HandleFunc("GET /api/v1/livetv/sources", s.requirePerm(auth.PermAdminLiveTV, s.handleListLiveSources))
	s.mux.HandleFunc("POST /api/v1/livetv/sources", s.requirePerm(auth.PermAdminLiveTV, s.handleCreateLiveSource))
	s.mux.HandleFunc("PUT /api/v1/livetv/sources/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleUpdateLiveSource))
	s.mux.HandleFunc("DELETE /api/v1/livetv/sources/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleDeleteLiveSource))
	s.mux.HandleFunc("POST /api/v1/livetv/sources/{id}/sync", s.requirePerm(auth.PermAdminLiveTV, s.handleSyncLiveSource))
	s.mux.HandleFunc("GET /api/v1/livetv/channels", s.requirePerm(auth.PermAdminLiveTV, s.handleListLiveChannels))
	s.mux.HandleFunc("PATCH /api/v1/livetv/channels/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleUpdateLiveChannel))
	s.mux.HandleFunc("DELETE /api/v1/livetv/channels/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleDeleteLiveChannel))
	s.mux.HandleFunc("POST /api/v1/livetv/channels/batch-enable", s.requirePerm(auth.PermAdminLiveTV, s.handleBatchEnableLiveChannels))
	s.mux.HandleFunc("GET /api/v1/livetv/playlist.m3u", s.requirePerm(auth.PermAdminLiveTV, s.handleExportLiveM3U))

	// Plugins (D10/D15/D29/D31/D46)
	s.mux.HandleFunc("GET /api/v1/plugins", s.requireAnyPerm([]string{auth.PermAdminPlugins, auth.PermAdminOrganize}, s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugins/stats", s.requirePerm(auth.PermAdminPlugins, s.handlePluginStats))
	s.mux.HandleFunc("GET /api/v1/plugins/sandbox", s.requirePerm(auth.PermAdminPlugins, s.handlePluginSandbox))
	s.mux.HandleFunc("POST /api/v1/plugins/install", s.requirePerm(auth.PermAdminPlugins, s.handleInstallPlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/upgrade", s.requirePerm(auth.PermAdminPlugins, s.handleUpgradePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/enable", s.requirePerm(auth.PermAdminPlugins, s.handleEnablePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/disable", s.requirePerm(auth.PermAdminPlugins, s.handleDisablePlugin))
	s.mux.HandleFunc("DELETE /api/v1/plugins/{id}", s.requirePerm(auth.PermAdminPlugins, s.handleUninstallPlugin))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/config", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginConfig))
	s.mux.HandleFunc("PUT /api/v1/plugins/{id}/config", s.requirePerm(auth.PermAdminPlugins, s.handleSetPluginConfig))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/browse-dirs", s.requirePerm(auth.PermAdminPlugins, s.handleBrowsePluginDirs))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/auth/qr/start", s.requirePerm(auth.PermAdminPlugins, s.handleStartPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/auth/qr/status", s.requirePerm(auth.PermAdminPlugins, s.handlePollPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/logs", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginLogs))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/search", s.requirePerm(auth.PermAdminPlugins, s.handlePluginL2Search))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/offline", s.requirePerm(auth.PermAdminPlugins, s.handlePluginL2AddOffline))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/l2/download", s.requirePerm(auth.PermAdminPlugins, s.handlePluginL2Download))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/l2/tasks/{taskId}", s.requirePerm(auth.PermAdminPlugins, s.handlePluginL2TaskStatus))

	// Roles, Users & Devices (D03/D16)
	s.mux.HandleFunc("GET /api/v1/permissions", s.requirePerm(auth.PermAdminUsers, s.handleListPermissions))
	s.mux.HandleFunc("GET /api/v1/roles", s.requirePerm(auth.PermAdminUsers, s.handleListRoles))
	s.mux.HandleFunc("POST /api/v1/roles", s.requirePerm(auth.PermAdminUsers, s.handleCreateRole))
	s.mux.HandleFunc("PUT /api/v1/roles/{id}", s.requirePerm(auth.PermAdminUsers, s.handleUpdateRole))
	s.mux.HandleFunc("DELETE /api/v1/roles/{id}", s.requirePerm(auth.PermAdminUsers, s.handleDeleteRole))
	s.mux.HandleFunc("GET /api/v1/users", s.requirePerm(auth.PermAdminUsers, s.handleListUsers))
	s.mux.HandleFunc("POST /api/v1/users", s.requirePerm(auth.PermAdminUsers, s.handleCreateUser))
	s.mux.HandleFunc("PUT /api/v1/users/{id}", s.requirePerm(auth.PermAdminUsers, s.handleUpdateUser))
	s.mux.HandleFunc("POST /api/v1/users/{id}/disable", s.requirePerm(auth.PermAdminUsers, s.handleDisableUser))
	s.mux.HandleFunc("POST /api/v1/users/{id}/delete-permission", s.requirePerm(auth.PermAdminUsers, s.handleSetUserDeletePermission))
	s.mux.HandleFunc("POST /api/v1/users/{id}/password", s.requirePerm(auth.PermAdminUsers, s.handleChangeUserPassword))
	s.mux.HandleFunc("POST /api/v1/users/{id}/revoke-sessions", s.requirePerm(auth.PermAdminUsers, s.handleRevokeUserSessions))
	s.mux.HandleFunc("DELETE /api/v1/users/{id}", s.requirePerm(auth.PermAdminUsers, s.handleDeleteUser))
	s.mux.HandleFunc("GET /api/v1/devices", s.requirePerm(auth.PermAdminUsers, s.handleListDevices))
	s.mux.HandleFunc("POST /api/v1/devices/{tokenId}/revoke", s.requirePerm(auth.PermAdminUsers, s.handleRevokeDevice))
	s.mux.HandleFunc("POST /api/v1/quick-connect/authorize", s.requirePerm(auth.PermAdminUsers, s.handleAuthorizeQuickConnect))

	// Probe, Transcode, Settings, Tasks, Logs, Backup, ContractTest (V0.1/V0.2)
	s.mux.HandleFunc("GET /api/v1/system/probe", s.requirePerm(auth.PermAdminPlayback, s.handleGetProbe))
	s.mux.HandleFunc("POST /api/v1/system/probe", s.requirePerm(auth.PermAdminPlayback, s.handleRunProbe))
	s.mux.HandleFunc("POST /api/v1/system/transcode/benchmark", s.requirePerm(auth.PermAdminPlayback, s.handleTranscodeBenchmark))
	s.mux.HandleFunc("GET /api/v1/transcode/sessions", s.requirePerm(auth.PermAdminPlayback, s.handleListTranscodeSessions))
	s.mux.HandleFunc("POST /api/v1/transcode/sessions/{id}/stop", s.requirePerm(auth.PermAdminPlayback, s.handleStopTranscodeSession))
	s.mux.HandleFunc("GET /api/v1/system/settings", s.requirePerm(auth.PermAdminSettings, s.handleGetSettings))
	s.mux.HandleFunc("PUT /api/v1/system/settings", s.requirePerm(auth.PermAdminSettings, s.handleUpdateSettings))
	s.mux.HandleFunc("GET /api/v1/system/browse-dirs", s.requireAnyPerm([]string{auth.PermAdminLibraries, auth.PermAdminOrganize}, s.handleSystemBrowseDirs))
	s.mux.HandleFunc("GET /api/v1/system/tasks", s.requirePerm(auth.PermAdminAccess, s.handleListBackgroundTasks))
	s.mux.HandleFunc("GET /api/v1/system/logs", s.requirePerm(auth.PermAdminSettings, s.handleGetSystemLogs))
	s.mux.HandleFunc("GET /api/v1/system/backups", s.requirePerm(auth.PermAdminSettings, s.handleListBackups))
	s.mux.HandleFunc("POST /api/v1/system/backup", s.requirePerm(auth.PermAdminSettings, s.handleCreateBackup))
	s.mux.HandleFunc("POST /api/v1/system/backups/restore", s.requirePerm(auth.PermAdminSettings, s.handleRestoreBackup))
	s.mux.HandleFunc("GET /api/v1/system/config-bundle/export", s.requirePerm(auth.PermAdminSettings, s.handleExportConfigBundle))
	s.mux.HandleFunc("POST /api/v1/system/config-bundle/preflight", s.requirePerm(auth.PermAdminSettings, s.handlePreflightConfigBundle))
	s.mux.HandleFunc("POST /api/v1/system/config-bundle/import", s.requirePerm(auth.PermAdminSettings, s.handleImportConfigBundle))
	s.mux.HandleFunc("GET /api/v1/system/unified-backup/export", s.requirePerm(auth.PermAdminSettings, s.handleExportUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/unified-backup/preflight", s.requirePerm(auth.PermAdminSettings, s.handlePreflightUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/unified-backup/restore", s.requirePerm(auth.PermAdminSettings, s.handleRestoreUnifiedBackup))
	s.mux.HandleFunc("POST /api/v1/system/contract-test", s.requirePerm(auth.PermAdminSettings, s.handleRunContractTest))
}

type ctxKey string

const adminSessionCtxKey ctxKey = "admin_session"

func currentAdminSession(r *http.Request) *auth.AuthSession {
	if v, ok := r.Context().Value(adminSessionCtxKey).(*auth.AuthSession); ok {
		return v
	}
	return nil
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requirePerm(auth.PermAdminAccess, next)
}

func (s *Server) requirePerm(perm string, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAnyPerm([]string{perm}, next)
}

func (s *Server) requireAnyPerm(perms []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := extractAdminToken(r)
		ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
		sess, err := s.auth.ValidateToken(r.Context(), tok, ip)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		if sess.TokenKind != "admin" {
			// V0.1-FUNC-05: Jellyfin client tokens (30d) must NOT bypass admin session TTL policy (7d).
			writeErr(w, http.StatusUnauthorized, "请使用管理端会话重新登录")
			return
		}
		if !sess.User.AllowsAdminPortal() {
			writeErr(w, http.StatusForbidden, "仅管理员可访问管理端接口")
			return
		}
		allowed := len(perms) == 0
		for _, p := range perms {
			if sess.User.HasPermission(p) {
				allowed = true
				break
			}
		}
		if !allowed {
			writeErr(w, http.StatusForbidden, "当前角色缺少所需权限")
			return
		}
		ctx := context.WithValue(r.Context(), adminSessionCtxKey, sess)
		next(w, r.WithContext(ctx))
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

