package pluginmgr

import (
	"testing"
	"time"

	"yijie/internal/kernel"
)

func TestRecordRateBudgetSuccessClearsConsecutiveFailures(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     100,
		Burst:          10,
		InitialBackoff: 30 * time.Second,
		MaxBackoff:     time.Minute,
		BackoffFactor:  2,
	})
	pm.SetRateBudget(rb)
	rb.RecordRateLimit("resolver_a", 0)
	rb.RecordRateLimit("resolver_a", 0)
	if st := rb.Status("resolver_a"); st.ConsecutiveFailures != 2 || !st.InBackoff {
		t.Fatalf("setup expected two failures and backoff, got %+v", st)
	}
	pm.recordRateBudgetSuccess("resolver_a")
	if st := rb.Status("resolver_a"); st.ConsecutiveFailures != 0 || st.InBackoff {
		t.Fatalf("successful resolver call must clear failures/backoff, got %+v", st)
	}
	// Empty/nil budget must be safe no-ops.
	pm.SetRateBudget(nil)
	pm.recordRateBudgetSuccess("resolver_a")
}
