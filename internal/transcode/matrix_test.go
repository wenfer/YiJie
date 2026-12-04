//go:build linux

package transcode

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
)

func TestExtendedBackendsAndHDRToneMapFiltersD50D51D52(t *testing.T) {
	// 1. Experimental gating for v4l2/rkmpp (FR-57 / D50 / D51).
	if ladder := buildBackendLadder("v4l2", "", false, false); len(ladder) != 1 || ladder[0] != "software" {
		t.Fatalf("expected disabled experimental v4l2 to fall back to software, got %v", ladder)
	}
	if ladder := buildBackendLadder("v4l2", "", false, true); len(ladder) != 2 || ladder[0] != "v4l2" || ladder[1] != "software" {
		t.Fatalf("expected enabled experimental v4l2 ladder, got %v", ladder)
	}
	if ladder := buildBackendLadder("rkmpp", "", false, true); len(ladder) != 3 || ladder[0] != "rkmpp" || ladder[1] != "rkmpp_upload" || ladder[2] != "software" {
		t.Fatalf("expected enabled experimental rkmpp ladder, got %v", ladder)
	}
	if ladder := buildBackendLadder("rkmpp", "", true, true); len(ladder) != 2 || ladder[0] != "rkmpp_upload" || ladder[1] != "software" {
		t.Fatalf("expected subtitle burn-in rkmpp ladder [rkmpp_upload software], got %v", ladder)
	}

	c := config.DefaultConfig()
	c.TranscodePreset = "veryfast"
	c.EnableExperimentalHWBackends = true

	// 2. AV1 + V4L2 + RKMPP args generation.
	v4Args := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "ts"}, c, "v4l2"), " ")
	if !strings.Contains(v4Args, "-c:v h264_v4l2m2m") {
		t.Fatalf("expected h264_v4l2m2m in v4l2 args: %s", v4Args)
	}
	rkArgs := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "ts"}, c, "rkmpp"), " ")
	for _, want := range []string{"-init_hw_device rkmpp=rk", "-hwaccel rkmpp", "-hwaccel_output_format drm_prime", "-afbc rga", "scale_rkrga=format=nv12:afbc=1", "-c:v h264_rkmpp"} {
		if !strings.Contains(rkArgs, want) {
			t.Fatalf("expected %q in rkmpp args: %s", want, rkArgs)
		}
	}
	rkScaleArgs := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "ts", TargetWidth: 1280, TargetHeight: 720}, c, "rkmpp"), " ")
	if !strings.Contains(rkScaleArgs, "scale_rkrga=w=1280:h=720:format=nv12:afbc=1") {
		t.Fatalf("expected scaled scale_rkrga in rkmpp args: %s", rkScaleArgs)
	}
	rkHDRArgs := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/hdr.mkv", Format: "ts", DynamicRange: "HDR10"}, c, "rkmpp"), " ")
	if !strings.Contains(rkHDRArgs, "tonemap=hable") || !strings.Contains(rkHDRArgs, "format=nv12") || !strings.Contains(rkHDRArgs, "-c:v h264_rkmpp") {
		t.Fatalf("expected tonemap=hable + format=nv12 + h264_rkmpp in rkmpp HDR args: %s", rkHDRArgs)
	}
	if strings.Contains(rkHDRArgs, "-hwaccel_output_format drm_prime") {
		t.Fatalf("expected HDR rkmpp args to omit drm_prime hwaccel output: %s", rkHDRArgs)
	}
	rkUploadArgs := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "ts"}, c, "rkmpp_upload"), " ")
	if !strings.Contains(rkUploadArgs, "-init_hw_device rkmpp=rk") || !strings.Contains(rkUploadArgs, "format=nv12") || !strings.Contains(rkUploadArgs, "-c:v h264_rkmpp") {
		t.Fatalf("expected rkmpp_upload args: %s", rkUploadArgs)
	}
	if strings.Contains(rkUploadArgs, "-hwaccel rkmpp") {
		t.Fatalf("expected rkmpp_upload to skip hwaccel rkmpp: %s", rkUploadArgs)
	}
	rkHEVCArgs := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "fmp4", VideoCodec: "hevc"}, c, "rkmpp"), " ")
	if !strings.Contains(rkHEVCArgs, "-c:v hevc_rkmpp") {
		t.Fatalf("expected hevc_rkmpp in rkmpp hevc args: %s", rkHEVCArgs)
	}
	av1Args := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/in.mkv", Format: "fmp4", VideoCodec: "av1"}, c, "qsv"), " ")
	if !strings.Contains(av1Args, "-c:v av1_qsv") {
		t.Fatalf("expected av1_qsv in av1 args: %s", av1Args)
	}

	// 3. HDR10 & Dolby Vision tone-mapping filter chains.
	hdrVA := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/hdr.mkv", Format: "ts", DynamicRange: "HDR10"}, c, "vaapi"), " ")
	if !strings.Contains(hdrVA, "tonemap_vaapi=") {
		t.Fatalf("expected tonemap_vaapi filter for VAAPI HDR10: %s", hdrVA)
	}
	dvSW := strings.Join(BuildFFmpegArgs("ffmpeg", "/tmp/out", SessionRequest{InputPath: "/dv.mkv", Format: "ts", DynamicRange: "DOVI_P5"}, c, "software"), " ")
	if !strings.Contains(dvSW, "tonemap=hable") {
		t.Fatalf("expected software zscale+tonemap=hable filter for DOVI_P5: %s", dvSW)
	}

	// 4. Real ffmpeg HDR10 -> SDR software tonemap transcode smoke check (when ffmpeg available).
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return
	}
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfg.Update(func(cc *config.Config) error {
		cc.TranscodeBackend = "software"
		cc.TranscodeMaxConcurrent = 2
		return nil
	})
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	hdrSrc := filepath.Join(tmp, "hdr10.mkv")
	cmd := exec.Command("ffmpeg", "-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=white:s=320x240:r=24:d=2",
		"-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc",
		hdrSrc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("libx265 HDR10 sample generation unavailable: %v\n%s", err, string(out))
	}

	mgr := NewManager(d.DB, cfg, nil, nil)
	defer mgr.ShutdownAll()
	info, err := mgr.StartOrReuse(ctx, SessionRequest{
		PlaySessionID: "ps-hdr10",
		ItemID:        "item-hdr10",
		InputPath:     hdrSrc,
		Format:        "fmp4",
		MaxBitrate:    800_000,
		DynamicRange:  "HDR10",
	})
	if err != nil {
		t.Fatalf("HDR10 tone-mapped HLS transcode failed: %v", err)
	}
	if info.Status != "running" {
		t.Fatalf("expected running HDR10 transcode session, got %s", info.Status)
	}
}
