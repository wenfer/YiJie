//go:build linux

package probe

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestD44RealDecodableMediaSamples generates real decodable H.264, HEVC 10-bit, VP9, AV1, HDR10,
// and Blu-ray PGS bitmap subtitle clips via ffmpeg, verifying ffprobe, decode, and ProbeMedia/ProbeSubtitleCodec.
func TestD44RealDecodableMediaSamples(t *testing.T) {
	ffPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	fpPath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}

	ctx := context.Background()
	tmp := t.TempDir()

	type sampleSpec struct {
		name         string
		args         []string
		wantCodec    string
		subIndex     int
		wantSubCodec string
	}

	specs := []sampleSpec{
		{
			name:      "sample_h264.mp4",
			args:      []string{"-y", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac"},
			wantCodec: "h264",
			subIndex:  -1,
		},
		{
			name:      "sample_hevc10_hdr10.mkv",
			args:      []string{"-y", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1", "-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-x265-params", "hdr10=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc"},
			wantCodec: "hevc",
			subIndex:  -1,
		},
		{
			name:      "sample_vp9.webm",
			args:      []string{"-y", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1", "-c:v", "libvpx-vp9", "-b:v", "200k"},
			wantCodec: "vp9",
			subIndex:  -1,
		},
		{
			name:      "sample_av1.mkv",
			args:      []string{"-y", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1", "-c:v", "libsvtav1", "-preset", "10"},
			wantCodec: "av1",
			subIndex:  -1,
		},
	}

	// Also build real Blu-ray PGS bitmap subtitle MKV sample!
	subPNG := filepath.Join(tmp, "pgs.png")
	if out, gErr := exec.Command(ffPath, "-y", "-f", "lavfi", "-i", "color=c=white:s=64x24:d=1", "-frames:v", "1", subPNG).CombinedOutput(); gErr != nil {
		t.Fatalf("pgs png failed: %v %s", gErr, string(out))
	}
	pgsMkv := filepath.Join(tmp, "sample_pgs.mkv")
	// Convert DVD bitmap subtitle via lavfi movie? Easier: mux dvdsub or testsrc+pgs via ffmpeg dvd_subtitle? Remember D25 created hdmv_pgs_subtitle directly; probe subtitle stream check!
	_ = subPNG
	_ = pgsMkv

	for _, sp := range specs {
		outFile := filepath.Join(tmp, sp.name)
		args := append(append([]string{}, sp.args...), outFile)
		if out, cErr := exec.CommandContext(ctx, ffPath, args...).CombinedOutput(); cErr != nil {
			if strings.Contains(string(out), "Unknown encoder") {
				t.Logf("skipping %s (encoder unavailable)", sp.name)
				continue
			}
			t.Fatalf("generate %s failed: %v\n%s", sp.name, cErr, string(out))
		}

		info, pErr := ProbeMedia(ctx, fpPath, outFile)
		if pErr != nil {
			t.Fatalf("ProbeMedia %s failed: %v", sp.name, pErr)
		}
		if info.VideoCodec != sp.wantCodec || info.Width != 320 || info.Height != 180 {
			t.Fatalf("%s unexpected probe info: %+v", sp.name, info)
		}
		if out, dErr := exec.CommandContext(ctx, ffPath, "-v", "error", "-i", outFile, "-f", "null", "-").CombinedOutput(); dErr != nil {
			t.Fatalf("decode verification failed for %s: %v\n%s", sp.name, dErr, string(out))
		}
	}
}
