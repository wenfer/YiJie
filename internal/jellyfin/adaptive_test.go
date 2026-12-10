package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/transcode"
)

func TestAdaptivePlaybackNetworkSpeedAndMasterM3U8(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping adaptive playback integration test")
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
		c.TranscodeFormat = "ts"
		c.TranscodeMaxConcurrent = 2
		c.EnableAdaptiveTranscoding = true
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	authSvc := auth.NewService(d.DB, cfg)
	if _, err := authSvc.CreateUser(ctx, "abruser", "Pass1234!", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "abruser", "Pass1234!", "WebClient", auth.ClientInfo{ClientName: "WebClient", DeviceID: "abr-dev-1"})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "media")
	_ = os.MkdirAll(mediaDir, 0o755)
	vidPath := filepath.Join(mediaDir, "AdaptiveSample.2026.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=1280x720:rate=24",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
		"-t", "6", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-b:v", "3500k", "-minrate", "3500k", "-maxrate", "3500k", "-bufsize", "3500k",
		"-x264-params", "nal-hrd=cbr:filler=1", "-c:a", "aac", "-shortest", vidPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create test mp4 failed: %v\n%s", err, string(out))
	}

	libSvc := library.NewService(d.DB, cfg, nil)
	lib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) != 1 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	tm := transcode.NewManager(d.DB, cfg, nil, nil)
	defer tm.ShutdownAll()

	jf := NewServer(d.DB, cfg, authSvc, nil, nil)
	jf.SetTranscodeManager(tm)
	ts := httptest.NewServer(jf)
	defer ts.Close()

	doReq := func(method, path string, body []byte, hdrs map[string]string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		req.Header.Set("X-Emby-Token", tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	// 1. SpeedTest endpoint serves exact requested byte count cleanly.
	resp, spBytes := doReq("GET", "/Videos/SpeedTest?bytes=65536", nil, nil)
	if resp.StatusCode != 200 || len(spBytes) != 65536 {
		t.Fatalf("expected 200 with 65536 bytes from SpeedTest, got status=%d len=%d", resp.StatusCode, len(spBytes))
	}

	// 2. Downlink header (1.5 Mbps) without EnableDirectPlay=true triggers adaptive transcoding with safe 80% budget (1.2 Mbps -> 480p).
	resp, b := doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{}`), map[string]string{"Downlink": "1.5"})
	var pbAuto PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbAuto)
	if resp.StatusCode != 200 || len(pbAuto.MediaSources) != 1 || pbAuto.MediaSources[0].TranscodingUrl == "" {
		t.Fatalf("expected adaptive transcode under 1.5 Mbps Downlink, got status=%d pb=%+v", resp.StatusCode, pbAuto)
	}
	if !strings.Contains(pbAuto.MediaSources[0].TranscodingUrl, "MaxStreamingBitrate=1200000") {
		t.Fatalf("expected 80%% headroom bitrate (1200000), got %s", pbAuto.MediaSources[0].TranscodingUrl)
	}

	// 3. Requesting EnableAdaptiveBitrate=true with NetworkBandwidthBps=1800000 returns multi-variant master.m3u8
	//    with the <= 1.44Mbps rung (480p 1296000 bps) ordered first!
	resp, b = doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{"EnableAdaptiveBitrate":true,"NetworkBandwidthBps":1800000}`), nil)
	var pbABR PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbABR)
	if resp.StatusCode != 200 || !strings.Contains(pbABR.MediaSources[0].TranscodingUrl, "/master.m3u8?") {
		t.Fatalf("expected master.m3u8 URL for ABR playback, got %s", pbABR.MediaSources[0].TranscodingUrl)
	}

	resp, masterBody := doReq("GET", pbABR.MediaSources[0].TranscodingUrl, nil, nil)
	masterText := string(masterBody)
	if resp.StatusCode != 200 || !strings.Contains(masterText, "#EXT-X-STREAM-INF:") {
		t.Fatalf("expected valid master.m3u8, got status=%d body=%s", resp.StatusCode, masterText)
	}
	var variantURLs []string
	for _, line := range strings.Split(masterText, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "/Videos/") && strings.Contains(trim, "/main.m3u8") {
			variantURLs = append(variantURLs, trim)
		}
	}
	if len(variantURLs) < 2 {
		t.Fatalf("expected >= 2 adaptive variants in master.m3u8, got:\n%s", masterText)
	}
	if !strings.Contains(variantURLs[0], "MaxWidth=854") && !strings.Contains(variantURLs[0], "MaxHeight=480") {
		t.Fatalf("expected 480p rung ordered first for 1.8Mbps network speed, got first=%s\nall:\n%s", variantURLs[0], masterText)
	}

	// 4. Start first variant (480p) and then switch down to lowest variant (360p) using the same PlaySessionId.
	resp, pl1 := doReq("GET", variantURLs[0], nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(pl1), "seg_00000.ts") {
		t.Fatalf("expected playlist for variant 0, got status=%d body=%s", resp.StatusCode, string(pl1))
	}
	sessions := tm.ListActive()
	if len(sessions) == 0 || sessions[0].TargetWidth != 854 || sessions[0].TargetHeight != 480 {
		t.Fatalf("expected active session scaled to 854x480, got %+v", sessions)
	}

	lastVariant := variantURLs[len(variantURLs)-1]
	resp, pl2 := doReq("GET", lastVariant, nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(pl2), "seg_00000.ts") {
		t.Fatalf("expected playlist after ABR quality switch, got status=%d body=%s", resp.StatusCode, string(pl2))
	}
	if tm.ActiveCount() != 1 {
		t.Fatalf("expected ABR variant switch to replace prior session without leaking, active=%d", tm.ActiveCount())
	}
	active := tm.ListActive()
	var runningCount int
	for _, s := range active {
		if s.Status == "running" {
			runningCount++
			if s.TargetHeight > 480 {
				t.Fatalf("expected switched variant height <= 480, got %+v", s)
			}
		}
	}
	if runningCount != 1 {
		t.Fatalf("expected 1 running session, got %d", runningCount)
	}

	// 5. DeviceProfile.MaxStreamingBitrate is honored even when top-level MaxStreamingBitrate is omitted.
	resp, b = doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{"DeviceProfile":{"MaxStreamingBitrate":800000}}`), nil)
	var pbDP PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbDP)
	if resp.StatusCode != 200 || !strings.Contains(pbDP.MediaSources[0].TranscodingUrl, "MaxStreamingBitrate=800000") {
		t.Fatalf("expected DeviceProfile.MaxStreamingBitrate honored, got %+v", pbDP)
	}

	// 6. BandwidthTracker EWMA estimate check
	bt := newBandwidthTracker()
	bt.RecordTransfer("dev-x", "203.0.113.9", 512*1024, 2*time.Second) // ~2.09 Mbps
	est := bt.Estimate("dev-x", "")
	if est < 1_800_000 || est > 2_300_000 {
		t.Fatalf("unexpected bandwidth estimate: %d", est)
	}
}
