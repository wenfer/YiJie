package transcode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
)

const MaxRetainedSessions = 5

var (
	ErrTranscodeDisabled = errors.New("转码功能已关闭")
	ErrConcurrencyLimit  = errors.New("已达到最大并发转码上限")
	ErrLowDiskSpace      = errors.New("转码临时目录可用空间不足，已暂停新会话")
	ErrFFmpegUnavailable = errors.New("未找到可用的 ffmpeg 可执行文件")
)

// SessionRequest defines parameters to start or reuse an on-demand HLS transcoding session.
type SessionRequest struct {
	PlaySessionID       string
	UserID              string
	DeviceID            string
	ItemID              string
	MediaSourceID       string
	InputPath           string
	Format              string // "ts" or "fmp4"
	MaxBitrate          int64  // bits per second
	SourceWidth         int
	SourceHeight        int
	SourceBitrate       int64
	SourceVideoCodec    string
	MaxWidth            int
	MaxHeight           int
	TargetWidth         int    // resolved output width (0 = keep source)
	TargetHeight        int    // resolved output height (0 = keep source)
	CapWidth            int    // non-upscaling max width when source dimensions are unknown
	CapHeight           int    // non-upscaling max height when source dimensions are unknown
	VideoBitrate        int64  // resolved target video bps
	AudioBitrate        int64  // resolved target audio bps
	StartTicks            int64  // Jellyfin ticks (10,000,000 ticks/sec)
	AudioStreamIndex      *int   // explicit container audio stream index (nil = default 0:a:0?)
	SubtitleFile          string // external text subtitle path for burn-in
	SubtitleStreamIndex   int    // embedded subtitle stream index (<0 if none)
	SubtitleRelativeIndex int    // 0-based subtitle-relative index for ffmpeg subtitles=:si= (-1 if unset)
	SubtitleCodec         string // e.g., srt, ass, vtt, pgssub, dvd_subtitle
	SubtitleMethod        string // "Encode" to burn in
	VideoCodec          string // "" / "h264" (default HLS) or "av1" (experimental fMP4)
	DynamicRange        string // "" / "SDR", "HDR10", "DOVI_P5", "DOVI_P8" (tone-mapping)
	ForceBackend        string // optional explicit backend override
}

// StageAttempt records execution details of a single backend stage inside a transcode session.
type StageAttempt struct {
	Stage      string `json:"stage"`
	DevicePath string `json:"device_path,omitempty"`
	Status     string `json:"status"` // "running" | "succeeded" | "failed" | "timed_out" | "canceled"
	DurationMs int64  `json:"duration_ms"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Command    string `json:"command,omitempty"`
	Error      string `json:"error,omitempty"`
	StderrTail string `json:"stderr_tail,omitempty"`
}

// SessionInfo describes an active or historical transcode session for runtime APIs & Admin UI.
type SessionInfo struct {
	ID               string         `json:"id"`
	PlaySessionID    string         `json:"play_session_id"`
	UserID           string         `json:"user_id"`
	DeviceID         string         `json:"device_id,omitempty"`
	ItemID           string         `json:"item_id"`
	ItemTitle        string         `json:"item_title,omitempty"`
	MediaSourceID    string         `json:"media_source_id"`
	Format           string         `json:"format"`
	RequestedBackend string         `json:"requested_backend"`
	ActualBackend    string         `json:"actual_backend"`
	DevicePath       string         `json:"device_path,omitempty"`
	SourceVideoCodec string         `json:"source_video_codec,omitempty"`
	TargetVideoCodec string         `json:"target_video_codec,omitempty"`
	FallbackReason   string         `json:"fallback_reason,omitempty"`
	FFmpegCommand    string         `json:"ffmpeg_command,omitempty"`
	ExitError        string         `json:"exit_error,omitempty"`
	ExitCode         *int           `json:"exit_code,omitempty"`
	StderrTail       string         `json:"stderr_tail,omitempty"`
	StageHistory     []StageAttempt `json:"stage_history,omitempty"`
	Bitrate          int64          `json:"bitrate"`
	VideoBitrate     int64          `json:"video_bitrate,omitempty"`
	AudioBitrate     int64          `json:"audio_bitrate,omitempty"`
	TargetWidth      int            `json:"target_width,omitempty"`
	TargetHeight     int            `json:"target_height,omitempty"`
	StartTicks       int64          `json:"start_ticks"`
	SubtitleMethod   string         `json:"subtitle_method,omitempty"`
	ThrottleSecs     int            `json:"throttle_secs"`
	Throttled        bool           `json:"throttled"`
	ThrottleCount    int            `json:"throttle_count"`
	BufferedAheadSec int            `json:"buffered_ahead_sec"`
	Status           string         `json:"status"`
	TempDir          string         `json:"temp_dir"`
	StartedAt        string         `json:"started_at"`
	LastAccessAt     string         `json:"last_access_at"`
	StoppedAt        string         `json:"stopped_at,omitempty"`
}

type activeSession struct {
	info                SessionInfo
	audioStreamIndex    int
	subtitleFile        string
	subtitleStreamIndex int
	subtitleCodec       string
	mu                  sync.Mutex
	cmd                 *exec.Cmd
	pid                 int
	stderrBuf           *tailBuffer
	doneCh              chan struct{}
	stopMonCh           chan struct{}
	waitErr             error
	accepted            bool
	stopped             bool
	throttled           bool
	throttleSecs        int
	lastServedSeg       int
	lastAcc             time.Time
}

func (s *activeSession) getStatus() string {
	s.mu.Lock()
	st := s.info.Status
	s.mu.Unlock()
	return st
}

// Manager orchestrates bounded ffmpeg HLS transcode processes, staged hardware->software fallback, and cleanup.
type Manager struct {
	db     *sql.DB
	cfg    *config.Manager
	events *telemetry.EventStore
	logger *slog.Logger

	mu       sync.Mutex
	sessions map[string]*activeSession // id -> session

	// Optional wait timeout before treating first HLS segment creation as stalled (defaults to 30s).
	FirstSegmentTimeout time.Duration

	// Hooks for deterministic unit testing of low-disk and backend failure injection.
	DiskFreeFn   func(string) (uint64, error)
	LookPathFn   func(string) (string, error)
	InjectFailHW bool
}

func (m *Manager) firstSegmentTimeout() time.Duration {
	if m != nil && m.FirstSegmentTimeout > 0 {
		return m.FirstSegmentTimeout
	}
	return 30 * time.Second
}

func NewManager(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore, logger *slog.Logger) *Manager {
	return &Manager{
		db:         db,
		cfg:        cfg,
		events:     events,
		logger:     logger,
		sessions:   make(map[string]*activeSession),
		DiskFreeFn: mediautil.DiskFreeBytes,
		LookPathFn: exec.LookPath,
	}
}

// ActiveCount returns the number of currently running transcode processes (also used to throttle preview thumbnail tasks).
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sessions {
		if s.getStatus() == "running" {
			n++
		}
	}
	return n
}

// ListActive returns active and recent in-memory sessions sorted newest first.
func (m *Manager) ListActive() []SessionInfo {
	m.mu.Lock()
	sessions := make([]*activeSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	out := make([]SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, snapshotSession(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt > out[j].StartedAt })
	return out
}

func snapshotSession(s *activeSession) SessionInfo {
	s.mu.Lock()
	cp := s.info
	cp.LastAccessAt = s.lastAcc.UTC().Format(time.RFC3339)
	if len(s.info.StageHistory) > 0 {
		cp.StageHistory = append([]StageAttempt(nil), s.info.StageHistory...)
	}
	buf := s.stderrBuf
	s.mu.Unlock()
	if buf != nil {
		if tail := clipTail(telemetry.RedactURLsInText(buf.String()), 4096); tail != "" {
			cp.StderrTail = tail
		}
	}
	return cp
}

// ActiveFFmpegPIDs returns PIDs of currently running FFmpeg transcode processes.
func (m *Manager) ActiveFFmpegPIDs() []int {
	m.mu.Lock()
	sessions := make([]*activeSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	var pids []int
	for _, s := range sessions {
		s.mu.Lock()
		if s.info.Status == "running" && s.pid > 0 {
			pids = append(pids, s.pid)
		}
		s.mu.Unlock()
	}
	return pids
}

// StartOrReuse starts (or reuses/seeks) an on-demand HLS transcoding session with concurrency cap, low-disk guard, and hardware->software fallback.
func (m *Manager) StartOrReuse(ctx context.Context, req SessionRequest) (SessionInfo, error) {
	c := m.cfg.Get()
	if !c.EnableTranscoding {
		return SessionInfo{}, ErrTranscodeDisabled
	}

	req.Format = normalizeFormat(req.Format, c.TranscodeFormat)
	if req.PlaySessionID == "" {
		req.PlaySessionID = crypto.RandomGUID()
	}

	// Resolve target resolution & audio/video bitrate allocation when adaptive transcoding is enabled
	// or explicit caps are given.
	if req.TargetWidth == 0 || req.TargetHeight == 0 || req.VideoBitrate == 0 || req.AudioBitrate == 0 {
		if c.EnableAdaptiveTranscoding || req.MaxWidth > 0 || req.MaxHeight > 0 {
			tgt := SelectAdaptiveTarget(req.SourceWidth, req.SourceHeight, req.MaxBitrate, req.MaxWidth, req.MaxHeight)
			if req.TargetWidth == 0 {
				req.TargetWidth = tgt.Width
			}
			if req.TargetHeight == 0 {
				req.TargetHeight = tgt.Height
			}
			if req.CapWidth == 0 {
				req.CapWidth = tgt.CapWidth
			}
			if req.CapHeight == 0 {
				req.CapHeight = tgt.CapHeight
			}
			if req.VideoBitrate == 0 {
				req.VideoBitrate = tgt.VideoBitrate
			}
			if req.AudioBitrate == 0 {
				req.AudioBitrate = tgt.AudioBitrate
			}
		} else if req.MaxBitrate > 0 {
			req.VideoBitrate = int64(float64(req.MaxBitrate) * 0.85)
			if req.VideoBitrate < 128_000 {
				req.VideoBitrate = 128_000
			}
			req.AudioBitrate = 128_000
		}
	}

	wantAudioIdx := -1
	if req.AudioStreamIndex != nil && *req.AudioStreamIndex >= 0 {
		wantAudioIdx = *req.AudioStreamIndex
	}

	// Reuse matching active session or stop superseded session on Seek / ABR variant switch.
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		matchBase := s.info.PlaySessionID == req.PlaySessionID && s.info.ItemID == req.ItemID && (s.info.Status == "running" || s.info.Status == "completed")
		matchParams := matchBase &&
			s.info.StartTicks == req.StartTicks &&
			s.info.Format == req.Format &&
			s.info.Bitrate == req.MaxBitrate &&
			s.info.TargetWidth == req.TargetWidth &&
			s.info.TargetHeight == req.TargetHeight &&
			s.audioStreamIndex == wantAudioIdx &&
			s.info.SubtitleMethod == req.SubtitleMethod &&
			s.subtitleFile == req.SubtitleFile &&
			s.subtitleStreamIndex == req.SubtitleStreamIndex &&
			s.subtitleCodec == req.SubtitleCodec
		if matchParams {
			s.lastAcc = time.Now().UTC()
			info := s.info
			s.mu.Unlock()
			m.mu.Unlock()
			return info, nil
		}
		s.mu.Unlock()
		if matchBase {
			// Seek or parameter change: tear down old session first cleanly so we don't leak processes or exhaust concurrency quota.
			delete(m.sessions, id)
			m.mu.Unlock()
			m.terminateSession(s)
			m.mu.Lock()
			break
		}
	}

	maxConc := c.TranscodeMaxConcurrent
	if maxConc <= 0 {
		maxConc = 2
	}
	runningCnt := 0
	for _, s := range m.sessions {
		if s.getStatus() == "running" {
			runningCnt++
		}
	}
	m.mu.Unlock()

	if runningCnt >= maxConc {
		return SessionInfo{}, fmt.Errorf("%w (%d/%d)", ErrConcurrencyLimit, runningCnt, maxConc)
	}

	tempRoot := m.cfg.TranscodeDir()
	if err := os.MkdirAll(tempRoot, 0o750); err != nil {
		return SessionInfo{}, fmt.Errorf("create transcode root: %w", err)
	}
	minFreeMB := c.TranscodeMinFreeMB
	if minFreeMB <= 0 {
		minFreeMB = 1024
	}
	if freeBytes, err := m.DiskFreeFn(tempRoot); err == nil {
		if freeBytes < uint64(minFreeMB)*1024*1024 {
			if m.events != nil {
				m.events.RecordAlert(ctx, "error", "transcode", "TRANSCODE_LOW_DISK",
					fmt.Sprintf("转码临时目录空间不足 (%d MB < %d MB)，已暂停新转码会话", freeBytes/(1024*1024), minFreeMB))
			}
			return SessionInfo{}, ErrLowDiskSpace
		}
	}

	ffBin := c.FFmpegPath
	if ffBin == "" {
		ffBin = "ffmpeg"
	}
	ffPath, err := m.LookPathFn(ffBin)
	if err != nil {
		return SessionInfo{}, ErrFFmpegUnavailable
	}

	requested := strings.ToLower(strings.TrimSpace(req.ForceBackend))
	if requested == "" {
		requested = strings.ToLower(strings.TrimSpace(c.TranscodeBackend))
	}
	if requested == "" {
		requested = "auto"
	}

	needsCPUFilter := (req.SubtitleMethod == "Encode" && (req.SubtitleFile != "" || req.SubtitleStreamIndex >= 0)) || isDolbyVisionRange(req.DynamicRange)
	allowVAAPIDecode := !needsCPUFilter && canUseVAAPIDecodeStage(req.SourceVideoCodec, req.DynamicRange)
	var stages []string
	if requested == "omx" {
		if c.EnableExperimentalHWBackends && canUseOMXDecodeStage(req.SourceVideoCodec, req.DynamicRange) {
			stages = []string{"omx_decode", "software"}
		} else {
			stages = []string{"software"}
		}
	} else {
		stages = buildBackendLadderForRequest(requested, c.TranscodeDevice, needsCPUFilter, c.EnableExperimentalHWBackends, allowVAAPIDecode)
	}
	if len(stages) == 0 {
		stages = []string{"software"}
	}

	sessID := crypto.RandomGUID()
	sessDir := filepath.Join(tempRoot, sessID)
	var fallbackReasons []string
	var failedStages []struct{ stage, reason string }
	var stageHistory []StageAttempt
	var running *activeSession
	var finalErr error
	var canceledErr error
	var lastSanitizedCmd string
	var lastStderrTail string
	var lastExitCode *int
	var lastStage string
	var lastDevicePath string

	for idx, stage := range stages {
		if err := ctx.Err(); err != nil {
			canceledErr = err
			break
		}
		_ = os.RemoveAll(sessDir)
		if err := os.MkdirAll(sessDir, 0o750); err != nil {
			finalErr = err
			break
		}

		if m.InjectFailHW && stage != "software" {
			reason := fmt.Sprintf("stage %s failed (injected hardware error)", stage)
			fallbackReasons = append(fallbackReasons, reason)
			dev := resolveEffectiveStageDevice(c, stage)
			cmdStr := formatSanitizedCommand(BuildFFmpegArgs(ffPath, sessDir, req, c, stage))
			stageHistory = append(stageHistory, StageAttempt{
				Stage:      stage,
				DevicePath: dev,
				Status:     "failed",
				Command:    cmdStr,
				Error:      reason,
			})
			lastStage = stage
			lastDevicePath = dev
			lastSanitizedCmd = cmdStr
			if idx+1 < len(stages) {
				failedStages = append(failedStages, struct{ stage, reason string }{stage: stage, reason: reason})
				if m.logger != nil {
					m.logger.Warn("hardware transcode stage failed; trying next stage", "item_id", req.ItemID, "stage", stage, "reason", reason)
				}
			}
			continue
		}

		s, attempt, startErr := m.spawnAndWaitFirstSegment(ctx, ffPath, sessID, sessDir, req, c, requested, stage, strings.Join(fallbackReasons, "; "), stageHistory)
		stageHistory = append(stageHistory, attempt)
		lastStage = stage
		lastDevicePath = attempt.DevicePath
		if attempt.Command != "" {
			lastSanitizedCmd = attempt.Command
		}
		if attempt.StderrTail != "" {
			lastStderrTail = attempt.StderrTail
		}
		lastExitCode = attempt.ExitCode
		if startErr == nil {
			running = s
			break
		}
		if ctx.Err() != nil || errors.Is(startErr, context.Canceled) {
			if ctx.Err() != nil {
				canceledErr = ctx.Err()
			} else {
				canceledErr = startErr
			}
			break
		}
		reason := fmt.Sprintf("%s: %s", stage, startErr.Error())
		fallbackReasons = append(fallbackReasons, reason)
		finalErr = startErr
		if stage != "software" && idx+1 < len(stages) {
			failedStages = append(failedStages, struct{ stage, reason string }{stage: stage, reason: reason})
			if m.logger != nil {
				m.logger.Warn("hardware transcode stage failed; trying next stage", "item_id", req.ItemID, "stage", stage, "reason", clipMsg(telemetry.RedactURLsInText(reason)))
			}
		}
	}

	if canceledErr != nil {
		_ = os.RemoveAll(sessDir)
		return SessionInfo{}, canceledErr
	}

	if running == nil {
		_ = os.RemoveAll(sessDir)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		targetCodec := resolveTargetVideoCodec(req, c, lastStage)
		exitErrMsg := telemetry.RedactURLsInText(fmt.Sprintf("%v", finalErr))
		failedInfo := SessionInfo{
			ID:               sessID,
			PlaySessionID:    req.PlaySessionID,
			UserID:           req.UserID,
			DeviceID:         req.DeviceID,
			ItemID:           req.ItemID,
			MediaSourceID:    req.MediaSourceID,
			Format:           req.Format,
			RequestedBackend: requested,
			ActualBackend:    "failed",
			DevicePath:       lastDevicePath,
			SourceVideoCodec: req.SourceVideoCodec,
			TargetVideoCodec: targetCodec,
			FallbackReason:   strings.Join(fallbackReasons, "; "),
			FFmpegCommand:    lastSanitizedCmd,
			ExitError:        clipMsg(exitErrMsg),
			ExitCode:         lastExitCode,
			StderrTail:       lastStderrTail,
			StageHistory:     stageHistory,
			Bitrate:          req.MaxBitrate,
			VideoBitrate:     req.VideoBitrate,
			AudioBitrate:     req.AudioBitrate,
			TargetWidth:      req.TargetWidth,
			TargetHeight:     req.TargetHeight,
			StartTicks:       req.StartTicks,
			SubtitleMethod:   req.SubtitleMethod,
			ThrottleSecs:     c.TranscodeThrottleSecs,
			Status:           "failed",
			TempDir:          sessDir,
			StartedAt:        now,
			StoppedAt:        now,
		}
		m.persistSessionRow(failedInfo, req.SubtitleStreamIndex, exitErrMsg)
		return SessionInfo{}, fmt.Errorf("transcode failed: %w", finalErr)
	}

	if len(failedStages) > 0 {
		lastFailed := failedStages[len(failedStages)-1]
		m.recordHWFallback(ctx, req, lastFailed.stage, lastFailed.reason, true)
	}

	running.mu.Lock()
	running.accepted = true
	if len(stageHistory) > 0 {
		running.info.StageHistory = append([]StageAttempt(nil), stageHistory...)
	}
	cp := running.info
	subIdx := running.subtitleStreamIndex
	running.mu.Unlock()
	if tail := clipTail(telemetry.RedactURLsInText(running.stderrBuf.String()), 4096); tail != "" {
		cp.StderrTail = tail
	}

	m.mu.Lock()
	m.sessions[sessID] = running
	m.pruneInMemorySessionsLocked()
	m.mu.Unlock()
	m.persistSessionRow(cp, subIdx, cp.ExitError)
	return cp, nil
}

func (m *Manager) recordHWFallback(ctx context.Context, req SessionRequest, failedStage, reason string, willRetrySW bool) {
	cleanReason := clipMsg(telemetry.RedactURLsInText(reason))
	if m.logger != nil {
		m.logger.Warn("hardware transcode stage failed; falling back", "item_id", req.ItemID, "stage", failedStage, "will_retry", willRetrySW, "reason", cleanReason)
	}
	if m.events != nil {
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		m.events.RecordAlert(dbCtx, "warning", "transcode", "TRANSCODE_HW_FALLBACK",
			fmt.Sprintf("硬件转码阶段 %s 失败（%s），已自动降级回退继续播放", failedStage, cleanReason))
		m.events.RecordEvent(dbCtx, "transcode_fallback", map[string]any{
			"item_id":      req.ItemID,
			"failed_stage": failedStage,
			"reason":       cleanReason,
		})
	}
}

func (m *Manager) spawnAndWaitFirstSegment(ctx context.Context, ffPath, sessID, sessDir string, req SessionRequest, c config.Config, requested, stage, fallbackReason string, priorStages []StageAttempt) (*activeSession, StageAttempt, error) {
	stageStart := time.Now()
	args := BuildFFmpegArgs(ffPath, sessDir, req, c, stage)
	sanitizedCmd := formatSanitizedCommand(args)
	targetCodec := resolveTargetVideoCodec(req, c, stage)
	devicePath := resolveEffectiveStageDevice(c, stage)

	attempt := StageAttempt{
		Stage:      stage,
		DevicePath: devicePath,
		Status:     "running",
		Command:    sanitizedCmd,
	}

	cmd := exec.Command(ffPath, args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderrBuf := &tailBuffer{maxBytes: 16 * 1024}
	cmd.Stderr = stderrBuf
	cmd.Stdout = nil

	if err := cmd.Start(); err != nil {
		attempt.Status = "failed"
		attempt.DurationMs = time.Since(stageStart).Milliseconds()
		attempt.Error = clipMsg(telemetry.RedactURLsInText(err.Error()))
		return nil, attempt, err
	}

	audioIdx := -1
	if req.AudioStreamIndex != nil && *req.AudioStreamIndex >= 0 {
		audioIdx = *req.AudioStreamIndex
	}

	initialHistory := make([]StageAttempt, 0, len(priorStages)+1)
	initialHistory = append(initialHistory, priorStages...)
	initialHistory = append(initialHistory, attempt)

	as := &activeSession{
		audioStreamIndex:    audioIdx,
		subtitleFile:        req.SubtitleFile,
		subtitleStreamIndex: req.SubtitleStreamIndex,
		subtitleCodec:       req.SubtitleCodec,
		stderrBuf:           stderrBuf,
		info: SessionInfo{
			ID:               sessID,
			PlaySessionID:    req.PlaySessionID,
			UserID:           req.UserID,
			DeviceID:         req.DeviceID,
			ItemID:           req.ItemID,
			MediaSourceID:    req.MediaSourceID,
			Format:           req.Format,
			RequestedBackend: requested,
			ActualBackend:    stage,
			DevicePath:       devicePath,
			SourceVideoCodec: req.SourceVideoCodec,
			TargetVideoCodec: targetCodec,
			FallbackReason:   fallbackReason,
			FFmpegCommand:    sanitizedCmd,
			StageHistory:     initialHistory,
			Bitrate:          req.MaxBitrate,
			VideoBitrate:     req.VideoBitrate,
			AudioBitrate:     req.AudioBitrate,
			TargetWidth:      req.TargetWidth,
			TargetHeight:     req.TargetHeight,
			StartTicks:       req.StartTicks,
			SubtitleMethod:   req.SubtitleMethod,
			ThrottleSecs:     c.TranscodeThrottleSecs,
			Status:           "running",
			TempDir:          sessDir,
			StartedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		},
		cmd:           cmd,
		pid:           cmd.Process.Pid,
		doneCh:        make(chan struct{}),
		stopMonCh:     make(chan struct{}),
		throttleSecs:  c.TranscodeThrottleSecs,
		lastServedSeg: -1,
		lastAcc:       time.Now().UTC(),
	}

	go func() {
		as.waitErr = cmd.Wait()
		code := extractExitCode(as.waitErr)
		tail := clipTail(telemetry.RedactURLsInText(stderrBuf.String()), 4096)
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)

		as.mu.Lock()
		as.info.ExitCode = code
		if tail != "" {
			as.info.StderrTail = tail
		}
		var shouldPersist bool
		var cp SessionInfo
		var subIdx int
		if !as.stopped && as.info.Status == "running" {
			if as.waitErr != nil {
				as.info.Status = "failed"
				msg := tail
				if msg == "" {
					msg = telemetry.RedactURLsInText(as.waitErr.Error())
				}
				as.info.ExitError = clipMsg(msg)
			} else {
				as.info.Status = "completed"
			}
			as.info.StoppedAt = nowStr
			if n := len(as.info.StageHistory); n > 0 {
				last := &as.info.StageHistory[n-1]
				if last.Stage == stage {
					if as.waitErr != nil {
						last.Status = "failed"
						last.Error = as.info.ExitError
					} else {
						last.Status = "succeeded"
					}
					last.ExitCode = code
					if tail != "" {
						last.StderrTail = tail
					}
				}
			}
			if as.accepted {
				shouldPersist = true
				cp = as.info
				if len(as.info.StageHistory) > 0 {
					cp.StageHistory = append([]StageAttempt(nil), as.info.StageHistory...)
				}
				subIdx = as.subtitleStreamIndex
			}
		}
		as.mu.Unlock()
		close(as.doneCh)
		if shouldPersist {
			m.persistSessionRow(cp, subIdx, cp.ExitError)
		}
	}()

	// Wait until playlist + first media segment appear (or ffmpeg fails early / context cancels).
	playlistPath := filepath.Join(sessDir, "stream.m3u8")
	firstSeg := filepath.Join(sessDir, "seg_00000.ts")
	if req.Format == "fmp4" {
		firstSeg = filepath.Join(sessDir, "seg_00000.m4s")
	}

	deadline := time.NewTimer(m.firstSegmentTimeout())
	defer deadline.Stop()
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		if playlistReady(playlistPath, firstSeg, req.Format == "fmp4", sessDir) {
			attempt.Status = "succeeded"
			attempt.DurationMs = time.Since(stageStart).Milliseconds()
			if as.throttleSecs > 0 {
				go m.runThrottleLoop(as)
			}
			return as, attempt, nil
		}
		select {
		case <-ctx.Done():
			m.abortStageProcess(as)
			attempt.Status = "canceled"
			attempt.DurationMs = time.Since(stageStart).Milliseconds()
			attempt.Error = ctx.Err().Error()
			attempt.StderrTail = clipTail(telemetry.RedactURLsInText(stderrBuf.String()), 4096)
			as.mu.Lock()
			attempt.ExitCode = as.info.ExitCode
			as.mu.Unlock()
			return nil, attempt, ctx.Err()
		case <-as.doneCh:
			// Short inputs might finish transcoding completely before 40ms poll ticks; double check if output IS ready!
			if playlistReady(playlistPath, firstSeg, req.Format == "fmp4", sessDir) && as.waitErr == nil {
				zero := 0
				attempt.Status = "succeeded"
				attempt.DurationMs = time.Since(stageStart).Milliseconds()
				attempt.ExitCode = &zero
				attempt.StderrTail = clipTail(telemetry.RedactURLsInText(stderrBuf.String()), 4096)
				return as, attempt, nil
			}
			tail := clipTail(telemetry.RedactURLsInText(stderrBuf.String()), 4096)
			msg := tail
			if msg == "" && as.waitErr != nil {
				msg = telemetry.RedactURLsInText(as.waitErr.Error())
			}
			attempt.Status = "failed"
			attempt.DurationMs = time.Since(stageStart).Milliseconds()
			attempt.StderrTail = tail
			attempt.Error = clipMsg(msg)
			as.mu.Lock()
			attempt.ExitCode = as.info.ExitCode
			as.mu.Unlock()
			return nil, attempt, errors.New(clipMsg(msg))
		case <-deadline.C:
			m.abortStageProcess(as)
			tail := clipTail(telemetry.RedactURLsInText(stderrBuf.String()), 4096)
			msg := tail
			if msg == "" {
				msg = "ffmpeg first HLS segment timed out"
			}
			attempt.Status = "timed_out"
			attempt.DurationMs = time.Since(stageStart).Milliseconds()
			attempt.StderrTail = tail
			attempt.Error = clipMsg(msg)
			as.mu.Lock()
			attempt.ExitCode = as.info.ExitCode
			as.mu.Unlock()
			return nil, attempt, errors.New(clipMsg(msg))
		case <-ticker.C:
		}
	}
}

func playlistReady(playlistPath, firstSeg string, isFMP4 bool, sessDir string) bool {
	pInfo, err := os.Stat(playlistPath)
	if err != nil || pInfo.Size() == 0 {
		return false
	}
	sInfo, err := os.Stat(firstSeg)
	if err != nil || sInfo.Size() == 0 {
		return false
	}
	if isFMP4 {
		iInfo, iErr := os.Stat(filepath.Join(sessDir, "init.mp4"))
		if iErr != nil || iInfo.Size() == 0 {
			return false
		}
	}
	return true
}

// GetSession returns an active session directory and updates its last access timestamp.
func (m *Manager) GetSession(id string) (SessionInfo, bool) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return SessionInfo{}, false
	}
	s.mu.Lock()
	s.lastAcc = time.Now().UTC()
	cp := s.info
	s.mu.Unlock()
	return cp, true
}

// ResolveSegmentPath safely locates a segment or playlist inside an active transcode session directory and updates throttle consumer position.
func (m *Manager) ResolveSegmentPath(transcodeID, filename string) (string, error) {
	m.mu.Lock()
	s, ok := m.sessions[transcodeID]
	m.mu.Unlock()
	if !ok {
		return "", os.ErrNotExist
	}
	cleanName := filepath.Base(filepath.Clean(filename))
	if cleanName == "." || cleanName == ".." || cleanName != filename || strings.ContainsAny(filename, `/\`) {
		return "", os.ErrPermission
	}

	s.mu.Lock()
	s.lastAcc = time.Now().UTC()
	if segIdx, ok := parseSegmentIndex(cleanName); ok && segIdx > s.lastServedSeg {
		s.lastServedSeg = segIdx
	}
	tempDir := s.info.TempDir
	s.mu.Unlock()

	maxGen := highestGeneratedSegment(tempDir)
	s.mu.Lock()
	m.evaluateThrottleWithMaxGenLocked(s, maxGen)
	s.mu.Unlock()

	return filepath.Join(tempDir, cleanName), nil
}

const hlsSegmentDurationSec = 4

func parseSegmentIndex(name string) (int, bool) {
	if !strings.HasPrefix(name, "seg_") {
		return 0, false
	}
	dot := strings.IndexByte(name, '.')
	if dot <= 4 {
		return 0, false
	}
	idx, err := strconv.Atoi(name[4:dot])
	if err != nil || idx < 0 {
		return 0, false
	}
	return idx, true
}

func highestGeneratedSegment(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return -1
	}
	maxIdx := -1
	for _, e := range entries {
		if idx, ok := parseSegmentIndex(e.Name()); ok && idx > maxIdx {
			maxIdx = idx
		}
	}
	return maxIdx
}

func (m *Manager) runThrottleLoop(s *activeSession) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.doneCh:
			return
		case <-s.stopMonCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			if s.stopped || s.pid <= 0 || s.throttleSecs <= 0 {
				s.mu.Unlock()
				continue
			}
			tempDir := s.info.TempDir
			s.mu.Unlock()

			maxGen := highestGeneratedSegment(tempDir)

			s.mu.Lock()
			m.evaluateThrottleWithMaxGenLocked(s, maxGen)
			s.mu.Unlock()
		}
	}
}

func (m *Manager) evaluateThrottleWithMaxGenLocked(s *activeSession, maxGen int) {
	if s.stopped || s.pid <= 0 || s.throttleSecs <= 0 {
		return
	}
	select {
	case <-s.doneCh:
		return
	default:
	}
	if maxGen < 0 {
		return
	}
	generatedSec := (maxGen + 1) * hlsSegmentDurationSec
	servedSec := 0
	if s.lastServedSeg >= 0 {
		servedSec = (s.lastServedSeg + 1) * hlsSegmentDurationSec
	}
	aheadSec := generatedSec - servedSec
	if aheadSec < 0 {
		aheadSec = 0
	}
	s.info.BufferedAheadSec = aheadSec

	resumeLimit := s.throttleSecs / 2
	if resumeLimit < hlsSegmentDurationSec {
		resumeLimit = hlsSegmentDurationSec
	}

	if aheadSec >= s.throttleSecs && !s.throttled {
		if err := syscall.Kill(-s.pid, syscall.SIGSTOP); err == nil {
			s.throttled = true
			s.info.Throttled = true
			s.info.ThrottleCount++
		}
	} else if aheadSec <= resumeLimit && s.throttled {
		if err := syscall.Kill(-s.pid, syscall.SIGCONT); err == nil {
			s.throttled = false
			s.info.Throttled = false
		}
	}
}

// StopSession terminates a transcode process and reclaims its temporary HLS directory.
func (m *Manager) StopSession(transcodeID string) bool {
	m.mu.Lock()
	s, ok := m.sessions[transcodeID]
	if ok {
		delete(m.sessions, transcodeID)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	m.terminateSession(s)
	return true
}

// StopByPlaySessionOrDevice handles DELETE /Videos/ActiveEncodings, stopping matching processes and cleaning temp files.
func (m *Manager) StopByPlaySessionOrDevice(playSessionID, deviceID string) int {
	return m.StopByPlaySessionOrDeviceForUser("", true, playSessionID, deviceID)
}

// StopByPlaySessionOrDeviceForUser enforces session ownership for non-admin users when stopping active transcodes.
func (m *Manager) StopByPlaySessionOrDeviceForUser(userID string, isAdmin bool, playSessionID, deviceID string) int {
	if !isAdmin && playSessionID == "" && deviceID == "" {
		return 0
	}
	m.mu.Lock()
	var targets []*activeSession
	for id, s := range m.sessions {
		if !isAdmin && (userID == "" || s.info.UserID != userID) {
			continue
		}
		if (playSessionID != "" && s.info.PlaySessionID == playSessionID) ||
			(deviceID != "" && s.info.DeviceID == deviceID) ||
			(playSessionID == "" && deviceID == "") {
			targets = append(targets, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()

	for _, s := range targets {
		m.terminateSession(s)
	}
	return len(targets)
}

// StopByItemID terminates all active transcode sessions for a given media item before deletion.
func (m *Manager) StopByItemID(itemID string) int {
	if itemID == "" {
		return 0
	}
	m.mu.Lock()
	var targets []*activeSession
	for id, s := range m.sessions {
		if s.info.ItemID == itemID {
			targets = append(targets, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	for _, s := range targets {
		m.terminateSession(s)
	}
	return len(targets)
}

// ShutdownAll kills all active transcode subprocesses and removes their temp directories during graceful server shutdown.
func (m *Manager) ShutdownAll() {
	m.mu.Lock()
	all := make([]*activeSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range all {
		m.terminateSession(s)
	}
}

// PruneIdle stops finished/idle transcode sessions older than maxIdle and deletes orphaned temp dirs.
func (m *Manager) PruneIdle(maxIdle time.Duration) int {
	if maxIdle <= 0 {
		maxIdle = 10 * time.Minute
	}
	cutoff := time.Now().UTC().Add(-maxIdle)
	m.mu.Lock()
	var expired []*activeSession
	for id, s := range m.sessions {
		s.mu.Lock()
		isDone := false
		select {
		case <-s.doneCh:
			isDone = true
		default:
		}
		if s.lastAcc.Before(cutoff) || (isDone && s.lastAcc.Before(time.Now().UTC().Add(-2*time.Minute))) {
			expired = append(expired, s)
			delete(m.sessions, id)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()

	for _, s := range expired {
		m.terminateSession(s)
	}
	return len(expired)
}

func (m *Manager) abortStageProcess(s *activeSession) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	wasThrottled := s.throttled
	s.throttled = false
	pid := s.pid
	stopMonCh := s.stopMonCh
	s.mu.Unlock()

	if stopMonCh != nil {
		close(stopMonCh)
	}
	if pid > 0 {
		if wasThrottled {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-s.doneCh:
		case <-time.After(1500 * time.Millisecond):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			select {
			case <-s.doneCh:
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}
}

func (m *Manager) terminateSession(s *activeSession) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.info.Status = "stopped"
	s.info.Throttled = false
	wasThrottled := s.throttled
	s.throttled = false
	pid := s.pid
	tempDir := s.info.TempDir
	stopMonCh := s.stopMonCh
	accepted := s.accepted
	s.mu.Unlock()

	if stopMonCh != nil {
		close(stopMonCh)
	}
	if pid > 0 {
		if wasThrottled {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-s.doneCh:
		case <-time.After(1500 * time.Millisecond):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			select {
			case <-s.doneCh:
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}
	if tempDir != "" {
		_ = os.RemoveAll(tempDir)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var tail string
	var exitCode *int
	var historyJSON string
	s.mu.Lock()
	s.info.StoppedAt = now
	if s.stderrBuf != nil {
		tail = clipTail(telemetry.RedactURLsInText(s.stderrBuf.String()), 4096)
		if tail != "" {
			s.info.StderrTail = tail
		}
	}
	exitCode = s.info.ExitCode
	if b, err := json.Marshal(s.info.StageHistory); err == nil {
		historyJSON = string(b)
	} else {
		historyJSON = "[]"
	}
	s.mu.Unlock()

	if m.db != nil && accepted {
		var codeVal any
		if exitCode != nil {
			codeVal = *exitCode
		}
		_, _ = m.db.Exec(
			`UPDATE transcode_sessions SET status = 'stopped', exit_code = ?, stderr_tail = ?, stage_history_json = ?, stopped_at = ? WHERE id = ?`,
			codeVal, tail, historyJSON, now, s.info.ID,
		)
		m.pruneDBSessions()
	}
	if m.events != nil && accepted {
		m.events.RecordEvent(context.Background(), "transcode_session_closed", map[string]any{
			"session_id":      s.info.ID,
			"item_id":         s.info.ItemID,
			"actual_backend":  s.info.ActualBackend,
			"fallback_reason": s.info.FallbackReason,
		})
	}
}

func (m *Manager) pruneInMemorySessionsLocked() {
	var nonRunning []*activeSession
	for _, s := range m.sessions {
		if s.getStatus() != "running" {
			nonRunning = append(nonRunning, s)
		}
	}
	if len(nonRunning) <= MaxRetainedSessions {
		return
	}
	sort.Slice(nonRunning, func(i, j int) bool {
		return nonRunning[i].info.StartedAt > nonRunning[j].info.StartedAt
	})
	for _, s := range nonRunning[MaxRetainedSessions:] {
		delete(m.sessions, s.info.ID)
	}
}

func (m *Manager) pruneDBSessions() {
	if m.db == nil {
		return
	}
	_, _ = m.db.Exec(`
		DELETE FROM transcode_sessions
		WHERE status != 'running'
		  AND id NOT IN (SELECT id FROM transcode_sessions ORDER BY started_at DESC LIMIT ?)
	`, MaxRetainedSessions)
}

func (m *Manager) persistSessionRow(info SessionInfo, subIdx int, exitErr string) {
	if m.db == nil {
		return
	}
	dbStatus := info.Status
	if dbStatus == "completed" {
		dbStatus = "stopped"
	}
	historyJSON := "[]"
	if len(info.StageHistory) > 0 {
		if b, err := json.Marshal(info.StageHistory); err == nil {
			historyJSON = string(b)
		}
	}
	var codeVal any
	if info.ExitCode != nil {
		codeVal = *info.ExitCode
	}
	var stoppedVal any
	if info.StoppedAt != "" {
		stoppedVal = info.StoppedAt
	}
	_, _ = m.db.Exec(`
		INSERT INTO transcode_sessions(
			id, play_session_id, user_id, item_id, media_source_id, format,
			requested_backend, actual_backend, device_path,
			source_video_codec, target_video_codec, fallback_reason,
			bitrate, video_bitrate, audio_bitrate, target_width, target_height,
			start_ticks, subtitle_index, subtitle_method,
			ffmpeg_command, status, exit_code, exit_error, stderr_tail, stage_history_json,
			temp_dir, started_at, stopped_at
		)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			actual_backend = excluded.actual_backend,
			device_path = excluded.device_path,
			target_video_codec = excluded.target_video_codec,
			fallback_reason = excluded.fallback_reason,
			ffmpeg_command = excluded.ffmpeg_command,
			status = excluded.status,
			exit_code = excluded.exit_code,
			exit_error = excluded.exit_error,
			stderr_tail = excluded.stderr_tail,
			stage_history_json = excluded.stage_history_json,
			stopped_at = COALESCE(excluded.stopped_at, transcode_sessions.stopped_at)
	`,
		info.ID, info.PlaySessionID, info.UserID, info.ItemID, info.MediaSourceID, info.Format,
		info.RequestedBackend, info.ActualBackend, info.DevicePath,
		info.SourceVideoCodec, info.TargetVideoCodec, telemetry.RedactURLsInText(info.FallbackReason),
		info.Bitrate, info.VideoBitrate, info.AudioBitrate, info.TargetWidth, info.TargetHeight,
		info.StartTicks, subIdx, info.SubtitleMethod,
		info.FFmpegCommand, dbStatus, codeVal, telemetry.RedactURLsInText(exitErr), info.StderrTail, historyJSON,
		info.TempDir, info.StartedAt, stoppedVal,
	)
	m.pruneDBSessions()
}

func normalizeFormat(reqFmt, defFmt string) string {
	f := strings.ToLower(strings.TrimSpace(reqFmt))
	if f == "fmp4" || f == "m4s" || f == "mp4" {
		return "fmp4"
	}
	if f == "ts" || f == "mpegts" {
		return "ts"
	}
	if strings.EqualFold(defFmt, "fmp4") {
		return "fmp4"
	}
	return "ts"
}

var rockchipVPUDeviceNodes = []string{
	"/dev/mpp_service",
	"/dev/mpp-service",
	"/dev/vpu_service",
	"/dev/vpu-service",
	"/dev/hevc_service",
	"/dev/hevc-service",
	"/dev/rkvdec",
}

func hasRockchipDevice() bool {
	for _, p := range rockchipVPUDeviceNodes {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func omxDecoderForCodec(sourceCodec string) string {
	switch strings.ToLower(strings.TrimSpace(sourceCodec)) {
	case "h264", "avc", "avc1":
		return "h264_omx_dec"
	case "hevc", "h265", "hev1", "hvc1":
		return "hevc_omx_dec"
	case "mpeg2video", "mpeg2":
		return "mpeg2_omx_dec"
	case "mpeg4":
		return "mpeg4_omx_dec"
	case "mpeg1video", "mpeg1":
		return "mpeg1_omx_dec"
	default:
		return ""
	}
}

func nativeSoftwareDecoderForCodec(sourceCodec string) string {
	switch strings.ToLower(strings.TrimSpace(sourceCodec)) {
	case "h264", "avc", "avc1":
		return "h264"
	case "hevc", "h265", "hev1", "hvc1":
		return "hevc"
	case "mpeg2video", "mpeg2":
		return "mpeg2video"
	case "mpeg4":
		return "mpeg4"
	default:
		return ""
	}
}

func canUseOMXDecodeStage(sourceCodec, dynRange string) bool {
	if normalizeDynamicRange(dynRange) != "" {
		return false
	}
	return omxDecoderForCodec(sourceCodec) != ""
}

func canUseVAAPIDecodeStage(sourceCodec, dynRange string) bool {
	if normalizeDynamicRange(dynRange) != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(sourceCodec)) {
	case "", "h264", "avc", "avc1", "mpeg2video", "mpeg2", "vc1", "wmv3", "mpeg4", "hevc", "h265", "vp8", "vp9", "av1":
		return true
	default:
		return false
	}
}

func vaapiStages(hasSubtitleBurnIn, allowVAAPIDecode bool) []string {
	if hasSubtitleBurnIn {
		return []string{"vaapi_upload", "software"}
	}
	if allowVAAPIDecode {
		return []string{"vaapi", "vaapi_upload", "vaapi_decode", "software"}
	}
	return []string{"vaapi", "vaapi_upload", "software"}
}

func buildBackendLadder(requested, devicePath string, hasSubtitleBurnIn, allowExperimental bool) []string {
	return buildBackendLadderForRequest(requested, devicePath, hasSubtitleBurnIn, allowExperimental, !hasSubtitleBurnIn)
}

func buildBackendLadderForRequest(requested, devicePath string, hasSubtitleBurnIn, allowExperimental, allowVAAPIDecode bool) []string {
	switch requested {
	case "software", "sw", "libx264":
		return []string{"software"}
	case "vaapi":
		return vaapiStages(hasSubtitleBurnIn, allowVAAPIDecode)
	case "qsv":
		if !allowExperimental {
			return []string{"software"}
		}
		return []string{"qsv", "software"}
	case "nvenc":
		if !allowExperimental {
			return []string{"software"}
		}
		return []string{"nvenc", "software"}
	case "rkmpp":
		if !allowExperimental {
			return []string{"software"}
		}
		if hasSubtitleBurnIn {
			return []string{"rkmpp_upload", "software"}
		}
		return []string{"rkmpp", "rkmpp_upload", "software"}
	case "v4l2":
		if !allowExperimental {
			return []string{"software"}
		}
		return []string{"v4l2", "software"}
	case "omx":
		if !allowExperimental || !allowVAAPIDecode {
			return []string{"software"}
		}
		return []string{"omx_decode", "software"}
	default: // "auto"
		if allowExperimental {
			if _, err := os.Stat("/dev/nvidia0"); err == nil {
				return []string{"nvenc", "software"}
			}
			if runtime.GOARCH == "arm64" && hasRockchipDevice() {
				if hasSubtitleBurnIn {
					return []string{"rkmpp_upload", "software"}
				}
				return []string{"rkmpp", "rkmpp_upload", "software"}
			}
		}
		if devicePath != "" {
			if _, err := os.Stat(devicePath); err == nil {
				return vaapiStages(hasSubtitleBurnIn, allowVAAPIDecode)
			}
		} else if _, err := os.Stat("/dev/dri/renderD128"); err == nil {
			return vaapiStages(hasSubtitleBurnIn, allowVAAPIDecode)
		}
		return []string{"software"}
	}
}

// BuildFFmpegArgs constructs the full ffmpeg CLI invocation for the given backend stage, container format, seek offset, and subtitle burn-in.
func BuildFFmpegArgs(ffPath, outDir string, req SessionRequest, c config.Config, stage string) []string {
	return buildFFmpegArgsWithSysfs(ffPath, outDir, req, c, stage, "/sys/class/drm")
}

func isAMDVAAPIDevice(device string) bool {
	return isAMDVAAPIDeviceFrom("/sys/class/drm", device)
}

func isAMDVAAPIDeviceFrom(sysfsDRMRoot, device string) bool {
	if sysfsDRMRoot == "" {
		return false
	}
	base := filepath.Base(strings.TrimSpace(device))
	if !strings.HasPrefix(base, "renderD") {
		return false
	}
	b, err := os.ReadFile(filepath.Join(sysfsDRMRoot, base, "device", "vendor"))
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(b)), "0x1002")
}

func buildFFmpegArgsWithSysfs(ffPath, outDir string, req SessionRequest, c config.Config, stage, sysfsDRMRoot string) []string {
	args := []string{ffPath, "-y", "-hide_banner", "-loglevel", "warning"}

	device := strings.TrimSpace(c.TranscodeDevice)
	if device == "" || config.ValidateTranscodeDevice(device) != nil {
		device = "/dev/dri/renderD128"
	}
	dynRange := normalizeDynamicRange(req.DynamicRange)
	amdVAAPIHDR10 := stage == "vaapi" && dynRange == "HDR10" && isAMDVAAPIDeviceFrom(sysfsDRMRoot, device)

	switch stage {
	case "vaapi", "vaapi_decode":
		args = append(args, "-init_hw_device", "vaapi=va:"+device, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-hwaccel_device", "va")
		if amdVAAPIHDR10 {
			args = append(args, "-filter_hw_device", "va")
		}
	case "vaapi_upload":
		args = append(args, "-init_hw_device", "vaapi=va:"+device, "-filter_hw_device", "va")
	case "qsv":
		rawDev := strings.TrimSpace(c.TranscodeDevice)
		if strings.HasPrefix(rawDev, "/dev/dri/renderD") && config.ValidateTranscodeDevice(rawDev) == nil {
			args = append(args, "-init_hw_device", "vaapi=va:"+rawDev, "-init_hw_device", "qsv=hw@va", "-hwaccel", "qsv")
		} else {
			args = append(args, "-init_hw_device", "qsv=hw", "-hwaccel", "qsv")
		}
	case "nvenc":
		args = append(args, "-hwaccel", "cuda")
		if idx := nvidiaDeviceIndex(c.TranscodeDevice); idx != "" {
			args = append(args, "-hwaccel_device", idx)
		}
	case "rkmpp":
		if dynRange == "" {
			args = append(args, "-init_hw_device", "rkmpp=rk", "-hwaccel", "rkmpp", "-hwaccel_output_format", "drm_prime", "-afbc", "rga")
		} else {
			args = append(args, "-init_hw_device", "rkmpp=rk")
		}
	case "rkmpp_upload":
		args = append(args, "-init_hw_device", "rkmpp=rk")
	}

	if req.StartTicks > 0 {
		sec := float64(req.StartTicks) / 10_000_000.0
		args = append(args, "-ss", fmt.Sprintf("%.3f", sec))
	}

	if stage == "omx_decode" {
		if dec := omxDecoderForCodec(req.SourceVideoCodec); dec != "" {
			args = append(args, "-c:v", dec)
		}
	} else if stage == "software" {
		if dec := nativeSoftwareDecoderForCodec(req.SourceVideoCodec); dec != "" {
			args = append(args, "-c:v", dec)
		}
	}

	args = append(args, "-i", req.InputPath)

	// Subtitle burn-in configuration.
	burnInText := req.SubtitleMethod == "Encode" && req.SubtitleFile != ""
	burnInBitmap := req.SubtitleMethod == "Encode" && req.SubtitleFile == "" && req.SubtitleStreamIndex >= 0 && isBitmapSubtitleCodec(req.SubtitleCodec)
	burnInEmbeddedText := req.SubtitleMethod == "Encode" && req.SubtitleFile == "" && req.SubtitleStreamIndex >= 0 && !burnInBitmap

	var vfParts []string
	if burnInText {
		vfParts = append(vfParts, "subtitles="+escapeFFmpegFilterPath(req.SubtitleFile))
	} else if burnInEmbeddedText {
		si := req.SubtitleStreamIndex
		if req.SubtitleRelativeIndex >= 0 {
			si = req.SubtitleRelativeIndex
		}
		vfParts = append(vfParts, fmt.Sprintf("subtitles=%s:si=%d", escapeFFmpegFilterPath(req.InputPath), si))
	}

	needsScale := req.TargetWidth > 0 && req.TargetHeight > 0 &&
		(req.SourceWidth <= 0 || req.SourceHeight <= 0 || req.TargetWidth != req.SourceWidth || req.TargetHeight != req.SourceHeight)
	scaleExpr := ""
	if needsScale {
		scaleExpr = fmt.Sprintf("scale=%d:%d:flags=bilinear", req.TargetWidth, req.TargetHeight)
	} else if req.CapWidth > 0 && req.CapHeight > 0 && (req.SourceWidth <= 0 || req.SourceHeight <= 0) {
		scaleExpr = fmt.Sprintf("scale='min(iw,%d)':'min(ih,%d)':force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bilinear", req.CapWidth, req.CapHeight)
	}
	audioMap := "0:a:0?"
	if req.AudioStreamIndex != nil && *req.AudioStreamIndex >= 0 {
		audioMap = fmt.Sprintf("0:%d?", *req.AudioStreamIndex)
	}

	if burnInBitmap {
		prefix := ""
		if dynRange != "" {
			prefix = cpuToneMapFilter() + ","
		}
		if scaleExpr != "" {
			prefix += scaleExpr + ","
		}
		filterGraph := fmt.Sprintf("[0:v:0][0:%d]overlay,%sformat=yuv420p[v]", req.SubtitleStreamIndex, prefix)
		if stage == "vaapi_upload" {
			filterGraph = fmt.Sprintf("[0:v:0][0:%d]overlay,%sformat=nv12,hwupload[v]", req.SubtitleStreamIndex, prefix)
		} else if stage == "rkmpp" || stage == "rkmpp_upload" {
			filterGraph = fmt.Sprintf("[0:v:0][0:%d]overlay,%sformat=nv12[v]", req.SubtitleStreamIndex, prefix)
		}
		args = append(args, "-filter_complex", filterGraph, "-map", "[v]", "-map", audioMap)
	} else {
		switch stage {
		case "vaapi":
			if amdVAAPIHDR10 {
				if needsScale {
					vfParts = append(vfParts, fmt.Sprintf("scale_vaapi=w=%d:h=%d:format=p010,hwdownload,format=p010", req.TargetWidth, req.TargetHeight), cpuToneMapFilter(), "format=nv12,hwupload")
				} else {
					vfParts = append(vfParts, "hwdownload,format=p010", cpuToneMapFilter(), "format=nv12,hwupload")
				}
			} else if dynRange == "HDR10" {
				vfParts = append(vfParts, "tonemap_vaapi=format=nv12:matrix=bt709:primaries=bt709:transfer=bt709")
				if needsScale {
					vfParts = append(vfParts, fmt.Sprintf("scale_vaapi=w=%d:h=%d:format=nv12", req.TargetWidth, req.TargetHeight))
				}
			} else if needsScale {
				vfParts = append(vfParts, fmt.Sprintf("scale_vaapi=w=%d:h=%d:format=nv12", req.TargetWidth, req.TargetHeight))
			} else {
				vfParts = append(vfParts, "scale_vaapi=format=nv12")
			}
		case "vaapi_upload":
			if dynRange != "" {
				vfParts = append(vfParts, cpuToneMapFilter())
			}
			if scaleExpr != "" {
				vfParts = append(vfParts, scaleExpr)
			}
			vfParts = append(vfParts, "format=nv12,hwupload")
		case "vaapi_decode":
			if needsScale {
				vfParts = append(vfParts, fmt.Sprintf("scale_vaapi=w=%d:h=%d:format=nv12,hwdownload,format=nv12", req.TargetWidth, req.TargetHeight))
			} else if scaleExpr != "" {
				vfParts = append(vfParts, "scale_vaapi=format=nv12,hwdownload,format=nv12", scaleExpr, "format=yuv420p")
			} else {
				vfParts = append(vfParts, "scale_vaapi=format=nv12,hwdownload,format=nv12")
			}
		case "rkmpp":
			if dynRange != "" || len(vfParts) > 0 {
				if dynRange != "" {
					vfParts = append(vfParts, cpuToneMapFilter())
				}
				if scaleExpr != "" {
					vfParts = append(vfParts, scaleExpr)
				}
				vfParts = append(vfParts, "format=nv12")
			} else if needsScale {
				vfParts = append(vfParts, fmt.Sprintf("scale_rkrga=w=%d:h=%d:format=nv12:afbc=1", req.TargetWidth, req.TargetHeight))
			} else {
				vfParts = append(vfParts, "scale_rkrga=format=nv12:afbc=1")
			}
		case "rkmpp_upload":
			if dynRange != "" {
				vfParts = append(vfParts, cpuToneMapFilter())
			}
			if scaleExpr != "" {
				vfParts = append(vfParts, scaleExpr)
			}
			vfParts = append(vfParts, "format=nv12")
		default:
			if dynRange != "" {
				vfParts = append(vfParts, cpuToneMapFilter())
			}
			if scaleExpr != "" {
				vfParts = append(vfParts, scaleExpr)
			}
			vfParts = append(vfParts, "format=yuv420p")
		}
		if len(vfParts) > 0 {
			args = append(args, "-vf", strings.Join(vfParts, ","))
		}
		args = append(args, "-map", "0:v:0", "-map", audioMap)
	}

	preset := strings.ToLower(strings.TrimSpace(c.TranscodePreset))
	if preset == "" || config.ValidateTranscodePreset(preset) != nil {
		preset = "veryfast"
	}
	wantAV1 := strings.EqualFold(strings.TrimSpace(req.VideoCodec), "av1") && c.EnableExperimentalHWBackends
	if wantAV1 {
		switch stage {
		case "vaapi", "vaapi_upload":
			args = append(args, "-c:v", "av1_vaapi")
		case "qsv":
			args = append(args, "-c:v", "av1_qsv", "-preset", preset)
		case "nvenc":
			args = append(args, "-c:v", "av1_nvenc", "-preset", preset)
		default:
			args = append(args, "-c:v", "libsvtav1")
		}
	} else {
		switch stage {
		case "vaapi", "vaapi_upload":
			args = append(args, "-c:v", "h264_vaapi")
		case "qsv":
			args = append(args, "-c:v", "h264_qsv", "-preset", preset)
		case "nvenc":
			args = append(args, "-c:v", "h264_nvenc", "-preset", preset)
		case "rkmpp", "rkmpp_upload":
			if strings.EqualFold(strings.TrimSpace(req.VideoCodec), "hevc") {
				args = append(args, "-c:v", "hevc_rkmpp")
			} else {
				args = append(args, "-c:v", "h264_rkmpp")
			}
		case "v4l2":
			args = append(args, "-c:v", "h264_v4l2m2m")
		default:
			args = append(args, "-c:v", "libx264", "-preset", preset)
		}
	}

	vBitrate := req.VideoBitrate
	if vBitrate <= 0 && req.MaxBitrate > 0 {
		vBitrate = int64(float64(req.MaxBitrate) * 0.85)
		if vBitrate < 128000 {
			vBitrate = 128000
		}
	}
	if vBitrate > 0 {
		maxRate := vBitrate
		bufSize := vBitrate * 2
		args = append(args, "-b:v", strconv.FormatInt(vBitrate, 10), "-maxrate", strconv.FormatInt(maxRate, 10), "-bufsize", strconv.FormatInt(bufSize, 10))
	}

	aBitrateK := int64(128)
	if req.AudioBitrate > 0 {
		aBitrateK = req.AudioBitrate / 1000
		if aBitrateK < 48 {
			aBitrateK = 48
		}
	}

	args = append(args,
		"-c:a", "aac", "-ac", "2", "-b:a", fmt.Sprintf("%dk", aBitrateK),
		"-f", "hls",
		"-hls_time", "4",
		"-hls_list_size", "0",
		"-hls_playlist_type", "event",
	)

	if req.Format == "fmp4" {
		args = append(args,
			"-hls_segment_type", "fmp4",
			"-hls_fmp4_init_filename", "init.mp4",
			"-hls_segment_filename", filepath.Join(outDir, "seg_%05d.m4s"),
		)
	} else {
		args = append(args,
			"-hls_segment_type", "mpegts",
			"-hls_segment_filename", filepath.Join(outDir, "seg_%05d.ts"),
		)
	}

	args = append(args, filepath.Join(outDir, "stream.m3u8"))
	return args
}

// FormatCodecDisplay normalizes raw video codec names for diagnostic presentation.
func FormatCodecDisplay(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "h264", "avc", "avc1":
		return "H.264"
	case "hevc", "h265", "hev1", "hvc1":
		return "HEVC"
	case "mpeg2video", "mpeg2":
		return "MPEG-2"
	case "mpeg4":
		return "MPEG-4"
	case "vc1", "wmv3":
		return "VC-1"
	case "vp8":
		return "VP8"
	case "vp9":
		return "VP9"
	case "av1", "av01":
		return "AV1"
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

// FormatTraceDeviceAndCodec builds concise human-readable device and codec strings for delivery_traces.
func FormatTraceDeviceAndCodec(info SessionInfo) (device, codec string) {
	dev := strings.TrimSpace(info.DevicePath)
	switch strings.ToLower(strings.TrimSpace(info.ActualBackend)) {
	case "vaapi":
		if dev != "" {
			device = fmt.Sprintf("VAAPI (%s)", dev)
		} else {
			device = "VAAPI"
		}
	case "vaapi_decode":
		if dev != "" {
			device = fmt.Sprintf("VAAPI 仅硬解 (%s)", dev)
		} else {
			device = "VAAPI 仅硬解"
		}
	case "vaapi_upload":
		if dev != "" {
			device = fmt.Sprintf("VAAPI 仅硬编 (%s)", dev)
		} else {
			device = "VAAPI 仅硬编"
		}
	case "qsv":
		if dev != "" {
			device = fmt.Sprintf("QSV (%s)", dev)
		} else {
			device = "QSV"
		}
	case "nvenc":
		if dev != "" {
			device = fmt.Sprintf("NVENC (%s)", dev)
		} else {
			device = "NVENC"
		}
	case "rkmpp", "rkmpp_upload":
		if dev != "" {
			device = fmt.Sprintf("RKMPP (%s)", dev)
		} else {
			device = "RKMPP"
		}
	case "v4l2":
		if dev != "" {
			device = fmt.Sprintf("V4L2 (%s)", dev)
		} else {
			device = "V4L2"
		}
	case "omx_decode":
		if dev != "" {
			device = fmt.Sprintf("OpenMAX IL 仅硬解 (%s)", dev)
		} else {
			device = "OpenMAX IL 仅硬解"
		}
	default:
		device = "软件转码"
	}

	src := FormatCodecDisplay(info.SourceVideoCodec)
	dst := FormatCodecDisplay(info.TargetVideoCodec)
	if dst == "" {
		dst = "H.264"
	}
	if src != "" {
		codec = src + " → " + dst
	} else {
		codec = "→ " + dst
	}
	return device, codec
}

func resolveTargetVideoCodec(req SessionRequest, c config.Config, stage string) string {
	if strings.EqualFold(strings.TrimSpace(req.VideoCodec), "av1") && c.EnableExperimentalHWBackends {
		return "av1"
	}
	if (stage == "rkmpp" || stage == "rkmpp_upload") && strings.EqualFold(strings.TrimSpace(req.VideoCodec), "hevc") {
		return "hevc"
	}
	return "h264"
}

func resolveEffectiveStageDevice(c config.Config, stage string) string {
	raw := strings.TrimSpace(c.TranscodeDevice)
	switch stage {
	case "vaapi", "vaapi_decode", "vaapi_upload":
		if raw != "" && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return "/dev/dri/renderD128"
	case "qsv":
		if strings.HasPrefix(raw, "/dev/dri/renderD") && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return ""
	case "nvenc":
		if strings.HasPrefix(raw, "/dev/nvidia") && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return "/dev/nvidia0"
	case "rkmpp", "rkmpp_upload":
		if raw != "" && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return "/dev/mpp_service"
	case "v4l2":
		if strings.HasPrefix(raw, "/dev/video") && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return ""
	case "omx_decode":
		if raw != "" && config.ValidateTranscodeDevice(raw) == nil {
			return raw
		}
		return "/dev/hi_vdec"
	default:
		return ""
	}
}

func nvidiaDeviceIndex(dev string) string {
	d := strings.TrimSpace(dev)
	if !strings.HasPrefix(d, "/dev/nvidia") {
		return ""
	}
	suffix := strings.TrimPrefix(d, "/dev/nvidia")
	if suffix == "" {
		return ""
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return ""
		}
	}
	return suffix
}

func isDolbyVisionRange(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return u == "DOVI_P5" || u == "DOVI_P8" || u == "DV" || u == "DOLBY_VISION"
}

func normalizeDynamicRange(s string) string {
	u := strings.ToUpper(strings.TrimSpace(s))
	switch u {
	case "HDR10", "HDR":
		return "HDR10"
	case "DOVI_P5", "DV_P5":
		return "DOVI_P5"
	case "DOVI_P8", "DV_P8", "DV", "DOLBY_VISION":
		return "DOVI_P8"
	default:
		return ""
	}
}

func cpuToneMapFilter() string {
	return "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv"
}

func isBitmapSubtitleCodec(codec string) bool {
	c := strings.ToLower(strings.TrimSpace(codec))
	return c == "pgssub" || c == "hdmv_pgs_subtitle" || c == "dvd_subtitle" || c == "dvdsub" || c == "dvbsub" || c == "dvb_subtitle"
}

// ExtractEmbeddedSubtitleVTT extracts a text-based embedded subtitle stream into WebVTT without transcoding video.
func ExtractEmbeddedSubtitleVTT(ctx context.Context, ffBin, inputPath string, streamIndex int) ([]byte, error) {
	if streamIndex < 0 || strings.TrimSpace(inputPath) == "" {
		return nil, errors.New("invalid embedded subtitle stream parameters")
	}
	if strings.TrimSpace(ffBin) == "" {
		ffBin = "ffmpeg"
	}
	binPath, err := exec.LookPath(ffBin)
	if err != nil {
		return nil, ErrFFmpegUnavailable
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	args := []string{"-v", "error"}
	lowerPath := strings.ToLower(strings.TrimSpace(inputPath))
	if strings.HasPrefix(lowerPath, "http://") || strings.HasPrefix(lowerPath, "https://") {
		args = append(args, "-rw_timeout", "6000000")
	}
	args = append(args,
		"-i", inputPath,
		"-map", fmt.Sprintf("0:%d", streamIndex),
		"-c:s", "webvtt",
		"-f", "webvtt",
		"pipe:1",
	)
	cmd := exec.CommandContext(cctx, binPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{buf: &stderr, maxBytes: 8 * 1024}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	const maxSubtitleBytes = 10 << 20
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxSubtitleBytes+1))
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if len(data) > maxSubtitleBytes {
		return nil, errors.New("subtitle stream exceeds 10 MiB limit")
	}
	if waitErr != nil {
		return nil, fmt.Errorf("extract subtitle vtt failed: %v (%s)", waitErr, clipMsg(stderr.String()))
	}
	return data, nil
}

var ffmpegFilterEscaper = strings.NewReplacer(
	"\r", "",
	"\n", "",
	"\x00", "",
	`\`, `\\`,
	`:`, `\:`,
	`'`, `\'`,
	`,`, `\,`,
	`[`, `\[`,
	`]`, `\]`,
	`;`, `\;`,
)

func escapeFFmpegFilterPath(p string) string {
	// Escape filtergraph metacharacters without single-quote wrapping (FFmpeg av_get_token treats \' literally inside '...').
	return ffmpegFilterEscaper.Replace(p)
}

func clipMsg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 280 {
		return s[:280] + "..."
	}
	return s
}

func clipTail(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return strings.TrimSpace("..." + s[len(s)-maxBytes:])
}

func extractExitCode(err error) *int {
	if err == nil {
		zero := 0
		return &zero
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code := ee.ExitCode()
		return &code
	}
	return nil
}

func formatSanitizedCommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		redacted := telemetry.RedactURLsInText(a)
		if redacted == "" || strings.ContainsAny(redacted, " \t\n'\"\\$`!;|&()[]{}*?") {
			parts = append(parts, "'"+strings.ReplaceAll(redacted, "'", "'\"'\"'")+"'")
		} else {
			parts = append(parts, redacted)
		}
	}
	return strings.Join(parts, " ")
}

type tailBuffer struct {
	mu       sync.Mutex
	data     []byte
	maxBytes int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit := b.maxBytes
	if limit <= 0 {
		limit = 16 * 1024
	}
	b.data = append(b.data, p...)
	if len(b.data) > limit {
		b.data = append([]byte(nil), b.data[len(b.data)-limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

type limitedWriter struct {
	buf      *bytes.Buffer
	maxBytes int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.buf.Len() < w.maxBytes {
		rem := w.maxBytes - w.buf.Len()
		if len(p) > rem {
			_, _ = w.buf.Write(p[:rem])
		} else {
			_, _ = w.buf.Write(p)
		}
	}
	return len(p), nil
}
