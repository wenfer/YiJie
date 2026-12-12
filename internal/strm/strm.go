package strm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

type StrmTask struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	PluginID           string `json:"plugin_id"`
	RemotePath         string `json:"remote_path"`
	TargetLibraryID    string `json:"target_library_id"`
	TargetDir          string `json:"target_dir"`
	CronExpr           string `json:"cron_expr,omitempty"`
	Enabled            bool   `json:"enabled"`
	LastRunAt          string `json:"last_run_at,omitempty"`
	LastStatus         string `json:"last_status,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	LastGeneratedCount int    `json:"last_generated_count"`
	CheckpointCursor   string `json:"checkpoint_cursor,omitempty"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
}

type DirectLinkCacheEntry struct {
	CacheKey  string `json:"cache_key"`
	PluginID  string `json:"plugin_id"`
	FileID    string `json:"file_id"`
	URLMasked string `json:"url_masked"` // SEC-02: never expose full direct link with query tokens in admin API
	Mode      string `json:"mode"`
	Kind      string `json:"kind"`
	ExpiresAt string `json:"expires_at"`
	Status    string `json:"status"`
	LastError string `json:"last_error,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Service manages native virtual mounts, compatibility .strm export tasks, and delegates
// all HTTP/virtual stream delivery and SSRF checks to the Unified Delivery Engine.
type Service struct {
	db        *sql.DB
	cfg       *config.Manager
	plugins   *pluginmgr.Manager
	libSvc    *library.Service
	events    *telemetry.EventStore
	delivery  *delivery.Engine
	workGraph *kernel.WorkGraph
	now       func() time.Time

	mu        sync.RWMutex
	taskMu    sync.Mutex
	running   map[string]bool
	lastFired map[string]time.Time
}

func NewService(db *sql.DB, cfg *config.Manager, plugins *pluginmgr.Manager, libSvc *library.Service, events *telemetry.EventStore) *Service {
	s := &Service{
		db:        db,
		cfg:       cfg,
		plugins:   plugins,
		libSvc:    libSvc,
		events:    events,
		now:       func() time.Time { return time.Now().UTC() },
		running:   make(map[string]bool),
		lastFired: make(map[string]time.Time),
	}
	s.delivery = delivery.NewEngine(delivery.Options{
		DB:       db,
		Resolver: pluginmgr.NewStreamResolverAdapter(plugins),
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string {
				if cfg == nil {
					return nil
				}
				return cfg.Get().AllowedLANHosts
			},
		},
		ResolveTimeout: func() time.Duration {
			if cfg == nil {
				return 10 * time.Second
			}
			sec := cfg.Get().PluginTimeoutSec
			if sec <= 0 {
				sec = 10
			}
			return time.Duration(sec) * time.Second
		},
		MaxLinkTTL: func() time.Duration {
			if cfg == nil {
				return time.Hour
			}
			sec := cfg.Get().DirectLinkMaxTTLSec
			if sec <= 0 {
				sec = 3600
			}
			return time.Duration(sec) * time.Second
		},
		Now: s.now,
	})
	return s
}

func (s *Service) WithClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.now = fn
	eng := s.delivery
	s.mu.Unlock()
	if eng != nil {
		eng.WithClock(fn)
	}
}

// SetDeliveryEngine attaches the shared Unified Delivery Engine so all modules share one cache, guard, and trace store.
func (s *Service) SetDeliveryEngine(eng *delivery.Engine) {
	if eng == nil {
		return
	}
	s.mu.Lock()
	s.delivery = eng
	s.mu.Unlock()
}

// SetWorkGraph attaches the canonical WorkGraph used by SyncVirtualMount to mount virtual sources directly.
func (s *Service) SetWorkGraph(wg *kernel.WorkGraph) {
	s.mu.Lock()
	s.workGraph = wg
	s.mu.Unlock()
}

func (s *Service) deliveryEngine() *delivery.Engine {
	s.mu.RLock()
	eng := s.delivery
	s.mu.RUnlock()
	return eng
}

func (s *Service) getWorkGraph() *kernel.WorkGraph {
	s.mu.RLock()
	wg := s.workGraph
	s.mu.RUnlock()
	if wg != nil {
		return wg
	}
	return kernel.NewWorkGraph(s.db, nil)
}

// DeliverHTTPStrm validates scheme and redirects 302 to an http(s) strm target via Delivery Engine.
func (s *Service) DeliverHTTPStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error {
	return s.deliveryEngine().DeliverRemoteStream(ctx, w, r, delivery.DeliveryRequest{
		WorkID: itemID,
	}, targetURL, nil, delivery.ModeRedirect)
}

// DeliverHTTPStrmProxy validates scheme and streams an http(s) strm target through the server via Delivery Engine.
func (s *Service) DeliverHTTPStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error {
	return s.deliveryEngine().DeliverRemoteStream(ctx, w, r, delivery.DeliveryRequest{
		WorkID:     itemID,
		ForceProxy: true,
	}, targetURL, nil, delivery.ModeProxy)
}

// DeliverVirtualStrmProxy resolves a plugin:// virtual source and always proxies through the Delivery Engine.
func (s *Service) DeliverVirtualStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error {
	ua := ""
	if r != nil {
		ua = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	return s.deliveryEngine().DeliverVirtual(ctx, w, r, delivery.DeliveryRequest{
		WorkID:     itemID,
		SourceID:   sourceID,
		ProviderID: pluginID,
		RemoteRef:  fileID,
		ClientName: clientName,
		UserAgent:  ua,
		ForceProxy: true,
	})
}

// DeliverVirtualStrm resolves a plugin:// virtual source via the Unified Delivery Engine (singleflight + 302/proxy + 403 retry).
func (s *Service) DeliverVirtualStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error {
	ua := ""
	if r != nil {
		ua = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	return s.deliveryEngine().DeliverVirtual(ctx, w, r, delivery.DeliveryRequest{
		WorkID:     itemID,
		SourceID:   sourceID,
		ProviderID: pluginID,
		RemoteRef:  fileID,
		ClientName: clientName,
		UserAgent:  ua,
	})
}

// ResolveTranscodeInput validates or resolves http_strm / virtual_strm / virtual URLs via the Unified Delivery Engine.
func (s *Service) ResolveTranscodeInput(ctx context.Context, kind, strmTarget, pluginID, fileID, clientName string) (string, error) {
	switch kind {
	case "http_strm":
		return s.deliveryEngine().ResolveTranscodeInput(ctx, delivery.DeliveryRequest{}, strmTarget)
	case "virtual_strm", "virtual":
		return s.deliveryEngine().ResolveTranscodeInput(ctx, delivery.DeliveryRequest{
			ProviderID: pluginID,
			RemoteRef:  fileID,
			ClientName: clientName,
		}, "")
	default:
		return "", fmt.Errorf("unsupported remote kind %q", kind)
	}
}

func (s *Service) validateRemoteURL(raw string) error {
	return s.deliveryEngine().Guard().ValidateHTTPURL(raw)
}

// --- Strm Compatibility Export Tasks (FR-31) ---

func (s *Service) CreateStrmTask(ctx context.Context, t StrmTask) (*StrmTask, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.TargetDir = filepath.Clean(strings.TrimSpace(t.TargetDir))
	t.CronExpr = strings.TrimSpace(t.CronExpr)
	if t.Name == "" || t.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}
	if err := ValidateCron(t.CronExpr); err != nil {
		return nil, fmt.Errorf("无效定时表达式: %w", err)
	}
	if err := library.ValidateDirAccessible(t.TargetDir, true); err != nil {
		return nil, err
	}
	t.ID = crypto.StableGUID("strmtask", t.PluginID+":"+t.RemotePath+":"+t.TargetDir)
	t.Enabled = true
	now := s.now().UTC().Format(time.RFC3339Nano)
	t.CreatedAt = now
	t.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO strm_tasks(id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
	`, t.ID, t.Name, t.PluginID, t.RemotePath, t.TargetLibraryID, t.TargetDir, t.CronExpr, now, now)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Service) ListStrmTasks(ctx context.Context) ([]StrmTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, COALESCE(last_run_at,''), last_status, last_error, last_generated_count, checkpoint_cursor, created_at, updated_at
		FROM strm_tasks ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrmTask
	for rows.Next() {
		var t StrmTask
		var en int
		if err := rows.Scan(&t.ID, &t.Name, &t.PluginID, &t.RemotePath, &t.TargetLibraryID, &t.TargetDir, &t.CronExpr, &en, &t.LastRunAt, &t.LastStatus, &t.LastError, &t.LastGeneratedCount, &t.CheckpointCursor, &t.CreatedAt, &t.UpdatedAt); err == nil {
			t.Enabled = en != 0
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

func (s *Service) DeleteStrmTask(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM strm_tasks WHERE id = ?`, id)
	return err
}

func (s *Service) UpdateStrmTask(ctx context.Context, id string, t StrmTask) (*StrmTask, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.TargetDir = filepath.Clean(strings.TrimSpace(t.TargetDir))
	t.CronExpr = strings.TrimSpace(t.CronExpr)
	if t.Name == "" || t.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}
	if err := ValidateCron(t.CronExpr); err != nil {
		return nil, fmt.Errorf("无效定时表达式: %w", err)
	}
	if err := library.ValidateDirAccessible(t.TargetDir, true); err != nil {
		return nil, err
	}
	enVal := 0
	if t.Enabled {
		enVal = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		UPDATE strm_tasks
		SET name = ?, plugin_id = ?, remote_path = ?, target_library_id = ?, target_dir = ?, cron_expr = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, t.Name, t.PluginID, t.RemotePath, t.TargetLibraryID, t.TargetDir, t.CronExpr, enVal, now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("strm 任务不存在")
	}
	t.ID = id
	t.UpdatedAt = now
	return &t, nil
}

// RunStrmTask fetches directory entries via v2 StoragePlugin.ListDir and exports compatibility .strm files without overwriting.
func (s *Service) RunStrmTask(ctx context.Context, taskID string) (int, error) {
	s.taskMu.Lock()
	if s.running[taskID] {
		s.taskMu.Unlock()
		return 0, errors.New("该 strm 生成任务正在运行中")
	}
	s.running[taskID] = true
	s.taskMu.Unlock()
	defer func() {
		s.taskMu.Lock()
		delete(s.running, taskID)
		s.taskMu.Unlock()
	}()

	var t StrmTask
	var en int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, plugin_id, remote_path, target_library_id, target_dir, cron_expr, enabled, checkpoint_cursor
		FROM strm_tasks WHERE id = ?
	`, taskID).Scan(&t.ID, &t.Name, &t.PluginID, &t.RemotePath, &t.TargetLibraryID, &t.TargetDir, &t.CronExpr, &en, &t.CheckpointCursor)
	if err != nil {
		return 0, err
	}

	generated := 0
	type dirWork struct {
		remotePath string
		relLocal   string
		depth      int
	}
	const maxStrmDepth = 16
	queue := []dirWork{{remotePath: t.RemotePath, relLocal: "", depth: 0}}
	visited := map[string]bool{t.RemotePath: true}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		cursor := ""
		if cur.depth == 0 {
			cursor = t.CheckpointCursor
		}
		for {
			if ctx.Err() != nil {
				saveCursor := ""
				if cur.depth == 0 {
					saveCursor = cursor
				}
				s.updateStrmTaskResult(context.Background(), taskID, "cancelled", ctx.Err().Error(), generated, saveCursor)
				return generated, ctx.Err()
			}
			resp, err := s.plugins.ListDir(ctx, t.PluginID, pluginv2.ListDirRequest{
				Path:     cur.remotePath,
				Cursor:   cursor,
				PageSize: 100,
			})
			if err != nil {
				saveCursor := ""
				if cur.depth == 0 {
					saveCursor = cursor
				}
				s.updateStrmTaskResult(ctx, taskID, "failed", err.Error(), generated, saveCursor)
				return generated, err
			}

			for _, e := range resp.Entries {
				if e.IsDir {
					safeDir := filepath.Base(strings.ReplaceAll(strings.TrimSpace(e.Name), "..", "_"))
					if safeDir == "" || safeDir == "." || safeDir == string(filepath.Separator) || safeDir == "/" {
						continue
					}
					if cur.depth >= maxStrmDepth {
						continue
					}
					cleanName := strings.TrimPrefix(strings.TrimSpace(e.Name), "/")
					if cleanName == "" {
						continue
					}
					var childRemote string
					if strings.TrimSpace(cur.remotePath) == "" || cur.remotePath == "/" {
						childRemote = "/" + cleanName
					} else {
						childRemote = path.Join(cur.remotePath, cleanName)
					}
					if !visited[childRemote] {
						visited[childRemote] = true
						queue = append(queue, dirWork{
							remotePath: childRemote,
							relLocal:   filepath.Join(cur.relLocal, safeDir),
							depth:      cur.depth + 1,
						})
					}
					continue
				}

				safeName := filepath.Base(strings.ReplaceAll(e.Name, "..", "_"))
				if safeName == "" || safeName == "." || safeName == ".." {
					continue
				}
				outDir := t.TargetDir
				if cur.relLocal != "" {
					outDir = filepath.Join(t.TargetDir, cur.relLocal)
				}
				relCheck, relErr := filepath.Rel(t.TargetDir, outDir)
				if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
					continue
				}
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					continue
				}

				strmPath := filepath.Join(outDir, safeName+".strm")
				if _, statErr := os.Lstat(strmPath); statErr == nil {
					continue
				}
				content := fmt.Sprintf("plugin://%s/%s\n", t.PluginID, strings.TrimLeft(e.RemoteRef, "/"))
				tmpFile, err := os.CreateTemp(outDir, ".yijie-strm-*.tmp")
				if err != nil {
					continue
				}
				tmpName := tmpFile.Name()
				_, wErr := tmpFile.WriteString(content)
				cErr := tmpFile.Close()
				if wErr != nil || cErr != nil {
					_ = os.Remove(tmpName)
					continue
				}
				if err := os.Chmod(tmpName, 0o644); err != nil {
					_ = os.Remove(tmpName)
					continue
				}
				if err := os.Rename(tmpName, strmPath); err == nil {
					generated++
				} else {
					_ = os.Remove(tmpName)
				}
			}

			if !resp.HasMore || resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
			if cur.depth == 0 {
				_, _ = s.db.ExecContext(ctx, `UPDATE strm_tasks SET checkpoint_cursor = ? WHERE id = ?`, cursor, taskID)
			}
		}
	}

	s.updateStrmTaskResult(ctx, taskID, "completed", "", generated, "")
	if s.libSvc != nil && t.TargetLibraryID != "" {
		_, _ = s.libSvc.ScanLibrary(ctx, t.TargetLibraryID, false)
	}
	return generated, nil
}

// RunScheduledTasks evaluates enabled strm_tasks with cron_expr and triggers non-overlapping runs once per matched minute.
func (s *Service) RunScheduledTasks(ctx context.Context, now time.Time) int {
	tasks, err := s.ListStrmTasks(ctx)
	if err != nil {
		return 0
	}
	nowUTC := now.UTC()
	minuteBucket := nowUTC.Truncate(time.Minute)
	triggered := 0

	for _, t := range tasks {
		if ctx.Err() != nil {
			break
		}
		if !t.Enabled || strings.TrimSpace(t.CronExpr) == "" {
			continue
		}

		s.taskMu.Lock()
		isRunning := s.running[t.ID]
		prevBucket, hasPrev := s.lastFired[t.ID]
		s.taskMu.Unlock()
		if isRunning {
			continue
		}

		due, err := isCronDue(t.CronExpr, nowUTC, t.LastRunAt, prevBucket, hasPrev, minuteBucket)
		if err != nil || !due {
			continue
		}

		s.taskMu.Lock()
		s.lastFired[t.ID] = minuteBucket
		s.taskMu.Unlock()

		triggered++
		_, _ = s.RunStrmTask(ctx, t.ID)
	}
	return triggered
}

// ValidateCron validates empty (manual), @hourly/@daily/@midnight/@every <dur>, or 5-field cron expressions.
func ValidateCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	_, err := isCronDue(expr, time.Now().UTC(), "", time.Time{}, false, time.Now().UTC().Truncate(time.Minute))
	return err
}

func isCronDue(expr string, now time.Time, lastRunRaw string, prevBucket time.Time, hasPrev bool, minuteBucket time.Time) (bool, error) {
	expr = strings.TrimSpace(expr)
	lower := strings.ToLower(expr)
	if strings.HasPrefix(lower, "@every ") {
		durStr := strings.TrimSpace(expr[7:])
		dur, err := time.ParseDuration(durStr)
		if err != nil || dur < time.Minute {
			return false, errors.New("@every 间隔必须为有效时长且不少于 1m")
		}
		if hasPrev && !minuteBucket.After(prevBucket) {
			return false, nil
		}
		if lastRunRaw != "" {
			if lastT, err := time.Parse(time.RFC3339Nano, lastRunRaw); err == nil {
				return !now.Before(lastT.Add(dur)), nil
			}
		}
		return true, nil
	}

	if hasPrev && !minuteBucket.After(prevBucket) {
		return false, nil
	}
	if lastRunRaw != "" {
		if lastT, err := time.Parse(time.RFC3339Nano, lastRunRaw); err == nil {
			if !minuteBucket.After(lastT.UTC().Truncate(time.Minute)) {
				return false, nil
			}
		}
	}

	switch lower {
	case "@hourly":
		return now.Minute() == 0, nil
	case "@daily", "@midnight":
		return now.Hour() == 0 && now.Minute() == 0, nil
	}

	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false, errors.New("cron 表达式需为 5 段格式（分 时 日 月 周）或 @hourly/@daily/@every 10m")
	}
	checks := []struct {
		field string
		val   int
		min   int
		max   int
	}{
		{fields[0], now.Minute(), 0, 59},
		{fields[1], now.Hour(), 0, 23},
		{fields[2], now.Day(), 1, 31},
		{fields[3], int(now.Month()), 1, 12},
		{fields[4], int(now.Weekday()), 0, 6},
	}
	for _, c := range checks {
		ok, err := matchCronField(c.field, c.val, c.min, c.max)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchCronField(field string, val, minV, maxV int) (bool, error) {
	matched := false
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false, fmt.Errorf("empty cron segment in %q", field)
		}
		step := 1
		rangeStr := part
		if strings.Contains(part, "/") {
			halves := strings.SplitN(part, "/", 2)
			rangeStr = halves[0]
			var err error
			step, err = parseIntStrict(halves[1])
			if err != nil || step <= 0 {
				return false, fmt.Errorf("invalid cron step in %q", part)
			}
		}
		var lo, hi int
		if rangeStr == "*" {
			lo, hi = minV, maxV
		} else if strings.Contains(rangeStr, "-") {
			bounds := strings.SplitN(rangeStr, "-", 2)
			var err error
			lo, err = parseIntStrict(bounds[0])
			if err != nil {
				return false, fmt.Errorf("invalid cron range %q", part)
			}
			hi, err = parseIntStrict(bounds[1])
			if err != nil || lo > hi || lo < minV || hi > maxV {
				return false, fmt.Errorf("invalid cron range %q", part)
			}
		} else {
			v, err := parseIntStrict(rangeStr)
			if err != nil || v < minV || v > maxV {
				return false, fmt.Errorf("invalid cron value %q", part)
			}
			lo, hi = v, v
		}
		if val >= lo && val <= hi && (val-lo)%step == 0 {
			matched = true
		}
	}
	return matched, nil
}

func parseIntStrict(s string) (int, error) {
	var v int
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, errors.New("not int")
		}
		v = v*10 + int(ch-'0')
	}
	return v, nil
}

func (s *Service) updateStrmTaskResult(ctx context.Context, taskID, status, errMsg string, count int, cursor string) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE strm_tasks
		SET last_run_at = ?, last_status = ?, last_error = ?, last_generated_count = ?, checkpoint_cursor = ?, updated_at = ?
		WHERE id = ?
	`, now, status, telemetry.RedactSensitive(errMsg), count, cursor, now, taskID)
}

// ListDirectLinkCache returns live in-memory cached direct links from the Unified Delivery Engine.
func (s *Service) ListDirectLinkCache(ctx context.Context, limit int) ([]DirectLinkCacheEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	eng := s.deliveryEngine()
	if eng == nil {
		return nil, nil
	}
	snaps := eng.ListCacheEntries()
	if len(snaps) > limit {
		snaps = snaps[:limit]
	}
	out := make([]DirectLinkCacheEntry, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, DirectLinkCacheEntry{
			CacheKey:  snap.CacheKey,
			PluginID:  snap.PluginID,
			FileID:    snap.FileID,
			URLMasked: snap.URLMasked,
			Mode:      snap.Mode,
			Kind:      snap.Kind,
			ExpiresAt: snap.ExpiresAt,
			Status:    snap.Status,
			UpdatedAt: snap.UpdatedAt,
		})
	}
	return out, nil
}

// ClearDirectLinkCache evicts all live in-memory direct-link cache entries in the Unified Delivery Engine.
func (s *Service) ClearDirectLinkCache(ctx context.Context) (int64, error) {
	var cleared int64
	if eng := s.deliveryEngine(); eng != nil {
		cleared = int64(eng.ClearCache())
	}
	// Best-effort cleanup of any legacy rows in SQLite direct_link_cache.
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM direct_link_cache`)
	}
	return cleared, nil
}
