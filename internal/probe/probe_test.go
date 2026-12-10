package probe

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestDetectSystemAndProbeMedia(t *testing.T) {
	rep := DetectSystem(context.Background(), "ffprobe", "ffmpeg")
	if rep.OS == "" || rep.Arch == "" {
		t.Fatalf("missing os/arch in report: %+v", rep)
	}
	if rep.FFmpegFound {
		if rep.TranscodeMode != "on_demand_hls_v02" {
			t.Fatalf("unexpected transcode mode: %s", rep.TranscodeMode)
		}
	} else if rep.TranscodeMode != "disabled_ffmpeg_missing" {
		t.Fatalf("unexpected transcode mode when ffmpeg missing: %s", rep.TranscodeMode)
	}
	if len(rep.HardwareResults) != 5 {
		t.Fatalf("expected 5 hardware backend checks (QSV/VAAPI/NVENC/RKMPP/V4L2), got %d", len(rep.HardwareResults))
	}
	for _, h := range rep.HardwareResults {
		if h.UsableV01 {
			t.Fatalf("UsableV01 must remain false for historical compatibility (%s)", h.Backend)
		}
		if h.Reason == "" {
			t.Fatalf("backend %s missing reason", h.Backend)
		}
		if h.Detected && rep.FFmpegFound && !h.HEVC10BitTested {
			t.Fatalf("expected V0.2 real 1080p HEVC 10-bit probe executed on %s", h.Backend)
		}
		t.Logf("Backend %s: detected=%v usable_v02=%v hw_dec10=%v hw_enc264=%v reason=%q",
			h.Backend, h.Detected, h.UsableV02, h.HEVC10BitHWDecode, h.H264HWEncode, h.Reason)
	}

	if rep.FFmpegFound {
		bench := RunHardwareBenchmark(context.Background(), "ffmpeg", "auto", "", "veryfast")
		if !bench.Success {
			t.Fatalf("expected hardware/fallback benchmark success, got %+v", bench)
		}
		t.Logf("Benchmark auto -> backend=%s mode=%s sw_cpu=%dms hw_cpu=%dms drop=%.1f%% detail=%s",
			bench.Backend, bench.EffectiveMode, bench.SWCPUMs, bench.HWCPUMs, bench.CPUReductionPct, bench.Detail)
	}

	// Missing binary returns explicit unavailable error, does not panic.
	if _, err := ProbeMedia(context.Background(), "nonexistent-ffprobe-bin", "/tmp/does-not-exist.mp4"); err == nil {
		t.Fatalf("expected error for missing ffprobe binary")
	}

	// If ffmpeg + ffprobe exist, generate a 1s synthetic mp4 and verify ProbeMedia extracts real metadata.
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		if _, err := exec.LookPath("ffprobe"); err == nil {
			sample := t.TempDir() + "/sample.mp4"
			cmd := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=1", "-c:v", "libx264", "-t", "1", sample)
			if out, err := cmd.CombinedOutput(); err == nil {
				info, pErr := ProbeMedia(context.Background(), "ffprobe", sample)
				if pErr != nil {
					t.Fatalf("ProbeMedia failed on synthetic sample: %v", pErr)
				}
				if info.Width != 320 || info.Height != 240 || info.RuntimeTicks <= 0 {
					t.Fatalf("unexpected probe info: %+v", info)
				}
			} else {
				t.Logf("skipping synthetic mp4 probe (ffmpeg encode failed: %s)", string(out))
			}
		}
	}
}

func TestFormatQSVFailureReason(t *testing.T) {
	msg17 := "[AVHWDeviceContext @ 0x55] Error setting child device handle: -17\nDevice creation failed: -1313558101."
	reason := formatQSVFailureReason(msg17)
	if !strings.Contains(reason, "MFX_ERR_DEVICE_FAILED") || !strings.Contains(reason, "libmfx-gen") {
		t.Fatalf("expected -17 diagnostic hint, got: %s", reason)
	}
	detail := formatQSVBenchmarkDetail(msg17)
	if !strings.Contains(detail, "libmfx-gen") || !strings.Contains(detail, "VAAPI") {
		t.Fatalf("expected -17 benchmark detail hint, got: %s", detail)
	}
	other := formatQSVFailureReason("permission denied")
	if strings.Contains(other, "MFX_ERR_DEVICE_FAILED") || !strings.Contains(other, "permission denied") {
		t.Fatalf("unexpected generic QSV reason: %s", other)
	}
}

func TestFormatVAAPIAndQSVDriverInitFailure(t *testing.T) {
	ihdErr := "libva: /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so init failed\nFailed to initialise VAAPI connection: 1 (operation failed)."
	if !isVAAPIDriverInitFailure(ihdErr) {
		t.Fatalf("expected isVAAPIDriverInitFailure=true for iHD init error")
	}
	i965Err := "libva: /usr/lib/x86_64-linux-gnu/dri/i965_drv_video.so init failed\nva_openDriver() returns -1"
	if !isVAAPIDriverInitFailure(i965Err) {
		t.Fatalf("expected isVAAPIDriverInitFailure=true for i965 init error")
	}
	if isVAAPIDriverInitFailure("No usable encoding entrypoint found for profile VAProfileH264Main") {
		t.Fatalf("expected isVAAPIDriverInitFailure=false for entrypoint error")
	}

	vaReason := formatVAAPIFailureReason(ihdErr)
	if !strings.Contains(vaReason, "intel-media-va-driver") {
		t.Fatalf("expected Intel driver upgrade hint in VAAPI reason, got: %s", vaReason)
	}
	vaGeneric := formatVAAPIFailureReason("Failed to initialise VAAPI connection: -1")
	if strings.Contains(vaGeneric, "intel-media-va-driver") || !strings.Contains(vaGeneric, "/dev/dri") {
		t.Fatalf("expected generic VAAPI init hint, got: %s", vaGeneric)
	}
	amdInitReason := formatVAAPIFailureReason("libva: /usr/lib/x86_64-linux-gnu/dri/radeonsi_drv_video.so init failed\nFailed to initialise VAAPI connection: -1")
	if !strings.Contains(amdInitReason, "mesa-va-drivers") || !strings.Contains(amdInitReason, "radeonsi") {
		t.Fatalf("expected AMD Mesa init hint, got: %s", amdInitReason)
	}
	amdEntrypointReason := formatVAAPIFailureReason("No usable encoding entrypoint found for profile VAProfileH264Main")
	if !strings.Contains(amdEntrypointReason, "mesa-va-drivers-freeworld") {
		t.Fatalf("expected Mesa freeworld entrypoint hint, got: %s", amdEntrypointReason)
	}

	qsvReason := formatQSVFailureReason(ihdErr)
	if !strings.Contains(qsvReason, "intel-media-va-driver") {
		t.Fatalf("expected Intel VA-API hint in QSV reason, got: %s", qsvReason)
	}
	qsvDetail := formatQSVBenchmarkDetail(ihdErr)
	if !strings.Contains(qsvDetail, "intel-media-va-driver") {
		t.Fatalf("expected Intel VA-API hint in QSV benchmark detail, got: %s", qsvDetail)
	}

	caps := probeBackendCodecMatrix(t.Context(), "", BackendStatus{
		Backend:           "VAAPI",
		UsableV02:         false,
		TestOutputExcerpt: "Failed to initialise VAAPI connection: 1 (operation failed).",
	})
	if len(caps) != len(canonicalCodecOrder) {
		t.Fatalf("expected %d canonical codecs, got %d", len(canonicalCodecOrder), len(caps))
	}
	for _, c := range caps {
		if c.Decode || c.Encode {
			t.Fatalf("expected fast-fail empty capabilities, got %+v", c)
		}
	}
}
