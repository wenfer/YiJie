package delivery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"yijie/internal/telemetry"
)

// LookupIPAddrFunc matches net.Resolver.LookupIPAddr for dependency injection in tests.
type LookupIPAddrFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// GuardOptions configures the canonical SSRF validator and safe outbound HTTP client.
type GuardOptions struct {
	// AllowedLANHosts returns currently authorized loopback/private hosts, *.suffix patterns, or CIDRs.
	AllowedLANHosts func() []string
	// ProxyURL optionally returns an upstream HTTP/HTTPS/SOCKS5 proxy URL (e.g. ScrapeProxyURL).
	ProxyURL func() string
	// DialTimeout bounds TCP connection establishment (default 10s).
	DialTimeout time.Duration
	// TLSHandshakeTimeout bounds TLS handshakes (default 10s).
	TLSHandshakeTimeout time.Duration
	// ResponseHeaderTimeout bounds waiting for upstream response headers (default 15s).
	ResponseHeaderTimeout time.Duration
	// MaxRedirects bounds HTTP redirect hops (default 5).
	MaxRedirects int
	// Resolver overrides DNS lookup for testing (default net.DefaultResolver.LookupIPAddr).
	Resolver LookupIPAddrFunc
}

// Guard is the single canonical SSRF, private-IP, CGNAT, scheme, redirect, and header-stripping guard.
type Guard struct {
	allowedLANFn          func() []string
	proxyURLFn            func() string
	dialTimeout           time.Duration
	tlsHandshakeTimeout   time.Duration
	responseHeaderTimeout time.Duration
	maxRedirects          int
	resolver              LookupIPAddrFunc
}

// awsIPv6MetadataIP is the AWS IMDSv2 IPv6 endpoint (fd00:ec2::254), always blocked regardless of LAN allowlists.
var awsIPv6MetadataIP = net.ParseIP("fd00:ec2::254")

// NewGuard constructs a Guard with safe defaults.
func NewGuard(opts GuardOptions) *Guard {
	dialTimeout := opts.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 10 * time.Second
	}
	tlsTimeout := opts.TLSHandshakeTimeout
	if tlsTimeout <= 0 {
		tlsTimeout = 10 * time.Second
	}
	respHdrTimeout := opts.ResponseHeaderTimeout
	if respHdrTimeout <= 0 {
		respHdrTimeout = 15 * time.Second
	}
	maxRedirects := opts.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = 5
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver.LookupIPAddr
	}
	return &Guard{
		allowedLANFn:          opts.AllowedLANHosts,
		proxyURLFn:            opts.ProxyURL,
		dialTimeout:           dialTimeout,
		tlsHandshakeTimeout:   tlsTimeout,
		responseHeaderTimeout: respHdrTimeout,
		maxRedirects:          maxRedirects,
		resolver:              resolver,
	}
}

func (g *Guard) allowedLAN() []string {
	if g == nil || g.allowedLANFn == nil {
		return nil
	}
	return g.allowedLANFn()
}

// ValidateHTTPURL enforces http(s) scheme, blocks cloud metadata endpoints unconditionally,
// and blocks loopback/private/CGNAT/link-local hosts unless explicitly allowlisted.
func (g *Guard) ValidateHTTPURL(rawURL string) error {
	return g.validateURLWithSchemes(rawURL, map[string]bool{
		"http":  true,
		"https": true,
	})
}

// ValidateStreamURL enforces allowed media stream schemes (http, https, rtmp, rtsp, rtp, udp)
// and applies the exact same SSRF / metadata / private-IP / CGNAT rules.
func (g *Guard) ValidateStreamURL(rawURL string) error {
	return g.validateURLWithSchemes(rawURL, map[string]bool{
		"http":  true,
		"https": true,
		"rtmp":  true,
		"rtsp":  true,
		"rtp":   true,
		"udp":   true,
	})
}

func (g *Guard) validateURLWithSchemes(rawURL string, allowedSchemes map[string]bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return errors.New("empty remote URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("invalid remote URL")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if !allowedSchemes[scheme] {
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return errors.New("missing remote host")
	}
	if isCloudMetadataHost(host) {
		return errors.New("blocked cloud metadata endpoint (SSRF guard)")
	}
	allowed := g.allowedLAN()
	if ip := net.ParseIP(host); ip != nil {
		return CheckRemoteIP(host, ip, allowed)
	}
	if (host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")) && !HostInAllowlist(host, allowed) {
		return errors.New("blocked unauthorized loopback or internal hostname (SSRF guard)")
	}
	return nil
}

// CheckIP validates a single resolved or literal IP against the guard's SSRF rules.
func (g *Guard) CheckIP(host string, ip net.IP) error {
	return CheckRemoteIP(host, ip, g.allowedLAN())
}

// SafeDialContext validates literal IPs or resolves DNS and verifies every returned IP
// before dialing the validated IP directly (preventing DNS rebinding).
func (g *Guard) SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: g.dialTimeout, KeepAlive: 30 * time.Second}
	return g.safeDialWithDialer(ctx, dialer, network, addr)
}

func (g *Guard) safeDialWithDialer(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	normHost := normalizeHost(host)
	if isCloudMetadataHost(normHost) {
		return nil, errors.New("blocked cloud metadata endpoint (SSRF guard)")
	}
	allowed := g.allowedLAN()
	if ip := net.ParseIP(normHost); ip != nil {
		if err := CheckRemoteIP(normHost, ip, allowed); err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	ips, err := g.resolver(ctx, normHost)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("DNS lookup failed for %s", normHost)
	}
	for _, ipa := range ips {
		if err := CheckRemoteIP(normHost, ipa.IP, allowed); err != nil {
			return nil, err
		}
	}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
}

// HTTPClient constructs a safe *http.Client protected by SafeDialContext, redirect re-validation,
// and cross-host sensitive header stripping. Pass timeout == 0 for long-lived or infinite streams.
func (g *Guard) HTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: g.dialTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if g.proxyURLFn != nil {
				if raw := strings.TrimSpace(g.proxyURLFn()); raw != "" {
					if u, err := url.Parse(raw); err == nil {
						sc := strings.ToLower(u.Scheme)
						if sc == "socks5" || sc == "socks5h" {
							host, _, splitErr := net.SplitHostPort(addr)
							if splitErr != nil {
								return nil, splitErr
							}
							normHost := normalizeHost(host)
							if isCloudMetadataHost(normHost) {
								return nil, errors.New("blocked cloud metadata endpoint (SSRF guard)")
							}
							if ip := net.ParseIP(normHost); ip != nil {
								if err := CheckRemoteIP(normHost, ip, g.allowedLAN()); err != nil {
									return nil, err
								}
							}
							var auth *proxy.Auth
							if u.User != nil {
								pw, _ := u.User.Password()
								auth = &proxy.Auth{User: u.User.Username(), Password: pw}
							}
							sd, sErr := proxy.SOCKS5("tcp", u.Host, auth, dialer)
							if sErr != nil {
								return nil, sErr
							}
							if cd, ok := sd.(proxy.ContextDialer); ok {
								return cd.DialContext(ctx, network, addr)
							}
							return sd.Dial(network, addr)
						}
					}
				}
			}
			return g.safeDialWithDialer(ctx, dialer, network, addr)
		},
		Proxy: func(req *http.Request) (*url.URL, error) {
			if g.proxyURLFn != nil {
				if raw := strings.TrimSpace(g.proxyURLFn()); raw != "" {
					u, err := url.Parse(raw)
					if err != nil {
						return nil, err
					}
					sc := strings.ToLower(u.Scheme)
					if sc == "socks5" || sc == "socks5h" {
						return nil, nil
					}
					return u, nil
				}
			}
			return http.ProxyFromEnvironment(req)
		},
		TLSHandshakeTimeout:   g.tlsHandshakeTimeout,
		ResponseHeaderTimeout: g.responseHeaderTimeout,
		IdleConnTimeout:       60 * time.Second,
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= g.maxRedirects {
				return errors.New("too many redirects")
			}
			if err := g.ValidateHTTPURL(req.URL.String()); err != nil {
				return err
			}
			// Strip sensitive headers whenever a redirect crosses host:port boundaries.
			if len(via) > 0 {
				origHost := via[0].URL.Host
				prevHost := via[len(via)-1].URL.Host
				if !strings.EqualFold(req.URL.Host, origHost) || !strings.EqualFold(req.URL.Host, prevHost) {
					StripSensitiveHeaders(req.Header)
				}
			}
			return nil
		},
	}
}

// StripSensitiveHeaders removes credential-bearing headers from an HTTP header map.
func StripSensitiveHeaders(h http.Header) {
	if h == nil {
		return
	}
	h.Del("Cookie")
	h.Del("Authorization")
	h.Del("Proxy-Authorization")
	h.Del("X-Emby-Token")
}

// IsCGNAT reports whether ip lies in the Carrier-Grade NAT range 100.64.0.0/10 (RFC 6598).
func IsCGNAT(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
	}
	return false
}

// CheckRemoteIP applies the canonical IP-level SSRF checks.
// Cloud metadata, link-local, multicast, unspecified, and CGNAT ranges are ALWAYS blocked.
// Loopback and RFC1918/ULA private ranges are blocked unless explicitly allowlisted.
func CheckRemoteIP(host string, ip net.IP, allowedLAN []string) error {
	if ip == nil {
		return errors.New("invalid remote IP")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if awsIPv6MetadataIP != nil && ip.Equal(awsIPv6MetadataIP) {
		return errors.New("blocked cloud metadata endpoint (SSRF guard)")
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return errors.New("blocked link-local, multicast, or unspecified address (SSRF guard)")
	}
	if IsCGNAT(ip) {
		return errors.New("blocked CGNAT reserved address (SSRF guard)")
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		if HostInAllowlist(host, allowedLAN) || HostInAllowlist(ip.String(), allowedLAN) || IPInAllowedCIDR(ip, allowedLAN) {
			return nil
		}
		return errors.New("blocked unauthorized private or loopback address (SSRF guard)")
	}
	return nil
}

// HostInAllowlist reports whether host matches an exact entry or *.suffix pattern in allowlist.
func HostInAllowlist(host string, allowlist []string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	for _, a := range allowlist {
		a = normalizeHost(a)
		if a == "" {
			continue
		}
		if a == h || (strings.HasPrefix(a, "*.") && strings.HasSuffix(h, a[1:])) {
			return true
		}
	}
	return false
}

// IPInAllowedCIDR reports whether ip falls inside any CIDR entry in allowlist.
func IPInAllowedCIDR(ip net.IP, allowlist []string) bool {
	if ip == nil {
		return false
	}
	for _, a := range allowlist {
		a = strings.TrimSpace(a)
		if strings.Contains(a, "/") {
			if _, cidr, err := net.ParseCIDR(a); err == nil && cidr.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// RedactURL preserves scheme, host, and path while stripping userinfo, query parameters, and fragments
// so signed direct-link tokens and credentials never leak into logs, errors, or traces.
func RedactURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return telemetry.RedactSensitive(trimmed)
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted=1"
	}
	if u.Fragment != "" {
		u.Fragment = ""
	}
	if u.User != nil {
		u.User = url.User("REDACTED")
	}
	return u.String()
}

// RedactText redacts embedded URL query strings/userinfo as well as cookies, tokens, and headers.
func RedactText(s string) string {
	if s == "" {
		return ""
	}
	return telemetry.RedactURLsInText(s)
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	return strings.TrimSuffix(h, ".")
}

func isCloudMetadataHost(normHost string) bool {
	return normHost == "169.254.169.254" ||
		normHost == "metadata.google.internal" ||
		normHost == "metadata.goog" ||
		normHost == "fd00:ec2::254"
}
