package probe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGPUMonitorNoDevices(t *testing.T) {
	tmp := t.TempDir()
	m := &GPUMonitor{
		sysfsDRMRoot:     filepath.Join(tmp, "drm"),
		sysfsDevfreqRoot: filepath.Join(tmp, "devfreq"),
		procRoot:         filepath.Join(tmp, "proc"),
		devRoot:          filepath.Join(tmp, "dev"),
		nvidiaSMIFn:      func(context.Context) (string, error) { return "", nil },
		nowFn:            func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		prevFdClients:    make(map[string]drmFdSample),
	}
	snap := m.Snapshot(context.Background(), nil)
	if snap.Supported || len(snap.GPUs) != 0 {
		t.Fatalf("expected Supported=false with no GPUs, got %+v", snap)
	}
}

func TestParseNvidiaSMICSV(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "nvidia0"), []byte{}, 0o644)

	csvText := "0, NVIDIA GeForce RTX 4060, 42, 68, 15, 1240, 8192, 52, 18.4\n" +
		"1, NVIDIA T4, 12, [N/A], [Not Supported], 512, 16384, 48, [N/A]\n"

	gpus := parseNvidiaSMICSV(csvText, tmp)
	if len(gpus) != 2 {
		t.Fatalf("expected 2 NVIDIA GPUs, got %d", len(gpus))
	}
	if gpus[0].Name != "NVIDIA GeForce RTX 4060" || gpus[0].DevicePath != filepath.Join(tmp, "nvidia0") {
		t.Fatalf("unexpected GPU[0]: %+v", gpus[0])
	}
	if gpus[0].GPUUtilPct == nil || *gpus[0].GPUUtilPct != 42 || gpus[0].VideoUtilPct == nil || *gpus[0].VideoUtilPct != 68 {
		t.Fatalf("expected gpu=42 video=max(68,15)=68, got %+v", gpus[0])
	}
	if gpus[0].MemoryUsedMB == nil || *gpus[0].MemoryUsedMB != 1240 || gpus[0].MemoryTotalMB == nil || *gpus[0].MemoryTotalMB != 8192 {
		t.Fatalf("unexpected memory on GPU[0]: %+v", gpus[0])
	}
	if gpus[1].VideoUtilPct != nil || gpus[1].PowerW != nil {
		t.Fatalf("expected [N/A] fields to remain nil, got %+v", gpus[1])
	}
}

func TestGPUMonitorAMDSysfs(t *testing.T) {
	tmp := t.TempDir()
	cardDev := filepath.Join(tmp, "drm", "card0", "device")
	_ = os.MkdirAll(filepath.Join(cardDev, "drm", "renderD128"), 0o755)
	_ = os.MkdirAll(filepath.Join(cardDev, "hwmon", "hwmon0"), 0o755)
	_ = os.WriteFile(filepath.Join(cardDev, "vendor"), []byte("0x1002\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "product_name"), []byte("AMD Radeon RX 7800 XT\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "gpu_busy_percent"), []byte("57\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "mem_info_vram_used"), []byte("2147483648\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "mem_info_vram_total"), []byte("17179869184\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "hwmon", "hwmon0", "temp1_input"), []byte("54200\n"), 0o644)

	m := &GPUMonitor{
		sysfsDRMRoot:  filepath.Join(tmp, "drm"),
		devRoot:       filepath.Join(tmp, "dev"),
		nvidiaSMIFn:   func(context.Context) (string, error) { return "", nil },
		nowFn:         func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		prevFdClients: make(map[string]drmFdSample),
	}
	snap := m.Snapshot(context.Background(), nil)
	if !snap.Supported || len(snap.GPUs) != 1 {
		t.Fatalf("expected 1 AMD GPU, got %+v", snap)
	}
	g := snap.GPUs[0]
	if g.Vendor != "amd" || g.Name != "AMD Radeon RX 7800 XT" || g.DevicePath != filepath.Join(tmp, "dev", "dri", "renderD128") {
		t.Fatalf("unexpected AMD metadata: %+v", g)
	}
	if g.GPUUtilPct == nil || *g.GPUUtilPct != 57 || g.MemoryUsedMB == nil || *g.MemoryUsedMB != 2048 || g.TempC == nil || *g.TempC != 54.2 {
		t.Fatalf("unexpected AMD metrics: %+v", g)
	}
}

func TestGPUMonitorIntelFdInfoDeltaAndCache(t *testing.T) {
	tmp := t.TempDir()
	cardDir := filepath.Join(tmp, "drm", "card0")
	devDir := filepath.Join(cardDir, "device")
	_ = os.MkdirAll(filepath.Join(devDir, "drm", "renderD128"), 0o755)
	_ = os.MkdirAll(filepath.Join(cardDir, "device", "hwmon", "hwmon1"), 0o755)
	_ = os.WriteFile(filepath.Join(devDir, "vendor"), []byte("0x8086\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDir, "gt_act_freq_mhz"), []byte("850\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDir, "gt_max_freq_mhz"), []byte("1300\n"), 0o644)
	_ = os.WriteFile(filepath.Join(devDir, "hwmon", "hwmon1", "temp1_input"), []byte("49000\n"), 0o644)

	fdDir := filepath.Join(tmp, "proc", "4242", "fdinfo")
	_ = os.MkdirAll(fdDir, 0o755)
	// Write two fds sharing the same drm-client-id (7) to verify deduplication.
	fdPayload1 := "pos:\t0\ndrm-driver:\ti915\ndrm-client-id:\t7\ndrm-engine-render:\t0 ns\ndrm-engine-video:\t1000000000 ns\n"
	_ = os.WriteFile(filepath.Join(fdDir, "10"), []byte(fdPayload1), 0o644)
	_ = os.WriteFile(filepath.Join(fdDir, "11"), []byte(fdPayload1), 0o644)

	curNow := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := &GPUMonitor{
		sysfsDRMRoot:  filepath.Join(tmp, "drm"),
		procRoot:      filepath.Join(tmp, "proc"),
		devRoot:       filepath.Join(tmp, "dev"),
		nvidiaSMIFn:   func(context.Context) (string, error) { return "", nil },
		nowFn:         func() time.Time { return curNow },
		prevFdClients: make(map[string]drmFdSample),
	}

	// Sample 1: establishes baseline -> VideoUtilPct = 0.
	s1 := m.Snapshot(context.Background(), []int{4242})
	if !s1.Supported || len(s1.GPUs) != 1 || s1.GPUs[0].VideoUtilPct == nil || *s1.GPUs[0].VideoUtilPct != 0 {
		t.Fatalf("expected baseline 0%% video util, got %+v", s1)
	}
	if s1.GPUs[0].FreqMHz == nil || *s1.GPUs[0].FreqMHz != 850 || s1.GPUs[0].FreqMaxMHz == nil || *s1.GPUs[0].FreqMaxMHz != 1300 {
		t.Fatalf("unexpected Intel frequencies: %+v", s1.GPUs[0])
	}

	// Within 1.5s cache window -> returns cached snapshot even if fdinfo changes.
	curNow = curNow.Add(500 * time.Millisecond)
	fdPayload2 := "pos:\t0\ndrm-driver:\ti915\ndrm-client-id:\t7\ndrm-engine-render:\t0 ns\ndrm-engine-video:\t2000000000 ns\n"
	_ = os.WriteFile(filepath.Join(fdDir, "10"), []byte(fdPayload2), 0o644)
	_ = os.WriteFile(filepath.Join(fdDir, "11"), []byte(fdPayload2), 0o644)
	sCached := m.Snapshot(context.Background(), []int{4242})
	if *sCached.GPUs[0].VideoUtilPct != 0 {
		t.Fatalf("expected cached 0%% within 1.5s TTL, got %v", *sCached.GPUs[0].VideoUtilPct)
	}

	// Advance +2s (total 2.5s elapsed since Sample 1 baseline): +1s video time over 2.5s = 40%.
	curNow = curNow.Add(2000 * time.Millisecond)
	s2 := m.Snapshot(context.Background(), []int{4242})
	if s2.GPUs[0].VideoUtilPct == nil || *s2.GPUs[0].VideoUtilPct != 40 {
		t.Fatalf("expected deduplicated 40%% video util over 2.5s, got %+v", s2.GPUs[0].VideoUtilPct)
	}

	// Idle (no active PIDs) after cache expiry -> 0%.
	curNow = curNow.Add(2 * time.Second)
	s3 := m.Snapshot(context.Background(), nil)
	if s3.GPUs[0].VideoUtilPct == nil || *s3.GPUs[0].VideoUtilPct != 0 {
		t.Fatalf("expected 0%% when idle, got %+v", s3.GPUs[0].VideoUtilPct)
	}
}

func TestGPUMonitorRockchip(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, "dev"), 0o755)
	_ = os.WriteFile(filepath.Join(tmp, "dev", "mpp_service"), []byte{}, 0o644)
	dfDir := filepath.Join(tmp, "devfreq", "fdba0000.rkvdec")
	_ = os.MkdirAll(dfDir, 0o755)
	_ = os.WriteFile(filepath.Join(dfDir, "load"), []byte("35@600000000Hz\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dfDir, "cur_freq"), []byte("600000000\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dfDir, "max_freq"), []byte("800000000\n"), 0o644)

	m := &GPUMonitor{
		sysfsDevfreqRoot: filepath.Join(tmp, "devfreq"),
		devRoot:          filepath.Join(tmp, "dev"),
		nvidiaSMIFn:      func(context.Context) (string, error) { return "", nil },
		nowFn:            func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		prevFdClients:    make(map[string]drmFdSample),
	}
	snap := m.Snapshot(context.Background(), nil)
	if !snap.Supported || len(snap.GPUs) != 1 {
		t.Fatalf("expected 1 Rockchip device, got %+v", snap)
	}
	g := snap.GPUs[0]
	if g.Vendor != "rockchip" || g.VideoUtilPct == nil || *g.VideoUtilPct != 35 || g.FreqMHz == nil || *g.FreqMHz != 600 {
		t.Fatalf("unexpected Rockchip metrics: %+v", g)
	}
}

func TestGPUMonitorAMDAPUSysfsAndFdInfo(t *testing.T) {
	tmp := t.TempDir()
	cardDev := filepath.Join(tmp, "drm", "card0", "device")
	_ = os.MkdirAll(filepath.Join(cardDev, "drm", "renderD128"), 0o755)
	_ = os.MkdirAll(filepath.Join(cardDev, "hwmon", "hwmon0"), 0o755)
	_ = os.WriteFile(filepath.Join(cardDev, "vendor"), []byte("0x1002\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "device"), []byte("0x15bf\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "mem_info_gtt_used"), []byte("536870912\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "mem_info_gtt_total"), []byte("4294967296\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "pp_dpm_sclk"), []byte("0: 400Mhz\n1: 1600Mhz *\n2: 2700Mhz\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "hwmon", "hwmon0", "temp1_input"), []byte("48500\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cardDev, "hwmon", "hwmon0", "power1_average"), []byte("15400000\n"), 0o644)

	fdDir := filepath.Join(tmp, "proc", "5150", "fdinfo")
	_ = os.MkdirAll(fdDir, 0o755)
	fd1 := "pos:\t0\ndrm-driver:\tamdgpu\ndrm-client-id:\t9\ndrm-engine-gfx:\t0 ns\ndrm-engine-dec:\t1000000000 ns\ndrm-engine-enc:\t500000000 ns\n"
	_ = os.WriteFile(filepath.Join(fdDir, "12"), []byte(fd1), 0o644)

	curNow := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	m := &GPUMonitor{
		sysfsDRMRoot:  filepath.Join(tmp, "drm"),
		procRoot:      filepath.Join(tmp, "proc"),
		devRoot:       filepath.Join(tmp, "dev"),
		nvidiaSMIFn:   func(context.Context) (string, error) { return "", nil },
		nowFn:         func() time.Time { return curNow },
		prevFdClients: make(map[string]drmFdSample),
	}

	// Sample 1: baseline + static APU sysfs (PCI model name, GTT, pp_dpm_sclk, power).
	s1 := m.Snapshot(context.Background(), []int{5150})
	if !s1.Supported || len(s1.GPUs) != 1 {
		t.Fatalf("expected 1 AMD APU, got %+v", s1)
	}
	g1 := s1.GPUs[0]
	if g1.Name != "AMD Radeon 780M/760M" {
		t.Fatalf("expected Radeon 780M/760M name, got %q", g1.Name)
	}
	if g1.MemoryUsedMB == nil || *g1.MemoryUsedMB != 512 || g1.MemoryTotalMB == nil || *g1.MemoryTotalMB != 4096 {
		t.Fatalf("expected GTT fallback 512/4096 MB, got %+v / %+v", g1.MemoryUsedMB, g1.MemoryTotalMB)
	}
	if g1.FreqMHz == nil || *g1.FreqMHz != 1600 || g1.FreqMaxMHz == nil || *g1.FreqMaxMHz != 2700 {
		t.Fatalf("expected Freq 1600/2700 MHz, got %+v / %+v", g1.FreqMHz, g1.FreqMaxMHz)
	}
	if g1.PowerW == nil || *g1.PowerW != 15.4 {
		t.Fatalf("expected PowerW 15.4, got %+v", g1.PowerW)
	}

	// Sample 2 (+2s): dec +600ms => 30%, enc +300ms => 15%, video=max(30,15)=30%.
	curNow = curNow.Add(2 * time.Second)
	fd2 := "pos:\t0\ndrm-driver:\tamdgpu\ndrm-client-id:\t9\ndrm-engine-gfx:\t200000000 ns\ndrm-engine-dec:\t1600000000 ns\ndrm-engine-enc:\t800000000 ns\n"
	_ = os.WriteFile(filepath.Join(fdDir, "12"), []byte(fd2), 0o644)

	s2 := m.Snapshot(context.Background(), []int{5150})
	g2 := s2.GPUs[0]
	if g2.DecoderUtilPct == nil || *g2.DecoderUtilPct != 30 {
		t.Fatalf("expected DecoderUtilPct=30, got %+v", g2.DecoderUtilPct)
	}
	if g2.EncoderUtilPct == nil || *g2.EncoderUtilPct != 15 {
		t.Fatalf("expected EncoderUtilPct=15, got %+v", g2.EncoderUtilPct)
	}
	if g2.VideoUtilPct == nil || *g2.VideoUtilPct != 30 {
		t.Fatalf("expected VideoUtilPct=30, got %+v", g2.VideoUtilPct)
	}
	if g2.GPUUtilPct == nil || *g2.GPUUtilPct != 10 {
		t.Fatalf("expected GPUUtilPct=10 from drm-engine-gfx, got %+v", g2.GPUUtilPct)
	}
}
