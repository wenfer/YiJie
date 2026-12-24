package kernel_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/db"
	"yijie/internal/kernel"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "kernel_test.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func seedUserAndLibrary(t *testing.T, d *db.DB, userID, libID string) {
	t.Helper()
	now := "2026-01-01T00:00:00Z"
	if userID != "" {
		if _, err := d.Exec(`INSERT OR IGNORE INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES(?, ?, 'hash', 'admin', 0, ?, ?)`, userID, "user_"+userID, now, now); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	if libID != "" {
		if _, err := d.Exec(`INSERT OR IGNORE INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES(?, ?, 'movie', '["/media"]', ?, ?)`, libID, "Library "+libID, now, now); err != nil {
			t.Fatalf("seed library: %v", err)
		}
	}
}

func TestEventBusFanOutAndNonBlockingDrop(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	workCh, unsubWork := bus.Subscribe(kernel.TopicWorkUpserted, 2)
	defer unsubWork()

	allCh, unsubAll := bus.SubscribeAll(4)
	defer unsubAll()

	slowCh, unsubSlow := bus.Subscribe(kernel.TopicWorkUpserted, 1)
	defer unsubSlow()

	// Publish 3 events without reading slowCh: must never block, and slowCh drops 2.
	for i := 0; i < 3; i++ {
		bus.Publish(kernel.TopicWorkUpserted, kernel.WorkUpsertedEvent{
			WorkID:  fmt.Sprintf("wrk_%d", i),
			Kind:    kernel.WorkKindMovie,
			Title:   "Demo",
			Created: i == 0,
		})
	}
	bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
		SourceID: "src_1",
		WorkID:   "wrk_0",
	})

	if bus.DroppedCount() < 2 {
		t.Fatalf("expected non-blocking drops on full buffers, got dropped=%d", bus.DroppedCount())
	}

	// Drain wildcard subscriber: must have received all 4 events.
	receivedAll := 0
	for i := 0; i < 4; i++ {
		select {
		case <-allCh:
			receivedAll++
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for wildcard event %d", i)
		}
	}
	if receivedAll != 4 {
		t.Fatalf("expected 4 wildcard events, got %d", receivedAll)
	}

	// Drain slowCh (buffer 1) and workCh (buffer 2).
	<-slowCh
	<-workCh
	<-workCh

	// Unsubscribe is idempotent and closes the channel.
	unsubWork()
	unsubWork()
	if _, ok := <-workCh; ok {
		t.Fatalf("expected workCh closed after unsubscribe")
	}
}

func TestRateBudgetTokenBucketAndExponentialBackoff(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     1.0,
		Burst:          2,
		InitialBackoff: 5 * time.Second,
		MaxBackoff:     30 * time.Second,
		BackoffFactor:  2.0,
	}).WithClock(func() time.Time { return now })

	// Burst of 2 succeeds immediately.
	if ok, wait := rb.Allow("pan115"); !ok || wait != 0 {
		t.Fatalf("1st Allow failed: ok=%v wait=%v", ok, wait)
	}
	if ok, wait := rb.Allow("pan115"); !ok || wait != 0 {
		t.Fatalf("2nd Allow failed: ok=%v wait=%v", ok, wait)
	}
	// 3rd is denied with ~1s retry wait.
	if ok, wait := rb.Allow("pan115"); ok || wait <= 0 {
		t.Fatalf("expected 3rd Allow denied, got ok=%v wait=%v", ok, wait)
	}

	// Independent provider is unaffected.
	if ok, _ := rb.Allow("openlist"); !ok {
		t.Fatalf("expected openlist bucket isolated from pan115")
	}

	// Advance clock by 1s -> 1 token replenished.
	now = now.Add(time.Second)
	if ok, _ := rb.Allow("pan115"); !ok {
		t.Fatalf("expected pan115 refilled after 1s")
	}

	// Trigger rate limit backoff escalation: 5s -> 10s -> 20s -> capped at 30s.
	d1 := rb.RecordRateLimit("pan115", 0)
	if d1 != 5*time.Second {
		t.Fatalf("expected 5s initial backoff, got %v", d1)
	}
	if ok, retry := rb.Allow("pan115"); ok || retry != 5*time.Second {
		t.Fatalf("expected denied during 5s backoff, got ok=%v retry=%v", ok, retry)
	}

	d2 := rb.RecordRateLimit("pan115", 0)
	if d2 != 10*time.Second {
		t.Fatalf("expected 10s 2nd backoff, got %v", d2)
	}
	// Server Retry-After larger than computed (20s) is honored.
	d3 := rb.RecordRateLimit("pan115", 25*time.Second)
	if d3 != 25*time.Second {
		t.Fatalf("expected 25s server retry-after honored, got %v", d3)
	}
	d4 := rb.RecordRateLimit("pan115", 0)
	if d4 != 30*time.Second {
		t.Fatalf("expected capped 30s backoff, got %v", d4)
	}

	st := rb.Status("pan115")
	if !st.InBackoff || st.ConsecutiveFailures != 4 {
		t.Fatalf("unexpected budget status: %+v", st)
	}

	// Wait respects context cancellation cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := rb.Wait(ctx, "pan115"); err == nil {
		t.Fatalf("expected Wait to return context deadline error during backoff")
	}

	// After cooldown expires and success is recorded, backoff resets to initial 5s.
	now = now.Add(35 * time.Second)
	if ok, _ := rb.Allow("pan115"); !ok {
		t.Fatalf("expected pan115 allowed after backoff expiry")
	}
	rb.RecordSuccess("pan115")
	if dReset := rb.RecordRateLimit("pan115", 0); dReset != 5*time.Second {
		t.Fatalf("expected reset backoff back to 5s, got %v", dReset)
	}
}

func TestConservativeProviderBudgetConfig(t *testing.T) {
	cfg := kernel.ConservativeProviderBudgetConfig()
	if cfg.RatePerSec != 0.6 || cfg.Burst != 1 {
		t.Fatalf("unexpected rate/burst: %+v", cfg)
	}
	if cfg.InitialBackoff != 15*time.Minute || cfg.MaxBackoff != 24*time.Hour || cfg.BackoffFactor != 4.0 {
		t.Fatalf("unexpected backoff config: %+v", cfg)
	}
	rb := kernel.NewRateBudget(cfg)
	if ok, _ := rb.Allow("any-cloud-provider"); !ok {
		t.Fatalf("expected initial burst token allowed")
	}
	if ok, wait := rb.Allow("any-cloud-provider"); ok || wait <= 0 {
		t.Fatalf("expected second immediate call throttled, got ok=%v wait=%v", ok, wait)
	}
}
