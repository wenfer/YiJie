package transcode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

func createSampleVideo(t *testing.T, path string, sec int) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping transcode runtime test")
	}
	cmd := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=24",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
		"-t", string(rune('0'+sec)), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", path)
	if sec >= 10 {
		cmd = exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=24",
			"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
			"-t", "10", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", path)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create sample video failed: %v\n%s", err, string(out))
	}
}

func TestHLSTSFMP4SeekFallbackConcurrencyLowDiskAndSubtitles(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	mgr := NewManager(d.DB, cfg, events, nil)
	// Allow headroom for ffmpeg/libass startup and CPU scheduling spikes on loaded CI runners.
	mgr.FirstSegmentTimeout = 90 * time.Second
	defer mgr.ShutdownAll()

	samplePath := filepath.Join(tmp, "sample.mp4")
	createSampleVideo(t, samplePath, 10)
	srtPath := filepath.Join(tmp, "sample.zh.srt")
	_ = os.WriteFile(srtPath, []byte("1\n00:00:00,000 --> 00:00:02,500\n你好，中文测试字幕！\n"), 0o644)

	// 1. D25 Subtitle conversion (SRT <-> VTT CJK preservation)
	vttBytes, ct, err := ConvertSubtitleFile(srtPath, "srt", "vtt")
	if err != nil || !strings.Contains(ct, "text/vtt") || !strings.Contains(string(vttBytes), "00:00:00.000 --> 00:00:02.500") || !strings.Contains(string(vttBytes), "你好，中文测试字幕") {
		t.Fatalf("SRT->VTT failed: ct=%s err=%v body=%s", ct, err, string(vttBytes))
	}
	vttTmp := filepath.Join(tmp, "temp.vtt")
	_ = os.WriteFile(vttTmp, vttBytes, 0o644)
	srtRound, ct2, err := ConvertSubtitleFile(vttTmp, "vtt", "srt")
	if err != nil || !strings.Contains(ct2, "x-subrip") || !strings.Contains(string(srtRound), "00:00:00,000 --> 00:00:02,500") {
		t.Fatalf("VTT->SRT failed: ct=%s err=%v body=%s", ct2, err, string(srtRound))
	}

	// 2. D22 HLS TS + Subtitle Burn-in + D24 Injected Hardware Fallback -> software + alert (FR-49/EX-12)
	mgr.InjectFailHW = true
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.TranscodeBackend = "vaapi"
		c.TranscodeMaxConcurrent = 1
		return nil
	})
	infoTS, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID:  "ps-ts",
		UserID:         "u1",
		DeviceID:       "dev1",
		ItemID:         "item1",
		InputPath:      samplePath,
		Format:         "ts",
		MaxBitrate:     1_000_000,
		SubtitleFile:   srtPath,
		SubtitleMethod: "Encode",
	})
	if err != nil {
		t.Fatalf("StartOrReuse TS fallback failed: %v", err)
	}
	if infoTS.ActualBackend != "software" || infoTS.FallbackReason == "" {
		t.Fatalf("expected hardware fallback to software with reason, got %+v", infoTS)
	}
	if _, err := os.Stat(filepath.Join(infoTS.TempDir, "seg_00000.ts")); err != nil {
		t.Fatalf("expected HLS .ts segment generated: %v", err)
	}
	var alertCnt int
	_ = d.QueryRow(`SELECT COUNT(1) FROM system_alerts WHERE code = 'TRANSCODE_HW_FALLBACK'`).Scan(&alertCnt)
	if alertCnt == 0 {
		t.Fatalf("expected TRANSCODE_HW_FALLBACK alert recorded")
	}

	// 3. Concurrency cap (EX-13): active=1, new PlaySessionID rejected while existing session stays intact!
	// Use an isolated manager with a stub ffmpeg that emits a ready HLS playlist+segment then blocks,
	// so the held session is deterministically "running" regardless of how fast the 10s sample encodes.
	_ = cfg.Update(func(c *config.Config) error {
		c.TranscodeBackend = "software"
		c.TranscodeMaxConcurrent = 1
		return nil
	})
	fakeFF := filepath.Join(tmp, "fake-ffmpeg.sh")
	fakeScript := "#!/bin/sh\nfor last in \"$@\"; do :; done\ndir=$(dirname \"$last\")\n" +
		"printf '#EXTM3U\\n#EXT-X-TARGETDURATION:4\\n#EXTINF:4,\\nseg_00000.ts\\n' > \"$last\"\n" +
		"printf 'fake-seg' > \"$dir/seg_00000.ts\"\nexec sleep 60\n"
	if err := os.WriteFile(fakeFF, []byte(fakeScript), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg stub: %v", err)
	}
	concMgr := NewManager(d.DB, cfg, events, nil)
	defer concMgr.ShutdownAll()
	concMgr.LookPathFn = func(string) (string, error) { return fakeFF, nil }

	holdInfo, err := concMgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-conc-hold",
		UserID:        "u1",
		DeviceID:      "dev-hold",
		ItemID:        "item-conc-hold",
		InputPath:     samplePath,
		Format:        "ts",
		MaxBitrate:    1_000_000,
	})
	if err != nil {
		t.Fatalf("start held concurrency session failed: %v", err)
	}
	if holdInfo.Status != "running" {
		t.Fatalf("held session should be running, got status=%s", holdInfo.Status)
	}
	if _, err := concMgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-second",
		UserID:        "u2",
		ItemID:        "item1",
		InputPath:     samplePath,
		Format:        "ts",
		MaxBitrate:    1_000_000,
	}); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("expected ErrConcurrencyLimit, got %v", err)
	}
	if concMgr.ActiveCount() != 1 {
		t.Fatalf("existing held session must stay alive when second session rejected, active=%d", concMgr.ActiveCount())
	}
	concMgr.ShutdownAll()
	if concMgr.ActiveCount() != 0 {
		t.Fatalf("expected 0 active sessions after concMgr shutdown, got %d", concMgr.ActiveCount())
	}

	// 4. Seek cleanly tears down old temp dir and starts new session with StartTicks & fMP4 format (FR-51)
	mgr.InjectFailHW = false
	_ = cfg.Update(func(c *config.Config) error {
		c.TranscodeBackend = "software"
		c.TranscodeMaxConcurrent = 2
		return nil
	})
	infoSeek, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-ts",
		UserID:        "u1",
		DeviceID:      "dev1",
		ItemID:        "item1",
		InputPath:     samplePath,
		Format:        "fmp4",
		MaxBitrate:    800_000,
		StartTicks:    30_000_000, // 3s seek
	})
	if err != nil {
		t.Fatalf("Seek fMP4 StartOrReuse failed: %v", err)
	}
	if _, err := os.Stat(infoTS.TempDir); !os.IsNotExist(err) {
		t.Fatalf("expected superseded TS temp dir removed after seek, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(infoSeek.TempDir, "init.mp4")); err != nil {
		t.Fatalf("expected fMP4 init.mp4 generated: %v", err)
	}
	if _, err := os.Stat(filepath.Join(infoSeek.TempDir, "seg_00000.m4s")); err != nil {
		t.Fatalf("expected fMP4 seg_00000.m4s generated: %v", err)
	}

	// Path traversal guard in ResolveSegmentPath
	if _, err := mgr.ResolveSegmentPath(infoSeek.ID, "../secret"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected path traversal blocked, got %v", err)
	}

	// 5. StopByPlaySessionOrDevice stops process and removes temp dir (DELETE /Videos/ActiveEncodings)
	stopped := mgr.StopByPlaySessionOrDevice("ps-ts", "")
	if stopped != 1 {
		t.Fatalf("expected 1 session stopped, got %d", stopped)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(infoSeek.TempDir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir cleaned on stop, stat err=%v", err)
	}

	// 6. Low disk space guard pauses new transcoding without touching source file (EX-14)
	mgr.DiskFreeFn = func(string) (uint64, error) { return 100 * 1024 * 1024, nil } // 100MB < 1024MB
	if _, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-lowdisk",
		ItemID:        "item1",
		InputPath:     samplePath,
		Format:        "ts",
		MaxBitrate:    800_000,
	}); !errors.Is(err, ErrLowDiskSpace) {
		t.Fatalf("expected ErrLowDiskSpace, got %v", err)
	}
	if _, err := os.Stat(samplePath); err != nil {
		t.Fatalf("source media file must never be removed: %v", err)
	}
}

func TestBuildFFmpegArgsAudioStreamSelection(t *testing.T) {
	c := config.DefaultConfig()
	argsDefault := BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{
		InputPath: "/tmp/movie.mkv",
		Format:    "ts",
	}, c, "software")
	joinedDefault := strings.Join(argsDefault, " ")
	if !strings.Contains(joinedDefault, "-map 0:v:0 -map 0:a:0?") {
		t.Fatalf("expected default audio map 0:a:0?, got: %s", joinedDefault)
	}

	idx := 2
	argsExplicit := BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{
		InputPath:        "/tmp/movie.mkv",
		Format:           "ts",
		AudioStreamIndex: &idx,
	}, c, "software")
	joinedExplicit := strings.Join(argsExplicit, " ")
	if !strings.Contains(joinedExplicit, "-map 0:v:0 -map 0:2?") {
		t.Fatalf("expected explicit audio map 0:2?, got: %s", joinedExplicit)
	}
}

func TestStartOrReuseCancelDoesNotFallbackOrPersistFailed(t *testing.T) {
	tmp := t.TempDir()
	fakeFF := filepath.Join(tmp, "ffmpeg-slow")
	script := "#!/bin/sh\nsleep 5\n"
	if err := os.WriteFile(fakeFF, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.EnableExperimentalHWBackends = true
		c.TranscodeBackend = "vaapi"
		c.FFmpegPath = fakeFF
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	mgr := NewManager(d.DB, cfg, events, nil)
	mgr.FirstSegmentTimeout = 3 * time.Second
	mgr.LookPathFn = func(string) (string, error) { return fakeFF, nil }
	defer mgr.ShutdownAll()

	cctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	_, startErr := mgr.StartOrReuse(cctx, SessionRequest{
		PlaySessionID:    "ps-cancel",
		ItemID:           "item-cancel",
		InputPath:        "/tmp/demo.mkv",
		Format:           "ts",
		SourceVideoCodec: "hevc",
	})
	if !errors.Is(startErr, context.DeadlineExceeded) && !errors.Is(startErr, context.Canceled) {
		t.Fatalf("expected context cancellation error, got %v", startErr)
	}

	var alertCnt, sessCnt int
	_ = d.QueryRow(`SELECT COUNT(1) FROM system_alerts WHERE code = 'TRANSCODE_HW_FALLBACK'`).Scan(&alertCnt)
	_ = d.QueryRow(`SELECT COUNT(1) FROM transcode_sessions`).Scan(&sessCnt)
	if alertCnt != 0 || sessCnt != 0 {
		t.Fatalf("canceled request must not record fallback alerts (%d) or failed sessions (%d)", alertCnt, sessCnt)
	}
}
