package strm

import (
	"testing"

	"yijie/internal/config"
)

// TestRG11FallbackWorkGraphIsCachedSharedInstance: R-G11 — when the shared
// WorkGraph is not injected, getWorkGraph() must return a single cached
// fallback instance (wired to the service EventBus), not construct a fresh
// nil-bus WorkGraph on every call, which silently drops sync events and
// rebuilds state per invocation.
func TestRG11FallbackWorkGraphIsCachedSharedInstance(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, nil)
	wg1 := svc.getWorkGraph()
	wg2 := svc.getWorkGraph()
	if wg1 == nil {
		t.Fatal("fallback WorkGraph must not be nil")
	}
	if wg1 != wg2 {
		t.Fatal("fallback WorkGraph must be a cached shared instance, not a new object per call")
	}
}

// TestRG11FallbackEngineWiresOutboundProxy: R-G11 — the self-built fallback
// Delivery Engine inside strm.NewService must wire the outbound proxy
// (ScrapeProxyURL) into GuardOpts like the shared engine does, otherwise
// fallback playback bypasses the unified egress proxy.
func TestRG11FallbackEngineWiresOutboundProxy(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := config.NewManager(tmp+"/cfg", tmp+"/data")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ScrapeProxyURL = "http://192.0.2.1:3128"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(nil, cfg, nil, nil, nil)
	eng := svc.deliveryEngine()
	if eng == nil {
		t.Fatal("fallback delivery engine must exist")
	}
	if got := eng.GuardProxyURL(); got != "http://192.0.2.1:3128" {
		t.Fatalf("fallback engine guard proxy = %q, want http://192.0.2.1:3128", got)
	}
}
