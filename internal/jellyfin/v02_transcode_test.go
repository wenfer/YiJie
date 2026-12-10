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

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
)

func TestV02OnDemandHLSSeekSubtitleConversionAndThumbnails(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping V0.2 transcode HTTP matrix test")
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
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	authSvc := auth.NewService(d.DB, cfg)
	if _, err := authSvc.CreateUser(ctx, "v02user", "Pass1234!", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "v02user", "Pass1234!", "VidHub", auth.ClientInfo{ClientName: "VidHub", DeviceID: "vh-v02"})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "media")
	_ = os.MkdirAll(mediaDir, 0o755)
	vidPath := filepath.Join(mediaDir, "MatrixV02.2024.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=24",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
		"-t", "8", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-b:v", "1500k", "-c:a", "aac", "-shortest", vidPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create test mp4 failed: %v\n%s", err, string(out))
	}
	_ = os.WriteFile(filepath.Join(mediaDir, "MatrixV02.2024.zh.srt"), []byte("1\n00:00:00,000 --> 00:00:02,000\n中文字幕V02\n"), 0o644)

	libSvc := library.NewService(d.DB, cfg, nil)
	lib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) != 1 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	tm := transcode.NewManager(d.DB, cfg, nil, nil)
	defer tm.ShutdownAll()
	th := thumbs.NewService(d.DB, cfg, tm, nil)
	if _, err := th.GenerateItemThumbnails(ctx, itemID, "preview", 3); err != nil {
		t.Fatalf("GenerateItemThumbnails failed: %v", err)
	}

	jf := NewServer(d.DB, cfg, authSvc, nil, nil)
	jf.SetTranscodeManager(tm)
	jf.SetThumbnailService(th)
	ts := httptest.NewServer(jf)
	defer ts.Close()

	doReq := func(method, path string, body []byte) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		req.Header.Set("X-Emby-Token", tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	// 1. FR-50: Negative invalid bitrate rejected explicitly.
	resp, _ := doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{"MaxStreamingBitrate":-100}`))
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400 for negative MaxStreamingBitrate, got %d", resp.StatusCode)
	}

	// 2. FR-50: Unrestricted PlaybackInfo stays direct play and spawns 0 ffmpeg processes!
	resp, b := doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{"EnableDirectPlay":true}`))
	var pbDirect PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbDirect)
	if resp.StatusCode != 200 || len(pbDirect.MediaSources) != 1 || !pbDirect.MediaSources[0].SupportsDirectPlay || pbDirect.MediaSources[0].TranscodingUrl != "" {
		t.Fatalf("expected DirectPlay without TranscodingUrl when unrestricted, got status=%d pb=%+v", resp.StatusCode, pbDirect)
	}
	if tm.ActiveCount() != 0 {
		t.Fatalf("expected 0 active ffmpeg processes when direct play chosen, got %d", tm.ActiveCount())
	}

	// 3. FR-52: Subtitle conversion (.srt -> .vtt via Stream.vtt)
	sourceID := pbDirect.MediaSources[0].Id
	resp, b = doReq("GET", "/Videos/"+itemID+"/"+sourceID+"/Subtitles/100/Stream.vtt", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "WEBVTT") || !strings.Contains(string(b), "中文字幕V02") {
		t.Fatalf("expected converted WebVTT CJK subtitle, got status=%d body=%s", resp.StatusCode, string(b))
	}

	// 4. FR-50/FR-51: Lower MaxStreamingBitrate negotiates HLS TranscodingUrl -> fetches m3u8 & TS segment -> Seek -> DELETE ActiveEncodings!
	resp, b = doReq("POST", "/Items/"+itemID+"/PlaybackInfo", []byte(`{"MaxStreamingBitrate":400000,"EnableDirectPlay":false}`))
	var pbTC PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbTC)
	if resp.StatusCode != 200 || pbTC.MediaSources[0].TranscodingUrl == "" || pbTC.MediaSources[0].TranscodingSubProtocol != "hls" {
		t.Fatalf("expected HLS TranscodingUrl on restricted PlaybackInfo, got %+v", pbTC)
	}

	resp, b = doReq("GET", pbTC.MediaSources[0].TranscodingUrl, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "#EXTM3U") || !strings.Contains(string(b), "seg_00000.ts") {
		t.Fatalf("expected HLS m3u8 playlist with seg_00000.ts, got status=%d body=%s", resp.StatusCode, string(b))
	}
	var segPath string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "/Videos/") && strings.Contains(line, "seg_00000.ts") {
			segPath = strings.TrimSpace(line)
			break
		}
	}
	if segPath == "" {
		t.Fatalf("missing rewritten segment URL in m3u8:\n%s", string(b))
	}
	resp, segBytes := doReq("GET", segPath, nil)
	if resp.StatusCode != 200 || len(segBytes) == 0 {
		t.Fatalf("expected non-empty TS segment at %s, got status=%d len=%d", segPath, resp.StatusCode, len(segBytes))
	}

	// Seek cleanly reuses PlaySessionId and keeps ActiveCount == 1
	resp, b = doReq("GET", pbTC.MediaSources[0].TranscodingUrl+"&StartTimeTicks=20000000", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "#EXTM3U") || tm.ActiveCount() != 1 {
		t.Fatalf("seek failed or leaked process: status=%d active=%d", resp.StatusCode, tm.ActiveCount())
	}

	// Stop active encoding via DELETE /Videos/ActiveEncodings
	resp, _ = doReq("DELETE", "/Videos/ActiveEncodings?PlaySessionId="+pbTC.PlaySessionId, nil)
	if resp.StatusCode != 204 || tm.ActiveCount() != 0 {
		t.Fatalf("DELETE ActiveEncodings must stop transcode (204), got status=%d active=%d", resp.StatusCode, tm.ActiveCount())
	}

	// 5. FR-53: Preview thumbnails list & JPEG fetch
	resp, b = doReq("GET", "/Items/"+itemID+"/Thumbnails", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "/Thumbnails/0") {
		t.Fatalf("expected thumbnail index list, got status=%d body=%s", resp.StatusCode, string(b))
	}
	resp, jpg := doReq("GET", "/Items/"+itemID+"/Thumbnails/0?kind=preview", nil)
	if resp.StatusCode != 200 || len(jpg) < 100 {
		t.Fatalf("expected thumbnail JPEG, got status=%d len=%d", resp.StatusCode, len(jpg))
	}
}
