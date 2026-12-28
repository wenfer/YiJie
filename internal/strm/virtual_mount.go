package strm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

const (
	SyncModeStrm    = "strm"
	SyncModeVirtual = "virtual"
)

// VirtualMount represents a unified cloud mount configured either as a managed local .strm mirror
// (recommended for rate-limited drives like 115) or as a legacy native virtual mount.
type VirtualMount struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	PluginID             string `json:"plugin_id"`
	RemotePath           string `json:"remote_path"`
	LibraryID            string `json:"library_id,omitempty"`
	TargetLibraryID      string `json:"target_library_id,omitempty"`
	SyncMode             string `json:"sync_mode"`
	LocalStrmDir         string `json:"local_strm_dir,omitempty"`
	SyncIntervalMins     int    `json:"sync_interval_mins"`
	Enabled              bool   `json:"enabled"`
	SyncCursor           string `json:"sync_cursor,omitempty"`
	LastSyncAt           string `json:"last_sync_at,omitempty"`
	LastAttemptAt        string `json:"last_attempt_at,omitempty"`
	LastFullSyncAt       string `json:"last_full_sync_at,omitempty"`
	NextRetryAt          string `json:"next_retry_at,omitempty"`
	ConsecutiveErrors    int    `json:"consecutive_errors"`
	SyncCheckpointJSON   string `json:"-"`
	HasCheckpoint        bool   `json:"has_checkpoint"`
	InitialSyncCompleted bool   `json:"initial_sync_completed"`
	LastStatus           string `json:"last_status"`
	LastError            string `json:"last_error,omitempty"`
	MountedCount         int    `json:"mounted_count"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

// VirtualMountPatch updates mutable settings of an existing cloud mount.
type VirtualMountPatch struct {
	Name             *string `json:"name,omitempty"`
	SyncMode         *string `json:"sync_mode,omitempty"`
	LocalStrmDir     *string `json:"local_strm_dir,omitempty"`
	SyncIntervalMins *int    `json:"sync_interval_mins,omitempty"`
	Enabled          *bool   `json:"enabled,omitempty"`
}

// RetryCooldownError reports a sync attempt inside a persistent risk-control /
// rate-limit cooldown. Manual sync handlers surface it as HTTP 409 with
// retry_after instead of blocking the request on rb.Wait (R-G05).
type RetryCooldownError struct {
	MountID    string
	RetryAt    time.Time
	RetryAfter time.Duration
}

func (e *RetryCooldownError) Error() string {
	return fmt.Sprintf("网盘目录同步处于冷却退避中，请于 %s 后重试（剩余 %s）",
		e.RetryAt.UTC().Format(time.RFC3339), e.RetryAfter.Round(time.Second))
}

// Unwrap lets callers treat cooldown rejection as rate-limited.
func (e *RetryCooldownError) Unwrap() error { return kernel.ErrRateLimited }

// VirtualMountSyncResult reports counts produced by SyncVirtualMount / SyncVirtualMountWithMode.
type VirtualMountSyncResult struct {
	MountID            string `json:"mount_id"`
	SyncMode           string `json:"sync_mode,omitempty"`
	LocalStrmDir       string `json:"local_strm_dir,omitempty"`
	Mounted            int    `json:"mounted"`
	Updated            int    `json:"updated"`
	Removed            int    `json:"removed"`
	Generated          int    `json:"generated"`
	Skipped            int    `json:"skipped"`
	Deleted            int    `json:"deleted"`
	PagesFetched       int    `json:"pages_fetched"`
	RateLimited        bool   `json:"rate_limited,omitempty"`
	PausedAtCheckpoint bool   `json:"paused_at_checkpoint,omitempty"`
	SyncCursor         string `json:"sync_cursor,omitempty"`
}

var videoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".mov": true, ".avi": true,
	".ts": true, ".m2ts": true, ".webm": true, ".flv": true, ".wmv": true,
	".mpg": true, ".mpeg": true, ".iso": true, ".rmvb": true,
}

func isVirtualMediaEntry(e pluginv2.StorageEntry) bool {
	if e.IsDir {
		return false
	}
	if e.TechProfile != nil && (e.TechProfile.Resolution != "" || e.TechProfile.VideoCodec != "" || e.TechProfile.DurationSec > 0) {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.MimeType)), "video/") {
		return true
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(e.Name)))
	return videoExtensions[ext]
}

// NormalizeSyncMode defaults empty sync modes to "strm".
func NormalizeSyncMode(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return SyncModeStrm, nil
	}
	switch v {
	case SyncModeStrm, SyncModeVirtual:
		return v, nil
	default:
		return "", fmt.Errorf("不支持的同步模式: %q（仅支持 strm 或 virtual）", raw)
	}
}

func (s *Service) defaultLocalStrmDir(libID, mountID string) (string, error) {
	if s.cfg == nil {
		return "", errors.New("config manager unavailable for default local_strm_dir")
	}
	libSeg := strings.TrimSpace(libID)
	if libSeg == "" {
		libSeg = "default"
	}
	libSeg = sanitizeLocalName(libSeg)
	if libSeg == "" {
		libSeg = "default"
	}
	dir := filepath.Join(s.cfg.StrmDir(), libSeg, sanitizeLocalName(mountID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Service) resolveLocalStrmDir(syncMode, libID, mountID, rawDir string) (string, error) {
	if syncMode != SyncModeStrm {
		return strings.TrimSpace(rawDir), nil
	}
	trimmed := strings.TrimSpace(rawDir)
	if trimmed == "" {
		dir, err := s.defaultLocalStrmDir(libID, mountID)
		if err != nil {
			return "", fmt.Errorf("创建默认 strm 目录失败: %w", err)
		}
		return dir, nil
	}
	dir := filepath.Clean(trimmed)
	if err := library.ValidateDirAccessible(dir, true); err != nil {
		return "", err
	}
	return dir, nil
}

// CreateVirtualMount registers a new cloud mount (defaulting to sync_mode="strm" with managed local_strm_dir).
func (s *Service) CreateVirtualMount(ctx context.Context, m VirtualMount) (*VirtualMount, error) {
	m.Name = strings.TrimSpace(m.Name)
	m.PluginID = strings.TrimSpace(m.PluginID)
	m.RemotePath = cleanVirtualPath(m.RemotePath)
	libID := strings.TrimSpace(m.TargetLibraryID)
	if libID == "" {
		libID = strings.TrimSpace(m.LibraryID)
	}
	m.TargetLibraryID = libID
	m.LibraryID = libID
	if m.Name == "" || m.PluginID == "" {
		return nil, errors.New("name and plugin_id required")
	}

	mode, err := NormalizeSyncMode(m.SyncMode)
	if err != nil {
		return nil, err
	}
	m.SyncMode = mode
	if m.SyncIntervalMins < 0 {
		m.SyncIntervalMins = 0
	}

	m.ID = crypto.StableGUID("vmount", m.PluginID+":"+m.RemotePath)
	dir, err := s.resolveLocalStrmDir(m.SyncMode, libID, m.ID, m.LocalStrmDir)
	if err != nil {
		return nil, err
	}
	m.LocalStrmDir = dir

	now := s.now().UTC().Format(time.RFC3339Nano)
	m.LastStatus = "idle"
	m.CreatedAt = now
	m.UpdatedAt = now
	en := 0
	if m.Enabled {
		en = 1
	}

	var libArg any
	if libID != "" {
		libArg = libID
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO virtual_mounts(
			id, name, plugin_id, remote_path, target_library_id, enabled,
			sync_mode, local_strm_dir, sync_interval_mins,
			sync_cursor, last_status, last_error, mounted_count,
			consecutive_errors, sync_checkpoint_json, initial_sync_completed,
			created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '', 'idle', '', 0, 0, '', 0, ?, ?)
	`, m.ID, m.Name, m.PluginID, m.RemotePath, libArg, en, m.SyncMode, m.LocalStrmDir, m.SyncIntervalMins, now, now)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpdateVirtualMount updates mutable configuration of an existing cloud mount.
func (s *Service) UpdateVirtualMount(ctx context.Context, id string, patch VirtualMountPatch) (*VirtualMount, error) {
	cur, err := s.GetVirtualMount(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if name == "" {
			return nil, errors.New("name 不能为空")
		}
		cur.Name = name
	}
	if patch.SyncMode != nil {
		mode, mErr := NormalizeSyncMode(*patch.SyncMode)
		if mErr != nil {
			return nil, mErr
		}
		cur.SyncMode = mode
	}
	if patch.LocalStrmDir != nil {
		cur.LocalStrmDir = *patch.LocalStrmDir
	}
	if cur.SyncMode == SyncModeStrm {
		dir, dErr := s.resolveLocalStrmDir(cur.SyncMode, cur.TargetLibraryID, cur.ID, cur.LocalStrmDir)
		if dErr != nil {
			return nil, dErr
		}
		cur.LocalStrmDir = dir
	}
	if patch.SyncIntervalMins != nil {
		mins := *patch.SyncIntervalMins
		if mins < 0 {
			mins = 0
		}
		cur.SyncIntervalMins = mins
	}
	if patch.Enabled != nil {
		cur.Enabled = *patch.Enabled
	}
	en := 0
	if cur.Enabled {
		en = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE virtual_mounts
		SET name = ?, sync_mode = ?, local_strm_dir = ?, sync_interval_mins = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, cur.Name, cur.SyncMode, cur.LocalStrmDir, cur.SyncIntervalMins, en, now, cur.ID); err != nil {
		return nil, err
	}
	cur.UpdatedAt = now
	return cur, nil
}

// RebindOrphanVirtualMount reclaims an unassigned virtual_mounts row for a library,
// resolving default local_strm_dir when sync_mode is "strm" and resetting sync state.
func (s *Service) RebindOrphanVirtualMount(ctx context.Context, id string, m VirtualMount) (*VirtualMount, error) {
	id = strings.TrimSpace(id)
	libID := strings.TrimSpace(m.TargetLibraryID)
	if libID == "" {
		libID = strings.TrimSpace(m.LibraryID)
	}
	if id == "" || libID == "" {
		return nil, errors.New("mount id and target_library_id required")
	}
	mode, err := NormalizeSyncMode(m.SyncMode)
	if err != nil {
		return nil, err
	}
	syncInterval := m.SyncIntervalMins
	if syncInterval < 0 {
		syncInterval = 0
	}
	dir, err := s.resolveLocalStrmDir(mode, libID, id, m.LocalStrmDir)
	if err != nil {
		return nil, err
	}
	en := 0
	if m.Enabled {
		en = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE virtual_mounts
		SET name = ?, target_library_id = ?, enabled = ?, sync_mode = ?, local_strm_dir = ?, sync_interval_mins = ?,
		    sync_cursor = '', sync_checkpoint_json = '', next_retry_at = NULL, consecutive_errors = 0,
		    initial_sync_completed = 0, last_status = 'idle', last_error = '', mounted_count = 0, updated_at = ?
		WHERE id = ?
	`, strings.TrimSpace(m.Name), libID, en, mode, dir, syncInterval, now, id); err != nil {
		return nil, err
	}
	return s.GetVirtualMount(ctx, id)
}

const selectVirtualMountColumns = `
	id, name, plugin_id, remote_path, COALESCE(target_library_id, ''), enabled,
	COALESCE(sync_mode, 'virtual'), COALESCE(local_strm_dir, ''), COALESCE(sync_interval_mins, 0),
	sync_cursor, COALESCE(last_sync_at, ''), COALESCE(last_attempt_at, ''), COALESCE(last_full_sync_at, ''), COALESCE(next_retry_at, ''),
	COALESCE(consecutive_errors, 0), COALESCE(sync_checkpoint_json, ''), COALESCE(initial_sync_completed, 0),
	last_status, last_error, mounted_count, created_at, updated_at
`

func scanVirtualMountRow(row interface{ Scan(dest ...any) error }) (VirtualMount, error) {
	var m VirtualMount
	var en, initDone int
	err := row.Scan(
		&m.ID, &m.Name, &m.PluginID, &m.RemotePath, &m.TargetLibraryID, &en,
		&m.SyncMode, &m.LocalStrmDir, &m.SyncIntervalMins,
		&m.SyncCursor, &m.LastSyncAt, &m.LastAttemptAt, &m.LastFullSyncAt, &m.NextRetryAt,
		&m.ConsecutiveErrors, &m.SyncCheckpointJSON, &initDone,
		&m.LastStatus, &m.LastError, &m.MountedCount, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return m, err
	}
	if strings.TrimSpace(m.SyncMode) == "" {
		m.SyncMode = SyncModeVirtual
	}
	m.LibraryID = m.TargetLibraryID
	m.Enabled = en != 0
	m.InitialSyncCompleted = initDone != 0
	m.HasCheckpoint = strings.TrimSpace(m.SyncCheckpointJSON) != ""
	return m, nil
}

// ListVirtualMounts returns all configured cloud mounts.
func (s *Service) ListVirtualMounts(ctx context.Context) ([]VirtualMount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+selectVirtualMountColumns+` FROM virtual_mounts ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]VirtualMount, 0)
	for rows.Next() {
		if m, sErr := scanVirtualMountRow(rows); sErr == nil {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

// GetVirtualMount fetches one virtual mount by ID.
func (s *Service) GetVirtualMount(ctx context.Context, id string) (*VirtualMount, error) {
	m, err := scanVirtualMountRow(s.db.QueryRowContext(ctx, `SELECT `+selectVirtualMountColumns+` FROM virtual_mounts WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// DeleteVirtualMount removes a virtual mount record by ID.
func (s *Service) DeleteVirtualMount(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM virtual_mounts WHERE id = ?`, id)
	return err
}

// SyncVirtualMount synchronizes a cloud mount using auto mode (incremental when cursor exists and no checkpoint is pending).
func (s *Service) SyncVirtualMount(ctx context.Context, mountID string) (*VirtualMountSyncResult, error) {
	return s.SyncVirtualMountWithMode(ctx, mountID, "")
}

// SyncVirtualMountWithMode synchronizes a cloud mount in "incremental", "full", or "" (auto) mode
// while enforcing per-plugin serial locking, RateBudget throttling, risk-control circuit breaking,
// and resumable BFS checkpoints.
func (s *Service) SyncVirtualMountWithMode(ctx context.Context, mountID, mode string) (*VirtualMountSyncResult, error) {
	browser := s.getStorageBrowser()
	if browser == nil {
		return nil, errors.New("插件服务未启用")
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "" && mode != "incremental" && mode != "full" {
		return nil, fmt.Errorf("不支持的同步方式: %q", mode)
	}

	runKey := "vmount:" + mountID
	syncCtx, cancel := context.WithCancel(ctx)
	s.taskMu.Lock()
	if s.running[runKey] {
		s.taskMu.Unlock()
		cancel()
		return nil, errors.New("该网盘目录同步任务正在运行中")
	}
	s.running[runKey] = true
	if s.cancels == nil {
		s.cancels = make(map[string]context.CancelFunc)
	}
	s.cancels[runKey] = cancel
	s.taskMu.Unlock()
	defer func() {
		cancel()
		s.taskMu.Lock()
		delete(s.running, runKey)
		delete(s.cancels, runKey)
		s.taskMu.Unlock()
	}()

	mount, err := s.GetVirtualMount(syncCtx, mountID)
	if err != nil {
		return nil, err
	}

	// R-G05: reject manual syncs inside an active cooldown immediately (409 +
	// retry_after) instead of letting the request block on RateBudget.Wait.
	nowUTC := s.now().UTC()
	var mountCooldownUntil time.Time
	if mount.NextRetryAt != "" {
		if retryAt, pErr := time.Parse(time.RFC3339Nano, mount.NextRetryAt); pErr == nil && retryAt.After(nowUTC) {
			mountCooldownUntil = retryAt
		}
	}
	cooldownUntil := mountCooldownUntil
	if rb := s.getRateBudget(); rb != nil {
		st := rb.Status(mount.PluginID)
		if st.InBackoff && st.BackoffUntil.After(nowUTC) && st.BackoffUntil.After(cooldownUntil) {
			cooldownUntil = st.BackoffUntil
		}
		// Only propagate a mount's persisted retry window into the plugin-wide RateBudget
		// when the mount actually hit upstream rate limiting; local transient failures
		// ("failed") only apply to this mount and must not circuit-break sibling mounts or playback.
		if !mountCooldownUntil.IsZero() && strings.EqualFold(strings.TrimSpace(mount.LastStatus), "rate_limited") {
			rb.SetBackoffUntil(mount.PluginID, mountCooldownUntil, mount.ConsecutiveErrors)
		}
	}
	if !cooldownUntil.IsZero() {
		return nil, &RetryCooldownError{MountID: mountID, RetryAt: cooldownUntil, RetryAfter: cooldownUntil.Sub(nowUTC)}
	}

	unlock := s.lockPlugin(mount.PluginID)
	defer unlock()

	if strings.EqualFold(mount.SyncMode, SyncModeStrm) {
		return s.syncVirtualMountToStrm(syncCtx, browser, *mount, mode)
	}
	return s.syncVirtualMountNative(syncCtx, browser, *mount, mode)
}

func (s *Service) syncVirtualMountNative(ctx context.Context, browser StorageBrowser, mount VirtualMount, mode string) (*VirtualMountSyncResult, error) {
	wg := s.getWorkGraph()
	res := &VirtualMountSyncResult{
		MountID:    mount.ID,
		SyncCursor: mount.SyncCursor,
		SyncMode:   SyncModeVirtual,
	}

	// 1. Try incremental WatchChanges when we already hold a sync cursor, not forcing full,
	// and no resumable checkpoint is pending (otherwise WatchChanges completion would wipe it).
	if mode != "full" && strings.TrimSpace(mount.SyncCursor) != "" && strings.TrimSpace(mount.SyncCheckpointJSON) == "" {
		cursor := mount.SyncCursor
		needFull := false
		for {
			// R-M14: pacing moved into Manager.WatchChanges (single RateBudget choke point).
			wc, wErr := browser.WatchChanges(ctx, mount.PluginID, pluginv2.WatchChangesRequest{
				RootPath: mount.RemotePath,
				Cursor:   cursor,
				Limit:    200,
			})
			res.PagesFetched++
			if wErr != nil {
				if errors.Is(wErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					s.persistMountOutcome(context.Background(), mountOutcome{
						mountID:        mount.ID,
						status:         "cancelled",
						errMsg:         wErr.Error(),
						syncCursor:     cursor,
						checkpointJSON: mount.SyncCheckpointJSON,
						initialDone:    mount.InitialSyncCompleted,
					})
					return res, wErr
				}
				if isRiskControlError(wErr) {
					res.RateLimited = true
					s.handleSyncRiskControl(ctx, mount, wErr, mount.SyncCheckpointJSON)
					return res, wErr
				}
				if isUnimplementedError(wErr) && mode == "incremental" && mount.InitialSyncCompleted {
					s.persistMountOutcome(ctx, mountOutcome{
						mountID:     mount.ID,
						status:      "completed",
						success:     true,
						errMsg:      "插件未实现增量监听，已跳过增量同步",
						syncCursor:  mount.SyncCursor,
						initialDone: true,
					})
					return res, nil
				}
				needFull = true
				break
			}
			if rb := s.getRateBudget(); rb != nil {
				rb.RecordSuccess(mount.PluginID)
			}
			if wc.ResetRequired {
				needFull = true
				break
			}
			for _, ch := range wc.Changes {
				switch strings.ToLower(strings.TrimSpace(ch.Op)) {
				case pluginv2.ChangeOpDelete:
					if removed, rErr := s.unmountByProviderRef(ctx, wg, mount.PluginID, ch.RemoteRef); rErr == nil && removed {
						res.Removed++
					}
				case pluginv2.ChangeOpUpsert:
					if ch.Entry == nil || !isVirtualMediaEntry(*ch.Entry) {
						continue
					}
					existed := s.sourceExistsByProviderRef(ctx, mount.PluginID, ch.Entry.RemoteRef)
					if err := s.mountVirtualEntry(ctx, wg, mount, *ch.Entry); err != nil {
						s.handleSyncTransientError(ctx, mount, err, mount.SyncCheckpointJSON)
						return res, err
					}
					if existed {
						res.Updated++
					} else {
						res.Mounted++
					}
				}
			}
			if wc.NextCursor != "" {
				cursor = wc.NextCursor
			}
			if !wc.HasMore {
				res.SyncCursor = cursor
				break
			}
		}
		if !needFull {
			s.persistMountOutcome(ctx, mountOutcome{
				mountID:     mount.ID,
				status:      "completed",
				success:     true,
				syncCursor:  res.SyncCursor,
				initialDone: true,
			})
			return res, nil
		}
	}

	// 2. Full / resumable BFS crawl directly into WorkGraph (zero .strm files written).
	var cp bfsCheckpoint
	if mode != "full" {
		cp, _ = decodeCheckpoint(mount.SyncCheckpointJSON)
	}
	if len(cp.Queue) == 0 {
		cp = bfsCheckpoint{
			Queue:   []bfsDirNode{{RemotePath: mount.RemotePath, Depth: 0}},
			Visited: []string{mount.RemotePath},
		}
	}
	visited := make(map[string]bool, len(cp.Visited)+16)
	for _, v := range cp.Visited {
		visited[v] = true
	}
	buildCP := func(queue []bfsDirNode) string {
		visitedList := make([]string, 0, len(visited))
		for v := range visited {
			visitedList = append(visitedList, v)
		}
		return trimCheckpointJSON(bfsCheckpoint{
			Queue:            queue,
			SeenIncomplete:   cp.SeenIncomplete,
			Visited:          visitedList,
			RootChangeCursor: cp.RootChangeCursor,
		}, checkpointMaxJSONBytes)
	}

	// Diff cleanup is only safe after a complete, untruncated crawl starting from the mount root.
	// Checkpoint resumes, pagination pauses, cancellations and risk-control aborts must never prune.
	fullCrawlFromRoot := mode == "full" || (len(cp.Queue) == 1 && cp.Queue[0].Depth == 0 && cp.Queue[0].PageCursor == "" && !cp.SeenIncomplete)
	seenRefs := make(map[string]bool)

	const maxDepth = 16
	maxPages := s.getMaxPagesPerPass()
	queue := cp.Queue
	for len(queue) > 0 {
		cur := queue[0]
		restQueue := queue[1:]

		for {
			if ctx.Err() != nil {
				pending := append([]bfsDirNode{cur}, restQueue...)
				s.persistMountOutcome(context.Background(), mountOutcome{
					mountID:        mount.ID,
					status:         "cancelled",
					errMsg:         ctx.Err().Error(),
					syncCursor:     mount.SyncCursor,
					checkpointJSON: buildCP(pending),
					initialDone:    mount.InitialSyncCompleted,
				})
				return res, ctx.Err()
			}
			if res.PagesFetched >= maxPages {
				pending := append([]bfsDirNode{cur}, restQueue...)
				res.PausedAtCheckpoint = true
				s.persistMountOutcome(ctx, mountOutcome{
					mountID:        mount.ID,
					status:         "paused",
					errMsg:         fmt.Sprintf("已达单次分页上限（%d 页），已保存断点", maxPages),
					syncCursor:     mount.SyncCursor,
					checkpointJSON: buildCP(pending),
					initialDone:    mount.InitialSyncCompleted,
				})
				return res, nil
			}
			// R-M14: pacing moved into Manager.ListDir (single RateBudget choke point).
			resp, lErr := browser.ListDir(ctx, mount.PluginID, pluginv2.ListDirRequest{
				Path:      cur.RemotePath,
				RemoteRef: cur.RemoteRef,
				Cursor:    cur.PageCursor,
				PageSize:  defaultDirPageSize,
			})
			res.PagesFetched++
			if lErr != nil {
				pending := append([]bfsDirNode{cur}, restQueue...)
				cpRaw := buildCP(pending)
				if errors.Is(lErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					s.persistMountOutcome(context.Background(), mountOutcome{
						mountID:        mount.ID,
						status:         "cancelled",
						errMsg:         lErr.Error(),
						syncCursor:     mount.SyncCursor,
						checkpointJSON: cpRaw,
						initialDone:    mount.InitialSyncCompleted,
					})
					return res, lErr
				}
				if isRiskControlError(lErr) {
					res.RateLimited = true
					s.handleSyncRiskControl(ctx, mount, lErr, cpRaw)
					return res, lErr
				}
				s.handleSyncTransientError(ctx, mount, lErr, cpRaw)
				return res, lErr
			}
			if rb := s.getRateBudget(); rb != nil {
				rb.RecordSuccess(mount.PluginID)
			}
			if cur.Depth == 0 && cp.RootChangeCursor == "" && resp.ChangeCursor != "" {
				cp.RootChangeCursor = resp.ChangeCursor
			}
			for _, e := range resp.Entries {
				if e.IsDir {
					if cur.Depth >= maxDepth {
						continue
					}
					cleanName := strings.TrimPrefix(strings.TrimSpace(e.Name), "/")
					if cleanName == "" || cleanName == "." || cleanName == ".." {
						continue
					}
					childPath := path.Join(cur.RemotePath, cleanName)
					if !visited[childPath] {
						visited[childPath] = true
						restQueue = append(restQueue, bfsDirNode{
							RemotePath: childPath,
							RemoteRef:  strings.TrimSpace(e.RemoteRef),
							Depth:      cur.Depth + 1,
						})
					}
					continue
				}
				if !isVirtualMediaEntry(e) {
					continue
				}
				existed := s.sourceExistsByProviderRef(ctx, mount.PluginID, e.RemoteRef)
				if err := s.mountVirtualEntry(ctx, wg, mount, e); err != nil {
					s.handleSyncTransientError(ctx, mount, err, buildCP(append([]bfsDirNode{cur}, restQueue...)))
					return res, err
				}
				seenRefs[e.RemoteRef] = true
				if existed {
					res.Updated++
				} else {
					res.Mounted++
				}
			}
			if !resp.HasMore || resp.NextCursor == "" {
				break
			}
			cur.PageCursor = resp.NextCursor
		}
		queue = restQueue
	}

	if fullCrawlFromRoot && !res.PausedAtCheckpoint && ctx.Err() == nil && wg != nil {
		removed, dErr := s.softUnmountMissingVirtualRefs(ctx, wg, mount, seenRefs)
		if dErr != nil {
			return res, dErr
		}
		res.Removed += removed
	}

	res.SyncCursor = cp.RootChangeCursor
	nowStr := s.now().UTC().Format(time.RFC3339Nano)
	s.persistMountOutcome(ctx, mountOutcome{
		mountID:        mount.ID,
		status:         "completed",
		success:        true,
		syncCursor:     res.SyncCursor,
		lastFullSyncAt: nowStr,
		checkpointJSON: "",
		initialDone:    true,
	})
	return res, nil
}

// SyncDueVirtualMounts runs incremental synchronization only for enabled mounts whose
// sync_interval_mins > 0 is due and that are NOT in persistent next_retry_at or RateBudget backoff.
func (s *Service) SyncDueVirtualMounts(ctx context.Context, now time.Time) error {
	if s.db == nil || s.getStorageBrowser() == nil {
		return nil
	}
	mounts, err := s.ListVirtualMounts(ctx)
	if err != nil {
		return err
	}
	nowUTC := now.UTC()
	var errs []error
	for _, m := range mounts {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if !m.Enabled || m.SyncIntervalMins <= 0 {
			continue
		}
		if m.NextRetryAt != "" {
			if retryAt, pErr := time.Parse(time.RFC3339Nano, m.NextRetryAt); pErr == nil && nowUTC.Before(retryAt) {
				continue
			}
		}
		if rb := s.getRateBudget(); rb != nil && rb.Status(m.PluginID).InBackoff {
			continue
		}
		if m.LastSyncAt != "" {
			if lastAt, pErr := time.Parse(time.RFC3339Nano, m.LastSyncAt); pErr == nil {
				if nowUTC.Sub(lastAt) < time.Duration(m.SyncIntervalMins)*time.Minute {
					continue
				}
			}
		}
		if _, sErr := s.SyncVirtualMountWithMode(ctx, m.ID, "incremental"); sErr != nil {
			if strings.Contains(sErr.Error(), "正在运行中") {
				continue
			}
			errs = append(errs, fmt.Errorf("virtual mount %s (%s): %w", m.ID, m.Name, sErr))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) mountVirtualEntry(ctx context.Context, wg *kernel.WorkGraph, mount VirtualMount, entry pluginv2.StorageEntry) error {
	fullPath := entry.Name
	if strings.TrimSpace(entry.Path) != "" {
		fullPath = path.Join(entry.Path, entry.Name)
	}
	parsed := mediautil.ParseFilename(fullPath)
	title := strings.TrimSpace(parsed.Title)
	if title == "" {
		title = strings.TrimSuffix(entry.Name, path.Ext(entry.Name))
	}
	if title == "" {
		title = entry.Name
	}

	workKind := kernel.WorkKindMovie
	if strings.EqualFold(parsed.Type, "Episode") {
		workKind = kernel.WorkKindEpisode
	}
	var workID string
	_ = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(work_id, '') FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND work_id != '' LIMIT 1`,
		mount.PluginID, entry.RemoteRef,
	).Scan(&workID)

	if workID == "" {
		if workKind == kernel.WorkKindEpisode {
			// Group episodes under a Series Work (R-M10) and derive a per-episode LocalKey (R-M06).
			seriesTitle := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(title)), " "))
			seriesKey := fmt.Sprintf("virtual:%s:series:%s", mount.PluginID, seriesTitle)
			if parsed.Year > 0 {
				seriesKey += fmt.Sprintf(":%d", parsed.Year)
			}
			if parsed.TMDBID != "" {
				seriesKey += ":tmdb:" + parsed.TMDBID
			}
			series, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
				Kind: kernel.WorkKindSeries,
				CanonicalKeys: kernel.CanonicalKeys{
					TMDB:     parsed.TMDBID,
					IMDB:     parsed.IMDBID,
					LocalKey: seriesKey,
				},
				Title: title,
				Year:  parsed.Year,
			})
			if err != nil {
				return err
			}
			epTitle := fmt.Sprintf("%s S%02dE%02d", title, parsed.Season, parsed.Episode)
			ep, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
				Kind:          kernel.WorkKindEpisode,
				ParentWorkID:  series.ID,
				CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, parsed.Season, parsed.Episode),
				Title:         epTitle,
				Year:          parsed.Year,
				SeasonNumber:  parsed.Season,
				EpisodeNumber: parsed.Episode,
			})
			if err != nil {
				return err
			}
			workID = ep.ID
		} else {
			keys := kernel.CanonicalKeys{
				TMDB:     parsed.TMDBID,
				IMDB:     parsed.IMDBID,
				LocalKey: fmt.Sprintf("virtual:%s:%s", mount.PluginID, entry.RemoteRef),
			}
			work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
				Kind:          workKind,
				CanonicalKeys: keys,
				Title:         title,
				Year:          parsed.Year,
				SeasonNumber:  parsed.Season,
				EpisodeNumber: parsed.Episode,
			})
			if err != nil {
				return err
			}
			workID = work.ID
		}
	}

	tp := kernel.TechProfile{
		Container: strings.TrimPrefix(strings.ToLower(path.Ext(entry.Name)), "."),
		SizeBytes: entry.SizeBytes,
	}
	if entry.TechProfile != nil {
		if entry.TechProfile.Container != "" {
			tp.Container = entry.TechProfile.Container
		}
		tp.VideoCodec = entry.TechProfile.VideoCodec
		tp.AudioCodec = entry.TechProfile.AudioCodec
		tp.Resolution = entry.TechProfile.Resolution
		tp.HDR = entry.TechProfile.HDR
		tp.SubtitleTags = append([]string(nil), entry.TechProfile.SubtitleTags...)
		if entry.TechProfile.SizeBytes > 0 {
			tp.SizeBytes = entry.TechProfile.SizeBytes
		}
		if entry.TechProfile.DurationSec > 0 {
			tp.RuntimeTicks = entry.TechProfile.DurationSec * 10_000_000
		}
	}

	_, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:      workID,
		LibraryID:   mount.TargetLibraryID,
		ProviderID:  mount.PluginID,
		SourceKind:  kernel.SourceKindVirtual,
		RemoteRef:   entry.RemoteRef,
		RootPath:    mount.RemotePath,
		FilePath:    fmt.Sprintf("virtual://%s/%s", mount.PluginID, strings.TrimLeft(entry.RemoteRef, "/")),
		TechProfile: tp,
		Priority:    100,
		HealthState: kernel.HealthHealthy,
	})
	return err
}

// softUnmountMissingVirtualRefs emits TopicSourceRemoved (hard=false) for sources belonging to
// this mount that were absent in a complete full crawl (R-M10). Work and user state are preserved.
// Empty remote listings and partial/truncated listings (<80% of owned active sources when >=5)
// are guarded against accidental mass-unmount.
func (s *Service) softUnmountMissingVirtualRefs(ctx context.Context, wg *kernel.WorkGraph, mount VirtualMount, seen map[string]bool) (int, error) {
	libID := strings.TrimSpace(mount.TargetLibraryID)
	var (
		rows *sql.Rows
		err  error
	)
	if libID == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, remote_ref FROM media_sources
			WHERE provider_id = ? AND source_kind = 'virtual' AND missing = 0
			  AND root_path = ? AND (library_id IS NULL OR library_id = '')
		`, mount.PluginID, mount.RemotePath)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, remote_ref FROM media_sources
			WHERE provider_id = ? AND source_kind = 'virtual' AND missing = 0
			  AND root_path = ? AND library_id = ?
		`, mount.PluginID, mount.RemotePath, libID)
	}
	if err != nil {
		return 0, err
	}
	totalOwned := 0
	var stale []string
	for rows.Next() {
		var id, ref string
		if err := rows.Scan(&id, &ref); err == nil {
			totalOwned++
			if !seen[ref] {
				stale = append(stale, id)
			}
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if len(seen) == 0 && totalOwned > 0 {
		if s.events != nil {
			s.events.RecordAlert(ctx, "warn", "virtual_mount", "VIRTUAL_MASS_WIPE_SKIPPED",
				fmt.Sprintf("挂载 %s 远端返回空列表且已有 %d 条活跃虚拟源，已触发防误清保护跳过卸载", mount.Name, totalOwned))
		}
		return 0, nil
	}
	if totalOwned >= 5 && len(seen)*100 < totalOwned*80 {
		if s.events != nil {
			s.events.RecordAlert(ctx, "warn", "virtual_mount", "VIRTUAL_MASS_WIPE_SKIPPED",
				fmt.Sprintf("挂载 %s 本轮远端可见 %d 条，低于上轮 %d 条的 80%%，已触发防误清保护跳过卸载", mount.Name, len(seen), totalOwned))
		}
		return 0, nil
	}
	removed := 0
	for _, id := range stale {
		if err := wg.UnmountSource(ctx, id, false); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func (s *Service) sourceExistsByProviderRef(ctx context.Context, providerID, remoteRef string) bool {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND missing = 0 LIMIT 1`,
		providerID, remoteRef,
	).Scan(&id)
	return err == nil && id != ""
}

func (s *Service) unmountByProviderRef(ctx context.Context, wg *kernel.WorkGraph, providerID, remoteRef string) (bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM media_sources WHERE provider_id = ? AND remote_ref = ? AND missing = 0 LIMIT 1`,
		providerID, remoteRef,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || id == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := wg.UnmountSource(ctx, id, false); err != nil {
		return false, err
	}
	return true, nil
}

type mountOutcome struct {
	mountID           string
	status            string
	errMsg            string
	syncCursor        string
	lastFullSyncAt    string
	nextRetryAt       string
	consecutiveErrors int
	checkpointJSON    string
	initialDone       bool
	// success marks a completed pass: only then is last_sync_at advanced.
	// Failed/rate-limited/paused/cancelled attempts only record last_attempt_at (R-G05).
	success bool
}

// maxCheckpointIntervalDirs spaces resumable BFS checkpoint writes far enough
// apart that large crawls no longer serialize the full seenSet/visited state
// every 20 directories (R-G14 write amplification).
const maxCheckpointIntervalDirs = 200

// maxCheckpointJSONBytes bounds the serialized checkpoint TEXT. When the
// cumulative SeenPaths/Visited state blows past the budget it is dropped —
// the resumed crawl re-derives both idempotently — instead of writing
// multi-megabyte rows that hammer SQLite WAL and SD/SSD endurance (R-G14).
const maxCheckpointJSONBytes = 4 << 20

// checkpointMaxJSONBytes defaults to maxCheckpointJSONBytes and may be overridden
// in package-internal tests to exercise checkpoint trimming without huge fixtures.
var checkpointMaxJSONBytes = maxCheckpointJSONBytes

func trimCheckpointJSON(cp bfsCheckpoint, maxBytes int) string {
	out := encodeCheckpoint(cp)
	if out == "" || len(out) <= maxBytes {
		return out
	}
	trimmed := cp
	trimmed.Visited = nil // re-crawl is idempotent; rebuild on resume
	out = encodeCheckpoint(trimmed)
	if out == "" || len(out) <= maxBytes {
		return out
	}
	trimmed.SeenPaths = nil
	trimmed.SeenIncomplete = true
	return encodeCheckpoint(trimmed)
}

func (s *Service) persistMountCheckpoint(ctx context.Context, mountID, checkpointJSON string) {
	if s.checkpointPersistHook != nil {
		s.checkpointPersistHook()
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE virtual_mounts SET sync_checkpoint_json = ?, updated_at = ? WHERE id = ?`,
		checkpointJSON, now, mountID); err != nil && s.events != nil {
		// R-G14: checkpoint persistence failures are no longer silently
		// swallowed — a lost checkpoint silently restarts the whole crawl.
		s.events.RecordAlert(ctx, "warn", "strm_sync", "STRM_CHECKPOINT_PERSIST_FAILED",
			fmt.Sprintf("挂载 %s 同步断点持久化失败（恢复时将重新爬取）: %v", mountID, err))
	}
}

func (s *Service) persistMountOutcome(ctx context.Context, o mountOutcome) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	var mountedCount int
	var pluginID, remotePath, syncMode, localDir string
	if err := s.db.QueryRowContext(ctx,
		`SELECT plugin_id, remote_path, COALESCE(sync_mode,'virtual'), COALESCE(local_strm_dir,'') FROM virtual_mounts WHERE id = ?`,
		o.mountID,
	).Scan(&pluginID, &remotePath, &syncMode, &localDir); err == nil {
		if strings.EqualFold(syncMode, SyncModeStrm) && localDir != "" {
			_ = s.db.QueryRowContext(ctx,
				`SELECT COUNT(1) FROM media_sources WHERE provider_id = ? AND root_path = ? AND kind = 'virtual_strm' AND missing = 0`,
				pluginID, filepath.Clean(localDir),
			).Scan(&mountedCount)
		} else {
			_ = s.db.QueryRowContext(ctx,
				`SELECT COUNT(1) FROM media_sources WHERE provider_id = ? AND root_path = ? AND source_kind = 'virtual' AND missing = 0`,
				pluginID, remotePath,
			).Scan(&mountedCount)
		}
	}
	var nextRetryArg, lastFullArg, lastSyncArg any
	if strings.TrimSpace(o.nextRetryAt) != "" {
		nextRetryArg = o.nextRetryAt
	}
	if strings.TrimSpace(o.lastFullSyncAt) != "" {
		lastFullArg = o.lastFullSyncAt
	}
	if o.success {
		lastSyncArg = now
	}
	initVal := 0
	if o.initialDone {
		initVal = 1
	}
	_, _ = s.db.ExecContext(ctx, `
		UPDATE virtual_mounts
		SET sync_cursor = ?,
		    last_sync_at = COALESCE(?, last_sync_at),
		    last_attempt_at = ?,
		    last_full_sync_at = COALESCE(?, last_full_sync_at),
		    next_retry_at = ?,
		    consecutive_errors = ?,
		    sync_checkpoint_json = ?,
		    initial_sync_completed = ?,
		    last_status = ?,
		    last_error = ?,
		    mounted_count = ?,
		    updated_at = ?
		WHERE id = ?
	`, o.syncCursor, lastSyncArg, now, lastFullArg, nextRetryArg, o.consecutiveErrors, o.checkpointJSON, initVal,
		o.status, telemetry.RedactSensitive(o.errMsg), mountedCount, now, o.mountID)
}

func cleanVirtualPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "/"
	}
	c := path.Clean("/" + s)
	if c == "." {
		return "/"
	}
	return c
}
