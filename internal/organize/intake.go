//go:build unix

package organize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yijie/internal/config"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/mediautil"
)

var _ kernel.LocalIntakeHandler = (*Service)(nil)

// IntakeLocalFile validates a completed local downloader file against authorized roots and ingests it
// into the library directory according to config.LocalTransferIntakeMode.
func (s *Service) IntakeLocalFile(ctx context.Context, req kernel.LocalIntakeRequest) (*kernel.LocalIntakeResult, error) {
	srcPath := strings.TrimSpace(req.SourcePath)
	if srcPath == "" || !filepath.IsAbs(srcPath) {
		return nil, fmt.Errorf("无效的本地下载文件路径: %q", req.SourcePath)
	}
	srcPath = filepath.Clean(srcPath)

	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return nil, fmt.Errorf("本地下载文件不可访问 (%s): %w", srcPath, err)
	}
	if srcInfo.IsDir() {
		return nil, fmt.Errorf("本地下载路径为目录而非文件: %s", srcPath)
	}

	allowedRoots := s.collectAuthorizedLocalRoots(ctx)
	matchedAllowedRoot, ok := findContainingAuthorizedRoot(allowedRoots, srcPath)
	if !ok {
		return nil, fmt.Errorf("本地下载文件路径不在允许的媒体目录或媒体库范围内，请将其上级目录添加到系统设置的「媒体目录白名单」: %s", srcPath)
	}

	var cfgSnapshot config.Config
	if s.cfg != nil {
		cfgSnapshot = s.cfg.Get()
	} else {
		cfgSnapshot = config.DefaultConfig()
	}
	mode, valid := config.NormalizeLocalTransferIntakeMode(cfgSnapshot.LocalTransferIntakeMode)
	if !valid {
		mode = config.LocalTransferIntakeHardlink
	}

	// Readonly mount keeps the seeding file in place without moving, copying, or linking.
	if mode == config.LocalTransferIntakeReadonlyMount {
		libID := strings.TrimSpace(req.TargetLibraryID)
		rootPath := matchedAllowedRoot
		if lib, libRoot, found := s.resolveLibraryForPath(ctx, srcPath); found {
			rootPath = libRoot
			if libID == "" {
				libID = lib.ID
			}
		}
		res := &kernel.LocalIntakeResult{
			FinalPath: srcPath,
			RootPath:  rootPath,
			LibraryID: libID,
			ModeUsed:  config.LocalTransferIntakeReadonlyMount,
			SizeBytes: srcInfo.Size(),
		}
		s.recordLocalIntakeEvent(ctx, srcPath, res)
		return res, nil
	}

	parsed := buildIntakeParsedMedia(srcPath, req)
	targetRoot, targetLibID, err := s.resolveIntakeTargetRoot(ctx, req.TargetLibraryID, parsed)
	if err != nil {
		return nil, err
	}

	targetPath, err := BuildTargetPath(targetRoot, "", srcPath, parsed)
	if err != nil {
		return nil, err
	}

	finalPath, sameExisting, err := resolveNonCollidingTargetPath(targetRoot, targetPath, srcPath, srcInfo)
	if err != nil {
		return nil, err
	}
	if sameExisting {
		res := &kernel.LocalIntakeResult{
			FinalPath: finalPath,
			RootPath:  targetRoot,
			LibraryID: targetLibID,
			ModeUsed:  mode,
			SizeBytes: srcInfo.Size(),
			Note:      "目标路径已存在同一文件，直接挂载",
		}
		s.recordLocalIntakeEvent(ctx, srcPath, res)
		return res, nil
	}

	if err := s.checkIntakeFreeSpace(ctx, targetRoot, mode, cfgSnapshot.MinFreeSpaceMB, srcInfo.Size()); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建目标媒体目录失败: %w", err)
	}
	if err := ensureInsideRoot(targetRoot, finalPath); err != nil {
		return nil, err
	}

	linkFn := s.linkFn
	if linkFn == nil {
		linkFn = os.Link
	}

	actualMode := mode
	note := ""
	outPath := finalPath
	outRoot := targetRoot
	outLibID := targetLibID

	switch mode {
	case config.LocalTransferIntakeHardlink:
		if err := linkFn(srcPath, finalPath); err != nil {
			if isCrossDeviceErr(err) {
				// Preserve seeding safety and zero duplicate disk consumption when source & library span filesystems.
				actualMode = config.LocalTransferIntakeReadonlyMount
				outPath = srcPath
				outRoot = matchedAllowedRoot
				if lib, libRoot, found := s.resolveLibraryForPath(ctx, srcPath); found {
					outRoot = libRoot
					outLibID = lib.ID
				}
				note = "跨文件系统硬链不可用，已自动改为原地只读挂载"
			} else {
				return nil, fmt.Errorf("创建硬链接失败: %w", err)
			}
		}
	case config.LocalTransferIntakeCopy:
		if err := atomicCopyFile(ctx, srcPath, finalPath); err != nil {
			return nil, fmt.Errorf("复制本地下载文件失败: %w", err)
		}
	case config.LocalTransferIntakeMove:
		if err := os.Rename(srcPath, finalPath); err != nil {
			if isCrossDeviceErr(err) {
				if cErr := atomicCopyFile(ctx, srcPath, finalPath); cErr != nil {
					return nil, fmt.Errorf("跨盘移动复制失败: %w", cErr)
				}
				if rmErr := os.Remove(srcPath); rmErr != nil {
					_ = os.Remove(finalPath)
					return nil, fmt.Errorf("移动删除源文件失败: %w", rmErr)
				}
				note = "跨文件系统移动已通过原子复制+删除完成"
			} else {
				return nil, fmt.Errorf("移动本地下载文件失败: %w", err)
			}
		}
	}

	outSize := srcInfo.Size()
	if st, sErr := os.Stat(outPath); sErr == nil {
		outSize = st.Size()
	}

	res := &kernel.LocalIntakeResult{
		FinalPath: outPath,
		RootPath:  outRoot,
		LibraryID: outLibID,
		ModeUsed:  actualMode,
		SizeBytes: outSize,
		Note:      note,
	}
	s.recordLocalIntakeEvent(ctx, srcPath, res)
	return res, nil
}

func (s *Service) collectAuthorizedLocalRoots(ctx context.Context) []string {
	seen := make(map[string]struct{})
	var roots []string
	addRoot := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return
		}
		clean := filepath.Clean(trimmed)
		if clean == "/" {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}

	if s.cfg != nil {
		for _, d := range s.cfg.Get().MediaDirs {
			addRoot(d)
		}
	}
	if s.libSvc != nil {
		if libs, err := s.libSvc.ListLibraries(ctx); err == nil {
			for _, l := range libs {
				for _, p := range l.Paths {
					addRoot(p)
				}
			}
		}
	}
	if s.db != nil {
		rows, err := s.db.QueryContext(ctx, `SELECT source_path, target_root_path FROM organize_watch_dirs`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var srcP, tgtP string
				if rows.Scan(&srcP, &tgtP) == nil {
					addRoot(srcP)
					addRoot(tgtP)
				}
			}
		}
	}
	return roots
}

func findContainingAuthorizedRoot(roots []string, srcPath string) (string, bool) {
	best := ""
	for _, root := range roots {
		if err := ensureInsideRoot(root, srcPath); err == nil {
			if len(root) > len(best) {
				best = root
			}
		}
	}
	return best, best != ""
}

func buildIntakeParsedMedia(srcPath string, req kernel.LocalIntakeRequest) mediautil.ParsedMedia {
	parsed := mediautil.ParseFilename(srcPath)
	if req.Work != nil && strings.TrimSpace(req.Work.Title) != "" {
		parsed.Title = strings.TrimSpace(req.Work.Title)
		if req.Work.Year > 0 {
			parsed.Year = req.Work.Year
		}
		if req.Work.Kind == kernel.WorkKindSeries || req.Work.Kind == kernel.WorkKindEpisode {
			parsed.Type = "Episode"
		} else {
			parsed.Type = "Movie"
		}
	} else if strings.TrimSpace(req.CandidateTitle) != "" && strings.TrimSpace(parsed.Title) == "" {
		parsed.Title = strings.TrimSpace(req.CandidateTitle)
	}
	if req.SeasonNumber > 0 || req.EpisodeNumber > 0 {
		parsed.Type = "Episode"
		if req.SeasonNumber > 0 {
			parsed.Season = req.SeasonNumber
		} else if parsed.Season <= 0 {
			parsed.Season = 1
		}
		if req.EpisodeNumber > 0 {
			parsed.Episode = req.EpisodeNumber
		}
	}
	return parsed
}

func (s *Service) resolveIntakeTargetRoot(ctx context.Context, targetLibraryID string, parsed mediautil.ParsedMedia) (string, string, error) {
	if s.libSvc == nil {
		return "", "", errors.New("未配置媒体库服务，无法确定本地入库目标目录")
	}
	libs, err := s.libSvc.ListLibraries(ctx)
	if err != nil {
		return "", "", err
	}

	targetLibraryID = strings.TrimSpace(targetLibraryID)
	if targetLibraryID != "" {
		for _, l := range libs {
			if l.ID == targetLibraryID {
				for _, p := range l.Paths {
					if clean := strings.TrimSpace(p); clean != "" {
						return filepath.Clean(clean), l.ID, nil
					}
				}
			}
		}
	}

	wantType := library.TypeMovie
	if parsed.Type == "Episode" {
		wantType = library.TypeSeries
	}
	for _, candidateType := range []library.LibraryType{wantType, library.TypeOther} {
		for _, l := range libs {
			if l.Type == candidateType {
				for _, p := range l.Paths {
					if clean := strings.TrimSpace(p); clean != "" {
						return filepath.Clean(clean), l.ID, nil
					}
				}
			}
		}
	}
	return "", "", errors.New("未找到目标媒体库目录，请先在「媒体库」中配置对应目录，或将本地下载入库方式设为「原地只读挂载」")
}

func resolveNonCollidingTargetPath(targetRoot, targetPath, srcPath string, srcInfo os.FileInfo) (string, bool, error) {
	if err := ensureInsideRoot(targetRoot, targetPath); err != nil {
		return "", false, err
	}
	existInfo, err := os.Stat(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return targetPath, false, nil
		}
		return "", false, fmt.Errorf("检查目标路径失败: %w", err)
	}
	if os.SameFile(srcInfo, existInfo) {
		return targetPath, true, nil
	}

	sum := sha256.Sum256([]byte(srcPath))
	tag := hex.EncodeToString(sum[:])[:8]
	ext := filepath.Ext(targetPath)
	stem := strings.TrimSuffix(targetPath, ext)
	altPath := fmt.Sprintf("%s [%s]%s", stem, tag, ext)
	if err := ensureInsideRoot(targetRoot, altPath); err != nil {
		return "", false, err
	}
	if altInfo, altErr := os.Stat(altPath); altErr == nil && os.SameFile(srcInfo, altInfo) {
		return altPath, true, nil
	}
	return altPath, false, nil
}

func (s *Service) checkIntakeFreeSpace(ctx context.Context, targetRoot, mode string, minFreeMB, fileSize int64) error {
	if s.freeFn == nil {
		return nil
	}
	minFreeBytes := uint64(0)
	if minFreeMB > 0 {
		minFreeBytes = uint64(minFreeMB) * 1024 * 1024
	}
	freeBytes, err := s.freeFn(targetRoot)
	if err != nil {
		return nil
	}
	needed := minFreeBytes
	if mode == config.LocalTransferIntakeCopy || mode == config.LocalTransferIntakeMove {
		if fileSize > 0 {
			needed += uint64(fileSize)
		}
	}
	if freeBytes < needed {
		if s.events != nil {
			s.events.RecordAlert(ctx, "error", "organize", "DISK_LOW", fmt.Sprintf("目标目录 %s 可用空间不足，暂停本地下载入库", targetRoot))
		}
		return errors.New("目标媒体库磁盘可用空间不足")
	}
	return nil
}

func (s *Service) recordLocalIntakeEvent(ctx context.Context, srcPath string, res *kernel.LocalIntakeResult) {
	if s.events == nil || res == nil {
		return
	}
	s.events.RecordEvent(ctx, "local_transfer_intake", map[string]any{
		"mode":        res.ModeUsed,
		"source_path": srcPath,
		"final_path":  res.FinalPath,
		"library_id":  res.LibraryID,
		"note":        res.Note,
	})
}
