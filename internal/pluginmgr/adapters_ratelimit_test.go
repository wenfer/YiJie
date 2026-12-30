package pluginmgr

import (
	"errors"
	"testing"
	"time"

	"yijie/internal/kernel"
)

func TestMergeResolverResultsPreservesRateLimitKey(t *testing.T) {
	resolvers := []PluginRecord{{ID: "resolver_a"}, {ID: "resolver_b"}}
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	denied := sanitizeRPCError(errors.New("HTTP 429"))
	plain := errors.New("resource 14291 unavailable")
	_, err := mergeResolverResults(resolvers, nil, []error{denied, plain}, budget)
	var limited *kernel.ProviderRateLimitError
	if !errors.As(err, &limited) || limited.ProviderID != "resolver_a" ||
		!errors.Is(err, kernel.ErrRateLimited) || !errors.Is(err, denied) {
		t.Fatalf("expected keyed resolver_a denial, got %v", err)
	}
	if st := budget.Status("resolver_a"); st.ConsecutiveFailures != 0 {
		t.Fatalf("returned denial would be counted twice by reconciler: %+v", st)
	}

	results := [][]kernel.Candidate{nil, {{CandidateID: "usable"}}}
	got, err := mergeResolverResults(resolvers, results, []error{sanitizeRPCError(errors.New("429 too many requests")), nil}, budget)
	if err != nil || len(got) != 1 || got[0].CandidateID != "usable" {
		t.Fatalf("partial success lost: %+v, %v", got, err)
	}
	if st := budget.Status("resolver_a"); !st.InBackoff || st.ConsecutiveFailures != 1 {
		t.Fatalf("hidden denial was not recorded: %+v", st)
	}

	mgr := &Manager{}
	mgr.SetRateBudget(budget)
	local := mgr.allowRateBudget("resolver_a")
	_, err = mergeResolverResults(resolvers, nil, []error{local, nil}, budget)
	if !errors.Is(err, kernel.ErrRateLimited) || errors.As(err, &limited) {
		t.Fatalf("expected local denial without upstream attribution, got %v", err)
	}
	if st := budget.Status("resolver_a"); st.ConsecutiveFailures != 1 {
		t.Fatalf("local denial escalated backoff: %+v", st)
	}
	if st := budget.Status("resolver_b"); st.ConsecutiveFailures != 0 {
		t.Fatalf("unrelated resolver put in backoff: %+v", st)
	}
}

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
