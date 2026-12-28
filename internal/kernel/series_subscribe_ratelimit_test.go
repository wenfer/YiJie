package kernel_test

import (
	"errors"
	"slices"
	"testing"

	"yijie/internal/kernel"
)

func TestSeriesResolverBudgetGatesNextEpisodeWithoutPenalizingStorage(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind: kernel.WorkKindSeries, Title: "Budget Show",
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "88003"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolver := &keyedRateLimitResolver{key: "resolver_a", err: errors.New("HTTP 429 Too Many Requests")}
	// A spare token would admit episode two if the first denial used the wrong key.
	budget := kernel.NewRateBudget(kernel.ProviderBudgetConfig{Burst: 2})
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{Resolver: resolver, Budget: budget})
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID: "u1", WorkID: series.ID, IntentType: kernel.IntentSubscribe,
		AutonomyMode: kernel.AutonomyAuto, TargetProviderID: "storage",
		TargetSeason: 1, TargetEpisodes: []int{1, 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := rec.ReconcileSeriesSubscription(ctx, intent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n := resolver.calls.Load(); n != 1 || !slices.Equal(result.AwaitingEpisodes, []int{1, 2}) {
		t.Fatalf("resolver calls=%d, awaiting=%v", n, result.AwaitingEpisodes)
	}
	if st := budget.Status(resolver.key); !st.InBackoff || st.ConsecutiveFailures != 1 {
		t.Fatalf("expected one upstream denial: %+v", st)
	}
	if st := budget.Status("storage"); st.InBackoff || st.ConsecutiveFailures != 0 {
		t.Fatalf("resolver denial affected storage: %+v", st)
	}
}
