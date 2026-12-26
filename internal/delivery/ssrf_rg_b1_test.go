package delivery

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// R-G01: HTTP proxy mode must not bypass SSRF checks on target hostnames (.lan / single-label)
// and proxy endpoint IP validation must block CGNAT 100.64.0.0/10.
func TestB1RG01SSRFProxyAndCGNAT(t *testing.T) {
	g := NewGuard(GuardOptions{})

	// 1. .lan suffix and single-label hostnames must be blocked as internal hostnames.
	for _, raw := range []string{
		"http://router.lan/",
		"http://nas.lan:8080/admin",
		"http://nas/",
		"http://printer/",
	} {
		if err := g.ValidateHTTPURL(raw); err == nil {
			t.Errorf("B1 R-G01 regression: expected %q to be blocked by SSRF guard", raw)
		}
	}

	// 2. Proxy dial IP check must block CGNAT (100.64.0.0/10).
	for _, ip := range []string{"100.64.0.1", "100.127.255.254"} {
		if !isProxyIPBlocked(net.ParseIP(ip)) {
			t.Errorf("B1 R-G01 regression: isProxyIPBlocked(%s) returned false", ip)
		}
	}

	// 3. HTTP proxy mode must locally resolve & verify target hostnames before forwarding,
	// so a domain resolving to a private IP cannot be used as an SSRF relay via the proxy.
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("pwned-internal"))
	}))
	defer proxySrv.Close()

	gProxy := NewGuard(GuardOptions{
		ProxyURL: func() string { return proxySrv.URL },
		Resolver: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host == "hidden.example.com" {
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			}
			return net.DefaultResolver.LookupIPAddr(ctx, host)
		},
	})
	cli := gProxy.HTTPClient(4 * time.Second)
	resp, err := cli.Get("http://hidden.example.com/probe")
	if err == nil {
		_ = resp.Body.Close()
	}
	if err == nil || proxyHits.Load() != 0 {
		t.Fatalf("B1 R-G01 regression: HTTP proxy forwarded private-resolving target (err=%v, proxyHits=%d)", err, proxyHits.Load())
	}

	// 4. Explicit admin allowlist still permits .lan / single-label hosts (no false-positive regression).
	gAllow := NewGuard(GuardOptions{
		AllowedLANHosts: func() []string { return []string{"nas.lan", "printer", "192.168.1.0/24"} },
	})
	for _, raw := range []string{"http://nas.lan:8080/", "http://printer/", "http://192.168.1.42/"} {
		if err := gAllow.ValidateHTTPURL(raw); err != nil {
			t.Fatalf("expected explicitly allowlisted %q to pass, got %v", raw, err)
		}
	}
}
