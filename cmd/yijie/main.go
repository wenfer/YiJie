package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"yijie/internal/adminapi"
	"yijie/internal/auth"
	"yijie/internal/bot"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/contract"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/jellyfin"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/notify"
	"yijie/internal/organize"
	"yijie/internal/pluginmgr"
	"yijie/internal/probe"
	"yijie/internal/sandbox"
	"yijie/internal/scraper"
	"yijie/internal/strm"
	"yijie/internal/tasks"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
	"yijie/web"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "sandbox-exec":
			if err := runSandboxExec(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "%s sandbox-exec error: %v\n", config.AppName, err)
				os.Exit(1)
			}
			return
		case "version":
			fmt.Printf("%s %s (commit=%s, built=%s, Jellyfin compat %s, %s/%s)\n", config.AppName, config.AppVersion, config.GitCommit, config.BuildTime, config.JellyfinVer, runtime.GOOS, runtime.GOARCH)
			return
		case "probe":
			rep := probe.DetectSystem(context.Background(), "ffprobe", "ffmpeg")
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
			return
		case "contract-test":
			rep, err := contract.NewRunner().Execute(context.Background())
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s contract-test error: %v\n", config.AppName, err)
				os.Exit(1)
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
			if !rep.OverallPassed {
				os.Exit(2)
			}
			return
		case "-h", "--help", "help":
			printHelp()
			return
		case "serve":
			os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
		}
	}

	fs := flag.NewFlagSet(config.AppName, flag.ExitOnError)
	fs.Usage = printHelp
	configDir := fs.String("config-dir", envOrDefault("YIJIE_CONFIG_DIR", "./config"), "configuration directory")
	dataDir := fs.String("data-dir", envOrDefault("YIJIE_DATA_DIR", "./data"), "data and SQLite directory")
	listenAddr := fs.String("listen", envOrDefault("YIJIE_LISTEN", ""), "HTTP listen address (default :8096)")
	_ = fs.Parse(os.Args[1:])

	cfgMgr, err := config.NewManager(*configDir, *dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s config init error: %v\n", config.AppName, err)
		os.Exit(1)
	}
	if *listenAddr != "" {
		_ = cfgMgr.Update(func(c *config.Config) error {
			c.ListenAddr = *listenAddr
			return nil
		})
	}
	cfg := cfgMgr.Get()

	logger, err := telemetry.NewLogger(cfgMgr.LogsDir(), cfg.LogLevel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s logger init error: %v\n", config.AppName, err)
		os.Exit(1)
	}
	defer logger.Close()
	slog := logger.Slog()

	backupTimeout := time.Duration(cfg.BackupTimeoutSec) * time.Second
	if backupTimeout <= 0 {
		backupTimeout = db.DefaultBackupTimeout
	}
	database, err := db.OpenWithBackupTimeout(cfgMgr.DBPath(), cfgMgr.BackupsDir(), backupTimeout)
	if err != nil {
		slog.Error("database open/migration failed", "err", err.Error())
		os.Exit(1)
	}
	defer database.Close()
	if mig := database.LastMigration(); mig.PreUpgradeBackupPath != "" {
		slog.Info("pre-upgrade database backup created", "backup", mig.PreUpgradeBackupPath, "from_v", mig.FromVersion, "to_v", mig.ToVersion)
	}

	events := telemetry.NewEventStore(database.DB, slog)
	_ = events.PruneOld(context.Background(), cfg.TelemetryRetention, 100000)

	authSvc := auth.NewService(database.DB, cfgMgr)
	libSvc := library.NewService(database.DB, cfgMgr, events)
	// The zero-age sweep must finish before any live deletion can start.
	if err := libSvc.SweepDeleteQuarantine(context.Background()); err != nil {
		slog.Warn("startup delete quarantine sweep failed", "err", err)
	} else {
		slog.Info("startup delete quarantine sweep finished")
	}
	orgSvc := organize.NewService(database.DB, cfgMgr, libSvc, events)
	scrSvc := scraper.NewService(database.DB, cfgMgr, events, nil)
	discoverSvc := discover.NewService(database.DB, cfgMgr, scrSvc)
	pm := pluginmgr.NewManager(database.DB, cfgMgr, events, slog)

	eventBus := kernel.NewEventBus()
	defer eventBus.Close()
	rateBudget := kernel.NewRateBudget(kernel.ConservativeProviderBudgetConfig())
	// R-M14: pace every plugin storage/resolver RPC (sync, playback resolve,
	// candidate search, manual browse) through one shared per-provider budget.
	pm.SetRateBudget(rateBudget)
	workGraph := kernel.NewWorkGraph(database.DB, eventBus)
	collectionsSvc := kernel.NewSmartCollections(database.DB)
	scheduler := kernel.NewKernelScheduler(eventBus)

	libSvc.SetWorkGraph(workGraph)
	libSvc.SetEventBus(eventBus)
	orgSvc.SetWorkGraph(workGraph)
	orgSvc.SetEventBus(eventBus)
	discoverSvc.SetWorkGraph(workGraph)
	discoverSvc.SetExternalCatalog(pluginmgr.NewCatalogProviderAdapter(pm))
	deliveryEng := delivery.NewEngine(delivery.Options{
		DB:       database.DB,
		Resolver: pluginmgr.NewStreamResolverAdapter(pm),
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfgMgr.Get().AllowedLANHosts },
			ProxyURL:        func() string { return cfgMgr.Get().ScrapeProxyURL },
		},
		ResolveTimeout: func() time.Duration {
			sec := cfgMgr.Get().PluginTimeoutSec
			if sec <= 0 {
				sec = 10
			}
			return time.Duration(sec) * time.Second
		},
		MaxLinkTTL: func() time.Duration {
			sec := cfgMgr.Get().DirectLinkMaxTTLSec
			if sec <= 0 {
				sec = 3600
			}
			return time.Duration(sec) * time.Second
		},
		// R-G07: TopicDeliveryTraced had zero subscribers — publishing every
		// trace onto the EventBus was a dead event. Diagnostics stay in
		// delivery_traces (Console /adminapi/delivery/traces) until a real
		// subscriber (e.g. the scheduler) consumes the topic.
	})
	defer func() { _ = deliveryEng.Close() }()
	reconciler := kernel.NewReconciler(database.DB, workGraph, eventBus, kernel.ReconcilerConfig{
		Resolver:    pluginmgr.NewCandidateResolverAdapter(pm),
		Transfer:    pluginmgr.NewTransferSubmitterAdapter(pm),
		Budget:      rateBudget,
		LocalIntake: orgSvc,
	})
	notifySvc := notify.NewService(database.DB, cfgMgr, deliveryEng.Guard(), eventBus)
	botMgr := bot.NewManager(bot.Deps{
		DB:         database.DB,
		Cfg:        cfgMgr,
		Auth:       authSvc,
		Discover:   discoverSvc,
		WorkGraph:  workGraph,
		Reconciler: reconciler,
		Plugins:    pm,
		RateBudget: rateBudget,
		EventBus:   eventBus,
		Guard:      deliveryEng.Guard(),
	})
	_ = deliveryEng.PruneTraces(context.Background())
	enrichmentSvc := kernel.NewEnrichmentPipeline(
		database.DB,
		workGraph,
		eventBus,
		rateBudget,
		&scraperMetadataEnricher{db: database.DB, scr: scrSvc},
		&localSourceProber{cfgMgr: cfgMgr},
	)

	strmSvc := strm.NewService(database.DB, cfgMgr, pm, libSvc, events)
	strmSvc.SetDeliveryEngine(deliveryEng)
	strmSvc.SetWorkGraph(workGraph)
	strmSvc.SetRateBudget(rateBudget)
	strmSvc.SetEventBus(eventBus)
	liveTVSvc := livetv.NewService(database.DB, cfgMgr, events)
	liveTVSvc.SetDeliveryEngine(deliveryEng)
	transcodeMgr := transcode.NewManager(database.DB, cfgMgr, events, slog)
	defer transcodeMgr.ShutdownAll()
	thumbSvc := thumbs.NewService(database.DB, cfgMgr, transcodeMgr, events)
	cfgPkgSvc := cfgpkg.NewService(database.DB, cfgMgr, pm, events)
	// Apply any deferred unified-backup config/refills once, AFTER pending DB snapshot swap completed at startup.
	if postRep, pErr := cfgPkgSvc.ApplyPendingPostRestore(context.Background()); pErr != nil {
		slog.Error("重启后应用统一备份延后配置失败（保留标记待下次重启重试）", "error", pErr)
	} else if postRep != nil {
		slog.Info("已应用统一备份重启后配置与凭据回填", "libraries", postRep.LibrariesApplied)
	}
	taskMgr := tasks.NewManager()
	runner := contract.NewRunner()

	jfSrv := jellyfin.NewServer(database.DB, cfgMgr, authSvc, events, slog)
	jfSrv.SetStrmDeliverer(strmSvc)
	jfSrv.SetDeliveryEngine(deliveryEng)
	jfSrv.SetWorkGraph(workGraph)
	jfSrv.SetLiveTVService(liveTVSvc)
	jfSrv.SetTranscodeManager(transcodeMgr)
	jfSrv.SetThumbnailService(thumbSvc)
	jfSrv.SetLibraryService(libSvc)

	admSrv := adminapi.NewServer(adminapi.Deps{
		DB:          database.DB,
		Cfg:         cfgMgr,
		Auth:        authSvc,
		Lib:         libSvc,
		Org:         orgSvc,
		Scr:         scrSvc,
		Discover:    discoverSvc,
		Plugins:     pm,
		Strm:        strmSvc,
		LiveTV:      liveTVSvc,
		WorkGraph:   workGraph,
		Reconciler:  reconciler,
		Delivery:    deliveryEng,
		EventBus:    eventBus,
		RateBudget:  rateBudget,
		Scheduler:   scheduler,
		Collections: collectionsSvc,
		Notify:      notifySvc,
		Bots:        botMgr,
		Enrichment:  enrichmentSvc,
		Transcode:   transcodeMgr,
		Thumbs:      thumbSvc,
		CfgPkg:      cfgPkgSvc,
		Tasks:       taskMgr,
		Events:      events,
		Logger:      logger,
		Contract:    runner,
		OnLibraryChanged: func(libID string, items []string) {
			jfSrv.NotifyLibraryChanged(libID, items...)
		},
		OnLibraryItemsRemoved: func(libID string, items []string) {
			jfSrv.NotifyLibraryItemsRemoved(libID, items...)
		},
		OnAuthorizeQuickConnect: jfSrv.AuthorizeQuickConnect,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Start UDP 7359 Jellyfin LAN discovery (FR-14).
	if err := jellyfin.StartUDPDiscovery(ctx, cfgMgr, slog); err != nil {
		slog.Warn("udp discovery failed to bind", "port", cfg.UDPPort, "err", err.Error())
	}

	// Start enabled plugins and event-driven kernel listeners.
	pm.StartEnabledPlugins(ctx)
	defer pm.ShutdownAll()

	stopReconcilerListener := reconciler.StartEventListener(ctx)
	defer stopReconcilerListener()

	stopNotifyListener := notifySvc.StartEventListener(ctx)
	defer stopNotifyListener()

	if err := botMgr.StartAll(ctx); err != nil {
		slog.Warn("start im bots failed", "err", err.Error())
	}
	defer botMgr.Shutdown()
	stopBotListener := botMgr.StartEventListener(ctx)
	defer stopBotListener()

	stopEnrichListener := enrichmentSvc.StartEventListener(ctx)
	defer stopEnrichListener()

	sourceMountedCh, unsubSourceMounted := eventBus.Subscribe(kernel.TopicSourceMounted, 4096)
	defer unsubSourceMounted()
	go func() {
		const jfDebounce = 3 * time.Second
		pending := make(map[string]map[string]struct{})
		var timer *time.Timer
		var timerC <-chan time.Time
		flush := func() {
			for libID, idSet := range pending {
				if len(idSet) == 0 {
					jfSrv.NotifyLibraryChanged(libID)
					continue
				}
				ids := make([]string, 0, len(idSet))
				for id := range idSet {
					ids = append(ids, id)
				}
				jfSrv.NotifyLibraryChanged(libID, ids...)
			}
			clear(pending)
			timer = nil
			timerC = nil
		}
		for {
			select {
			case <-ctx.Done():
				if timer != nil {
					timer.Stop()
				}
				return
			case <-timerC:
				flush()
			case evt, ok := <-sourceMountedCh:
				if !ok {
					if timer != nil {
						timer.Stop()
					}
					return
				}
				p, ok := evt.Payload.(kernel.SourceMountedEvent)
				if !ok || p.LibraryID == "" || p.UpdatedOnly {
					continue
				}
				idSet := pending[p.LibraryID]
				if idSet == nil {
					idSet = make(map[string]struct{})
					pending[p.LibraryID] = idSet
				}
				if p.ItemID != "" {
					idSet[p.ItemID] = struct{}{}
				}
				if timer == nil {
					timer = time.NewTimer(jfDebounce)
					timerC = timer.C
				}
			}
		}
	}()

	// Clear abandoned playback sessions left from an unclean shutdown, then run all background work through KernelScheduler.
	jfSrv.ReapStalePlaybackSessions(context.Background(), jellyfin.DefaultPlaybackSessionIdleTimeout)

	// R-G13: the 10s full-tree organize poll kept mechanical disks from ever
	// sleeping. The interval is configurable and defaults to 30s; combined
	// with dir-mtime skipping and the steady-state SQL elimination inside
	// PollOnce this bounds routine polling to O(#watch dirs) work.
	organizePollInterval := 30 * time.Second
	if sec := cfgMgr.Get().OrganizePollIntervalSec; sec > 0 {
		organizePollInterval = time.Duration(sec) * time.Second
	}
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "organize_poll",
		Name:     "本地目录监控与整理",
		Interval: organizePollInterval,
		Run: func(jobCtx context.Context) error {
			_, err := orgSvc.PollOnce(jobCtx)
			return err
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "strm_and_virtual_mounts",
		Name:     "云端目录定时同步",
		Interval: 60 * time.Second,
		Run: func(jobCtx context.Context) error {
			return strmSvc.SyncDueVirtualMounts(jobCtx, time.Now().UTC())
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:            reconcileJobID,
		Name:          "想看与追更自动匹配",
		Interval:      60 * time.Second,
		TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged, kernel.TopicSourceMounted},
		// R-M13: coalesce resolver/organize event bursts into one follow-up
		// run instead of firing a resolver fan-out per event.
		Debounce: 5 * time.Second,
		Run: func(jobCtx context.Context) error {
			_, err1 := reconciler.ReconcileDueSubscriptions(jobCtx)
			_, err2 := reconciler.PollActiveAcquisitions(jobCtx)
			if err1 != nil {
				return err1
			}
			return err2
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "library_scheduled_scans",
		Name:     "媒体库定时扫描",
		Interval: 60 * time.Second,
		Run: func(jobCtx context.Context) error {
			libSvc.RunScheduledScans(jobCtx, time.Now().UTC())
			return nil
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "playback_session_reap",
		Name:     "播放会话与转码回收",
		Interval: 30 * time.Second,
		Run: func(jobCtx context.Context) error {
			transcodeMgr.PruneIdle(10 * time.Minute)
			jfSrv.ReapStalePlaybackSessions(jobCtx, jellyfin.DefaultPlaybackSessionIdleTimeout)
			return nil
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "livetv_sync",
		Name:     "直播源定时同步",
		Interval: 60 * time.Second,
		Run: func(jobCtx context.Context) error {
			_ = liveTVSvc.RunScheduledSyncs(jobCtx, time.Now().UTC())
			return nil
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "discover_cache_prune",
		Name:     "发现推荐缓存清理",
		Interval: 30 * time.Minute,
		Run: func(jobCtx context.Context) error {
			discoverSvc.PruneExpiredCache(jobCtx)
			return nil
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "lazy_enrichment",
		Name:     "补全元数据与视频信息",
		Interval: 5 * time.Minute,
		Run: func(jobCtx context.Context) error {
			_, err := enrichmentSvc.EnrichPendingBatch(jobCtx, 20)
			return err
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "telemetry_prune",
		Name:     "审计事件与运行日志定期清理",
		Interval: 24 * time.Hour,
		Run: func(jobCtx context.Context) error {
			return events.PruneOld(jobCtx, cfgMgr.Get().TelemetryRetention, 100000)
		},
	})
	// R-G15: scheduled online backup (checked every 10m; actual cadence from
	// backup_interval_hours) with retention and optional off-volume export.
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:          "scheduled_backup",
		Name:        "定时在线数据库备份",
		Interval:    10 * time.Minute,
		ExecTimeout: scheduledBackupExecTimeout,
		Run: func(jobCtx context.Context) error {
			c := cfgMgr.Get()
			if c.BackupIntervalHours <= 0 {
				return nil
			}
			path, bErr := db.RunScheduledBackupIfDue(jobCtx, database, db.ScheduledBackupOptions{
				BackupDir: cfgMgr.BackupsDir(),
				ExportDir: c.BackupExportDir,
				Retention: c.BackupRetentionCount,
				Interval:  time.Duration(c.BackupIntervalHours) * time.Hour,
				Timeout:   time.Duration(c.BackupTimeoutSec) * time.Second,
			})
			if bErr != nil {
				slog.Warn("scheduled backup failed", "err", bErr.Error())
				return bErr
			}
			if path != "" {
				slog.Info("scheduled backup completed", "backup", path)
			}
			return nil
		},
	})
	_ = scheduler.Register(kernel.SchedulerJobSpec{
		ID:       "plugin_update_check",
		Name:     "插件更新检查",
		Interval: 30 * time.Minute,
		Run: func(jobCtx context.Context) error {
			_, err := pm.CheckAndAutoUpdate(jobCtx, false)
			return err
		},
	})
	scheduler.Start(ctx)
	defer scheduler.Stop()

	stopDropCompensation := startDropCompensation(ctx, eventBus, scheduler, func(ctx context.Context, topic kernel.EventTopic, total uint64) {
		slog.Warn("eventbus subscriber buffer full, events dropped", "topic", string(topic), "dropped_total", total)
		events.RecordAlert(ctx, "warning", "kernel_eventbus", "EVENTBUS_DROPPED",
			fmt.Sprintf("事件总线订阅 %s 缓冲已满，已丢弃 %d 条事件；已请求补偿对账，请检查负载或订阅消费速度", topic, total))
	})
	defer stopDropCompensation()

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           newRootHandler(admSrv, web.Handler(), jfSrv),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("yijie server started", "listen", cfg.ListenAddr, "server_id", cfg.ServerID, "jellyfin_compat", config.JellyfinVer)
		listenURL := "http://" + cfg.ListenAddr
		if strings.HasPrefix(cfg.ListenAddr, ":") {
			listenURL = "http://0.0.0.0" + cfg.ListenAddr
		}
		fmt.Printf("%s listening on %s (Web Admin: /, Jellyfin API: /*)\n", config.AppName, listenURL)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server error", "err", err.Error())
			stop()
		}
	}()

	<-ctx.Done()
	slog.Info("yijie shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}

const (
	reconcileJobID = "reconciler_subscriptions"
	// Backup and integrity verification each get up to 7200s, even after a
	// live config update. Leave additional time for retention and export.
	scheduledBackupExecTimeout = 2*(2*time.Hour) + 10*time.Minute
)

// R-G16: Publish only signals the worker. The bus counters retain per-topic
// totals even when multiple drops coalesce during an alert or reconcile run.
func startDropCompensation(parent context.Context, bus *kernel.EventBus, scheduler *kernel.KernelScheduler,
	alert func(context.Context, kernel.EventTopic, uint64)) func() {
	ctx, cancel := context.WithCancel(parent)
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	bus.SetDropObserver(func(kernel.EventTopic, uint64) { signal() })
	// Include startup drops before the scheduler was ready.
	if bus.DroppedCount() > 0 {
		signal()
	}
	go func() {
		defer close(done)
		lastAlert := make(map[kernel.EventTopic]time.Time)
		var previous map[kernel.EventTopic]uint64
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
			current := bus.DroppedByTopic()
			if maps.Equal(previous, current) {
				continue
			}
			for topic, total := range current {
				if total == previous[topic] || time.Since(lastAlert[topic]) < time.Minute {
					continue
				}
				lastAlert[topic] = time.Now()
				alertCtx, stop := context.WithTimeout(ctx, 3*time.Second)
				alert(alertCtx, topic, total)
				stop()
			}
			previous = current
			if ctx.Err() != nil {
				return
			}
			// RunNow shares the periodic/event job guard. If busy, the next
			// periodic run will pick up remaining persisted state.
			runCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			_ = scheduler.RunNow(runCtx, reconcileJobID)
			stop()
		}
	}()
	return func() {
		bus.SetDropObserver(nil)
		cancel()
		<-done
	}
}

func newRootHandler(admSrv, webHandler, jfSrv http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/api/v1/") || p == "/metrics" || p == "/health/deep":
			admSrv.ServeHTTP(w, r)
		case p == "/" || p == "/index.html" || p == "/favicon.ico" ||
			p == "/libraries" || strings.HasPrefix(p, "/libraries/") ||
			p == "/discover" || strings.HasPrefix(p, "/discover/") ||
			p == "/favorites" || strings.HasPrefix(p, "/favorites/") ||
			p == "/tv" || strings.HasPrefix(p, "/tv/") ||
			p == "/admin" || strings.HasPrefix(p, "/admin/") ||
			strings.HasPrefix(p, "/assets/"):
			webHandler.ServeHTTP(w, r)
		default:
			jfSrv.ServeHTTP(w, r)
		}
	})
}

type scraperMetadataEnricher struct {
	db  *sql.DB
	scr *scraper.Service
}

func (e *scraperMetadataEnricher) EnrichWork(ctx context.Context, work kernel.Work) (*kernel.MetadataPatch, error) {
	if e == nil || e.db == nil || e.scr == nil {
		return nil, errors.New("metadata enricher unavailable")
	}
	if e.scr.IsAutoScrapeStopped() {
		return nil, errors.New("auto scrape is paused")
	}
	var itemID string
	if err := e.db.QueryRowContext(ctx, `SELECT id FROM media_items WHERE work_id = ? AND missing = 0 LIMIT 1`, work.ID).Scan(&itemID); err != nil || itemID == "" {
		return nil, errors.New("no projected media_item for work")
	}
	if err := e.scr.ScrapeItem(ctx, itemID, work.CanonicalKeys.TMDB, false, false); err != nil {
		return nil, err
	}
	var title, origTitle, tmdbID, imdbID, doubanID, overview, poster, backdrop string
	var year int
	var rating float64
	if err := e.db.QueryRowContext(ctx, `
		SELECT title, original_title, COALESCE(year, 0), tmdb_id, imdb_id, COALESCE(douban_id, ''),
		       overview, poster_path, COALESCE(backdrop_path, ''), COALESCE(community_rating, 0)
		FROM media_items WHERE id = ?
	`, itemID).Scan(&title, &origTitle, &year, &tmdbID, &imdbID, &doubanID, &overview, &poster, &backdrop, &rating); err != nil {
		return nil, err
	}
	meta := map[string]any{}
	if overview != "" {
		meta["overview"] = overview
	}
	if poster != "" {
		meta["poster_path"] = poster
	}
	if backdrop != "" {
		meta["backdrop_path"] = backdrop
	}
	if rating > 0 {
		meta["community_rating"] = rating
	}
	return &kernel.MetadataPatch{
		Title:         title,
		OriginalTitle: origTitle,
		Year:          year,
		CanonicalKeys: kernel.CanonicalKeys{
			TMDB:   tmdbID,
			IMDB:   imdbID,
			Douban: doubanID,
		},
		Metadata: meta,
	}, nil
}

type localSourceProber struct {
	cfgMgr *config.Manager
}

func (p *localSourceProber) ProbeSource(ctx context.Context, src kernel.MediaSource) (*kernel.TechProfile, error) {
	if p == nil || p.cfgMgr == nil || src.SourceKind != kernel.SourceKindLocal || strings.TrimSpace(src.FilePath) == "" {
		return nil, nil
	}
	if _, err := os.Stat(src.FilePath); err != nil {
		return nil, nil
	}
	info, err := probe.ProbeMedia(ctx, p.cfgMgr.Get().FFprobePath, src.FilePath)
	if err != nil || info == nil {
		return nil, nil
	}
	return &kernel.TechProfile{
		Container:    info.Container,
		VideoCodec:   info.VideoCodec,
		AudioCodec:   info.AudioCodec,
		Width:        info.Width,
		Height:       info.Height,
		Bitrate:      info.Bitrate,
		RuntimeTicks: info.RuntimeTicks,
	}, nil
}

func envOrDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func runSandboxExec(args []string) error {
	fs := flag.NewFlagSet("sandbox-exec", flag.ContinueOnError)
	policyPath := fs.String("policy", "", "sandbox policy JSON path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*policyPath) == "" {
		return fmt.Errorf("--policy required")
	}
	return sandbox.ApplyAndExec(*policyPath, fs.Args())
}

func printHelp() {
	fmt.Printf(`%s %s - NAS media management & Jellyfin-compatible streaming server

Usage:
  %s [serve] [flags]
  %s probe
  %s contract-test
  %s sandbox-exec --policy <file> -- <plugin> [args...]
  %s version

Flags:
  --config-dir string   configuration directory (env YIJIE_CONFIG_DIR, default "./config")
  --data-dir string     data and SQLite directory (env YIJIE_DATA_DIR, default "./data")
  --listen string       HTTP listen address (env YIJIE_LISTEN, default ":8096")
`, config.AppName, config.AppVersion, config.AppName, config.AppName, config.AppName, config.AppName, config.AppName)
}
