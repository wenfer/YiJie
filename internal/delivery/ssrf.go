package delivery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"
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
	// TrustProxyDNS allows HTTP proxy mode to proceed when local DNS lookup fails.
	// Default false (fail-closed) to prevent proxy-side SSRF via unresolved internal domains.
	TrustProxyDNS bool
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
	trustProxyDNS         bool
	dialTimeout           time.Duration
	tlsHandshakeTimeout   time.Duration
	responseHeaderTimeout time.Duration
	maxRedirects          int
	resolver              LookupIPAddrFunc
}

// GuardProxyURL reports the currently configured outbound proxy URL (empty
// when none). Diagnostics accessor (R-G11 fallback-engine verification).
func (g *Guard) GuardProxyURL() string {
	if g == nil || g.proxyURLFn == nil {
		return ""
	}
	return strings.TrimSpace(g.proxyURLFn())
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
		trustProxyDNS:         opts.TrustProxyDNS,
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
	if isNonStandardIPv4Host(host) {
		return errors.New("blocked non-standard IPv4 host (SSRF guard)")
	}
	if isMalformedIPLikeHost(host) {
		return errors.New("blocked malformed IPv6/IP host (SSRF guard)")
	}
	allowed := g.allowedLAN()
	if ip := net.ParseIP(host); ip != nil {
		return CheckRemoteIP(host, ip, allowed)
	}
	if isInternalHostname(host) && !HostInAllowlist(host, allowed) {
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
	if isNonStandardIPv4Host(normHost) {
		return nil, errors.New("blocked non-standard IPv4 host (SSRF guard)")
	}
	if isMalformedIPLikeHost(normHost) {
		return nil, errors.New("blocked malformed IPv6/IP host (SSRF guard)")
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
	ordered := orderIPsV4First(ips)
	if len(ordered) > 6 {
		ordered = ordered[:6]
	}
	if len(ordered) == 1 {
		return dialer.DialContext(ctx, network, net.JoinHostPort(ordered[0].IP.String(), port))
	}
	perAttempt := dialer.Timeout
	if perAttempt <= 0 || perAttempt > 4*time.Second {
		perAttempt = 4 * time.Second
	}
	var lastErr error
	for _, ipa := range ordered {
		attemptCtx, cancel := context.WithTimeout(ctx, perAttempt)
		conn, dErr := dialer.DialContext(attemptCtx, network, net.JoinHostPort(ipa.IP.String(), port))
		cancel()
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

func orderIPsV4First(ips []net.IPAddr) []net.IPAddr {
	v4 := make([]net.IPAddr, 0, len(ips))
	v6 := make([]net.IPAddr, 0, len(ips))
	for _, ipa := range ips {
		if ipa.IP.To4() != nil {
			v4 = append(v4, ipa)
		} else {
			v6 = append(v6, ipa)
		}
	}
	return append(v4, v6...)
}

// HTTPClient constructs a safe *http.Client protected by SafeDialContext, redirect re-validation,
// and cross-host sensitive header stripping. Pass timeout == 0 for long-lived or infinite streams.
func (g *Guard) HTTPClient(timeout time.Duration) *http.Client {
	return g.HTTPClientWithTimeouts(timeout, 0, 0, 0)
}

// HTTPClientWithTimeouts constructs a safe *http.Client with positive dial/TLS/response-header overrides.
func (g *Guard) HTTPClientWithTimeouts(timeout, dialTimeout, tlsTimeout, respHeaderTimeout time.Duration) *http.Client {
	dialTO := g.dialTimeout
	if dialTimeout > 0 {
		dialTO = dialTimeout
	}
	tlsTO := g.tlsHandshakeTimeout
	if tlsTimeout > 0 {
		tlsTO = tlsTimeout
	}
	hdrTO := g.responseHeaderTimeout
	if respHeaderTimeout > 0 {
		hdrTO = respHeaderTimeout
	}
	dialer := &net.Dialer{Timeout: dialTO, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if g.proxyURLFn != nil {
				if raw := strings.TrimSpace(g.proxyURLFn()); raw != "" {
					if u, err := parseProxyURL(raw); err == nil {
						sc := strings.ToLower(u.Scheme)
						if sc == "socks5" || sc == "socks5h" {
							proxyHost := normalizeHost(u.Hostname())
							if isCloudMetadataHost(proxyHost) {
								return nil, errors.New("blocked cloud metadata proxy endpoint (SSRF guard)")
							}
							if isNonStandardIPv4Host(proxyHost) {
								return nil, errors.New("blocked non-standard IPv4 proxy endpoint (SSRF guard)")
							}
							if isMalformedIPLikeHost(proxyHost) {
								return nil, errors.New("blocked malformed IPv6/IP proxy endpoint (SSRF guard)")
							}
							host, port, splitErr := net.SplitHostPort(addr)
							if splitErr != nil {
								return nil, splitErr
							}
							normHost := normalizeHost(host)
							if isCloudMetadataHost(normHost) {
								return nil, errors.New("blocked cloud metadata endpoint (SSRF guard)")
							}
							if isNonStandardIPv4Host(normHost) {
								return nil, errors.New("blocked non-standard IPv4 host (SSRF guard)")
							}
							if isMalformedIPLikeHost(normHost) {
								return nil, errors.New("blocked malformed IPv6/IP host (SSRF guard)")
							}
							allowed := g.allowedLAN()
							if isInternalHostname(normHost) && !HostInAllowlist(normHost, allowed) {
								return nil, errors.New("blocked unauthorized loopback or internal hostname (SSRF guard)")
							}
							dialTarget := addr
							if ip := net.ParseIP(normHost); ip != nil {
								if err := CheckRemoteIP(normHost, ip, allowed); err != nil {
									return nil, err
								}
								dialTarget = net.JoinHostPort(ip.String(), port)
							} else {
								// Both socks5 and socks5h must resolve and validate target IPs
								// before dialing through the proxy (fail-closed on lookup failure).
								ips, rErr := g.resolver(ctx, normHost)
								if rErr != nil || len(ips) == 0 {
									return nil, fmt.Errorf("DNS lookup failed for %s (SSRF guard)", normHost)
								}
								for _, ipa := range ips {
									if err := CheckRemoteIP(normHost, ipa.IP, allowed); err != nil {
										return nil, err
									}
								}
								ordered := orderIPsV4First(ips)
								dialTarget = net.JoinHostPort(ordered[0].IP.String(), port)
							}
							var auth *proxy.Auth
							if u.User != nil {
								pw, _ := u.User.Password()
								auth = &proxy.Auth{User: u.User.Username(), Password: pw}
							}
							proxyDialer := &guardProxyDialer{guard: g, dialer: dialer, ctx: ctx}
							sd, sErr := proxy.SOCKS5("tcp", canonicalProxyAddr(u), auth, proxyDialer)
							if sErr != nil {
								return nil, sErr
							}
							if cd, ok := sd.(proxy.ContextDialer); ok {
								return cd.DialContext(ctx, network, dialTarget)
							}
							return sd.Dial(network, dialTarget)
						}
						if proxyAddr := canonicalProxyAddr(u); proxyAddr != "" && strings.EqualFold(addr, proxyAddr) {
							return g.dialProxyWithDialer(ctx, dialer, network, addr)
						}
					}
				} else if matchesEnvProxyAddr(addr) {
					return g.dialProxyWithDialer(ctx, dialer, network, addr)
				}
			} else if matchesEnvProxyAddr(addr) {
				return g.dialProxyWithDialer(ctx, dialer, network, addr)
			}
			return g.safeDialWithDialer(ctx, dialer, network, addr)
		},
		Proxy: func(req *http.Request) (*url.URL, error) {
			if req != nil && req.URL != nil {
				if err := g.ValidateHTTPURL(req.URL.String()); err != nil {
					return nil, err
				}
			}
			var proxyURL *url.URL
			if g.proxyURLFn != nil {
				if raw := strings.TrimSpace(g.proxyURLFn()); raw != "" {
					u, err := parseProxyURL(raw)
					if err != nil {
						return nil, err
					}
					sc := strings.ToLower(u.Scheme)
					if sc == "socks5" || sc == "socks5h" {
						return nil, nil
					}
					proxyHost := normalizeHost(u.Hostname())
					if isCloudMetadataHost(proxyHost) {
						return nil, errors.New("blocked cloud metadata proxy endpoint (SSRF guard)")
					}
					if isNonStandardIPv4Host(proxyHost) {
						return nil, errors.New("blocked non-standard IPv4 proxy endpoint (SSRF guard)")
					}
					if isMalformedIPLikeHost(proxyHost) {
						return nil, errors.New("blocked malformed IPv6/IP proxy endpoint (SSRF guard)")
					}
					proxyURL = u
				}
			}
			if proxyURL == nil && req != nil && req.URL != nil {
				u, err := httpproxy.FromEnvironment().ProxyFunc()(req.URL)
				if err != nil {
					return nil, err
				}
				if u != nil {
					proxyHost := normalizeHost(u.Hostname())
					if isCloudMetadataHost(proxyHost) {
						return nil, errors.New("blocked cloud metadata proxy endpoint (SSRF guard)")
					}
					if isNonStandardIPv4Host(proxyHost) {
						return nil, errors.New("blocked non-standard IPv4 proxy endpoint (SSRF guard)")
					}
					if isMalformedIPLikeHost(proxyHost) {
						return nil, errors.New("blocked malformed IPv6/IP proxy endpoint (SSRF guard)")
					}
				}
				proxyURL = u
			}
			// HTTP proxies resolve the target hostname themselves, bypassing safeDialWithDialer's
			// post-resolution CheckIP. Pre-resolve locally and verify the target IPs before
			// allowing the request through the proxy (R-G01 / CWE-918).
			if proxyURL != nil && req != nil && req.URL != nil {
				if err := g.validateHTTPProxyTarget(req.URL.Hostname()); err != nil {
					return nil, err
				}
			}
			return proxyURL, nil
		},
		TLSHandshakeTimeout:   tlsTO,
		ResponseHeaderTimeout: hdrTO,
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
			// Strip sensitive headers whenever a redirect crosses origin boundaries
			// (scheme, host, or port, with default ports normalized).
			if len(via) > 0 {
				nextURL := req.URL.String()
				origURL := via[0].URL.String()
				prevURL := via[len(via)-1].URL.String()
				if !SameHTTPOrigin(nextURL, origURL) || !SameHTTPOrigin(nextURL, prevURL) {
					StripSensitiveHeaders(req.Header)
				}
			}
			return nil
		},
	}
}

// CredentialOriginHeader is an internal (never forwarded) header-map key declaring the
// origin URL to which credential headers (Cookie/Authorization/Referer) belong.
// proxyHTTPStream only forwards those headers when the upstream targetURL is same-origin.
const CredentialOriginHeader = "__yijie_credential_origin"

// SameHTTPOrigin reports whether two URLs share scheme and host:port (default ports normalized).
func SameHTTPOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Hostname() == "" || ub.Hostname() == "" {
		return false
	}
	sa := strings.ToLower(strings.TrimSpace(ua.Scheme))
	sb := strings.ToLower(strings.TrimSpace(ub.Scheme))
	if sa == "" {
		sa = "http"
	}
	if sb == "" {
		sb = "http"
	}
	if sa != sb {
		return false
	}
	return canonicalHTTPHostPort(sa, ua) == canonicalHTTPHostPort(sb, ub)
}

func canonicalHTTPHostPort(scheme string, u *url.URL) string {
	host := normalizeHost(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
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
	h.Del("Referer")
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

// validateHTTPProxyTarget closes the HTTP-proxy DNS blind spot: literal IPs are checked
// against CheckRemoteIP, non-standard IPv4 pseudo-hostnames are unconditionally rejected,
// internal suffixes/single-label names require explicit allowlisting, and all other
// hostnames are resolved locally and verified with CheckRemoteIP (fail-closed on DNS
// failure unless GuardOptions.TrustProxyDNS is explicitly enabled).
func (g *Guard) validateHTTPProxyTarget(host string) error {
	normHost := normalizeHost(host)
	if normHost == "" {
		return errors.New("missing remote host")
	}
	if isCloudMetadataHost(normHost) {
		return errors.New("blocked cloud metadata endpoint (SSRF guard)")
	}
	if isNonStandardIPv4Host(normHost) {
		return errors.New("blocked non-standard IPv4 host (SSRF guard)")
	}
	if isMalformedIPLikeHost(normHost) {
		return errors.New("blocked malformed IPv6/IP host (SSRF guard)")
	}
	allowed := g.allowedLAN()
	if ip := net.ParseIP(normHost); ip != nil {
		return CheckRemoteIP(normHost, ip, allowed)
	}
	if isInternalHostname(normHost) && !HostInAllowlist(normHost, allowed) {
		return errors.New("blocked unauthorized loopback or internal hostname (SSRF guard)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, err := g.resolver(ctx, normHost)
	if err != nil || len(ips) == 0 {
		if g.trustProxyDNS {
			return nil
		}
		return fmt.Errorf("DNS lookup failed for %s (SSRF guard)", normHost)
	}
	for _, ipa := range ips {
		if err := CheckRemoteIP(normHost, ipa.IP, allowed); err != nil {
			return err
		}
	}
	return nil
}

// isNonStandardIPv4Host detects non-canonical numeric/octal/hexadecimal IPv4 pseudo-hostnames
// (e.g. 127.1, 127.0.1, 0177.0.0.1, 0x7f000001, 2130706433, 0x7f.0.0.1, 169.254.43518)
// that net.ParseIP rejects as non-IPs while inet_aton / upstream proxies may interpret as IPv4.
// Standard dotted-quad IPv4 addresses are parsed by net.ParseIP and return false here.
// isMalformedIPLikeHost rejects host literals containing ':' or '%' that net.ParseIP
// cannot parse (e.g. [::ffff:0177.0.0.1], [::ffff:169.254.169.254%25eth0], zone-scoped
// IPv6). Such forms are not valid DNS hostnames and upstream proxies/OS resolvers may
// still interpret them as IPv4/IPv6 addresses, so they are rejected fail-closed.
func isMalformedIPLikeHost(normHost string) bool {
	if normHost == "" || !strings.ContainsAny(normHost, ":%") {
		return false
	}
	return net.ParseIP(normHost) == nil
}

func isNonStandardIPv4Host(normHost string) bool {
	if normHost == "" || strings.Contains(normHost, ":") {
		return false
	}
	if net.ParseIP(normHost) != nil {
		return false
	}
	parts := strings.Split(normHost, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if !isIPv4NumericComponent(p) {
			return false
		}
	}
	return true
}

func isIPv4NumericComponent(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") {
		if len(s) <= 2 {
			return false
		}
		for i := 2; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	return strings.TrimSuffix(h, ".")
}

func isInternalHostname(normHost string) bool {
	if normHost == "localhost" ||
		normHost == "ip6-localhost" ||
		normHost == "ip6-loopback" ||
		strings.HasSuffix(normHost, ".localhost") ||
		strings.HasSuffix(normHost, ".local") ||
		strings.HasSuffix(normHost, ".lan") ||
		strings.HasSuffix(normHost, ".internal") ||
		strings.HasSuffix(normHost, ".home.arpa") {
		return true
	}
	// Single-label hostnames (e.g. "nas", "router") are LAN-local names and cannot be
	// resolved safely through an HTTP proxy; require explicit allowlisting to permit them.
	return !strings.Contains(normHost, ".")
}

func isCloudMetadataHost(normHost string) bool {
	return normHost == "169.254.169.254" ||
		normHost == "169.254.170.2" ||
		normHost == "metadata.google.internal" ||
		normHost == "metadata.goog" ||
		normHost == "metadata.azure.com" ||
		normHost == "fd00:ec2::254"
}

type guardProxyDialer struct {
	guard  *Guard
	dialer *net.Dialer
	ctx    context.Context
}

func (d *guardProxyDialer) Dial(network, addr string) (net.Conn, error) {
	return d.guard.dialProxyWithDialer(d.ctx, d.dialer, network, addr)
}

func (d *guardProxyDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d.guard.dialProxyWithDialer(ctx, d.dialer, network, addr)
}

func parseProxyURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty proxy URL")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	return url.Parse(trimmed)
}

func canonicalProxyAddr(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func isProxyIPBlocked(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if awsIPv6MetadataIP != nil && ip.Equal(awsIPv6MetadataIP) {
		return true
	}
	return IsCGNAT(ip) || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func matchesEnvProxyAddr(addr string) bool {
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		u, err := parseProxyURL(raw)
		if err != nil {
			continue
		}
		if canonical := canonicalProxyAddr(u); canonical != "" && strings.EqualFold(addr, canonical) {
			return true
		}
	}
	return false
}

func (g *Guard) dialProxyWithDialer(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	normHost := normalizeHost(host)
	if isCloudMetadataHost(normHost) {
		return nil, errors.New("blocked cloud metadata proxy endpoint (SSRF guard)")
	}
	if isNonStandardIPv4Host(normHost) {
		return nil, errors.New("blocked non-standard IPv4 proxy endpoint (SSRF guard)")
	}
	if isMalformedIPLikeHost(normHost) {
		return nil, errors.New("blocked malformed IPv6/IP proxy endpoint (SSRF guard)")
	}
	if ip := net.ParseIP(normHost); ip != nil {
		if isProxyIPBlocked(ip) {
			return nil, errors.New("blocked unsafe proxy IP address (SSRF guard)")
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	ips, err := g.resolver(ctx, normHost)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("DNS lookup failed for proxy %s", normHost)
	}
	for _, ipa := range ips {
		if isProxyIPBlocked(ipa.IP) {
			return nil, errors.New("blocked unsafe resolved proxy IP address (SSRF guard)")
		}
	}
	var lastErr error
	for _, ipa := range ips {
		conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipa.IP.String(), port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("failed to dial proxy %s", addr)
}
