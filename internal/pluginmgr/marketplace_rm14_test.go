package pluginmgr

import (
	"context"
	"errors"
	"testing"
	"time"

	"yijie/internal/kernel"
)

// TestB2R_M14ManagerRateBudgetGatesStorageRPCs reproduces the RateBudget
// bypass: Manager storage/resolver entry points must pace through the shared
// per-provider budget, returning kernel.ErrRateLimited instead of bare RPCs.
func TestB2R_M14ManagerRateBudgetGatesStorageRPCs(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     1000,
		Burst:          1,
		InitialBackoff: time.Minute,
		MaxBackoff:     time.Minute,
		BackoffFactor:  1,
	})
	pm.SetRateBudget(rb)

	if err := pm.allowRateBudget("p1"); err != nil {
		t.Fatalf("first admission should consume the burst token: %v", err)
	}
	err := pm.allowRateBudget("p1")
	if !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("second admission must be rate limited, got %v", err)
	}

	// A different provider still has its own bucket.
	if err := pm.allowRateBudget("p2"); err != nil {
		t.Fatalf("per-provider isolation broken: %v", err)
	}

	// Blocking wait honors a caller deadline shorter than the refill window
	// and reports ErrRateBudgetWaitTimeout (NOT kernel.ErrRateLimited) so local
	// queueing is never escalated into a global upstream risk-control breaker.
	rbSlow := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     0.001, // ~17 minutes per token
		Burst:          1,
		InitialBackoff: time.Minute,
		MaxBackoff:     time.Minute,
		BackoffFactor:  1,
	})
	pm.SetRateBudget(rbSlow)
	_ = pm.allowRateBudget("p3")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = pm.waitRateBudget(ctx, "p3")
	if !errors.Is(err, ErrRateBudgetWaitTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitRateBudget must surface ErrRateBudgetWaitTimeout/DeadlineExceeded on deadline, got %v", err)
	}
	if errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("local wait timeout must NOT wrap kernel.ErrRateLimited, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waitRateBudget must not block beyond the caller deadline")
	}
	if rbSlow.Status("p3").InBackoff {
		t.Fatal("local wait timeout must not put provider into global backoff")
	}

	// Caller cancellation must return context.Canceled without triggering rate-limit semantics.
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	err = pm.waitRateBudget(cctx, "p3")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitRateBudget must return context.Canceled on cancellation, got %v", err)
	}
	if errors.Is(err, kernel.ErrRateLimited) || errors.Is(err, ErrRateBudgetWaitTimeout) {
		t.Fatalf("canceled wait must not wrap ErrRateLimited or ErrRateBudgetWaitTimeout, got %v", err)
	}
	if rbSlow.Status("p3").InBackoff {
		t.Fatal("canceled wait must not put provider into global backoff")
	}
}
