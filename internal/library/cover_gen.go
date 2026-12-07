package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"

	"yijie/internal/mediautil"
)

// IsAutoCoverPath reports whether a library cover path was auto-generated rather than manually uploaded.
func IsAutoCoverPath(p string) bool {
	base := filepath.Base(strings.TrimSpace(p))
	return strings.HasPrefix(base, "auto_")
}

// GenerateLibraryCover builds a 16:9 collage cover from library posters/backdrops and saves it atomically.
// When force is false, manually uploaded covers are preserved untouched.
func (s *Service) GenerateLibraryCover(ctx context.Context, id string, force bool) (string, bool, error) {
	if s.cfg == nil {
		return "", false, errors.New("config manager unavailable")
	}

	var libType, coverPath string
	err := s.db.QueryRowContext(ctx, `SELECT type, COALESCE(cover_path,'') FROM libraries WHERE id = ?`, id).Scan(&libType, &coverPath)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, errors.New("媒体库不存在")
		}
		return "", false, err
	}
	coverPath = strings.TrimSpace(coverPath)
	if !force && coverPath != "" && !IsAutoCoverPath(coverPath) {
		// Respect user-uploaded custom cover unless explicitly regenerated.
		return "", false, nil
	}

	type artRow struct {
		poster, backdrop, thumb string
	}
	loadArtRows := func(topLevelOnly bool) ([]artRow, error) {
		query := `
			SELECT COALESCE(poster_path,''), COALESCE(backdrop_path,''), COALESCE(thumb_path,'')
			FROM media_items
			WHERE library_id = ? AND missing = 0
		`
		if topLevelOnly {
			query += ` AND type IN ('Movie','Series','Video')`
		}
		query += ` AND (poster_path != '' OR backdrop_path != '' OR thumb_path != '')
			ORDER BY CASE WHEN community_rating > 0 THEN community_rating ELSE 0 END DESC, updated_at DESC
			LIMIT 24`
		rows, qErr := s.db.QueryContext(ctx, query, id)
		if qErr != nil {
			return nil, qErr
		}
		defer rows.Close()
		var out []artRow
		for rows.Next() {
			var r artRow
			if rows.Scan(&r.poster, &r.backdrop, &r.thumb) == nil {
				out = append(out, r)
			}
		}
		return out, rows.Err()
	}

	candidates, err := loadArtRows(true)
	if err != nil {
		return "", false, err
	}
	if len(candidates) == 0 {
		candidates, err = loadArtRows(false)
		if err != nil {
			return "", false, err
		}
	}

	var posters []image.Image
	var backdrop image.Image
	seenFiles := make(map[string]bool)

	for _, c := range candidates {
		if backdrop == nil && strings.TrimSpace(c.backdrop) != "" {
			bp := filepath.Clean(strings.TrimSpace(c.backdrop))
			if img, dErr := mediautil.DecodeImageFile(bp); dErr == nil {
				backdrop = img
			}
		}
		if len(posters) >= 5 {
			continue
		}
		posterCand := strings.TrimSpace(c.poster)
		if posterCand == "" {
			posterCand = strings.TrimSpace(c.thumb)
		}
		if posterCand == "" {
			continue
		}
		cp := filepath.Clean(posterCand)
		if seenFiles[cp] {
			continue
		}
		if img, dErr := mediautil.DecodeImageFile(cp); dErr == nil {
			seenFiles[cp] = true
			posters = append(posters, img)
		}
	}

	if len(posters) == 0 && backdrop == nil {
		if force {
			return "", false, errors.New("媒体库内暂无可用的海报或剧照，请先扫描或刮削媒体")
		}
		return "", false, nil
	}

	jpegBytes, err := mediautil.ComposeLibraryCover(posters, backdrop, libType)
	if err != nil {
		return "", false, fmt.Errorf("compose cover: %w", err)
	}

	dir := s.cfg.LibraryCoversDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", false, fmt.Errorf("create library covers dir: %w", err)
	}
	dstPath := filepath.Join(dir, "auto_"+id+".jpg")
	tmpPath := dstPath + ".tmp"
	if err := os.WriteFile(tmpPath, jpegBytes, 0o644); err != nil {
		return "", false, fmt.Errorf("write auto cover tmp: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", false, fmt.Errorf("save auto cover: %w", err)
	}

	tag, err := s.SetLibraryCover(ctx, id, dstPath)
	if err != nil {
		return "", false, err
	}
	return tag, true, nil
}
