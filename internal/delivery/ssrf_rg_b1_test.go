package delivery

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestSSRFNonStandardIPv4PseudoHosts(t *testing.T) {
	g := NewGuard(GuardOptions{
		// Even with an explicit allowlist, non-standard IPv4 forms must never slip past.
		AllowedLANHosts: func() []string { return []string{"127.0.0.1", "127.1", "0177.0.0.1", "0x7f000001"} },
	})

	cases := []struct {
		name      string
		rawURL    string
		wantBlock bool
	}{
		// Non-standard IPv4 forms that net.ParseIP rejects but inet_aton / proxies may parse.
		{"short_2part_loopback", "http://127.1/admin", true},
		{"short_3part_loopback", "http://127.0.1/admin", true},
		{"octal_loopback", "http://0177.0.0.1/admin", true},
		{"octal_padded_loopback", "http://0177.0000.0000.0001/admin", true},
		{"octal_single_int", "http://017700000001/admin", true},
		{"hex_single_int", "http://0x7f000001/admin", true},
		{"hex_dotted", "http://0x7f.0.0.1/admin", true},
		{"hex_uppercase", "http://0X7F.0X0.0X0.0X1/admin", true},
		{"hex_2part", "http://0x7f.1/admin", true},
		{"decimal_32bit_loopback", "http://2130706433/admin", true},
		{"decimal_32bit_metadata", "http://2852039166/latest/meta-data/", true},
		{"hex_metadata", "http://0xa9fea9fe/latest/meta-data/", true},
		{"octal_metadata", "http://0251.0376.0251.0376/latest/meta-data/", true},
		{"short_3part_metadata", "http://169.254.43518/latest/meta-data/", true},
		{"zero_int", "http://0/admin", true},
		{"trailing_dot_nonstd", "http://0177.0.0.1./admin", true},
		{"trailing_dot_short", "http://127.1./admin", true},

		// Normal domains & standard public IPs must NOT be false-positived.
		{"normal_domain", "https://example.com/video.mp4", false},
		{"numeric_subdomain", "https://123.example.com/video.mp4", false},
		{"hex_like_label_with_tld", "https://0xdeadbeef.com/video.mp4", false},
		{"all_digit_sld_with_tld", "https://12345.com/video.mp4", false},
		{"ip_prefix_domain", "https://127.0.0.1.nip.io/video.mp4", false},
		{"standard_public_ipv4", "https://8.8.8.8/dns-query", false},
		{"standard_public_ipv6", "https://[2001:db8::1]/video.mp4", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := g.ValidateHTTPURL(tc.rawURL)
			if tc.wantBlock && err == nil {
				t.Fatalf("expected %q to be blocked, but ValidateHTTPURL allowed it", tc.rawURL)
			}
			if !tc.wantBlock && err != nil {
				t.Fatalf("expected normal URL %q to be allowed, got error: %v", tc.rawURL, err)
			}
		})
	}
}

func TestSSRFProxyModesSocks5hAndHTTPFailClosed(t *testing.T) {
	var proxyHits atomic.Int32
	httpProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied"))
	}))
	defer httpProxySrv.Close()

	cases := []struct {
		name          string
		proxyURL      string
		trustProxyDNS bool
		resolver      LookupIPAddrFunc
		targetURL     string
		wantErrSubstr string
		wantProxyHits int32
	}{
		{
			name:     "socks5h_blocks_domain_resolving_to_loopback",
			proxyURL: "socks5h://8.8.8.8:1080",
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			},
			targetURL:     "http://evil.example.com/secret",
			wantErrSubstr: "SSRF",
		},
		{
			name:     "socks5h_blocks_domain_resolving_to_private_rfc1918",
			proxyURL: "socks5h://8.8.8.8:1080",
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("192.168.1.10")}}, nil
			},
			targetURL:     "http://lan.example.com/secret",
			wantErrSubstr: "SSRF",
		},
		{
			name:     "socks5h_blocks_domain_resolving_to_metadata",
			proxyURL: "socks5h://8.8.8.8:1080",
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
			},
			targetURL:     "http://meta.example.com/latest/meta-data/",
			wantErrSubstr: "SSRF",
		},
		{
			name:     "socks5h_fail_closed_on_dns_error",
			proxyURL: "socks5h://8.8.8.8:1080",
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return nil, errors.New("nxdomain")
			},
			targetURL:     "http://unresolvable.example.com/secret",
			wantErrSubstr: "DNS lookup failed",
		},
		{
			name:     "socks5h_blocks_nonstandard_ipv4_target",
			proxyURL: "socks5h://8.8.8.8:1080",
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			},
			targetURL:     "http://0177.0.0.1/secret",
			wantErrSubstr: "non-standard IPv4",
		},
		{
			name:     "http_proxy_fail_closed_on_dns_error_by_default",
			proxyURL: httpProxySrv.URL,
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return nil, errors.New("dns unavailable")
			},
			targetURL:     "http://proxy-only.example.com/probe",
			wantErrSubstr: "DNS lookup failed",
			wantProxyHits: 0,
		},
		{
			name:          "http_proxy_allows_dns_error_when_trust_proxy_dns_enabled",
			proxyURL:      httpProxySrv.URL,
			trustProxyDNS: true,
			resolver: func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host == "127.0.0.1" {
					return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
				}
				return nil, errors.New("dns unavailable")
			},
			targetURL:     "http://proxy-only.example.com/probe",
			wantErrSubstr: "",
			wantProxyHits: 1,
		},
		{
			name:          "http_proxy_still_blocks_nonstandard_ipv4_even_with_trust_proxy_dns",
			proxyURL:      httpProxySrv.URL,
			trustProxyDNS: true,
			resolver: func(context.Context, string) ([]net.IPAddr, error) {
				return nil, errors.New("dns unavailable")
			},
			targetURL:     "http://127.1/admin",
			wantErrSubstr: "non-standard IPv4",
			wantProxyHits: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proxyHits.Store(0)
			g := NewGuard(GuardOptions{
				ProxyURL:      func() string { return tc.proxyURL },
				TrustProxyDNS: tc.trustProxyDNS,
				Resolver:      tc.resolver,
			})
			cli := g.HTTPClient(2 * time.Second)
			resp, err := cli.Get(tc.targetURL)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErrSubstr)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrSubstr, err)
				}
			} else if err != nil {
				t.Fatalf("expected request to succeed, got %v", err)
			}
			if tc.proxyURL == httpProxySrv.URL && proxyHits.Load() != tc.wantProxyHits {
				t.Fatalf("proxy hits mismatch: got %d want %d", proxyHits.Load(), tc.wantProxyHits)
			}
		})
	}
}

func TestRedirectOriginIPv6AndStripReferer(t *testing.T) {
	// 1. SameHTTPOrigin must normalize portless IPv6 and canonical IPv6 literals.
	originCases := []struct {
		name string
		a, b string
		want bool
	}{
		{"ipv6_http_default_port", "http://[2001:db8::1]/a", "http://[2001:db8::1]:80/b", true},
		{"ipv6_https_default_port", "https://[2001:db8::1]/a", "https://[2001:db8::1]:443/b", true},
		{"ipv6_canonical_form", "https://[2001:0db8::0001]/a", "https://[2001:db8::1]:443/b", true},
		{"ipv6_different_port", "http://[2001:db8::1]/a", "http://[2001:db8::1]:8080/a", false},
		{"ipv6_scheme_downgrade", "https://[2001:db8::1]/a", "http://[2001:db8::1]/a", false},
		{"ipv4_scheme_downgrade", "https://example.com/a", "http://example.com/a", false},
		{"ipv4_default_port", "https://example.com/a", "https://EXAMPLE.COM:443/b", true},
		{"different_host", "https://a.example.com/x", "https://b.example.com/x", false},
	}
	for _, tc := range originCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameHTTPOrigin(tc.a, tc.b); got != tc.want {
				t.Fatalf("SameHTTPOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}

	// 2. StripSensitiveHeaders must remove Referer alongside Cookie/Authorization/Proxy-Authorization/X-Emby-Token.
	hdr := http.Header{}
	hdr.Set("Cookie", "sid=secret")
	hdr.Set("Authorization", "Bearer tok")
	hdr.Set("Proxy-Authorization", "Basic abc")
	hdr.Set("X-Emby-Token", "embytok")
	hdr.Set("Referer", "https://origin.example.com/private?token=leak")
	hdr.Set("User-Agent", "yijie/1.0")
	StripSensitiveHeaders(hdr)
	for _, k := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-Emby-Token", "Referer"} {
		if got := hdr.Get(k); got != "" {
			t.Fatalf("StripSensitiveHeaders failed to delete %s (got %q)", k, got)
		}
	}
	if hdr.Get("User-Agent") != "yijie/1.0" {
		t.Fatalf("StripSensitiveHeaders must preserve User-Agent")
	}

	// 3. CheckRedirect uses SameHTTPOrigin and strips Referer/Cookie/Authorization on scheme downgrade
	// (same host, https -> http) as well as cross-host redirects.
	g := NewGuard(GuardOptions{
		AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
	})
	cli := g.HTTPClient(4 * time.Second)
	origReq, _ := http.NewRequest(http.MethodGet, "https://example.com/private?token=abc", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "http://example.com/public", nil)
	nextReq.Header.Set("Cookie", "sid=1")
	nextReq.Header.Set("Authorization", "Bearer 2")
	nextReq.Header.Set("Referer", "https://example.com/private?token=abc")
	if err := cli.CheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("CheckRedirect returned unexpected error: %v", err)
	}
	for _, k := range []string{"Cookie", "Authorization", "Referer"} {
		if got := nextReq.Header.Get(k); got != "" {
			t.Fatalf("CheckRedirect leaked %s on https->http downgrade: %q", k, got)
		}
	}

	// Same-origin redirect with default port normalization preserves headers.
	sameOrig, _ := http.NewRequest(http.MethodGet, "https://[2001:db8::1]/step1", nil)
	sameNext, _ := http.NewRequest(http.MethodGet, "https://[2001:db8::1]:443/step2", nil)
	sameNext.Header.Set("Authorization", "Bearer keep")
	sameNext.Header.Set("Referer", "https://[2001:db8::1]/step1")
	if err := cli.CheckRedirect(sameNext, []*http.Request{sameOrig}); err != nil {
		t.Fatalf("CheckRedirect returned unexpected error on same-origin IPv6: %v", err)
	}
	if sameNext.Header.Get("Authorization") != "Bearer keep" || sameNext.Header.Get("Referer") == "" {
		t.Fatalf("CheckRedirect unexpectedly stripped headers on same-origin IPv6 redirect")
	}
}
