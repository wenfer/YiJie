//go:build unix

package organize

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
)

type Mode string

const (
	ModeHardlink Mode = "hardlink"
	ModeMove     Mode = "move"
	ModeCopy     Mode = "copy"
)

type WatchDir struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	SourcePath      string `json:"source_path"`
	TargetLibraryID string `json:"target_library_id"`
	TargetRootPath  string `json:"target_root_path"`
	Mode            Mode   `json:"mode"`
	NamingTemplate  string `json:"naming_template"`
	MinSizeMB       int64  `json:"min_size_mb"`
	StableSeconds   int    `json:"stable_seconds"`
	AutoExecute     bool   `json:"auto_execute"`
	Enabled         bool   `json:"enabled"`
	Status          string `json:"status"`
	LastError       string `json:"last_error,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

type OrganizeTask struct {
	ID                string  `json:"id"`
	WatchDirID        string  `json:"watch_dir_id"`
	SourcePath        string  `json:"source_path"`
	SourceSize        int64   `json:"source_size"`
	SourceMtime       int64   `json:"source_mtime"`
	ParsedTitle       string  `json:"parsed_title"`
	ParsedYear        int     `json:"parsed_year,omitempty"`
	ParsedType        string  `json:"parsed_type"`
	ParsedSeason      int     `json:"parsed_season,omitempty"`
	ParsedEpisode     int     `json:"parsed_episode,omitempty"`
	Confidence        float64 `json:"confidence"`
	PlannedMode       string  `json:"planned_mode"`
	ActualMode        string  `json:"actual_mode,omitempty"`
	TargetPath        string  `json:"target_path"`
	TargetLibraryName string  `json:"target_library_name,omitempty"`
	Status            string  `json:"status"`
	Reason            string  `json:"reason,omitempty"`
	RolledBackAt      string  `json:"rolled_back_at,omitempty"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
}

type PreviewItem struct {
	SourcePath        string  `json:"source_path"`
	TargetPath        string  `json:"target_path"`
	TargetLibraryName string  `json:"target_library_name,omitempty"`
	PlannedMode       string  `json:"planned_mode"`
	ParsedTitle       string  `json:"parsed_title"`
	ParsedYear        int     `json:"parsed_year,omitempty"`
	ParsedType        string  `json:"parsed_type"`
	ParsedSeason      int     `json:"parsed_season,omitempty"`
	ParsedEpisode     int     `json:"parsed_episode,omitempty"`
	Confidence        float64 `json:"confidence"`
	NeedsConfirm      bool    `json:"needs_confirm"`
	Conflict          bool    `json:"conflict"`
	Reason            string  `json:"reason,omitempty"`
}

type stabilityEntry struct {
	size      int64
	mtime     int64
	firstSeen time.Time
	// processed marks files already recorded as an organize task for this
	// exact size+mtime, so steady-state polls skip the per-file SQL
	// (R-G13).
	processed bool
	creating  bool   // reserves task creation across concurrent manual/scheduled polls
	root      string // watch root at the time the pending entry was counted
}

// dirScanEntry caches a directory's ModTime and the last time it was fully
// scanned, so processed files can skip stat between periodic full re-scans
// (R-G13). In-place file modifications do not change dir mtime; the periodic
// re-scan bounds how long such a change can go unnoticed.
type dirScanEntry struct {
	mtime       int64
	lastChecked time.Time
}

// fullRescanInterval bounds the staleness of dir-mtime skipping (R-G13).
const fullRescanInterval = 10 * time.Minute

// maxStabilitySeenEntries bounds the in-memory stability watch map (R-M16).
// 50k watched paths × ~100 bytes ≈ 5 MiB, far below the old unbounded growth.
const maxStabilitySeenEntries = 50_000

// Service implements directory watching, stability detection, preview, execution, and single-item rollback (D05).
type Service struct {
	db         *sql.DB
	cfg        *config.Manager
	libSvc     *library.Service
	events     *telemetry.EventStore
	workGraph  *kernel.WorkGraph
	eventBus   *kernel.EventBus
	now        func() time.Time
	freeFn     func(path string) (uint64, error)
	linkFn     func(oldname, newname string) error
	onNewItems func(ctx context.Context, itemIDs []string)
	mu         sync.Mutex
	seen       map[string]stabilityEntry
	dirScan    map[string]dirScanEntry
	// pendingDirs counts unprocessed stability entries per directory. A
	// directory with pending files can NEVER be skipped: stability detection
	// requires re-observing its files every poll (R-G13).
	pendingDirs map[string]int
}

func NewService(db *sql.DB, cfg *config.Manager, libSvc *library.Service, events *telemetry.EventStore) *Service {
	return &Service{
		db:     db,
		cfg:    cfg,
		libSvc: libSvc,
		events: events,
		now:    func() time.Time { return time.Now().UTC() },
		freeFn: diskFreeBytes,
		linkFn: os.Link,
		seen:   make(map[string]stabilityEntry),
	}
}

func (s *Service) WithClock(fn func() time.Time)                   { s.now = fn }
func (s *Service) WithFreeSpaceFn(fn func(string) (uint64, error)) { s.freeFn = fn }
func (s *Service) WithLinkFn(fn func(string, string) error)        { s.linkFn = fn }
func (s *Service) SetOnNewItems(fn func(ctx context.Context, itemIDs []string)) {
	s.onNewItems = fn
}

// SetWorkGraph attaches the canonical WorkGraph for local organize intake mounting.
func (s *Service) SetWorkGraph(wg *kernel.WorkGraph) {
	s.mu.Lock()
	s.workGraph = wg
	s.mu.Unlock()
}

// SetEventBus attaches the kernel EventBus for TopicSourceMounted emissions on organize completion.
func (s *Service) SetEventBus(bus *kernel.EventBus) {
	s.mu.Lock()
	s.eventBus = bus
	s.mu.Unlock()
}

func (s *Service) kernelDeps() (*kernel.WorkGraph, *kernel.EventBus) {
	s.mu.Lock()
	wg, bus := s.workGraph, s.eventBus
	s.mu.Unlock()
	return wg, bus
}

func (s *Service) CreateWatchDir(ctx context.Context, wd WatchDir) (*WatchDir, error) {
	wd.Name = strings.TrimSpace(wd.Name)
	wd.SourcePath = filepath.Clean(strings.TrimSpace(wd.SourcePath))
	wd.TargetRootPath = strings.TrimSpace(wd.TargetRootPath)
	wd.TargetLibraryID = strings.TrimSpace(wd.TargetLibraryID)
	if wd.TargetRootPath != "" {
		wd.TargetRootPath = filepath.Clean(wd.TargetRootPath)
	}
	if wd.Name == "" {
		return nil, errors.New("watch directory name required")
	}
	if wd.Mode != ModeHardlink && wd.Mode != ModeMove && wd.Mode != ModeCopy {
		wd.Mode = ModeHardlink
	}
	if err := library.ValidateDirAccessible(wd.SourcePath, wd.Mode == ModeMove); err != nil {
		return nil, fmt.Errorf("监控目录校验失败: %w", err)
	}
	if wd.TargetRootPath != "" {
		if err := library.ValidateDirAccessible(wd.TargetRootPath, true); err != nil {
			return nil, fmt.Errorf("目标媒体库目录校验失败: %w", err)
		}
		if wd.TargetLibraryID == "" {
			if matched, _, ok := s.resolveLibraryForPath(ctx, wd.TargetRootPath); ok {
				wd.TargetLibraryID = matched.ID
			}
		}
	}
	if wd.MinSizeMB <= 0 {
		wd.MinSizeMB = s.cfg.Get().WatchMinSizeMB
	}
	if wd.StableSeconds <= 0 {
		wd.StableSeconds = s.cfg.Get().WatchStableSeconds
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	wd.ID = crypto.StableGUID("watchdir", wd.SourcePath)
	wd.Status = "active"
	wd.Enabled = true
	wd.CreatedAt = now
	wd.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO watch_dirs(id, name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled, status, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 'active', ?, ?)
	`, wd.ID, wd.Name, wd.SourcePath, wd.TargetLibraryID, wd.TargetRootPath, string(wd.Mode), wd.NamingTemplate, wd.MinSizeMB, wd.StableSeconds, boolInt(wd.AutoExecute), now, now)
	if err != nil {
		return nil, err
	}
	return &wd, nil
}

func (s *Service) ListWatchDirs(ctx context.Context) ([]WatchDir, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled, status, last_error, created_at, updated_at
		FROM watch_dirs ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchDir
	for rows.Next() {
		var w WatchDir
		var autoEx, en int
		if err := rows.Scan(&w.ID, &w.Name, &w.SourcePath, &w.TargetLibraryID, &w.TargetRootPath, &w.Mode, &w.NamingTemplate, &w.MinSizeMB, &w.StableSeconds, &autoEx, &en, &w.Status, &w.LastError, &w.CreatedAt, &w.UpdatedAt); err == nil {
			w.AutoExecute = autoEx != 0
			w.Enabled = en != 0
			out = append(out, w)
		}
	}
	return out, rows.Err()
}

func (s *Service) DeleteWatchDir(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM watch_dirs WHERE id = ?`, id)
	return err
}

func (s *Service) UpdateWatchDir(ctx context.Context, id string, wd WatchDir) (*WatchDir, error) {
	wd.Name = strings.TrimSpace(wd.Name)
	wd.SourcePath = filepath.Clean(strings.TrimSpace(wd.SourcePath))
	wd.TargetRootPath = strings.TrimSpace(wd.TargetRootPath)
	wd.TargetLibraryID = strings.TrimSpace(wd.TargetLibraryID)
	if wd.TargetRootPath != "" {
		wd.TargetRootPath = filepath.Clean(wd.TargetRootPath)
	}
	if wd.Name == "" {
		return nil, errors.New("watch directory name required")
	}
	if wd.Mode != ModeHardlink && wd.Mode != ModeMove && wd.Mode != ModeCopy {
		wd.Mode = ModeHardlink
	}
	if err := library.ValidateDirAccessible(wd.SourcePath, wd.Mode == ModeMove); err != nil {
		return nil, fmt.Errorf("监控目录校验失败: %w", err)
	}
	if wd.TargetRootPath != "" {
		if err := library.ValidateDirAccessible(wd.TargetRootPath, true); err != nil {
			return nil, fmt.Errorf("目标媒体库目录校验失败: %w", err)
		}
		if wd.TargetLibraryID == "" {
			if matched, _, ok := s.resolveLibraryForPath(ctx, wd.TargetRootPath); ok {
				wd.TargetLibraryID = matched.ID
			}
		}
	}
	if wd.MinSizeMB <= 0 {
		wd.MinSizeMB = s.cfg.Get().WatchMinSizeMB
	}
	if wd.StableSeconds <= 0 {
		wd.StableSeconds = s.cfg.Get().WatchStableSeconds
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		UPDATE watch_dirs
		SET name = ?, source_path = ?, target_library_id = ?, target_root_path = ?, mode = ?, naming_template = ?, min_size_mb = ?, stable_seconds = ?, auto_execute = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, wd.Name, wd.SourcePath, wd.TargetLibraryID, wd.TargetRootPath, string(wd.Mode), wd.NamingTemplate, wd.MinSizeMB, wd.StableSeconds, boolInt(wd.AutoExecute), boolInt(wd.Enabled), now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("监控目录不存在")
	}
	return s.getWatchDir(ctx, id)
}

// PollOnce checks all enabled watch directories for newly stabilized media files (FR-02).
func (s *Service) PollOnce(ctx context.Context) (int, error) {
	dirs, err := s.ListWatchDirs(ctx)
	if err != nil {
		return 0, err
	}
	created := 0
	for _, wd := range dirs {
		if !wd.Enabled {
			continue
		}
		if err := library.ValidateDirAccessible(wd.SourcePath, false); err != nil {
			_, _ = s.db.ExecContext(ctx, `UPDATE watch_dirs SET status = 'paused', last_error = ?, updated_at = ? WHERE id = ?`, err.Error(), s.now().UTC().Format(time.RFC3339Nano), wd.ID)
			if s.events != nil {
				s.events.RecordAlert(ctx, "error", "organize", "WATCH_DIR_INACCESSIBLE", fmt.Sprintf("监控目录 %s 不可访问，已暂停: %v", wd.SourcePath, err))
			}
			continue
		}
		if wd.Status != "active" {
			_, _ = s.db.ExecContext(ctx, `UPDATE watch_dirs SET status = 'active', last_error = '', updated_at = ? WHERE id = ?`, s.now().UTC().Format(time.RFC3339Nano), wd.ID)
		}

		minBytes := wd.MinSizeMB * 1024 * 1024
		stableDur := time.Duration(wd.StableSeconds) * time.Second
		now := s.now().UTC()

		// Directory mtime only describes direct entries. Always descend, even
		// through unchanged ancestors, and skip stat only for known processed files.
		scanFiles := make(map[string]bool)
		missing := s.pendingSnapshot(wd.SourcePath)
		complete := true
		_ = filepath.WalkDir(wd.SourcePath, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if walkErr != nil {
				complete = false
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				scanFiles[path] = s.shouldScanDir(path, d, now)
				return nil
			}
			if !isOrganizableVideo(path) {
				return nil
			}

			s.mu.Lock()
			prev, seen := s.seen[path]
			s.mu.Unlock()
			if prev.creating || (prev.processed && !scanFiles[filepath.Dir(path)]) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				delete(missing, path) // A transient stat failure does not imply removal.
				return nil
			}
			if info.Size() < minBytes {
				return nil
			}
			delete(missing, path)

			st := prev
			if !seen || prev.size != info.Size() || prev.mtime != info.ModTime().Unix() {
				// Neither filesystem I/O nor SQLite may hold the shared service lock.
				st = stabilityEntry{size: info.Size(), mtime: info.ModTime().Unix(), firstSeen: now, root: wd.SourcePath}
				st.processed, err = s.hasProcessedTask(ctx, path, st.size, st.mtime)
				if err != nil {
					return nil
				}
			} else if prev.processed || now.Sub(prev.firstSeen) < stableDur {
				return nil
			}

			s.mu.Lock()
			if current, ok := s.seen[path]; ok != seen || current != prev {
				// A concurrent poll observed a newer version or claimed this one.
				s.mu.Unlock()
				return nil
			}
			st.creating = !st.processed && now.Sub(st.firstSeen) >= stableDur
			if !s.setSeenLocked(path, st) {
				s.mu.Unlock()
				return nil
			}
			s.mu.Unlock()
			if !st.creating {
				return nil
			}

			task, err := s.createOrganizeTask(ctx, wd, path, st.size, st.mtime)
			s.mu.Lock()
			if s.seen[path] == st {
				st.creating = false
				st.processed = err == nil
				s.setSeenLocked(path, st)
			}
			s.mu.Unlock()
			if err != nil {
				return nil
			}
			created++
			if wd.AutoExecute && task.Status == "pending" {
				_, _ = s.ExecuteTask(ctx, task.ID)
			}
			return nil
		})
		if complete && ctx.Err() == nil && len(missing) > 0 {
			s.mu.Lock()
			for path, prev := range missing {
				if s.seen[path] == prev {
					s.removeSeenLocked(path)
				}
			}
			s.mu.Unlock()
		}
	}
	return created, nil
}

// shouldScanDir decides whether to re-stat processed files directly in path.
// New files, pending files and subdirectories are always visited.
func (s *Service) shouldScanDir(path string, d fs.DirEntry, now time.Time) bool {
	info, err := d.Info()
	if err != nil {
		return true
	}
	mt := info.ModTime().UnixNano()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirScan == nil {
		s.dirScan = make(map[string]dirScanEntry)
	}
	if e, ok := s.dirScan[path]; ok && e.mtime == mt && now.Sub(e.lastChecked) < fullRescanInterval {
		// Pending stability files require re-observation every poll.
		return s.pendingDirs[path] > 0
	}
	s.dirScan[path] = dirScanEntry{mtime: mt, lastChecked: now}
	return true
}

// A removed or truncated download must release its ancestors' pending counts.
// Snapshot only pending entries so a concurrent poll cannot lose a new version.
func (s *Service) pendingSnapshot(root string) map[string]stabilityEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingDirs[root] == 0 {
		return nil
	}
	pending := make(map[string]stabilityEntry, s.pendingDirs[root])
	for path, st := range s.seen {
		if st.root == root && !st.processed && !st.creating {
			pending[path] = st
		}
	}
	return pending
}

func (s *Service) removeSeenLocked(path string) {
	if st := s.seen[path]; !st.processed {
		s.adjustPendingLocked(path, st.root, -1)
	}
	delete(s.seen, path)
}

// Count transitions into and out of pending, including SQL hits on changed files.
func (s *Service) setSeenLocked(path string, next stabilityEntry) bool {
	prev, exists := s.seen[path]
	if !exists && len(s.seen) >= maxStabilitySeenEntries {
		var oldest string
		var oldestSeen time.Time
		for p, e := range s.seen {
			if !e.creating && (oldest == "" || e.firstSeen.Before(oldestSeen)) {
				oldest, oldestSeen = p, e.firstSeen
			}
		}
		if oldest == "" {
			return false // All slots are reserved by in-flight task creations.
		}
		s.removeSeenLocked(oldest)
	}
	wasPending := exists && !prev.processed
	if wasPending && (next.processed || prev.root != next.root) {
		s.adjustPendingLocked(path, prev.root, -1)
	}
	if !next.processed && (!wasPending || prev.root != next.root) {
		s.adjustPendingLocked(path, next.root, 1)
	}
	s.seen[path] = next
	return true
}

// Count each pending file up to and including its watch root, never above it.
func (s *Service) adjustPendingLocked(path, root string, delta int) {
	if s.pendingDirs == nil {
		s.pendingDirs = make(map[string]int)
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		s.pendingDirs[dir] += delta
		if s.pendingDirs[dir] == 0 {
			delete(s.pendingDirs, dir)
		}
		if dir == root || dir == filepath.Dir(dir) {
			break
		}
	}
}

func (s *Service) hasProcessedTask(ctx context.Context, path string, size, mtime int64) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM organize_tasks WHERE source_path = ? AND source_size = ? AND source_mtime = ? AND status != 'rolled_back')`,
		path, size, mtime,
	).Scan(&exists)
	return exists, err
}

func (s *Service) createOrganizeTask(ctx context.Context, wd WatchDir, srcPath string, size, mtime int64) (*OrganizeTask, error) {
	parsed := mediautil.ParseFilename(srcPath)
	targetRoot, matchedLib, rErr := s.resolveTargetRootAndLib(ctx, wd, parsed)
	var targetPath string
	var err error
	if rErr == nil {
		targetPath, err = BuildTargetPath(targetRoot, wd.NamingTemplate, srcPath, parsed)
	} else {
		err = rErr
	}
	status := "pending"
	reason := ""
	if err != nil {
		status = "failed"
		reason = err.Error()
	} else if parsed.Ambiguous || parsed.Confidence < 0.6 {
		status = "needs_confirm"
		reason = "识别置信度低，等待人工确认: " + parsed.Reason
	} else if _, statErr := os.Stat(targetPath); statErr == nil {
		reason = "目标文件已存在"
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	id := crypto.RandomGUID()
	var yearArg, seaArg, epArg any
	if parsed.Year > 0 {
		yearArg = parsed.Year
	}
	if parsed.Season > 0 {
		seaArg = parsed.Season
	}
	if parsed.Episode > 0 {
		epArg = parsed.Episode
	}

	_, dbErr := s.db.ExecContext(ctx, `
		INSERT INTO organize_tasks(id, watch_dir_id, source_path, source_size, source_mtime, parsed_title, parsed_year, parsed_type, parsed_season, parsed_episode, confidence, planned_mode, target_path, status, reason, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, id, wd.ID, srcPath, size, mtime, parsed.Title, yearArg, parsed.Type, seaArg, epArg, parsed.Confidence, string(wd.Mode), targetPath, status, reason, now, now)
	if dbErr != nil {
		return nil, dbErr
	}
	libName := ""
	if matchedLib != nil {
		libName = matchedLib.Name
	}
	return &OrganizeTask{
		ID:                id,
		WatchDirID:        wd.ID,
		SourcePath:        srcPath,
		SourceSize:        size,
		SourceMtime:       mtime,
		ParsedTitle:       parsed.Title,
		ParsedYear:        parsed.Year,
		ParsedType:        parsed.Type,
		ParsedSeason:      parsed.Season,
		ParsedEpisode:     parsed.Episode,
		Confidence:        parsed.Confidence,
		PlannedMode:       string(wd.Mode),
		TargetPath:        targetPath,
		TargetLibraryName: libName,
		Status:            status,
		Reason:            reason,
		CreatedAt:         now,
		UpdatedAt:         now,
	}, nil
}

// PreviewWatchDir computes read-only organization previews without touching disk (FR-05).
func (s *Service) PreviewWatchDir(ctx context.Context, watchDirID string) ([]PreviewItem, error) {
	wd, err := s.getWatchDir(ctx, watchDirID)
	if err != nil {
		return nil, err
	}
	if err := library.ValidateDirAccessible(wd.SourcePath, false); err != nil {
		return nil, err
	}
	minBytes := wd.MinSizeMB * 1024 * 1024
	var out []PreviewItem
	_ = filepath.WalkDir(wd.SourcePath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !isOrganizableVideo(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() < minBytes {
			return nil
		}
		parsed := mediautil.ParseFilename(path)
		targetRoot, matchedLib, rErr := s.resolveTargetRootAndLib(ctx, *wd, parsed)
		var target string
		var bErr error
		if rErr != nil {
			bErr = rErr
		} else {
			target, bErr = BuildTargetPath(targetRoot, wd.NamingTemplate, path, parsed)
		}
		conflict := false
		reason := parsed.Reason
		if bErr != nil {
			reason = bErr.Error()
		} else if _, stErr := os.Stat(target); stErr == nil {
			conflict = true
			reason = "目标已存在"
		}
		libName := ""
		if matchedLib != nil {
			libName = matchedLib.Name
		}
		out = append(out, PreviewItem{
			SourcePath:        path,
			TargetPath:        target,
			TargetLibraryName: libName,
			PlannedMode:       string(wd.Mode),
			ParsedTitle:       parsed.Title,
			ParsedYear:        parsed.Year,
			ParsedType:        parsed.Type,
			ParsedSeason:      parsed.Season,
			ParsedEpisode:     parsed.Episode,
			Confidence:        parsed.Confidence,
			NeedsConfirm:      parsed.Ambiguous || parsed.Confidence < 0.6,
			Conflict:          conflict,
			Reason:            reason,
		})
		return nil
	})
	return out, nil
}

// ConfirmTask updates a needs_confirm task with user-specified title/year/season/episode and sets status to pending.
func (s *Service) ConfirmTask(ctx context.Context, taskID, title string, year, season, episode int, typ string) (*OrganizeTask, error) {
	t, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	wd, err := s.getWatchDir(ctx, t.WatchDirID)
	if err != nil {
		return nil, err
	}
	if typ != "Episode" {
		typ = "Movie"
	}
	parsed := mediautil.ParsedMedia{
		Title:   strings.TrimSpace(title),
		Year:    year,
		Type:    typ,
		Season:  season,
		Episode: episode,
	}
	targetRoot, _, rErr := s.resolveTargetRootAndLib(ctx, *wd, parsed)
	if rErr != nil {
		return nil, rErr
	}
	target, err := BuildTargetPath(targetRoot, wd.NamingTemplate, t.SourcePath, parsed)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE organize_tasks SET parsed_title = ?, parsed_year = ?, parsed_type = ?, parsed_season = ?, parsed_episode = ?, confidence = 1.0, target_path = ?, status = 'pending', reason = '', updated_at = ?
		WHERE id = ?
	`, parsed.Title, nullableInt(year), parsed.Type, nullableInt(season), nullableInt(episode), target, now, taskID)
	if err != nil {
		return nil, err
	}
	return s.GetTask(ctx, taskID)
}

// ExecuteTask runs a single pending/failed organize task safely (FR-04/05, EX-02/03/14).
func (s *Service) ExecuteTask(ctx context.Context, taskID string) (*OrganizeTask, error) {
	t, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	wd, err := s.getWatchDir(ctx, t.WatchDirID)
	if err != nil {
		return nil, err
	}
	if t.Status == "completed" {
		return t, nil
	}
	if t.Status == "needs_confirm" {
		return nil, errors.New("任务处于待确认状态，请先确认识别信息")
	}

	// Re-check source file exists and has not changed during wait.
	srcInfo, err := os.Stat(t.SourcePath)
	if err != nil {
		return s.failTask(ctx, taskID, fmt.Sprintf("源文件不可访问: %v", err))
	}

	targetRoot, targetLibID := s.resolveRootAndLibraryForTarget(ctx, *wd, t.TargetPath)
	if targetRoot == "" {
		return s.failTask(ctx, taskID, "未找到匹配的媒体库目标根目录，请先在「媒体库」中配置对应目录")
	}

	// Strict path containment check (D17 / FR-04).
	if err := ensureInsideRoot(targetRoot, t.TargetPath); err != nil {
		return s.failTask(ctx, taskID, err.Error())
	}

	// Target already exists -> skip without overwriting (FR-04 / EX-02).
	if _, err := os.Stat(t.TargetPath); err == nil {
		now := s.now().UTC().Format(time.RFC3339Nano)
		_, _ = s.db.ExecContext(ctx, `UPDATE organize_tasks SET status = 'skipped', reason = '目标已存在', updated_at = ? WHERE id = ?`, now, taskID)
		return s.GetTask(ctx, taskID)
	}

	// Check free disk space >= MinFreeSpaceMB (+ source size for copy) (EX-14).
	minFreeBytes := uint64(s.cfg.Get().MinFreeSpaceMB) * 1024 * 1024
	if freeBytes, err := s.freeFn(targetRoot); err == nil {
		needed := minFreeBytes
		if Mode(t.PlannedMode) != ModeHardlink {
			needed += uint64(srcInfo.Size())
		}
		if freeBytes < needed {
			if s.events != nil {
				s.events.RecordAlert(ctx, "error", "organize", "DISK_LOW", fmt.Sprintf("目标目录 %s 可用空间不足，暂停整理", targetRoot))
			}
			return s.failTask(ctx, taskID, "磁盘可用空间不足（EX-14）")
		}
	}

	if err := os.MkdirAll(filepath.Dir(t.TargetPath), 0o755); err != nil {
		return s.failTask(ctx, taskID, fmt.Sprintf("创建目标目录失败: %v", err))
	}
	// Re-verify symlink containment after MkdirAll before writing (V0.1-BLOCK-01).
	if err := ensureInsideRoot(targetRoot, t.TargetPath); err != nil {
		return s.failTask(ctx, taskID, err.Error())
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE organize_tasks SET status = 'executing', updated_at = ? WHERE id = ?`, now, taskID)

	actualMode := Mode(t.PlannedMode)
	reason := ""

	switch actualMode {
	case ModeHardlink:
		err := os.Link(t.SourcePath, t.TargetPath)
		if err != nil {
			if isCrossDeviceErr(err) {
				// FR-04 / EX-03: cross-filesystem hardlink falls back to atomic copy with reason.
				if cErr := atomicCopyFile(ctx, t.SourcePath, t.TargetPath); cErr != nil {
					return s.failTask(ctx, taskID, fmt.Sprintf("跨盘降级复制失败: %v", cErr))
				}
				actualMode = ModeCopy
				reason = "跨文件系统硬链接不可用，已自动改为复制"
			} else {
				return s.failTask(ctx, taskID, fmt.Sprintf("硬链接失败: %v", err))
			}
		}
	case ModeCopy:
		if err := atomicCopyFile(ctx, t.SourcePath, t.TargetPath); err != nil {
			return s.failTask(ctx, taskID, fmt.Sprintf("复制失败: %v", err))
		}
	case ModeMove:
		if err := os.Rename(t.SourcePath, t.TargetPath); err != nil {
			if isCrossDeviceErr(err) {
				if cErr := atomicCopyFile(ctx, t.SourcePath, t.TargetPath); cErr != nil {
					return s.failTask(ctx, taskID, fmt.Sprintf("跨盘移动复制失败: %v", cErr))
				}
				if rmErr := os.Remove(t.SourcePath); rmErr != nil {
					_ = os.Remove(t.TargetPath)
					return s.failTask(ctx, taskID, fmt.Sprintf("移动删除源文件失败: %v", rmErr))
				}
				reason = "跨文件系统移动已通过原子复制+删除完成"
			} else {
				return s.failTask(ctx, taskID, fmt.Sprintf("移动失败: %v", err))
			}
		}
	}

	tgtInfo, err := os.Stat(t.TargetPath)
	if err != nil {
		return s.failTask(ctx, taskID, fmt.Sprintf("验证落盘文件失败: %v", err))
	}
	tgtHash, _ := fastFileHash(t.TargetPath)
	tgtInode := fileInode(tgtInfo)

	doneAt := s.now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE organize_tasks
		SET actual_mode = ?, target_size = ?, target_mtime = ?, target_inode = ?, target_sha256 = ?, status = 'completed', reason = ?, updated_at = ?
		WHERE id = ?
	`, string(actualMode), tgtInfo.Size(), tgtInfo.ModTime().Unix(), tgtInode, tgtHash, reason, doneAt, taskID)
	if err != nil {
		return nil, err
	}

	if s.events != nil {
		s.events.RecordEvent(ctx, "organize_executed", map[string]any{
			"task_id":     taskID,
			"mode":        string(actualMode),
			"result":      "completed",
			"rolled_back": false,
		})
	}
	if s.libSvc != nil && targetLibID != "" {
		if sum, sErr := s.libSvc.ScanLibraryWithOptions(ctx, targetLibID, library.ScanOptions{Trigger: "organize"}); sErr == nil && len(sum.NewItemIDs) > 0 && s.onNewItems != nil {
			s.onNewItems(ctx, sum.NewItemIDs)
		}
	}
	s.syncOrganizedTargetToWorkGraph(ctx, t, targetLibID, targetRoot, tgtInfo)
	return s.GetTask(ctx, taskID)
}

func (s *Service) syncOrganizedTargetToWorkGraph(ctx context.Context, t *OrganizeTask, targetLibID, targetRoot string, tgtInfo os.FileInfo) {
	wg, _ := s.kernelDeps()
	if wg == nil {
		return
	}

	var existingSrcID, existingItemID, existingWorkID string
	_ = s.db.QueryRowContext(ctx,
		`SELECT id, COALESCE(item_id,''), COALESCE(work_id,'') FROM media_sources WHERE file_path = ? AND missing = 0 LIMIT 1`,
		t.TargetPath,
	).Scan(&existingSrcID, &existingItemID, &existingWorkID)

	if existingWorkID != "" {
		// Already linked in WorkGraph (e.g. by libSvc.ScanLibrary).
		return
	}

	parsed := mediautil.ParseFilename(t.TargetPath)
	title := strings.TrimSpace(parsed.Title)
	if title == "" {
		title = strings.TrimSpace(t.ParsedTitle)
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(t.TargetPath), filepath.Ext(t.TargetPath))
	}
	year := parsed.Year
	if year == 0 {
		year = t.ParsedYear
	}

	var (
		workKind     = kernel.WorkKindMovie
		parentWorkID string
		seasonNum    int
		episodeNum   int
	)
	if strings.EqualFold(t.ParsedType, "Episode") || strings.EqualFold(parsed.Type, "Episode") {
		workKind = kernel.WorkKindEpisode
		seasonNum = parsed.Season
		if seasonNum == 0 {
			seasonNum = t.ParsedSeason
		}
		episodeNum = parsed.Episode
		if episodeNum == 0 {
			episodeNum = t.ParsedEpisode
		}
		if parent, pErr := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
			Kind: kernel.WorkKindSeries,
			CanonicalKeys: kernel.CanonicalKeys{
				TMDB:     parsed.TMDBID,
				IMDB:     parsed.IMDBID,
				LocalKey: "local:series:" + strings.ToLower(title),
			},
			Title: title,
			Year:  year,
		}); pErr == nil {
			parentWorkID = parent.ID
		}
	}

	keys := kernel.CanonicalKeys{
		TMDB:     parsed.TMDBID,
		IMDB:     parsed.IMDBID,
		LocalKey: "local:" + t.TargetPath,
	}
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          workKind,
		ParentWorkID:  parentWorkID,
		CanonicalKeys: keys,
		Title:         title,
		Year:          year,
		SeasonNumber:  seasonNum,
		EpisodeNumber: episodeNum,
	})
	if err != nil {
		return
	}

	var sizeBytes int64
	if tgtInfo != nil {
		sizeBytes = tgtInfo.Size()
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(t.TargetPath)), ".")
	_, err = wg.MountSource(ctx, kernel.MountSourceInput{
		ID:              existingSrcID,
		WorkID:          work.ID,
		PreferredItemID: existingItemID,
		LibraryID:       targetLibID,
		ProviderID:      "local",
		SourceKind:      kernel.SourceKindLocal,
		RemoteRef:       t.TargetPath,
		RootPath:        targetRoot,
		FilePath:        t.TargetPath,
		TechProfile: kernel.TechProfile{
			Container: ext,
			SizeBytes: sizeBytes,
		},
		Priority:    120,
		HealthState: kernel.HealthHealthy,
	})
	if err != nil {
		return
	}
}

// RollbackTask safely reverts a single completed organize task (FR-06 / DEC-01).
func (s *Service) RollbackTask(ctx context.Context, taskID string) (*OrganizeTask, error) {
	var (
		t                       OrganizeTask
		tgtSize, tgtMtime       int64
		tgtInode, tgtHash, wdID string
		year, season, ep        sql.NullInt64
		rolledBackAt            sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, watch_dir_id, source_path, source_size, source_mtime, parsed_title, parsed_year, parsed_type, parsed_season, parsed_episode,
		       confidence, planned_mode, actual_mode, target_path, target_size, target_mtime, target_inode, target_sha256, status, reason, rolled_back_at, created_at, updated_at
		FROM organize_tasks WHERE id = ?
	`, taskID).Scan(
		&t.ID, &wdID, &t.SourcePath, &t.SourceSize, &t.SourceMtime, &t.ParsedTitle, &year, &t.ParsedType, &season, &ep,
		&t.Confidence, &t.PlannedMode, &t.ActualMode, &t.TargetPath, &tgtSize, &tgtMtime, &tgtInode, &tgtHash, &t.Status, &t.Reason, &rolledBackAt, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	t.WatchDirID = wdID
	t.ParsedYear = int(year.Int64)
	t.ParsedSeason = int(season.Int64)
	t.ParsedEpisode = int(ep.Int64)
	t.RolledBackAt = rolledBackAt.String

	// Idempotent if already rolled back (FR-06).
	if t.Status == "rolled_back" {
		return &t, nil
	}
	if t.Status != "completed" {
		return nil, errors.New("仅支持回滚已完成的整理任务")
	}

	if Mode(t.ActualMode) == ModeCopy {
		return nil, errors.New("复制方式（copy）整理不提供回滚，请人工核查清理目标副本")
	}

	wd, err := s.getWatchDir(ctx, wdID)
	if err != nil {
		return nil, err
	}
	targetRoot, targetLibID := s.resolveRootAndLibraryForTarget(ctx, *wd, t.TargetPath)
	if targetRoot == "" {
		return nil, errors.New("未找到匹配的媒体库目标根目录，无法校验回滚路径")
	}
	if err := ensureInsideRoot(targetRoot, t.TargetPath); err != nil {
		return nil, err
	}

	info, err := os.Lstat(t.TargetPath)
	if err != nil {
		return nil, fmt.Errorf("目标文件不存在，无法回滚: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("目标文件已被替换为符号链接，拒绝强制回滚")
	}
	// Verify target has not been externally modified: size, mtime, inode, and hash (V0.1-BLOCK-02).
	if info.Size() != tgtSize || info.ModTime().Unix() != tgtMtime {
		return nil, errors.New("目标文件已被外部修改，拒绝强制回滚")
	}
	if tgtInode != "" && fileInode(info) != tgtInode {
		return nil, errors.New("目标文件 inode 已变化，拒绝强制回滚")
	}
	if tgtHash != "" {
		curHash, hErr := fastFileHash(t.TargetPath)
		if hErr != nil {
			return nil, fmt.Errorf("校验目标文件哈希失败，拒绝回滚: %w", hErr)
		}
		if curHash != tgtHash {
			return nil, errors.New("目标文件内容哈希变化，拒绝强制回滚")
		}
	}

	switch Mode(t.ActualMode) {
	case ModeHardlink:
		// Hardlink: remove only the created target link; source file remains untouched (DEC-13).
		if err := os.Remove(t.TargetPath); err != nil {
			return nil, fmt.Errorf("删除整理目标失败: %w", err)
		}
	case ModeCopy:
		return nil, errors.New("复制方式（copy）整理不提供回滚，请人工核查清理目标副本")
	case ModeMove:
		// Move: refuse if source_path now has another file (conflict protection).
		if _, err := os.Stat(t.SourcePath); err == nil {
			return nil, errors.New("原路径已存在同名文件，拒绝覆盖回滚")
		}
		if err := os.MkdirAll(filepath.Dir(t.SourcePath), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(t.TargetPath, t.SourcePath); err != nil {
			if isCrossDeviceErr(err) {
				if cErr := atomicCopyFile(ctx, t.TargetPath, t.SourcePath); cErr != nil {
					return nil, cErr
				}
				_ = os.Remove(t.TargetPath)
			} else {
				return nil, fmt.Errorf("还原移动文件失败: %w", err)
			}
		}
	default:
		return nil, fmt.Errorf("未知执行方式 %q，无法回滚", t.ActualMode)
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `UPDATE organize_tasks SET status = 'rolled_back', rolled_back_at = ?, updated_at = ? WHERE id = ?`, now, now, taskID)
	if err != nil {
		return nil, err
	}

	if s.events != nil {
		s.events.RecordEvent(ctx, "organize_executed", map[string]any{
			"task_id":     taskID,
			"mode":        t.ActualMode,
			"result":      "rolled_back",
			"rolled_back": true,
		})
	}
	if s.libSvc != nil && targetLibID != "" {
		if sum, sErr := s.libSvc.ScanLibraryWithOptions(ctx, targetLibID, library.ScanOptions{Trigger: "organize"}); sErr == nil && len(sum.NewItemIDs) > 0 && s.onNewItems != nil {
			s.onNewItems(ctx, sum.NewItemIDs)
		}
	}
	if wg, _ := s.kernelDeps(); wg != nil {
		var srcID string
		if err := s.db.QueryRowContext(ctx, `SELECT id FROM media_sources WHERE file_path = ? AND missing = 0 LIMIT 1`, t.TargetPath).Scan(&srcID); err == nil && srcID != "" {
			_ = wg.UnmountSource(ctx, srcID, false)
		}
	}
	return s.GetTask(ctx, taskID)
}

func (s *Service) resolveLibraryForPath(ctx context.Context, targetPath string) (library.Library, string, bool) {
	if s.libSvc == nil || strings.TrimSpace(targetPath) == "" {
		return library.Library{}, "", false
	}
	libs, err := s.libSvc.ListLibraries(ctx)
	if err != nil {
		return library.Library{}, "", false
	}
	cleanTarget := filepath.Clean(targetPath)
	var bestLib library.Library
	bestRoot := ""
	for _, l := range libs {
		for _, p := range l.Paths {
			cleanRoot := filepath.Clean(p)
			if cleanRoot == "" {
				continue
			}
			rel, rErr := filepath.Rel(cleanRoot, cleanTarget)
			if rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if len(cleanRoot) > len(bestRoot) {
					bestLib = l
					bestRoot = cleanRoot
				}
			}
		}
	}
	return bestLib, bestRoot, bestRoot != ""
}

func (s *Service) resolveTargetRootAndLib(ctx context.Context, wd WatchDir, parsed mediautil.ParsedMedia) (string, *library.Library, error) {
	wantType := library.TypeMovie
	typeLabel := "电影"
	if parsed.Type == "Episode" {
		wantType = library.TypeSeries
		typeLabel = "剧集"
	}

	if wd.TargetRootPath != "" {
		cleanRoot := filepath.Clean(wd.TargetRootPath)
		if matched, _, ok := s.resolveLibraryForPath(ctx, cleanRoot); ok {
			return cleanRoot, &matched, nil
		}
		if s.libSvc != nil {
			if libs, err := s.libSvc.ListLibraries(ctx); err == nil {
				for _, l := range libs {
					if l.Type != wantType {
						continue
					}
					for _, p := range l.Paths {
						cleanP := filepath.Clean(p)
						rel, rErr := filepath.Rel(cleanRoot, cleanP)
						if rErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
							libCopy := l
							return cleanP, &libCopy, nil
						}
					}
				}
			}
		}
		return cleanRoot, nil, nil
	}

	if s.libSvc == nil {
		return "", nil, errors.New("未配置媒体库服务，无法自动归类")
	}
	libs, err := s.libSvc.ListLibraries(ctx)
	if err != nil {
		return "", nil, err
	}
	for _, candidateType := range []library.LibraryType{wantType, library.TypeOther} {
		for _, l := range libs {
			if l.Type == candidateType && len(l.Paths) > 0 && strings.TrimSpace(l.Paths[0]) != "" {
				libCopy := l
				return filepath.Clean(l.Paths[0]), &libCopy, nil
			}
		}
	}
	return "", nil, fmt.Errorf("未在「媒体库」中配置%s目录，请先在媒体库添加对应路径", typeLabel)
}

func (s *Service) resolveRootAndLibraryForTarget(ctx context.Context, wd WatchDir, targetPath string) (string, string) {
	if matched, matchedRoot, ok := s.resolveLibraryForPath(ctx, targetPath); ok {
		return matchedRoot, matched.ID
	}
	if wd.TargetRootPath != "" {
		return filepath.Clean(wd.TargetRootPath), wd.TargetLibraryID
	}
	return "", wd.TargetLibraryID
}

func (s *Service) ListTasks(ctx context.Context, status string, limit int) ([]OrganizeTask, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, watch_dir_id, source_path, source_size, source_mtime, parsed_title, COALESCE(parsed_year,0), parsed_type, COALESCE(parsed_season,0), COALESCE(parsed_episode,0), confidence, planned_mode, actual_mode, target_path, status, reason, COALESCE(rolled_back_at,''), created_at, updated_at FROM organize_tasks`
	var args []any
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrganizeTask
	for rows.Next() {
		var t OrganizeTask
		if err := rows.Scan(&t.ID, &t.WatchDirID, &t.SourcePath, &t.SourceSize, &t.SourceMtime, &t.ParsedTitle, &t.ParsedYear, &t.ParsedType, &t.ParsedSeason, &t.ParsedEpisode, &t.Confidence, &t.PlannedMode, &t.ActualMode, &t.TargetPath, &t.Status, &t.Reason, &t.RolledBackAt, &t.CreatedAt, &t.UpdatedAt); err == nil {
			if lib, _, ok := s.resolveLibraryForPath(ctx, t.TargetPath); ok {
				t.TargetLibraryName = lib.Name
			}
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

func (s *Service) GetTask(ctx context.Context, id string) (*OrganizeTask, error) {
	var t OrganizeTask
	err := s.db.QueryRowContext(ctx, `
		SELECT id, watch_dir_id, source_path, source_size, source_mtime, parsed_title, COALESCE(parsed_year,0), parsed_type, COALESCE(parsed_season,0), COALESCE(parsed_episode,0), confidence, planned_mode, actual_mode, target_path, status, reason, COALESCE(rolled_back_at,''), created_at, updated_at
		FROM organize_tasks WHERE id = ?
	`, id).Scan(&t.ID, &t.WatchDirID, &t.SourcePath, &t.SourceSize, &t.SourceMtime, &t.ParsedTitle, &t.ParsedYear, &t.ParsedType, &t.ParsedSeason, &t.ParsedEpisode, &t.Confidence, &t.PlannedMode, &t.ActualMode, &t.TargetPath, &t.Status, &t.Reason, &t.RolledBackAt, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if lib, _, ok := s.resolveLibraryForPath(ctx, t.TargetPath); ok {
		t.TargetLibraryName = lib.Name
	}
	return &t, nil
}

func (s *Service) getWatchDir(ctx context.Context, id string) (*WatchDir, error) {
	var w WatchDir
	var autoEx, en int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled, status, last_error, created_at, updated_at
		FROM watch_dirs WHERE id = ?
	`, id).Scan(&w.ID, &w.Name, &w.SourcePath, &w.TargetLibraryID, &w.TargetRootPath, &w.Mode, &w.NamingTemplate, &w.MinSizeMB, &w.StableSeconds, &autoEx, &en, &w.Status, &w.LastError, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return nil, err
	}
	w.AutoExecute = autoEx != 0
	w.Enabled = en != 0
	return &w, nil
}

func (s *Service) failTask(ctx context.Context, taskID, reason string) (*OrganizeTask, error) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE organize_tasks SET status = 'failed', reason = ?, updated_at = ? WHERE id = ?`, reason, now, taskID)
	return nil, errors.New(reason)
}

var illegalFilenameRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

// BuildTargetPath formats a safe target path inside targetRoot (FR-04 / EX-17).
func BuildTargetPath(targetRoot, tmpl, srcPath string, parsed mediautil.ParsedMedia) (string, error) {
	ext := filepath.Ext(srcPath)
	if strings.EqualFold(ext, ".strm") {
		stem := strings.TrimSuffix(filepath.Base(srcPath), ext)
		if inner := filepath.Ext(stem); inner != "" {
			ext = inner + ".strm"
		}
	}
	safeTitle := sanitizeFilenamePart(parsed.Title, 120)
	if safeTitle == "" {
		safeTitle = "Untitled"
	}

	var rel string
	if tmpl == "" {
		if parsed.Type == "Episode" {
			season := parsed.Season
			if season <= 0 {
				season = 1
			}
			dirName := safeTitle
			if parsed.Year > 0 {
				dirName = fmt.Sprintf("%s (%d)", safeTitle, parsed.Year)
			}
			rel = filepath.Join(dirName, fmt.Sprintf("Season %02d", season), fmt.Sprintf("%s S%02dE%02d%s", safeTitle, season, parsed.Episode, ext))
		} else {
			dirName := safeTitle
			if parsed.Year > 0 {
				dirName = fmt.Sprintf("%s (%d)", safeTitle, parsed.Year)
			}
			rel = filepath.Join(dirName, dirName+ext)
		}
	} else {
		r := strings.NewReplacer(
			"{title}", safeTitle,
			"{year}", fmt.Sprintf("%d", parsed.Year),
			"{season}", fmt.Sprintf("%02d", parsed.Season),
			"{episode}", fmt.Sprintf("%02d", parsed.Episode),
			"{ext}", ext,
		)
		rel = r.Replace(tmpl)
		rel = strings.ReplaceAll(rel, " (0)", "")
	}

	joined := filepath.Clean(filepath.Join(targetRoot, rel))
	if err := ensureInsideRoot(targetRoot, joined); err != nil {
		return "", err
	}
	return joined, nil
}

func sanitizeFilenamePart(s string, maxRunes int) string {
	s = illegalFilenameRe.ReplaceAllString(s, "_")
	s = strings.TrimSpace(strings.Trim(s, "."))
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		s = string(runes[:maxRunes])
	}
	return strings.TrimSpace(s)
}

func ensureInsideRoot(root, target string) error {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("目标路径越界或存在路径穿越: %s", target)
	}

	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return fmt.Errorf("解析目标根目录失败: %w", err)
	}

	// Check every existing path component from root to target so a symlink inside targetRoot cannot escape outside realRoot (V0.1-BLOCK-01).
	cur := cleanRoot
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if os.IsNotExist(lErr) {
				break
			}
			return fmt.Errorf("检查目标路径失败: %w", lErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, eErr := filepath.EvalSymlinks(cur)
			if eErr != nil {
				return fmt.Errorf("目标路径包含无法解析的符号链接: %w", eErr)
			}
			rRel, rErr := filepath.Rel(realRoot, resolved)
			if rErr != nil || rRel == ".." || strings.HasPrefix(rRel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("检测到目标目录符号链接越界: %s -> %s", cur, resolved)
			}
		}
	}
	return nil
}

func atomicCopyFile(ctx context.Context, src, dst string) error {
	return atomicCopyFileWithRename(ctx, src, dst, ".yijie-copy-*.tmp", os.Rename)
}

func atomicCopyFileWithRename(ctx context.Context, src, dst, tmpPattern string, renameFn func(oldpath, newpath string) error) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// Use os.CreateTemp (O_CREATE|O_EXCL) so pre-planted temp symlinks cannot be followed (V0.1-SEC-01).
	out, err := os.CreateTemp(filepath.Dir(dst), tmpPattern)
	if err != nil {
		return err
	}
	tmp := out.Name()
	cleanup := true
	defer func() {
		_ = out.Close()
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()

	buf := make([]byte, 256*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rErr := in.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return rErr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := renameFn(tmp, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func fastFileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(h, f, 4*1024*1024); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileInode(info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}

func isCrossDeviceErr(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func diskFreeBytes(path string) (uint64, error) {
	return mediautil.DiskFreeBytes(path)
}

func isOrganizableVideo(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mp4", ".mkv", ".avi", ".mov", ".ts", ".m2ts", ".webm", ".flv", ".wmv", ".m4v", ".mpg", ".mpeg", ".strm":
		return true
	default:
		return false
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}
