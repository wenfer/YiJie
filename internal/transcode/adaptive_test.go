package transcode

import (
	"strings"
	"testing"

	"yijie/internal/config"
)

func TestSelectAdaptiveTarget(t *testing.T) {
	// 4K source at 6 Mbps -> downscale to 1080p, 192k audio
	t1 := SelectAdaptiveTarget(3840, 2160, 6_000_000, 0, 0)
	if t1.Width != 1920 || t1.Height != 1080 {
		t.Fatalf("expected 1920x1080 at 6Mbps, got %dx%d", t1.Width, t1.Height)
	}
	if t1.AudioBitrate != 192_000 || t1.VideoBitrate != 5_808_000 {
		t.Fatalf("unexpected bitrate split at 6Mbps: video=%d audio=%d", t1.VideoBitrate, t1.AudioBitrate)
	}

	// 1080p source at 2.5 Mbps -> 720p, 128k audio
	t2 := SelectAdaptiveTarget(1920, 1080, 2_500_000, 0, 0)
	if t2.Width != 1280 || t2.Height != 720 || t2.AudioBitrate != 128_000 {
		t.Fatalf("expected 1280x720/128k at 2.5Mbps, got %+v", t2)
	}

	// 1080p source at 1.2 Mbps -> 480p (even width 854x480), 96k audio
	t3 := SelectAdaptiveTarget(1920, 1080, 1_200_000, 0, 0)
	if t3.Width != 854 || t3.Height != 480 || t3.AudioBitrate != 96_000 {
		t.Fatalf("expected 854x480/96k at 1.2Mbps, got %+v", t3)
	}

	// 1080p ultrawide (1920x800) at 500 kbps -> fits 640x360 keeping aspect ratio with even dims
	t4 := SelectAdaptiveTarget(1920, 800, 500_000, 0, 0)
	if t4.Width != 640 || t4.Height%2 != 0 || t4.Height > 360 || t4.AudioBitrate != 64_000 {
		t.Fatalf("expected aspect-fit <=640x360 with 64k audio, got %+v", t4)
	}

	// Never upscale 720p source even with 20 Mbps budget
	t5 := SelectAdaptiveTarget(1280, 720, 20_000_000, 0, 0)
	if t5.Width != 1280 || t5.Height != 720 {
		t.Fatalf("must not upscale 720p source, got %dx%d", t5.Width, t5.Height)
	}

	// Explicit dimension cap overrides bitrate resolution
	t6 := SelectAdaptiveTarget(1920, 1080, 8_000_000, 960, 540)
	if t6.Width != 960 || t6.Height != 540 {
		t.Fatalf("expected explicit 960x540 cap, got %dx%d", t6.Width, t6.Height)
	}
}

func TestBuildAdaptiveLadder(t *testing.T) {
	// 1080p 12Mbps source without client cap -> should exclude 2160p and include 1080p..360p
	ladder := BuildAdaptiveLadder(1920, 1080, 12_000_000, 0, 0, 0)
	if len(ladder) < 4 {
		t.Fatalf("expected at least 4 rungs for 1080p source, got %d: %+v", len(ladder), ladder)
	}
	for _, r := range ladder {
		if r.Height > 1080 || r.Width > 1920 {
			t.Fatalf("ladder upscaled beyond 1080p source: %+v", r)
		}
	}

	// Very low bitrate (400 kbps) falls back to a valid custom single rung
	low := BuildAdaptiveLadder(1920, 1080, 10_000_000, 400_000, 0, 0)
	if len(low) != 1 || low[0].TotalBandwidth > 450_000 || low[0].Width > 640 {
		t.Fatalf("expected single low-bitrate rung, got %+v", low)
	}

	// Efficient HEVC widescreen 1080p (1920x800 @ 3.2 Mbps) must keep 1080p rung clamped to ~3.2 Mbps.
	wide1080 := BuildAdaptiveLadder(1920, 800, 3_200_000, 0, 0, 0)
	found1080 := false
	for _, r := range wide1080 {
		if r.Width > 1920 || r.Height > 800 {
			t.Fatalf("widescreen 1080p upscaled: %+v", r)
		}
		if r.Width == 1920 && r.Height == 800 {
			found1080 = true
			if r.TotalBandwidth > 3_200_000 {
				t.Fatalf("expected 1080p rung clamped <= 3.2Mbps, got %d", r.TotalBandwidth)
			}
		}
	}
	if !found1080 {
		t.Fatalf("expected 1920x800 HEVC 3.2Mbps ladder to preserve 1080p rung, got %+v", wide1080)
	}

	// Widescreen 4K (3840x1600 @ 10 Mbps HEVC) must keep 2160p rung clamped to <= 10 Mbps without upscaling.
	wide4K := BuildAdaptiveLadder(3840, 1600, 10_000_000, 0, 0, 0)
	found4K := false
	for _, r := range wide4K {
		if r.Width > 3840 || r.Height > 1600 {
			t.Fatalf("widescreen 4K upscaled: %+v", r)
		}
		if r.Width == 3840 && r.Height == 1600 {
			found4K = true
			if r.TotalBandwidth > 10_000_000 {
				t.Fatalf("expected 4K rung clamped <= 10Mbps, got %d", r.TotalBandwidth)
			}
		}
	}
	if !found4K {
		t.Fatalf("expected 3840x1600 4K ladder to preserve 2160p rung, got %+v", wide4K)
	}
}

func TestBuildFFmpegArgsAdaptiveScaling(t *testing.T) {
	c := config.DefaultConfig()
	req := SessionRequest{
		InputPath:    "/media/movie.mkv",
		Format:       "ts",
		MaxBitrate:   1_200_000,
		SourceWidth:  1920,
		SourceHeight: 1080,
		TargetWidth:  854,
		TargetHeight: 480,
		VideoBitrate: 1_104_000,
		AudioBitrate: 96_000,
	}

	swArgs := strings.Join(BuildFFmpegArgs("/usr/bin/ffmpeg", "/tmp/out", req, c, "software"), " ")
	if !strings.Contains(swArgs, "scale=854:480:flags=bilinear,format=yuv420p") {
		t.Fatalf("expected software scale filter, got: %s", swArgs)
	}
	if !strings.Contains(swArgs, "-b:v 1104000") || !strings.Contains(swArgs, "-b:a 96k") {
		t.Fatalf("expected adaptive video/audio bitrates, got: %s", swArgs)
	}

	vaArgs := strings.Join(BuildFFmpegArgs("/usr/bin/ffmpeg", "/tmp/out", req, c, "vaapi"), " ")
	if !strings.Contains(vaArgs, "scale_vaapi=w=854:h=480:format=nv12") {
		t.Fatalf("expected scale_vaapi dimensions filter, got: %s", vaArgs)
	}
}
