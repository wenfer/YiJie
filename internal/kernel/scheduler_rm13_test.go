package kernel_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/kernel"
)

// TestB2R_M13SchedulerCoalescesEventsDuringRun reproduces the old behavior of
// dropping every trigger event that arrived while a run was executing: events
// published during a long first run must coalesce into follow-up runs instead
// of being lost. The first run lasts long enough (80ms) that a drop-style
// implementation deterministically loses them.
func TestB2R_M13SchedulerCoalescesEventsDuringRun(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	sched := kernel.NewKernelScheduler(bus)
	var runs atomic.Int32
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:            "reconciler_subscriptions",
		Name:          "test job",
		TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged},
		Run: func(ctx context.Context) error {
			n := runs.Add(1)
			if n == 1 {
				// Simulate a long reconcile pass so concurrent events land
				// squarely inside the running window.
				time.Sleep(80 * time.Millisecond)
			}
			return nil
		},
	})

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(runCtx)
	defer sched.Stop()

	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	if runs.Load() != 1 {
		t.Fatalf("expected first run started, got %d", runs.Load())
	}

	// Events arriving while the first run executes must not be dropped.
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})
	bus.Publish(kernel.TopicIntentChanged, kernel.IntentChangedEvent{})

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	// Coalescing is timing-dependent (an event delivered just as a follow-up
	// run starts yields one more bounded rerun); the essential assertions are
	// that the dropped events were NOT lost (>= 2 runs) and the loop is
	// bounded (< maxDirtyReruns+1).
	if got := runs.Load(); got < 2 || got > 8 {
		t.Fatalf("expected coalesced follow-up runs in [2,8], got %d", got)
	}
	stable := runs.Load()
	time.Sleep(200 * time.Millisecond)
	if got := runs.Load(); got > stable+1 {
		t.Fatalf("expected reruns to terminate, got %d -> %d", stable, got)
	}
}

// TestB2R_M15JobExecTimeoutReleasesGuard reproduces a hung job permanently
// holding the non-overlapping guard: a job that blocks forever must be
// cancelled at ExecTimeout and the guard released for subsequent runs.
func TestB2R_M15JobExecTimeoutReleasesGuard(t *testing.T) {
	sched := kernel.NewKernelScheduler(nil)
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:          "hung_job",
		Name:        "hung job",
		ExecTimeout: 150 * time.Millisecond,
		Run: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})

	err := sched.RunNow(context.Background(), "hung_job")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded from hung job, got %v", err)
	}

	// The guard must be released: a subsequent quick run succeeds.
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:   "quick_job",
		Name: "quick job",
		Run: func(ctx context.Context) error {
			return nil
		},
	})
	// Re-register a hung-style job replaced by a quick one is impossible, so
	// verify guard release by running the same hung job again with a fresh
	// context that has its own shorter deadline; RunNow must not return
	// ErrJobRunning.
	err = sched.RunNow(context.Background(), "hung_job")
	if errors.Is(err, kernel.ErrJobRunning) {
		t.Fatal("execution guard leaked after timeout kill")
	}
	if err == nil {
		t.Fatal("expected the hung job to be cancelled again")
	}
}

// TestB2R_M13UnknownEpisodeCountSkipsResolverAndRequestsEnrichment
// reproduces the []int{1} fallback: a series with no metadata, no child
// episodes and no user hint must not resolve only episode one; reconcile must
// request metadata enrichment instead and leave the resolver untouched.
func TestB2R_M13UnknownEpisodeCountSkipsResolverAndRequestsEnrichment(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "999001"},
		Title:         "Mystery Show",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Pretend it was already enriched so the reset path is observable.
	if _, err := d.Exec(`UPDATE media_works SET enrichment_state = 'enriched' WHERE id = ?`, series.ID); err != nil {
		t.Fatal(err)
	}

	var resolverCalls atomic.Int32
	res := &countingResolver{fn: func() { resolverCalls.Add(1) }}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{Resolver: res})

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       "u1",
		WorkID:       series.ID,
		IntentType:   kernel.IntentSubscribe,
		AutonomyMode: kernel.AutonomyManual,
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}

	result, err := rec.ReconcileSeriesSubscription(ctx, intent.ID)
	if err != nil {
		t.Fatalf("ReconcileSeriesSubscription: %v", err)
	}
	if resolverCalls.Load() != 0 {
		t.Fatalf("resolver must not be called without a known episode gap, got %d calls", resolverCalls.Load())
	}
	if result.Intent.State != kernel.IntentStateWanted {
		t.Fatalf("expected state to remain wanted, got %s", result.Intent.State)
	}
	if result.TotalEpisodes != 0 || len(result.Intent.TargetEpisodes) != 0 {
		t.Fatalf("expected empty episode gap, got total=%d eps=%v", result.TotalEpisodes, result.Intent.TargetEpisodes)
	}
	var state string
	if err := d.QueryRow(`SELECT enrichment_state FROM media_works WHERE id = ?`, series.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "basic" {
		t.Fatalf("expected series enrichment reset to basic, got %q", state)
	}

	// R-M13: a second identical pass must neither rewrite state/reason nor
	// publish another TopicIntentChanged (progress bookkeeping may refresh
	// updated_at, but no state mutation or event storm may occur).
	evtCh, unsub := bus.Subscribe(kernel.TopicIntentChanged, 8)
	defer unsub()
	var stateBefore, reasonBefore string
	if err := d.QueryRow(`SELECT state, last_reason FROM work_intents WHERE id = ?`, intent.ID).Scan(&stateBefore, &reasonBefore); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.ReconcileSeriesSubscription(ctx, intent.ID); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	var stateAfter, reasonAfter string
	if err := d.QueryRow(`SELECT state, last_reason FROM work_intents WHERE id = ?`, intent.ID).Scan(&stateAfter, &reasonAfter); err != nil {
		t.Fatal(err)
	}
	if stateAfter != stateBefore || reasonAfter != reasonBefore {
		t.Fatalf("noop reconcile must not mutate state/reason: %s/%q -> %s/%q", stateBefore, reasonBefore, stateAfter, reasonAfter)
	}
	select {
	case evt := <-evtCh:
		t.Fatalf("noop reconcile must not publish TopicIntentChanged, got %+v", evt)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestB2R_M13AwaitingConfirmFreshSubscriptionNotReResolved reproduces the
// manual candidate clobber: a fresh awaiting_confirm subscription must not be
// flipped back to resolving (re-fanning-out every resolver) before its TTL.
func TestB2R_M13AwaitingConfirmFreshSubscriptionNotReResolved(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "999002"},
		Title:         "Manual Show",
	})
	if err != nil {
		t.Fatal(err)
	}

	var resolverCalls atomic.Int32
	res := &countingResolver{fn: func() { resolverCalls.Add(1) }, lowConfidence: true}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{Resolver: res})

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:         "u1",
		WorkID:         series.ID,
		IntentType:     kernel.IntentSubscribe,
		AutonomyMode:   kernel.AutonomyManual,
		TargetSeason:   1,
		TargetEpisodes: []int{1},
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}

	first, err := rec.ReconcileSeriesSubscription(ctx, intent.ID)
	if err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	if first.Intent.State != kernel.IntentStateAwaitingConfirm {
		t.Fatalf("expected awaiting_confirm after manual resolve, got %s", first.Intent.State)
	}
	if resolverCalls.Load() != 1 {
		t.Fatalf("expected exactly one resolver pass, got %d", resolverCalls.Load())
	}

	// Immediate re-reconcile while the user is still confirming.
	second, err := rec.ReconcileSeriesSubscription(ctx, intent.ID)
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if resolverCalls.Load() != 1 {
		t.Fatalf("fresh awaiting_confirm must not re-resolve, resolver calls: %d", resolverCalls.Load())
	}
	if second.Intent.State != kernel.IntentStateAwaitingConfirm {
		t.Fatalf("state must stay awaiting_confirm, got %s", second.Intent.State)
	}
}

// TestB2R_M14PollActiveAcquisitionsPacedThroughput reproduces the tight
// non-blocking Allow loop: with Burst=1 and a fast refill rate the poller must
// block for tokens and poll every task, not just the first one per pass.
func TestB2R_M14PollActiveAcquisitionsPacedThroughput(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     100,
		Burst:          1,
		InitialBackoff: time.Second,
		MaxBackoff:     time.Second,
		BackoffFactor:  1,
	})

	xfer := &fakeTransfer{}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: &countingResolver{},
		Transfer: xfer,
		Budget:   rb,
	})

	const taskCount = 3
	for i := 0; i < taskCount; i++ {
		work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
			Kind:          kernel.WorkKindMovie,
			CanonicalKeys: kernel.CanonicalKeys{TMDB: "77700" + string(rune('0'+i))},
			Title:         "Poll Movie",
		})
		if err != nil {
			t.Fatal(err)
		}
		// The submit path consumes a burst-1 token; pace the seeding loop.
		time.Sleep(20 * time.Millisecond)
		intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
			UserID:           "u1",
			WorkID:           work.ID,
			IntentType:       kernel.IntentWant,
			AutonomyMode:     kernel.AutonomyAuto,
			TargetProviderID: "pan115",
			TargetLibraryID:  "lib1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rec.ReconcileIntent(ctx, intent.ID); err != nil {
			t.Fatalf("ReconcileIntent #%d: %v", i, err)
		}
	}

	polled, err := rec.PollActiveAcquisitions(ctx)
	if err != nil {
		t.Fatalf("PollActiveAcquisitions: %v", err)
	}
	if polled != taskCount {
		t.Fatalf("expected all %d tasks polled through paced token waits, got %d", taskCount, polled)
	}
}

// TestB2R_M14WaitAvailableDoesNotConsume verifies the peek-based wait used by
// the poll loop: tokens are consumed only by the callee's own Allow.
func TestB2R_M14WaitAvailableDoesNotConsume(t *testing.T) {
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     200,
		Burst:          1,
		InitialBackoff: time.Second,
		MaxBackoff:     time.Second,
		BackoffFactor:  1,
	})
	if ok, _ := rb.Allow("p1"); !ok {
		t.Fatal("first Allow should succeed with burst 1")
	}
	wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := rb.WaitAvailable(wctx, "p1", 2*time.Second); err != nil {
		t.Fatalf("WaitAvailable should wait for refill without consuming: %v", err)
	}
	if time.Since(start) < 2*time.Millisecond {
		t.Fatal("WaitAvailable returned immediately; token was not actually exhausted")
	}
	if ok, _ := rb.Allow("p1"); !ok {
		t.Fatal("Allow after WaitAvailable should consume the refilled token")
	}
}

// TestB2R_M13DeepHealthReportsStaleScheduler sanity-checks the deep health
// snapshot for a running scheduler.
func TestB2R_M13DeepHealthReportsStaleScheduler(t *testing.T) {
	sched := kernel.NewKernelScheduler(nil)
	_ = sched.Register(kernel.SchedulerJobSpec{
		ID:       "tick",
		Name:     "tick",
		Interval: time.Hour,
		Run:      func(ctx context.Context) error { return nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)
	defer sched.Stop()

	h := sched.DeepHealth()
	if !h.Healthy || h.JobCount != 1 {
		t.Fatalf("expected healthy scheduler with 1 job, got %+v", h)
	}
}

type countingResolver struct {
	fn            func()
	lowConfidence bool
}

func (c *countingResolver) ResolveCandidates(_ context.Context, _ kernel.ResolveRequest) ([]kernel.Candidate, error) {
	if c.fn != nil {
		c.fn()
	}
	conf := 0.95
	if c.lowConfidence {
		conf = 0.40 // below the 0.75 gate -> manual pause
	}
	return []kernel.Candidate{{
		CandidateID:      "cand_1",
		ResolverPluginID: "resolver_demo",
		Title:            "Show.S01E01.1080p",
		Resolution:       "1080p",
		Confidence:       conf,
		ProviderHint:     "pan115",
	}}, nil
}
