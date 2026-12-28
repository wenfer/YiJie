package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yijie/internal/kernel"
)

// DeleteOptions controls whether on-disk files and the media item's containing folder are removed.
type DeleteOptions struct {
	DeleteFiles  bool
	DeleteFolder bool
}

// DeleteResult summarizes removed DB items, files, folders, and any safety skips.
type DeleteResult struct {
	LibraryID      string   `json:"library_id"`
	DeletedItemIDs []string `json:"deleted_item_ids"`
	DeletedFiles   []string `json:"deleted_files"`
	DeletedFolders []string `json:"deleted_folders"`
	SkippedReasons []string `json:"skipped_reasons,omitempty"`
}

type deleteItemRow struct {
	id           string
	libraryID    string
	typ          string
	parentID     string
	seriesID     string
	seasonID     string
	nfoPath      string
	posterPath   string
	backdropPath string
	thumbPath    string
}

type deleteSourceRow struct {
	id       string
	itemID   string
	workID   string
	rootPath string
	filePath string
	kind     string
}

// DeleteItem removes a media item (and any descendant Seasons/Episodes) from the database and,
// when requested, safely deletes its media files and dedicated containing folder on disk.
// It never deletes library root directories, watch directories, or folders shared by other items.
func (s *Service) DeleteItem(ctx context.Context, itemID string, opts DeleteOptions) (*DeleteResult, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil, sql.ErrNoRows
	}

	target, err := s.loadDeleteItemRow(ctx, itemID)
	if err != nil {
		return nil, err
	}

	items, err := s.collectTargetItems(ctx, target)
	if err != nil {
		return nil, err
	}

	targetIDs := make([]string, 0, len(items))
	targetIDSet := make(map[string]bool, len(items))
	for _, it := range items {
		targetIDs = append(targetIDs, it.id)
		targetIDSet[it.id] = true
	}

	sources, err := s.loadSourcesForItems(ctx, targetIDs)
	if err != nil {
		return nil, err
	}
	subPaths, err := s.loadExternalSubPaths(ctx, targetIDs)
	if err != nil {
		return nil, err
	}
	thumbPaths, err := s.loadThumbPaths(ctx, targetIDs)
	if err != nil {
		return nil, err
	}

	protectedRoots, err := s.loadProtectedRoots(ctx)
	if err != nil {
		return nil, err
	}

	res := &DeleteResult{
		LibraryID:      target.libraryID,
		DeletedItemIDs: targetIDs,
		DeletedFiles:   []string{},
		DeletedFolders: []string{},
	}

	sweepDeleteQuarantine(protectedRoots)

	// Plan only (no destructive disk removal yet): map cleanRoot -> candidate paths to remove from disk.
	rootTargets := make(map[string][]string)
	addTarget := func(cleanRoot, p string) {
		cleanRoot = filepath.Clean(cleanRoot)
		p = filepath.Clean(p)
		if cleanRoot == "" || p == "" {
			return
		}
		list := rootTargets[cleanRoot]
		for _, existing := range list {
			if existing == p {
				return
			}
		}
		rootTargets[cleanRoot] = append(list, p)
	}

	if opts.DeleteFiles || opts.DeleteFolder {
		removedFolderSet := make(map[string]bool)
		if opts.DeleteFolder {
			candDirs := s.candidateFoldersToDelete(ctx, target, sources)
			for _, cd := range candDirs {
				cleanDir := filepath.Clean(cd.dir)
				if removedFolderSet[cleanDir] {
					continue
				}
				reason := s.validateDedicatedFolder(ctx, cleanDir, cd.rootPath, protectedRoots, targetIDSet)
				if reason == "" {
					removedFolderSet[cleanDir] = true
					res.DeletedFolders = append(res.DeletedFolders, cleanDir)
					addTarget(cd.rootPath, cleanDir)
				} else {
					res.SkippedReasons = append(res.SkippedReasons, reason)
				}
			}
		}

		if opts.DeleteFiles {
			for _, src := range sources {
				if isUnderAnyDir(src.filePath, removedFolderSet) {
					continue
				}
				if s.validateFileWithinRoot(src.filePath, src.rootPath, protectedRoots) {
					res.DeletedFiles = append(res.DeletedFiles, filepath.Clean(src.filePath))
					addTarget(src.rootPath, src.filePath)
					// Also remove same-stem sidecar metadata/artwork when deleting individual file.
					for _, side := range findSameStemSidecars(src.filePath) {
						if s.validateFileWithinRoot(side, src.rootPath, protectedRoots) {
							res.DeletedFiles = append(res.DeletedFiles, side)
							addTarget(src.rootPath, side)
						}
					}
				}
			}
			for _, sp := range subPaths {
				if isUnderAnyDir(sp, removedFolderSet) {
					continue
				}
				if root := matchingRootForPath(sp, sources); root != "" {
					if s.validateFileWithinRoot(sp, root, protectedRoots) {
						res.DeletedFiles = append(res.DeletedFiles, filepath.Clean(sp))
						addTarget(root, sp)
					}
				}
			}
			for _, it := range items {
				for _, p := range []string{it.nfoPath, it.posterPath, it.backdropPath, it.thumbPath} {
					if p == "" || isUnderAnyDir(p, removedFolderSet) {
						continue
					}
					if root := matchingRootForPath(p, sources); root != "" {
						// Only remove NFO/sidecar artwork if it belongs solely to this item (not tvshow.nfo when other items remain).
						if strings.EqualFold(filepath.Base(p), "tvshow.nfo") && target.typ != "Series" {
							continue
						}
						if s.validateFileWithinRoot(p, root, protectedRoots) {
							res.DeletedFiles = append(res.DeletedFiles, filepath.Clean(p))
							addTarget(root, p)
						}
					}
				}
			}
		}
	}

	// Phase 1: atomically stage candidate paths into same-filesystem quarantine (.yijie-trash/<batch>).
	batches, stageErr := stageQuarantinedMoves(target.libraryID, rootTargets)
	if stageErr != nil {
		if s.events != nil {
			s.events.RecordEvent(ctx, "item_delete_aborted_stage", map[string]any{
				"item_id": target.id, "library_id": target.libraryID, "error": stageErr.Error(),
			})
		}
		return nil, fmt.Errorf("删除前暂存失败，未删除任何文件或数据库记录: %w", stageErr)
	}

	// Phase 2: commit DB deletion; roll back staged disk moves on failure so files and DB stay consistent.
	if err := s.deleteItemsTx(ctx, target, targetIDs); err != nil {
		rbErr := rollbackBatches(batches)
		if s.events != nil {
			s.events.RecordEvent(ctx, "item_delete_rollback", map[string]any{
				"item_id": target.id, "library_id": target.libraryID,
				"error": err.Error(), "rollback_error": errString(rbErr),
			})
		}
		if rbErr != nil {
			return nil, fmt.Errorf("数据库删除失败且部分文件回滚异常（请检查 .yijie-trash）: db=%v rollback=%w", err, rbErr)
		}
		return nil, err
	}

	// Phase 3: DB committed -> clean internal thumbnail cache and asynchronously purge quarantine dirs.
	if s.cfg != nil {
		thumbsRoot := filepath.Clean(s.cfg.ThumbnailsDir())
		for _, it := range items {
			for _, p := range []string{it.posterPath, it.backdropPath, it.thumbPath} {
				if p != "" && isStrictlyInsideClean(p, thumbsRoot) {
					_ = os.Remove(p)
				}
			}
			itemThumbDir := filepath.Join(thumbsRoot, it.id)
			if isStrictlyInsideClean(itemThumbDir, thumbsRoot) {
				_ = os.RemoveAll(itemThumbDir)
			}
		}
		for _, tp := range thumbPaths {
			if tp != "" && isStrictlyInsideClean(tp, thumbsRoot) {
				_ = os.Remove(tp)
			}
		}
	}
	finalizeCommittedBatches(batches)

	if bus := s.getEventBus(); bus != nil {
		for _, src := range sources {
			if src.workID == "" {
				continue
			}
			var remaining int
			_ = s.db.QueryRowContext(ctx, `
				SELECT COUNT(1) FROM media_sources
				WHERE work_id = ? AND missing = 0 AND health_state != 'unavailable'
			`, src.workID).Scan(&remaining)
			bus.Publish(kernel.TopicSourceRemoved, kernel.SourceRemovedEvent{
				SourceID:  src.id,
				WorkID:    src.workID,
				Hard:      true,
				Remaining: remaining,
			})
		}
	}

	if s.events != nil {
		s.events.RecordEvent(ctx, "item_deleted", map[string]any{
			"item_id":               target.id,
			"item_type":             target.typ,
			"library_id":            target.libraryID,
			"deleted_items_count":   len(res.DeletedItemIDs),
			"deleted_files_count":   len(res.DeletedFiles),
			"deleted_folders_count": len(res.DeletedFolders),
		})
	}
	return res, nil
}

func (s *Service) loadDeleteItemRow(ctx context.Context, itemID string) (deleteItemRow, error) {
	var r deleteItemRow
	err := s.db.QueryRowContext(ctx, `
		SELECT id, library_id, type, COALESCE(parent_id,''), COALESCE(series_id,''), COALESCE(season_id,''),
		       COALESCE(nfo_path,''), COALESCE(poster_path,''), COALESCE(backdrop_path,''), COALESCE(thumb_path,'')
		FROM media_items WHERE id = ?
	`, itemID).Scan(&r.id, &r.libraryID, &r.typ, &r.parentID, &r.seriesID, &r.seasonID, &r.nfoPath, &r.posterPath, &r.backdropPath, &r.thumbPath)
	return r, err
}

func (s *Service) collectTargetItems(ctx context.Context, target deleteItemRow) ([]deleteItemRow, error) {
	out := []deleteItemRow{target}
	var query string
	switch target.typ {
	case "Series":
		query = `SELECT id, library_id, type, COALESCE(parent_id,''), COALESCE(series_id,''), COALESCE(season_id,''),
		                COALESCE(nfo_path,''), COALESCE(poster_path,''), COALESCE(backdrop_path,''), COALESCE(thumb_path,'')
		         FROM media_items WHERE series_id = ? AND id != ?`
	case "Season":
		query = `SELECT id, library_id, type, COALESCE(parent_id,''), COALESCE(series_id,''), COALESCE(season_id,''),
		                COALESCE(nfo_path,''), COALESCE(poster_path,''), COALESCE(backdrop_path,''), COALESCE(thumb_path,'')
		         FROM media_items WHERE (season_id = ? OR parent_id = ?) AND id != ?`
	default:
		return out, nil
	}

	var rows *sql.Rows
	var err error
	if target.typ == "Season" {
		rows, err = s.db.QueryContext(ctx, query, target.id, target.id, target.id)
	} else {
		rows, err = s.db.QueryContext(ctx, query, target.id, target.id)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r deleteItemRow
		if err := rows.Scan(&r.id, &r.libraryID, &r.typ, &r.parentID, &r.seriesID, &r.seasonID, &r.nfoPath, &r.posterPath, &r.backdropPath, &r.thumbPath); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (s *Service) loadSourcesForItems(ctx context.Context, itemIDs []string) ([]deleteSourceRow, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	placeholders, args := inPlaceholders(itemIDs)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, item_id, COALESCE(work_id,''), root_path, file_path, kind
		FROM media_sources WHERE item_id IN (`+placeholders+`)
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []deleteSourceRow
	for rows.Next() {
		var r deleteSourceRow
		if err := rows.Scan(&r.id, &r.itemID, &r.workID, &r.rootPath, &r.filePath, &r.kind); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (s *Service) loadExternalSubPaths(ctx context.Context, itemIDs []string) ([]string, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	placeholders, args := inPlaceholders(itemIDs)
	rows, err := s.db.QueryContext(ctx, `SELECT file_path FROM external_subtitles WHERE item_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil && p != "" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func (s *Service) loadThumbPaths(ctx context.Context, itemIDs []string) ([]string, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	placeholders, args := inPlaceholders(itemIDs)
	rows, err := s.db.QueryContext(ctx, `SELECT image_path FROM media_thumbnails WHERE item_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil && p != "" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func (s *Service) loadProtectedRoots(ctx context.Context) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("database uninitialized")
	}
	var roots []string
	lRows, err := s.db.QueryContext(ctx, `SELECT paths_json FROM libraries`)
	if err != nil {
		return nil, fmt.Errorf("load protected library roots: %w", err)
	}
	for lRows.Next() {
		var raw string
		if scanErr := lRows.Scan(&raw); scanErr != nil {
			_ = lRows.Close()
			return nil, fmt.Errorf("scan protected library roots: %w", scanErr)
		}
		var ps []string
		if json.Unmarshal([]byte(raw), &ps) == nil {
			for _, p := range ps {
				trimmed := strings.TrimSpace(p)
				if trimmed == "" {
					continue
				}
				if cp := filepath.Clean(trimmed); cp != "" && cp != "." {
					roots = append(roots, cp)
				}
			}
		}
	}
	if err := lRows.Err(); err != nil {
		_ = lRows.Close()
		return nil, fmt.Errorf("iterate protected library roots: %w", err)
	}
	_ = lRows.Close()

	wRows, err := s.db.QueryContext(ctx, `SELECT source_path, target_root_path FROM watch_dirs`)
	if err != nil {
		return nil, fmt.Errorf("load protected watch roots: %w", err)
	}
	for wRows.Next() {
		var sp, tp string
		if scanErr := wRows.Scan(&sp, &tp); scanErr != nil {
			_ = wRows.Close()
			return nil, fmt.Errorf("scan protected watch roots: %w", scanErr)
		}
		if trimmed := strings.TrimSpace(sp); trimmed != "" {
			if cp := filepath.Clean(trimmed); cp != "" && cp != "." {
				roots = append(roots, cp)
			}
		}
		if trimmed := strings.TrimSpace(tp); trimmed != "" {
			if cp := filepath.Clean(trimmed); cp != "" && cp != "." {
				roots = append(roots, cp)
			}
		}
	}
	if err := wRows.Err(); err != nil {
		_ = wRows.Close()
		return nil, fmt.Errorf("iterate protected watch roots: %w", err)
	}
	_ = wRows.Close()
	return roots, nil
}

type candidateFolder struct {
	dir      string
	rootPath string
}

func (s *Service) candidateFoldersToDelete(ctx context.Context, target deleteItemRow, sources []deleteSourceRow) []candidateFolder {
	var out []candidateFolder
	seen := make(map[string]bool)
	add := func(dir, root string) {
		dir = filepath.Clean(dir)
		root = filepath.Clean(root)
		if dir == "" || root == "" || seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, candidateFolder{dir: dir, rootPath: root})
	}

	switch target.typ {
	case "Series":
		for _, src := range sources {
			add(findSeriesDir(src.rootPath, src.filePath), src.rootPath)
		}
		if len(out) == 0 && target.nfoPath != "" {
			if lib, err := s.GetLibrary(ctx, target.libraryID); err == nil {
				dir := filepath.Dir(target.nfoPath)
				for _, r := range lib.Paths {
					if isStrictlyInsideClean(dir, r) {
						add(dir, r)
						break
					}
				}
			}
		}
	case "Season":
		for _, src := range sources {
			epDir := filepath.Dir(src.filePath)
			seriesDir := findSeriesDir(src.rootPath, src.filePath)
			// Only remove dedicated Season subfolder, never the shared Series root when deleting one Season.
			if filepath.Clean(epDir) != filepath.Clean(seriesDir) {
				add(epDir, src.rootPath)
			}
		}
	case "Episode":
		for _, src := range sources {
			epDir := filepath.Dir(src.filePath)
			seriesDir := findSeriesDir(src.rootPath, src.filePath)
			// Only remove dedicated folder if not directly inside root or shared Series root.
			if filepath.Clean(epDir) != filepath.Clean(seriesDir) {
				add(epDir, src.rootPath)
			}
		}
	default: // Movie, Video
		for _, src := range sources {
			add(filepath.Dir(src.filePath), src.rootPath)
		}
	}
	return out
}

func (s *Service) validateDedicatedFolder(ctx context.Context, dir, rootPath string, protectedRoots []string, targetIDSet map[string]bool) string {
	cleanDir := filepath.Clean(dir)
	cleanRoot := filepath.Clean(rootPath)
	if cleanDir == "" || cleanDir == "/" || cleanDir == cleanRoot {
		return "跳过媒体库根目录，仅删除目标媒体文件: " + cleanDir
	}
	if !isStrictlyInsideClean(cleanDir, cleanRoot) {
		return "路径越界，拒绝删除目录: " + cleanDir
	}
	for _, pr := range protectedRoots {
		if cleanDir == pr || isStrictlyInsideClean(pr, cleanDir) {
			return "目录受保护（媒体库或监控目录），仅删除目标媒体文件: " + cleanDir
		}
	}

	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return "无法解析媒体库根目录: " + err.Error()
	}
	info, lErr := os.Lstat(cleanDir)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return ""
		}
		return "无法访问目录: " + lErr.Error()
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "目标不是真实目录，拒绝整目录删除: " + cleanDir
	}
	realDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil || !isStrictlyInsideClean(realDir, realRoot) {
		return "符号链接越界，拒绝删除目录: " + cleanDir
	}

	// Refuse folder deletion if DB lookup fails (fail-closed) or any OTHER active media_sources live inside this directory.
	if s == nil || s.db == nil {
		return "数据库未就绪，拒绝整目录删除: " + cleanDir
	}
	prefix := cleanDir + string(filepath.Separator)
	rows, err := s.db.QueryContext(ctx, `SELECT item_id, file_path FROM media_sources WHERE missing = 0 AND file_path LIKE ? ESCAPE '\' AND file_path NOT LIKE '%/.yijie-trash/%'`, escapeSQLLike(prefix)+"%")
	if err != nil {
		return fmt.Sprintf("查询目录内其他媒体失败，拒绝整目录删除（%s）: %v", cleanDir, err)
	}
	defer rows.Close()
	for rows.Next() {
		var otherItemID, fp string
		if err := rows.Scan(&otherItemID, &fp); err != nil {
			return fmt.Sprintf("读取目录归属记录失败，拒绝整目录删除（%s）: %v", cleanDir, err)
		}
		if !targetIDSet[otherItemID] {
			return "目录内存在其他媒体文件，保留目录仅删除目标媒体: " + cleanDir
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Sprintf("遍历目录归属记录失败，拒绝整目录删除（%s）: %v", cleanDir, err)
	}

	return ""
}

func escapeSQLLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (s *Service) validateFileWithinRoot(filePath, rootPath string, protectedRoots []string) bool {
	if filePath == "" || rootPath == "" {
		return false
	}
	cleanFile := filepath.Clean(filePath)
	cleanRoot := filepath.Clean(rootPath)
	if !isStrictlyInsideClean(cleanFile, cleanRoot) {
		return false
	}
	for _, pr := range protectedRoots {
		if cleanFile == pr {
			return false
		}
	}
	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return false
	}
	info, lErr := os.Lstat(cleanFile)
	if lErr != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// Remove symlink itself only if its parent directory resolves strictly inside realRoot.
		parentReal, pErr := filepath.EvalSymlinks(filepath.Dir(cleanFile))
		if pErr != nil || (parentReal != realRoot && !isStrictlyInsideClean(parentReal, realRoot)) {
			return false
		}
		return true
	}
	realFile, err := filepath.EvalSymlinks(cleanFile)
	if err != nil || !isStrictlyInsideClean(realFile, realRoot) {
		return false
	}
	return true
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Service) deleteItemsTx(ctx context.Context, target deleteItemRow, targetIDs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	placeholders, args := inPlaceholders(targetIDs)
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_items WHERE id IN (`+placeholders+`)`, args...); err != nil {
		return err
	}

	// Clean empty parent Season / Series containers when episodes or seasons are removed.
	if target.typ == "Episode" && target.seasonID != "" {
		var remEp int
		if tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE season_id = ? AND missing = 0`, target.seasonID).Scan(&remEp) == nil && remEp == 0 {
			_, _ = tx.ExecContext(ctx, `DELETE FROM media_items WHERE id = ? AND type = 'Season'`, target.seasonID)
		}
	}
	if (target.typ == "Episode" || target.typ == "Season") && target.seriesID != "" {
		var remChildren int
		if tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE series_id = ? AND missing = 0`, target.seriesID).Scan(&remChildren) == nil && remChildren == 0 {
			_, _ = tx.ExecContext(ctx, `DELETE FROM media_items WHERE id = ? AND type = 'Series'`, target.seriesID)
		}
	}
	return tx.Commit()
}

func findSameStemSidecars(mediaFile string) []string {
	dir := filepath.Dir(mediaFile)
	base := filepath.Base(mediaFile)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		full := filepath.Join(dir, name)
		if filepath.Clean(full) == filepath.Clean(mediaFile) {
			continue
		}
		if strings.HasPrefix(name, stem+".") || strings.HasPrefix(name, stem+"-") {
			ext := strings.ToLower(filepath.Ext(name))
			switch ext {
			case ".nfo", ".jpg", ".jpeg", ".png", ".webp", ".srt", ".vtt", ".ass", ".ssa", ".sub", ".idx":
				out = append(out, full)
			}
		}
	}
	return out
}

func matchingRootForPath(p string, sources []deleteSourceRow) string {
	for _, src := range sources {
		if isStrictlyInsideClean(p, src.rootPath) {
			return src.rootPath
		}
	}
	return ""
}

func isStrictlyInsideClean(child, parent string) bool {
	c := filepath.Clean(child)
	p := filepath.Clean(parent)
	if c == "" || p == "" || c == p {
		return false
	}
	if p == string(filepath.Separator) {
		return strings.HasPrefix(c, "/")
	}
	return strings.HasPrefix(c, p+string(filepath.Separator))
}

func isUnderAnyDir(p string, dirs map[string]bool) bool {
	cp := filepath.Clean(p)
	for d := range dirs {
		if cp == d || isStrictlyInsideClean(cp, d) {
			return true
		}
	}
	return false
}

func inPlaceholders(vals []string) (string, []any) {
	ps := make([]string, len(vals))
	args := make([]any, len(vals))
	for i, v := range vals {
		ps[i] = "?"
		args[i] = v
	}
	return strings.Join(ps, ","), args
}
