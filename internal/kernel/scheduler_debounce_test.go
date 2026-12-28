package kernel_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/kernel"
)

// TestSchedulerDebounceEventOnlyTrailingEdgeNoRunner verifies that an event
// arriving inside the debounce window after the previous run already completed
// (so no active runner exists) is executed via the trailing-edge timer instead
// of being dropped forever.
func TestSchedulerDebounceEventOnlyTrailingEdgeNoRunner(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	sched := kernel.NewKernelScheduler(bus)
	var runs atomic.Int32
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:            "event_only_debounced",
		Name:          "event only debounced",
		Debounce:      60 * time.Millisecond,
		TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged},
		Run: func(ctx context.Context) error {
			runs.Add(1)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	defer sched.Stop()

	// First event executes immediately and finishes quickly, leaving no active runner.
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 1 {
		time.Sleep(2 * time.Millisecond)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected initial run to execute, got %d", runs.Load())
	}
	// Ensure first runner has released the running guard.
	for time.Now().Before(deadline) {
		st := sched.ListJobStatus()
		if len(st) == 1 && !st[0].Running {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Second event arrives well inside the 60ms debounce window with no active runner.
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("expected trailing-edge debounce timer to execute deferred event (2 runs), got %d", got)
	}

	// Verify no spurious extra runs after the trailing edge completes.
	time.Sleep(120 * time.Millisecond)
	if got := runs.Load(); got != 2 {
		t.Fatalf("expected exactly 2 runs after settling, got %d", got)
	}
}

// TestSchedulerDebounceContinuousHighFreqNoStarvation verifies that continuous
// high-frequency events spaced closer than Debounce never starve execution
// (lastTriggerAt must not slide forward on deferred events) and that the final
// trailing burst is always consumed.
func TestSchedulerDebounceContinuousHighFreqNoStarvation(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	sched := kernel.NewKernelScheduler(bus)
	var runs atomic.Int32
	var lastObservedSeq atomic.Int64
	var publishedSeq atomic.Int64

	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:            "high_freq_debounced",
		Name:          "high freq debounced",
		Debounce:      50 * time.Millisecond,
		TriggerTopics: []kernel.EventTopic{kernel.TopicSourceMounted},
		Run: func(ctx context.Context) error {
			lastObservedSeq.Store(publishedSeq.Load())
			runs.Add(1)
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	defer sched.Stop()

	// Continuously publish events every 10ms (5x faster than the 50ms debounce)
	// for 260ms. Without fixed-anchor trailing debounce, this starves forever.
	stopAt := time.Now().Add(260 * time.Millisecond)
	for time.Now().Before(stopAt) {
		publishedSeq.Add(1)
		bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{})
		time.Sleep(10 * time.Millisecond)
	}
	finalSeq := publishedSeq.Load()

	// Wait for the trailing edge to observe the final published sequence.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && lastObservedSeq.Load() < finalSeq {
		time.Sleep(5 * time.Millisecond)
	}

	if got := lastObservedSeq.Load(); got < finalSeq {
		t.Fatalf("final trailing event was not observed: lastObserved=%d finalSeq=%d runs=%d", got, finalSeq, runs.Load())
	}
	if got := runs.Load(); got < 3 {
		t.Fatalf("continuous burst starved debounced job: expected >= 3 runs over 260ms with 50ms debounce, got %d", got)
	}
}

// TestSchedulerDebounceCtxCancel verifies that cancelling ctx cancels pending
// trailing-edge timers cleanly (Stop returns promptly without running the
// deferred job) and aborts pending dirty reruns without invoking Run again.
func TestSchedulerDebounceCtxCancel(t *testing.T) {
	t.Run("pending_trailing_timer_cancelled", func(t *testing.T) {
		bus := kernel.NewEventBus()
		defer bus.Close()

		sched := kernel.NewKernelScheduler(bus)
		var runs atomic.Int32
		_ = sched.Register(kernel.SchedulerJobSpec{
			ID:            "cancel_timer_job",
			Name:          "cancel timer job",
			Debounce:      500 * time.Millisecond,
			TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged},
			Run: func(ctx context.Context) error {
				runs.Add(1)
				return nil
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		sched.Start(ctx)

		bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && runs.Load() < 1 {
			time.Sleep(2 * time.Millisecond)
		}
		for time.Now().Before(deadline) {
			st := sched.ListJobStatus()
			if len(st) == 1 && !st[0].Running {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}

		// Trigger a deferred event that arms the 500ms trailing timer.
		bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
		time.Sleep(20 * time.Millisecond)

		startStop := time.Now()
		cancel()
		sched.Stop()
		if elapsed := time.Since(startStop); elapsed > 250*time.Millisecond {
			t.Fatalf("Stop waited for debounce timer instead of cancelling immediately: %v", elapsed)
		}
		if got := runs.Load(); got != 1 {
			t.Fatalf("deferred job must not run after ctx cancellation, got %d runs", got)
		}
	})

	t.Run("dirty_rerun_aborts_on_ctx_cancel", func(t *testing.T) {
		bus := kernel.NewEventBus()
		defer bus.Close()

		sched := kernel.NewKernelScheduler(bus)
		var runs atomic.Int32
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		_ = sched.Register(kernel.SchedulerJobSpec{
			ID:            "cancel_rerun_job",
			Name:          "cancel rerun job",
			TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged},
			Run: func(ctx context.Context) error {
				if runs.Add(1) == 1 {
					entered <- struct{}{}
					<-release
				}
				return nil
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		sched.Start(ctx)

		bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
		<-entered

		// Queue dirty while run #1 is executing, then cancel before releasing run #1.
		bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
		time.Sleep(15 * time.Millisecond)
		cancel()
		close(release)
		sched.Stop()

		if got := runs.Load(); got != 1 {
			t.Fatalf("dirty rerun must not start after ctx cancellation, got %d runs", got)
		}
	})
}

// TestSchedulerPeriodicSharesDirtyDrain verifies that an event arriving while a
// periodic execution holds the running guard is drained upon completion rather
// than being stranded.
func TestSchedulerPeriodicSharesDirtyDrain(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	sched := kernel.NewKernelScheduler(bus)
	var runs atomic.Int32
	inPeriodic := make(chan struct{}, 1)
	release := make(chan struct{})

	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:            "periodic_and_event",
		Name:          "periodic and event",
		Interval:      30 * time.Millisecond,
		TriggerTopics: []kernel.EventTopic{kernel.TopicWorkUpserted},
		Run: func(ctx context.Context) error {
			if runs.Add(1) == 1 {
				inPeriodic <- struct{}{}
				<-release
			}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	defer sched.Stop()

	select {
	case <-inPeriodic:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for periodic run")
	}

	// Publish event while the periodic run holds job.running.
	bus.Publish(kernel.TopicWorkUpserted, kernel.WorkUpsertedEvent{WorkID: "w1"})
	time.Sleep(10 * time.Millisecond)
	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	if runs.Load() < 2 {
		t.Fatalf("expected dirty event queued during periodic run to trigger follow-up, got %d runs", runs.Load())
	}
}
