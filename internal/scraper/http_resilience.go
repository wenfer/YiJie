package scraper

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/delivery"
)

func isBlockedPublicIP(ip net.IP) bool {
	return delivery.CheckRemoteIP("", ip, nil) != nil
}

// scrapeTargetAllowedLAN is the TARGET allowlist for scraper HTTP clients: only loopback
// self-hosted mirrors / test mocks are permitted. Private RFC1918/ULA destination ranges are
// NOT allowlisted here (R-G01 / O-3). Proxy ENDPOINT allowlisting is independent: delivery.Guard
// intentionally permits RFC1918/loopback proxy addresses via isProxyIPBlocked while still
// blocking CGNAT, link-local, multicast, unspecified, and cloud-metadata endpoints.
var scrapeTargetAllowedLAN = []string{
	"localhost",
	"127.0.0.0/8",
	"::1/128",
}

// NewProxyHTTPClient returns an HTTP client whose transport dynamically honors
// HTTP/HTTPS or SOCKS5 proxy URLs returned by proxyURLFn, falling back to environment proxies.
// Delegates transport, redirect validation, cross-host sensitive header stripping, and
// cloud-metadata / CGNAT / link-local SSRF blocking to delivery.Guard while permitting
// loopback target endpoints (for self-hosted mirrors and local test mocks).
func NewProxyHTTPClient(timeout time.Duration, proxyURLFn func() string) *http.Client {
	opts := delivery.GuardOptions{
		ProxyURL:        proxyURLFn,
		AllowedLANHosts: func() []string { return scrapeTargetAllowedLAN },
	}
	if timeout > 0 {
		opts.ResponseHeaderTimeout = timeout
	}
	return delivery.NewGuard(opts).HTTPClient(timeout)
}

// NewSafePublicHTTPClient behaves like NewProxyHTTPClient while strictly blocking all
// loopback, RFC1918/ULA private, link-local, CGNAT, and cloud-metadata IPv4/IPv6 addresses
// at both URL validation and dial time (DNS rebinding mitigation) via delivery.Guard.
func NewSafePublicHTTPClient(timeout time.Duration, proxyURLFn func() string) *http.Client {
	opts := delivery.GuardOptions{
		ProxyURL: proxyURLFn,
	}
	if timeout > 0 {
		opts.ResponseHeaderTimeout = timeout
	}
	return delivery.NewGuard(opts).HTTPClient(timeout)
}

type rateLimiter struct {
	mu          sync.Mutex
	minInterval time.Duration
	nextAllowed time.Time
}

func newRateLimiter(minInterval time.Duration) *rateLimiter {
	return &rateLimiter{minInterval: minInterval}
}

func (l *rateLimiter) Wait(ctx context.Context, req *http.Request) error {
	if l == nil || l.minInterval <= 0 {
		return nil
	}
	// Skip artificial pacing for local loopback test mocks.
	if req != nil && req.URL != nil {
		h := strings.ToLower(req.URL.Hostname())
		if h == "127.0.0.1" || h == "localhost" || h == "::1" {
			return nil
		}
	}
	l.mu.Lock()
	now := time.Now()
	target := l.nextAllowed
	if target.Before(now) {
		target = now
	}
	l.nextAllowed = target.Add(l.minInterval)
	wait := target.Sub(now)
	l.mu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func doWithRetry(ctx context.Context, client *http.Client, req *http.Request, limiter *rateLimiter, maxRetries int) (*http.Response, error) {
	if maxRetries < 0 {
		maxRetries = 0
	}
	backoffs := []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}
	var lastResp *http.Response
	var lastErr error

	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := limiter.Wait(ctx, req); err != nil {
			return nil, err
		}
		curReq := req.Clone(ctx)
		resp, err := client.Do(curReq)
		if err == nil && resp.StatusCode != http.StatusTooManyRequests &&
			resp.StatusCode != http.StatusBadGateway &&
			resp.StatusCode != http.StatusServiceUnavailable &&
			resp.StatusCode != http.StatusGatewayTimeout {
			return resp, nil
		}
		lastResp = resp
		lastErr = err

		// Do not retry non-idempotent requests or requests with body, and stop on last attempt.
		if attempt == maxRetries || (req.Method != http.MethodGet && req.Method != http.MethodHead) || req.Body != nil {
			break
		}

		delay := backoffs[len(backoffs)-1]
		if attempt < len(backoffs) {
			delay = backoffs[attempt]
		}
		if resp != nil {
			if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
				if sec, pErr := strconv.Atoi(ra); pErr == nil && sec > 0 {
					d := time.Duration(sec) * time.Second
					if d > 5*time.Second {
						d = 5 * time.Second
					}
					delay = d
				}
			}
			_ = resp.Body.Close()
			lastResp = nil
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if lastResp != nil {
		return lastResp, nil
	}
	return nil, lastErr
}
