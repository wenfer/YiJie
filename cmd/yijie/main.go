//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"yijie/internal/adminapi"
	"yijie/internal/auth"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/contract"
	"yijie/internal/db"
	"yijie/internal/jellyfin"
	"yijie/internal/library"
	"yijie/internal/livetv"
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
			fmt.Printf("%s %s (commit=%s, built=%s, Jellyfin compat %s, Linux-only)\n", config.AppName, config.AppVersion, config.GitCommit, config.BuildTime, config.JellyfinVer)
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

	database, err := db.OpenWithBackupDir(cfgMgr.DBPath(), cfgMgr.BackupsDir())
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
	orgSvc := organize.NewService(database.DB, cfgMgr, libSvc, events)
	scrSvc := scraper.NewService(database.DB, cfgMgr, events, nil)
	pm := pluginmgr.NewManager(database.DB, cfgMgr, events, slog)
	strmSvc := strm.NewService(database.DB, cfgMgr, pm, libSvc, events)
	liveTVSvc := livetv.NewService(database.DB, cfgMgr, events)
	transcodeMgr := transcode.NewManager(database.DB, cfgMgr, events, slog)
	defer transcodeMgr.ShutdownAll()
	thumbSvc := thumbs.NewService(database.DB, cfgMgr, transcodeMgr, events)
	cfgPkgSvc := cfgpkg.NewService(database.DB, cfgMgr, pm, events)
	taskMgr := tasks.NewManager()
	runner := contract.NewRunner()

	jfSrv := jellyfin.NewServer(database.DB, cfgMgr, authSvc, events, slog)
	jfSrv.SetStrmDeliverer(strmSvc)
	jfSrv.SetLiveTVService(liveTVSvc)
	jfSrv.SetTranscodeManager(transcodeMgr)
	jfSrv.SetThumbnailService(thumbSvc)
	jfSrv.SetLibraryService(libSvc)

	admSrv := adminapi.NewServer(adminapi.Deps{
		DB:        database.DB,
		Cfg:       cfgMgr,
		Auth:      authSvc,
		Lib:       libSvc,
		Org:       orgSvc,
		Scr:       scrSvc,
		Plugins:   pm,
		Strm:      strmSvc,
		LiveTV:    liveTVSvc,
		Transcode: transcodeMgr,
		Thumbs:    thumbSvc,
		CfgPkg:    cfgPkgSvc,
		Tasks:     taskMgr,
		Events:    events,
		Logger:   logger,
		Contract: runner,
		OnLibraryChanged: func(libID string, items []string) {
			jfSrv.NotifyLibraryChanged(libID, items...)
		},
		OnLibraryItemsRemoved: func(libID string, items []string) {
			jfSrv.NotifyLibraryItemsRemoved(libID, items...)
		},
		OnAuthorizeQuickConnect: jfSrv.AuthorizeQuickConnect,
	})

	webHandler := web.Handler()

	rootHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/api/v1/") || p == "/metrics":
			admSrv.ServeHTTP(w, r)
		case p == "/" || p == "/index.html" || p == "/admin" || strings.HasPrefix(p, "/admin/") || strings.HasPrefix(p, "/assets/") || p == "/favicon.ico":
			webHandler.ServeHTTP(w, r)
		default:
			jfSrv.ServeHTTP(w, r)
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Start UDP 7359 Jellyfin LAN discovery (FR-14).
	if err := jellyfin.StartUDPDiscovery(ctx, cfgMgr, slog); err != nil {
		slog.Warn("udp discovery failed to bind", "port", cfg.UDPPort, "err", err.Error())
	}

	// Start enabled plugins and watch-dir poll loop.
	pm.StartEnabledPlugins(ctx)
	defer pm.ShutdownAll()

	// Clear abandoned playback sessions left from an unclean shutdown, then maintain watch/strm/session lifecycle cleanly.
	jfSrv.ReapStalePlaybackSessions(context.Background(), jellyfin.DefaultPlaybackSessionIdleTimeout)

	// Independent non-blocking periodic schedulers (each guarded against overlapping runs).
	startPeriodicLoop(ctx, 10*time.Second, func() {
		_, _ = orgSvc.PollOnce(ctx)
	})
	startPeriodicLoop(ctx, 15*time.Second, func() {
		_ = strmSvc.RunScheduledTasks(ctx, time.Now().UTC())
	})
	startPeriodicLoop(ctx, 60*time.Second, func() {
		libSvc.RunScheduledScans(ctx, time.Now().UTC(), func(libID string, sum *library.ScanSummary) {
			if sum == nil {
				return
			}
			if len(sum.NewItemIDs) > 0 {
				admSrv.TriggerAutoScrape(sum.NewItemIDs)
			}
			jfSrv.NotifyLibraryChanged(libID, sum.NewItemIDs...)
		})
	})
	startPeriodicLoop(ctx, 30*time.Second, func() {
		transcodeMgr.PruneIdle(10 * time.Minute)
		jfSrv.ReapStalePlaybackSessions(ctx, jellyfin.DefaultPlaybackSessionIdleTimeout)
	})
	startPeriodicLoop(ctx, 60*time.Second, func() {
		_ = liveTVSvc.RunScheduledSyncs(ctx, time.Now().UTC())
	})

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           rootHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("yijie server started", "listen", cfg.ListenAddr, "server_id", cfg.ServerID, "jellyfin_compat", config.JellyfinVer)
		fmt.Printf("%s listening on http://0.0.0.0%s (Web Admin: /, Jellyfin API: /*)\n", config.AppName, cfg.ListenAddr)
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

func startPeriodicLoop(ctx context.Context, interval time.Duration, fn func()) {
	go func() {
		var running atomic.Bool
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if running.CompareAndSwap(false, true) {
					go func() {
						defer running.Store(false)
						fn()
					}()
				}
			}
		}
	}()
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
