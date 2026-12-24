package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/mediautil"
	"yijie/internal/probe"
	"yijie/internal/telemetry"
)

type LibraryType string

const (
	TypeMovie  LibraryType = "movie"
	TypeSeries LibraryType = "series"
	TypeOther  LibraryType = "other"
)

type Library struct {
	ID                 string      `json:"id"`
	Name               string      `json:"name"`
	Type               LibraryType `json:"type"`
	Paths              []string    `json:"paths"`
	CoverPath          string      `json:"cover_path,omitempty"`
	HasCover           bool        `json:"has_cover"`
	CoverAuto          bool        `json:"cover_auto,omitempty"`
	CoverTag           string      `json:"cover_tag,omitempty"`
	ScanStatus         string      `json:"scan_status"`
	ScanIntervalMins   int         `json:"scan_interval_mins"`
	LastScanAt         string      `json:"last_scan_at,omitempty"`
	LastScanCheckpoint string      `json:"last_scan_checkpoint,omitempty"`
	ItemCount          int         `json:"item_count"`
	CreatedAt          string      `json:"created_at"`
	UpdatedAt          string      `json:"updated_at"`
}

func buildLibraryCoverTag(coverPath, updatedAt string) string {
	if strings.TrimSpace(coverPath) == "" {
		return ""
	}
	return crypto.StableGUID("libcover", coverPath+":"+updatedAt)[:12]
}

type MediaItem struct {
	ID              string   `json:"id"`
	LibraryID       string   `json:"library_id"`
	ParentID        string   `json:"parent_id,omitempty"`
	SeriesID        string   `json:"series_id,omitempty"`
	SeasonID        string   `json:"season_id,omitempty"`
	Type            string   `json:"type"`
	Title           string   `json:"title"`
	OriginalTitle   string   `json:"original_title,omitempty"`
	SortTitle       string   `json:"sort_title,omitempty"`
	Overview        string   `json:"overview,omitempty"`
	Year            int      `json:"year,omitempty"`
	PremiereDate    string   `json:"premiere_date,omitempty"`
	SeasonNumber    int      `json:"season_number,omitempty"`
	EpisodeNumber   int      `json:"episode_number,omitempty"`
	RuntimeTicks    int64    `json:"runtime_ticks"`
	TMDBID          string   `json:"tmdb_id,omitempty"`
	IMDBID          string   `json:"imdb_id,omitempty"`
	Genres          []string `json:"genres"`
	Studios         []string `json:"studios"`
	Tags            []string `json:"tags"`
	OfficialRating  string   `json:"official_rating,omitempty"`
	CommunityRating float64  `json:"community_rating,omitempty"`
	PosterPath      string   `json:"poster_path,omitempty"`
	BackdropPath    string   `json:"backdrop_path,omitempty"`
	ThumbPath       string   `json:"thumb_path,omitempty"`
	NFOPath         string   `json:"nfo_path,omitempty"`
	ScrapeStatus    string   `json:"scrape_status"`
	ScrapeError     string   `json:"scrape_error,omitempty"`
	LockedFields    []string `json:"locked_fields"`
	Missing         bool     `json:"missing"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

type MediaSource struct {
	ID           string `json:"id"`
	ItemID       string `json:"item_id"`
	LibraryID    string `json:"library_id"`
	RootPath     string `json:"root_path"`
	FilePath     string `json:"file_path"`
	Kind         string `json:"kind"` // local, http_strm, virtual_strm
	StrmTarget   string `json:"strm_target,omitempty"`
	PluginID     string `json:"plugin_id,omitempty"`
	PluginFileID string `json:"plugin_file_id,omitempty"`
	Container    string `json:"container"`
	VideoCodec   string `json:"video_codec,omitempty"`
	AudioCodec   string `json:"audio_codec,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	Bitrate      int64  `json:"bitrate,omitempty"`
	SizeBytes    int64  `json:"size_bytes"`
	MtimeUnix    int64  `json:"mtime_unix"`
	RuntimeTicks int64  `json:"runtime_ticks"`
	ProbeStatus  string `json:"probe_status"`
	ProbeError   string `json:"probe_error,omitempty"`
	Missing      bool   `json:"missing"`
}

type ExternalSubtitle struct {
	ID          string `json:"id"`
	SourceID    string `json:"source_id"`
	ItemID      string `json:"item_id"`
	StreamIndex int    `json:"stream_index"`
	FilePath    string `json:"file_path"`
	Language    string `json:"language"`
	Title       string `json:"title"`
	Codec       string `json:"codec"`
	IsDefault   bool   `json:"is_default"`
}

type ScanSummary struct {
	LibraryID   string   `json:"library_id"`
	TotalFiles  int      `json:"total_files"`
	Added       int      `json:"added"`
	Updated     int      `json:"updated"`
	Skipped     int      `json:"skipped"`
	Missing     int      `json:"missing"`
	DurationMs  int64    `json:"duration_ms"`
	ResumedFrom string   `json:"resumed_from,omitempty"`
	NewItemIDs  []string `json:"new_item_ids,omitempty"`
	InitialSync bool     `json:"initial_sync,omitempty"`
}

// ScanOptions configures ScanLibraryWithOptions for local and managed cloud .strm mirror scans.
type ScanOptions struct {
	FullRescan   bool
	Trigger      string
	BatchID      string
	InitialSync  bool
	ProviderHint string
}

var knownVideoContainers = map[string]bool{
	"mp4": true, "mkv": true, "avi": true, "mov": true, "m4v": true,
	"ts": true, "m2ts": true, "webm": true, "flv": true, "wmv": true,
	"mpg": true, "mpeg": true, "iso": true, "rmvb": true, "m3u8": true,
}

var videoExtensions = map[string]bool{
	".mp4": true, ".mkv": true, ".avi": true, ".mov": true, ".ts": true,
	".m2ts": true, ".webm": true, ".flv": true, ".wmv": true, ".m4v": true,
	".mpg": true, ".mpeg": true, ".strm": true,
}

var subtitleExtensions = map[string]string{
	".srt": "srt",
	".vtt": "vtt",
	".ass": "ass",
	".ssa": "ssa",
}

var ErrScanInProgress = errors.New("媒体库正在扫描中")

// Service manages media libraries, scanning, items, sources, and subtitles (D04).
type Service struct {
	db              *sql.DB
	cfg             *config.Manager
	events          *telemetry.EventStore
	kernelMu        sync.RWMutex
	workGraph       *kernel.WorkGraph
	eventBus        *kernel.EventBus
	onScanCompleted func(libraryID string, sum *ScanSummary)
	scanMu          sync.Mutex
	scanning        map[string]bool
}

// SetWorkGraph attaches the canonical WorkGraph for local intake syncing.
func (s *Service) SetWorkGraph(wg *kernel.WorkGraph) {
	s.kernelMu.Lock()
	s.workGraph = wg
	s.kernelMu.Unlock()
}

// SetEventBus attaches the kernel EventBus for TopicSourceMounted / TopicSourceRemoved emissions.
func (s *Service) SetEventBus(bus *kernel.EventBus) {
	s.kernelMu.Lock()
	s.eventBus = bus
	s.kernelMu.Unlock()
}

func (s *Service) getWorkGraph() *kernel.WorkGraph {
	s.kernelMu.RLock()
	wg := s.workGraph
	s.kernelMu.RUnlock()
	return wg
}

func (s *Service) getEventBus() *kernel.EventBus {
	s.kernelMu.RLock()
	bus := s.eventBus
	s.kernelMu.RUnlock()
	return bus
}

// SetOnScanCompleted registers a unified post-scan hook invoked after every completed ScanLibraryWithOptions pass.
func (s *Service) SetOnScanCompleted(fn func(libraryID string, sum *ScanSummary)) {
	s.kernelMu.Lock()
	s.onScanCompleted = fn
	s.kernelMu.Unlock()
}

func (s *Service) getOnScanCompleted() func(libraryID string, sum *ScanSummary) {
	s.kernelMu.RLock()
	fn := s.onScanCompleted
	s.kernelMu.RUnlock()
	return fn
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore) *Service {
	if db != nil {
		// Reset stale 'scanning' status left by an interrupted process restart.
		_, _ = db.Exec(`UPDATE libraries SET scan_status = 'idle' WHERE scan_status = 'scanning'`)
	}
	return &Service{
		db:       db,
		cfg:      cfg,
		events:   events,
		scanning: make(map[string]bool),
	}
}

// ValidateDirAccessible ensures a path exists, is a directory, and is readable (and optionally writable).
func ValidateDirAccessible(dir string, requireWrite bool) error {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) {
		return fmt.Errorf("路径必须为绝对路径: %s", dir)
	}
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("目录不存在: %s", clean)
		}
		return fmt.Errorf("无法访问目录 %s: %w", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("目标不是目录: %s", clean)
	}
	if _, err := os.ReadDir(clean); err != nil {
		return fmt.Errorf("目录不可读 %s: %w", clean, err)
	}
	if requireWrite {
		tmp, err := os.CreateTemp(clean, ".yijie_write_test_*")
		if err != nil {
			return fmt.Errorf("目录不可写 %s: %w", clean, err)
		}
		name := tmp.Name()
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	return nil
}

func (s *Service) CreateLibrary(ctx context.Context, name string, typ LibraryType, paths []string) (*Library, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("媒体库名称不能为空")
	}
	if typ != TypeMovie && typ != TypeSeries && typ != TypeOther {
		return nil, errors.New("媒体库类型仅支持 movie、series 或 other")
	}
	cleanPaths := make([]string, 0, len(paths))
	seen := make(map[string]bool)
	for _, p := range paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		cp := filepath.Clean(trimmed)
		if err := ValidateDirAccessible(cp, false); err != nil {
			return nil, err
		}
		if !seen[cp] {
			seen[cp] = true
			cleanPaths = append(cleanPaths, cp)
		}
	}
	pathsRaw, _ := json.Marshal(cleanPaths)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := crypto.StableGUID("library", string(typ)+":"+name+":"+strings.Join(cleanPaths, "|"))
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO libraries(id, name, type, paths_json, scan_status, created_at, updated_at) VALUES(?, ?, ?, ?, 'idle', ?, ?)`,
		id, name, string(typ), string(pathsRaw), now, now,
	)
	if err != nil {
		return nil, err
	}
	return &Library{
		ID:         id,
		Name:       name,
		Type:       typ,
		Paths:      cleanPaths,
		ScanStatus: "idle",
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

func (s *Service) ListLibraries(ctx context.Context) ([]Library, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT l.id, l.name, l.type, l.paths_json, COALESCE(l.cover_path,''), l.scan_status, COALESCE(l.scan_interval_mins,0), COALESCE(l.last_scan_at,''), COALESCE(l.last_scan_checkpoint,''), l.created_at, l.updated_at,
		       (SELECT COUNT(1) FROM media_items m WHERE m.library_id = l.id AND m.missing = 0 AND m.type IN ('Movie','Series','Video'))
		FROM libraries l
		ORDER BY l.created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Library
	for rows.Next() {
		var lib Library
		var pathsRaw string
		if err := rows.Scan(&lib.ID, &lib.Name, &lib.Type, &pathsRaw, &lib.CoverPath, &lib.ScanStatus, &lib.ScanIntervalMins, &lib.LastScanAt, &lib.LastScanCheckpoint, &lib.CreatedAt, &lib.UpdatedAt, &lib.ItemCount); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(pathsRaw), &lib.Paths)
		lib.CoverPath = strings.TrimSpace(lib.CoverPath)
		lib.HasCover = lib.CoverPath != ""
		lib.CoverAuto = IsAutoCoverPath(lib.CoverPath)
		lib.CoverTag = buildLibraryCoverTag(lib.CoverPath, lib.UpdatedAt)
		out = append(out, lib)
	}
	return out, rows.Err()
}

func (s *Service) GetLibrary(ctx context.Context, id string) (*Library, error) {
	var lib Library
	var pathsRaw string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, type, paths_json, COALESCE(cover_path,''), scan_status, COALESCE(scan_interval_mins,0), COALESCE(last_scan_at,''), COALESCE(last_scan_checkpoint,''), created_at, updated_at FROM libraries WHERE id = ?`,
		id,
	).Scan(&lib.ID, &lib.Name, &lib.Type, &pathsRaw, &lib.CoverPath, &lib.ScanStatus, &lib.ScanIntervalMins, &lib.LastScanAt, &lib.LastScanCheckpoint, &lib.CreatedAt, &lib.UpdatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(pathsRaw), &lib.Paths)
	lib.CoverPath = strings.TrimSpace(lib.CoverPath)
	lib.HasCover = lib.CoverPath != ""
	lib.CoverAuto = IsAutoCoverPath(lib.CoverPath)
	lib.CoverTag = buildLibraryCoverTag(lib.CoverPath, lib.UpdatedAt)
	return &lib, nil
}

func (s *Service) UpdateLibrary(ctx context.Context, id, name string, paths []string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("媒体库名称不能为空")
	}
	cleanPaths := make([]string, 0, len(paths))
	seen := make(map[string]bool)
	for _, p := range paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		cp := filepath.Clean(trimmed)
		if err := ValidateDirAccessible(cp, false); err != nil {
			return err
		}
		if !seen[cp] {
			seen[cp] = true
			cleanPaths = append(cleanPaths, cp)
		}
	}
	pathsRaw, _ := json.Marshal(cleanPaths)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE libraries SET name = ?, paths_json = ?, updated_at = ? WHERE id = ?`, name, string(pathsRaw), now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("媒体库不存在")
	}
	return nil
}

func (s *Service) SetScanInterval(ctx context.Context, id string, mins int) error {
	if mins < 0 {
		mins = 0
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE libraries SET scan_interval_mins = ?, updated_at = ? WHERE id = ?`, mins, now, id)
	return err
}

func (s *Service) SaveLibraryCover(ctx context.Context, id string, data []byte) (string, error) {
	if _, err := s.GetLibrary(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("媒体库不存在")
		}
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("封面图片不能为空")
	}
	if len(data) > 10<<20 {
		return "", errors.New("封面图片不能超过 10MB")
	}
	ext := ""
	switch http.DetectContentType(data) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	default:
		return "", errors.New("仅支持 JPG / PNG / WebP / GIF 格式图片")
	}
	if s.cfg == nil {
		return "", errors.New("配置服务未启用")
	}
	dir := s.cfg.LibraryCoversDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create library covers dir: %w", err)
	}
	dstPath := filepath.Join(dir, id+ext)
	tmpPath := dstPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return "", fmt.Errorf("write cover tmp: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("save cover file: %w", err)
	}
	return s.SetLibraryCover(ctx, id, dstPath)
}

func (s *Service) SetLibraryCover(ctx context.Context, id, coverPath string) (string, error) {
	var oldCover string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(cover_path,'') FROM libraries WHERE id = ?`, id).Scan(&oldCover); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("媒体库不存在")
		}
		return "", err
	}
	coverPath = strings.TrimSpace(coverPath)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE libraries SET cover_path = ?, updated_at = ? WHERE id = ?`, coverPath, now, id); err != nil {
		return "", err
	}
	s.removeManagedCoverFile(oldCover, coverPath)
	return buildLibraryCoverTag(coverPath, now), nil
}

func (s *Service) ClearLibraryCover(ctx context.Context, id string) error {
	_, err := s.SetLibraryCover(ctx, id, "")
	return err
}

func (s *Service) removeManagedCoverFile(oldCover, keepCover string) {
	oldCover = strings.TrimSpace(oldCover)
	if oldCover == "" || oldCover == strings.TrimSpace(keepCover) || s.cfg == nil {
		return
	}
	coversDir := filepath.Clean(s.cfg.LibraryCoversDir())
	cleanOld := filepath.Clean(oldCover)
	if strings.HasPrefix(cleanOld, coversDir+string(os.PathSeparator)) {
		_ = os.Remove(cleanOld)
	}
}

func (s *Service) DeleteLibrary(ctx context.Context, id string) error {
	var oldCover string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(cover_path,'') FROM libraries WHERE id = ?`, id).Scan(&oldCover)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM virtual_mounts WHERE target_library_id = ?`, id)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM libraries WHERE id = ?`, id); err != nil {
		return err
	}
	s.removeManagedCoverFile(oldCover, "")
	return nil
}

type scannedFile struct {
	rootPath string
	filePath string
	size     int64
	mtime    int64
}

// ScanLibrary performs an incremental or resumable full scan (FR-08, FR-09).
func (s *Service) ScanLibrary(ctx context.Context, libraryID string, fullRescan bool) (*ScanSummary, error) {
	return s.ScanLibraryWithOptions(ctx, libraryID, ScanOptions{
		FullRescan: fullRescan,
		Trigger:    "library_scan",
	})
}

// collectScanRoots returns library local paths plus any enabled virtual_mounts local_strm_dir roots
// without mutating libraries.paths_json. Disabled mount roots are returned separately so missing-marking skips them.
func (s *Service) collectScanRoots(ctx context.Context, lib *Library) (roots []string, disabledMountRoots map[string]bool) {
	disabledMountRoots = make(map[string]bool)
	seen := make(map[string]bool, len(lib.Paths))
	for _, p := range lib.Paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		cp := filepath.Clean(trimmed)
		if !seen[cp] {
			seen[cp] = true
			roots = append(roots, cp)
		}
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(local_strm_dir, ''), enabled
		FROM virtual_mounts
		WHERE target_library_id = ? AND sync_mode = 'strm' AND COALESCE(local_strm_dir, '') != ''
	`, lib.ID)
	if err != nil {
		return roots, disabledMountRoots
	}
	defer rows.Close()
	for rows.Next() {
		var dir string
		var en int
		if err := rows.Scan(&dir, &en); err != nil {
			continue
		}
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		cp := filepath.Clean(trimmed)
		if en == 0 {
			if !seen[cp] {
				disabledMountRoots[cp] = true
			}
			continue
		}
		if !seen[cp] {
			seen[cp] = true
			roots = append(roots, cp)
		}
	}
	return roots, disabledMountRoots
}

// ScanLibraryWithOptions performs an incremental or resumable full local scan (including managed .strm mirror roots).
func (s *Service) ScanLibraryWithOptions(ctx context.Context, libraryID string, opts ScanOptions) (*ScanSummary, error) {
	fullRescan := opts.FullRescan
	start := time.Now()
	s.scanMu.Lock()
	if s.scanning == nil {
		s.scanning = make(map[string]bool)
	}
	if s.scanning[libraryID] {
		s.scanMu.Unlock()
		return nil, ErrScanInProgress
	}
	s.scanning[libraryID] = true
	s.scanMu.Unlock()
	defer func() {
		s.scanMu.Lock()
		delete(s.scanning, libraryID)
		s.scanMu.Unlock()
	}()

	lib, err := s.GetLibrary(ctx, libraryID)
	if err != nil {
		return nil, err
	}

	_, _ = s.db.ExecContext(ctx, `UPDATE libraries SET scan_status = 'scanning', updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), libraryID)
	defer func() {
		// If still marked scanning on abnormal exit, keep checkpoint and revert status to idle.
		_, _ = s.db.ExecContext(context.Background(), `UPDATE libraries SET scan_status = 'idle', updated_at = ? WHERE id = ? AND scan_status = 'scanning'`, time.Now().UTC().Format(time.RFC3339Nano), libraryID)
	}()

	// Pre-check mount roots (FR-09: mount failure must alert and NOT wipe library items).
	scanRoots, disabledMountRoots := s.collectScanRoots(ctx, lib)
	var accessibleRoots []string
	var inaccessibleRoots []string
	for _, root := range scanRoots {
		if err := ValidateDirAccessible(root, false); err != nil {
			inaccessibleRoots = append(inaccessibleRoots, root)
			if s.events != nil {
				s.events.RecordAlert(ctx, "error", "library", "MOUNT_UNAVAILABLE", fmt.Sprintf("媒体库 %s 路径不可用，跳过缺失清理以防误删: %s (%v)", lib.Name, root, err))
			}
		} else {
			accessibleRoots = append(accessibleRoots, root)
		}
	}

	var discovered []scannedFile
	seenPaths := make(map[string]bool)
	dirFiles := make(map[string]map[string]struct{})
	dirSubtitles := make(map[string][]string)

	for _, root := range accessibleRoots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") || d.Name() == "@eaDir" {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			ext := strings.ToLower(filepath.Ext(name))
			dir := filepath.Dir(path)
			if videoExtensions[ext] {
				info, err := d.Info()
				if err != nil {
					return nil
				}
				discovered = append(discovered, scannedFile{
					rootPath: root,
					filePath: path,
					size:     info.Size(),
					mtime:    info.ModTime().Unix(),
				})
				seenPaths[path] = true
				return nil
			}
			if _, ok := subtitleExtensions[ext]; ok {
				dirSubtitles[dir] = append(dirSubtitles[dir], name)
				return nil
			}
			if ext == ".nfo" || ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" {
				m := dirFiles[dir]
				if m == nil {
					m = make(map[string]struct{})
					dirFiles[dir] = m
				}
				m[name] = struct{}{}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for dir := range dirSubtitles {
		sort.Strings(dirSubtitles[dir])
	}

	sort.Slice(discovered, func(i, j int) bool { return discovered[i].filePath < discovered[j].filePath })

	// Load existing local/disk sources for incremental comparison; never treat native cloud virtual sources (virtual://) as missing during local scan.
	existing := make(map[string]struct {
		id       string
		itemID   string
		rootPath string
		size     int64
		mtime    int64
		missing  bool
	})
	rows, err := s.db.QueryContext(ctx, `SELECT id, item_id, COALESCE(root_path,''), file_path, size_bytes, mtime_unix, missing FROM media_sources WHERE library_id = ? AND file_path NOT LIKE 'virtual://%'`, libraryID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, itemID, rp, fp string
		var sz, mt int64
		var miss int
		if err := rows.Scan(&id, &itemID, &rp, &fp, &sz, &mt, &miss); err == nil {
			existing[fp] = struct {
				id       string
				itemID   string
				rootPath string
				size     int64
				mtime    int64
				missing  bool
			}{id: id, itemID: itemID, rootPath: filepath.Clean(rp), size: sz, mtime: mt, missing: miss != 0}
		}
	}
	_ = rows.Close()

	summary := &ScanSummary{
		LibraryID:   libraryID,
		TotalFiles:  len(discovered),
		ResumedFrom: lib.LastScanCheckpoint,
	}

	batchID := strings.TrimSpace(opts.BatchID)
	if batchID == "" {
		batchID = libraryID + ":" + strconv.FormatInt(start.UTC().UnixNano(), 36)
	}
	trigger := strings.TrimSpace(opts.Trigger)
	if trigger == "" {
		trigger = "library_scan"
	}
	initialSync := opts.InitialSync || (strings.TrimSpace(lib.LastScanAt) == "" && trigger != "organize")
	summary.InitialSync = initialSync

	resumePast := !fullRescan || lib.LastScanCheckpoint == ""
	ffprobeBin := s.cfg.Get().FFprobePath

	type pendingScanFile struct {
		file      scannedFile
		existed   bool
		recovered bool
	}
	var toProcess []pendingScanFile
	for _, f := range discovered {
		if !resumePast {
			if f.filePath <= lib.LastScanCheckpoint {
				if _, ok := existing[f.filePath]; ok {
					summary.Skipped++
					continue
				}
			}
			resumePast = true
		}

		ex, existed := existing[f.filePath]
		isStrm := strings.EqualFold(filepath.Ext(f.filePath), ".strm")
		sizeMatch := ex.size == f.size || isStrm
		if existed && !fullRescan && sizeMatch && ex.mtime == f.mtime && !ex.missing {
			summary.Skipped++
			continue
		}
		toProcess = append(toProcess, pendingScanFile{file: f, existed: existed, recovered: existed && ex.missing})
	}

	// Probe/parse in chunks outside SQLite transactions, then write each chunk in a short batchTx (prevents SQLITE_BUSY during slow ffprobe).
	const scanBatchSize = 200
	ensuredSeriesSeasons := make(map[string]bool)
	scanCtx := &scanWalkContext{
		dirFiles:             dirFiles,
		dirSubtitles:         dirSubtitles,
		ensuredSeriesSeasons: ensuredSeriesSeasons,
	}

	for startIdx := 0; startIdx < len(toProcess); startIdx += scanBatchSize {
		endIdx := startIdx + scanBatchSize
		if endIdx > len(toProcess) {
			endIdx = len(toProcess)
		}
		chunk := toProcess[startIdx:endIdx]

		if ctx.Err() != nil {
			_, _ = s.db.ExecContext(context.Background(), `UPDATE libraries SET last_scan_checkpoint = ?, updated_at = ? WHERE id = ?`,
				chunk[0].file.filePath, time.Now().UTC().Format(time.RFC3339Nano), libraryID)
			return summary, ctx.Err()
		}

		prepared := make([]preparedMediaFile, 0, len(chunk))
		for _, item := range chunk {
			if ctx.Err() != nil {
				_, _ = s.db.ExecContext(context.Background(), `UPDATE libraries SET last_scan_checkpoint = ?, updated_at = ? WHERE id = ?`,
					item.file.filePath, time.Now().UTC().Format(time.RFC3339Nano), libraryID)
				return summary, ctx.Err()
			}
			prepared = append(prepared, prepareMediaFile(ctx, item.file, item.existed, ffprobeBin, scanCtx))
		}

		var batchTx *sql.Tx
		if tx, txErr := s.db.BeginTx(ctx, nil); txErr == nil {
			batchTx = tx
		}
		var exec sqlExec = s.db
		if batchTx != nil {
			exec = batchTx
		}

		batchHadErr := false
		type batchSyncEntry struct {
			itemID    string
			emitMount bool
		}
		batchEntries := make([]batchSyncEntry, 0, len(prepared))
		for idx, prep := range prepared {
			itemID, isNew, uErr := s.upsertPreparedMediaFile(ctx, exec, lib, prep, scanCtx)
			if uErr != nil {
				batchHadErr = true
				continue
			}
			emitMount := isNew || chunk[idx].recovered
			batchEntries = append(batchEntries, batchSyncEntry{itemID: itemID, emitMount: emitMount})
			if isNew {
				summary.Added++
				summary.NewItemIDs = append(summary.NewItemIDs, itemID)
			} else {
				summary.Updated++
			}
		}

		if !batchHadErr && len(chunk) > 0 {
			_, _ = exec.ExecContext(ctx, `UPDATE libraries SET last_scan_checkpoint = ? WHERE id = ?`, chunk[len(chunk)-1].file.filePath, libraryID)
		}
		committed := true
		if batchTx != nil {
			if cErr := batchTx.Commit(); cErr != nil {
				_ = batchTx.Rollback()
				committed = false
			}
		}
		if committed && (s.getWorkGraph() != nil || s.getEventBus() != nil) {
			emitByItem := make(map[string]bool, len(batchEntries))
			order := make([]string, 0, len(batchEntries))
			for _, be := range batchEntries {
				if be.itemID == "" {
					continue
				}
				if _, seen := emitByItem[be.itemID]; !seen {
					order = append(order, be.itemID)
				}
				if be.emitMount {
					emitByItem[be.itemID] = true
				} else if _, seen := emitByItem[be.itemID]; !seen {
					emitByItem[be.itemID] = false
				}
			}
			for _, id := range order {
				_, _ = s.SyncItemToWorkGraphWithOptions(ctx, id, WorkGraphSyncOptions{
					EmitMountEvent: emitByItem[id],
					Trigger:        trigger,
					BatchID:        batchID,
					InitialSync:    initialSync,
				})
			}
		}
	}

	// Mark missing sources ONLY for roots that were actually accessible (prevent mount disconnect wipe!).
	if len(inaccessibleRoots) == 0 {
		type removedSrc struct {
			sourceID string
			workID   string
		}
		var removed []removedSrc
		if tx, txErr := s.db.BeginTx(ctx, nil); txErr == nil {
			for fp, ex := range existing {
				if disabledMountRoots[ex.rootPath] {
					continue
				}
				if !seenPaths[fp] && !ex.missing {
					var workID sql.NullString
					_ = tx.QueryRowContext(ctx, `SELECT work_id FROM media_sources WHERE id = ?`, ex.id).Scan(&workID)
					_, _ = tx.ExecContext(ctx, `UPDATE media_sources SET missing = 1, health_state = 'unavailable', updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), ex.id)
					summary.Missing++
					if workID.Valid && workID.String != "" {
						removed = append(removed, removedSrc{sourceID: ex.id, workID: workID.String})
					}
					var aliveCount int
					_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE item_id = ? AND missing = 0`, ex.itemID).Scan(&aliveCount)
					if aliveCount == 0 {
						_, _ = tx.ExecContext(ctx, `UPDATE media_items SET missing = 1, updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), ex.itemID)
					}
				}
			}
			if tx.Commit() == nil {
				if bus := s.getEventBus(); bus != nil {
					for _, rm := range removed {
						var rem int
						_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE work_id = ? AND missing = 0`, rm.workID).Scan(&rem)
						bus.Publish(kernel.TopicSourceRemoved, kernel.SourceRemovedEvent{
							SourceID:  rm.sourceID,
							WorkID:    rm.workID,
							Hard:      false,
							Remaining: rem,
						})
					}
				}
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE libraries SET scan_status = 'idle', last_scan_at = ?, last_scan_checkpoint = '', updated_at = ? WHERE id = ?`, now, now, libraryID)
	_, _, _ = s.GenerateLibraryCover(ctx, libraryID, false)

	summary.DurationMs = time.Since(start).Milliseconds()
	if s.events != nil {
		s.events.RecordEvent(ctx, "library_scan_finished", map[string]any{
			"library_id":  libraryID,
			"total_files": summary.TotalFiles,
			"added":       summary.Added,
			"updated":     summary.Updated,
			"missing":     summary.Missing,
			"duration_ms": summary.DurationMs,
		})
	}
	if bus := s.getEventBus(); bus != nil && (summary.Added > 0 || summary.Updated > 0 || summary.Missing > 0) {
		bus.Publish(kernel.TopicBatchSyncFinished, kernel.BatchSyncFinishedEvent{
			LibraryID:   libraryID,
			ProviderID:  opts.ProviderHint,
			BatchID:     batchID,
			InitialSync: initialSync,
			Added:       summary.Added,
			Updated:     summary.Updated,
			Removed:     summary.Missing,
		})
	}
	s.scanMu.Lock()
	delete(s.scanning, libraryID)
	s.scanMu.Unlock()
	if fn := s.getOnScanCompleted(); fn != nil {
		fn(libraryID, summary)
	}
	return summary, nil
}

type sqlExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type scanWalkContext struct {
	dirFiles             map[string]map[string]struct{}
	dirSubtitles         map[string][]string
	ensuredSeriesSeasons map[string]bool
}

func (sc *scanWalkContext) findSidecarNFO(mediaPath string) string {
	if sc == nil {
		return mediautil.FindSidecarNFO(mediaPath)
	}
	dir := filepath.Dir(mediaPath)
	files := sc.dirFiles[dir]
	if len(files) == 0 {
		return ""
	}
	base := filepath.Base(mediaPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	for _, candName := range []string{stem + ".nfo", "movie.nfo"} {
		if _, ok := files[candName]; ok {
			return filepath.Join(dir, candName)
		}
	}
	return ""
}

type preparedMediaFile struct {
	file            scannedFile
	existed         bool
	kind            string
	strmTarget      string
	pluginID        string
	pluginFileID    string
	container       string
	remoteSizeBytes int64
	videoCodec      string
	audioCodec      string
	width           int
	height          int
	bitrate         int64
	runtimeTicks    int64
	probeStatus     string
	probeError      string
	parsed          mediautil.ParsedMedia
	nfoPath         string
	nfo             *mediautil.NFOData
}

func prepareMediaFile(ctx context.Context, f scannedFile, existed bool, ffprobeBin string, scanCtx *scanWalkContext) preparedMediaFile {
	prep := preparedMediaFile{
		file:      f,
		existed:   existed,
		kind:      "local",
		container: strings.TrimPrefix(strings.ToLower(filepath.Ext(f.filePath)), "."),
	}

	if strings.EqualFold(filepath.Ext(f.filePath), ".strm") {
		rawBytes, err := os.ReadFile(f.filePath)
		if err == nil {
			rawStr := string(rawBytes)
			line := firstNonEmptyLine(rawStr)
			prep.strmTarget = line
			prep.kind, prep.pluginID, prep.pluginFileID, prep.container = classifyStrmTarget(line, f.filePath)
			metaContainer, metaSize := parseStrmMeta(rawStr)
			if metaContainer != "" && knownVideoContainers[metaContainer] {
				prep.container = metaContainer
			}
			if metaSize > 0 {
				prep.remoteSizeBytes = metaSize
			}
		}
	}

	if prep.kind == "local" {
		targetPath := f.filePath
		if prep.strmTarget != "" {
			targetPath = prep.strmTarget
		}
		if info, err := probe.ProbeMedia(ctx, ffprobeBin, targetPath); err == nil {
			prep.container = info.Container
			prep.videoCodec = info.VideoCodec
			prep.audioCodec = info.AudioCodec
			prep.width = info.Width
			prep.height = info.Height
			prep.bitrate = info.Bitrate
			prep.runtimeTicks = info.RuntimeTicks
			prep.probeStatus = "ok"
		} else {
			prep.probeStatus = "unavailable"
			prep.probeError = err.Error()
		}
	} else {
		prep.probeStatus = "strm_skipped"
	}

	prep.parsed = mediautil.ParseFilename(f.filePath)
	prep.nfoPath = scanCtx.findSidecarNFO(f.filePath)
	if prep.nfoPath != "" {
		prep.nfo, _ = mediautil.ReadNFO(prep.nfoPath)
	}
	return prep
}

func (s *Service) upsertPreparedMediaFile(ctx context.Context, exec sqlExec, lib *Library, prep preparedMediaFile, scanCtx *scanWalkContext) (string, bool, error) {
	f := prep.file
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sourceID := crypto.StableGUID("source", lib.ID+":"+f.filePath)

	var itemID string
	switch lib.Type {
	case TypeSeries:
		seriesTitle := prep.parsed.Title
		seriesDir := findSeriesDir(f.rootPath, f.filePath)
		if (prep.parsed.Ambiguous || seriesTitle == "") && seriesDir != "" {
			if dirClean := mediautil.CleanMediaTitle(filepath.Base(seriesDir)); dirClean != "" {
				seriesTitle = dirClean
			}
		}
		seriesID := crypto.StableGUID("series", lib.ID+":"+seriesDir)
		if err := s.ensureSeriesAndSeason(ctx, exec, lib.ID, seriesID, seriesDir, seriesTitle, prep.parsed.Year, prep.parsed.Season, prep.parsed.TMDBID, prep.parsed.IMDBID, now, scanCtx); err != nil {
			return "", false, err
		}

		epNum := prep.parsed.Episode
		seaNum := prep.parsed.Season
		if seaNum <= 0 {
			seaNum = 1
		}
		seasonID := crypto.StableGUID("season", fmt.Sprintf("%s:%d", seriesID, seaNum))
		itemID = crypto.StableGUID("episode", lib.ID+":"+f.filePath)
		epTitle := fmt.Sprintf("第 %d 集", epNum)
		if epNum <= 0 {
			epTitle = prep.parsed.Title
		}
		if prep.nfo != nil && prep.nfo.Title != "" {
			epTitle = prep.nfo.Title
		}
		if err := s.upsertItemRow(ctx, exec, itemParams{
			id:            itemID,
			libraryID:     lib.ID,
			parentID:      seasonID,
			seriesID:      seriesID,
			seasonID:      seasonID,
			typ:           "Episode",
			title:         epTitle,
			year:          prep.parsed.Year,
			seasonNumber:  seaNum,
			episodeNumber: epNum,
			runtimeTicks:  prep.runtimeTicks,
			nfo:           prep.nfo,
			nfoPath:       prep.nfoPath,
			mediaDir:      filepath.Dir(f.filePath),
			mediaPath:     f.filePath,
			now:           now,
			scanCtx:       scanCtx,
		}); err != nil {
			return "", false, err
		}
	default:
		itemType := "Movie"
		if lib.Type == TypeOther {
			itemType = "Video"
		}
		itemID = crypto.StableGUID("item", lib.ID+":"+f.filePath)
		title := prep.parsed.Title
		if prep.nfo != nil && prep.nfo.Title != "" {
			title = prep.nfo.Title
		}
		if err := s.upsertItemRow(ctx, exec, itemParams{
			id:           itemID,
			libraryID:    lib.ID,
			parentID:     lib.ID,
			typ:          itemType,
			title:        title,
			year:         prep.parsed.Year,
			tmdbID:       prep.parsed.TMDBID,
			imdbID:       prep.parsed.IMDBID,
			runtimeTicks: prep.runtimeTicks,
			nfo:          prep.nfo,
			nfoPath:      prep.nfoPath,
			mediaDir:     filepath.Dir(f.filePath),
			mediaPath:    f.filePath,
			now:          now,
			scanCtx:      scanCtx,
		}); err != nil {
			return "", false, err
		}
	}

	sourceSizeBytes := f.size
	if prep.remoteSizeBytes > 0 {
		sourceSizeBytes = prep.remoteSizeBytes
	}
	_, err := exec.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, root_path, file_path, kind, strm_target, plugin_id, plugin_file_id, container, video_codec, audio_codec, width, height, bitrate, size_bytes, mtime_unix, runtime_ticks, probe_status, probe_error, missing, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(file_path) DO UPDATE SET
			item_id = excluded.item_id,
			kind = excluded.kind,
			strm_target = excluded.strm_target,
			plugin_id = excluded.plugin_id,
			plugin_file_id = excluded.plugin_file_id,
			container = excluded.container,
			video_codec = excluded.video_codec,
			audio_codec = excluded.audio_codec,
			width = excluded.width,
			height = excluded.height,
			bitrate = excluded.bitrate,
			size_bytes = excluded.size_bytes,
			mtime_unix = excluded.mtime_unix,
			runtime_ticks = excluded.runtime_ticks,
			probe_status = excluded.probe_status,
			probe_error = excluded.probe_error,
			missing = 0,
			updated_at = excluded.updated_at
	`, sourceID, itemID, lib.ID, f.rootPath, f.filePath, prep.kind, prep.strmTarget, prep.pluginID, prep.pluginFileID, prep.container, prep.videoCodec, prep.audioCodec, prep.width, prep.height, prep.bitrate, sourceSizeBytes, f.mtime, prep.runtimeTicks, prep.probeStatus, prep.probeError, now, now)
	if err != nil {
		return "", false, err
	}

	s.syncExternalSubtitles(ctx, exec, sourceID, itemID, f.filePath, prep.existed, scanCtx)
	return itemID, !prep.existed, nil
}

type itemParams struct {
	id            string
	libraryID     string
	parentID      string
	seriesID      string
	seasonID      string
	typ           string
	title         string
	year          int
	seasonNumber  int
	episodeNumber int
	tmdbID        string
	imdbID        string
	runtimeTicks  int64
	nfo           *mediautil.NFOData
	nfoPath       string
	mediaDir      string
	mediaPath     string
	now           string
	scanCtx       *scanWalkContext
}

func (s *Service) upsertItemRow(ctx context.Context, exec sqlExec, p itemParams) error {
	overview := ""
	tmdbID := p.tmdbID
	imdbID := p.imdbID
	genres := []string{}
	studios := []string{}
	tags := []string{}
	officialRating := ""
	var rating float64
	premiere := ""
	scrapeStatus := "unscraped"

	if p.nfo != nil {
		overview = p.nfo.Plot
		if p.nfo.TMDBID != "" {
			tmdbID = p.nfo.TMDBID
		}
		if p.nfo.IMDBID != "" {
			imdbID = p.nfo.IMDBID
		}
		if len(p.nfo.Genres) > 0 {
			genres = p.nfo.Genres
		}
		if len(p.nfo.Studios) > 0 {
			studios = p.nfo.Studios
		}
		if len(p.nfo.Tags) > 0 {
			tags = p.nfo.Tags
		}
		officialRating = p.nfo.MPAA
		rating = p.nfo.Rating
		premiere = p.nfo.Premiered
		if p.nfo.Year > 0 {
			p.year = p.nfo.Year
		}
		if p.runtimeTicks == 0 && p.nfo.Runtime > 0 {
			p.runtimeTicks = int64(p.nfo.Runtime) * 60 * 10_000_000
		}
		scrapeStatus = "completed"
	}

	posterPath, backdropPath, thumbPath := discoverSidecarImages(p.mediaDir, p.mediaPath, p.typ, p.scanCtx)
	genresJSON, _ := json.Marshal(genres)
	studiosJSON, _ := json.Marshal(studios)
	tagsJSON, _ := json.Marshal(tags)

	var yearArg any
	if p.year > 0 {
		yearArg = p.year
	}
	var seaArg, epArg any
	if p.seasonNumber > 0 {
		seaArg = p.seasonNumber
	}
	if p.episodeNumber > 0 {
		epArg = p.episodeNumber
	}

	_, err := exec.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, parent_id, series_id, season_id, type, title, original_title, sort_title, overview, year, premiere_date, season_number, episode_number, runtime_ticks, tmdb_id, imdb_id, genres_json, studios_json, tags_json, official_rating, community_rating, poster_path, backdrop_path, thumb_path, nfo_path, scrape_status, missing, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			missing = 0,
			tmdb_id = CASE WHEN media_items.tmdb_id = '' THEN excluded.tmdb_id ELSE media_items.tmdb_id END,
			imdb_id = CASE WHEN media_items.imdb_id = '' THEN excluded.imdb_id ELSE media_items.imdb_id END,
			runtime_ticks = CASE WHEN excluded.runtime_ticks > 0 THEN excluded.runtime_ticks ELSE media_items.runtime_ticks END,
			poster_path = CASE WHEN media_items.poster_path = '' THEN excluded.poster_path ELSE media_items.poster_path END,
			backdrop_path = CASE WHEN media_items.backdrop_path = '' THEN excluded.backdrop_path ELSE media_items.backdrop_path END,
			thumb_path = CASE WHEN media_items.thumb_path = '' THEN excluded.thumb_path ELSE media_items.thumb_path END,
			updated_at = excluded.updated_at
	`, p.id, p.libraryID, p.parentID, p.seriesID, p.seasonID, p.typ, p.title, p.title, p.title, overview, yearArg, premiere, seaArg, epArg, p.runtimeTicks, tmdbID, imdbID, string(genresJSON), string(studiosJSON), string(tagsJSON), officialRating, rating, posterPath, backdropPath, thumbPath, p.nfoPath, scrapeStatus, p.now, p.now)
	return err
}

func (s *Service) ensureSeriesAndSeason(ctx context.Context, exec sqlExec, libraryID, seriesID, seriesDir, seriesTitle string, year, seasonNum int, tmdbID, imdbID, now string, scanCtx *scanWalkContext) error {
	if seasonNum <= 0 {
		seasonNum = 1
	}
	seasonKey := fmt.Sprintf("%s:%d", seriesID, seasonNum)
	if scanCtx != nil && scanCtx.ensuredSeriesSeasons[seasonKey] {
		return nil
	}

	if scanCtx == nil || !scanCtx.ensuredSeriesSeasons[seriesID] {
		if seriesTitle == "" {
			seriesTitle = filepath.Base(seriesDir)
		}
		var nfo *mediautil.NFOData
		nfoPath := ""
		hasTVNFO := false
		if scanCtx != nil {
			if files := scanCtx.dirFiles[seriesDir]; files != nil {
				_, hasTVNFO = files["tvshow.nfo"]
			}
		} else {
			_, err := os.Stat(filepath.Join(seriesDir, "tvshow.nfo"))
			hasTVNFO = err == nil
		}
		if hasTVNFO {
			candNFO := filepath.Join(seriesDir, "tvshow.nfo")
			nfoPath = candNFO
			nfo, _ = mediautil.ReadNFO(candNFO)
			if nfo != nil && nfo.Title != "" {
				seriesTitle = nfo.Title
			}
		}
		if err := s.upsertItemRow(ctx, exec, itemParams{
			id:        seriesID,
			libraryID: libraryID,
			parentID:  libraryID,
			typ:       "Series",
			title:     seriesTitle,
			year:      year,
			tmdbID:    tmdbID,
			imdbID:    imdbID,
			nfo:       nfo,
			nfoPath:   nfoPath,
			mediaDir:  seriesDir,
			now:       now,
			scanCtx:   scanCtx,
		}); err != nil {
			return err
		}
		if scanCtx != nil {
			scanCtx.ensuredSeriesSeasons[seriesID] = true
		}
	}

	seasonID := crypto.StableGUID("season", seasonKey)
	if err := s.upsertItemRow(ctx, exec, itemParams{
		id:           seasonID,
		libraryID:    libraryID,
		parentID:     seriesID,
		seriesID:     seriesID,
		typ:          "Season",
		title:        fmt.Sprintf("第 %d 季", seasonNum),
		seasonNumber: seasonNum,
		mediaDir:     seriesDir,
		now:          now,
		scanCtx:      scanCtx,
	}); err != nil {
		return err
	}
	if scanCtx != nil {
		scanCtx.ensuredSeriesSeasons[seasonKey] = true
	}
	return nil
}

func findSeriesDir(rootPath, filePath string) string {
	dir := filepath.Dir(filePath)
	base := filepath.Base(dir)
	lower := strings.ToLower(base)
	if strings.HasPrefix(lower, "season") || (strings.HasPrefix(lower, "s") && len(lower) <= 4) {
		parent := filepath.Dir(dir)
		if len(parent) >= len(rootPath) {
			return parent
		}
	}
	return dir
}

func discoverSidecarImages(dir, mediaPath, typ string, scanCtx *scanWalkContext) (poster, backdrop, thumb string) {
	stem := ""
	if mediaPath != "" {
		b := filepath.Base(mediaPath)
		stem = strings.TrimSuffix(b, filepath.Ext(b))
	}
	var dirFiles map[string]struct{}
	if scanCtx != nil {
		dirFiles = scanCtx.dirFiles[dir]
		if len(dirFiles) == 0 {
			return "", "", ""
		}
	}
	pick := func(names ...string) string {
		for _, n := range names {
			if n == "" {
				continue
			}
			for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
				filename := n + ext
				p := filepath.Join(dir, filename)
				if scanCtx != nil {
					if _, ok := dirFiles[filename]; ok {
						return p
					}
					continue
				}
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
		return ""
	}
	if typ == "Episode" {
		thumb = pick(stem+"-thumb", stem)
		return "", "", thumb
	}
	poster = pick(stem+"-poster", "poster", "folder")
	backdrop = pick(stem+"-fanart", "fanart", "backdrop")
	thumb = pick(stem+"-thumb", "thumb")
	return poster, backdrop, thumb
}

// SyncSourceSubtitles rescans sidecar subtitles beside a media source and updates external_subtitles.
func (s *Service) SyncSourceSubtitles(ctx context.Context, itemID, sourceID, mediaPath string) {
	s.syncExternalSubtitles(ctx, s.db, sourceID, itemID, mediaPath, true, nil)
}

func (s *Service) syncExternalSubtitles(ctx context.Context, exec sqlExec, sourceID, itemID, mediaPath string, existed bool, scanCtx *scanWalkContext) {
	dir := filepath.Dir(mediaPath)
	base := filepath.Base(mediaPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))

	var names []string
	if scanCtx != nil {
		names = scanCtx.dirSubtitles[dir]
	} else {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					names = append(names, e.Name())
				}
			}
		}
	}

	if existed || len(names) > 0 {
		_, _ = exec.ExecContext(ctx, `DELETE FROM external_subtitles WHERE source_id = ?`, sourceID)
	}
	if len(names) == 0 {
		return
	}

	idx := 100 // reserve low indices for embedded streams
	for _, name := range names {
		ext := strings.ToLower(filepath.Ext(name))
		codec, ok := subtitleExtensions[ext]
		if !ok {
			continue
		}
		subStem := strings.TrimSuffix(name, filepath.Ext(name))
		if subStem != stem && !strings.HasPrefix(subStem, stem+".") {
			continue
		}
		lang := "und"
		if len(subStem) > len(stem)+1 {
			lang = subStem[len(stem)+1:]
		}
		subID := crypto.StableGUID("sub", sourceID+":"+name)
		_, _ = exec.ExecContext(ctx,
			`INSERT INTO external_subtitles(id, source_id, item_id, stream_index, file_path, language, title, codec, is_default) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			subID, sourceID, itemID, idx, filepath.Join(dir, name), lang, fmt.Sprintf("外挂字幕 (%s)", lang), codec, 0,
		)
		idx++
	}
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "#") {
			return t
		}
	}
	return ""
}

func classifyStrmTarget(target, strmFilePath string) (kind, pluginID, fileID, container string) {
	lower := strings.ToLower(target)
	switch {
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		kind = "http_strm"
		if u, err := url.Parse(target); err == nil {
			container = inferContainerFromPath(u.Path, strmFilePath)
		}
	case strings.HasPrefix(lower, "plugin://"):
		kind = "virtual_strm"
		rest := strings.TrimPrefix(target, "plugin://")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) == 2 {
			pluginID = parts[0]
			fileID = parts[1]
		}
		container = inferContainerFromPath(fileID, strmFilePath)
	default:
		kind = "local"
		container = inferContainerFromPath(target, strmFilePath)
	}
	if container == "" || container == "strm" {
		container = "mp4"
	}
	return
}

// parseStrmMeta extracts optional container and remote byte size from `# yijie-meta: container=mkv size=123 mtime=456`.
func parseStrmMeta(raw string) (container string, sizeBytes int64) {
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "#") {
			continue
		}
		lower := strings.ToLower(t)
		idx := strings.Index(lower, "yijie-meta:")
		if idx < 0 {
			continue
		}
		body := strings.TrimSpace(t[idx+len("yijie-meta:"):])
		for _, tok := range strings.Fields(body) {
			k, v, ok := strings.Cut(tok, "=")
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "container":
				c := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), ".")
				if knownVideoContainers[c] {
					container = c
				}
			case "size":
				if sz, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && sz > 0 {
					sizeBytes = sz
				}
			}
		}
		break
	}
	return container, sizeBytes
}

// inferContainerFromPath never outputs "strm" literal or release/year tokens (FR-19 / PRD 10.2).
func inferContainerFromPath(targetPath, strmPath string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(targetPath)), ".")
	if knownVideoContainers[ext] {
		return ext
	}
	stem := strings.TrimSuffix(filepath.Base(strmPath), filepath.Ext(strmPath))
	ext2 := strings.TrimPrefix(strings.ToLower(filepath.Ext(stem)), ".")
	if knownVideoContainers[ext2] {
		return ext2
	}
	return "mp4"
}

// CleanupMissing removes items/sources previously confirmed missing (FR-09).
func (s *Service) CleanupMissing(ctx context.Context, libraryID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM media_sources WHERE library_id = ? AND missing = 1`, libraryID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM media_items WHERE library_id = ? AND missing = 1`, libraryID)
	return n, nil
}

// ReprobeItem runs ffprobe on all local media sources belonging to itemID and updates stream metadata.
func (s *Service) ReprobeItem(ctx context.Context, itemID string) (int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, file_path, COALESCE(strm_target,'') FROM media_sources WHERE item_id = ? AND kind = 'local' AND missing = 0`,
		itemID,
	)
	if err != nil {
		return 0, err
	}
	type srcRow struct {
		id         string
		filePath   string
		strmTarget string
	}
	var srcs []srcRow
	for rows.Next() {
		var r srcRow
		if rows.Scan(&r.id, &r.filePath, &r.strmTarget) == nil {
			srcs = append(srcs, r)
		}
	}
	_ = rows.Close()
	if len(srcs) == 0 {
		return 0, errors.New("该条目没有可探测的本地媒体源")
	}

	ffprobeBin := s.cfg.Get().FFprobePath
	now := time.Now().UTC().Format(time.RFC3339Nano)
	probed := 0
	var maxTicks int64
	for _, src := range srcs {
		target := src.filePath
		if src.strmTarget != "" {
			target = src.strmTarget
		}
		if info, pErr := probe.ProbeMedia(ctx, ffprobeBin, target); pErr == nil {
			_, _ = s.db.ExecContext(ctx, `
				UPDATE media_sources
				SET container = ?, video_codec = ?, audio_codec = ?, width = ?, height = ?, bitrate = ?, runtime_ticks = ?, probe_status = 'ok', probe_error = '', updated_at = ?
				WHERE id = ?
			`, info.Container, info.VideoCodec, info.AudioCodec, info.Width, info.Height, info.Bitrate, info.RuntimeTicks, now, src.id)
			if info.RuntimeTicks > maxTicks {
				maxTicks = info.RuntimeTicks
			}
			probed++
		} else {
			_, _ = s.db.ExecContext(ctx, `
				UPDATE media_sources SET probe_status = 'unavailable', probe_error = ?, updated_at = ? WHERE id = ?
			`, pErr.Error(), now, src.id)
		}
	}
	if maxTicks > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET runtime_ticks = ?, updated_at = ? WHERE id = ?`, maxTicks, now, itemID)
	}
	return probed, nil
}

// RunScheduledScans checks libraries with scan_interval_mins > 0 and triggers incremental scans when due.
func (s *Service) RunScheduledScans(ctx context.Context, now time.Time) int {
	libs, err := s.ListLibraries(ctx)
	if err != nil {
		return 0
	}
	ran := 0
	for _, lib := range libs {
		if ctx.Err() != nil {
			break
		}
		if lib.ScanIntervalMins <= 0 || lib.ScanStatus == "scanning" {
			continue
		}
		if lib.LastScanAt != "" {
			if last, pErr := time.Parse(time.RFC3339Nano, lib.LastScanAt); pErr == nil {
				if now.Sub(last) < time.Duration(lib.ScanIntervalMins)*time.Minute {
					continue
				}
			}
		}
		if _, sErr := s.ScanLibrary(ctx, lib.ID, false); sErr == nil {
			ran++
		}
	}
	return ran
}
