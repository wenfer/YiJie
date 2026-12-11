package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/probe"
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
	if _, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-second",
		UserID:        "u2",
		ItemID:        "item1",
		InputPath:     samplePath,
		Format:        "ts",
		MaxBitrate:    1_000_000,
	}); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("expected ErrConcurrencyLimit, got %v", err)
	}
	if mgr.ActiveCount() != 1 {
		t.Fatalf("existing session must stay alive when second session rejected, active=%d", mgr.ActiveCount())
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

func TestD24TranscodeThrottlingSIGSTOPSIGCONT(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.TranscodeBackend = "software"
		c.TranscodePreset = "slow" // ensure ffmpeg takes long enough to observe buffer-ahead throttling
		c.TranscodeThrottleSecs = 4
		c.TranscodeMaxConcurrent = 2
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Create 45s 720p source clip so encoding takes several seconds unless throttled.
	vidPath := filepath.Join(tmp, "long_720p.mp4")
	cmd := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24",
		"-t", "45", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", vidPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create 720p sample failed: %v\n%s", err, string(out))
	}

	mgr := NewManager(d.DB, cfg, nil, nil)
	defer mgr.ShutdownAll()

	info, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-throttle",
		ItemID:        "item-thr",
		InputPath:     vidPath,
		Format:        "ts",
		MaxBitrate:    800_000,
	})
	if err != nil {
		t.Fatalf("StartOrReuse failed: %v", err)
	}

	// Wait up to 4s for monitor loop to detect buffer >= TranscodeThrottleSecs (4s) and SIGSTOP ffmpeg.
	throttledObserved := false
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := mgr.GetSession(info.ID)
		if ok && cur.Throttled && cur.ThrottleCount >= 1 {
			throttledObserved = true
			t.Logf("D24 Throttle engaged: throttled=%v count=%d buffered=%ds/%ds", cur.Throttled, cur.ThrottleCount, cur.BufferedAheadSec, cur.ThrottleSecs)
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !throttledObserved {
		cur, _ := mgr.GetSession(info.ID)
		t.Fatalf("expected ffmpeg transcode throttled at TranscodeThrottleSecs=4, got %+v", cur)
	}

	// Simulate client advancing through generated segments -> must SIGCONT and resume cleanly.
	maxGen := highestGeneratedSegment(info.TempDir)
	segName := "seg_00000.ts"
	if maxGen >= 0 {
		segName = filepath.Base(filepath.Join(info.TempDir, formatSegName(maxGen, "ts")))
	}
	if _, err := mgr.ResolveSegmentPath(info.ID, segName); err != nil {
		t.Fatalf("ResolveSegmentPath failed: %v", err)
	}
	curAfter, ok := mgr.GetSession(info.ID)
	if !ok || curAfter.Throttled {
		t.Fatalf("expected SIGCONT resume after client caught up to segment %s, got %+v", segName, curAfter)
	}

	// Cleanup cleanly even across SIGSTOP/SIGCONT lifecycle.
	if stopped := mgr.StopByPlaySessionOrDevice("ps-throttle", ""); stopped != 1 {
		t.Fatalf("expected clean stop=1, got %d", stopped)
	}
}

func formatSegName(idx int, ext string) string {
	return "seg_" + strings.Repeat("0", 5-len(itoa(idx))) + itoa(idx) + "." + ext
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// buildMinimalPGSSUP creates a valid Blu-ray PGS (.sup) bitmap subtitle with a 60x24 solid white rectangle at (40,180).
func buildMinimalPGSSUP() []byte {
	seg := func(typ byte, payload []byte) []byte {
		var b bytes.Buffer
		b.WriteString("PG")
		_ = binary.Write(&b, binary.BigEndian, uint32(0))
		_ = binary.Write(&b, binary.BigEndian, uint32(0))
		b.WriteByte(typ)
		_ = binary.Write(&b, binary.BigEndian, uint16(len(payload)))
		b.Write(payload)
		return b.Bytes()
	}

	const w, h, bw, bh = 320, 240, 60, 24
	var pcs bytes.Buffer
	_ = binary.Write(&pcs, binary.BigEndian, uint16(w))
	_ = binary.Write(&pcs, binary.BigEndian, uint16(h))
	pcs.WriteByte(0x10)
	_ = binary.Write(&pcs, binary.BigEndian, uint16(0))
	pcs.Write([]byte{0x80, 0x00, 0x00, 0x01})
	_ = binary.Write(&pcs, binary.BigEndian, uint16(0))
	pcs.Write([]byte{0x00, 0x00})
	_ = binary.Write(&pcs, binary.BigEndian, uint16(40))
	_ = binary.Write(&pcs, binary.BigEndian, uint16(180))

	var wds bytes.Buffer
	wds.Write([]byte{0x01, 0x00})
	_ = binary.Write(&wds, binary.BigEndian, uint16(40))
	_ = binary.Write(&wds, binary.BigEndian, uint16(180))
	_ = binary.Write(&wds, binary.BigEndian, uint16(bw))
	_ = binary.Write(&wds, binary.BigEndian, uint16(bh))

	pds := []byte{0x00, 0x00, 0x01, 235, 128, 128, 255}

	var odsBody bytes.Buffer
	_ = binary.Write(&odsBody, binary.BigEndian, uint16(bw))
	_ = binary.Write(&odsBody, binary.BigEndian, uint16(bh))
	for row := 0; row < bh; row++ {
		odsBody.Write([]byte{0x00, 0x80 | bw, 0x01, 0x00, 0x00})
	}
	var ods bytes.Buffer
	_ = binary.Write(&ods, binary.BigEndian, uint16(0))
	ods.Write([]byte{0x00, 0xC0})
	l := odsBody.Len()
	ods.Write([]byte{byte(l >> 16), byte(l >> 8), byte(l)})
	ods.Write(odsBody.Bytes())

	var out bytes.Buffer
	out.Write(seg(0x16, pcs.Bytes()))
	out.Write(seg(0x17, wds.Bytes()))
	out.Write(seg(0x14, pds))
	out.Write(seg(0x15, ods.Bytes()))
	out.Write(seg(0x80, nil))
	return out.Bytes()
}

func TestD25BitmapPGSSubtitleAndChineseTextBurnInPixelVerified(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.TranscodeBackend = "software"
		c.TranscodeMaxConcurrent = 2
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	supPath := filepath.Join(tmp, "bitmap.sup")
	if err := os.WriteFile(supPath, buildMinimalPGSSUP(), 0o644); err != nil {
		t.Fatal(err)
	}
	pgsMKV := filepath.Join(tmp, "sample_pgs.mkv")
	cmd := exec.Command("ffmpeg", "-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=320x240:r=24:d=4",
		"-i", supPath, "-c:v", "libx264", "-c:s", "copy", pgsMKV)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mux PGS MKV failed: %v\n%s", err, string(out))
	}

	// Verify ProbeSubtitleCodec detects embedded hdmv_pgs_subtitle at stream index 1.
	codec := probe.ProbeSubtitleCodec(ctx, "ffprobe", pgsMKV, 1)
	if codec != "hdmv_pgs_subtitle" {
		t.Fatalf("expected embedded hdmv_pgs_subtitle codec, got %q", codec)
	}

	mgr := NewManager(d.DB, cfg, nil, nil)
	defer mgr.ShutdownAll()

	info, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID:       "ps-pgs",
		ItemID:              "item-pgs",
		InputPath:           pgsMKV,
		Format:              "ts",
		MaxBitrate:          1_000_000,
		SubtitleStreamIndex: 1,
		SubtitleCodec:       codec,
		SubtitleMethod:      "Encode",
	})
	if err != nil {
		t.Fatalf("StartOrReuse PGS bitmap burn-in failed: %v", err)
	}

	seg0 := filepath.Join(info.TempDir, "seg_00000.ts")
	rawOut := filepath.Join(tmp, "frame.rgb")
	decCmd := exec.Command("ffmpeg", "-v", "error", "-y", "-i", seg0, "-ss", "0.5", "-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", rawOut)
	if out, err := decCmd.CombinedOutput(); err != nil {
		t.Fatalf("decode burned TS segment failed: %v\n%s", err, string(out))
	}
	rgb, err := os.ReadFile(rawOut)
	if err != nil || len(rgb) < 320*240*3 {
		t.Fatalf("unexpected decoded rgb len=%d err=%v", len(rgb), err)
	}
	bgOff := (5*320 + 5) * 3
	fgOff := (190*320 + 60) * 3
	t.Logf("D25 PGS bitmap burn-in pixel check: bg RGB=[%d,%d,%d], subbox RGB=[%d,%d,%d]",
		rgb[bgOff], rgb[bgOff+1], rgb[bgOff+2], rgb[fgOff], rgb[fgOff+1], rgb[fgOff+2])
	if rgb[bgOff] > 25 || rgb[fgOff] < 200 || rgb[fgOff+1] < 200 || rgb[fgOff+2] < 200 {
		t.Fatalf("expected black background (<25) and white burned PGS box (>200), got bg=[%d,%d,%d] fg=[%d,%d,%d]",
			rgb[bgOff], rgb[bgOff+1], rgb[bgOff+2], rgb[fgOff], rgb[fgOff+1], rgb[fgOff+2])
	}

	// Also verify Chinese text SRT burn-in completes without missing-font failures on host fontconfig.
	srtPath := filepath.Join(tmp, "zh.srt")
	_ = os.WriteFile(srtPath, []byte("1\n00:00:00,000 --> 00:00:03,000\n你好，中文图形字体渲染测试！\n"), 0o644)
	infoZH, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID:  "ps-zh-sub",
		ItemID:         "item-zh",
		InputPath:      pgsMKV,
		Format:         "ts",
		MaxBitrate:     1_000_000,
		SubtitleFile:   srtPath,
		SubtitleMethod: "Encode",
	})
	if err != nil {
		t.Fatalf("Chinese SRT burn-in failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(infoZH.TempDir, "seg_00000.ts")); err != nil {
		t.Fatalf("expected seg_00000.ts for Chinese SRT burn-in: %v", err)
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

func TestTranscodeSessionRetentionCappedAtFiveAndDiagnosticsPersisted(t *testing.T) {
	tmp := t.TempDir()
	fakeFF := filepath.Join(tmp, "ffmpeg-fail")
	script := "#!/bin/sh\necho 'mock rkmpp failure line' >&2\nexit 2\n"
	if err := os.WriteFile(fakeFF, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.TranscodeBackend = "software"
		c.FFmpegPath = fakeFF
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	mgr := NewManager(d.DB, cfg, nil, nil)
	mgr.LookPathFn = func(string) (string, error) { return fakeFF, nil }
	defer mgr.ShutdownAll()

	for i := 0; i < 7; i++ {
		_, runErr := mgr.StartOrReuse(context.Background(), SessionRequest{
			PlaySessionID:    fmt.Sprintf("ps-%d", i),
			ItemID:           fmt.Sprintf("item-%d", i),
			InputPath:        "https://example.com/media/movie.mkv?token=supersecret123&sig=abc",
			Format:           "ts",
			MaxBitrate:       4_000_000,
			SourceVideoCodec: "hevc",
		})
		if runErr == nil {
			t.Fatalf("expected failing stub ffmpeg on iteration %d", i)
		}
		time.Sleep(5 * time.Millisecond)
	}

	var count int
	if err := d.QueryRow(`SELECT COUNT(1) FROM transcode_sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != MaxRetainedSessions {
		t.Fatalf("expected transcode_sessions capped at %d, got %d", MaxRetainedSessions, count)
	}

	var cmd, stderrTail, historyJSON string
	var exitCode int
	if err := d.QueryRow(`
		SELECT ffmpeg_command, COALESCE(exit_code, -999), stderr_tail, stage_history_json
		FROM transcode_sessions ORDER BY started_at DESC LIMIT 1
	`).Scan(&cmd, &exitCode, &stderrTail, &historyJSON); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, "supersecret123") || strings.Contains(cmd, "sig=abc") {
		t.Fatalf("expected sanitized ffmpeg_command without token/sig, got: %s", cmd)
	}
	if !strings.Contains(cmd, "-loglevel warning") {
		t.Fatalf("expected -loglevel warning in ffmpeg_command, got: %s", cmd)
	}
	if exitCode != 2 {
		t.Fatalf("expected exit_code=2, got %d", exitCode)
	}
	if !strings.Contains(stderrTail, "mock rkmpp failure line") {
		t.Fatalf("expected stderr_tail recorded, got %q", stderrTail)
	}
	var stages []StageAttempt
	if err := json.Unmarshal([]byte(historyJSON), &stages); err != nil || len(stages) != 1 || stages[0].Status != "failed" {
		t.Fatalf("unexpected stage_history_json: %s (err=%v)", historyJSON, err)
	}
}

func TestAllStagesFailedDoesNotRecordHWFallbackAlert(t *testing.T) {
	tmp := t.TempDir()
	fakeFF := filepath.Join(tmp, "ffmpeg-fail-all")
	script := "#!/bin/sh\necho 'all stages failed' >&2\nexit 1\n"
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
	mgr.LookPathFn = func(string) (string, error) { return fakeFF, nil }
	defer mgr.ShutdownAll()

	if _, runErr := mgr.StartOrReuse(context.Background(), SessionRequest{
		PlaySessionID:    "ps-all-fail",
		ItemID:           "item-all-fail",
		InputPath:        "/tmp/allfail.mkv",
		Format:           "ts",
		SourceVideoCodec: "hevc",
	}); runErr == nil {
		t.Fatalf("expected error when all stages fail")
	}

	var alertCnt int
	_ = d.QueryRow(`SELECT COUNT(1) FROM system_alerts WHERE code = 'TRANSCODE_HW_FALLBACK'`).Scan(&alertCnt)
	if alertCnt != 0 {
		t.Fatalf("expected 0 TRANSCODE_HW_FALLBACK alerts when all stages fail, got %d", alertCnt)
	}
}
