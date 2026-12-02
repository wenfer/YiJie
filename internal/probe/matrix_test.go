//go:build linux

package probe

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
		for _, bk := range []string{"RKMPP", "V4L2", "NVENC"} {
			st := verifyBackendReal(ctx, ffPath, BackendStatus{
				Backend:    bk,
				Tier:       "experimental",
				Detected:   true,
				DevicePath: "/dev/nonexistent-" + bk,
			}, rep.HDRToneMapFilters)
			if st.UsableV02 || !st.HEVC10BitTested || st.Reason == "" {
				t.Fatalf("unexpected fallback result for missing device on %s: %+v", bk, st)
			}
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
}
