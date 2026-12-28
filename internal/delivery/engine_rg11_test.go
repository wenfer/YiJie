package delivery

import (
	"context"
	"errors"
	"testing"
	"time"
)

// gatedResolver blocks the first ResolveStream until release is closed.
type gatedResolver struct {
	release chan struct{}
	calls   chan struct{}
}

func (r *gatedResolver) ResolveStream(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
	if r.calls != nil {
		select {
		case r.calls <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case <-r.release:
		return &ResolvedStream{URL: "https://example.com/stream.mkv", Mode: "redirect", ExpiresAt: time.Now().Add(time.Hour)}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestRG11SingleflightWaiterReturnsOnContextCancel: R-G11 — a coalescing
// waiter blocked in singleflight wg.Wait() must observe its own context
// cancellation and return promptly with ctx.Err(), not stay blocked until the
// in-flight resolve finishes.
func TestRG11SingleflightWaiterReturnsOnContextCancel(t *testing.T) {
	eng := NewEngine(Options{
		Resolver:      &gatedResolver{release: make(chan struct{}), calls: make(chan struct{}, 1)},
		MaxLinkTTL:    func() time.Duration { return time.Hour },
		ResolveTimeout: func() time.Duration { return 30 * time.Second },
	})

	ctx := context.Background()
	req := DeliveryRequest{SourceID: "src-1", TargetRef: "tgt-1"}
	const key = "cache-key-rg11"

	done := make(chan error, 1)
	go func() {
		_, _, err := eng.resolveWithCoalesce(ctx, key, req, false)
		done <- err
	}()

	// Wait until the flight is registered.
	deadline := time.Now().Add(2 * time.Second)
	for {
		eng.sfMu.Lock()
		_, inFlight := eng.flights[key]
		eng.sfMu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("resolver flight never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}

	waiterCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := eng.resolveWithCoalesce(waiterCtx, key, req, false)
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("cancelled waiter blocked %v in singleflight wait instead of returning on ctx.Done", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) && err == nil {
		t.Fatalf("waiter must fail with context error after cancellation, got err=%v", err)
	}

	// Release the leader and confirm it completes normally.
	close(eng.getResolver().(*gatedResolver).release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("leader resolve failed after release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader resolve did not complete after release")
	}
}
