package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/kernel"
)

type keyedRateLimitResolver struct {
	key   string
	err   error
	calls atomic.Int32
}

func (r *keyedRateLimitResolver) ResolverRateLimitKey() string { return r.key }

func (r *keyedRateLimitResolver) ResolveCandidates(_ context.Context, _ kernel.ResolveRequest) ([]kernel.Candidate, error) {
	r.calls.Add(1)
	return nil, r.err
}

// TestReconcilerResolverRateLimitUsesResolverKeyNotTargetProvider verifies that
// resolver rate-limit gating and backoff share the resolver's key and never
// poison the intent's TargetProviderID (e.g. pan115).
func TestReconcilerResolverRateLimitUsesResolverKeyNotTargetProvider(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "88001"},
		Title:         "RateLimit Key Movie",
	})
	if err != nil {
		t.Fatal(err)
	}

	budget := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     10,
		Burst:          5,
		InitialBackoff: 30 * time.Second,
		MaxBackoff:     time.Minute,
		BackoffFactor:  2,
	})
	resolver := &keyedRateLimitResolver{
		key: "resolver_bt",
		err: errors.New("upstream 429 Too Many Requests"),
	}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: resolver,
		Budget:   budget,
	})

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

	// First reconcile hits upstream 429 from resolver_bt.
	if _, err := rec.ReconcileIntent(ctx, intent.ID); !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
	if got := resolver.calls.Load(); got != 1 {
		t.Fatalf("expected 1 resolver call, got %d", got)
	}

	// Target storage provider pan115 must NOT be put into backoff.
	panStatus := budget.Status("pan115")
	if panStatus.InBackoff || panStatus.ConsecutiveFailures != 0 {
		t.Fatalf("resolver rate limit poisoned TargetProviderID pan115: %+v", panStatus)
	}
	// Resolver plugin key must be in backoff.
	resStatus := budget.Status("resolver_bt")
	if !resStatus.InBackoff || resStatus.ConsecutiveFailures != 1 {
		t.Fatalf("expected resolver_bt in backoff with 1 failure, got %+v", resStatus)
	}

	// Second reconcile must be gated BEFORE invoking upstream ResolveCandidates.
	if _, err := rec.ReconcileIntent(ctx, intent.ID); !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("expected gated ErrRateLimited on second pass, got %v", err)
	}
	if got := resolver.calls.Load(); got != 1 {
		t.Fatalf("expected second reconcile gated without calling resolver, got %d calls", got)
	}
}

// TestReconcilerResolverRateLimitExplicitErrorKeyAndLocalDenial verifies that:
//  1. A *ProviderRateLimitError attributes backoff to its explicit ProviderID
//     (never intent.TargetProviderID).
//  2. A local RateBudget denial (e.g. pluginmgr's allowRateBudget error) does
//     not double-escalate exponential backoff on either the resolver or target.
func TestReconcilerResolverRateLimitExplicitErrorKeyAndLocalDenial(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "88002"},
		Title:         "Explicit Key Movie",
	})
	if err != nil {
		t.Fatal(err)
	}

	budget := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     10,
		Burst:          5,
		InitialBackoff: 30 * time.Second,
		MaxBackoff:     time.Minute,
		BackoffFactor:  2,
	})

	// Case 1: explicit ProviderRateLimitError from resolver_x.
	resExplicit := &fakeResolver{
		err: &kernel.ProviderRateLimitError{
			ProviderID: "resolver_x",
			RetryAfter: 45 * time.Second,
			Err:        errors.New("429 Too Many Requests"),
		},
	}
	rec1 := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: resExplicit,
		Budget:   budget,
	})
	intent, err := rec1.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           work.ID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "pan115",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec1.ReconcileIntent(ctx, intent.ID); !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
	if st := budget.Status("pan115"); st.InBackoff || st.ConsecutiveFailures != 0 {
		t.Fatalf("pan115 must not be affected by resolver_x 429: %+v", st)
	}
	if st := budget.Status("resolver_x"); !st.InBackoff || st.ConsecutiveFailures != 1 {
		t.Fatalf("expected resolver_x in backoff, got %+v", st)
	}

	// Case 2: local allowRateBudget denial must NOT escalate backoff on any key.
	budget2 := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     10,
		Burst:          5,
		InitialBackoff: 30 * time.Second,
		MaxBackoff:     time.Minute,
		BackoffFactor:  2,
	})
	resLocalDenial := &fakeResolver{
		err: fmt.Errorf("%w: plugin resolver_local rate limited, retry after 500ms", kernel.ErrRateLimited),
	}
	rec2 := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: resLocalDenial,
		Budget:   budget2,
	})
	if _, err := rec2.ReconcileIntent(ctx, intent.ID); !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited on local denial, got %v", err)
	}
	for _, key := range []string{"pan115", "resolver_local", "resolver"} {
		if st := budget2.Status(key); st.InBackoff || st.ConsecutiveFailures != 0 {
			t.Fatalf("local budget denial must not record backoff on %q: %+v", key, st)
		}
	}
}
