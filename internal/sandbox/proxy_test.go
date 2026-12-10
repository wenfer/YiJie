package sandbox

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestOutboundProxySSRFAndCrossHostHeaderStrip(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "yj-sbx-p-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	proxySock := filepath.Join(sockDir, "out.sock")

	var gotCookie, gotAuth atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie.Store(r.Header.Get("Cookie"))
		gotAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))
	defer targetSrv.Close()

	// Redirect server pointing to metadata endpoint (must be blocked) and cross-host targetSrv (must strip Cookie & Authorization).
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/meta" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		http.Redirect(w, r, targetSrv.URL+"/final", http.StatusFound)
	}))
	defer redirSrv.Close()

	uRedir, _ := url.Parse(redirSrv.URL)
	uTarget, _ := url.Parse(targetSrv.URL)

	var blocked atomic.Int32
	proxy, err := StartOutboundProxy(
		proxySock,
		[]string{uRedir.Hostname(), uTarget.Hostname()},
		[]string{uRedir.Hostname(), uTarget.Hostname()},
		func(target, reason string) {
			blocked.Add(1)
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	proxyURL, _ := url.Parse("http://yijie-proxy")
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", proxySock)
			},
		},
	}

	// Undeclared domain, private IPs, and IPv4/IPv6 cloud metadata endpoints must be blocked.
	for _, bad := range []string{
		"http://evil.invalid/steal",
		"http://169.254.169.254/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://10.0.0.1/admin",
		"http://100.64.0.1/cgnat",
	} {
		resp, gErr := client.Get(bad)
		if gErr == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected 403 for %s, got %d (%s)", bad, resp.StatusCode, string(body))
			}
		}
	}

	// Redirect to cloud metadata must be blocked.
	if resp, rErr := client.Get(redirSrv.URL + "/meta"); rErr == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("expected redirect to metadata IP blocked")
		}
	}
	if blocked.Load() < 5 {
		t.Fatalf("expected >= 5 blocked callbacks, got %d", blocked.Load())
	}

	// Cross-host redirect (different port => different Host) must strip Cookie and Authorization.
	req, _ := http.NewRequest(http.MethodGet, redirSrv.URL+"/cross", nil)
	req.Header.Set("Cookie", "sid=supersecret")
	req.Header.Set("Authorization", "Bearer topsecret")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("cross-host allowed redirect failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "OK" {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, string(body))
	}
	if c, _ := gotCookie.Load().(string); c != "" {
		t.Fatalf("expected Cookie stripped on cross-host redirect, got %q", c)
	}
	if a, _ := gotAuth.Load().(string); a != "" {
		t.Fatalf("expected Authorization stripped on cross-host redirect, got %q", a)
	}
}

func TestOutboundProxyDynamicAllowedLANHosts(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "yj-sbx-dyn-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	proxySock := filepath.Join(sockDir, "dyn.sock")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("LAN_OK"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	var allowLAN atomic.Bool
	proxy, err := StartOutboundProxyDynamic(
		proxySock,
		[]string{"*"},
		func() []string {
			if allowLAN.Load() {
				return []string{u.Hostname()}
			}
			return nil
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	proxyURL, _ := url.Parse("http://yijie-proxy")
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", proxySock)
			},
		},
	}

	// Initially loopback is blocked when dynamic list is empty.
	if resp, gErr := client.Get(srv.URL); gErr == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 before adding host to dynamic LAN allowlist, got %d", resp.StatusCode)
		}
	}

	// Enabling dynamic LAN allowlist immediately allows access without proxy restart.
	allowLAN.Store(true)
	resp, gErr := client.Get(srv.URL)
	if gErr != nil {
		t.Fatalf("expected request allowed after dynamic update, got %v", gErr)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "LAN_OK" {
		t.Fatalf("unexpected response after dynamic allow: status=%d body=%q", resp.StatusCode, string(body))
	}

	// Cloud metadata IP must remain blocked even with wildcard domain and dynamic LAN allowed.
	if metaResp, mErr := client.Get("http://169.254.169.254/latest/meta-data/"); mErr == nil {
		_ = metaResp.Body.Close()
		if metaResp.StatusCode == http.StatusOK {
			t.Fatalf("expected metadata endpoint always blocked")
		}
	}
}
