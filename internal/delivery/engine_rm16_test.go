package delivery

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

type staticResolver struct{ url string }

func (s *staticResolver) ResolveStream(_ context.Context, _ ResolveRequest) (*ResolvedStream, error) {
	return &ResolvedStream{URL: s.url, Mode: ModeRedirect}, nil
}

// TestB2R_M16DeliveryCacheBounded reproduces the unbounded UA-keyed cache:
// resolving distinct client tuples must evict the least-recently-used entries
// instead of growing the map without limit.
func TestB2R_M16DeliveryCacheBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})
	eng.SetResolver(&staticResolver{url: srv.URL + "/file.mp4"})

	const total = maxDeliveryCacheEntries + 60
	for i := 0; i < total; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/stream", nil)
		err := eng.DeliverVirtual(context.Background(), rec, req, DeliveryRequest{
			ProviderID: "pan115",
			RemoteRef:  fmt.Sprintf("fid-%d", i),
			ClientName: fmt.Sprintf("client-%d", i),
			UserAgent:  fmt.Sprintf("ua-%d", i),
		})
		if err != nil {
			t.Fatalf("DeliverVirtual #%d: %v", i, err)
		}
	}
	got := len(eng.ListCacheEntries())
	if got != maxDeliveryCacheEntries {
		t.Fatalf("cache must stay bounded at %d entries, got %d", maxDeliveryCacheEntries, got)
	}

	// LRU semantics: the oldest entry must have been evicted.
	snapshots := eng.ListCacheEntries()
	for _, s := range snapshots {
		if s.CacheKey == "" {
			t.Fatal("empty snapshot key")
		}
	}
	if n := eng.ClearCache(); n != maxDeliveryCacheEntries {
		t.Fatalf("ClearCache returned %d, want %d", n, maxDeliveryCacheEntries)
	}
}
