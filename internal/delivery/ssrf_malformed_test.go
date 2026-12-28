package delivery

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestSSRFMalformedIPLikeHostRejectedEverywhere(t *testing.T) {
	g := NewGuard(GuardOptions{
		AllowedLANHosts: func() []string { return []string{"::ffff:0177.0.0.1", "::ffff:169.254.169.254", "fe80::1"} },
	})
	badURLs := []string{
		"http://[::ffff:0177.0.0.1]/admin",
		"http://[::ffff:169.254.169.254%25eth0]/latest/meta-data/",
		"http://[fe80::1%25eth0]/admin",
	}
	for _, raw := range badURLs {
		if err := g.ValidateHTTPURL(raw); err == nil {
			t.Errorf("ValidateHTTPURL(%q) allowed malformed IP-like host", raw)
		}
	}

	// Proxy target validation (HTTP proxy mode) must reject malformed IPv6 literals.
	for _, host := range []string{"::ffff:0177.0.0.1", "::ffff:169.254.169.254%25eth0", "fe80::1%eth0"} {
		if err := g.validateHTTPProxyTarget(host); err == nil || !strings.Contains(err.Error(), "malformed IPv6/IP") {
			t.Errorf("validateHTTPProxyTarget(%q) = %v, want malformed IPv6/IP rejection", host, err)
		}
	}

	d := &net.Dialer{}
	for _, addr := range []string{"[::ffff:0177.0.0.1]:80", "[::ffff:169.254.169.254%25eth0]:80"} {
		if _, err := g.safeDialWithDialer(context.Background(), d, "tcp", addr); err == nil || !strings.Contains(err.Error(), "malformed IPv6/IP") {
			t.Errorf("safeDialWithDialer(%q) = %v, want malformed IPv6/IP rejection", addr, err)
		}
		if _, err := g.dialProxyWithDialer(context.Background(), d, "tcp", addr); err == nil || !strings.Contains(err.Error(), "malformed IPv6/IP") {
			t.Errorf("dialProxyWithDialer(%q) = %v, want malformed IPv6/IP rejection", addr, err)
		}
	}

	// SOCKS proxy endpoint validation path when dialing the proxy itself.
	gSocks := NewGuard(GuardOptions{ProxyURL: func() string { return "socks5h://[::ffff:0177.0.0.1]:1080" }})
	cli := gSocks.HTTPClient(2000000000)
	resp, err := cli.Get("http://93.184.216.34/probe")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected malformed SOCKS proxy endpoint to be rejected")
	}
	if !strings.Contains(err.Error(), "malformed IPv6/IP") && !strings.Contains(err.Error(), "invalid host") {
		t.Fatalf("expected malformed/invalid host rejection for SOCKS proxy endpoint, got %v", err)
	}
}
