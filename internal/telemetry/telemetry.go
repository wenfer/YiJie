package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"yijie/internal/crypto"
)

var (
	secretQueryRe  = regexp.MustCompile(`(?i)((?:^|[?&\s;,"'{])(?:api_key|apikey|token|access_token|refresh_token|cookie|sig|signature|sign|auth|password|pass|secret|key|x-emby-token))=([^&\s"'\\]+)`)
	secretJSONRe   = regexp.MustCompile(`(?i)("(?:api_key|apikey|token|access_token|refresh_token|cookie|set-cookie|authorization|password|secret|key|sign|x-emby-token|pw)"\s*:\s*")([^"]*)(")`)
	secretHeaderRe = regexp.MustCompile(`(?im)^(\s*(?:Cookie|Set-Cookie|X-Emby-Token|Authorization)\s*:\s*)(.+)$`)
	bearerRe       = regexp.MustCompile(`(?i)(MediaBrowser\s+Token="|Emby\s+Token="|Bearer\s+)([^"\s\\]+)`)
	httpURLRe      = regexp.MustCompile(`https?://[^\s"'<>\\]+`)
)

// RedactSensitive strips tokens, cookies, passwords, JSON secrets, HTTP headers, and query signatures.
func RedactSensitive(s string) string {
	if s == "" {
		return ""
	}
	s = secretJSONRe.ReplaceAllString(s, `$1[REDACTED]$3`)
	s = secretHeaderRe.ReplaceAllString(s, `$1[REDACTED]`)
	s = secretQueryRe.ReplaceAllString(s, `$1=[REDACTED]`)
	s = bearerRe.ReplaceAllString(s, `$1[REDACTED]`)
	return s
}

// RedactURL keeps scheme/host/path but strips userinfo, query parameters, and fragments
// so signed direct-link tokens never leak in logs.
func RedactURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		// 解析失败时绝不保留 '?' 后内容，避免畸形 URL 中的签名/token 原样外泄。
		if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
			trimmed = trimmed[:idx]
		}
		return RedactSensitive(trimmed)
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

// RedactURLsInText redacts secrets and full query parameters of any embedded URLs in a log line.
func RedactURLsInText(s string) string {
	s = RedactSensitive(s)
	return httpURLRe.ReplaceAllStringFunc(s, RedactURL)
}

// Logger wraps slog.Logger with JSON formatting, adjustable log level, and file+stdout output.
type Logger struct {
	mu      sync.Mutex
	level   *slog.LevelVar
	logger  *slog.Logger
	logFile *os.File
}

// NewLogger creates a structured JSON logger writing to stdout and <logsDir>/yijie.log.
func NewLogger(logsDir, levelStr string) (*Logger, error) {
	lv := new(slog.LevelVar)
	lv.Set(parseLevel(levelStr))

	var writers []io.Writer
	writers = append(writers, os.Stdout)

	var lf *os.File
	if logsDir != "" {
		if err := os.MkdirAll(logsDir, 0o750); err != nil {
			return nil, fmt.Errorf("create logs dir: %w", err)
		}
		f, err := os.OpenFile(filepath.Join(logsDir, "yijie.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return nil, fmt.Errorf("open log file: %w", err)
		}
		lf = f
		writers = append(writers, f)
	}

	mw := io.MultiWriter(writers...)
	handler := slog.NewJSONHandler(mw, &slog.HandlerOptions{
		Level: lv,
	})

	return &Logger{
		level:   lv,
		logger:  slog.New(handler),
		logFile: lf,
	}, nil
}

func (l *Logger) Slog() *slog.Logger {
	return l.logger
}

func (l *Logger) SetLevel(levelStr string) {
	l.level.Set(parseLevel(levelStr))
}

func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.logFile != nil {
		return l.logFile.Close()
	}
	return nil
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// EventStore persists local-only telemetry events and system alerts in SQLite (never uploaded externally).
type EventStore struct {
	db     *sql.DB
	logger *slog.Logger
}

func NewEventStore(db *sql.DB, logger *slog.Logger) *EventStore {
	return &EventStore{db: db, logger: logger}
}

// RecordEvent saves a local telemetry event with sensitive keys stripped.
func (s *EventStore) RecordEvent(ctx context.Context, name string, fields map[string]any) {
	sanitized := make(map[string]any, len(fields))
	for k, v := range fields {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "token") || strings.Contains(lk, "cookie") || strings.Contains(lk, "password") || strings.Contains(lk, "secret") || lk == "url" || lk == "direct_link" {
			continue
		}
		if str, ok := v.(string); ok {
			sanitized[k] = RedactURLsInText(str)
		} else {
			sanitized[k] = v
		}
	}
	raw, _ := json.Marshal(sanitized)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO telemetry_events(event_name, payload_json, created_at) VALUES(?, ?, ?)`, name, string(raw), now); err != nil && s.logger != nil {
		s.logger.Warn("record local telemetry failed", "event", name, "err", err.Error())
	}
}

// RecordAlert inserts or refreshes an unacknowledged system alert deduplicated by (module, code).
func (s *EventStore) RecordAlert(ctx context.Context, level, module, code, message string) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cleanMsg := RedactURLsInText(message)

	var existingID string
	if err := s.db.QueryRowContext(ctx,
		`SELECT id FROM system_alerts WHERE acknowledged = 0 AND module = ? AND code = ? ORDER BY created_at DESC LIMIT 1`,
		module, code,
	).Scan(&existingID); err == nil && existingID != "" {
		if _, uErr := s.db.ExecContext(ctx,
			`UPDATE system_alerts SET level = ?, message = ?, created_at = ? WHERE id = ?`,
			level, cleanMsg, now, existingID,
		); uErr != nil && s.logger != nil {
			s.logger.Warn("update system alert failed", "code", code, "err", uErr.Error())
		}
		return
	}

	if code == "TRANSCODE_HW_FALLBACK" {
		cutoff := time.Now().UTC().Add(-30 * time.Minute).Format(time.RFC3339Nano)
		var recentAck int
		if qErr := s.db.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM system_alerts WHERE acknowledged = 1 AND module = ? AND code = ? AND created_at >= ?`,
			module, code, cutoff,
		).Scan(&recentAck); qErr == nil && recentAck > 0 {
			return
		}
	}

	id := crypto.RandomGUID()
	_, err := s.db.ExecContext(ctx, `INSERT INTO system_alerts(id, level, module, code, message, acknowledged, created_at) VALUES(?, ?, ?, ?, ?, 0, ?)`,
		id, level, module, code, cleanMsg, now)
	if err != nil && s.logger != nil {
		s.logger.Warn("record system alert failed", "code", code, "err", err.Error())
	}
}

// PruneOld removes events older than retentionDays and keeps at most maxRows (Section 7.4).
func (s *EventStore) PruneOld(ctx context.Context, retentionDays, maxRows int) error {
	if retentionDays <= 0 {
		retentionDays = 30
	}
	if maxRows <= 0 {
		maxRows = 100000
	}
	cutoff := time.Now().UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM telemetry_events WHERE created_at < ?`, cutoff); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM telemetry_events WHERE id NOT IN (SELECT id FROM telemetry_events ORDER BY id DESC LIMIT ?)`, maxRows)
	return err
}

// ListEvents returns recent local telemetry events.
func (s *EventStore) ListEvents(ctx context.Context, eventName string, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	query := `SELECT id, event_name, payload_json, created_at FROM telemetry_events`
	var args []any
	if eventName != "" {
		query += ` WHERE event_name = ?`
		args = append(args, eventName)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []map[string]any
	for rows.Next() {
		var id int64
		var name, payloadRaw, createdAt string
		if err := rows.Scan(&id, &name, &payloadRaw, &createdAt); err != nil {
			return nil, err
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(payloadRaw), &payload)
		out = append(out, map[string]any{
			"id":         id,
			"event_name": name,
			"payload":    payload,
			"created_at": createdAt,
		})
	}
	return out, rows.Err()
}

// PluginCallStat summarizes local invocation statistics for one plugin slot method.
type PluginCallStat struct {
	PluginID     string  `json:"plugin_id"`
	Tier         string  `json:"tier"`   // v2 slot: catalog, storage, resolver, transfer, auth.qrcode
	Method       string  `json:"method"` // SearchCatalog, GetWorkDetail, ListFeed, ListDir, WatchChanges, ResolveStream, ResolveCandidates, SubmitTransfer, GetTransferStatus, CancelTransfer, QRAuthStart, QRAuthPoll
	TotalCalls   int64   `json:"total_calls"`
	Successes    int64   `json:"successes"`
	Failures     int64   `json:"failures"`
	AvgMs        float64 `json:"avg_ms"`
	LastCalledAt string  `json:"last_called_at"`
}

// PluginStatsSummary aggregates local plugin lifecycle and call statistics without any external reporting.
type PluginStatsSummary struct {
	InstalledCount int              `json:"installed_count"`
	RunningCount   int              `json:"running_count"`
	TotalInstalls  int64            `json:"total_installs"`
	TotalUpgrades  int64            `json:"total_upgrades"`
	TotalCalls     int64            `json:"total_calls"`
	SuccessRatePct float64          `json:"success_rate_pct"`
	ByMethod       []PluginCallStat `json:"by_method"`
}

// GetPluginStats computes local plugin statistics from telemetry_events and plugins tables.
func (s *EventStore) GetPluginStats(ctx context.Context) (PluginStatsSummary, error) {
	summary := PluginStatsSummary{
		ByMethod: []PluginCallStat{},
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM plugins WHERE status != 'uninstalled'`).Scan(&summary.InstalledCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM plugins WHERE status = 'running'`).Scan(&summary.RunningCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events WHERE event_name = 'plugin_installed'`).Scan(&summary.TotalInstalls)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events WHERE event_name = 'plugin_upgraded'`).Scan(&summary.TotalUpgrades)

	rows, err := s.db.QueryContext(ctx, `SELECT payload_json, created_at FROM telemetry_events WHERE event_name = 'plugin_call' ORDER BY id DESC LIMIT 5000`)
	if err != nil {
		return summary, nil
	}
	defer rows.Close()

	type acc struct {
		stat  PluginCallStat
		sumMs int64
	}
	aggMap := make(map[string]*acc)
	var totalOK int64
	for rows.Next() {
		var raw, cat string
		if rows.Scan(&raw, &cat) != nil {
			continue
		}
		var p struct {
			PluginID   string `json:"plugin_id"`
			Tier       string `json:"tier"`
			Method     string `json:"method"`
			Success    bool   `json:"success"`
			DurationMs int64  `json:"duration_ms"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.PluginID == "" {
			continue
		}
		k := p.PluginID + "|" + p.Method
		a := aggMap[k]
		if a == nil {
			a = &acc{stat: PluginCallStat{
				PluginID:     p.PluginID,
				Tier:         p.Tier,
				Method:       p.Method,
				LastCalledAt: cat,
			}}
			aggMap[k] = a
		}
		a.stat.TotalCalls++
		summary.TotalCalls++
		if p.Success {
			a.stat.Successes++
			totalOK++
		} else {
			a.stat.Failures++
		}
		a.sumMs += p.DurationMs
		if cat > a.stat.LastCalledAt {
			a.stat.LastCalledAt = cat
		}
	}

	for _, a := range aggMap {
		if a.stat.TotalCalls > 0 {
			a.stat.AvgMs = float64(a.sumMs) / float64(a.stat.TotalCalls)
		}
		summary.ByMethod = append(summary.ByMethod, a.stat)
	}
	if summary.TotalCalls > 0 {
		summary.SuccessRatePct = float64(totalOK) / float64(summary.TotalCalls) * 100.0
	}
	return summary, nil
}
