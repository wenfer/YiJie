package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/delivery"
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
	db     *sql.DB
	cfg    *config.Manager
	events *telemetry.EventStore

	delMu    sync.RWMutex
	delivery *delivery.Engine
	guard    *delivery.Guard
	fetchCli *http.Client

	syncMu  sync.Mutex
	syncing map[string]bool
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore) *Service {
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
	guard := delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: allowedLANFn,
		ProxyURL:        proxyFn,
	})
	defaultEng := delivery.NewEngine(delivery.Options{
		DB:    db,
		Guard: guard,
	})
	return &Service{
		db:       db,
		cfg:      cfg,
		events:   events,
		delivery: defaultEng,
		guard:    guard,
		fetchCli: guard.HTTPClient(30 * time.Second),
		syncing:  make(map[string]bool),
	}
}

// SetDeliveryEngine wires the shared Unified Delivery Engine and its canonical SSRF guard into LiveTV.
func (s *Service) SetDeliveryEngine(eng *delivery.Engine) {
	if s == nil || eng == nil {
		return
	}
	g := eng.Guard()
	s.delMu.Lock()
	s.delivery = eng
	if g != nil {
		s.guard = g
		s.fetchCli = g.HTTPClient(30 * time.Second)
	}
	s.delMu.Unlock()
}

func (s *Service) deliveryComponents() (*delivery.Engine, *delivery.Guard, *http.Client) {
	s.delMu.RLock()
	eng, g, cli := s.delivery, s.guard, s.fetchCli
	s.delMu.RUnlock()
	return eng, g, cli
}

func (s *Service) mediaDirs() []string {
	if s == nil || s.cfg == nil {
		return nil
	}
	return s.cfg.Get().MediaDirs
}

func (s *Service) validatePlaylistLocation(sourceType, rawURL string) error {
	_, g, _ := s.deliveryComponents()
	switch sourceType {
	case "url":
		if err := g.ValidateHTTPURL(rawURL); err != nil {
			return err
		}
	case "file":
		clean := filepath.Clean(strings.TrimSpace(rawURL))
		if !filepath.IsAbs(clean) || strings.Contains(rawURL, "..") {
			return errors.New("本地直播源路径必须为无穿越绝对路径")
		}
		mediaDirs := s.mediaDirs()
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
	if err := s.validatePlaylistLocation(st, rawURL); err != nil {
		return nil, nil, err
	}
	_, guard, _ := s.deliveryComponents()
	epgURL := strings.TrimSpace(in.EPGURL)
	if epgURL != "" {
		if err := guard.ValidateHTTPURL(epgURL); err != nil {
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
	if err := s.validatePlaylistLocation(st, rawURL); err != nil {
		return nil, err
	}
	_, guard, _ := s.deliveryComponents()
	epgURL := strings.TrimSpace(in.EPGURL)
	if epgURL != "" {
		if err := guard.ValidateHTTPURL(epgURL); err != nil {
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
		if err := s.validatePlaylistLocation("url", src.URL); err != nil {
			return "", err
		}
		_, _, fetchCli := s.deliveryComponents()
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
		resp, err := fetchCli.Do(req)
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
		_, guard, _ := s.deliveryComponents()
		if err := guard.ValidateStreamURL(u); err != nil {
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

// StreamChannel delivers a live TV channel stream via the Unified Delivery Engine (302 redirect or HTTP proxy).
func (s *Service) StreamChannel(ctx context.Context, w http.ResponseWriter, r *http.Request, channelID string) error {
	return s.streamChannel(ctx, w, r, channelID, "", false)
}

// StreamChannelProxy delivers a live TV channel stream forced through the Delivery Engine HTTP proxy,
// avoiding browser CORS blocks, rewriting relative HLS playlists, enforcing SSRF guard, and recording traces.
func (s *Service) StreamChannelProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, channelID, clientName string) error {
	return s.streamChannel(ctx, w, r, channelID, clientName, true)
}

func (s *Service) streamChannel(ctx context.Context, w http.ResponseWriter, r *http.Request, channelID, clientName string, forceProxy bool) error {
	var sourceID, streamURL, hdrRaw, proxyMode, srcUA string
	var chEn, srcEn int
	err := s.db.QueryRowContext(ctx, `
		SELECT c.source_id, c.stream_url, c.headers_json, c.enabled, s.proxy_mode, s.user_agent, s.enabled
		FROM live_channels c
		JOIN live_sources s ON s.id = c.source_id
		WHERE c.id = ?
	`, channelID).Scan(&sourceID, &streamURL, &hdrRaw, &chEn, &proxyMode, &srcUA, &srcEn)
	if err != nil {
		return err
	}
	if chEn == 0 || srcEn == 0 {
		return errors.New("频道或所属直播源已停用")
	}

	effectiveMode := proxyMode
	if forceProxy {
		effectiveMode = delivery.ModeProxy
	}

	var headers map[string]string
	if forceProxy || strings.EqualFold(strings.TrimSpace(effectiveMode), delivery.ModeProxy) {
		headers = make(map[string]string)
		if strings.TrimSpace(srcUA) != "" {
			headers["User-Agent"] = strings.TrimSpace(srcUA)
		}
		var chHdrs map[string]string
		_ = json.Unmarshal([]byte(hdrRaw), &chHdrs)
		for k, v := range chHdrs {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "user-agent" || lk == "referer" || lk == "cookie" || lk == "authorization" {
				headers[k] = v
			}
		}
		if len(headers) == 0 {
			headers = nil
		}
	}

	resolvedClient := strings.TrimSpace(clientName)
	if resolvedClient == "" {
		resolvedClient = strings.TrimSpace(r.Header.Get("X-YiJie-Client"))
	}
	if resolvedClient == "" {
		resolvedClient = "LiveTV"
	}

	eng, _, _ := s.deliveryComponents()
	return eng.DeliverRemoteStream(ctx, w, r, delivery.DeliveryRequest{
		WorkID:     channelID,
		SourceID:   sourceID,
		ClientName: resolvedClient,
		ForceProxy: forceProxy,
		IsLive:     true,
	}, streamURL, headers, effectiveMode)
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
