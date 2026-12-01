package thumbs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/probe"
	"yijie/internal/telemetry"
	"yijie/internal/transcode"
)

var ErrThrottledByPlayback = errors.New("当前存在活跃转码播放任务，预览图生成已主动降速暂停")

// ThumbnailRecord describes one generated preview or chapter thumbnail frame (D26 / FR-53).
type ThumbnailRecord struct {
	ID          string `json:"id"`
	ItemID      string `json:"item_id"`
	SourceID    string `json:"source_id"`
	Kind        string `json:"kind"` // preview | chapter
	IntervalSec int    `json:"interval_sec"`
	IndexNum    int    `json:"index_num"`
	TimestampMs int64  `json:"timestamp_ms"`
	ImagePath   string `json:"image_path,omitempty"`
	ImageURL    string `json:"image_url"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	CreatedAt   string `json:"created_at"`
}

// Service generates resumable, load-shedding preview & chapter JPEG thumbnails (FR-53).
type Service struct {
	db        *sql.DB
	cfg       *config.Manager
	transcode *transcode.Manager
	events    *telemetry.EventStore
}

func NewService(db *sql.DB, cfg *config.Manager, tm *transcode.Manager, events *telemetry.EventStore) *Service {
	return &Service{
		db:        db,
		cfg:       cfg,
		transcode: tm,
		events:    events,
	}
}

// GenerateItemThumbnails extracts evenly spaced preview or chapter JPEG thumbnails without duplicating already cached frames (FR-53).
func (s *Service) GenerateItemThumbnails(ctx context.Context, itemID, kind string, intervalSec int) ([]ThumbnailRecord, error) {
	c := s.cfg.Get()
	if !c.EnablePreviewThumbnails {
		return nil, errors.New("预览图生成已在系统配置中关闭")
	}
	if kind != "chapter" {
		kind = "preview"
	}
	if intervalSec <= 0 {
		if kind == "chapter" {
			intervalSec = 300
		} else {
			intervalSec = 10
		}
	}

	// FR-53: yield when live playback transcoding is active so playback quality is prioritized.
	if s.transcode != nil && s.transcode.ActiveCount() > 0 {
		return nil, ErrThrottledByPlayback
	}

	var srcID, srcKind, filePath, strmTarget string
	var runtimeTicks int64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, kind, file_path, COALESCE(strm_target,''), COALESCE(runtime_ticks,0)
		FROM media_sources
		WHERE item_id = ? AND missing = 0
		ORDER BY created_at ASC LIMIT 1
	`, itemID).Scan(&srcID, &srcKind, &filePath, &strmTarget, &runtimeTicks)
	if err != nil {
		return nil, fmt.Errorf("未找到可用媒体来源: %w", err)
	}
	if srcKind != "local" {
		return nil, errors.New("预览图任务仅支持本地或挂载路径媒体")
	}
	mediaPath := filePath
	if strmTarget != "" {
		mediaPath = strmTarget
	}

	if runtimeTicks <= 0 {
		if info, pErr := probe.ProbeMedia(ctx, c.FFprobePath, mediaPath); pErr == nil && info.RuntimeTicks > 0 {
			runtimeTicks = info.RuntimeTicks
		}
	}
	durSec := int(runtimeTicks / 10_000_000)
	if durSec <= 0 {
		durSec = 2
	}

	var timestampsMs []int64
	if durSec <= intervalSec {
		timestampsMs = append(timestampsMs, int64(durSec/2)*1000)
	} else {
		for sec := 0; sec < durSec; sec += intervalSec {
			timestampsMs = append(timestampsMs, int64(sec)*1000)
			if len(timestampsMs) >= 120 {
				break
			}
		}
	}

	existing := make(map[int]string)
	rows, err := s.db.QueryContext(ctx,
		`SELECT index_num, image_path FROM media_thumbnails WHERE item_id = ? AND kind = ? AND interval_sec = ?`,
		itemID, kind, intervalSec,
	)
	if err == nil {
		for rows.Next() {
			var idx int
			var p string
			if rows.Scan(&idx, &p) == nil {
				if _, stErr := os.Stat(p); stErr == nil {
					existing[idx] = p
				}
			}
		}
		_ = rows.Close()
	}

	ffBin := c.FFmpegPath
	if ffBin == "" {
		ffBin = "ffmpeg"
	}
	ffPath, err := exec.LookPath(ffBin)
	if err != nil {
		return nil, errors.New("未找到 ffmpeg，无法生成预览图")
	}

	outDir := filepath.Join(s.cfg.ThumbnailsDir(), itemID)
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return nil, err
	}

	for idx, tsMs := range timestampsMs {
		if ctx.Err() != nil {
			return s.ListThumbnails(context.Background(), itemID, kind)
		}
		if s.transcode != nil && s.transcode.ActiveCount() > 0 {
			return nil, ErrThrottledByPlayback
		}
		if _, ok := existing[idx]; ok {
			continue
		}

		outPath := filepath.Join(outDir, fmt.Sprintf("%s_%d_%04d.jpg", kind, intervalSec, idx))
		secArg := fmt.Sprintf("%.3f", float64(tsMs)/1000.0)
		args := []string{"-v", "error", "-y", "-ss", secArg, "-i", mediaPath, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", outPath}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		out, rErr := exec.CommandContext(cctx, ffPath, args...).CombinedOutput()
		cancel()
		if rErr != nil {
			return nil, fmt.Errorf("生成第 %d 帧预览图失败: %s", idx, strings.TrimSpace(string(out)))
		}

		id := crypto.StableGUID("thumb", fmt.Sprintf("%s:%s:%d:%d", itemID, kind, intervalSec, idx))
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, _ = s.db.ExecContext(ctx, `
			INSERT INTO media_thumbnails(id, item_id, source_id, kind, interval_sec, index_num, timestamp_ms, image_path, width, height, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, 320, 180, ?)
			ON CONFLICT(item_id, kind, interval_sec, index_num) DO UPDATE SET
				timestamp_ms = excluded.timestamp_ms,
				image_path = excluded.image_path
		`, id, itemID, srcID, kind, intervalSec, idx, tsMs, outPath, now)
	}

	return s.ListThumbnails(ctx, itemID, kind)
}

func (s *Service) ListThumbnails(ctx context.Context, itemID, kind string) ([]ThumbnailRecord, error) {
	query := `SELECT id, item_id, source_id, kind, interval_sec, index_num, timestamp_ms, image_path, width, height, created_at
	          FROM media_thumbnails WHERE item_id = ?`
	args := []any{itemID}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, kind)
	}
	query += ` ORDER BY kind ASC, index_num ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ThumbnailRecord{}
	for rows.Next() {
		var r ThumbnailRecord
		if err := rows.Scan(&r.ID, &r.ItemID, &r.SourceID, &r.Kind, &r.IntervalSec, &r.IndexNum, &r.TimestampMs, &r.ImagePath, &r.Width, &r.Height, &r.CreatedAt); err == nil {
			r.ImageURL = fmt.Sprintf("/Items/%s/Thumbnails/%d?kind=%s", r.ItemID, r.IndexNum, r.Kind)
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Service) GetThumbnailPath(ctx context.Context, itemID, kind string, index int) (string, error) {
	if kind == "" {
		kind = "preview"
	}
	var p string
	err := s.db.QueryRowContext(ctx,
		`SELECT image_path FROM media_thumbnails WHERE item_id = ? AND kind = ? AND index_num = ? LIMIT 1`,
		itemID, kind, index,
	).Scan(&p)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(filepath.Clean(p), filepath.Clean(s.cfg.ThumbnailsDir())) {
		return "", os.ErrPermission
	}
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return p, nil
}
