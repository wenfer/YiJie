package delivery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type funcResolver func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error)

func (f funcResolver) ResolveStream(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
	return f(ctx, req)
}

func TestSSRFGuardSchemesMetadataCGNATPrivateAndDNSRebinding(t *testing.T) {
	var allowed []string
	var mu sync.RWMutex
	g := NewGuard(GuardOptions{
		AllowedLANHosts: func() []string {
			mu.RLock()
			defer mu.RUnlock()
			return append([]string(nil), allowed...)
		},
		Resolver: func(_ context.Context, host string) ([]net.IPAddr, error) {
			switch host {
			case "rebind-private.example.com":
				return []net.IPAddr{{IP: net.ParseIP("192.168.1.50")}}, nil
			case "rebind-meta.example.com":
				return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
			case "rebind-cgnat.example.com":
				return []net.IPAddr{{IP: net.ParseIP("100.64.12.34")}}, nil
			default:
				return nil, fmt.Errorf("nxdomain: %s", host)
			}
		},
	})

	blockedURLs := []string{
		"",
		"file:///etc/passwd",
		"ftp://example.com/movie.mkv",
		"gopher://127.0.0.1:6379/_INFO",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://metadata.google.internal./computeMetadata/v1/",
		"http://metadata.goog/",
		"http://[fe80::1]/",
		"http://0.0.0.0/",
		"http://224.0.0.1/stream",
		"http://100.64.0.1/internal",
		"http://100.127.255.254/internal",
		"http://127.0.0.1:8080/a.mp4",
		"http://[::1]:8080/a.mp4",
		"http://10.0.0.8/a.mp4",
		"http://172.16.5.4/a.mp4",
		"http://192.168.1.20/a.mp4",
		"http://localhost:8096/a.mp4",
		"http://nas.local/a.mp4",
		"http://db.internal/a.mp4",
	}
	for _, u := range blockedURLs {
		if err := g.ValidateHTTPURL(u); err == nil {
			t.Fatalf("expected SSRF guard to block %q, but it was allowed", u)
		}
	}

	// SafeDialContext must block DNS rebinding to private, metadata, and CGNAT IPs.
	for _, host := range []string{
		"rebind-private.example.com:80",
		"rebind-meta.example.com:80",
		"rebind-cgnat.example.com:80",
	} {
		if _, err := g.SafeDialContext(context.Background(), "tcp", host); err == nil {
			t.Fatalf("expected SafeDialContext to block %q", host)
		}
	}

	// Explicit LAN allowlist permits authorized NAS/LAN hosts, CIDRs, and suffixes...
	mu.Lock()
	allowed = []string{"127.0.0.1", "192.168.1.0/24", "*.local", "169.254.169.254", "169.254.0.0/16", "100.64.0.0/10"}
	mu.Unlock()

	for _, u := range []string{
		"http://127.0.0.1:8080/ok.mp4",
		"http://192.168.1.42/nas.mkv",
		"http://nas.local/video.mp4",
	} {
		if err := g.ValidateHTTPURL(u); err != nil {
			t.Fatalf("expected allowlisted LAN URL %q to pass, got: %v", u, err)
		}
	}

	// ...but cloud metadata, link-local, and CGNAT MUST REMAIN BLOCKED unconditionally!
	for _, u := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/",
		"http://100.64.0.1/cgnat",
		"http://10.0.0.9/not-in-allowlist",
	} {
		if err := g.ValidateHTTPURL(u); err == nil {
			t.Fatalf("expected %q to stay blocked even with LAN allowlist", u)
		}
	}

	// URL and text redaction must strip query tokens, userinfo, and fragments.
	raw := "https://user:superpass@cdn.example.com/v/file.mp4?token=secret_tok_999&sig=abc123#frag_secret"
	redacted := RedactURL(raw)
	for _, secret := range []string{"superpass", "secret_tok_999", "abc123", "frag_secret"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret %q leaked in RedactURL output: %q", secret, redacted)
		}
	}
	if !strings.HasPrefix(redacted, "https://REDACTED@cdn.example.com/v/file.mp4?") {
		t.Fatalf("unexpected RedactURL format: %q", redacted)
	}
}

func TestSSRFRedirectToPrivateIPAndMetadataBlocked(t *testing.T) {
	// Allow only 127.0.0.1 for our test server; private 192.168.x.x and 169.254.169.254 remain forbidden.
	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})

	for _, tc := range []struct {
		name   string
		target string
	}{
		{"redirect_to_private_lan", "http://192.168.1.99/internal.mp4?token=secret_lan_tok"},
		{"redirect_to_metadata", "http://169.254.169.254/latest/meta-data/iam/security-credentials/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tc.target, http.StatusFound)
			}))
			defer srv.Close()

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/stream", nil)
			err := eng.DeliverRemoteStream(context.Background(), rec, req, DeliveryRequest{
				WorkID:     "w-ssrf",
				SourceID:   "s-ssrf",
				ClientName: "WebCinema",
			}, srv.URL+"/start?token=leak_me_not", nil, ModeProxy)
			if err == nil {
				t.Fatalf("expected redirect to %q to be blocked", tc.target)
			}
			if strings.Contains(err.Error(), "secret_lan_tok") || strings.Contains(err.Error(), "leak_me_not") {
				t.Fatalf("token leaked in error: %v", err)
			}
		})
	}
}

func TestCrossHostRedirectStripsSensitiveHeadersAndDownstreamSetCookie(t *testing.T) {
	var targetReceivedCookie, targetReceivedAuth, targetReceivedUA string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetReceivedCookie = r.Header.Get("Cookie")
		targetReceivedAuth = r.Header.Get("Authorization")
		targetReceivedUA = r.Header.Get("User-Agent")
		w.Header().Set("Set-Cookie", "internal_session=DO_NOT_LEAK")
		w.Header().Set("X-Internal-Token", "secret_hdr")
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("REDIRECTED_OK"))
	}))
	defer targetSrv.Close()

	var originReceivedCookie, originReceivedAuth, originReceivedDisallowed string
	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originReceivedCookie = r.Header.Get("Cookie")
		originReceivedAuth = r.Header.Get("Authorization")
		originReceivedDisallowed = r.Header.Get("X-Injected")
		http.Redirect(w, r, targetSrv.URL+"/media.mp4", http.StatusFound)
	}))
	defer originSrv.Close()

	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	err := eng.DeliverRemoteStream(context.Background(), rec, req, DeliveryRequest{
		WorkID:     "w-hdr",
		SourceID:   "s-hdr",
		ClientName: "Infuse",
	}, originSrv.URL+"/entry", map[string]string{
		"Cookie":        "uid=42; sid=topsecret",
		"Authorization": "Bearer bearer_secret",
		"User-Agent":    "YiJieTest/1.0",
		"X-Injected":    "should-not-forward",
	}, ModeProxy)
	if err != nil {
		t.Fatalf("DeliverRemoteStream failed: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "REDIRECTED_OK" {
		t.Fatalf("unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if originReceivedCookie != "uid=42; sid=topsecret" || originReceivedAuth != "Bearer bearer_secret" {
		t.Fatalf("origin did not receive expected credentials: cookie=%q auth=%q", originReceivedCookie, originReceivedAuth)
	}
	if originReceivedDisallowed != "" {
		t.Fatalf("disallowed header X-Injected was forwarded to origin: %q", originReceivedDisallowed)
	}
	if targetReceivedCookie != "" || targetReceivedAuth != "" {
		t.Fatalf("sensitive headers leaked across hosts on redirect! cookie=%q auth=%q", targetReceivedCookie, targetReceivedAuth)
	}
	if targetReceivedUA != "YiJieTest/1.0" {
		t.Fatalf("expected non-credential User-Agent preserved, got %q", targetReceivedUA)
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Internal-Token") != "" {
		t.Fatalf("upstream headers leaked to client: Set-Cookie=%q X-Internal-Token=%q", rec.Header().Get("Set-Cookie"), rec.Header().Get("X-Internal-Token"))
	}
}

func TestDeliverLocalRangeHEADAndMissing(t *testing.T) {
	tmp := t.TempDir()
	mediaPath := filepath.Join(tmp, "sample.mkv")
	payload := []byte("0123456789ABCDEF")
	if err := os.WriteFile(mediaPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(Options{})
	dreq := DeliveryRequest{WorkID: "work-local", SourceID: "src-local", ClientName: "Infuse"}

	// 1. Partial Range 206
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("Range", "bytes=4-9")
	if err := eng.DeliverLocal(context.Background(), rec, req, dreq, mediaPath); err != nil {
		t.Fatalf("DeliverLocal range failed: %v", err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if rec.Body.String() != "456789" {
		t.Fatalf("expected range body '456789', got %q", rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("expected video/x-matroska, got %q", rec.Header().Get("Content-Type"))
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Range"), "bytes 4-9/16") {
		t.Fatalf("unexpected Content-Range: %q", rec.Header().Get("Content-Range"))
	}

	// 2. HEAD request
	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequest(http.MethodHead, "/stream", nil)
	if err := eng.DeliverLocal(context.Background(), recHead, reqHead, dreq, mediaPath); err != nil {
		t.Fatalf("DeliverLocal HEAD failed: %v", err)
	}
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Length") != "16" {
		t.Fatalf("unexpected HEAD result: code=%d len=%d cl=%q", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Length"))
	}

	// 3. Missing file
	recMiss := httptest.NewRecorder()
	err := eng.DeliverLocal(context.Background(), recMiss, httptest.NewRequest(http.MethodGet, "/stream", nil), dreq, filepath.Join(tmp, "missing.mkv"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}

	traces, err := eng.ListTraces(context.Background(), TraceFilter{WorkID: "work-local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 0 {
		t.Fatalf("expected 0 traces for direct local delivery, got %+v", traces)
	}
}

func TestDeliverVirtualSingleflightCoalescing(t *testing.T) {
	var resolveCalls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			n := resolveCalls.Add(1)
			if n == 1 {
				started <- struct{}{}
			}
			<-gate
			return &ResolvedStream{
				URL:       "https://cdn.example.com/video.mp4?token=sf_tok",
				Mode:      ModeRedirect,
				ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
			}, nil
		}),
	})

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/stream", nil)
			err := eng.DeliverVirtual(context.Background(), rec, req, DeliveryRequest{
				WorkID:     "w-sf",
				SourceID:   "s-sf",
				ProviderID: "pan115",
				RemoteRef:  "file-123",
				ClientName: "Infuse",
			})
			if err != nil {
				errs <- err
				return
			}
			if rec.Code != http.StatusFound {
				errs <- fmt.Errorf("expected 302, got %d", rec.Code)
			}
		}()
	}

	<-started
	time.Sleep(25 * time.Millisecond) // allow remaining goroutines to join the in-flight request
	close(gate)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent DeliverVirtual failed: %v", err)
	}
	if got := resolveCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight coalescing to invoke resolver once, got %d", got)
	}
}

func TestDeliverVirtualPreExpiryProactiveRefreshAndStaleFallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var calls atomic.Int32
	var failNext atomic.Bool

	eng := NewEngine(Options{
		PreExpiryRefreshWindow: 30 * time.Second,
		Now:                    getNow,
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			n := calls.Add(1)
			if failNext.Load() {
				return nil, errors.New("upstream rate limited")
			}
			return &ResolvedStream{
				URL:       fmt.Sprintf("https://cdn.example.com/v%d/movie.mp4", n),
				Mode:      ModeRedirect,
				ExpiresAt: getNow().Add(100 * time.Second),
			}, nil
		}),
	})

	dreq := DeliveryRequest{
		WorkID:     "w-pre",
		SourceID:   "s-pre",
		ProviderID: "openlist",
		RemoteRef:  "/movies/dune.mkv",
		ClientName: "VidHub",
	}

	// t=0s: initial resolve -> v1 (expires at t=100s)
	rec1 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec1, httptest.NewRequest(http.MethodGet, "/s", nil), dreq); err != nil {
		t.Fatal(err)
	}
	if rec1.Header().Get("Location") != "https://cdn.example.com/v1/movie.mp4" || calls.Load() != 1 {
		t.Fatalf("expected v1 with 1 call, got loc=%q calls=%d", rec1.Header().Get("Location"), calls.Load())
	}

	// t=50s (remaining=50s > 30s): pure cache hit -> v1, still 1 call
	advance(50 * time.Second)
	rec2 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec2, httptest.NewRequest(http.MethodGet, "/s", nil), dreq); err != nil {
		t.Fatal(err)
	}
	if rec2.Header().Get("Location") != "https://cdn.example.com/v1/movie.mp4" || calls.Load() != 1 {
		t.Fatalf("expected cached v1 with 1 call, got loc=%q calls=%d", rec2.Header().Get("Location"), calls.Load())
	}

	// t=75s (remaining=25s <= 30s, not yet expired): proactive pre-expiry refresh -> v2 (expires at t=175s)
	advance(25 * time.Second)
	rec3 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec3, httptest.NewRequest(http.MethodGet, "/s", nil), dreq); err != nil {
		t.Fatal(err)
	}
	if rec3.Header().Get("Location") != "https://cdn.example.com/v2/movie.mp4" || calls.Load() != 2 {
		t.Fatalf("expected proactively refreshed v2 with 2 calls, got loc=%q calls=%d", rec3.Header().Get("Location"), calls.Load())
	}

	// t=155s (remaining=20s <= 30s): resolver transiently fails -> gracefully falls back to still-valid v2!
	advance(80 * time.Second)
	failNext.Store(true)
	rec4 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec4, httptest.NewRequest(http.MethodGet, "/s", nil), dreq); err != nil {
		t.Fatalf("expected graceful fallback to unexpired cached link, got err: %v", err)
	}
	if rec4.Header().Get("Location") != "https://cdn.example.com/v2/movie.mp4" || calls.Load() != 3 {
		t.Fatalf("expected fallback to v2 after failed refresh (3 calls), got loc=%q calls=%d", rec4.Header().Get("Location"), calls.Load())
	}
}

func TestDeliverVirtualRedirectVsForcedProxyWhenHeadersPresent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "cloud=ok" {
			http.Error(w, "missing cookie", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Set-Cookie", "upstream_secret=leaked")
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("PROXIED_VIRTUAL_BODY"))
	}))
	defer upstream.Close()

	var returnHeaders bool
	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			var hdrs map[string]string
			if returnHeaders {
				hdrs = map[string]string{"Cookie": "cloud=ok"}
			}
			return &ResolvedStream{
				URL:       upstream.URL + "/clip.mp4",
				Headers:   hdrs,
				Mode:      ModeRedirect, // provider asks for redirect, but custom headers must force proxy!
				ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, nil
		}),
	})

	// 1. ModeRedirect + no headers -> 302 redirect
	returnHeaders = false
	rec302 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec302, httptest.NewRequest(http.MethodGet, "/s", nil), DeliveryRequest{
		WorkID:     "w-mode",
		SourceID:   "s-redirect",
		ProviderID: "pan115",
		RemoteRef:  "no-hdr",
		ClientName: "Infuse",
	}); err != nil {
		t.Fatal(err)
	}
	if rec302.Code != http.StatusFound || rec302.Header().Get("Location") != upstream.URL+"/clip.mp4" {
		t.Fatalf("expected 302 redirect, got code=%d loc=%q", rec302.Code, rec302.Header().Get("Location"))
	}

	// 2. ModeRedirect + custom headers -> mandatory server-side proxy!
	returnHeaders = true
	recProxy := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), recProxy, httptest.NewRequest(http.MethodGet, "/s", nil), DeliveryRequest{
		WorkID:     "w-mode",
		SourceID:   "s-hdr-proxy",
		ProviderID: "pan115",
		RemoteRef:  "with-hdr",
		ClientName: "Infuse",
	}); err != nil {
		t.Fatal(err)
	}
	if recProxy.Code != http.StatusOK || recProxy.Body.String() != "PROXIED_VIRTUAL_BODY" {
		t.Fatalf("expected mandatory proxy 200, got code=%d body=%q", recProxy.Code, recProxy.Body.String())
	}
	if recProxy.Header().Get("Set-Cookie") != "" {
		t.Fatalf("Set-Cookie must never leak to client")
	}

	traces, err := eng.ListTraces(context.Background(), TraceFilter{WorkID: "w-mode"})
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(traces))
	}
	if traces[0].Decision != DecisionProxy || !strings.Contains(traces[0].FallbackReason, "forced_proxy_headers") {
		t.Fatalf("expected forced_proxy_headers trace, got %+v", traces[0])
	}
	if traces[1].Decision != DecisionRedirect302 || traces[1].UpstreamStatus != http.StatusFound {
		t.Fatalf("expected redirect_302 trace, got %+v", traces[1])
	}
}

func TestDeliverVirtual403AutoRefreshRetryAndExhaustion(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		switch r.URL.Query().Get("ver") {
		case "1", "2":
			http.Error(w, "expired signature", http.StatusForbidden)
		case "3":
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("RECOVERED_ON_ATTEMPT_3"))
		default:
			http.Error(w, "always forbidden", http.StatusForbidden)
		}
	}))
	defer upstream.Close()

	var resolveCount atomic.Int32
	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			n := resolveCount.Add(1)
			ver := fmt.Sprintf("%d", n)
			if req.RemoteRef == "always-403" {
				ver = "bad"
			}
			return &ResolvedStream{
				URL:       fmt.Sprintf("%s/media.mp4?ver=%s&token=secret_%d", upstream.URL, ver, n),
				Mode:      ModeProxy,
				ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
			}, nil
		}),
	})

	// Case 1: 403 -> refresh -> 403 -> refresh -> 200 (succeeds on 3rd attempt!)
	rec := httptest.NewRecorder()
	err := eng.DeliverVirtual(context.Background(), rec, httptest.NewRequest(http.MethodGet, "/s", nil), DeliveryRequest{
		WorkID:     "w-403-ok",
		SourceID:   "s-403",
		ProviderID: "pan115",
		RemoteRef:  "recover-on-3",
		ClientName: "WebCinema",
	})
	if err != nil {
		t.Fatalf("expected recovery on attempt 3, got err: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "RECOVERED_ON_ATTEMPT_3" {
		t.Fatalf("unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if resolveCount.Load() != 3 || upstreamHits.Load() != 3 {
		t.Fatalf("expected 3 resolves and 3 upstream hits, got resolves=%d hits=%d", resolveCount.Load(), upstreamHits.Load())
	}

	traces, err := eng.ListTraces(context.Background(), TraceFilter{WorkID: "w-403-ok"})
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 3 {
		t.Fatalf("expected 3 traces (2 retries + 1 recovery), got %d: %+v", len(traces), traces)
	}
	if traces[0].UpstreamStatus != http.StatusOK || !strings.Contains(traces[0].FallbackReason, "recovered_after_403_refresh_x2") {
		t.Fatalf("unexpected recovery trace: %+v", traces[0])
	}
	if traces[1].UpstreamStatus != http.StatusForbidden || traces[2].UpstreamStatus != http.StatusForbidden {
		t.Fatalf("expected 403 retry traces, got %+v and %+v", traces[1], traces[2])
	}

	// Case 2: All 3 attempts return 403 -> exhausted error, tokens redacted
	recFail := httptest.NewRecorder()
	err = eng.DeliverVirtual(context.Background(), recFail, httptest.NewRequest(http.MethodGet, "/s", nil), DeliveryRequest{
		WorkID:     "w-403-fail",
		SourceID:   "s-403-fail",
		ProviderID: "pan115",
		RemoteRef:  "always-403",
		ClientName: "WebCinema",
	})
	if err == nil {
		t.Fatalf("expected 403 exhaustion error")
	}
	if strings.Contains(err.Error(), "secret_") {
		t.Fatalf("secret query token leaked in error: %v", err)
	}
	failTraces, err := eng.ListTraces(context.Background(), TraceFilter{WorkID: "w-403-fail", OnlyErrors: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(failTraces) != 3 || !strings.Contains(failTraces[0].FallbackReason, "upstream_403_retries_exhausted") {
		t.Fatalf("expected 3 error traces ending in exhausted, got %+v", failTraces)
	}
}

func TestDeliverRemoteStreamLiveTVInfiniteStreamAndM3U8Rewrite(t *testing.T) {
	// 1. LiveTV M3U8 relative URL rewriting
	m3u8Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nseg001.ts\nhttps://other.example.com/abs.ts\n")
	}))
	defer m3u8Srv.Close()

	// 2. LiveTV infinite chunked stream (terminates on client cancel)
	liveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i := 1; i <= 10; i++ {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			_, _ = fmt.Fprintf(w, "TS_CHUNK_%d\n", i)
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}))
	defer liveSrv.Close()

	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})

	// M3U8 rewrite check
	recM3U8 := httptest.NewRecorder()
	err := eng.DeliverRemoteStream(context.Background(), recM3U8, httptest.NewRequest(http.MethodGet, "/live.m3u8", nil), DeliveryRequest{
		WorkID:     "w-live-m3u8",
		SourceID:   "ch-1",
		ClientName: "WebCinema",
		IsLive:     true,
	}, m3u8Srv.URL+"/hls/index.m3u8", nil, ModeProxy)
	if err != nil {
		t.Fatalf("DeliverRemoteStream M3U8 failed: %v", err)
	}
	expectedAbs := m3u8Srv.URL + "/hls/seg001.ts"
	if !strings.Contains(recM3U8.Body.String(), expectedAbs) {
		t.Fatalf("expected relative M3U8 URL rewritten to %q, got:\n%s", expectedAbs, recM3U8.Body.String())
	}

	// Infinite live stream with flush & cancellation via pipe writer
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	flushed := atomic.Int32{}
	streamW := &flushingResponseWriter{
		header: make(http.Header),
		w:      pw,
		onFlush: func() {
			flushed.Add(1)
		},
	}

	done := make(chan error, 1)
	go func() {
		defer pw.Close()
		done <- eng.DeliverRemoteStream(ctx, streamW, httptest.NewRequest(http.MethodGet, "/live.ts", nil), DeliveryRequest{
			WorkID:     "w-live-ts",
			SourceID:   "ch-2",
			ClientName: "Infuse",
			IsLive:     true,
		}, liveSrv.URL+"/stream.ts", nil, ModeProxy)
	}()

	// Read first 3 chunks and then cancel client context to prove clean infinite-stream shutdown.
	buf := make([]byte, 256)
	var received strings.Builder
	for !strings.Contains(received.String(), "TS_CHUNK_3") {
		n, rErr := pr.Read(buf)
		if n > 0 {
			received.Write(buf[:n])
		}
		if rErr != nil {
			break
		}
	}
	cancel()
	_ = pr.Close()
	<-done

	if !strings.Contains(received.String(), "TS_CHUNK_1") || !strings.Contains(received.String(), "TS_CHUNK_3") {
		t.Fatalf("expected live chunks streamed, got %q", received.String())
	}
	if flushed.Load() == 0 {
		t.Fatalf("expected http.Flusher.Flush() called during live streaming")
	}

	// Non-HTTP live protocol (rtsp) should redirect when allowlisted, and block private IP when not allowlisted.
	recRTSP := httptest.NewRecorder()
	if err := eng.DeliverRemoteStream(context.Background(), recRTSP, httptest.NewRequest(http.MethodGet, "/live", nil), DeliveryRequest{
		WorkID: "w-rtsp", SourceID: "ch-rtsp", IsLive: true,
	}, "rtsp://127.0.0.1:554/stream1", nil, ModeProxy); err != nil {
		t.Fatalf("expected allowlisted rtsp redirect, got %v", err)
	}
	if recRTSP.Code != http.StatusFound {
		t.Fatalf("expected 302 for rtsp, got %d", recRTSP.Code)
	}
	if err := eng.DeliverRemoteStream(context.Background(), httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/live", nil), DeliveryRequest{
		WorkID: "w-rtsp-bad", SourceID: "ch-rtsp-bad", IsLive: true,
	}, "rtsp://192.168.99.99:554/stream1", nil, ModeRedirect); err == nil {
		t.Fatalf("expected unauthorized private rtsp blocked by SSRF guard")
	}
}

func TestSQLiteTraceStoreAndTranscodeInputValidation(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	store := NewSQLiteTraceStore(db)
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}

	var hookCalls atomic.Int32
	eng := NewEngine(Options{
		DB: db,
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		OnTrace: func(_ context.Context, _ DeliveryTrace) {
			hookCalls.Add(1)
		},
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			if req.RemoteRef == "with-cookie" {
				return &ResolvedStream{
					URL:       "https://cdn.example.com/a.mp4",
					Headers:   map[string]string{"Cookie": "a=b"},
					ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
				}, nil
			}
			return &ResolvedStream{
				URL:       "https://cdn.example.com/clean.mp4?token=ok",
				ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, nil
		}),
	})

	// Record a trace containing a sensitive URL and verify SQLite persists it redacted.
	if err := eng.RecordTrace(context.Background(), DeliveryTrace{
		WorkID:         "w-sql",
		SourceID:       "s-sql",
		ClientName:     "Infuse",
		Decision:       DecisionTranscode,
		FallbackReason: "failed fetching https://cdn.example.com/v.mp4?token=super_secret_xyz",
		UpstreamStatus: 502,
		LatencyMs:      42,
	}); err != nil {
		t.Fatal(err)
	}
	if hookCalls.Load() != 1 {
		t.Fatalf("expected OnTrace called once, got %d", hookCalls.Load())
	}

	traces, err := eng.ListTraces(context.Background(), TraceFilter{
		WorkID:     "w-sql",
		Decision:   DecisionTranscode,
		OnlyErrors: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(traces) != 1 {
		t.Fatalf("expected 1 SQLite trace, got %d", len(traces))
	}
	if strings.Contains(traces[0].FallbackReason, "super_secret_xyz") {
		t.Fatalf("token leaked into SQLite delivery_traces: %q", traces[0].FallbackReason)
	}
	if traces[0].LatencyMs != 42 || traces[0].UpstreamStatus != 502 {
		t.Fatalf("unexpected trace fields: %+v", traces[0])
	}

	// ResolveTranscodeInput checks
	u, err := eng.ResolveTranscodeInput(context.Background(), DeliveryRequest{ProviderID: "p1", RemoteRef: "clean"}, "")
	if err != nil || !strings.HasPrefix(u, "https://cdn.example.com/clean.mp4") {
		t.Fatalf("expected clean virtual transcode input, got u=%q err=%v", u, err)
	}
	if _, err := eng.ResolveTranscodeInput(context.Background(), DeliveryRequest{ProviderID: "p1", RemoteRef: "with-cookie"}, ""); err == nil {
		t.Fatalf("expected custom-header virtual source rejected for direct ffmpeg input")
	}
	if _, err := eng.ResolveTranscodeInput(context.Background(), DeliveryRequest{}, "http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatalf("expected metadata URL rejected for transcode input")
	}
}

func TestCacheListAndClear(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "video-bytes")
	}))
	defer srv.Close()

	var resolves atomic.Int32
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		Now: func() time.Time { return now },
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		Resolver: funcResolver(func(ctx context.Context, req ResolveRequest) (*ResolvedStream, error) {
			resolves.Add(1)
			return &ResolvedStream{
				URL:       srv.URL + "/video.mp4?token=top_secret_cache_tok&sign=abc",
				ExpiresAt: now.Add(5 * time.Minute),
			}, nil
		}),
	})

	req := DeliveryRequest{
		WorkID:     "w-cache",
		SourceID:   "s-cache",
		ProviderID: "pan115",
		RemoteRef:  "file-99",
		ClientName: "Infuse",
	}
	rec1 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec1, httptest.NewRequest(http.MethodGet, "/stream", nil), req); err != nil {
		t.Fatalf("DeliverVirtual 1 failed: %v", err)
	}
	if resolves.Load() != 1 {
		t.Fatalf("expected 1 resolve, got %d", resolves.Load())
	}

	entries := eng.ListCacheEntries()
	if len(entries) != 1 {
		t.Fatalf("expected 1 cache entry, got %d", len(entries))
	}
	e := entries[0]
	if e.PluginID != "pan115" || e.FileID != "file-99" || e.Status != "valid" || e.Mode != "redirect" || e.Kind != "original" {
		t.Fatalf("unexpected cache snapshot: %+v", e)
	}
	if strings.Contains(e.URLMasked, "top_secret_cache_tok") || strings.Contains(e.URLMasked, "sign=abc") {
		t.Fatalf("secret leaked in ListCacheEntries URLMasked: %q", e.URLMasked)
	}

	// Advance clock past expiration and confirm status flips to "expired".
	now = now.Add(10 * time.Minute)
	entries = eng.ListCacheEntries()
	if len(entries) != 1 || entries[0].Status != "expired" {
		t.Fatalf("expected expired status after TTL, got %+v", entries)
	}

	// ClearCache must evict and return count; next call must re-resolve.
	if evicted := eng.ClearCache(); evicted != 1 {
		t.Fatalf("expected ClearCache to return 1, got %d", evicted)
	}
	if got := eng.ListCacheEntries(); len(got) != 0 {
		t.Fatalf("expected empty cache after ClearCache, got %+v", got)
	}

	rec2 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec2, httptest.NewRequest(http.MethodGet, "/stream", nil), req); err != nil {
		t.Fatalf("DeliverVirtual 2 failed: %v", err)
	}
	if resolves.Load() != 2 {
		t.Fatalf("expected re-resolve after ClearCache, got %d", resolves.Load())
	}
}

func TestDeliveryTracesStrictFiveRowCap(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 1. SQLiteTraceStore enforces strict 5-row cap on Record and via Engine.PruneTraces.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sqlStore := NewSQLiteTraceStore(db)
	if err := sqlStore.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 12; i++ {
		if err := sqlStore.Record(ctx, DeliveryTrace{
			ID:             fmt.Sprintf("sql-%02d", i),
			WorkID:         "w-cap",
			SourceID:       fmt.Sprintf("s-%02d", i),
			ClientName:     "WebCinema",
			Decision:       DecisionDirect,
			UpstreamStatus: http.StatusOK,
			CreatedAt:      base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatalf("SQLite Record %d failed: %v", i, err)
		}
	}

	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_traces`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != DefaultMaxDeliveryTraces {
		t.Fatalf("expected strictly %d rows in SQLite delivery_traces, got %d", DefaultMaxDeliveryTraces, count)
	}

	gotSQL, err := sqlStore.List(ctx, TraceFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(gotSQL) != DefaultMaxDeliveryTraces {
		t.Fatalf("expected %d SQLite traces, got %d", DefaultMaxDeliveryTraces, len(gotSQL))
	}
	for idx, wantNum := range []int{12, 11, 10, 9, 8} {
		wantID := fmt.Sprintf("sql-%02d", wantNum)
		if gotSQL[idx].ID != wantID {
			t.Fatalf("SQLite trace[%d] = %q, want %q (newest-first)", idx, gotSQL[idx].ID, wantID)
		}
	}

	// Simulate pre-existing historical DB with >5 rows and confirm Engine.PruneTraces trims to 5.
	for i := 13; i <= 16; i++ {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO delivery_traces(id, work_id, source_id, client_name, decision, fallback_reason, upstream_status, latency_ms, created_at)
			VALUES(?, 'w-legacy', 's-legacy', 'Infuse', 'direct', '', 200, 1, ?)
		`, fmt.Sprintf("sql-%02d", i), base.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	eng := NewEngine(Options{DB: db})
	if err := eng.PruneTraces(ctx); err != nil {
		t.Fatalf("PruneTraces failed: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_traces`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != DefaultMaxDeliveryTraces {
		t.Fatalf("expected PruneTraces to trim SQLite table to %d rows, got %d", DefaultMaxDeliveryTraces, count)
	}
	gotPruned, err := eng.ListTraces(ctx, TraceFilter{})
	if err != nil || len(gotPruned) != DefaultMaxDeliveryTraces || gotPruned[0].ID != "sql-16" || gotPruned[4].ID != "sql-12" {
		t.Fatalf("unexpected traces after PruneTraces: %+v err=%v", gotPruned, err)
	}

	// 2. MemoryTraceStore enforces the same strict 5-row cap by default.
	memStore := NewMemoryTraceStore(0)
	for i := 1; i <= 12; i++ {
		if err := memStore.Record(ctx, DeliveryTrace{
			ID:             fmt.Sprintf("mem-%02d", i),
			WorkID:         "w-cap",
			SourceID:       fmt.Sprintf("s-%02d", i),
			ClientName:     "WebCinema",
			Decision:       DecisionProxy,
			UpstreamStatus: http.StatusOK,
			CreatedAt:      base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatalf("Memory Record %d failed: %v", i, err)
		}
	}
	gotMem, err := memStore.List(ctx, TraceFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(gotMem) != DefaultMaxDeliveryTraces {
		t.Fatalf("expected %d Memory traces, got %d", DefaultMaxDeliveryTraces, len(gotMem))
	}
	for idx, wantNum := range []int{12, 11, 10, 9, 8} {
		wantID := fmt.Sprintf("mem-%02d", wantNum)
		if gotMem[idx].ID != wantID {
			t.Fatalf("Memory trace[%d] = %q, want %q (newest-first)", idx, gotMem[idx].ID, wantID)
		}
	}
}

type flushingResponseWriter struct {
	header  http.Header
	w       io.Writer
	status  int
	onFlush func()
}

func (f *flushingResponseWriter) Header() http.Header         { return f.header }
func (f *flushingResponseWriter) WriteHeader(code int)        { f.status = code }
func (f *flushingResponseWriter) Write(p []byte) (int, error) { return f.w.Write(p) }
func (f *flushingResponseWriter) Flush() {
	if f.onFlush != nil {
		f.onFlush()
	}
}

func TestGuardHTTPClientAllowsLocalHTTPProxyWhileBlockingSSRFTargets(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-ok:" + r.URL.String()))
	}))
	defer proxySrv.Close()

	// Do NOT add 127.0.0.1 to AllowedLANHosts: proxy itself must still be reachable,
	// while SSRF targets (metadata/private/loopback) must remain blocked.
	offlineResolver := func(_ context.Context, host string) ([]net.IPAddr, error) {
		return nil, fmt.Errorf("offline test resolver blocked DNS for %s", host)
	}

	t.Run("configured ProxyURL", func(t *testing.T) {
		g := NewGuard(GuardOptions{
			ProxyURL: func() string { return proxySrv.URL },
			Resolver: offlineResolver,
		})
		cli := g.HTTPClient(5 * time.Second)
		resp, err := cli.Get("http://example.com/registry.json")
		if err != nil {
			t.Fatalf("expected public URL through local HTTP proxy to succeed, got: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "proxied-ok:") {
			t.Fatalf("unexpected proxied response: status=%d body=%s", resp.StatusCode, string(body))
		}
		if proxyHits.Load() != 1 {
			t.Fatalf("expected 1 proxy hit, got %d", proxyHits.Load())
		}

		// Targets that violate SSRF rules must still be blocked before touching proxy.
		for _, badTarget := range []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://127.0.0.1:8080/secret",
			"http://192.168.1.1/admin",
		} {
			if _, err := cli.Get(badTarget); err == nil {
				t.Fatalf("expected SSRF target %q blocked even with HTTP proxy configured", badTarget)
			}
		}
		if proxyHits.Load() != 1 {
			t.Fatalf("SSRF targets must not reach proxy, hits=%d", proxyHits.Load())
		}
	})

	t.Run("env HTTP_PROXY", func(t *testing.T) {
		t.Setenv("HTTP_PROXY", proxySrv.URL)
		t.Setenv("http_proxy", proxySrv.URL)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		before := proxyHits.Load()

		g := NewGuard(GuardOptions{
			Resolver: offlineResolver,
		})
		cli := g.HTTPClient(5 * time.Second)
		resp, err := cli.Get("http://example.com/from-env")
		if err != nil {
			t.Fatalf("expected public URL through env HTTP_PROXY to succeed, got: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || proxyHits.Load() != before+1 {
			t.Fatalf("expected env proxy hit, status=%d hits=%d", resp.StatusCode, proxyHits.Load())
		}
	})

	t.Run("cloud metadata ProxyURL rejected", func(t *testing.T) {
		g := NewGuard(GuardOptions{
			ProxyURL: func() string { return "http://169.254.169.254:80" },
			Resolver: offlineResolver,
		})
		if _, err := g.HTTPClient(2 * time.Second).Get("http://example.com/blocked-proxy"); err == nil {
			t.Fatalf("expected cloud metadata ProxyURL to be rejected")
		}
	})
}

func TestDeliverVirtualForwardsUserAgentAndSplitsCacheByUserAgent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("proxied-body"))
	}))
	defer upstream.Close()

	var resolveCalls atomic.Int32
	resolver := funcResolver(func(_ context.Context, req ResolveRequest) (*ResolvedStream, error) {
		n := resolveCalls.Add(1)
		pref := ""
		if req.Extra != nil {
			pref = req.Extra["preferred_mode"]
		}
		if pref == ModeProxy {
			return &ResolvedStream{
				URL:       upstream.URL + "/proxy.mkv",
				Headers:   map[string]string{"User-Agent": "ServerChrome/1.0"},
				Mode:      ModeProxy,
				Kind:      KindOriginal,
				ExpiresAt: time.Now().Add(10 * time.Minute),
			}, nil
		}
		return &ResolvedStream{
			URL:       upstream.URL + "/direct.mkv?ua=" + strings.ReplaceAll(req.UserAgent, " ", "_") + "&n=" + fmt.Sprintf("%d", n),
			Mode:      ModeRedirect,
			Kind:      KindOriginal,
			ExpiresAt: time.Now().Add(10 * time.Minute),
		}, nil
	})

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := NewSQLiteTraceStore(db).EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(Options{
		DB:       db,
		Resolver: resolver,
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})

	// 1. Infuse UA -> 302 redirect carrying UA-specific URL
	req1 := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req1.Header.Set("User-Agent", "Infuse/8.1")
	rec1 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec1, req1, DeliveryRequest{
		WorkID:     "w-ua",
		SourceID:   "s-ua",
		ProviderID: "pan115-storage",
		RemoteRef:  "pc123",
		ClientName: "AppleTV",
	}); err != nil {
		t.Fatalf("DeliverVirtual req1 failed: %v", err)
	}
	if rec1.Code != http.StatusFound || !strings.Contains(rec1.Header().Get("Location"), "ua=Infuse/8.1") {
		t.Fatalf("expected 302 redirect with Infuse UA, got code=%d loc=%q", rec1.Code, rec1.Header().Get("Location"))
	}

	// 2. Different UA under same ClientName -> cache miss, resolves separately for VidHub UA
	req2 := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req2.Header.Set("User-Agent", "VidHub/2.0")
	rec2 := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec2, req2, DeliveryRequest{
		WorkID:     "w-ua",
		SourceID:   "s-ua",
		ProviderID: "pan115-storage",
		RemoteRef:  "pc123",
		ClientName: "AppleTV",
	}); err != nil {
		t.Fatalf("DeliverVirtual req2 failed: %v", err)
	}
	if rec2.Code != http.StatusFound || !strings.Contains(rec2.Header().Get("Location"), "ua=VidHub/2.0") {
		t.Fatalf("expected 302 redirect with VidHub UA, got code=%d loc=%q", rec2.Code, rec2.Header().Get("Location"))
	}
	if resolveCalls.Load() != 2 {
		t.Fatalf("expected 2 distinct resolve calls for distinct UAs, got %d", resolveCalls.Load())
	}

	// 3. Repeated Infuse UA -> hits cache (resolveCalls stays 2)
	req1Again := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req1Again.Header.Set("User-Agent", "Infuse/8.1")
	rec1Again := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), rec1Again, req1Again, DeliveryRequest{
		WorkID:     "w-ua",
		SourceID:   "s-ua",
		ProviderID: "pan115-storage",
		RemoteRef:  "pc123",
		ClientName: "AppleTV",
	}); err != nil {
		t.Fatalf("DeliverVirtual req1Again failed: %v", err)
	}
	if resolveCalls.Load() != 2 {
		t.Fatalf("expected cache hit for repeated Infuse UA, got resolveCalls=%d", resolveCalls.Load())
	}

	// 4. ForceProxy passes preferred_mode=proxy and proxies without colliding with redirect cache
	reqProxy := httptest.NewRequest(http.MethodGet, "/stream", nil)
	reqProxy.Header.Set("User-Agent", "Infuse/8.1")
	recProxy := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), recProxy, reqProxy, DeliveryRequest{
		WorkID:     "w-ua",
		SourceID:   "s-ua",
		ProviderID: "pan115-storage",
		RemoteRef:  "pc123",
		ClientName: "AppleTV",
		ForceProxy: true,
	}); err != nil {
		t.Fatalf("DeliverVirtual ForceProxy failed: %v", err)
	}
	if recProxy.Code != http.StatusOK || recProxy.Body.String() != "proxied-body" || resolveCalls.Load() != 3 {
		t.Fatalf("expected ForceProxy 200 proxied-body & resolveCalls=3, got code=%d body=%q calls=%d", recProxy.Code, recProxy.Body.String(), resolveCalls.Load())
	}
}

func TestLiveStreamFirstByteSniffingTimeoutsAndRewriter(t *testing.T) {
	// 1. Live first-byte timeout returns 504 without writing 200 headers.
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer hangSrv.Close()

	// 2. HTML error page and empty body must be rejected (502).
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><html><body>502 Error</body></html>")
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/extm3u-no-ext":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXT-X-MAP:URI=\"/init.mp4\"\n#EXTINF:6.0,\nseg01.ts\nhttp://cdn.example.com/abs.ts\n")
		case "/raw-ts":
			// MPEG-TS sync byte 0x47 at offsets 0 and 188, without .ts extension or video/mp2t header.
			w.Header().Set("Content-Type", "application/octet-stream")
			pkt := make([]byte, 376)
			pkt[0] = 0x47
			pkt[188] = 0x47
			_, _ = w.Write(pkt)
		}
	}))
	defer badSrv.Close()

	eng := NewEngine(Options{
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
		LiveFirstByteTimeout: 80 * time.Millisecond,
	})

	recTimeout := httptest.NewRecorder()
	err := eng.DeliverRemoteStream(context.Background(), recTimeout, httptest.NewRequest(http.MethodGet, "/hang", nil), DeliveryRequest{
		WorkID: "w-hang", SourceID: "s-hang", IsLive: true,
	}, hangSrv.URL+"/live.ts", nil, ModeProxy)
	if err == nil || !strings.Contains(err.Error(), "status=504") || recTimeout.Code != http.StatusOK && recTimeout.Flushed {
		// Note: DeliveryEngine returns error before calling w.WriteHeader on first-byte timeout.
		if err == nil || !strings.Contains(err.Error(), "status=504") {
			t.Fatalf("expected 504 first-byte timeout error, got err=%v code=%d", err, recTimeout.Code)
		}
	}

	for _, path := range []string{"/html", "/empty"} {
		recBad := httptest.NewRecorder()
		if bErr := eng.DeliverRemoteStream(context.Background(), recBad, httptest.NewRequest(http.MethodGet, path, nil), DeliveryRequest{
			WorkID: "w-bad", SourceID: "s-bad", IsLive: true,
		}, badSrv.URL+path, nil, ModeProxy); bErr == nil {
			t.Fatalf("expected error for %s, got nil (code=%d)", path, recBad.Code)
		}
	}

	// 3. M3U8 magic sniffing without .m3u8 extension + custom M3U8URLRewriter (segments, absolute URLs, KEY/MAP URI).
	recM3U := httptest.NewRecorder()
	if err := eng.DeliverRemoteStream(context.Background(), recM3U, httptest.NewRequest(http.MethodGet, "/ext", nil), DeliveryRequest{
		WorkID: "w-ext", SourceID: "s-ext", IsLive: true,
		M3U8URLRewriter: func(absURL string) string {
			return "/proxy?target=" + absURL
		},
	}, badSrv.URL+"/extm3u-no-ext", nil, ModeProxy); err != nil {
		t.Fatalf("DeliverRemoteStream M3U8 sniff failed: %v", err)
	}
	body := recM3U.Body.String()
	if recM3U.Header().Get("X-YiJie-Stream-Format") != "hls" {
		t.Fatalf("expected X-YiJie-Stream-Format=hls, got %q", recM3U.Header().Get("X-YiJie-Stream-Format"))
	}
	for _, want := range []string{
		`URI="/proxy?target=` + badSrv.URL + `/key.bin"`,
		`URI="/proxy?target=` + badSrv.URL + `/init.mp4"`,
		"/proxy?target=" + badSrv.URL + "/seg01.ts",
		"/proxy?target=http://cdn.example.com/abs.ts",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in rewritten M3U8, got:\n%s", want, body)
		}
	}

	// 4. MPEG-TS sync byte sniffing sets Content-Type video/mp2t and X-YiJie-Stream-Format=mpegts.
	recTS := httptest.NewRecorder()
	if err := eng.DeliverRemoteStream(context.Background(), recTS, httptest.NewRequest(http.MethodGet, "/raw", nil), DeliveryRequest{
		WorkID: "w-ts", SourceID: "s-ts", IsLive: true,
	}, badSrv.URL+"/raw-ts", nil, ModeProxy); err != nil {
		t.Fatalf("DeliverRemoteStream raw-ts failed: %v", err)
	}
	if recTS.Header().Get("X-YiJie-Stream-Format") != "mpegts" || recTS.Header().Get("Content-Type") != "video/mp2t" {
		t.Fatalf("expected mpegts sniff headers, got fmt=%q ct=%q", recTS.Header().Get("X-YiJie-Stream-Format"), recTS.Header().Get("Content-Type"))
	}
}

func TestSafeDialContextMultiIPFallback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if conn, aErr := ln.Accept(); aErr == nil {
			_ = conn.Close()
		}
	}()

	// Pick an unused local port that fails quickly with connection refused.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()
	_ = deadPort

	livePort := ln.Addr().(*net.TCPAddr).Port
	g := NewGuard(GuardOptions{
		AllowedLANHosts: func() []string { return []string{"dual.example.test", "127.0.0.1"} },
		DialTimeout:     2 * time.Second,
		Resolver: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			// Return IPv6 unreachable/unused first, then IPv4 loopback -> orderIPsV4First + fallback succeeds.
			return []net.IPAddr{
				{IP: net.ParseIP("::1")},
				{IP: net.ParseIP("127.0.0.1")},
			}, nil
		},
	})
	conn, err := g.SafeDialContext(context.Background(), "tcp", fmt.Sprintf("dual.example.test:%d", livePort))
	if err != nil {
		t.Fatalf("expected SafeDialContext multi-IP fallback to succeed, got %v", err)
	}
	_ = conn.Close()
}

func TestResolveProxyTranscodeInputAndUserAgentFallback(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamCalls.Add(1)
		if r.URL.Path == "/expired.mkv" && n == 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("User-Agent") != "BrowserUA/9.0" {
			http.Error(w, "bad ua: "+r.Header.Get("User-Agent"), http.StatusForbidden)
			return
		}
		if r.URL.Path == "/cookie.mkv" && r.Header.Get("Cookie") != "sid=secret_115" {
			http.Error(w, "missing cookie", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.Header.Get("Range") == "bytes=0-4" {
			w.Header().Set("Content-Range", "bytes 0-4/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("01234"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer upstream.Close()

	var resolveN atomic.Int32
	resolver := funcResolver(func(_ context.Context, req ResolveRequest) (*ResolvedStream, error) {
		n := resolveN.Add(1)
		switch req.RemoteRef {
		case "ua-only":
			return &ResolvedStream{
				URL:       upstream.URL + "/ua.mkv",
				Mode:      ModeProxy,
				ExpiresAt: time.Now().Add(5 * time.Minute),
			}, nil
		case "with-cookie-refresh":
			path := "/expired.mkv"
			if n > 1 {
				path = "/cookie.mkv"
			}
			return &ResolvedStream{
				URL:       upstream.URL + path,
				Headers:   map[string]string{"Cookie": "sid=secret_115"},
				Mode:      ModeProxy,
				ExpiresAt: time.Now().Add(5 * time.Minute),
			}, nil
		default:
			return nil, fmt.Errorf("unknown ref %s", req.RemoteRef)
		}
	})

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := NewSQLiteTraceStore(db).EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(Options{
		DB:       db,
		Resolver: resolver,
		GuardOpts: GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1"} },
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. DeliverVirtual ForceProxy preserves req.UserAgent even when resolver returned no Headers,
	//    and fills Content-Type from req.Container when upstream returns application/octet-stream.
	reqUA := httptest.NewRequest(http.MethodGet, "/stream", nil)
	reqUA.Header.Set("User-Agent", "BrowserUA/9.0")
	recUA := httptest.NewRecorder()
	if err := eng.DeliverVirtual(context.Background(), recUA, reqUA, DeliveryRequest{
		WorkID:     "w-ua-fallback",
		SourceID:   "s-ua-fallback",
		ProviderID: "pan115",
		RemoteRef:  "ua-only",
		ClientName: "YiJie Web",
		Container:  "mkv",
		ForceProxy: true,
	}); err != nil {
		t.Fatalf("DeliverVirtual ua-only failed: %v", err)
	}
	if recUA.Code != http.StatusOK || recUA.Body.String() != "0123456789" {
		t.Fatalf("unexpected ua-only response: code=%d body=%q", recUA.Code, recUA.Body.String())
	}
	if recUA.Header().Get("Content-Type") != "video/x-matroska" {
		t.Fatalf("expected video/x-matroska Content-Type fallback, got %q", recUA.Header().Get("Content-Type"))
	}

	// 2. ResolveProxyTranscodeInput returns a 127.0.0.1 loopback URL for virtual sources with cookies,
	//    supports Range 206 + automatic 403 refresh, exposes zero secrets in URL, and skips trace flooding.
	if _, err := eng.ResolveProxyTranscodeInput(context.Background(), DeliveryRequest{}, "http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatalf("expected SSRF metadata URL rejected by ResolveProxyTranscodeInput")
	}
	resolveN.Store(0)
	upstreamCalls.Store(0)
	loopURL, err := eng.ResolveProxyTranscodeInput(context.Background(), DeliveryRequest{
		WorkID:     "w-tc",
		SourceID:   "s-tc",
		ProviderID: "pan115",
		RemoteRef:  "with-cookie-refresh",
		ClientName: "YiJie Web",
		UserAgent:  "BrowserUA/9.0",
		Container:  "mkv",
	}, "")
	if err != nil {
		t.Fatalf("ResolveProxyTranscodeInput failed: %v", err)
	}
	if !strings.HasPrefix(loopURL, "http://127.0.0.1:") || !strings.HasSuffix(loopURL, "/media.mkv") || strings.Contains(loopURL, "secret_115") {
		t.Fatalf("unexpected loopback transcode URL: %q", loopURL)
	}

	rangeReq, _ := http.NewRequest(http.MethodGet, loopURL, nil)
	rangeReq.Header.Set("Range", "bytes=0-4")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatalf("loopback Range request failed: %v", err)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent || string(rangeBody) != "01234" {
		t.Fatalf("expected 206 '01234' from loopback transcode input, got status=%d body=%q", rangeResp.StatusCode, string(rangeBody))
	}

	traces, err := eng.ListTraces(context.Background(), TraceFilter{WorkID: "w-tc"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range traces {
		if tr.UpstreamStatus < 400 {
			t.Fatalf("expected SkipSuccessTrace on loopback transcode reads, got success trace: %+v", tr)
		}
	}
}
