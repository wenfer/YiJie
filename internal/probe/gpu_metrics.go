package probe

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const gpuSnapshotCacheTTL = 1500 * time.Millisecond

// GPUMetric describes real-time utilization and health metrics for a single GPU device.
type GPUMetric struct {
	ID             string   `json:"id"`
	Vendor         string   `json:"vendor"` // "nvidia" | "amd" | "intel" | "rockchip"
	Name           string   `json:"name"`
	DevicePath     string   `json:"device_path,omitempty"`
	GPUUtilPct     *float64 `json:"gpu_util_pct,omitempty"`
	VideoUtilPct   *float64 `json:"video_util_pct,omitempty"`
	EncoderUtilPct *float64 `json:"encoder_util_pct,omitempty"`
	DecoderUtilPct *float64 `json:"decoder_util_pct,omitempty"`
	MemoryUsedMB   *int64   `json:"memory_used_mb,omitempty"`
	MemoryTotalMB  *int64   `json:"memory_total_mb,omitempty"`
	TempC          *float64 `json:"temp_c,omitempty"`
	FreqMHz        *int     `json:"freq_mhz,omitempty"`
	FreqMaxMHz     *int     `json:"freq_max_mhz,omitempty"`
	PowerW         *float64 `json:"power_w,omitempty"`
}

// GPUSnapshot is returned by GET /api/v1/system/gpu.
type GPUSnapshot struct {
	Supported bool        `json:"supported"`
	UpdatedAt string      `json:"updated_at"`
	GPUs      []GPUMetric `json:"gpus"`
}

type drmFdSample struct {
	driver   string // "intel" | "amd"
	videoNs  int64
	decodeNs int64
	encodeNs int64
	renderNs int64
}

type drmVendorEngineUtil struct {
	videoPct  *float64
	decodePct *float64
	encodePct *float64
	renderPct *float64
}

// GPUMonitor samples non-privileged GPU metrics across NVIDIA, AMD, Intel, and Rockchip devices.
type GPUMonitor struct {
	mu               sync.Mutex
	sysfsDRMRoot     string
	sysfsDevfreqRoot string
	procRoot         string
	devRoot          string
	nvidiaSMIFn      func(context.Context) (string, error)
	nowFn            func() time.Time

	lastAt        time.Time
	lastSnapshot  GPUSnapshot
	prevFdTime    time.Time
	prevFdClients map[string]drmFdSample
}

// NewGPUMonitor creates a default GPUMonitor reading standard Linux/NVIDIA endpoints.
func NewGPUMonitor() *GPUMonitor {
	return &GPUMonitor{
		sysfsDRMRoot:     "/sys/class/drm",
		sysfsDevfreqRoot: "/sys/class/devfreq",
		procRoot:         "/proc",
		devRoot:          "/dev",
		nowFn:            time.Now,
		prevFdClients:    make(map[string]drmFdSample),
	}
}

// Snapshot collects current GPU load metrics with a 1.5s cache window.
func (m *GPUMonitor) Snapshot(ctx context.Context, activeFFmpegPIDs []int) GPUSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.nowLocked()
	if !m.lastAt.IsZero() && now.Sub(m.lastAt) < gpuSnapshotCacheTTL {
		return m.lastSnapshot
	}

	var gpus []GPUMetric

	// 1. NVIDIA GPUs via nvidia-smi.
	if nvGPUs := m.collectNvidiaLocked(ctx); len(nvGPUs) > 0 {
		gpus = append(gpus, nvGPUs...)
	}

	// 2. DRM sysfs cards (AMD & Intel).
	drmGPUs := m.collectDRMCardsLocked(now, activeFFmpegPIDs)
	if len(drmGPUs) > 0 {
		gpus = append(gpus, drmGPUs...)
	}

	// 3. Rockchip MPP / VPU if present.
	if rk := m.collectRockchipLocked(); rk != nil {
		gpus = append(gpus, *rk)
	}

	// 4. ARM Mali devfreq fallback when no DRM/Rockchip metrics were collected.
	if len(gpus) == 0 {
		if mali := m.collectMaliDevfreqLocked(); mali != nil {
			gpus = append(gpus, *mali)
		}
	}

	sort.Slice(gpus, func(i, j int) bool {
		return gpus[i].ID < gpus[j].ID
	})
	if gpus == nil {
		gpus = []GPUMetric{}
	}

	snap := GPUSnapshot{
		Supported: len(gpus) > 0,
		UpdatedAt: now.UTC().Format(time.RFC3339),
		GPUs:      gpus,
	}
	m.lastAt = now
	m.lastSnapshot = snap
	return snap
}

func (m *GPUMonitor) nowLocked() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *GPUMonitor) collectNvidiaLocked(ctx context.Context) []GPUMetric {
	var rawCSV string
	var err error
	if m.nvidiaSMIFn != nil {
		rawCSV, err = m.nvidiaSMIFn(ctx)
	} else {
		bin := ""
		if p, lErr := exec.LookPath("nvidia-smi"); lErr == nil {
			bin = p
		} else if _, sErr := os.Stat("/usr/bin/nvidia-smi"); sErr == nil {
			bin = "/usr/bin/nvidia-smi"
		}
		if bin == "" {
			return nil
		}
		cCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		out, cErr := exec.CommandContext(
			cCtx, bin,
			"--query-gpu=index,name,utilization.gpu,utilization.encoder,utilization.decoder,memory.used,memory.total,temperature.gpu,power.draw",
			"--format=csv,noheader,nounits",
		).Output()
		if cErr != nil {
			return nil
		}
		rawCSV = string(out)
	}
	if err != nil || strings.TrimSpace(rawCSV) == "" {
		return nil
	}
	return parseNvidiaSMICSV(rawCSV, m.devRoot)
}

func parseNvidiaSMICSV(rawCSV, devRoot string) []GPUMetric {
	r := csv.NewReader(strings.NewReader(rawCSV))
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil
	}

	var out []GPUMetric
	for _, row := range rows {
		if len(row) < 9 {
			continue
		}
		idx := strings.TrimSpace(row[0])
		name := strings.TrimSpace(row[1])
		if name == "" {
			name = "NVIDIA GPU"
		}
		gpu := GPUMetric{
			ID:     "nvidia:" + idx,
			Vendor: "nvidia",
			Name:   name,
		}
		if idx != "" && devRoot != "" {
			devNode := filepath.Join(devRoot, "nvidia"+idx)
			if _, sErr := os.Stat(devNode); sErr == nil {
				gpu.DevicePath = devNode
			}
		}
		gpu.GPUUtilPct = parseOptionalFloat(row[2])
		gpu.EncoderUtilPct = parseOptionalFloat(row[3])
		gpu.DecoderUtilPct = parseOptionalFloat(row[4])
		if gpu.EncoderUtilPct != nil || gpu.DecoderUtilPct != nil {
			maxV := 0.0
			if gpu.EncoderUtilPct != nil && *gpu.EncoderUtilPct > maxV {
				maxV = *gpu.EncoderUtilPct
			}
			if gpu.DecoderUtilPct != nil && *gpu.DecoderUtilPct > maxV {
				maxV = *gpu.DecoderUtilPct
			}
			gpu.VideoUtilPct = floatPtr(maxV)
		}
		gpu.MemoryUsedMB = parseOptionalInt64(row[5])
		gpu.MemoryTotalMB = parseOptionalInt64(row[6])
		gpu.TempC = parseOptionalFloat(row[7])
		gpu.PowerW = parseOptionalFloat(row[8])
		out = append(out, gpu)
	}
	return out
}

func (m *GPUMonitor) collectDRMCardsLocked(now time.Time, activePIDs []int) []GPUMetric {
	if m.sysfsDRMRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(m.sysfsDRMRoot)
	if err != nil {
		return nil
	}

	var cardNames []string
	for _, ent := range entries {
		if isDRMCardName(ent.Name()) {
			cardNames = append(cardNames, ent.Name())
		}
	}
	sort.Strings(cardNames)

	var amdCards, intelCards []string
	for _, card := range cardNames {
		vendor := strings.ToLower(readTrimmedFile(filepath.Join(m.sysfsDRMRoot, card, "device", "vendor")))
		switch vendor {
		case "0x1002":
			amdCards = append(amdCards, card)
		case "0x8086":
			intelCards = append(intelCards, card)
		}
	}

	var intelUtil, amdUtil drmVendorEngineUtil
	if len(intelCards) > 0 || len(amdCards) > 0 {
		intelUtil, amdUtil = m.sampleDRMEngineUtilLocked(now, activePIDs, len(intelCards) > 0, len(amdCards) > 0)
	}

	var out []GPUMetric
	for _, card := range amdCards {
		if g := m.readAMDCard(card, len(amdCards) > 1, amdUtil, len(activePIDs) > 0); g != nil {
			out = append(out, *g)
		}
	}

	for _, card := range intelCards {
		if g := m.readIntelCard(card, len(intelCards) > 1, intelUtil.videoPct, intelUtil.renderPct); g != nil {
			out = append(out, *g)
		}
	}
	return out
}

func (m *GPUMonitor) readAMDCard(card string, multi bool, util drmVendorEngineUtil, hasActivePIDs bool) *GPUMetric {
	cardDir := filepath.Join(m.sysfsDRMRoot, card)
	devDir := filepath.Join(cardDir, "device")

	fallbackName := "AMD GPU"
	if model := lookupAMDPCIModelName(readTrimmedFile(filepath.Join(devDir, "device"))); model != "" {
		fallbackName = model
	}

	g := &GPUMetric{
		ID:           "amd:" + card,
		Vendor:       "amd",
		Name:         resolveDRMCardName(devDir, fallbackName, card, multi),
		DevicePath:   resolveRenderNodePath(devDir, m.devRoot),
		VideoUtilPct: util.videoPct,
	}
	if util.decodePct != nil && (*util.decodePct > 0 || hasActivePIDs) {
		g.DecoderUtilPct = util.decodePct
	}
	if util.encodePct != nil && (*util.encodePct > 0 || hasActivePIDs) {
		g.EncoderUtilPct = util.encodePct
	}

	if v := parseOptionalFloat(readTrimmedFile(filepath.Join(devDir, "gpu_busy_percent"))); v != nil {
		clamped := clampPct(*v)
		g.GPUUtilPct = &clamped
	} else if util.renderPct != nil && *util.renderPct > 0 {
		g.GPUUtilPct = util.renderPct
	}

	usedB := parseOptionalInt64(readTrimmedFile(filepath.Join(devDir, "mem_info_vram_used")))
	totalB := parseOptionalInt64(readTrimmedFile(filepath.Join(devDir, "mem_info_vram_total")))
	if totalB == nil || *totalB <= 0 {
		usedB = parseOptionalInt64(readTrimmedFile(filepath.Join(devDir, "mem_info_gtt_used")))
		totalB = parseOptionalInt64(readTrimmedFile(filepath.Join(devDir, "mem_info_gtt_total")))
	}
	if usedB != nil && totalB != nil && *totalB > 0 {
		usedMB := *usedB / (1024 * 1024)
		totalMB := *totalB / (1024 * 1024)
		g.MemoryUsedMB = &usedMB
		g.MemoryTotalMB = &totalMB
	}

	hwmonDir := filepath.Join(devDir, "hwmon")
	g.TempC = readHwmonTempC(hwmonDir)
	g.FreqMHz, g.FreqMaxMHz = parseAMDPPDPMFreqMHz(readTrimmedFile(filepath.Join(devDir, "pp_dpm_sclk")))
	if g.FreqMHz == nil {
		g.FreqMHz = readHwmonFreqMHz(hwmonDir)
	}
	g.PowerW = readHwmonPowerW(hwmonDir)

	if g.GPUUtilPct == nil && g.VideoUtilPct == nil && g.MemoryTotalMB == nil && g.TempC == nil && g.FreqMHz == nil && g.PowerW == nil && g.DevicePath == "" {
		return nil
	}
	return g
}

func (m *GPUMonitor) readIntelCard(card string, multi bool, videoPct, renderPct *float64) *GPUMetric {
	cardDir := filepath.Join(m.sysfsDRMRoot, card)
	devDir := filepath.Join(cardDir, "device")

	g := &GPUMetric{
		ID:           "intel:" + card,
		Vendor:       "intel",
		Name:         resolveDRMCardName(devDir, "Intel GPU", card, multi),
		DevicePath:   resolveRenderNodePath(devDir, m.devRoot),
		VideoUtilPct: videoPct,
	}
	if renderPct != nil && *renderPct > 0 {
		g.GPUUtilPct = renderPct
	}

	g.FreqMHz = firstPositiveIntPtr(
		readTrimmedFile(filepath.Join(cardDir, "gt_act_freq_mhz")),
		readTrimmedFile(filepath.Join(cardDir, "gt", "gt0", "rps_act_freq_mhz")),
		readTrimmedFile(filepath.Join(cardDir, "rps_act_freq_mhz")),
	)
	g.FreqMaxMHz = firstPositiveIntPtr(
		readTrimmedFile(filepath.Join(cardDir, "gt_max_freq_mhz")),
		readTrimmedFile(filepath.Join(cardDir, "gt", "gt0", "rps_max_freq_mhz")),
		readTrimmedFile(filepath.Join(cardDir, "rps_max_freq_mhz")),
	)
	g.TempC = readHwmonTempC(filepath.Join(devDir, "hwmon"))

	// If neither sysfs metrics nor render node exist, skip reporting phantom card.
	if g.VideoUtilPct == nil && g.FreqMHz == nil && g.TempC == nil && g.DevicePath == "" {
		return nil
	}
	return g
}

func (m *GPUMonitor) sampleDRMEngineUtilLocked(now time.Time, activePIDs []int, wantIntel, wantAMD bool) (intelUtil, amdUtil drmVendorEngineUtil) {
	if len(activePIDs) == 0 || m.procRoot == "" {
		m.prevFdTime = time.Time{}
		clear(m.prevFdClients)
		if wantIntel {
			zero := 0.0
			intelUtil.videoPct = &zero
		}
		if wantAMD {
			zero := 0.0
			amdUtil.videoPct = &zero
		}
		return intelUtil, amdUtil
	}

	curClients := make(map[string]drmFdSample)
	for _, pid := range activePIDs {
		if pid <= 0 {
			continue
		}
		fdDir := filepath.Join(m.procRoot, strconv.Itoa(pid), "fdinfo")
		entries, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			raw, rErr := os.ReadFile(filepath.Join(fdDir, ent.Name()))
			if rErr != nil {
				continue
			}
			driver, clientID, sample, ok := parseDRMFdInfo(string(raw))
			if !ok {
				continue
			}
			vendorKey := ""
			switch driver {
			case "i915", "xe", "":
				if wantIntel {
					vendorKey = "intel"
				}
			case "amdgpu":
				if wantAMD {
					vendorKey = "amd"
				}
			}
			if vendorKey == "" {
				continue
			}
			sample.driver = vendorKey
			key := vendorKey + ":" + strconv.Itoa(pid) + ":" + clientID
			if clientID == "" {
				key = vendorKey + ":" + strconv.Itoa(pid) + ":fd:" + ent.Name()
			}
			// Deduplicate identical drm-client-id across multiple fds in the same process.
			if prev, exists := curClients[key]; exists {
				if prev.videoNs > sample.videoNs {
					sample.videoNs = prev.videoNs
				}
				if prev.decodeNs > sample.decodeNs {
					sample.decodeNs = prev.decodeNs
				}
				if prev.encodeNs > sample.encodeNs {
					sample.encodeNs = prev.encodeNs
				}
				if prev.renderNs > sample.renderNs {
					sample.renderNs = prev.renderNs
				}
			}
			curClients[key] = sample
		}
	}

	var iVideoNs, iRenderNs int64
	var aVideoNs, aDecodeNs, aEncodeNs, aRenderNs int64
	hasDelta := !m.prevFdTime.IsZero() && now.After(m.prevFdTime) && len(m.prevFdClients) > 0
	var elapsedNs float64
	if hasDelta {
		elapsedNs = float64(now.Sub(m.prevFdTime).Nanoseconds())
		if elapsedNs > 0 {
			for key, cur := range curClients {
				prev, ok := m.prevFdClients[key]
				if !ok {
					continue
				}
				switch cur.driver {
				case "intel":
					if d := cur.videoNs - prev.videoNs; d > 0 {
						iVideoNs += d
					}
					if d := cur.renderNs - prev.renderNs; d > 0 {
						iRenderNs += d
					}
				case "amd":
					if d := cur.videoNs - prev.videoNs; d > 0 {
						aVideoNs += d
					}
					if d := cur.decodeNs - prev.decodeNs; d > 0 {
						aDecodeNs += d
					}
					if d := cur.encodeNs - prev.encodeNs; d > 0 {
						aEncodeNs += d
					}
					if d := cur.renderNs - prev.renderNs; d > 0 {
						aRenderNs += d
					}
				}
			}
		} else {
			hasDelta = false
		}
	}

	if wantIntel {
		v := 0.0
		r := 0.0
		if hasDelta {
			v = clampPct(float64(iVideoNs) * 100.0 / elapsedNs)
			r = clampPct(float64(iRenderNs) * 100.0 / elapsedNs)
		}
		intelUtil.videoPct = &v
		intelUtil.renderPct = &r
	}
	if wantAMD {
		v := 0.0
		if hasDelta {
			dec := clampPct(float64(aDecodeNs) * 100.0 / elapsedNs)
			enc := clampPct(float64(aEncodeNs) * 100.0 / elapsedNs)
			ren := clampPct(float64(aRenderNs) * 100.0 / elapsedNs)
			v = clampPct(float64(aVideoNs) * 100.0 / elapsedNs)
			if dec > v {
				v = dec
			}
			if enc > v {
				v = enc
			}
			amdUtil.decodePct = &dec
			amdUtil.encodePct = &enc
			amdUtil.renderPct = &ren
		}
		amdUtil.videoPct = &v
	}

	m.prevFdTime = now
	m.prevFdClients = curClients
	return intelUtil, amdUtil
}

func parseDRMFdInfo(content string) (driver string, clientID string, sample drmFdSample, ok bool) {
	hasDRM := false
	for _, line := range strings.Split(content, "\n") {
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		switch k {
		case "drm-driver":
			driver = strings.ToLower(v)
			hasDRM = true
		case "drm-client-id":
			clientID = v
			hasDRM = true
		case "drm-engine-dec", "drm-engine-uvd", "drm-engine-vcn_dec", "drm-engine-vcn_unified":
			if ns, okNs := parseFdInfoNanoseconds(v); okNs {
				sample.decodeNs += ns
				hasDRM = true
			}
		case "drm-engine-enc", "drm-engine-enc_1", "drm-engine-vce", "drm-engine-vcn_enc":
			if ns, okNs := parseFdInfoNanoseconds(v); okNs {
				sample.encodeNs += ns
				hasDRM = true
			}
		case "drm-engine-video", "drm-engine-video-enhance", "drm-engine-vcs", "drm-engine-vecs", "drm-engine-vcn", "drm-engine-vpe":
			if ns, okNs := parseFdInfoNanoseconds(v); okNs {
				sample.videoNs += ns
				hasDRM = true
			}
		case "drm-engine-render", "drm-engine-rcs", "drm-engine-gfx":
			if ns, okNs := parseFdInfoNanoseconds(v); okNs {
				sample.renderNs += ns
				hasDRM = true
			}
		}
	}
	return driver, clientID, sample, hasDRM
}

func parseFdInfoNanoseconds(val string) (int64, bool) {
	fields := strings.Fields(val)
	if len(fields) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	if len(fields) > 1 && strings.EqualFold(fields[1], "us") {
		n *= 1000
	}
	return n, true
}

func (m *GPUMonitor) collectRockchipLocked() *GPUMetric {
	devPath := ""
	for _, cand := range []string{"mpp_service", "rkvdec", "rkvenc"} {
		if m.devRoot == "" {
			break
		}
		p := filepath.Join(m.devRoot, cand)
		if _, err := os.Stat(p); err == nil {
			devPath = p
			break
		}
	}
	if devPath == "" {
		return nil
	}

	g := &GPUMetric{
		ID:         "rockchip:mpp",
		Vendor:     "rockchip",
		Name:       "Rockchip VPU",
		DevicePath: devPath,
	}

	// Best-effort read of devfreq or /proc/mpp_service/load (may be unavailable on restricted kernels).
	if m.procRoot != "" {
		if raw := readTrimmedFile(filepath.Join(m.procRoot, "mpp_service", "load")); raw != "" {
			if pct := parseDevfreqLoadPct(raw); pct != nil {
				g.VideoUtilPct = pct
			}
		}
	}
	if m.sysfsDevfreqRoot != "" {
		if entries, err := os.ReadDir(m.sysfsDevfreqRoot); err == nil {
			for _, ent := range entries {
				low := strings.ToLower(ent.Name())
				if !strings.Contains(low, "rkvdec") && !strings.Contains(low, "mpp") && !strings.Contains(low, "vpu") && !strings.Contains(low, "rkvenc") {
					continue
				}
				dfDir := filepath.Join(m.sysfsDevfreqRoot, ent.Name())
				if g.VideoUtilPct == nil {
					g.VideoUtilPct = parseDevfreqLoadPct(readTrimmedFile(filepath.Join(dfDir, "load")))
				}
				if g.FreqMHz == nil {
					if hz := parseOptionalInt64(readTrimmedFile(filepath.Join(dfDir, "cur_freq"))); hz != nil && *hz > 0 {
						mhz := int(*hz / 1_000_000)
						g.FreqMHz = &mhz
					}
				}
				if g.FreqMaxMHz == nil {
					if hz := parseOptionalInt64(readTrimmedFile(filepath.Join(dfDir, "max_freq"))); hz != nil && *hz > 0 {
						mhz := int(*hz / 1_000_000)
						g.FreqMaxMHz = &mhz
					}
				}
			}
		}
	}

	if g.VideoUtilPct == nil && g.FreqMHz == nil {
		return nil
	}
	return g
}

func (m *GPUMonitor) collectMaliDevfreqLocked() *GPUMetric {
	if m.devRoot == "" || m.sysfsDevfreqRoot == "" {
		return nil
	}
	maliDev := filepath.Join(m.devRoot, "mali0")
	if _, err := os.Stat(maliDev); err != nil {
		return nil
	}
	entries, err := os.ReadDir(m.sysfsDevfreqRoot)
	if err != nil {
		return nil
	}

	g := &GPUMetric{
		ID:         "arm:mali0",
		Vendor:     "arm",
		Name:       "ARM Mali GPU",
		DevicePath: maliDev,
	}
	for _, ent := range entries {
		low := strings.ToLower(ent.Name())
		if !strings.Contains(low, "gpufreq") && !strings.Contains(low, "mali") {
			continue
		}
		dfDir := filepath.Join(m.sysfsDevfreqRoot, ent.Name())
		if g.GPUUtilPct == nil {
			g.GPUUtilPct = parseDevfreqLoadPct(readTrimmedFile(filepath.Join(dfDir, "load")))
		}
		if g.FreqMHz == nil {
			if hz := parseOptionalInt64(readTrimmedFile(filepath.Join(dfDir, "cur_freq"))); hz != nil && *hz > 0 {
				mhz := int(*hz / 1_000_000)
				g.FreqMHz = &mhz
			}
		}
		if g.FreqMaxMHz == nil {
			if hz := parseOptionalInt64(readTrimmedFile(filepath.Join(dfDir, "max_freq"))); hz != nil && *hz > 0 {
				mhz := int(*hz / 1_000_000)
				g.FreqMaxMHz = &mhz
			}
		}
	}
	if g.FreqMHz == nil && g.GPUUtilPct == nil {
		return nil
	}
	return g
}

func isDRMCardName(name string) bool {
	if !strings.HasPrefix(name, "card") || len(name) <= 4 {
		return false
	}
	for i := 4; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

func resolveDRMCardName(devDir, fallback, card string, multi bool) string {
	for _, fname := range []string{"product_name", "label"} {
		if v := readTrimmedFile(filepath.Join(devDir, fname)); v != "" {
			return v
		}
	}
	if multi {
		return fmt.Sprintf("%s (%s)", fallback, card)
	}
	return fallback
}

func resolveRenderNodePath(devDir, devRoot string) string {
	drmDir := filepath.Join(devDir, "drm")
	entries, err := os.ReadDir(drmDir)
	if err != nil {
		return ""
	}
	var renders []string
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "renderD") {
			renders = append(renders, ent.Name())
		}
	}
	if len(renders) == 0 {
		return ""
	}
	sort.Strings(renders)
	if devRoot == "" {
		return filepath.Join("/dev/dri", renders[0])
	}
	return filepath.Join(devRoot, "dri", renders[0])
}

func readHwmonTempC(hwmonRoot string) *float64 {
	entries, err := os.ReadDir(hwmonRoot)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "hwmon") {
			continue
		}
		if milli := parseOptionalFloat(readTrimmedFile(filepath.Join(hwmonRoot, ent.Name(), "temp1_input"))); milli != nil {
			c := math.Round((*milli/1000.0)*10.0) / 10.0
			return &c
		}
	}
	return nil
}

func parseAMDPPDPMFreqMHz(raw string) (cur, max *int) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var curVal, maxVal int
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		isCur := strings.Contains(trim, "*")
		for _, tok := range strings.Fields(strings.ReplaceAll(trim, "*", "")) {
			low := strings.ToLower(tok)
			if !strings.HasSuffix(low, "mhz") {
				continue
			}
			numStr := strings.TrimSuffix(low, "mhz")
			if v, err := strconv.Atoi(numStr); err == nil && v > 0 {
				if isCur {
					curVal = v
				}
				if v > maxVal {
					maxVal = v
				}
			}
		}
	}
	if curVal > 0 {
		cur = &curVal
	}
	if maxVal > 0 {
		max = &maxVal
	}
	return cur, max
}

func readHwmonFreqMHz(hwmonRoot string) *int {
	entries, err := os.ReadDir(hwmonRoot)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "hwmon") {
			continue
		}
		if hz := parseOptionalInt64(readTrimmedFile(filepath.Join(hwmonRoot, ent.Name(), "freq1_input"))); hz != nil && *hz > 0 {
			mhz := int(*hz / 1_000_000)
			if mhz > 0 {
				return &mhz
			}
		}
	}
	return nil
}

func readHwmonPowerW(hwmonRoot string) *float64 {
	entries, err := os.ReadDir(hwmonRoot)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "hwmon") {
			continue
		}
		dir := filepath.Join(hwmonRoot, ent.Name())
		for _, name := range []string{"power1_average", "power1_input"} {
			if uw := parseOptionalFloat(readTrimmedFile(filepath.Join(dir, name))); uw != nil && *uw > 0 {
				w := math.Round((*uw/1_000_000.0)*10.0) / 10.0
				return &w
			}
		}
	}
	return nil
}

func readTrimmedFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func parseOptionalFloat(raw string) *float64 {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "[") || strings.EqualFold(s, "N/A") {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	v = math.Round(v*10.0) / 10.0
	return &v
}

func parseOptionalInt64(raw string) *int64 {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "[") || strings.EqualFold(s, "N/A") {
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}

func firstPositiveIntPtr(vals ...string) *int {
	for _, raw := range vals {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			return &v
		}
	}
	return nil
}

func parseDevfreqLoadPct(raw string) *float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if idx := strings.IndexByte(s, '@'); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), "%")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	clamped := clampPct(v)
	return &clamped
}

func floatPtr(v float64) *float64 {
	r := math.Round(v*10.0) / 10.0
	return &r
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10.0) / 10.0
}
