package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"yijie/internal/adminapi"
	"yijie/internal/config"
	"yijie/internal/kernel"
	"yijie/internal/strm"
)

func TestRootHandlerDeepHealth(t *testing.T) {
	// Keep admin server initialization independent of installed media tools.
	t.Setenv("PATH", t.TempDir())
	cfg, err := config.NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mounts := strm.NewService(nil, cfg, nil, nil, nil)
	admin := adminapi.NewServer(adminapi.Deps{Cfg: cfg, Strm: mounts})
	root := newRootHandler(admin, http.NotFoundHandler(), http.NotFoundHandler())
	check := func(code int, status string) {
		t.Helper()
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/deep", nil))
		var report struct{ Status string }
		if rec.Code != code || json.Unmarshal(rec.Body.Bytes(), &report) != nil || report.Status != status {
			t.Fatalf("GET /health/deep = %d %s, want %d %s", rec.Code, rec.Body, code, status)
		}
	}
	check(http.StatusOK, "ok")
	mounts.SetPluginLockHeldForTest("test", time.Now().Add(-time.Hour))
	check(http.StatusServiceUnavailable, "degraded")
}

func TestRootHandlerDispatch(t *testing.T) {
	handler := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Handler", name) }
	}
	root := newRootHandler(handler("admin"), handler("web"), handler("jellyfin"))
	for path, want := range map[string]string{
		"/api/v1/setup/status": "admin",
		"/metrics":             "admin",
		"/admin":               "web",
		"/libraries/items/1":   "web",
		"/System/Ping":         "jellyfin",
		"/health/deep/extra":   "jellyfin",
	} {
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Handler"); got != want {
			t.Errorf("GET %s dispatched to %q, want %q", path, got, want)
		}
	}
}

func TestDropCompensation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := kernel.NewEventBus()
		defer bus.Close()
		const topic = kernel.TopicSourceMounted
		_, unsubscribe := bus.Subscribe(topic, 1)
		defer unsubscribe()
		bus.Publish(topic, nil) // Fill the queue.

		scheduler := kernel.NewKernelScheduler(bus)
		release := make(chan struct{})
		runs := 0
		if err := scheduler.Register(kernel.SchedulerJobSpec{
			ID: reconcileJobID,
			Run: func(ctx context.Context) error {
				runs++
				<-release
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		go func() { _ = scheduler.RunNow(t.Context(), reconcileJobID) }()
		synctest.Wait()

		var alerts []uint64
		stop := startDropCompensation(t.Context(), bus, scheduler, func(ctx context.Context, got kernel.EventTopic, total uint64) {
			if got != topic {
				t.Errorf("alert for %q, want %q", got, topic)
			}
			alerts = append(alerts, total)
			time.Sleep(time.Second) // Simulate a slow SQLite write.
		})
		defer stop()
		start := time.Now()
		bus.Publish(topic, nil)
		if time.Since(start) != 0 {
			t.Error("publishing a dropped event waited for the alert")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if runs != 1 || len(alerts) != 1 || alerts[0] != 1 {
			t.Errorf("while job busy: runs=%d alerts=%v", runs, alerts)
		}
		close(release)
		synctest.Wait()

		bus.Publish(topic, nil)
		synctest.Wait()
		if runs != 2 || len(alerts) != 1 {
			t.Errorf("within alert cooldown: runs=%d alerts=%v", runs, alerts)
		}
		time.Sleep(time.Minute)
		bus.Publish(topic, nil)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if runs != 3 || len(alerts) != 2 || alerts[1] != 3 {
			t.Errorf("after alert cooldown: runs=%d alerts=%v", runs, alerts)
		}
	})
}

func TestScheduledBackupTimeoutCoversBothPhases(t *testing.T) {
	cfg, err := config.NewManager(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.BackupTimeoutSec = 24 * 60 * 60 // Clamped to the supported maximum.
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if phases := 2 * time.Duration(cfg.Get().BackupTimeoutSec) * time.Second; scheduledBackupExecTimeout <= phases {
		t.Fatalf("scheduler timeout %s must cover backup, integrity check (%s total) and export", scheduledBackupExecTimeout, phases)
	}
}
