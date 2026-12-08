//go:build linux

package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// MediaInfo holds extracted stream metadata from ffprobe.
type MediaInfo struct {
	Container    string `json:"container"`
	VideoCodec   string `json:"video_codec"`
	AudioCodec   string `json:"audio_codec"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Bitrate      int64  `json:"bitrate"`
	RuntimeTicks int64  `json:"runtime_ticks"`
}

// AudioStreamInfo describes a single audio stream inside a media container.
type AudioStreamInfo struct {
	Index         int    `json:"index"`
	RelativeIndex int    `json:"relative_index"`
	Codec         string `json:"codec"`
	Channels      int    `json:"channels"`
	ChannelLayout string `json:"channel_layout,omitempty"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	Bitrate       int64  `json:"bitrate,omitempty"`
	IsDefault     bool   `json:"is_default"`
}

// SubtitleStreamInfo describes an embedded subtitle stream inside a media container.
type SubtitleStreamInfo struct {
	Index         int    `json:"index"`
	RelativeIndex int    `json:"relative_index"`
	Codec         string `json:"codec"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	IsDefault     bool   `json:"is_default"`
	IsBitmap      bool   `json:"is_bitmap"`
}

// ChapterInfo describes a container chapter marker.
type ChapterInfo struct {
	Title    string  `json:"title,omitempty"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
}

// DetailedMediaInfo contains full stream & chapter details for player track/chapter selection.
type DetailedMediaInfo struct {
	Container       string               `json:"container"`
	VideoCodec      string               `json:"video_codec"`
	AudioCodec      string               `json:"audio_codec"`
	Width           int                  `json:"width"`
	Height          int                  `json:"height"`
	Bitrate         int64                `json:"bitrate"`
	RuntimeTicks    int64                `json:"runtime_ticks"`
	DynamicRange    string               `json:"dynamic_range,omitempty"`
	AudioStreams    []AudioStreamInfo    `json:"audio_streams"`
	SubtitleStreams []SubtitleStreamInfo `json:"subtitle_streams"`
	Chapters        []ChapterInfo        `json:"chapters"`
}

// IsBitmapSubtitleCodec reports whether a subtitle codec is image-based (cannot be exported as text WebVTT).
func IsBitmapSubtitleCodec(codec string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "hdmv_pgs_subtitle", "pgssub", "dvd_subtitle", "dvdsub", "vobsub", "dvb_subtitle", "dvbsub", "xsub":
		return true
	default:
		return false
	}
}

// ProbeSubtitleCodec inspects a container via ffprobe to return the codec_name of an embedded subtitle stream index (D25 / FR-52).
func ProbeSubtitleCodec(ctx context.Context, ffprobeBin, filePath string, streamIdx int) string {
	codec, _ := ProbeEmbeddedSubtitle(ctx, ffprobeBin, filePath, streamIdx)
	return codec
}

// ProbeEmbeddedSubtitle returns (codec_name, 0-based subtitle-relative index) for a container subtitle stream index.
func ProbeEmbeddedSubtitle(ctx context.Context, ffprobeBin, filePath string, streamIdx int) (string, int) {
	if streamIdx < 0 || strings.TrimSpace(filePath) == "" {
		return "", -1
	}
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	binPath, err := exec.LookPath(ffprobeBin)
	if err != nil {
		return "", -1
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, binPath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_streams",
		filePath,
	).Output()
	if err != nil {
		return "", -1
	}
	var parsed struct {
		Streams []struct {
			Index     int    `json:"index"`
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
		} `json:"streams"`
	}
	if json.Unmarshal(out, &parsed) != nil {
		return "", -1
	}
	subRelIdx := 0
	for _, st := range parsed.Streams {
		if st.CodecType != "subtitle" {
			continue
		}
		if st.Index == streamIdx {
			return strings.ToLower(strings.TrimSpace(st.CodecName)), subRelIdx
		}
		subRelIdx++
	}
	return "", -1
}

// BackendStatus describes a hardware acceleration backend probe result (FR-46 / FR-48 / FR-57).
type BackendStatus struct {
	Backend           string `json:"backend"` // QSV, VAAPI, NVENC, RKMPP
	Requirement       string `json:"requirement"`
	Tier              string `json:"tier"`            // verified, experimental (planned backends omitted per FR-57)
	TierLabel         string `json:"tier_label"`      // 已验证 / 实验
	DefaultEnabled    bool   `json:"default_enabled"` // experimental backends default disabled (FR-57)
	Detected          bool   `json:"detected"`
	UsableV01         bool   `json:"usable_v01"` // Always false for historical V0.1 boundary
	UsableV02         bool   `json:"usable_v02"` // Verified by real ffmpeg execution (D23 / FR-48)
	HEVC10BitTested   bool   `json:"hevc10bit_tested"`
	HEVC10BitHWDecode   bool   `json:"hevc10bit_hw_decode"`
	H264HWEncode        bool   `json:"h264_hw_encode"`
	HEVCHWEncode        bool   `json:"hevc_hw_encode"`
	AV1HWEncode         bool   `json:"av1_hw_encode"`
	HDRToneMapSupported bool   `json:"hdr_tonemap_supported"`
	Deprecated          bool   `json:"deprecated,omitempty"`
	CapabilityNote      string `json:"capability_note,omitempty"`
	DevicePath          string `json:"device_path,omitempty"`
	Reason            string `json:"reason"`
	ProbeDurationMs   int64  `json:"probe_duration_ms,omitempty"`
	TestOutputExcerpt string `json:"test_output_excerpt,omitempty"`
	CheckedAtUTC      string `json:"checked_at_utc"`
}

// BenchmarkResult summarizes a one-click 1080p HEVC 10-bit hardware vs software benchmark (D23 / FR-48).
type BenchmarkResult struct {
	Backend           string  `json:"backend"`
	DevicePath        string  `json:"device_path,omitempty"`
	Success           bool    `json:"success"`
	EffectiveMode     string  `json:"effective_mode"` // hw_full, hw_upload, sw_fallback, failed
	SampleDescription string  `json:"sample_description"`
	HEVC10BitHWDecode bool    `json:"hevc10bit_hw_decode"`
	H264HWEncode      bool    `json:"h264_hw_encode"`
	HWWallMs          int64   `json:"hw_wall_ms"`
	HWCPUMs           int64   `json:"hw_cpu_ms"`
	SWWallMs          int64   `json:"sw_wall_ms"`
	SWCPUMs           int64   `json:"sw_cpu_ms"`
	CPUReductionPct   float64 `json:"cpu_reduction_pct"`
	Error             string  `json:"error,omitempty"`
	Detail            string  `json:"detail"`
	CheckedAtUTC      string  `json:"checked_at_utc"`
}

// SystemProbeReport summarizes startup hardware and media tool probing (FR-46 / D23).
type SystemProbeReport struct {
	OS              string          `json:"os"`
	Arch            string          `json:"arch"`
	FFprobeFound    bool            `json:"ffprobe_found"`
	FFprobeVersion  string          `json:"ffprobe_version,omitempty"`
	FFprobeError    string          `json:"ffprobe_error,omitempty"`
	FFmpegFound     bool            `json:"ffmpeg_found"`
	FFmpegVersion   string          `json:"ffmpeg_version,omitempty"`
	FFmpegError     string          `json:"ffmpeg_error,omitempty"`
	TranscodeMode     string          `json:"transcode_mode"` // "on_demand_hls_v02" or "disabled_ffmpeg_missing"
	AV1Encoders       []string        `json:"av1_encoders,omitempty"`
	HDRToneMapFilters []string        `json:"hdr_tonemap_filters,omitempty"`
	HardwareResults   []BackendStatus `json:"hardware_results"`
	CheckedAtUTC      string          `json:"checked_at_utc"`
}

type ffprobeOutput struct {
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
		BitRate    string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
}

// ProbeMedia inspects a local media file using ffprobe with a bounded timeout.
func ProbeMedia(ctx context.Context, ffprobeBin, filePath string) (*MediaInfo, error) {
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	binPath, err := exec.LookPath(ffprobeBin)
	if err != nil {
		return nil, fmt.Errorf("ffprobe unavailable: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, binPath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		filePath,
	)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe failed: %w", err)
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, fmt.Errorf("parse ffprobe json: %w", err)
	}

	info := &MediaInfo{
		Container: normalizeContainer(parsed.Format.FormatName, filepath.Ext(filePath)),
	}
	if parsed.Format.Duration != "" {
		if sec, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && sec > 0 {
			info.RuntimeTicks = int64(sec * 10_000_000)
		}
	}
	if parsed.Format.BitRate != "" {
		if br, err := strconv.ParseInt(parsed.Format.BitRate, 10, 64); err == nil {
			info.Bitrate = br
		}
	}
	for _, s := range parsed.Streams {
		switch s.CodecType {
		case "video":
			if info.VideoCodec == "" {
				info.VideoCodec = s.CodecName
				info.Width = s.Width
				info.Height = s.Height
			}
		case "audio":
			if info.AudioCodec == "" {
				info.AudioCodec = s.CodecName
			}
		}
	}
	return info, nil
}

// ProbeDetailed inspects streams (audio/subtitle tracks), dynamic range, and chapters for theater player UI.
func ProbeDetailed(ctx context.Context, ffprobeBin, inputPath string) (*DetailedMediaInfo, error) {
	if strings.TrimSpace(inputPath) == "" {
		return nil, fmt.Errorf("empty input path")
	}
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	binPath, err := exec.LookPath(ffprobeBin)
	if err != nil {
		return nil, fmt.Errorf("ffprobe unavailable: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	args := []string{
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
	}
	lowerPath := strings.ToLower(strings.TrimSpace(inputPath))
	if strings.HasPrefix(lowerPath, "http://") || strings.HasPrefix(lowerPath, "https://") {
		args = append(args, "-rw_timeout", "6000000")
	}
	args = append(args, inputPath)

	out, err := exec.CommandContext(pctx, binPath, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe failed: %w", err)
	}

	var parsed struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
			BitRate    string `json:"bit_rate"`
		} `json:"format"`
		Streams []struct {
			Index         int               `json:"index"`
			CodecType     string            `json:"codec_type"`
			CodecName     string            `json:"codec_name"`
			Width         int               `json:"width"`
			Height        int               `json:"height"`
			Channels      int               `json:"channels"`
			ChannelLayout string            `json:"channel_layout"`
			BitRate       string            `json:"bit_rate"`
			ColorTransfer string            `json:"color_transfer"`
			Tags          map[string]string `json:"tags"`
			Disposition   struct {
				Default int `json:"default"`
			} `json:"disposition"`
			SideDataList []struct {
				SideDataType string `json:"side_data_type"`
				DVProfile    int    `json:"dv_profile"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Chapters []struct {
			StartTime string            `json:"start_time"`
			EndTime   string            `json:"end_time"`
			Tags      map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, fmt.Errorf("parse ffprobe json: %w", err)
	}

	info := &DetailedMediaInfo{
		Container: normalizeContainer(parsed.Format.FormatName, filepath.Ext(inputPath)),
	}
	if parsed.Format.Duration != "" {
		if sec, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && sec > 0 {
			info.RuntimeTicks = int64(sec * 10_000_000)
		}
	}
	if parsed.Format.BitRate != "" {
		if br, err := strconv.ParseInt(parsed.Format.BitRate, 10, 64); err == nil {
			info.Bitrate = br
		}
	}

	audioRel := 0
	subRel := 0
	for _, s := range parsed.Streams {
		switch s.CodecType {
		case "video":
			if info.VideoCodec == "" {
				info.VideoCodec = s.CodecName
				info.Width = s.Width
				info.Height = s.Height
				for _, sd := range s.SideDataList {
					if strings.Contains(strings.ToLower(sd.SideDataType), "dovi") || sd.DVProfile > 0 {
						if sd.DVProfile == 5 {
							info.DynamicRange = "DOVI_P5"
						} else {
							info.DynamicRange = "DOVI_P8"
						}
						break
					}
				}
				if info.DynamicRange == "" && strings.EqualFold(s.ColorTransfer, "smpte2084") {
					info.DynamicRange = "HDR10"
				}
			}
		case "audio":
			if info.AudioCodec == "" {
				info.AudioCodec = s.CodecName
			}
			var br int64
			if s.BitRate != "" {
				br, _ = strconv.ParseInt(s.BitRate, 10, 64)
			}
			info.AudioStreams = append(info.AudioStreams, AudioStreamInfo{
				Index:         s.Index,
				RelativeIndex: audioRel,
				Codec:         s.CodecName,
				Channels:      s.Channels,
				ChannelLayout: s.ChannelLayout,
				Language:      tagCI(s.Tags, "language"),
				Title:         tagCI(s.Tags, "title"),
				Bitrate:       br,
				IsDefault:     s.Disposition.Default != 0 || audioRel == 0,
			})
			audioRel++
		case "subtitle":
			info.SubtitleStreams = append(info.SubtitleStreams, SubtitleStreamInfo{
				Index:         s.Index,
				RelativeIndex: subRel,
				Codec:         s.CodecName,
				Language:      tagCI(s.Tags, "language"),
				Title:         tagCI(s.Tags, "title"),
				IsDefault:     s.Disposition.Default != 0,
				IsBitmap:      IsBitmapSubtitleCodec(s.CodecName),
			})
			subRel++
		}
	}

	for _, ch := range parsed.Chapters {
		st, err1 := strconv.ParseFloat(ch.StartTime, 64)
		et, err2 := strconv.ParseFloat(ch.EndTime, 64)
		if err1 != nil || err2 != nil || et <= st {
			continue
		}
		info.Chapters = append(info.Chapters, ChapterInfo{
			Title:    tagCI(ch.Tags, "title"),
			StartSec: st,
			EndSec:   et,
		})
	}
	return info, nil
}

func tagCI(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func normalizeContainer(formatName, ext string) string {
	ext = strings.TrimPrefix(strings.ToLower(ext), ".")
	if ext != "" && ext != "strm" {
		return ext
	}
	if formatName != "" {
		parts := strings.Split(formatName, ",")
		if len(parts) > 0 && parts[0] != "" {
			return parts[0]
		}
	}
	return "mp4"
}

// DetectSystem probes media tools and runs real hardware backend capability checks for V0.2 (FR-46 / FR-48).
func DetectSystem(ctx context.Context, ffprobeBin, ffmpegBin string) SystemProbeReport {
	now := time.Now().UTC().Format(time.RFC3339)
	report := SystemProbeReport{
		OS:            "linux",
		Arch:          runtime.GOARCH,
		TranscodeMode: "disabled_ffmpeg_missing",
		CheckedAtUTC:  now,
	}

	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}

	if ver, err := toolVersion(ctx, ffprobeBin); err != nil {
		report.FFprobeError = err.Error()
	} else {
		report.FFprobeFound = true
		report.FFprobeVersion = ver
	}

	if ver, err := toolVersion(ctx, ffmpegBin); err != nil {
		report.FFmpegError = err.Error()
	} else {
		report.FFmpegFound = true
		report.FFmpegVersion = ver
		report.TranscodeMode = "on_demand_hls_v02"
		report.AV1Encoders, report.HDRToneMapFilters = detectFFmpegMediaCaps(ctx, ffmpegBin)
	}

	report.HardwareResults = detectHardwareNodes(ctx, now, ffmpegBin, report.FFmpegFound, report.HDRToneMapFilters)
	return report
}

func toolVersion(ctx context.Context, bin string) (string, error) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("未找到可执行文件 %s", bin)
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, path, "-version").Output()
	if err != nil {
		return "", fmt.Errorf("执行 %s -version 失败: %w", bin, err)
	}
	line := strings.SplitN(string(out), "\n", 2)[0]
	return strings.TrimSpace(line), nil
}

func detectFFmpegMediaCaps(ctx context.Context, ffmpegBin string) (av1Encoders []string, hdrFilters []string) {
	path, err := exec.LookPath(ffmpegBin)
	if err != nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(cctx, path, "-hide_banner", "-encoders").Output(); err == nil {
		txt := string(out)
		for _, cand := range []string{"av1_vaapi", "av1_qsv", "av1_nvenc", "libsvtav1", "libaom-av1"} {
			if strings.Contains(txt, cand) {
				av1Encoders = append(av1Encoders, cand)
			}
		}
	}
	if out, err := exec.CommandContext(cctx, path, "-hide_banner", "-filters").Output(); err == nil {
		txt := string(out)
		for _, cand := range []string{"tonemap_vaapi", "tonemap_opencl", "libplacebo", "tonemap"} {
			if strings.Contains(txt, cand) {
				hdrFilters = append(hdrFilters, cand)
			}
		}
	}
	return av1Encoders, hdrFilters
}

func hasString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

var (
	rockchipVPUDeviceNodes = []string{
		"/dev/mpp_service",
		"/dev/mpp-service",
		"/dev/vpu_service",
		"/dev/vpu-service",
		"/dev/hevc_service",
		"/dev/hevc-service",
		"/dev/rkvdec",
	}
	rockchipAuxDeviceNodes = []string{
		"/dev/rga",
		"/dev/dma_heap",
		"/dev/mali0",
		"/dev/iep",
		"/dev/dri",
	}
)

func detectHardwareNodes(ctx context.Context, now, ffmpegBin string, ffmpegFound bool, hdrFilters []string) []BackendStatus {
	driNode, driErr := findAccessibleDRI()
	nvidiaNode, nvidiaErr := findAccessibleNode([]string{"/dev/nvidia0", "/dev/nvidiactl"})
	rkmppNode, rkmppAux, rkmppErr := detectRockchipNodes()
	v4l2Node, v4l2Err := findAccessibleNode([]string{"/dev/video10", "/dev/video11", "/dev/video12"})

	rkmppCapNote := "Rockchip ARM64 RKMPP/RKRGA 硬件通路（实验）"
	if len(rkmppAux) > 0 {
		rkmppCapNote = fmt.Sprintf("Rockchip ARM64 RKMPP/RKRGA 硬件通路（实验；已检测: %s）", strings.Join(rkmppAux, ", "))
	}

	ffPath := ""
	if ffmpegFound {
		ffPath, _ = exec.LookPath(ffmpegBin)
	}

	checkBackend := func(backend, req string, detected bool, devPath string, devErr error, deprecated bool, capNote string) BackendStatus {
		st := BackendStatus{
			Backend:        backend,
			Requirement:    req,
			Tier:           "experimental",
			TierLabel:      "实验",
			Deprecated:     deprecated,
			CapabilityNote: capNote,
			Detected:       detected,
			DevicePath:     devPath,
			CheckedAtUTC:   now,
		}
		if !detected {
			st.Reason = devErr.Error()
			return st
		}
		if ffPath == "" {
			st.Reason = fmt.Sprintf("检测到设备节点 %s，但未找到可用的 ffmpeg", devPath)
			return st
		}
		res := verifyBackendReal(ctx, ffPath, st, hdrFilters)
		// FR-57: only VAAPI holds verified hardware baseline; QSV/NVENC/RKMPP/V4L2 remain experimental until reference TC-HW passes.
		if backend == "VAAPI" && res.UsableV02 {
			res.Tier = "verified"
			res.TierLabel = "已验证"
			res.DefaultEnabled = true
		}
		return res
	}

	return []BackendStatus{
		checkBackend("QSV", "必选", driErr == nil, driNode, driErr, false, "Intel QSV 实验通道（待真实 QSV TC-HW 基线）"),
		checkBackend("VAAPI", "必选", driErr == nil, driNode, driErr, false, "Intel/AMD VAAPI 主路径（支持 HEVC 10-bit/AV1/HDR 色调映射探测）"),
		checkBackend("NVENC", "必选", nvidiaErr == nil, nvidiaNode, nvidiaErr, false, "NVIDIA CUDA/NVENC 实验通道（待真实 GPU TC-HW 基线）"),
		checkBackend("RKMPP", "推荐", rkmppErr == nil, rkmppNode, rkmppErr, false, rkmppCapNote),
		checkBackend("V4L2", "实验", v4l2Err == nil, v4l2Node, v4l2Err, true, "部分加速、官方已弃用（仅实验通道手动启用）"),
	}
}

func verifyBackendReal(ctx context.Context, ffmpegPath string, st BackendStatus, hdrFilters []string) BackendStatus {
	start := time.Now()
	st.HEVC10BitTested = true

	tmpDir, err := os.MkdirTemp("", "yijie-hwprobe-*")
	if err != nil {
		st.Reason = "创建临时探测目录失败: " + err.Error()
		return st
	}
	defer os.RemoveAll(tmpDir)

	samplePath := filepath.Join(tmpDir, "hevc10.mp4")
	if genErr := generate1080pHEVC10Sample(ctx, ffmpegPath, samplePath, 4); genErr != nil {
		st.ProbeDurationMs = time.Since(start).Milliseconds()
		st.Reason = "生成 1080p HEVC 10-bit 测试样片失败: " + genErr.Error()
		return st
	}

	switch st.Backend {
	case "VAAPI":
		fullArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-hwaccel_device", "va", "-i", samplePath, "-vf", "scale_vaapi=format=nv12", "-c:v", "h264_vaapi", "-f", "null", "-"}
		if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, fullArgs...); err == nil {
			st.HEVC10BitHWDecode = true
			st.H264HWEncode = true
			st.UsableV02 = true
			st.Reason = "已通过 1080p HEVC 10-bit 全硬件解码+VAAPI 编码实测"
		} else {
			uploadArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-f", "null", "-"}
			if _, _, uErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, uploadArgs...); uErr == nil {
				st.H264HWEncode = true
				st.UsableV02 = true
				st.TestOutputExcerpt = clipExcerpt(err.Error())
				st.Reason = "通过软件解码 + VAAPI 硬编码（全硬解 10-bit VAAPI 滤镜失败已记录，运行时将分级回退）"
			} else {
				st.TestOutputExcerpt = clipExcerpt(uErr.Error())
				st.Reason = "VAAPI 硬解/硬编实测失败，运行时将使用软解回退"
			}
		}
		// Check hevc_vaapi / av1_vaapi encode readiness and tonemap_vaapi readiness quickly.
		hevcArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "hevc_vaapi", "-f", "null", "-"}
		if _, _, hErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, hevcArgs...); hErr == nil {
			st.HEVCHWEncode = true
		}
		av1Args := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "av1_vaapi", "-f", "null", "-"}
		if _, _, aErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, av1Args...); aErr == nil {
			st.AV1HWEncode = true
		}
		st.HDRToneMapSupported = hasString(hdrFilters, "tonemap_vaapi") || hasString(hdrFilters, "tonemap")

	case "QSV":
		qsvArgs := []string{"-v", "error", "-init_hw_device", "qsv=hw", "-hwaccel", "qsv", "-i", samplePath, "-c:v", "h264_qsv", "-f", "null", "-"}
		if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, qsvArgs...); err == nil {
			st.HEVC10BitHWDecode = true
			st.H264HWEncode = true
			st.UsableV02 = true
			st.HDRToneMapSupported = hasString(hdrFilters, "tonemap") || hasString(hdrFilters, "libplacebo")
			st.Reason = "已通过 1080p HEVC 10-bit QSV 实测"
		} else {
			st.TestOutputExcerpt = clipExcerpt(err.Error())
			st.Reason = formatQSVFailureReason(err.Error())
		}

	case "NVENC":
		nvArgs := []string{"-v", "error", "-hwaccel", "cuda", "-i", samplePath, "-vf", "format=nv12", "-c:v", "h264_nvenc", "-f", "null", "-"}
		if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, nvArgs...); err == nil {
			st.HEVC10BitHWDecode = true
			st.H264HWEncode = true
			st.UsableV02 = true
			st.HDRToneMapSupported = hasString(hdrFilters, "libplacebo") || hasString(hdrFilters, "tonemap")
			st.Reason = "已通过 1080p HEVC 10-bit NVENC 实测"
		} else {
			nvUpArgs := []string{"-v", "error", "-i", samplePath, "-vf", "format=nv12", "-c:v", "h264_nvenc", "-f", "null", "-"}
			if _, _, uErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, nvUpArgs...); uErr == nil {
				st.H264HWEncode = true
				st.UsableV02 = true
				st.HDRToneMapSupported = hasString(hdrFilters, "tonemap")
				st.TestOutputExcerpt = clipExcerpt(err.Error())
				st.Reason = "通过软件解码 + NVENC 编码实测"
			} else {
				st.TestOutputExcerpt = clipExcerpt(uErr.Error())
				st.Reason = "NVENC 实测失败，运行时将使用软解回退"
			}
		}

	case "RKMPP":
		rkArgs := []string{"-v", "error", "-init_hw_device", "rkmpp=rk", "-hwaccel", "rkmpp", "-hwaccel_output_format", "drm_prime", "-afbc", "rga", "-i", samplePath, "-vf", "scale_rkrga=format=nv12:afbc=1", "-c:v", "h264_rkmpp", "-f", "null", "-"}
		if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, rkArgs...); err == nil {
			st.HEVC10BitHWDecode = true
			st.H264HWEncode = true
			st.UsableV02 = true
			st.Reason = "已通过 1080p HEVC 10-bit 全硬件 RKMPP 解码 + RKRGA + H.264 编码实测"
		} else {
			rkEncArgs := []string{"-v", "error", "-init_hw_device", "rkmpp=rk", "-i", samplePath, "-vf", "format=nv12", "-c:v", "h264_rkmpp", "-f", "null", "-"}
			if _, _, uErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, rkEncArgs...); uErr == nil {
				st.H264HWEncode = true
				st.UsableV02 = true
				st.TestOutputExcerpt = clipExcerpt(err.Error())
				st.Reason = "通过软件解码 + RKMPP 硬编码实测（全硬件 RKMPP+RGA 管线失败，运行时将分级回退）"
			} else {
				st.TestOutputExcerpt = clipExcerpt(uErr.Error())
				st.Reason = "RKMPP 实测失败，运行时将使用软解回退"
			}
		}
		if st.UsableV02 {
			hevcArgs := []string{"-v", "error", "-init_hw_device", "rkmpp=rk", "-i", samplePath, "-vf", "format=nv12", "-c:v", "hevc_rkmpp", "-f", "null", "-"}
			if _, _, hErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, hevcArgs...); hErr == nil {
				st.HEVCHWEncode = true
			}
		}
		st.HDRToneMapSupported = hasString(hdrFilters, "tonemap_opencl") || hasString(hdrFilters, "tonemap")

	case "V4L2":
		v4Args := []string{"-v", "error", "-i", samplePath, "-vf", "format=yuv420p", "-c:v", "h264_v4l2m2m", "-f", "null", "-"}
		if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, v4Args...); err == nil {
			st.H264HWEncode = true
			st.UsableV02 = true
			st.Reason = "已通过 V4L2 M2M 编码实测（部分加速、官方已弃用，默认关闭）"
		} else {
			st.TestOutputExcerpt = clipExcerpt(err.Error())
			st.Reason = "V4L2 M2M 实测失败（部分加速、官方已弃用）"
		}
	}

	st.ProbeDurationMs = time.Since(start).Milliseconds()
	return st
}

// RunHardwareBenchmark executes a 1080p HEVC 10-bit hardware vs software benchmark and compares process CPU usage (D23 / FR-48).
func RunHardwareBenchmark(ctx context.Context, ffmpegBin, backend, devicePath, preset string) BenchmarkResult {
	now := time.Now().UTC().Format(time.RFC3339)
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	if preset == "" {
		preset = "veryfast"
	}
	res := BenchmarkResult{
		Backend:           strings.ToUpper(strings.TrimSpace(backend)),
		DevicePath:        devicePath,
		SampleDescription: "1080p HEVC 10-bit (yuv420p10le, 12 frames)",
		CheckedAtUTC:      now,
	}
	ffPath, err := exec.LookPath(ffmpegBin)
	if err != nil {
		res.EffectiveMode = "failed"
		res.Error = fmt.Sprintf("未找到可执行文件 %s", ffmpegBin)
		res.Detail = res.Error
		return res
	}
	if res.Backend == "" || res.Backend == "AUTO" {
		if runtime.GOARCH == "arm64" {
			if rkNode, _, rkErr := detectRockchipNodes(); rkErr == nil {
				res.Backend = "RKMPP"
				res.DevicePath = rkNode
			}
		}
		if res.Backend == "" || res.Backend == "AUTO" {
			if dri, dErr := findAccessibleDRI(); dErr == nil {
				res.Backend = "VAAPI"
				res.DevicePath = dri
			} else {
				res.Backend = "SOFTWARE"
			}
		}
	} else if res.DevicePath == "" && (res.Backend == "VAAPI" || res.Backend == "QSV") {
		if dri, dErr := findAccessibleDRI(); dErr == nil {
			res.DevicePath = dri
		}
	} else if res.DevicePath == "" && res.Backend == "RKMPP" {
		if rkNode, _, rkErr := detectRockchipNodes(); rkErr == nil {
			res.DevicePath = rkNode
		}
	}

	tmpDir, err := os.MkdirTemp("", "yijie-bench-*")
	if err != nil {
		res.EffectiveMode = "failed"
		res.Error = err.Error()
		res.Detail = err.Error()
		return res
	}
	defer os.RemoveAll(tmpDir)

	samplePath := filepath.Join(tmpDir, "bench_hevc10.mp4")
	if err := generate1080pHEVC10Sample(ctx, ffPath, samplePath, 12); err != nil {
		res.EffectiveMode = "failed"
		res.Error = "生成测试样片失败: " + err.Error()
		res.Detail = res.Error
		return res
	}

	swWall, swCPU, swErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
		"-v", "error", "-i", samplePath, "-vf", "format=yuv420p", "-c:v", "libx264", "-preset", preset, "-f", "null", "-",
	)
	res.SWWallMs = swWall.Milliseconds()
	res.SWCPUMs = swCPU.Milliseconds()
	if swErr != nil {
		res.EffectiveMode = "failed"
		res.Error = "软件基准测试失败: " + clipExcerpt(swErr.Error())
		res.Detail = res.Error
		return res
	}

	switch res.Backend {
	case "VAAPI":
		if res.DevicePath == "" {
			res.EffectiveMode = "sw_fallback"
			res.Success = true
			res.Error = "未检测到 /dev/dri/renderD* 节点"
			res.Detail = "硬件节点缺失，已回退软解编码"
			return res
		}
		if w, c, err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "vaapi=va:"+res.DevicePath, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-hwaccel_device", "va",
			"-i", samplePath, "-vf", "scale_vaapi=format=nv12", "-c:v", "h264_vaapi", "-f", "null", "-",
		); err == nil {
			res.Success = true
			res.EffectiveMode = "hw_full"
			res.HEVC10BitHWDecode = true
			res.H264HWEncode = true
			res.HWWallMs = w.Milliseconds()
			res.HWCPUMs = c.Milliseconds()
			res.Detail = "VAAPI 全硬件 10-bit 解码与 H.264 编码成功"
		} else if w2, c2, uErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "vaapi=va:"+res.DevicePath,
			"-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-f", "null", "-",
		); uErr == nil {
			res.Success = true
			res.EffectiveMode = "hw_upload"
			res.H264HWEncode = true
			res.HWWallMs = w2.Milliseconds()
			res.HWCPUMs = c2.Milliseconds()
			res.Error = clipExcerpt(err.Error())
			res.Detail = "10-bit 全硬件 VAAPI 解码失败，已验证软件解码 + VAAPI 硬件上传编码通道可用"
		} else {
			res.Success = true
			res.EffectiveMode = "sw_fallback"
			res.Error = clipExcerpt(uErr.Error())
			res.Detail = "VAAPI 失败，软解回退基准可用"
		}
	case "QSV":
		if w, c, err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "qsv=hw", "-hwaccel", "qsv", "-i", samplePath, "-c:v", "h264_qsv", "-preset", preset, "-f", "null", "-",
		); err == nil {
			res.Success = true
			res.EffectiveMode = "hw_full"
			res.HEVC10BitHWDecode = true
			res.H264HWEncode = true
			res.HWWallMs = w.Milliseconds()
			res.HWCPUMs = c.Milliseconds()
			res.Detail = "QSV 1080p HEVC 10-bit 硬解硬编基准通过"
		} else {
			res.Success = true
			res.EffectiveMode = "sw_fallback"
			res.Error = clipExcerpt(err.Error())
			res.Detail = formatQSVBenchmarkDetail(err.Error())
		}
	case "NVENC":
		if w, c, err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-hwaccel", "cuda", "-i", samplePath, "-vf", "format=nv12", "-c:v", "h264_nvenc", "-preset", preset, "-f", "null", "-",
		); err == nil {
			res.Success = true
			res.EffectiveMode = "hw_full"
			res.HEVC10BitHWDecode = true
			res.H264HWEncode = true
			res.HWWallMs = w.Milliseconds()
			res.HWCPUMs = c.Milliseconds()
			res.Detail = "NVENC 1080p HEVC 10-bit 硬解硬编基准通过"
		} else {
			res.Success = true
			res.EffectiveMode = "sw_fallback"
			res.Error = clipExcerpt(err.Error())
			res.Detail = "NVENC 失败，已验证软解回退可用"
		}
	case "RKMPP":
		if w, c, err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "rkmpp=rk", "-hwaccel", "rkmpp", "-hwaccel_output_format", "drm_prime", "-afbc", "rga",
			"-i", samplePath, "-vf", "scale_rkrga=format=nv12:afbc=1", "-c:v", "h264_rkmpp", "-f", "null", "-",
		); err == nil {
			res.Success = true
			res.EffectiveMode = "hw_full"
			res.HEVC10BitHWDecode = true
			res.H264HWEncode = true
			res.HWWallMs = w.Milliseconds()
			res.HWCPUMs = c.Milliseconds()
			res.Detail = "RKMPP 全硬件 10-bit 解码 + RKRGA + H.264 编码基准通过"
		} else if w2, c2, uErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "rkmpp=rk",
			"-i", samplePath, "-vf", "format=nv12", "-c:v", "h264_rkmpp", "-f", "null", "-",
		); uErr == nil {
			res.Success = true
			res.EffectiveMode = "hw_upload"
			res.H264HWEncode = true
			res.HWWallMs = w2.Milliseconds()
			res.HWCPUMs = c2.Milliseconds()
			res.Error = clipExcerpt(err.Error())
			res.Detail = "全硬件 RKMPP+RGA 管线失败，已验证软件解码 + RKMPP 硬编码通道可用"
		} else {
			res.Success = true
			res.EffectiveMode = "sw_fallback"
			res.Error = clipExcerpt(uErr.Error())
			res.Detail = "RKMPP 失败，已验证软解回退可用"
		}
	default:
		res.Success = true
		res.EffectiveMode = "sw_fallback"
		res.HWWallMs = res.SWWallMs
		res.HWCPUMs = res.SWCPUMs
		res.Detail = "已执行纯软件 libx264 基准"
	}

	if res.SWCPUMs > 0 && res.HWCPUMs > 0 && res.EffectiveMode != "sw_fallback" {
		res.CPUReductionPct = float64(res.SWCPUMs-res.HWCPUMs) / float64(res.SWCPUMs) * 100.0
	}
	return res
}

func generate1080pHEVC10Sample(ctx context.Context, ffmpegPath, outPath string, frames int) error {
	// Generate tiny 1080p HEVC 10-bit sample; fall back to libx264/mpeg4 only if libx265 missing.
	_, _, err := runFFmpegTimed(ctx, ffmpegPath, 10*time.Second,
		"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24",
		"-frames:v", strconv.Itoa(frames), "-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-preset", "ultrafast", outPath,
	)
	if err == nil {
		return nil
	}
	_, _, err2 := runFFmpegTimed(ctx, ffmpegPath, 10*time.Second,
		"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24",
		"-frames:v", strconv.Itoa(frames), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast", outPath,
	)
	return err2
}

func runFFmpegTimed(ctx context.Context, ffmpegPath string, timeout time.Duration, args ...string) (wall time.Duration, cpu time.Duration, err error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	cmd := exec.CommandContext(cctx, ffmpegPath, args...)
	out, runErr := cmd.CombinedOutput()
	wall = time.Since(start)
	if cmd.ProcessState != nil {
		cpu = cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	}
	if runErr != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = runErr.Error()
		}
		return wall, cpu, fmt.Errorf("%s", msg)
	}
	return wall, cpu, nil
}

func clipExcerpt(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 220 {
		return s[:220] + "..."
	}
	return s
}

func isQSVMFXDeviceError17(errMsg string) bool {
	low := strings.ToLower(errMsg)
	return strings.Contains(low, "error setting child device handle: -17") ||
		(strings.Contains(low, "mfx") && strings.Contains(low, "-17"))
}

func formatQSVFailureReason(errMsg string) string {
	if isQSVMFXDeviceError17(errMsg) {
		return "QSV 不可用（MFX_ERR_DEVICE_FAILED / -17）：缺少 libmfx-gen / onevpl-intel-gpu 运行时导致回退旧版 MediaSDK 1.35，建议安装 Intel VPL GPU 运行时或改用已验证的 VAAPI"
	}
	return "QSV 初始化/转码实测失败: " + clipExcerpt(errMsg)
}

func formatQSVBenchmarkDetail(errMsg string) string {
	if isQSVMFXDeviceError17(errMsg) {
		return "QSV 初始化失败 (-17：缺少 libmfx-gen/onevpl-intel-gpu 运行时，已验证软解回退可用；Intel 核显建议优先使用 VAAPI)"
	}
	return "QSV 初始化失败，已验证软解回退可用"
}

func findAccessibleDRI() (string, error) {
	entries, err := os.ReadDir("/dev/dri")
	if err != nil {
		return "", fmt.Errorf("未检测到 /dev/dri 设备映射或无权限访问: %v", err)
	}
	var candidates []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "renderD") {
			candidates = append(candidates, filepath.Join("/dev/dri", e.Name()))
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("/dev/dri 中未找到 renderD* 渲染节点")
	}
	return findAccessibleNode(candidates)
}

func findAccessibleNode(paths []string) (string, error) {
	var lastErr error
	for _, p := range paths {
		f, err := os.OpenFile(p, os.O_RDONLY, 0)
		if err == nil {
			_ = f.Close()
			return p, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		return "", fmt.Errorf("未找到对应硬件设备节点")
	}
	if os.IsNotExist(lastErr) {
		return "", fmt.Errorf("设备节点不存在（未映射设备）")
	}
	if os.IsPermission(lastErr) {
		return "", fmt.Errorf("无权限访问设备节点（请检查容器设备权限或视频组）")
	}
	return "", lastErr
}

func detectRockchipNodes() (string, []string, error) {
	return detectRockchipNodesFrom(rockchipVPUDeviceNodes, rockchipAuxDeviceNodes)
}

func detectRockchipNodesFrom(vpuPaths, auxPaths []string) (primaryNode string, auxPresent []string, err error) {
	primaryNode, err = findAccessibleNode(vpuPaths)
	if err != nil {
		for _, p := range auxPaths {
			if filepath.Base(p) == "rga" {
				if node, rgaErr := findAccessibleNode([]string{p}); rgaErr == nil {
					primaryNode, err = node, nil
					break
				}
			}
		}
	}
	for _, p := range auxPaths {
		if isNodeOrDirAccessible(p) {
			auxPresent = append(auxPresent, p)
		}
	}
	return primaryNode, auxPresent, err
}

func isNodeOrDirAccessible(p string) bool {
	info, err := os.Stat(p)
	if err != nil {
		return false
	}
	if info.IsDir() {
		_, err := os.ReadDir(p)
		return err == nil
	}
	f, err := os.OpenFile(p, os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
