package bot

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"yijie/internal/delivery"
)

// dialWebSocket establishes a ws/wss client connection through delivery.Guard so SSRF rules
// and configured outbound proxies apply uniformly to Feishu/DingTalk stream connections.
func dialWebSocket(ctx context.Context, guard *delivery.Guard, rawURL string, headers http.Header) (*websocket.Conn, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid websocket URL: %w", err)
	}
	httpCheckURL := *u
	switch strings.ToLower(u.Scheme) {
	case "ws":
		httpCheckURL.Scheme = "http"
	case "wss":
		httpCheckURL.Scheme = "https"
	default:
		return nil, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}
	if guard != nil {
		if err := guard.ValidateHTTPURL(httpCheckURL.String()); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSSRFBlocked, err)
		}
	}

	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "wss") {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)

	conn, err := dialGuardedTCP(ctx, guard, addr, &httpCheckURL)
	if err != nil {
		return nil, err
	}

	if strings.EqualFold(u.Scheme, "wss") {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tlsConn
	}

	origin := httpCheckURL.Scheme + "://" + u.Host
	wsCfg, err := websocket.NewConfig(rawURL, origin)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if headers != nil {
		for k, vals := range headers {
			for _, v := range vals {
				wsCfg.Header.Add(k, v)
			}
		}
	}
	wsConn, err := websocket.NewClient(wsCfg, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return wsConn, nil
}

func dialGuardedTCP(ctx context.Context, guard *delivery.Guard, targetAddr string, httpCheckURL *url.URL) (net.Conn, error) {
	if guard == nil {
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", targetAddr)
	}
	httpCli := guard.HTTPClient(0)
	tr, ok := httpCli.Transport.(*http.Transport)
	if !ok {
		return guard.SafeDialContext(ctx, "tcp", targetAddr)
	}

	// Check whether HTTP proxy (not SOCKS5) is configured via Transport.Proxy.
	if tr.Proxy != nil {
		req := &http.Request{URL: httpCheckURL}
		if proxyURL, err := tr.Proxy(req); err == nil && proxyURL != nil {
			pHost := proxyURL.Host
			if pHost != "" {
				rawConn, dErr := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", pHost)
				if dErr != nil {
					return nil, dErr
				}
				connectReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", targetAddr, targetAddr)
				if _, wErr := rawConn.Write([]byte(connectReq)); wErr != nil {
					_ = rawConn.Close()
					return nil, wErr
				}
				resp, rErr := http.ReadResponse(bufio.NewReader(rawConn), &http.Request{Method: http.MethodConnect})
				if rErr != nil {
					_ = rawConn.Close()
					return nil, rErr
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					_ = rawConn.Close()
					return nil, fmt.Errorf("http proxy CONNECT failed: status %d", resp.StatusCode)
				}
				return rawConn, nil
			}
		}
	}

	if tr.DialContext != nil {
		return tr.DialContext(ctx, "tcp", targetAddr)
	}
	return guard.SafeDialContext(ctx, "tcp", targetAddr)
}

var errWSDisconnected = errors.New("websocket disconnected")
