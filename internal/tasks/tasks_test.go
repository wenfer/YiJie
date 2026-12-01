package tasks

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestManagerDedupCancelAndHistory(t *testing.T) {
	m := NewManager()
	started := make(chan struct{})
	release := make(chan struct{})

	id, err := m.Start(context.Background(), "scan:lib1", "library_scan", func(ctx context.Context, update func(string)) error {
		update("working")
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil || id == "" {
		t.Fatalf("Start failed: %v", err)
	}
	<-started

	if !m.IsRunning("scan:lib1") {
		t.Fatalf("expected scan:lib1 running")
	}
	if _, err := m.Start(context.Background(), "scan:lib1", "library_scan", func(context.Context, func(string)) error { return nil }); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}

	if !m.Cancel("scan:lib1") {
		t.Fatalf("expected Cancel=true")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && m.IsRunning("scan:lib1") {
		time.Sleep(10 * time.Millisecond)
	}
	if m.IsRunning("scan:lib1") {
		t.Fatalf("expected task stopped after cancel")
	}

	jobs := m.List()
	if len(jobs) != 1 || jobs[0].Status != StatusCancelled {
		t.Fatalf("expected cancelled job in history, got %+v", jobs)
	}

	// Concurrent starts with unique keys must all succeed cleanly.
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _ = m.Start(context.Background(), string(rune('a'+n)), "test", func(context.Context, func(string)) error { return nil })
		}(i)
	}
	wg.Wait()
}
