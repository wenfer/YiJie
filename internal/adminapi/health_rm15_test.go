package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"time"
	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/strm"
	"yijie/internal/telemetry"
)

func setupDeepHealthServer(t *testing.T) (*Server, *strm.Service, *kernel.KernelScheduler) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	pm := pluginmgr.NewManager(d.DB, cfg, events, nil)
	strmSvc := strm.NewService(d.DB, cfg, pm, libSvc, events)
	sched := kernel.NewKernelScheduler(nil)

	srv := NewServer(Deps{DB: d.DB, Cfg: cfg, Auth: authSvc, Lib: libSvc, Plugins: pm, Strm: strmSvc, Scheduler: sched, Events: events})
	return srv, strmSvc, sched
}

// TestB2R_M15DeepHealthHealthy verifies the deep probe returns 200 with a
// live scheduler and no wedged plugin locks.
func TestB2R_M15DeepHealthHealthy(t *testing.T) {
	srv, _, sched := setupDeepHealthServer(t)

	sched.Register(kernel.SchedulerJobSpec{
		ID:       "tick",
		Interval: time.Hour,
		Run:      func(ctx context.Context) error { return nil },
	})
	sctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(sctx)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health/deep", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 healthy, got %d: %s", rec.Code, rec.Body.String())
	}
	var rep deepHealthReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Healthy || rep.Status != "ok" {
		t.Fatalf("unexpected healthy report: %+v", rep)
	}
}

// TestB2R_M15DeepHealthStuckPluginLock verifies a wedged plugin sync lock
// turns the deep probe 503 so Docker restarts the container (R-M15).
func TestB2R_M15DeepHealthStuckPluginLock(t *testing.T) {
	srv, strmSvc, _ := setupDeepHealthServer(t)

	// Directly mark the pan115 lock as held far beyond the threshold.
	strmSvc.SetPluginLockHeldForTest("pan115", time.Now().UTC().Add(-time.Hour))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health/deep", nil)
	srv.handleDeepHealth(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 degraded on stuck plugin lock, got %d: %s", rec.Code, rec.Body.String())
	}
	var rep deepHealthReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Healthy || rep.Status != "degraded" {
		t.Fatalf("unexpected degraded report: %+v", rep)
	}
	if _, ok := rep.StuckPlugins["pan115"]; !ok {
		t.Fatalf("pan115 must be listed as stuck: %+v", rep.StuckPlugins)
	}
}
