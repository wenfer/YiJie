package probe

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHardwareMatrixTiersAndExtensionsD50D51D52(t *testing.T) {
	ctx := context.Background()
	rep := DetectSystem(ctx, "", "")
	if len(rep.HardwareResults) < 5 {
		t.Fatalf("expected 5 hardware matrix backends (QSV/VAAPI/NVENC/RKMPP/V4L2), got %d", len(rep.HardwareResults))
	}

	seen := map[string]BackendStatus{}
	for _, b := range rep.HardwareResults {
		seen[b.Backend] = b
		if b.Backend != "VAAPI" {
			// FR-57: unverified hardware backends MUST remain experimental and default disabled.
			if b.Tier != "experimental" || b.DefaultEnabled {
				t.Fatalf("backend %s violated FR-57 experimental gating: tier=%s default_enabled=%v", b.Backend, b.Tier, b.DefaultEnabled)
			}
		}
	}
	v4, ok := seen["V4L2"]
	if !ok || !v4.Deprecated {
		t.Fatalf("expected V4L2 entry marked deprecated (D51): %+v", v4)
	}
	if _, ok := seen["RKMPP"]; !ok {
		t.Fatalf("expected RKMPP entry in hardware matrix (D50)")
	}
	if ffPath, err := exec.LookPath("ffmpeg"); err == nil {
		if len(rep.HDRToneMapFilters) == 0 {
			t.Fatalf("expected ffmpeg tonemap filters detected (D52)")
		}
		// Exercise experimental failure fallback paths cleanly so error branches remain covered.
		for _, bk := range []string{"RKMPP", "V4L2", "NVENC", "VAAPI"} {
			st := verifyBackendReal(ctx, ffPath, BackendStatus{
				Backend:    bk,
				Tier:       "experimental",
				Detected:   true,
				DevicePath: "/dev/nonexistent-" + bk,
			}, rep.HDRToneMapFilters)
			if st.UsableV02 || st.H264HWDecode || !st.HEVC10BitTested || st.Reason == "" {
				t.Fatalf("unexpected fallback result for missing device on %s: %+v", bk, st)
			}
		}
		h264Sample := filepath.Join(t.TempDir(), "sample_1080p_h264.mp4")
		if err := generate1080pH264Sample(ctx, ffPath, h264Sample, 2); err != nil {
			t.Fatalf("generate1080pH264Sample failed: %v", err)
		}
		if fi, err := os.Stat(h264Sample); err != nil || fi.Size() == 0 {
			t.Fatalf("expected non-empty H.264 sample file, stat err=%v", err)
		}
	}
	if _, err := findAccessibleNode([]string{filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatalf("expected missing device node error")
	}
	f := filepath.Join(t.TempDir(), "devnode")
	_ = os.WriteFile(f, []byte("x"), 0o600)
	if got, err := findAccessibleNode([]string{f}); err != nil || got != f {
		t.Fatalf("expected readable node %s, got %q err=%v", f, got, err)
	}

	rkRoot := t.TempDir()
	rkVPU := filepath.Join(rkRoot, "rkvdec")
	rkDMA := filepath.Join(rkRoot, "dma_heap")
	rkMali := filepath.Join(rkRoot, "mali0")
	_ = os.WriteFile(rkVPU, []byte("x"), 0o600)
	_ = os.MkdirAll(rkDMA, 0o755)
	_ = os.WriteFile(rkMali, []byte("x"), 0o600)
	rkPrimary, rkAux, rkErr := detectRockchipNodesFrom(
		[]string{filepath.Join(rkRoot, "mpp_service"), filepath.Join(rkRoot, "mpp-service"), rkVPU},
		[]string{filepath.Join(rkRoot, "rga"), rkDMA, rkMali},
	)
	if rkErr != nil || rkPrimary != rkVPU {
		t.Fatalf("expected Rockchip VPU node %s, got %q err=%v", rkVPU, rkPrimary, rkErr)
	}
	if len(rkAux) != 2 || rkAux[0] != rkDMA || rkAux[1] != rkMali {
		t.Fatalf("expected Rockchip aux [%s %s], got %v", rkDMA, rkMali, rkAux)
	}

	// Parse decode-only VAAPI vainfo output (e.g., AMD Oland UVD 3.1).
	olandCaps := parseVAInfoOutput(`
libva info: VA-API version 1.14.0
vainfo: Driver version: Mesa Gallium driver 19.2.6 for AMD OLAND
      VAProfileMPEG2Simple            :	VAEntrypointVLD
      VAProfileMPEG2Main              :	VAEntrypointVLD
      VAProfileVC1Simple              :	VAEntrypointVLD
      VAProfileH264ConstrainedBaseline:	VAEntrypointVLD
      VAProfileH264High               :	VAEntrypointVLD
`)
	capByCodec := map[string]CodecCapability{}
	for _, c := range olandCaps {
		capByCodec[c.Codec] = c
	}
	if !capByCodec["H.264"].Decode || capByCodec["H.264"].Encode || !capByCodec["MPEG-2"].Decode || !capByCodec["VC-1"].Decode || capByCodec["HEVC"].Decode {
		t.Fatalf("unexpected Oland parsed caps: %+v", capByCodec)
	}

	// Parse full Intel/AMD VAAPI vainfo output (decode + encode).
	fullCaps := parseVAInfoOutput(`
      VAProfileH264High               :	VAEntrypointVLD
      VAProfileH264High               :	VAEntrypointEncSlice
      VAProfileHEVCMain10             :	VAEntrypointVLD
      VAProfileHEVCMain10             :	VAEntrypointEncSliceLP
      VAProfileAV1Profile0            :	VAEntrypointVLD
      VAProfileAV1Profile0            :	VAEntrypointEncSlice
`)
	fullMap := map[string]CodecCapability{}
	for _, c := range fullCaps {
		fullMap[c.Codec] = c
	}
	if !fullMap["H.264"].Decode || !fullMap["H.264"].Encode || !fullMap["HEVC 10-bit"].Decode || !fullMap["HEVC 10-bit"].Encode || !fullMap["AV1"].Decode || !fullMap["AV1"].Encode {
		t.Fatalf("unexpected full parsed caps: %+v", fullMap)
	}

	// ProbeHardwareTarget gracefully reports missing device node with full 8-codec empty table.
	missingTarget := ProbeHardwareTarget(ctx, "", "vaapi", "/dev/dri/renderD999")
	if missingTarget.Detected || missingTarget.UsableV02 || len(missingTarget.CodecCapabilities) != len(canonicalCodecOrder) {
		t.Fatalf("unexpected missing target probe result: %+v", missingTarget)
	}

	// Candidate discovery: Kirin 990 (hisi-drm + /dev/hi_vdec) exposes ONLY omx:/dev/hi_vdec (no bogus VAAPI/QSV).
	kirinDev := filepath.Join(t.TempDir(), "dev")
	kirinDRM := filepath.Join(t.TempDir(), "drm")
	_ = os.MkdirAll(filepath.Join(kirinDev, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(kirinDev, "dri", "renderD128"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(kirinDev, "hi_vdec"), []byte("x"), 0o600)
	_ = os.MkdirAll(filepath.Join(kirinDRM, "renderD128", "device"), 0o755)
	_ = os.WriteFile(filepath.Join(kirinDRM, "renderD128", "device", "uevent"), []byte("DRIVER=hisi-drm\nMODALIAS=platform:hisi-drm\n"), 0o644)
	kirinCands := discoverHardwareCandidatesFrom(ctx, kirinDev, kirinDRM)
	if len(kirinCands) != 1 || kirinCands[0].Backend != "omx" || kirinCands[0].DevicePath != filepath.Join(kirinDev, "hi_vdec") {
		t.Fatalf("expected only omx candidate on Kirin hisi-drm host, got %+v", kirinCands)
	}

	// Candidate discovery: AMD Oland exposes only vaapi (no QSV).
	amdDev := filepath.Join(t.TempDir(), "dev")
	amdDRM := filepath.Join(t.TempDir(), "drm")
	_ = os.MkdirAll(filepath.Join(amdDev, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(amdDev, "dri", "renderD128"), []byte("x"), 0o600)
	_ = os.MkdirAll(filepath.Join(amdDRM, "renderD128", "device"), 0o755)
	_ = os.WriteFile(filepath.Join(amdDRM, "renderD128", "device", "vendor"), []byte("0x1002\n"), 0o644)
	_ = os.WriteFile(filepath.Join(amdDRM, "renderD128", "device", "uevent"), []byte("DRIVER=amdgpu\nPCI_ID=1002:6611\n"), 0o644)
	amdCands := discoverHardwareCandidatesFrom(ctx, amdDev, amdDRM)
	if len(amdCands) != 1 || amdCands[0].Backend != "vaapi" {
		t.Fatalf("expected only vaapi candidate on AMD host, got %+v", amdCands)
	}

	// Candidate discovery: AMD Ryzen APU (1002:15bf) includes resolved Radeon 780M/760M label.
	apuDev := filepath.Join(t.TempDir(), "dev")
	apuDRM := filepath.Join(t.TempDir(), "drm")
	_ = os.MkdirAll(filepath.Join(apuDev, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(apuDev, "dri", "renderD128"), []byte("x"), 0o600)
	_ = os.MkdirAll(filepath.Join(apuDRM, "renderD128", "device"), 0o755)
	_ = os.WriteFile(filepath.Join(apuDRM, "renderD128", "device", "vendor"), []byte("0x1002\n"), 0o644)
	_ = os.WriteFile(filepath.Join(apuDRM, "renderD128", "device", "device"), []byte("0x15bf\n"), 0o644)
	_ = os.WriteFile(filepath.Join(apuDRM, "renderD128", "device", "uevent"), []byte("DRIVER=amdgpu\nPCI_ID=1002:15bf\n"), 0o644)
	apuCands := discoverHardwareCandidatesFrom(ctx, apuDev, apuDRM)
	if len(apuCands) != 1 || !strings.Contains(apuCands[0].Label, "AMD Radeon 780M/760M") {
		t.Fatalf("expected AMD Radeon 780M/760M label, got %+v", apuCands)
	}

	// Candidate discovery: Intel exposes vaapi + qsv.
	intelDev := filepath.Join(t.TempDir(), "dev")
	intelDRM := filepath.Join(t.TempDir(), "drm")
	_ = os.MkdirAll(filepath.Join(intelDev, "dri"), 0o755)
	_ = os.WriteFile(filepath.Join(intelDev, "dri", "renderD128"), []byte("x"), 0o600)
	_ = os.MkdirAll(filepath.Join(intelDRM, "renderD128", "device"), 0o755)
	_ = os.WriteFile(filepath.Join(intelDRM, "renderD128", "device", "vendor"), []byte("0x8086\n"), 0o644)
	_ = os.WriteFile(filepath.Join(intelDRM, "renderD128", "device", "uevent"), []byte("DRIVER=i915\nPCI_ID=8086:9A49\n"), 0o644)
	intelCands := discoverHardwareCandidatesFrom(ctx, intelDev, intelDRM)
	if len(intelCands) != 2 || intelCands[0].Backend != "vaapi" || intelCands[1].Backend != "qsv" {
		t.Fatalf("expected vaapi + qsv candidates on Intel host, got %+v", intelCands)
	}
}
