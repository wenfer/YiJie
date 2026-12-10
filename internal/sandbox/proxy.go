package sandbox

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/delivery"
)

// OutboundProxy listens on a Unix domain socket inside the plugin's runtime directory
// and enforces manifest network_domains plus canonical delivery.Guard SSRF rules.
type OutboundProxy struct {
	sockPath       string
	allowedDomains []string
	guard          *delivery.Guard
	onBlocked      func(target, reason string)
	lis            net.Listener
	srv            *http.Server
	closeOnce      sync.Once
}

func StartOutboundProxy(sockPath string, allowedDomains, allowedLAN []string, onBlocked func(target, reason string)) (*OutboundProxy, error) {
	lanCopy := append([]string(nil), allowedLAN...)
	return StartOutboundProxyDynamic(sockPath, allowedDomains, func() []string { return lanCopy }, onBlocked)
}

// StartOutboundProxyDynamic starts an outbound UDS HTTP/CONNECT proxy that dynamically resolves AllowedLANHosts.
func StartOutboundProxyDynamic(sockPath string, allowedDomains []string, allowedLANFn func() []string, onBlocked func(target, reason string)) (*OutboundProxy, error) {
	_ = os.Remove(sockPath)
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen outbound proxy unix socket: %w", err)
	}
	_ = os.Chmod(sockPath, 0o600)

	guard := delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: allowedLANFn,
	})

	p := &OutboundProxy{
		sockPath:       sockPath,
		allowedDomains: append([]string(nil), allowedDomains...),
		guard:          guard,
		onBlocked:      onBlocked,
		lis:            lis,
	}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.handleHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.srv.Serve(lis)
	}()
	return p, nil
}

func (p *OutboundProxy) SockPath() string { return p.sockPath }

func (p *OutboundProxy) Close() error {
	var err error
	p.closeOnce.Do(func() {
		if p.srv != nil {
			_ = p.srv.Close()
		}
		if p.lis != nil {
			err = p.lis.Close()
		}
		_ = os.Remove(p.sockPath)
	})
	return err
}

func (p *OutboundProxy) recordBlock(target, reason string) {
	if p.onBlocked != nil {
		p.onBlocked(target, reason)
	}
}

func (p *OutboundProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if r.URL == nil || r.URL.Host == "" {
		http.Error(w, "absolute target URL required", http.StatusBadRequest)
		return
	}
	resolvedIP, port, err := p.authorizeHostPort(r.Context(), r.URL.Scheme, r.URL.Host)
	if err != nil {
		p.recordBlock(r.URL.String(), err.Error())
		http.Error(w, "sandbox egress denied: "+err.Error(), http.StatusForbidden)
		return
	}

	req := r.Clone(r.Context())
	req.RequestURI = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authenticate")
	req.Header.Del("Proxy-Authorization")

	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			ip, prt, err := p.authorizeHostPort(ctx, req.URL.Scheme, addr)
			if err != nil {
				return nil, err
			}
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip, prt))
		},
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   30 * time.Second,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if _, _, rErr := p.authorizeHostPort(nextReq.Context(), nextReq.URL.Scheme, nextReq.URL.Host); rErr != nil {
				p.recordBlock(nextReq.URL.String(), rErr.Error())
				return fmt.Errorf("redirect blocked by sandbox: %w", rErr)
			}
			if len(via) > 0 && via[0].URL != nil && !strings.EqualFold(via[0].URL.Host, nextReq.URL.Host) {
				delivery.StripSensitiveHeaders(nextReq.Header)
			}
			return nil
		},
	}
	_ = resolvedIP
	_ = port

	resp, err := client.Do(req)
	if err != nil {
		http.Error(w, "upstream error: "+delivery.RedactText(err.Error()), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *OutboundProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	resolvedIP, port, err := p.authorizeHostPort(r.Context(), "https", r.Host)
	if err != nil {
		p.recordBlock("connect://"+r.Host, err.Error())
		http.Error(w, "sandbox connect denied: "+err.Error(), http.StatusForbidden)
		return
	}
	upstream, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(r.Context(), "tcp", net.JoinHostPort(resolvedIP, port))
	if err != nil {
		http.Error(w, "upstream dial failed", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")

	go func() {
		defer clientConn.Close()
		defer upstream.Close()
		_, _ = io.Copy(upstream, clientConn)
	}()
	go func() {
		defer clientConn.Close()
		defer upstream.Close()
		_, _ = io.Copy(clientConn, upstream)
	}()
}

func (p *OutboundProxy) authorizeHostPort(ctx context.Context, scheme, hostPort string) (string, string, error) {
	targetURL := scheme + "://" + hostPort
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", "", fmt.Errorf("invalid target host")
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return "", "", fmt.Errorf("missing host")
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	} else if pn, err := strconv.Atoi(port); err != nil || pn <= 0 || pn > 65535 {
		return "", "", fmt.Errorf("invalid port")
	}

	// 1. Manifest network_domains allowlist check.
	if !domainAllowed(p.allowedDomains, host) {
		return "", "", fmt.Errorf("域名 %q 不在插件 manifest network_domains 白名单内", host)
	}

	// 2. Canonical delivery.Guard URL + IP/IMDS/CGNAT/DNS-rebinding protection.
	if err := p.guard.ValidateHTTPURL(targetURL); err != nil {
		return "", "", err
	}

	var ips []net.IPAddr
	if literal := net.ParseIP(host); literal != nil {
		ips = []net.IPAddr{{IP: literal}}
	} else {
		resolved, rErr := net.DefaultResolver.LookupIPAddr(ctx, host)
		if rErr != nil || len(resolved) == 0 {
			return "", "", fmt.Errorf("DNS 解析失败: %s", host)
		}
		ips = resolved
	}

	var chosen string
	for _, entry := range ips {
		if entry.IP == nil {
			continue
		}
		if err := p.guard.CheckIP(host, entry.IP); err != nil {
			return "", "", err
		}
		if chosen == "" {
			chosen = entry.IP.String()
		}
	}
	if chosen == "" {
		return "", "", fmt.Errorf("未解析到可用目标 IP")
	}
	return chosen, port, nil
}

func domainAllowed(allowlist []string, host string) bool {
	for _, raw := range allowlist {
		pat := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if pat == "" {
			continue
		}
		if pat == "*" || pat == host {
			return true
		}
		if strings.HasPrefix(pat, "*.") && strings.HasSuffix(host, pat[1:]) && len(host) > len(pat)-1 {
			return true
		}
	}
	return false
}
