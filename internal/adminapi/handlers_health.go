package adminapi

import (
	"net/http"
	"time"

	"yijie/internal/kernel"
)

// pluginLockStuckThreshold marks a cloud sync lock held suspiciously long
// (R-M15): sync passes take minutes; a lock held for tens of minutes means a
// wedged plugin RPC is blocking the whole provider.
const pluginLockStuckThreshold = 15 * time.Minute

// deepHealthReport is the minimal, safe-to-expose payload for orchestrators.
type deepHealthReport struct {
	Status       string                      `json:"status"`
	Healthy      bool                        `json:"healthy"`
	Scheduler    *kernel.SchedulerDeepHealth `json:"scheduler,omitempty"`
	StuckPlugins map[string]time.Duration    `json:"stuck_plugin_locks,omitempty"`
}

// handleDeepHealth serves GET /health/deep for Docker HEALTHCHECK (R-M15).
// Unlike /System/Ping (always 200), it fails when the scheduler stopped
// firing periodic jobs or a plugin sync lock is wedged beyond threshold, so
// the container runtime can restart a half-broken process automatically.
func (s *Server) handleDeepHealth(w http.ResponseWriter, _ *http.Request) {
	rep := deepHealthReport{Status: "ok", Healthy: true}

	if s.scheduler != nil {
		sh := s.scheduler.DeepHealth()
		rep.Scheduler = &sh
		if !sh.Healthy {
			rep.Healthy = false
		}
	}
	if s.strm != nil {
		stuck := s.strm.PluginLockHealth(pluginLockStuckThreshold)
		if len(stuck) > 0 {
			rep.StuckPlugins = stuck
			rep.Healthy = false
		}
	}
	if !rep.Healthy {
		rep.Status = "degraded"
		writeJSON(w, http.StatusServiceUnavailable, rep)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
