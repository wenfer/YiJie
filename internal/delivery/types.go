package delivery

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"yijie/internal/crypto"
)

// Canonical delivery decisions recorded in delivery_traces.
const (
	DecisionDirect      = "direct"
	DecisionRedirect302 = "redirect_302"
	DecisionProxy       = "proxy"
	DecisionTranscode   = "transcode"
)

// DefaultMaxDeliveryTraces caps retained delivery_traces rows to prevent unbounded growth.
// R-G07: raised from 5 to 100 so a handful of playbacks can no longer
// overwrite the diagnostic failure scene before it is inspected.
const DefaultMaxDeliveryTraces = 100

// Stream delivery modes returned by virtual storage providers or requested by callers.
const (
	ModeAuto     = ""
	ModeRedirect = "redirect"
	ModeProxy    = "proxy"
)

// Stream kinds returned by virtual storage providers.
const (
	KindOriginal   = "original"
	KindTranscoded = "transcoded"
)

// ResolveRequest identifies a virtual cloud resource to resolve into a playable direct URL.
type ResolveRequest struct {
	ProviderID string            `json:"provider_id"`
	RemoteRef  string            `json:"remote_ref"`
	ClientName string            `json:"client_name,omitempty"`
	ClientIP   string            `json:"client_ip,omitempty"`
	UserAgent  string            `json:"user_agent,omitempty"`
	Extra      map[string]string `json:"extra,omitempty"`
}

// ResolvedStream is the direct playback target returned by a StreamResolver.
type ResolvedStream struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	Mode      string            `json:"mode,omitempty"` // redirect | proxy
	Kind      string            `json:"kind,omitempty"` // original | transcoded
	ExpiresAt time.Time         `json:"expires_at"`
}

// CacheEntrySnapshot is a safe, redacted view of one in-memory direct-link cache entry for Console diagnostics.
type CacheEntrySnapshot struct {
	CacheKey  string `json:"cache_key"`
	PluginID  string `json:"plugin_id"`
	FileID    string `json:"file_id"`
	URLMasked string `json:"url_masked"`
	Mode      string `json:"mode"`
	Kind      string `json:"kind"`
	ExpiresAt string `json:"expires_at"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updated_at"`
}

// StreamResolver decouples the delivery engine from plugin runtime transport (e.g. pluginmgr / v2 StoragePlugin).
type StreamResolver interface {
	ResolveStream(ctx context.Context, req ResolveRequest) (*ResolvedStream, error)
}

// DeliveryRequest carries work/source context and delivery hints for tracing and routing.
type DeliveryRequest struct {
	WorkID           string              `json:"work_id"`
	SourceID         string              `json:"source_id"`
	TargetRef        string              `json:"target_ref,omitempty"`
	ProviderID       string              `json:"provider_id,omitempty"`
	RemoteRef        string              `json:"remote_ref,omitempty"`
	ClientName       string              `json:"client_name,omitempty"`
	ClientIP         string              `json:"client_ip,omitempty"`
	UserAgent        string              `json:"user_agent,omitempty"`
	Container        string              `json:"container,omitempty"`
	ForceProxy       bool                `json:"force_proxy,omitempty"`
	IsLive           bool                `json:"is_live,omitempty"`
	Headers          map[string]string   `json:"headers,omitempty"`
	M3U8URLRewriter  func(string) string `json:"-"`
	SkipSuccessTrace bool                `json:"-"`
}

// DeliveryTrace is a structured routing and failure diagnostic record stored in delivery_traces.
type DeliveryTrace struct {
	ID             string `json:"id"`
	WorkID         string `json:"work_id"`
	SourceID       string `json:"source_id"`
	TargetRef      string `json:"target_ref,omitempty"`
	ClientName     string `json:"client_name"`
	Decision       string `json:"decision"`
	Device         string `json:"device,omitempty"`
	Codec          string `json:"codec,omitempty"`
	FallbackReason string `json:"fallback_reason"`
	UpstreamStatus int    `json:"upstream_status"`
	LatencyMs      int64  `json:"latency_ms"`
	CreatedAt      string `json:"created_at"`
}

// TraceFilter filters Console playback diagnostic queries against delivery_traces.
type TraceFilter struct {
	WorkID        string `json:"work_id,omitempty"`
	SourceID      string `json:"source_id,omitempty"`
	TargetRef     string `json:"target_ref,omitempty"`
	ClientName    string `json:"client_name,omitempty"`
	Decision      string `json:"decision,omitempty"`
	ExcludeDirect bool   `json:"exclude_direct,omitempty"`
	OnlyErrors    bool   `json:"only_errors,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Offset        int    `json:"offset,omitempty"`
}

// TraceStore persists and queries structured DeliveryTrace records.
type TraceStore interface {
	Record(ctx context.Context, trace DeliveryTrace) error
	List(ctx context.Context, filter TraceFilter) ([]DeliveryTrace, error)
}

// SQLiteTraceStore stores delivery traces in the canonical SQLite `delivery_traces` table.
type SQLiteTraceStore struct {
	db      *sql.DB
	maxRows int
}

// NewSQLiteTraceStore creates a TraceStore backed by the provided SQLite connection
// with the default strict retention cap (DefaultMaxDeliveryTraces = 100).
func NewSQLiteTraceStore(db *sql.DB) *SQLiteTraceStore {
	return NewSQLiteTraceStoreWithLimit(db, DefaultMaxDeliveryTraces)
}

// NewSQLiteTraceStoreWithLimit creates a TraceStore retaining at most maxRows newest traces.
func NewSQLiteTraceStoreWithLimit(db *sql.DB, maxRows int) *SQLiteTraceStore {
	if maxRows <= 0 {
		maxRows = DefaultMaxDeliveryTraces
	}
	return &SQLiteTraceStore{db: db, maxRows: maxRows}
}

func (s *SQLiteTraceStore) effectiveMaxRows() int {
	if s == nil || s.maxRows <= 0 {
		return DefaultMaxDeliveryTraces
	}
	return s.maxRows
}

// EnsureSchema creates the canonical delivery_traces table and indexes if they do not exist yet.
// Existing databases get the R-G07 target_ref column via an idempotent ALTER.
func (s *SQLiteTraceStore) EnsureSchema(ctx context.Context) error {
	// R-G11: execute each statement separately — a single multi-statement Exec
	// depends on driver-level batching that silently breaks on some SQLite
	// driver versions, and an early failure would skip the remaining DDL.
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS delivery_traces (
			id TEXT PRIMARY KEY,
			work_id TEXT NOT NULL DEFAULT '',
			source_id TEXT NOT NULL DEFAULT '',
			target_ref TEXT NOT NULL DEFAULT '',
			client_name TEXT NOT NULL DEFAULT '',
			decision TEXT NOT NULL CHECK (decision IN ('direct', 'redirect_302', 'proxy', 'transcode')),
			device TEXT NOT NULL DEFAULT '',
			codec TEXT NOT NULL DEFAULT '',
			fallback_reason TEXT NOT NULL DEFAULT '',
			upstream_status INTEGER NOT NULL DEFAULT 0,
			latency_ms INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`); err != nil {
		return err
	}
	// Idempotent column add for databases created before R-G07 must run BEFORE
	// creating idx_delivery_traces_target, otherwise upgrading legacy DBs fails.
	var hasTargetRef int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pragma_table_info('delivery_traces') WHERE name = 'target_ref'
	`).Scan(&hasTargetRef); err != nil {
		return err
	}
	if hasTargetRef == 0 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE delivery_traces ADD COLUMN target_ref TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_delivery_traces_work ON delivery_traces(work_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_traces_source ON delivery_traces(source_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_traces_target ON delivery_traces(target_ref, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_traces_created ON delivery_traces(created_at DESC)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *SQLiteTraceStore) pruneWithExec(ctx context.Context, exec sqlExecer) error {
	_, err := exec.ExecContext(ctx, `
		DELETE FROM delivery_traces
		WHERE id NOT IN (
			SELECT id FROM delivery_traces
			ORDER BY created_at DESC, rowid DESC
			LIMIT ?
		)
	`, s.effectiveMaxRows())
	return err
}

func normalizeTraceListPage(f TraceFilter) (limit, offset int) {
	limit = f.Limit
	if limit <= 0 {
		limit = DefaultMaxDeliveryTraces
	}
	if limit > 500 {
		limit = 500
	}
	offset = f.Offset
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Record inserts a redacted DeliveryTrace row into delivery_traces and prunes older rows
// inside the same transaction so the table never exceeds maxRows (R-G07: INSERT and
// prune are atomic; concurrent writers cannot push the table past the cap).
func (s *SQLiteTraceStore) Record(ctx context.Context, trace DeliveryTrace) error {
	trace = normalizeTrace(trace)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO delivery_traces(id, work_id, source_id, target_ref, client_name, decision, device, codec, fallback_reason, upstream_status, latency_ms, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, trace.ID, trace.WorkID, trace.SourceID, trace.TargetRef, trace.ClientName, trace.Decision, trace.Device, trace.Codec, trace.FallbackReason, trace.UpstreamStatus, trace.LatencyMs, trace.CreatedAt); err != nil {
		return err
	}
	if err := s.pruneWithExec(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Prune deletes older rows from delivery_traces so at most maxRows newest rows remain.
func (s *SQLiteTraceStore) Prune(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.pruneWithExec(ctx, s.db)
}

// List queries delivery_traces ordered newest-first.
func (s *SQLiteTraceStore) List(ctx context.Context, f TraceFilter) ([]DeliveryTrace, error) {
	where := []string{"1=1"}
	args := make([]any, 0, 6)

	if v := strings.TrimSpace(f.WorkID); v != "" {
		where = append(where, "work_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.SourceID); v != "" {
		where = append(where, "source_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.ClientName); v != "" {
		where = append(where, "client_name = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.TargetRef); v != "" {
		where = append(where, "target_ref = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Decision); v != "" {
		where = append(where, "decision = ?")
		args = append(args, v)
	} else if f.ExcludeDirect {
		where = append(where, "decision != 'direct'")
	}
	if f.OnlyErrors {
		where = append(where, "(upstream_status >= 400 OR fallback_reason != '')")
	}

	limit, offset := normalizeTraceListPage(f)
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, source_id, COALESCE(target_ref,''), client_name, decision, COALESCE(device,''), COALESCE(codec,''), fallback_reason, upstream_status, latency_ms, created_at
		FROM delivery_traces
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY created_at DESC, rowid DESC
		LIMIT ? OFFSET ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]DeliveryTrace, 0)
	for rows.Next() {
		var t DeliveryTrace
		if err := rows.Scan(&t.ID, &t.WorkID, &t.SourceID, &t.TargetRef, &t.ClientName, &t.Decision, &t.Device, &t.Codec, &t.FallbackReason, &t.UpstreamStatus, &t.LatencyMs, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MemoryTraceStore is a bounded, thread-safe in-memory TraceStore used when SQLite DB is nil.
type MemoryTraceStore struct {
	mu         sync.RWMutex
	maxEntries int
	traces     []DeliveryTrace
}

// NewMemoryTraceStore creates a bounded in-memory trace store (default DefaultMaxDeliveryTraces = 100).
func NewMemoryTraceStore(maxEntries int) *MemoryTraceStore {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxDeliveryTraces
	}
	return &MemoryTraceStore{
		maxEntries: maxEntries,
		traces:     make([]DeliveryTrace, 0, maxEntries),
	}
}

func (m *MemoryTraceStore) pruneLocked() {
	if len(m.traces) > m.maxEntries {
		drop := len(m.traces) - m.maxEntries
		copy(m.traces, m.traces[drop:])
		m.traces = m.traces[:m.maxEntries]
	}
}

// Prune trims in-memory traces to at most maxEntries newest entries.
func (m *MemoryTraceStore) Prune(_ context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	return nil
}

// Record appends a normalized, redacted trace into memory, evicting oldest entries past capacity.
func (m *MemoryTraceStore) Record(_ context.Context, trace DeliveryTrace) error {
	trace = normalizeTrace(trace)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.traces = append(m.traces, trace)
	m.pruneLocked()
	return nil
}

// List returns matching traces ordered newest-first.
func (m *MemoryTraceStore) List(_ context.Context, f TraceFilter) ([]DeliveryTrace, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	limit, offset := normalizeTraceListPage(f)

	workID := strings.TrimSpace(f.WorkID)
	sourceID := strings.TrimSpace(f.SourceID)
	targetRef := strings.TrimSpace(f.TargetRef)
	clientName := strings.TrimSpace(f.ClientName)
	decision := strings.TrimSpace(f.Decision)

	out := make([]DeliveryTrace, 0)
	skipped := 0
	for i := len(m.traces) - 1; i >= 0; i-- {
		t := m.traces[i]
		if workID != "" && t.WorkID != workID {
			continue
		}
		if sourceID != "" && t.SourceID != sourceID {
			continue
		}
		if targetRef != "" && t.TargetRef != targetRef {
			continue
		}
		if clientName != "" && t.ClientName != clientName {
			continue
		}
		if decision != "" && t.Decision != decision {
			continue
		}
		if decision == "" && f.ExcludeDirect && t.Decision == DecisionDirect {
			continue
		}
		if f.OnlyErrors && t.UpstreamStatus < 400 && t.FallbackReason == "" {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		out = append(out, t)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func normalizeTrace(t DeliveryTrace) DeliveryTrace {
	if strings.TrimSpace(t.ID) == "" {
		t.ID = crypto.RandomGUID()
	}
	switch strings.TrimSpace(t.Decision) {
	case DecisionDirect, DecisionRedirect302, DecisionProxy, DecisionTranscode:
		t.Decision = strings.TrimSpace(t.Decision)
	default:
		t.Decision = DecisionDirect
	}
	t.Device = strings.TrimSpace(t.Device)
	t.Codec = strings.TrimSpace(t.Codec)
	if t.FallbackReason != "" {
		t.FallbackReason = RedactText(t.FallbackReason)
	}
	if t.LatencyMs < 0 {
		t.LatencyMs = 0
	}
	if strings.TrimSpace(t.CreatedAt) == "" {
		t.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return t
}
