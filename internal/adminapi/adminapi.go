package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"yijie/internal/auth"
	"yijie/internal/bot"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/notify"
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
	db                      *sql.DB
	cfg                     *config.Manager
	auth                    *auth.Service
	lib                     *library.Service
	org                     *organize.Service
	scr                     *scraper.Service
	discover                *discover.Service
	plugins                 *pluginmgr.Manager
	strm                    *strm.Service
	livetv                  *livetv.Service
	workGraph               *kernel.WorkGraph
	reconciler              *kernel.Reconciler
	delivery                *delivery.Engine
	eventBus                *kernel.EventBus
	rateBudget              *kernel.RateBudget
	scheduler               *kernel.KernelScheduler
	collections             *kernel.SmartCollections
	notify                  *notify.Service
	bots                    *bot.Manager
	enrichment              *kernel.EnrichmentPipeline
	transcode               *transcode.Manager
	thumbs                  *thumbs.Service
	cfgpkg                  *cfgpkg.Service
	tasks                   *tasks.Manager
	events                  *telemetry.EventStore
	logger                  *telemetry.Logger
	slog                    *slog.Logger
	probeData               probe.SystemProbeReport
	gpuMon                  *probe.GPUMonitor
	contract                ContractRunner
	onLibraryChanged        func(libraryID string, itemIDs []string)
	onLibraryItemsRemoved   func(libraryID string, itemIDs []string)
	onAuthorizeQuickConnect func(code, userID string) error
	mux                     *http.ServeMux
	setupMu                 sync.Mutex
	playMu                  sync.Mutex
	playerCacheMu           sync.Mutex
	probeDetailedCache      map[string]cachedDetailedProbe
	embeddedSubVTTCache     map[string]cachedEmbeddedSubVTT
	autoScrapeMu            sync.Mutex
	autoScrapePending       map[string][]string
	autoScrapeRunning       map[string]bool
}

type Deps struct {
	DB                      *sql.DB
	Cfg                     *config.Manager
	Auth                    *auth.Service
	Lib                     *library.Service
	Org                     *organize.Service
	Scr                     *scraper.Service
	Discover                *discover.Service
	Plugins                 *pluginmgr.Manager
	Strm                    *strm.Service
	LiveTV                  *livetv.Service
	WorkGraph               *kernel.WorkGraph
	Reconciler              *kernel.Reconciler
	Delivery                *delivery.Engine
	EventBus                *kernel.EventBus
	RateBudget              *kernel.RateBudget
	Scheduler               *kernel.KernelScheduler
	Collections             *kernel.SmartCollections
	Notify                  *notify.Service
	Bots                    *bot.Manager
	Enrichment              *kernel.EnrichmentPipeline
	Transcode               *transcode.Manager
	Thumbs                  *thumbs.Service
	CfgPkg                  *cfgpkg.Service
	Tasks                   *tasks.Manager
	Events                  *telemetry.EventStore
	Logger                  *telemetry.Logger
	Contract                ContractRunner
	OnLibraryChanged        func(libraryID string, itemIDs []string)
	OnLibraryItemsRemoved   func(libraryID string, itemIDs []string)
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
	disc := d.Discover
	if disc == nil && d.DB != nil && d.Cfg != nil {
		disc = discover.NewService(d.DB, d.Cfg, d.Scr)
	}
	bus := d.EventBus
	if bus == nil {
		bus = kernel.NewEventBus()
	}
	wg := d.WorkGraph
	if wg == nil && d.DB != nil {
		wg = kernel.NewWorkGraph(d.DB, bus)
	}
	rec := d.Reconciler
	if rec == nil && d.DB != nil && wg != nil {
		rec = kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{Budget: d.RateBudget})
	}
	del := d.Delivery
	if del == nil && d.DB != nil {
		del = delivery.NewEngine(delivery.Options{DB: d.DB})
	}
	cols := d.Collections
	if cols == nil && d.DB != nil {
		cols = kernel.NewSmartCollections(d.DB)
	}
	noti := d.Notify
	if noti == nil && d.DB != nil && d.Cfg != nil {
		var guard *delivery.Guard
		if del != nil {
			guard = del.Guard()
		}
		noti = notify.NewService(d.DB, d.Cfg, guard, bus)
	}
	botsMgr := d.Bots
	if botsMgr == nil && d.DB != nil && d.Cfg != nil {
		var guard *delivery.Guard
		if del != nil {
			guard = del.Guard()
		}
		botsMgr = bot.NewManager(bot.Deps{
			DB:         d.DB,
			Cfg:        d.Cfg,
			Auth:       d.Auth,
			Discover:   disc,
			WorkGraph:  wg,
			Reconciler: rec,
			Plugins:    d.Plugins,
			RateBudget: d.RateBudget,
			EventBus:   bus,
			Guard:      guard,
		})
	}
	enr := d.Enrichment
	if enr == nil && d.DB != nil && wg != nil {
		enr = kernel.NewEnrichmentPipeline(d.DB, wg, bus, d.RateBudget, nil, nil)
	}
	s := &Server{
		db:                      d.DB,
		cfg:                     d.Cfg,
		auth:                    d.Auth,
		lib:                     d.Lib,
		org:                     d.Org,
		scr:                     d.Scr,
		discover:                disc,
		plugins:                 d.Plugins,
		strm:                    d.Strm,
		livetv:                  d.LiveTV,
		workGraph:               wg,
		reconciler:              rec,
		delivery:                del,
		eventBus:                bus,
		rateBudget:              d.RateBudget,
		scheduler:               d.Scheduler,
		collections:             cols,
		notify:                  noti,
		bots:                    botsMgr,
		enrichment:              enr,
		transcode:               d.Transcode,
		thumbs:                  d.Thumbs,
		cfgpkg:                  cp,
		tasks:                   d.Tasks,
		events:                  d.Events,
		logger:                  d.Logger,
		slog:                    sl,
		contract:                d.Contract,
		onLibraryChanged:        d.OnLibraryChanged,
		onLibraryItemsRemoved:   d.OnLibraryItemsRemoved,
		onAuthorizeQuickConnect: d.OnAuthorizeQuickConnect,
		probeData:               probe.DetectSystem(context.Background(), c.FFprobePath, c.FFmpegPath),
		gpuMon:                  probe.NewGPUMonitor(),
		mux:                     http.NewServeMux(),
		probeDetailedCache:      make(map[string]cachedDetailedProbe),
		embeddedSubVTTCache:     make(map[string]cachedEmbeddedSubVTT),
		autoScrapePending:       make(map[string][]string),
		autoScrapeRunning:       make(map[string]bool),
	}
	if s.lib != nil {
		s.lib.SetOnScanCompleted(func(libID string, sum *library.ScanSummary) {
			if sum == nil {
				return
			}
			if len(sum.NewItemIDs) > 0 {
				s.TriggerAutoScrape(sum.NewItemIDs)
			}
			if s.onLibraryChanged != nil {
				s.onLibraryChanged(libID, sum.NewItemIDs)
			}
		})
	}
	s.registerRoutes()
	return s
}

// TriggerAutoScrape launches an async auto-scrape job for newly added media items,
// grouped by library ID so concurrent library updates do not flood metadata providers or drop queued items.
func (s *Server) TriggerAutoScrape(itemIDs []string) {
	if s.scr == nil || s.tasks == nil || len(itemIDs) == 0 || s.scr.IsAutoScrapeStopped() {
		return
	}
	byLib := make(map[string][]string)
	if s.db != nil {
		for _, id := range itemIDs {
			var libID string
			if s.db.QueryRow(`SELECT library_id FROM media_items WHERE id = ?`, id).Scan(&libID) == nil && libID != "" {
				byLib[libID] = append(byLib[libID], id)
			} else {
				byLib["default"] = append(byLib["default"], id)
			}
		}
	} else {
		byLib["default"] = append([]string(nil), itemIDs...)
	}

	for libID, ids := range byLib {
		libKey := libID
		s.autoScrapeMu.Lock()
		if s.autoScrapePending == nil {
			s.autoScrapePending = make(map[string][]string)
		}
		if s.autoScrapeRunning == nil {
			s.autoScrapeRunning = make(map[string]bool)
		}
		existing := make(map[string]bool, len(s.autoScrapePending[libKey]))
		for _, eid := range s.autoScrapePending[libKey] {
			existing[eid] = true
		}
		for _, id := range ids {
			if id != "" && !existing[id] {
				existing[id] = true
				s.autoScrapePending[libKey] = append(s.autoScrapePending[libKey], id)
			}
		}
		if s.autoScrapeRunning[libKey] {
			s.autoScrapeMu.Unlock()
			continue
		}
		s.autoScrapeRunning[libKey] = true
		s.autoScrapeMu.Unlock()

		if _, err := s.tasks.Start(context.Background(), "autoscrape:"+libKey, "auto_scrape", func(ctx context.Context, update func(string)) error {
			defer func() {
				s.autoScrapeMu.Lock()
				delete(s.autoScrapeRunning, libKey)
				s.autoScrapeMu.Unlock()
			}()
			processed := 0
			for {
				if ctx.Err() != nil || s.scr.IsAutoScrapeStopped() {
					s.autoScrapeMu.Lock()
					delete(s.autoScrapePending, libKey)
					s.autoScrapeMu.Unlock()
					break
				}
				s.autoScrapeMu.Lock()
				batch := s.autoScrapePending[libKey]
				delete(s.autoScrapePending, libKey)
				if len(batch) == 0 {
					delete(s.autoScrapeRunning, libKey)
					s.autoScrapeMu.Unlock()
					break
				}
				s.autoScrapeMu.Unlock()
				for _, id := range batch {
					if ctx.Err() != nil || s.scr.IsAutoScrapeStopped() {
						break
					}
					processed++
					update(fmt.Sprintf("正在自动刮削新入库条目（已处理 %d 项）", processed))
					_ = s.scr.ScrapeItem(ctx, id, "", false, false)
					if s.lib != nil {
						_, _ = s.lib.SyncItemMetadataToWorkGraph(ctx, id)
					}
				}
			}
			if s.lib != nil && ctx.Err() == nil && libKey != "default" {
				_, _, _ = s.lib.GenerateLibraryCover(ctx, libKey, false)
			}
			return nil
		}); err != nil {
			s.autoScrapeMu.Lock()
			delete(s.autoScrapeRunning, libKey)
			s.autoScrapeMu.Unlock()
		}
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) isFromTrustedProxy(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	if s.cfg == nil {
		return false
	}
	trusted := s.cfg.Get().TrustedProxies
	return len(trusted) > 0 && auth.IsTrustedProxy(host, trusted)
}

func (s *Server) isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.isFromTrustedProxy(r) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *Server) verifySameOriginForCookieWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	// Requests using explicit Bearer tokens or lacking the session cookie are not vulnerable to cookie CSRF.
	c, err := r.Cookie("yijie_admin_token")
	if err != nil || c.Value == "" {
		return true
	}
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	expectedHost := r.Host
	if s.isFromTrustedProxy(r) {
		if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
			if first, _, ok := strings.Cut(xfh, ","); ok {
				xfh = strings.TrimSpace(first)
			}
			if xfh != "" {
				expectedHost = xfh
			}
		}
	}
	return strings.EqualFold(u.Host, expectedHost)
}

func (s *Server) registerRoutes() {
	// Deep health probe for Docker HEALTHCHECK (R-M15): reports scheduler
	// heartbeat and plugin sync-lock backlog. Unauthenticated and side-effect
	// free; returns 503 when the process needs attention.
	s.mux.HandleFunc("GET /health/deep", s.handleDeepHealth)

	// Setup Wizard (FR-39 / FR-54)
	s.mux.HandleFunc("GET /api/v1/setup/status", s.handleSetupStatus)
	s.mux.HandleFunc("GET /api/v1/setup/browse-dirs", s.handleSetupBrowseDirs)
	s.mux.HandleFunc("POST /api/v1/setup/validate-dir", s.handleSetupValidateDir)
	s.mux.HandleFunc("GET /api/v1/setup/probe", s.handleSetupProbe)
	s.mux.HandleFunc("POST /api/v1/setup/config-preflight", s.handleSetupConfigPreflight)
	s.mux.HandleFunc("POST /api/v1/setup/config-import", s.handleSetupConfigImport)
	s.mux.HandleFunc("POST /api/v1/setup/complete", s.handleSetupComplete)

	// Web Session Auth (Cinema + Console)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.requireWebSession(s.handleLogout))
	s.mux.HandleFunc("GET /api/v1/auth/me", s.requireWebSession(s.handleMe))

	// Dashboard & Metrics (Console only)
	s.mux.HandleFunc("GET /api/v1/dashboard", s.requirePerm(auth.PermAdminAccess, s.handleDashboard))
	s.mux.HandleFunc("GET /api/v1/metrics", s.requirePerm(auth.PermAdminSettings, s.handlePrometheusMetrics))
	s.mux.HandleFunc("GET /metrics", s.requirePerm(auth.PermAdminSettings, s.handlePrometheusMetrics))
	s.mux.HandleFunc("POST /api/v1/alerts/{id}/ack", s.requirePerm(auth.PermAdminAccess, s.handleAckAlert))

	// Libraries & Media Items (Cinema read scoped by CanAccessLibrary; Console CRUD gated on admin.libraries)
	s.mux.HandleFunc("GET /api/v1/libraries", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminLibraries, auth.PermAdminUsers, auth.PermAdminOrganize, auth.PermAdminAccess}, s.handleListLibraries))
	s.mux.HandleFunc("POST /api/v1/libraries", s.requirePerm(auth.PermAdminLibraries, s.handleCreateLibrary))
	s.mux.HandleFunc("PUT /api/v1/libraries/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleUpdateLibrary))
	s.mux.HandleFunc("DELETE /api/v1/libraries/{id}", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cover", s.requirePerm(auth.PermAdminLibraries, s.handleUploadLibraryCover))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cover/generate", s.requirePerm(auth.PermAdminLibraries, s.handleGenerateLibraryCover))
	s.mux.HandleFunc("DELETE /api/v1/libraries/{id}/cover", s.requirePerm(auth.PermAdminLibraries, s.handleDeleteLibraryCover))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/scan", s.requirePerm(auth.PermAdminLibraries, s.handleScanLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/scrape", s.requirePerm(auth.PermAdminLibraries, s.handleScrapeLibrary))
	s.mux.HandleFunc("POST /api/v1/libraries/{id}/cleanup-missing", s.requirePerm(auth.PermAdminLibraries, s.handleCleanupMissing))

	s.mux.HandleFunc("GET /api/v1/items", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminLibraries, auth.PermAdminAccess}, s.handleAdminItems))
	s.mux.HandleFunc("GET /api/v1/items/{id}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminLibraries, auth.PermAdminAccess}, s.handleAdminItemDetail))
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
	s.mux.HandleFunc("GET /api/v1/scrape/settings", s.requirePerm(auth.PermAdminLibraries, s.handleGetScrapeSettings))
	s.mux.HandleFunc("PUT /api/v1/scrape/settings", s.requirePerm(auth.PermAdminLibraries, s.handleUpdateScrapeSettings))
	s.mux.HandleFunc("GET /api/v1/system/media-dirs", s.requireAnyPerm([]string{auth.PermAdminLibraries, auth.PermAdminOrganize, auth.PermAdminSettings}, s.handleGetMediaDirs))

	// Theater Web Player (Cinema cookie-auth playback, HLS transcode, subtitles, thumbnails, progress)
	s.mux.HandleFunc("POST /api/v1/player/items/{id}/session", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerSession))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/stream", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerStream))
	s.mux.HandleFunc("HEAD /api/v1/player/items/{id}/stream", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerStream))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/master.m3u8", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerHLSMaster))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/main.m3u8", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerHLSMain))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/hls/{transcodeId}/{file}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerHLSSegment))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/subtitles/{sourceId}/{index}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerSubtitle))
	s.mux.HandleFunc("GET /api/v1/player/items/{id}/thumbnails/{index}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerThumbnail))
	s.mux.HandleFunc("GET /api/v1/player/transcode/{playSessionId}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerTranscodeStatus))
	s.mux.HandleFunc("POST /api/v1/player/progress", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerProgress))
	s.mux.HandleFunc("POST /api/v1/player/stop", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handlePlayerStop))

	// Discover (Cinema personalized recommendations, search, detail aggregation, safe image proxy)
	s.mux.HandleFunc("GET /api/v1/discover/status", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverStatus))
	s.mux.HandleFunc("GET /api/v1/discover/home", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverHome))
	s.mux.HandleFunc("POST /api/v1/discover/sections/{sectionId}/refresh", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverRefreshSection))
	s.mux.HandleFunc("GET /api/v1/discover/search", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverSearch))
	s.mux.HandleFunc("GET /api/v1/discover/detail/{provider}/{mediaType}/{id}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverDetail))
	s.mux.HandleFunc("POST /api/v1/discover/feedback", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverSubmitFeedback))
	s.mux.HandleFunc("DELETE /api/v1/discover/feedback", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverDeleteFeedback))
	s.mux.HandleFunc("GET /api/v1/discover/favorites", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverListFavorites))
	s.mux.HandleFunc("POST /api/v1/discover/favorites", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverAddFavorite))
	s.mux.HandleFunc("DELETE /api/v1/discover/favorites", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverRemoveFavorite))
	s.mux.HandleFunc("GET /api/v1/discover/image", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDiscoverImage))

	// Cinema Resume & Hero Spotlight
	s.mux.HandleFunc("GET /api/v1/cinema/resume", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleCinemaResume))

	// Cinema Live TV (read-only enabled channel catalog + unified Delivery Engine proxy stream)
	s.mux.HandleFunc("GET /api/v1/cinema/livetv/channels", s.requireWebAnyPerm([]string{auth.PermMediaLiveTV, auth.PermAdminLiveTV, auth.PermAdminAccess}, s.handleCinemaListLiveChannels))
	s.mux.HandleFunc("GET /api/v1/cinema/livetv/channels/{id}/stream", s.requireWebAnyPerm([]string{auth.PermMediaLiveTV, auth.PermAdminLiveTV, auth.PermAdminAccess}, s.handleCinemaStreamLiveChannel))
	s.mux.HandleFunc("HEAD /api/v1/cinema/livetv/channels/{id}/stream", s.requireWebAnyPerm([]string{auth.PermMediaLiveTV, auth.PermAdminLiveTV, auth.PermAdminAccess}, s.handleCinemaStreamLiveChannel))

	// M1 Declarative Kernel (Intents self-scoped in Cinema; Acquisitions/Admin mutations locked to Console)
	s.mux.HandleFunc("GET /api/v1/intents", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleListIntents))
	s.mux.HandleFunc("POST /api/v1/intents", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleCreateIntent))
	s.mux.HandleFunc("POST /api/v1/intents/{id}/reconcile", s.requirePerm(auth.PermAdminOrganize, s.handleReconcileIntent))
	s.mux.HandleFunc("POST /api/v1/intents/{id}/confirm", s.requirePerm(auth.PermAdminOrganize, s.handleConfirmIntent))
	s.mux.HandleFunc("DELETE /api/v1/intents/{id}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleDeleteIntent))
	s.mux.HandleFunc("GET /api/v1/works", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleListWorks))
	s.mux.HandleFunc("GET /api/v1/works/{id}", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleGetWork))
	s.mux.HandleFunc("GET /api/v1/acquisitions", s.requirePerm(auth.PermAdminOrganize, s.handleListAcquisitions))
	s.mux.HandleFunc("POST /api/v1/acquisitions/{id}/poll", s.requirePerm(auth.PermAdminOrganize, s.handlePollAcquisition))
	s.mux.HandleFunc("GET /api/v1/quality-profiles", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleListQualityProfiles))
	s.mux.HandleFunc("POST /api/v1/quality-profiles", s.requirePerm(auth.PermAdminOrganize, s.handleCreateQualityProfile))
	s.mux.HandleFunc("PUT /api/v1/quality-profiles/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleUpdateQualityProfile))
	s.mux.HandleFunc("DELETE /api/v1/quality-profiles/{id}", s.requirePerm(auth.PermAdminOrganize, s.handleDeleteQualityProfile))
	s.mux.HandleFunc("GET /api/v1/notifications/channels", s.requirePerm(auth.PermAdminSettings, s.handleListNotificationChannels))
	s.mux.HandleFunc("POST /api/v1/notifications/channels", s.requirePerm(auth.PermAdminSettings, s.handleCreateNotificationChannel))
	s.mux.HandleFunc("PUT /api/v1/notifications/channels/{id}", s.requirePerm(auth.PermAdminSettings, s.handleUpdateNotificationChannel))
	s.mux.HandleFunc("DELETE /api/v1/notifications/channels/{id}", s.requirePerm(auth.PermAdminSettings, s.handleDeleteNotificationChannel))
	s.mux.HandleFunc("POST /api/v1/notifications/channels/{id}/test", s.requirePerm(auth.PermAdminSettings, s.handleTestNotificationChannel))

	// IM Private Bots & User Bindings (Bots gated on PermAdminSettings; personal bind codes on WebSession; webhooks platform-signed)
	s.mux.HandleFunc("GET /api/v1/im/bots", s.requirePerm(auth.PermAdminSettings, s.handleListIMBots))
	s.mux.HandleFunc("POST /api/v1/im/bots", s.requirePerm(auth.PermAdminSettings, s.handleCreateIMBot))
	s.mux.HandleFunc("PUT /api/v1/im/bots/{id}", s.requirePerm(auth.PermAdminSettings, s.handleUpdateIMBot))
	s.mux.HandleFunc("DELETE /api/v1/im/bots/{id}", s.requirePerm(auth.PermAdminSettings, s.handleDeleteIMBot))
	s.mux.HandleFunc("POST /api/v1/im/bots/{id}/test", s.requirePerm(auth.PermAdminSettings, s.handleTestIMBot))
	s.mux.HandleFunc("GET /api/v1/im/bindings", s.requirePerm(auth.PermAdminSettings, s.handleListIMBindings))
	s.mux.HandleFunc("DELETE /api/v1/im/bindings/{id}", s.requirePerm(auth.PermAdminSettings, s.handleDeleteIMBinding))
	s.mux.HandleFunc("POST /api/v1/im/bind-code", s.requireWebSession(s.handleCreateIMBindCode))
	s.mux.HandleFunc("GET /api/v1/im/my-bindings", s.requireWebSession(s.handleListMyIMBindings))
	s.mux.HandleFunc("DELETE /api/v1/im/my-bindings/{id}", s.requireWebSession(s.handleDeleteMyIMBinding))
	s.mux.HandleFunc("GET /api/v1/im/webhook/{id}", s.handleIMWebhook)
	s.mux.HandleFunc("POST /api/v1/im/webhook/{id}", s.handleIMWebhook)
	s.mux.HandleFunc("POST /api/v1/enrichment/run", s.requireAnyPerm([]string{auth.PermAdminLibraries, auth.PermAdminOrganize}, s.handleRunEnrichmentBatch))
	s.mux.HandleFunc("GET /api/v1/virtual-mounts", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleListVirtualMounts))
	s.mux.HandleFunc("POST /api/v1/virtual-mounts", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleCreateVirtualMount))
	s.mux.HandleFunc("PUT /api/v1/virtual-mounts/{id}", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleUpdateVirtualMount))
	s.mux.HandleFunc("DELETE /api/v1/virtual-mounts/{id}", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleDeleteVirtualMount))
	s.mux.HandleFunc("POST /api/v1/virtual-mounts/{id}/sync", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleSyncVirtualMount))
	s.mux.HandleFunc("POST /api/v1/virtual-mounts/{id}/cancel", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleCancelVirtualMountSync))
	s.mux.HandleFunc("GET /api/v1/delivery/traces", s.requirePerm(auth.PermAdminPlayback, s.handleListDeliveryTraces))
	s.mux.HandleFunc("GET /api/v1/delivery/cache", s.requirePerm(auth.PermAdminPlayback, s.handleListStrmCache))
	s.mux.HandleFunc("DELETE /api/v1/delivery/cache", s.requirePerm(auth.PermAdminPlayback, s.handleClearStrmCache))
	s.mux.HandleFunc("GET /api/v1/collections", s.requireWebAnyPerm([]string{auth.PermMediaPlay, auth.PermAdminAccess}, s.handleListCollections))
	s.mux.HandleFunc("GET /api/v1/system/scheduler", s.requirePerm(auth.PermAdminAccess, s.handleGetSchedulerStatus))
	s.mux.HandleFunc("POST /api/v1/system/scheduler/{id}/run", s.requireAnyPerm([]string{auth.PermAdminOrganize, auth.PermAdminLibraries, auth.PermAdminPlayback, auth.PermAdminLiveTV, auth.PermAdminSettings}, s.handleRunSchedulerJob))

	// Watch & Organize (D05/D14)
	s.mux.HandleFunc("GET /api/v1/organize/settings", s.requirePerm(auth.PermAdminOrganize, s.handleGetOrganizeSettings))
	s.mux.HandleFunc("PUT /api/v1/organize/settings", s.requirePerm(auth.PermAdminOrganize, s.handleUpdateOrganizeSettings))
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

	// DirectLink cache (D11/D12/D15)
	s.mux.HandleFunc("GET /api/v1/strm/cache", s.requireAnyPerm([]string{auth.PermAdminPlayback, auth.PermAdminOrganize}, s.handleListStrmCache))
	s.mux.HandleFunc("DELETE /api/v1/strm/cache", s.requireAnyPerm([]string{auth.PermAdminPlayback, auth.PermAdminOrganize}, s.handleClearStrmCache))

	// Live TV (IPTV)
	s.mux.HandleFunc("GET /api/v1/livetv/sources", s.requirePerm(auth.PermAdminLiveTV, s.handleListLiveSources))
	s.mux.HandleFunc("POST /api/v1/livetv/sources", s.requirePerm(auth.PermAdminLiveTV, s.handleCreateLiveSource))
	s.mux.HandleFunc("PUT /api/v1/livetv/sources/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleUpdateLiveSource))
	s.mux.HandleFunc("DELETE /api/v1/livetv/sources/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleDeleteLiveSource))
	s.mux.HandleFunc("POST /api/v1/livetv/sources/{id}/sync", s.requirePerm(auth.PermAdminLiveTV, s.handleSyncLiveSource))
	s.mux.HandleFunc("GET /api/v1/livetv/channels", s.requirePerm(auth.PermAdminLiveTV, s.handleListLiveChannels))
	s.mux.HandleFunc("POST /api/v1/livetv/channels/check", s.requirePerm(auth.PermAdminLiveTV, s.handleCheckLiveChannels))
	s.mux.HandleFunc("GET /api/v1/livetv/channels/check/status", s.requirePerm(auth.PermAdminLiveTV, s.handleLiveChannelCheckStatus))
	s.mux.HandleFunc("POST /api/v1/livetv/channels/check/cancel", s.requirePerm(auth.PermAdminLiveTV, s.handleCancelLiveChannelCheck))
	s.mux.HandleFunc("PATCH /api/v1/livetv/channels/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleUpdateLiveChannel))
	s.mux.HandleFunc("DELETE /api/v1/livetv/channels/{id}", s.requirePerm(auth.PermAdminLiveTV, s.handleDeleteLiveChannel))
	s.mux.HandleFunc("POST /api/v1/livetv/channels/batch-enable", s.requirePerm(auth.PermAdminLiveTV, s.handleBatchEnableLiveChannels))
	s.mux.HandleFunc("GET /api/v1/livetv/playlist.m3u", s.requirePerm(auth.PermAdminLiveTV, s.handleExportLiveM3U))

	// Plugins (D10/D15/D29/D31/D46)
	s.mux.HandleFunc("GET /api/v1/plugins", s.requireAnyPerm([]string{auth.PermAdminPlugins, auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugins/stats", s.requirePerm(auth.PermAdminPlugins, s.handlePluginStats))
	s.mux.HandleFunc("GET /api/v1/plugins/sandbox", s.requirePerm(auth.PermAdminPlugins, s.handlePluginSandbox))
	s.mux.HandleFunc("GET /api/v1/plugins/settings", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginsSettings))
	s.mux.HandleFunc("PUT /api/v1/plugins/settings", s.requirePerm(auth.PermAdminPlugins, s.handleUpdatePluginsSettings))
	s.mux.HandleFunc("GET /api/v1/plugins/marketplace", s.requirePerm(auth.PermAdminPlugins, s.handleListPluginMarketplace))
	s.mux.HandleFunc("PUT /api/v1/plugins/marketplace/source", s.requirePerm(auth.PermAdminPlugins, s.handleUpdatePluginMarketplaceSource))
	s.mux.HandleFunc("GET /api/v1/plugins/marketplace/{id}/upgrade-preview", s.requirePerm(auth.PermAdminPlugins, s.handlePreviewMarketplaceUpgrade))
	s.mux.HandleFunc("POST /api/v1/plugins/marketplace/{id}/install", s.requirePerm(auth.PermAdminPlugins, s.handleInstallMarketplacePlugin))
	s.mux.HandleFunc("GET /api/v1/plugins/marketplace/{id}/install-status", s.requirePerm(auth.PermAdminPlugins, s.handleGetMarketplaceInstallStatus))
	s.mux.HandleFunc("POST /api/v1/plugins/install", s.requirePerm(auth.PermAdminPlugins, s.handleInstallPlugin))
	s.mux.HandleFunc("GET /api/v1/plugin-install-tasks/{taskId}", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginInstallTask))
	s.mux.HandleFunc("GET /api/v1/plugin-install-tasks/{taskId}/stream", s.requirePerm(auth.PermAdminPlugins, s.handleStreamPluginInstallTask))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/upgrade", s.requirePerm(auth.PermAdminPlugins, s.handleUpgradePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/enable", s.requirePerm(auth.PermAdminPlugins, s.handleEnablePlugin))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/disable", s.requirePerm(auth.PermAdminPlugins, s.handleDisablePlugin))
	s.mux.HandleFunc("PUT /api/v1/plugins/{id}/auto-update", s.requirePerm(auth.PermAdminPlugins, s.handleSetPluginAutoUpdate))
	s.mux.HandleFunc("DELETE /api/v1/plugins/{id}", s.requirePerm(auth.PermAdminPlugins, s.handleUninstallPlugin))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/config", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginConfig))
	s.mux.HandleFunc("PUT /api/v1/plugins/{id}/config", s.requirePerm(auth.PermAdminPlugins, s.handleSetPluginConfig))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/browse-dirs", s.requireAnyPerm([]string{auth.PermAdminPlugins, auth.PermAdminOrganize, auth.PermAdminLibraries}, s.handleBrowsePluginDirs))
	s.mux.HandleFunc("POST /api/v1/plugins/{id}/auth/qr/start", s.requirePerm(auth.PermAdminPlugins, s.handleStartPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/auth/qr/status", s.requirePerm(auth.PermAdminPlugins, s.handlePollPluginQRAuth))
	s.mux.HandleFunc("GET /api/v1/plugins/{id}/logs", s.requirePerm(auth.PermAdminPlugins, s.handleGetPluginLogs))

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
	s.mux.HandleFunc("POST /api/v1/system/probe/hardware", s.requirePerm(auth.PermAdminPlayback, s.handleProbeHardwareTarget))
	s.mux.HandleFunc("GET /api/v1/system/gpu", s.requirePerm(auth.PermAdminPlayback, s.handleGetGPUMetrics))
	s.mux.HandleFunc("POST /api/v1/system/transcode/benchmark", s.requirePerm(auth.PermAdminPlayback, s.handleTranscodeBenchmark))
	s.mux.HandleFunc("GET /api/v1/transcode/settings", s.requirePerm(auth.PermAdminPlayback, s.handleGetTranscodeSettings))
	s.mux.HandleFunc("PUT /api/v1/transcode/settings", s.requirePerm(auth.PermAdminPlayback, s.handleUpdateTranscodeSettings))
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

func (s *Server) requireWebSession(next http.HandlerFunc) http.HandlerFunc {
	return s.requireWebAnyPerm(nil, next)
}

func (s *Server) requireWebAnyPerm(perms []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.verifySameOriginForCookieWrite(r) {
			writeErr(w, http.StatusForbidden, "跨站写请求已被拒绝")
			return
		}
		tok := extractAdminToken(r)
		ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
		sess, err := s.auth.ValidateToken(r.Context(), tok, ip)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		if sess.TokenKind != "admin" {
			// Jellyfin client tokens must NEVER be accepted on /api/v1/* Web portal routes.
			writeErr(w, http.StatusUnauthorized, "请使用 Web 端会话重新登录")
			return
		}
		if len(perms) == 0 {
			if !sess.User.AllowsAdminPortal() && !sess.User.AllowsPlay() && !sess.User.AllowsLiveTV() {
				writeErr(w, http.StatusForbidden, "当前角色无权访问 Web 端")
				return
			}
		} else {
			allowed := false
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
		}
		ctx := context.WithValue(r.Context(), adminSessionCtxKey, sess)
		next(w, r.WithContext(ctx))
	}
}

func allowedLibraryIDsForSession(sess *auth.AuthSession) []string {
	if sess == nil || sess.User.IsAdmin() || sess.User.AllowAllLibraries {
		return nil
	}
	if len(sess.User.AllowedLibraryIDs) == 0 {
		return []string{}
	}
	return sess.User.AllowedLibraryIDs
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requirePerm(auth.PermAdminAccess, next)
}

func (s *Server) requirePerm(perm string, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAnyPerm([]string{perm}, next)
}

func (s *Server) requireAnyPerm(perms []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.verifySameOriginForCookieWrite(r) {
			writeErr(w, http.StatusForbidden, "跨站写请求已被拒绝")
			return
		}
		tok := extractAdminToken(r)
		ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
		sess, err := s.auth.ValidateToken(r.Context(), tok, ip)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
			return
		}
		if sess.TokenKind != "admin" {
			// V0.1-FUNC-05: Jellyfin client tokens (30d) must NOT bypass admin session TTL policy (7d).
			writeErr(w, http.StatusUnauthorized, "请使用控制台会话重新登录")
			return
		}
		if !sess.User.AllowsAdminPortal() {
			writeErr(w, http.StatusForbidden, "仅管理员可访问控制台接口")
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
