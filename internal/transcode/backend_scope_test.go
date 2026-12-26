package transcode

import "testing"

// ADR-013: 硬件解码后端收敛为 QSV / VAAPI / NVENC / RKMPP，移除 V4L2 / OMX。
func TestRemovedHWBackendsFallbackToSoftware(t *testing.T) {
	for _, bk := range []string{"v4l2", "omx", "omx_decode", "unknown-hw"} {
		got := buildBackendLadder(bk, "", false, true)
		if len(got) != 1 || got[0] != "software" {
			t.Fatalf("backend %q with experimental enabled must fallback to software only, got %v", bk, got)
		}
	}
}

func TestCanonicalBackendWhitelistConfigContract(t *testing.T) {
	// software 与 auto 阶梯在非实验模式下仍可用。
	if got := buildBackendLadder("software", "", false, false); len(got) != 1 || got[0] != "software" {
		t.Fatalf("software ladder mismatch: %v", got)
	}
	for _, bk := range []string{"qsv", "nvenc", "rkmpp"} {
		if got := buildBackendLadder(bk, "", false, false); len(got) != 1 || got[0] != "software" {
			t.Fatalf("experimental backend %q must require experimental switch, got %v", bk, got)
		}
	}
}
