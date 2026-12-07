package livetv

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/telemetry"
)

const maxPlaylistBytes = 16 * 1024 * 1024

type LiveSource struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	SourceType          string `json:"source_type"` // url, file, inline
	URL                 string `json:"url,omitempty"`
	Content             string `json:"content,omitempty"`
	EPGURL              string `json:"epg_url,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	RefreshIntervalMins int    `json:"refresh_interval_mins"`
	ProxyMode           string `json:"proxy_mode"` // redirect, proxy
	Enabled             bool   `json:"enabled"`
	ChannelCount        int    `json:"channel_count"`
	LastSyncAt          string `json:"last_sync_at,omitempty"`
	LastStatus          string `json:"last_status"`
	LastError           string `json:"last_error,omitempty"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

type LiveChannel struct {
	ID            string            `json:"id"`
	SourceID      string            `json:"source_id"`
	SourceName    string            `json:"source_name,omitempty"`
	Name          string            `json:"name"`
	GroupTitle    string            `json:"group_title"`
	ChannelNumber string            `json:"channel_number,omitempty"`
	TVGID         string            `json:"tvg_id,omitempty"`
	TVGName       string            `json:"tvg_name,omitempty"`
	LogoURL       string            `json:"logo_url,omitempty"`
	StreamURL     string            `json:"stream_url"`
	Headers       map[string]string `json:"headers,omitempty"`
	SortOrder     int               `json:"sort_order"`
	Enabled       bool              `json:"enabled"`
	CreatedAt     string            `json:"created_at"`
	UpdatedAt     string            `json:"updated_at"`
}

type SourceInput struct {
	Name                string `json:"name"`
	SourceType          string `json:"source_type"`
	URL                 string `json:"url"`
	Content             string `json:"content"`
	EPGURL              string `json:"epg_url"`
	UserAgent           string `json:"user_agent"`
	RefreshIntervalMins *int   `json:"refresh_interval_mins"`
	ProxyMode           string `json:"proxy_mode"`
	Enabled             *bool  `json:"enabled"`
	AutoSync            *bool  `json:"auto_sync"`
}

type SyncResult struct {
	SourceID string `json:"source_id"`
	Total    int    `json:"total"`
	Added    int    `json:"added"`
	Updated  int    `json:"updated"`
	Removed  int    `json:"removed"`
	EPGURL   string `json:"epg_url,omitempty"`
}

type ChannelFilter struct {
	SourceID    string
	GroupTitle  string
	Query       string
	OnlyEnabled bool
	Limit       int
	Offset      int
}

type ChannelPatch struct {
	Name          *string `json:"name"`
	GroupTitle    *string `json:"group_title"`
	ChannelNumber *string `json:"channel_number"`
	LogoURL       *string `json:"logo_url"`
	StreamURL     *string `json:"stream_url"`
	Enabled       *bool   `json:"enabled"`
}

type Service struct {
	db        *sql.DB
	cfg       *config.Manager
	events    *telemetry.EventStore
	fetchCli  *http.Client
	streamCli *http.Client

	syncMu  sync.Mutex
	syncing map[string]bool
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore) *Service {
	s := &Service{
		db:      db,
		cfg:     cfg,
		events:  events,
		syncing: make(map[string]bool),
	}
	proxyFn := func() string {
		if cfg == nil {
			return ""
		}
		return cfg.Get().ScrapeProxyURL
	}
	allowedLANFn := func() []string {
		if cfg == nil {
			return nil
		}
		return cfg.Get().AllowedLANHosts
	}
	s.fetchCli = newProxyClient(30*time.Second, proxyFn, allowedLANFn)
	s.streamCli = newProxyClient(0, proxyFn, allowedLANFn)
	return s
}

func (s *Service) allowedLAN() []string {
	if s == nil || s.cfg == nil {
		return nil
	}
	return s.cfg.Get().AllowedLANHosts
}

func (s *Service) mediaDirs() []string {
	if s == nil || s.cfg == nil {
		return nil
	}
	return s.cfg.Get().MediaDirs
}

func isCGNAT(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
	}
	return false
}

func checkRemoteIP(host string, ip net.IP, allowedLAN []string) error {
	if ip == nil {
		return errors.New("无效的目标 IP")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return errors.New("禁止访问链路本地或保留地址")
	}
	if isCGNAT(ip) {
		return errors.New("禁止访问 CGNAT 保留地址 (SSRF 防护)")
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		if hostInAllowlist(host, allowedLAN) || hostInAllowlist(ip.String(), allowedLAN) || ipInAllowedCIDR(ip, allowedLAN) {
			return nil
		}
		return errors.New("禁止访问未授权的私网或回环地址 (SSRF 防护)")
	}
	return nil
}

func hostInAllowlist(host string, allowlist []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, a := range allowlist {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if a == h || (strings.HasPrefix(a, "*.") && strings.HasSuffix(h, a[1:])) {
			return true
		}
	}
	return false
}

func ipInAllowedCIDR(ip net.IP, allowlist []string) bool {
	for _, a := range allowlist {
		if strings.Contains(a, "/") {
			if _, cidr, err := net.ParseCIDR(strings.TrimSpace(a)); err == nil && cidr.Contains(ip) {
				return true
			}
		}
	}
	return false
}

func newProxyClient(timeout time.Duration, proxyURLFn func() string, allowedLANFn func() []string) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	safeDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var allowed []string
		if allowedLANFn != nil {
			allowed = allowedLANFn()
		}
		if ip := net.ParseIP(host); ip != nil {
			if err := checkRemoteIP(host, ip, allowed); err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("DNS 解析失败: %s", host)
		}
		for _, ipa := range ips {
			if err := checkRemoteIP(host, ipa.IP, allowed); err != nil {
				return nil, err
			}
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if proxyURLFn != nil {
				if raw := strings.TrimSpace(proxyURLFn()); raw != "" {
					if u, err := url.Parse(raw); err == nil {
						sc := strings.ToLower(u.Scheme)
						if sc == "socks5" || sc == "socks5h" {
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
			return safeDial(ctx, network, addr)
		},
		Proxy: func(req *http.Request) (*url.URL, error) {
			if proxyURLFn != nil {
				if raw := strings.TrimSpace(proxyURLFn()); raw != "" {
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
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			var allowed []string
			if allowedLANFn != nil {
				allowed = allowedLANFn()
			}
			if err := validateHTTPURL(req.URL.String(), allowed); err != nil {
				return err
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Cookie")
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
}

func validateHTTPURL(rawURL string, allowedLAN []string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return errors.New("无效的 URL")
	}
	sc := strings.ToLower(u.Scheme)
	if (sc != "http" && sc != "https") || u.Host == "" {
		return errors.New("必须为有效的 http/https URL")
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if h == "169.254.169.254" || h == "metadata.google.internal" || h == "metadata.goog" {
		return errors.New("禁止访问云元数据端点")
	}
	if ip := net.ParseIP(h); ip != nil {
		return checkRemoteIP(h, ip, allowedLAN)
	}
	if (h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal")) && !hostInAllowlist(h, allowedLAN) {
		return errors.New("禁止访问未授权的本地或内网域名")
	}
	return nil
}

func validatePlaylistLocation(sourceType, rawURL string, mediaDirs, allowedLAN []string) error {
	switch sourceType {
	case "url":
		if err := validateHTTPURL(rawURL, allowedLAN); err != nil {
			return err
		}
	case "file":
		clean := filepath.Clean(strings.TrimSpace(rawURL))
		if !filepath.IsAbs(clean) || strings.Contains(rawURL, "..") {
			return errors.New("本地直播源路径必须为无穿越绝对路径")
		}
		if len(mediaDirs) > 0 {
			inside := false
			for _, dir := range mediaDirs {
				base := filepath.Clean(strings.TrimSpace(dir))
				if base == "" {
					continue
				}
				rel, err := filepath.Rel(base, clean)
				if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					inside = true
					break
				}
			}
			if !inside {
				return errors.New("本地直播源文件必须位于已配置的媒体目录白名单内")
			}
		}
		if _, err := os.Stat(clean); err != nil {
			return fmt.Errorf("无法访问本地直播源文件 %s: %w", clean, err)
		}
	case "inline":
	default:
		return fmt.Errorf("不支持的直播源类型: %s", sourceType)
	}
	return nil
}

func validateStreamURL(raw string, allowedLAN []string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("无效的直播流地址")
	}
	sc := strings.ToLower(u.Scheme)
	switch sc {
	case "http", "https", "rtmp", "rtsp", "rtp", "udp":
	default:
		return fmt.Errorf("不支持的流协议: %s", u.Scheme)
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if h == "169.254.169.254" || h == "metadata.google.internal" || h == "metadata.goog" {
		return errors.New("禁止访问云元数据端点")
	}
	if ip := net.ParseIP(h); ip != nil {
		return checkRemoteIP(h, ip, allowedLAN)
	}
	if (h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal")) && !hostInAllowlist(h, allowedLAN) {
		return errors.New("禁止访问未授权的本地或内网域名")
	}
	return nil
}

func (s *Service) CreateSource(ctx context.Context, in SourceInput) (*LiveSource, *SyncResult, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, nil, errors.New("直播源名称不能为空")
	}
	st := strings.ToLower(strings.TrimSpace(in.SourceType))
	if st == "" {
		if strings.TrimSpace(in.URL) != "" {
			st = "url"
		} else if strings.TrimSpace(in.Content) != "" {
			st = "inline"
		} else {
			st = "url"
		}
	}
	rawURL := strings.TrimSpace(in.URL)
	if st == "file" {
		rawURL = filepath.Clean(rawURL)
	}
	if err := validatePlaylistLocation(st, rawURL, s.mediaDirs(), s.allowedLAN()); err != nil {
		return nil, nil, err
	}
	epgURL := strings.TrimSpace(in.EPGURL)
	if epgURL != "" {
		if err := validateHTTPURL(epgURL, s.allowedLAN()); err != nil {
			return nil, nil, fmt.Errorf("无效 EPG 地址: %w", err)
		}
	}
	if st == "inline" && strings.TrimSpace(in.Content) == "" {
		return nil, nil, errors.New("请提供 M3U 或 TXT 直播源文本内容")
	}
	pm := strings.ToLower(strings.TrimSpace(in.ProxyMode))
	if pm != "proxy" {
		pm = "redirect"
	}
	refreshMins := 360
	if st == "inline" {
		refreshMins = 0
	}
	if in.RefreshIntervalMins != nil {
		refreshMins = *in.RefreshIntervalMins
		if refreshMins < 0 {
			refreshMins = 0
		}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	id := crypto.RandomGUID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO live_sources(id, name, source_type, url, content, epg_url, user_agent, refresh_interval_mins, proxy_mode, enabled, channel_count, last_sync_at, last_status, last_error, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', 'idle', '', ?, ?)
	`, id, name, st, rawURL, in.Content, epgURL, strings.TrimSpace(in.UserAgent), refreshMins, pm, boolToInt(enabled), now, now)
	if err != nil {
		return nil, nil, err
	}

	var syncRes *SyncResult
	var syncErr error
	if in.AutoSync == nil || *in.AutoSync {
		syncRes, syncErr = s.SyncSource(ctx, id)
	}
	src, gErr := s.GetSource(ctx, id)
	if gErr != nil {
		return nil, syncRes, gErr
	}
	return src, syncRes, syncErr
}

func (s *Service) UpdateSource(ctx context.Context, id string, in SourceInput) (*LiveSource, error) {
	cur, err := s.GetSource(ctx, id)
	if err != nil {
		return nil, errors.New("直播源不存在")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = cur.Name
	}
	st := strings.ToLower(strings.TrimSpace(in.SourceType))
	if st == "" {
		st = cur.SourceType
	}
	rawURL := strings.TrimSpace(in.URL)
	if st != "inline" && rawURL == "" {
		rawURL = cur.URL
	}
	if st == "file" {
		rawURL = filepath.Clean(rawURL)
	}
	if err := validatePlaylistLocation(st, rawURL, s.mediaDirs(), s.allowedLAN()); err != nil {
		return nil, err
	}
	epgURL := strings.TrimSpace(in.EPGURL)
	if epgURL != "" {
		if err := validateHTTPURL(epgURL, s.allowedLAN()); err != nil {
			return nil, fmt.Errorf("无效 EPG 地址: %w", err)
		}
	}
	content := in.Content
	if st == "inline" && strings.TrimSpace(content) == "" {
		content = cur.Content
	}
	if st == "inline" && strings.TrimSpace(content) == "" {
		return nil, errors.New("请提供 M3U 或 TXT 直播源文本内容")
	}
	pm := strings.ToLower(strings.TrimSpace(in.ProxyMode))
	if pm == "" {
		pm = cur.ProxyMode
	}
	if pm != "proxy" {
		pm = "redirect"
	}
	refreshMins := cur.RefreshIntervalMins
	if in.RefreshIntervalMins != nil {
		refreshMins = *in.RefreshIntervalMins
		if refreshMins < 0 {
			refreshMins = 0
		}
	}
	enabled := cur.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE live_sources
		SET name = ?, source_type = ?, url = ?, content = ?, epg_url = ?, user_agent = ?, refresh_interval_mins = ?, proxy_mode = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, name, st, rawURL, content, epgURL, strings.TrimSpace(in.UserAgent), refreshMins, pm, boolToInt(enabled), now, id)
	if err != nil {
		return nil, err
	}
	return s.GetSource(ctx, id)
}

func (s *Service) DeleteSource(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM live_sources WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("直播源不存在")
	}
	return nil
}

func (s *Service) ListSources(ctx context.Context) ([]LiveSource, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, source_type, url, content, epg_url, user_agent, refresh_interval_mins, proxy_mode, enabled, channel_count, last_sync_at, last_status, last_error, created_at, updated_at
		FROM live_sources ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LiveSource, 0)
	for rows.Next() {
		var src LiveSource
		var en int
		if err := rows.Scan(&src.ID, &src.Name, &src.SourceType, &src.URL, &src.Content, &src.EPGURL, &src.UserAgent, &src.RefreshIntervalMins, &src.ProxyMode, &en, &src.ChannelCount, &src.LastSyncAt, &src.LastStatus, &src.LastError, &src.CreatedAt, &src.UpdatedAt); err == nil {
			src.Enabled = en != 0
			out = append(out, src)
		}
	}
	return out, rows.Err()
}

func (s *Service) GetSource(ctx context.Context, id string) (*LiveSource, error) {
	var src LiveSource
	var en int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, source_type, url, content, epg_url, user_agent, refresh_interval_mins, proxy_mode, enabled, channel_count, last_sync_at, last_status, last_error, created_at, updated_at
		FROM live_sources WHERE id = ?
	`, id).Scan(&src.ID, &src.Name, &src.SourceType, &src.URL, &src.Content, &src.EPGURL, &src.UserAgent, &src.RefreshIntervalMins, &src.ProxyMode, &en, &src.ChannelCount, &src.LastSyncAt, &src.LastStatus, &src.LastError, &src.CreatedAt, &src.UpdatedAt)
	if err != nil {
		return nil, err
	}
	src.Enabled = en != 0
	return &src, nil
}

func (s *Service) SyncSource(ctx context.Context, id string) (*SyncResult, error) {
	src, err := s.GetSource(ctx, id)
	if err != nil {
		return nil, errors.New("直播源不存在")
	}

	s.syncMu.Lock()
	if s.syncing[id] {
		s.syncMu.Unlock()
		return nil, errors.New("该直播源正在同步中")
	}
	s.syncing[id] = true
	s.syncMu.Unlock()
	defer func() {
		s.syncMu.Lock()
		delete(s.syncing, id)
		s.syncMu.Unlock()
	}()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE live_sources SET last_status = 'syncing', updated_at = ? WHERE id = ?`, now, id)

	recordFail := func(e error) (*SyncResult, error) {
		msg := telemetry.RedactSensitive(e.Error())
		_, _ = s.db.ExecContext(ctx, `UPDATE live_sources SET last_status = 'failed', last_error = ?, last_sync_at = ?, updated_at = ? WHERE id = ?`,
			msg, now, now, id)
		return nil, e
	}

	rawText, err := s.loadSourcePayload(ctx, src)
	if err != nil {
		return recordFail(err)
	}
	parsed := ParsePlaylist(rawText)
	if len(parsed.Channels) == 0 {
		return recordFail(errors.New("未能从直播源解析出有效电视频道"))
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return recordFail(err)
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	existingEnabled := make(map[string]int)
	if eRows, qErr := tx.QueryContext(ctx, `SELECT id, enabled FROM live_channels WHERE source_id = ?`, id); qErr == nil {
		for eRows.Next() {
			var cid string
			var cen int
			if eRows.Scan(&cid, &cen) == nil {
				existingEnabled[cid] = cen
			}
		}
		_ = eRows.Close()
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM live_channels WHERE source_id = ?`, id); err != nil {
		return recordFail(err)
	}

	added, updated := 0, 0
	newIDs := make(map[string]bool, len(parsed.Channels))
	for i, ch := range parsed.Channels {
		cid := crypto.StableGUID("livechannel", id+":"+ch.Name+":"+ch.StreamURL)
		if newIDs[cid] {
			continue
		}
		newIDs[cid] = true
		enVal := 1
		if prevEn, existed := existingEnabled[cid]; existed {
			enVal = prevEn
			updated++
		} else {
			added++
		}
		hdrJSON := "{}"
		if len(ch.Headers) > 0 {
			if b, mErr := json.Marshal(ch.Headers); mErr == nil {
				hdrJSON = string(b)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO live_channels(id, source_id, name, group_title, channel_number, tvg_id, tvg_name, logo_url, stream_url, headers_json, sort_order, enabled, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, cid, id, ch.Name, ch.GroupTitle, ch.ChannelNumber, ch.TVGID, ch.TVGName, ch.LogoURL, ch.StreamURL, hdrJSON, i+1, enVal, now, now); err != nil {
			return recordFail(err)
		}
	}

	removed := 0
	for oldID := range existingEnabled {
		if !newIDs[oldID] {
			removed++
		}
	}

	epgURL := src.EPGURL
	if epgURL == "" && parsed.EPGURL != "" {
		epgURL = parsed.EPGURL
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE live_sources
		SET channel_count = ?, epg_url = ?, last_sync_at = ?, last_status = 'ok', last_error = '', updated_at = ?
		WHERE id = ?
	`, len(newIDs), epgURL, now, now, id); err != nil {
		return recordFail(err)
	}

	if err := tx.Commit(); err != nil {
		return recordFail(err)
	}
	tx = nil

	if s.events != nil {
		s.events.RecordEvent(ctx, "livetv_synced", map[string]any{
			"source_id": id,
			"name":      src.Name,
			"total":     len(newIDs),
			"added":     added,
			"removed":   removed,
		})
	}
	return &SyncResult{
		SourceID: id,
		Total:    len(newIDs),
		Added:    added,
		Updated:  updated,
		Removed:  removed,
		EPGURL:   epgURL,
	}, nil
}

func (s *Service) loadSourcePayload(ctx context.Context, src *LiveSource) (string, error) {
	switch src.SourceType {
	case "inline":
		return src.Content, nil
	case "file":
		b, err := os.ReadFile(src.URL)
		if err != nil {
			return "", fmt.Errorf("读取本地直播源文件失败: %w", err)
		}
		if len(b) > maxPlaylistBytes {
			return "", errors.New("本地直播源文件超过 16MB 限制")
		}
		return string(b), nil
	case "url":
		if err := validatePlaylistLocation("url", src.URL, s.mediaDirs(), s.allowedLAN()); err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
		if err != nil {
			return "", err
		}
		ua := strings.TrimSpace(src.UserAgent)
		if ua == "" {
			ua = "YiJie-LiveTV/1.0"
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "*/*")
		resp, err := s.fetchCli.Do(req)
		if err != nil {
			return "", fmt.Errorf("拉取直播源失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("拉取直播源返回 HTTP %d", resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylistBytes))
		if err != nil {
			return "", fmt.Errorf("读取直播源响应失败: %w", err)
		}
		return string(b), nil
	default:
		return "", fmt.Errorf("未知直播源类型: %s", src.SourceType)
	}
}

// RunScheduledSyncs refreshes enabled URL/file live sources whose refresh interval has elapsed.
func (s *Service) RunScheduledSyncs(ctx context.Context, now time.Time) int {
	sources, err := s.ListSources(ctx)
	if err != nil {
		return 0
	}
	ran := 0
	for _, src := range sources {
		if ctx.Err() != nil {
			break
		}
		if !src.Enabled || src.SourceType == "inline" || src.RefreshIntervalMins <= 0 {
			continue
		}
		if src.LastSyncAt != "" {
			if last, pErr := time.Parse(time.RFC3339Nano, src.LastSyncAt); pErr == nil {
				if now.Sub(last) < time.Duration(src.RefreshIntervalMins)*time.Minute {
					continue
				}
			}
		}
		if _, err := s.SyncSource(ctx, src.ID); err == nil {
			ran++
		}
	}
	return ran
}

func (s *Service) ListChannels(ctx context.Context, f ChannelFilter) ([]LiveChannel, int, error) {
	where := []string{"1=1"}
	args := []any{}
	if strings.TrimSpace(f.SourceID) != "" {
		where = append(where, "c.source_id = ?")
		args = append(args, strings.TrimSpace(f.SourceID))
	}
	if strings.TrimSpace(f.GroupTitle) != "" {
		where = append(where, "c.group_title = ?")
		args = append(args, strings.TrimSpace(f.GroupTitle))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		where = append(where, "(c.name LIKE ? OR c.channel_number LIKE ? OR c.group_title LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	if f.OnlyEnabled {
		where = append(where, "c.enabled = 1 AND s.enabled = 1")
	}
	whereSQL := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.source_id, s.name, c.name, c.group_title, c.channel_number, c.tvg_id, c.tvg_name, c.logo_url, c.stream_url, c.headers_json, c.sort_order, c.enabled, c.created_at, c.updated_at
		FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE `+whereSQL+`
		ORDER BY s.created_at ASC, c.sort_order ASC, c.name ASC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]LiveChannel, 0)
	for rows.Next() {
		var ch LiveChannel
		var hdrRaw string
		var en int
		if err := rows.Scan(&ch.ID, &ch.SourceID, &ch.SourceName, &ch.Name, &ch.GroupTitle, &ch.ChannelNumber, &ch.TVGID, &ch.TVGName, &ch.LogoURL, &ch.StreamURL, &hdrRaw, &ch.SortOrder, &en, &ch.CreatedAt, &ch.UpdatedAt); err == nil {
			ch.Enabled = en != 0
			_ = json.Unmarshal([]byte(hdrRaw), &ch.Headers)
			out = append(out, ch)
		}
	}
	return out, total, rows.Err()
}

func (s *Service) ListGroups(ctx context.Context, sourceID string) ([]string, error) {
	where := "1=1"
	var args []any
	if strings.TrimSpace(sourceID) != "" {
		where = "source_id = ?"
		args = append(args, strings.TrimSpace(sourceID))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT group_title FROM live_channels WHERE `+where+` ORDER BY group_title ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var g string
		if rows.Scan(&g) == nil && g != "" {
			out = append(out, g)
		}
	}
	return out, rows.Err()
}

func (s *Service) CountEnabledChannels(ctx context.Context) int {
	var n int
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE c.enabled = 1 AND s.enabled = 1
	`).Scan(&n)
	return n
}

func (s *Service) GetChannel(ctx context.Context, id string) (*LiveChannel, error) {
	var ch LiveChannel
	var hdrRaw string
	var en int
	err := s.db.QueryRowContext(ctx, `
		SELECT c.id, c.source_id, s.name, c.name, c.group_title, c.channel_number, c.tvg_id, c.tvg_name, c.logo_url, c.stream_url, c.headers_json, c.sort_order, c.enabled, c.created_at, c.updated_at
		FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE c.id = ?
	`, id).Scan(&ch.ID, &ch.SourceID, &ch.SourceName, &ch.Name, &ch.GroupTitle, &ch.ChannelNumber, &ch.TVGID, &ch.TVGName, &ch.LogoURL, &ch.StreamURL, &hdrRaw, &ch.SortOrder, &en, &ch.CreatedAt, &ch.UpdatedAt)
	if err != nil {
		return nil, err
	}
	ch.Enabled = en != 0
	_ = json.Unmarshal([]byte(hdrRaw), &ch.Headers)
	return &ch, nil
}

func (s *Service) UpdateChannel(ctx context.Context, id string, p ChannelPatch) (*LiveChannel, error) {
	cur, err := s.GetChannel(ctx, id)
	if err != nil {
		return nil, errors.New("频道不存在")
	}
	if p.Name != nil && strings.TrimSpace(*p.Name) != "" {
		cur.Name = strings.TrimSpace(*p.Name)
	}
	if p.GroupTitle != nil {
		g := strings.TrimSpace(*p.GroupTitle)
		if g == "" {
			g = "未分组"
		}
		cur.GroupTitle = g
	}
	if p.ChannelNumber != nil {
		cur.ChannelNumber = strings.TrimSpace(*p.ChannelNumber)
	}
	if p.LogoURL != nil {
		cur.LogoURL = strings.TrimSpace(*p.LogoURL)
	}
	if p.StreamURL != nil && strings.TrimSpace(*p.StreamURL) != "" {
		u := strings.TrimSpace(*p.StreamURL)
		if err := validateStreamURL(u, s.allowedLAN()); err != nil {
			return nil, err
		}
		cur.StreamURL = u
	}
	if p.Enabled != nil {
		cur.Enabled = *p.Enabled
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE live_channels
		SET name = ?, group_title = ?, channel_number = ?, logo_url = ?, stream_url = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, cur.Name, cur.GroupTitle, cur.ChannelNumber, cur.LogoURL, cur.StreamURL, boolToInt(cur.Enabled), now, id)
	if err != nil {
		return nil, err
	}
	return s.GetChannel(ctx, id)
}

func (s *Service) BatchSetChannelsEnabled(ctx context.Context, ids []string, enabled bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	ph := make([]string, len(ids))
	args := make([]any, 0, len(ids)+2)
	args = append(args, boolToInt(enabled), time.Now().UTC().Format(time.RFC3339Nano))
	for i, id := range ids {
		ph[i] = "?"
		args = append(args, strings.TrimSpace(id))
	}
	res, err := s.db.ExecContext(ctx, `UPDATE live_channels SET enabled = ?, updated_at = ? WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Service) DeleteChannel(ctx context.Context, id string) error {
	var sourceID string
	_ = s.db.QueryRowContext(ctx, `SELECT source_id FROM live_channels WHERE id = ?`, id).Scan(&sourceID)
	res, err := s.db.ExecContext(ctx, `DELETE FROM live_channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("频道不存在")
	}
	if sourceID != "" {
		_, _ = s.db.ExecContext(ctx, `UPDATE live_sources SET channel_count = (SELECT COUNT(*) FROM live_channels WHERE source_id = ?) WHERE id = ?`, sourceID, sourceID)
	}
	return nil
}

func (s *Service) ExportM3U(ctx context.Context, sourceID, group string, onlyEnabled bool) (string, error) {
	channels, _, err := s.ListChannels(ctx, ChannelFilter{
		SourceID:    sourceID,
		GroupTitle:  group,
		OnlyEnabled: onlyEnabled,
		Limit:       500,
		Offset:      0,
	})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, ch := range channels {
		b.WriteString(fmt.Sprintf(`#EXTINF:-1 tvg-id="%s" tvg-name="%s" tvg-logo="%s" tvg-chno="%s" group-title="%s",%s`,
			escAttr(ch.TVGID), escAttr(firstNonEmpty(ch.TVGName, ch.Name)), escAttr(ch.LogoURL), escAttr(ch.ChannelNumber), escAttr(ch.GroupTitle), ch.Name))
		b.WriteByte('\n')
		b.WriteString(ch.StreamURL)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// StreamChannel delivers a live TV channel stream via 302 redirect or HTTP proxy based on source configuration.
func (s *Service) StreamChannel(ctx context.Context, w http.ResponseWriter, r *http.Request, channelID string) error {
	var streamURL, hdrRaw, proxyMode, srcUA string
	var chEn, srcEn int
	err := s.db.QueryRowContext(ctx, `
		SELECT c.stream_url, c.headers_json, c.enabled, s.proxy_mode, s.user_agent, s.enabled
		FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE c.id = ?
	`, channelID).Scan(&streamURL, &hdrRaw, &chEn, &proxyMode, &srcUA, &srcEn)
	if err != nil {
		return err
	}
	if chEn == 0 || srcEn == 0 {
		return errors.New("频道或所属直播源已停用")
	}
	if err := validateStreamURL(streamURL, s.allowedLAN()); err != nil {
		return err
	}

	if proxyMode != "proxy" || (!strings.HasPrefix(strings.ToLower(streamURL), "http://") && !strings.HasPrefix(strings.ToLower(streamURL), "https://")) {
		http.Redirect(w, r, streamURL, http.StatusFound)
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, r.Method, streamURL, nil)
	if err != nil {
		return err
	}
	var hdrs map[string]string
	_ = json.Unmarshal([]byte(hdrRaw), &hdrs)
	if srcUA != "" {
		req.Header.Set("User-Agent", srcUA)
	}
	for k, v := range hdrs {
		lk := strings.ToLower(k)
		if lk == "user-agent" || lk == "referer" || lk == "cookie" {
			req.Header.Set(k, v)
		}
	}

	resp, err := s.streamCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	isM3U8 := strings.Contains(strings.ToLower(ct), "mpegurl") || strings.Contains(strings.ToLower(streamURL), ".m3u8")
	if isM3U8 && resp.StatusCode < 400 && r.Method != http.MethodHead {
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if rErr != nil {
			return rErr
		}
		rewritten := rewriteM3U8RelativeURLs(body, resp.Request.URL)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(rewritten)
		return nil
	}

	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return nil
	}
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return wErr
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if rErr != nil {
			if rErr == io.EOF {
				return nil
			}
			return rErr
		}
	}
}

func rewriteM3U8RelativeURLs(raw []byte, base *url.URL) []byte {
	if base == nil {
		return raw
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if u, err := url.Parse(trimmed); err == nil && !u.IsAbs() {
				line = base.ResolveReference(u).String()
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func escAttr(s string) string {
	return strings.ReplaceAll(s, `"`, `'`)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
