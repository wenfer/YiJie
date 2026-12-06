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
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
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

// Service manages media libraries, scanning, items, sources, and subtitles (D04).
type Service struct {
	db     *sql.DB
	cfg    *config.Manager
	events *telemetry.EventStore
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore) *Service {
	if db != nil {
		// Reset stale 'scanning' status left by an interrupted process restart.
		_, _ = db.Exec(`UPDATE libraries SET scan_status = 'idle' WHERE scan_status = 'scanning'`)
	}
	return &Service{db: db, cfg: cfg, events: events}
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
		return nil, errors.New("library name required")
	}
	if typ != TypeMovie && typ != TypeSeries && typ != TypeOther {
		return nil, errors.New("library type must be movie, series, or other")
	}
	if len(paths) == 0 {
		return nil, errors.New("at least one path required")
	}
	cleanPaths := make([]string, 0, len(paths))
	seen := make(map[string]bool)
	for _, p := range paths {
		cp := filepath.Clean(strings.TrimSpace(p))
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
	lib.CoverTag = buildLibraryCoverTag(lib.CoverPath, lib.UpdatedAt)
	return &lib, nil
}

func (s *Service) UpdateLibrary(ctx context.Context, id, name string, paths []string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(paths) == 0 {
		return errors.New("library name and at least one path are required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		cp := filepath.Clean(strings.TrimSpace(p))
		if err := ValidateDirAccessible(cp, false); err != nil {
			return err
		}
		cleanPaths = append(cleanPaths, cp)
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
		return "", errors.New("config manager unavailable")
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
	start := time.Now()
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
	var accessibleRoots []string
	var inaccessibleRoots []string
	for _, root := range lib.Paths {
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

	// Load existing sources for incremental comparison.
	existing := make(map[string]struct {
		id      string
		itemID  string
		size    int64
		mtime   int64
		missing bool
	})
	rows, err := s.db.QueryContext(ctx, `SELECT id, item_id, file_path, size_bytes, mtime_unix, missing FROM media_sources WHERE library_id = ?`, libraryID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, itemID, fp string
		var sz, mt int64
		var miss int
		if err := rows.Scan(&id, &itemID, &fp, &sz, &mt, &miss); err == nil {
			existing[fp] = struct {
				id      string
				itemID  string
				size    int64
				mtime   int64
				missing bool
			}{id: id, itemID: itemID, size: sz, mtime: mt, missing: miss != 0}
		}
	}
	_ = rows.Close()

	summary := &ScanSummary{
		LibraryID:   libraryID,
		TotalFiles:  len(discovered),
		ResumedFrom: lib.LastScanCheckpoint,
	}

	resumePast := !fullRescan || lib.LastScanCheckpoint == ""
	ffprobeBin := s.cfg.Get().FFprobePath

	// Batch upserts in chunks of 200 inside SQLite transactions so sequential SSD scans avoid per-file WAL fsync overhead (NFR-04).
	const scanBatchSize = 200
	var batchTx *sql.Tx
	batchOps := 0
	ensuredSeriesSeasons := make(map[string]bool)
	scanCtx := &scanWalkContext{
		dirFiles:             dirFiles,
		dirSubtitles:         dirSubtitles,
		ensuredSeriesSeasons: ensuredSeriesSeasons,
	}

	commitBatch := func() {
		if batchTx != nil {
			_ = batchTx.Commit()
			batchTx = nil
			batchOps = 0
		}
	}
	defer func() {
		if batchTx != nil {
			_ = batchTx.Rollback()
		}
	}()

	for idx, f := range discovered {
		if ctx.Err() != nil {
			commitBatch()
			_, _ = s.db.ExecContext(context.Background(), `UPDATE libraries SET last_scan_checkpoint = ?, updated_at = ? WHERE id = ?`,
				f.filePath, time.Now().UTC().Format(time.RFC3339Nano), libraryID)
			return summary, ctx.Err()
		}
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
		if existed && !fullRescan && ex.size == f.size && ex.mtime == f.mtime && !ex.missing {
			summary.Skipped++
			continue
		}

		if batchTx == nil {
			if tx, txErr := s.db.BeginTx(ctx, nil); txErr == nil {
				batchTx = tx
			}
		}
		var exec sqlExec = s.db
		if batchTx != nil {
			exec = batchTx
		}

		itemID, isNew, err := s.upsertMediaFile(ctx, exec, lib, f, existed, ffprobeBin, scanCtx)
		if err != nil {
			continue
		}
		if isNew {
			summary.Added++
			summary.NewItemIDs = append(summary.NewItemIDs, itemID)
		} else {
			summary.Updated++
		}
		batchOps++

		if idx > 0 && idx%scanBatchSize == 0 {
			_, _ = exec.ExecContext(ctx, `UPDATE libraries SET last_scan_checkpoint = ? WHERE id = ?`, f.filePath, libraryID)
			commitBatch()
		} else if batchOps >= scanBatchSize {
			commitBatch()
		}
	}
	commitBatch()

	// Mark missing sources ONLY for roots that were actually accessible (prevent mount disconnect wipe!).
	if len(inaccessibleRoots) == 0 {
		if tx, txErr := s.db.BeginTx(ctx, nil); txErr == nil {
			for fp, ex := range existing {
				if !seenPaths[fp] && !ex.missing {
					_, _ = tx.ExecContext(ctx, `UPDATE media_sources SET missing = 1, updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), ex.id)
					summary.Missing++
					var aliveCount int
					_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE item_id = ? AND missing = 0`, ex.itemID).Scan(&aliveCount)
					if aliveCount == 0 {
						_, _ = tx.ExecContext(ctx, `UPDATE media_items SET missing = 1, updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), ex.itemID)
					}
				}
			}
			_ = tx.Commit()
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE libraries SET scan_status = 'idle', last_scan_at = ?, last_scan_checkpoint = '', updated_at = ? WHERE id = ?`, now, now, libraryID)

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

func (s *Service) upsertMediaFile(ctx context.Context, exec sqlExec, lib *Library, f scannedFile, existed bool, ffprobeBin string, scanCtx *scanWalkContext) (string, bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sourceID := crypto.StableGUID("source", lib.ID+":"+f.filePath)

	kind := "local"
	strmTarget := ""
	pluginID := ""
	pluginFileID := ""
	container := strings.TrimPrefix(strings.ToLower(filepath.Ext(f.filePath)), ".")

	if strings.EqualFold(filepath.Ext(f.filePath), ".strm") {
		rawBytes, err := os.ReadFile(f.filePath)
		if err == nil {
			line := firstNonEmptyLine(string(rawBytes))
			strmTarget = line
			kind, pluginID, pluginFileID, container = classifyStrmTarget(line, f.filePath)
		}
	}

	// Probe local files with ffprobe if available (DEC-06).
	var videoCodec, audioCodec, probeStatus, probeError string
	var width, height int
	var bitrate, runtimeTicks int64
	if kind == "local" {
		targetPath := f.filePath
		if strmTarget != "" {
			targetPath = strmTarget
		}
		if info, err := probe.ProbeMedia(ctx, ffprobeBin, targetPath); err == nil {
			container = info.Container
			videoCodec = info.VideoCodec
			audioCodec = info.AudioCodec
			width = info.Width
			height = info.Height
			bitrate = info.Bitrate
			runtimeTicks = info.RuntimeTicks
			probeStatus = "ok"
		} else {
			probeStatus = "unavailable"
			probeError = err.Error()
		}
	} else {
		probeStatus = "strm_skipped"
	}

	parsed := mediautil.ParseFilename(f.filePath)
	nfoPath := scanCtx.findSidecarNFO(f.filePath)
	var nfo *mediautil.NFOData
	if nfoPath != "" {
		nfo, _ = mediautil.ReadNFO(nfoPath)
	}

	var itemID string
	switch lib.Type {
	case TypeSeries:
		seriesTitle := parsed.Title
		seriesDir := findSeriesDir(f.rootPath, f.filePath)
		if (parsed.Ambiguous || seriesTitle == "") && seriesDir != "" {
			if dirClean := mediautil.CleanMediaTitle(filepath.Base(seriesDir)); dirClean != "" {
				seriesTitle = dirClean
			}
		}
		seriesID := crypto.StableGUID("series", lib.ID+":"+seriesDir)
		s.ensureSeriesAndSeason(ctx, exec, lib.ID, seriesID, seriesDir, seriesTitle, parsed.Year, parsed.Season, parsed.TMDBID, parsed.IMDBID, now, scanCtx)

		epNum := parsed.Episode
		seaNum := parsed.Season
		if seaNum <= 0 {
			seaNum = 1
		}
		seasonID := crypto.StableGUID("season", fmt.Sprintf("%s:%d", seriesID, seaNum))
		itemID = crypto.StableGUID("episode", lib.ID+":"+f.filePath)
		epTitle := fmt.Sprintf("第 %d 集", epNum)
		if epNum <= 0 {
			epTitle = parsed.Title
		}
		if nfo != nil && nfo.Title != "" {
			epTitle = nfo.Title
		}
		s.upsertItemRow(ctx, exec, itemParams{
			id:            itemID,
			libraryID:     lib.ID,
			parentID:      seasonID,
			seriesID:      seriesID,
			seasonID:      seasonID,
			typ:           "Episode",
			title:         epTitle,
			year:          parsed.Year,
			seasonNumber:  seaNum,
			episodeNumber: epNum,
			runtimeTicks:  runtimeTicks,
			nfo:           nfo,
			nfoPath:       nfoPath,
			mediaDir:      filepath.Dir(f.filePath),
			mediaPath:     f.filePath,
			now:           now,
			scanCtx:       scanCtx,
		})
	default:
		itemType := "Movie"
		if lib.Type == TypeOther {
			itemType = "Video"
		}
		itemID = crypto.StableGUID("item", lib.ID+":"+f.filePath)
		title := parsed.Title
		if nfo != nil && nfo.Title != "" {
			title = nfo.Title
		}
		s.upsertItemRow(ctx, exec, itemParams{
			id:           itemID,
			libraryID:    lib.ID,
			parentID:     lib.ID,
			typ:          itemType,
			title:        title,
			year:         parsed.Year,
			tmdbID:       parsed.TMDBID,
			imdbID:       parsed.IMDBID,
			runtimeTicks: runtimeTicks,
			nfo:          nfo,
			nfoPath:      nfoPath,
			mediaDir:     filepath.Dir(f.filePath),
			mediaPath:    f.filePath,
			now:          now,
			scanCtx:      scanCtx,
		})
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
	`, sourceID, itemID, lib.ID, f.rootPath, f.filePath, kind, strmTarget, pluginID, pluginFileID, container, videoCodec, audioCodec, width, height, bitrate, f.size, f.mtime, runtimeTicks, probeStatus, probeError, now, now)
	if err != nil {
		return "", false, err
	}

	s.syncExternalSubtitles(ctx, exec, sourceID, itemID, f.filePath, existed, scanCtx)
	return itemID, !existed, nil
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

func (s *Service) upsertItemRow(ctx context.Context, exec sqlExec, p itemParams) {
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

	_, _ = exec.ExecContext(ctx, `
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
}

func (s *Service) ensureSeriesAndSeason(ctx context.Context, exec sqlExec, libraryID, seriesID, seriesDir, seriesTitle string, year, seasonNum int, tmdbID, imdbID, now string, scanCtx *scanWalkContext) {
	if seasonNum <= 0 {
		seasonNum = 1
	}
	seasonKey := fmt.Sprintf("%s:%d", seriesID, seasonNum)
	if scanCtx != nil && scanCtx.ensuredSeriesSeasons[seasonKey] {
		return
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
		s.upsertItemRow(ctx, exec, itemParams{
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
		})
		if scanCtx != nil {
			scanCtx.ensuredSeriesSeasons[seriesID] = true
		}
	}

	seasonID := crypto.StableGUID("season", seasonKey)
	s.upsertItemRow(ctx, exec, itemParams{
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
	})
	if scanCtx != nil {
		scanCtx.ensuredSeriesSeasons[seasonKey] = true
	}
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

// inferContainerFromPath never outputs "strm" literal (FR-19 / PRD 10.2).
func inferContainerFromPath(targetPath, strmPath string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(targetPath)), ".")
	if ext != "" && ext != "strm" && len(ext) <= 6 {
		return ext
	}
	stem := strings.TrimSuffix(filepath.Base(strmPath), filepath.Ext(strmPath))
	ext2 := strings.TrimPrefix(strings.ToLower(filepath.Ext(stem)), ".")
	if ext2 != "" && ext2 != "strm" && len(ext2) <= 6 {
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
func (s *Service) RunScheduledScans(ctx context.Context, now time.Time, onScanned func(libID string, sum *ScanSummary)) int {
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
		sum, sErr := s.ScanLibrary(ctx, lib.ID, false)
		if sErr == nil {
			ran++
			if onScanned != nil {
				onScanned(lib.ID, sum)
			}
		}
	}
	return ran
}
