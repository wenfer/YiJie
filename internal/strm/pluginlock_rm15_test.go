package strm

import (
	"testing"
	"time"
)

// TestB2R_M15PluginLockHealthTracksHeldLocks verifies the deep-health input:
// held plugin sync locks are observable with their held duration and vanish
// once released.
func TestB2R_M15PluginLockHealthTracksHeldLocks(t *testing.T) {
	_, _, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	unlock := strmSvc.lockPlugin("pan115")
	held := strmSvc.PluginLockHealth(0)
	if d, ok := held["pan115"]; !ok || d < 0 {
		t.Fatalf("expected pan115 lock reported as held, got %+v", held)
	}

	unlock()
	if held := strmSvc.PluginLockHealth(0); len(held) != 0 {
		t.Fatalf("released lock must not be reported, got %+v", held)
	}
}

// TestB2R_M15PluginLockHealthThreshold filters locks held shorter than the
// threshold so normal sync passes never trip the deep health check.
func TestB2R_M15PluginLockHealthThreshold(t *testing.T) {
	_, _, _, _, _, _, strmSvc := setupStrmSyncTestEnv(t)

	unlock := strmSvc.lockPlugin("aliyun")
	defer unlock()
	if held := strmSvc.PluginLockHealth(15 * time.Minute); len(held) != 0 {
		t.Fatalf("freshly acquired lock must not exceed a 15min threshold, got %+v", held)
	}
}
