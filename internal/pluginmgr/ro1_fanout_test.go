package pluginmgr

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestFanOutRPCBoundsConcurrencyAndPreservesOrder(t *testing.T) {
	const n = 9
	var inFlight, maxInFlight atomic.Int32
	results, errs := fanOutRPC(context.Background(), n, pluginFanoutConcurrency, 2*time.Second, func(ctx context.Context, i int) (int, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		// Earlier indexes sleep longer so completion order differs from input order.
		time.Sleep(time.Duration(n-i) * 5 * time.Millisecond)
		inFlight.Add(-1)
		if i == 4 {
			return 0, errors.New("plugin 4 failed")
		}
		return i * 10, nil
	})
	if got := maxInFlight.Load(); got > pluginFanoutConcurrency {
		t.Fatalf("concurrency exceeded bound: got %d want <= %d", got, pluginFanoutConcurrency)
	}
	for i := 0; i < n; i++ {
		if i == 4 {
			if errs[i] == nil {
				t.Fatalf("index 4 error lost")
			}
			continue
		}
		if errs[i] != nil || results[i] != i*10 {
			t.Fatalf("index %d result=%d err=%v, want stable order %d", i, results[i], errs[i], i*10)
		}
	}
}

func TestFanOutRPCPerCallTimeoutAndContextCancel(t *testing.T) {
	start := time.Now()
	_, errs := fanOutRPC(context.Background(), 1, 1, 40*time.Millisecond, func(ctx context.Context, i int) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})
	if errs[0] == nil || !errors.Is(errs[0], context.DeadlineExceeded) {
		t.Fatalf("expected per-call deadline exceeded, got %v", errs[0])
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("per-call timeout not enforced, elapsed=%v", elapsed)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	var invoked atomic.Int32
	_, errs = fanOutRPC(cctx, 2, 1, time.Second, func(ctx context.Context, i int) (int, error) {
		invoked.Add(1)
		return 0, ctx.Err()
	})
	if invoked.Load() != 0 {
		t.Fatalf("fn must not run after ctx cancellation, invoked=%d", invoked.Load())
	}
	for i := range errs {
		if !errors.Is(errs[i], context.Canceled) {
			t.Fatalf("expected canceled at index %d, got %v", i, errs[i])
		}
	}
}
