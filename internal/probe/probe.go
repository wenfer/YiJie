package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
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

// ProbeSubtitleCodec inspects a container via ffprobe to return the codec_name of an embedded subtitle stream index.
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

// CodecCapability describes hardware decode/encode support for a single video codec.
type CodecCapability struct {
	Codec  string `json:"codec"`
	Decode bool   `json:"decode"`
	Encode bool   `json:"encode"`
}

// HardwareCandidate describes one selectable (backend, device) option detected on the host.
type HardwareCandidate struct {
	ID         string `json:"id"`
	Backend    string `json:"backend"`
	DevicePath string `json:"device_path"`
	DeviceName string `json:"device_name"`
	Label      string `json:"label"`
}

// BackendStatus describes a hardware acceleration backend probe result.
type BackendStatus struct {
	Backend             string            `json:"backend"` // QSV, VAAPI, NVENC, RKMPP
	Requirement         string            `json:"requirement"`
	Tier                string            `json:"tier"`            // verified, experimental
	TierLabel           string            `json:"tier_label"`      // 已验证 / 实验
	DefaultEnabled      bool              `json:"default_enabled"` // experimental backends default disabled
	Detected            bool              `json:"detected"`
	UsableV01           bool              `json:"usable_v01"` // Retained for JSON compatibility
	UsableV02           bool              `json:"usable_v02"` // Verified by real ffmpeg execution
	HEVC10BitTested     bool              `json:"hevc10bit_tested"`
	HEVC10BitHWDecode   bool              `json:"hevc10bit_hw_decode"`
	H264HWDecode        bool              `json:"h264_hw_decode,omitempty"`
	H264HWEncode        bool              `json:"h264_hw_encode"`
	HEVCHWEncode        bool              `json:"hevc_hw_encode"`
	AV1HWEncode         bool              `json:"av1_hw_encode"`
	HDRToneMapSupported bool              `json:"hdr_tonemap_supported"`
	Deprecated          bool              `json:"deprecated,omitempty"`
	CapabilityNote      string            `json:"capability_note,omitempty"`
	DevicePath          string            `json:"device_path,omitempty"`
	DeviceName          string            `json:"device_name,omitempty"`
	CodecCapabilities   []CodecCapability `json:"codec_capabilities,omitempty"`
	DecodeCodecs        []string          `json:"decode_codecs,omitempty"`
	EncodeCodecs        []string          `json:"encode_codecs,omitempty"`
	Reason              string            `json:"reason"`
	ProbeDurationMs     int64             `json:"probe_duration_ms,omitempty"`
	TestOutputExcerpt   string            `json:"test_output_excerpt,omitempty"`
	CheckedAtUTC        string            `json:"checked_at_utc"`
}

// BenchmarkResult summarizes a one-click 1080p HEVC 10-bit hardware vs software benchmark.
type BenchmarkResult struct {
	Backend           string  `json:"backend"`
	DevicePath        string  `json:"device_path,omitempty"`
	Success           bool    `json:"success"`
	EffectiveMode     string  `json:"effective_mode"` // hw_full, hw_upload, hw_decode, sw_fallback, failed
	SampleDescription string  `json:"sample_description"`
	HEVC10BitHWDecode bool    `json:"hevc10bit_hw_decode"`
	H264HWDecode      bool    `json:"h264_hw_decode,omitempty"`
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

// SystemProbeReport summarizes startup hardware and media tool probing.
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
	AV1Encoders        []string            `json:"av1_encoders,omitempty"`
	HDRToneMapFilters  []string            `json:"hdr_tonemap_filters,omitempty"`
	HardwareCandidates []HardwareCandidate `json:"hardware_candidates,omitempty"`
	HardwareResults    []BackendStatus     `json:"hardware_results"`
	CheckedAtUTC       string              `json:"checked_at_utc"`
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

// DetectSystem probes media tools and runs real hardware backend capability checks.
func DetectSystem(ctx context.Context, ffprobeBin, ffmpegBin string) SystemProbeReport {
	now := time.Now().UTC().Format(time.RFC3339)
	report := SystemProbeReport{
		OS:            runtime.GOOS,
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

	report.HardwareCandidates = DiscoverHardwareCandidates(ctx)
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
		// Only VAAPI holds the verified hardware baseline; QSV/NVENC/RKMPP/V4L2 remain experimental.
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
			st.H264HWDecode = true
			st.H264HWEncode = true
			st.UsableV02 = true
			st.Reason = "已通过 1080p HEVC 10-bit 全硬件解码+VAAPI 编码实测"
		} else if isVAAPIDriverInitFailure(err.Error()) {
			st.TestOutputExcerpt = clipExcerpt(err.Error())
			st.Reason = formatVAAPIFailureReason(err.Error())
		} else {
			uploadArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-filter_hw_device", "va", "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-f", "null", "-"}
			if _, _, uErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, uploadArgs...); uErr == nil {
				st.H264HWEncode = true
				st.UsableV02 = true
				st.TestOutputExcerpt = clipExcerpt(err.Error())
				st.Reason = "通过软件解码 + VAAPI 硬编码（全硬解 10-bit VAAPI 滤镜失败已记录，运行时将分级回退）"
			} else {
				h264SamplePath := filepath.Join(tmpDir, "h264_8bit.mp4")
				decArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-hwaccel_device", "va", "-i", h264SamplePath, "-vf", "scale_vaapi=format=nv12,hwdownload,format=nv12", "-f", "null", "-"}
				if genH264Err := generate1080pH264Sample(ctx, ffmpegPath, h264SamplePath, 4); genH264Err == nil {
					if _, _, decErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, decArgs...); decErr == nil {
						st.H264HWDecode = true
						st.UsableV02 = true
						st.TestOutputExcerpt = clipExcerpt(uErr.Error())
						st.Reason = "已通过 1080p H.264 (8-bit) VAAPI 硬件解码+缩放实测（无硬编引擎，运行时将使用 VAAPI 硬解 + CPU 编码混合通道）"
					} else {
						st.TestOutputExcerpt = clipExcerpt(uErr.Error())
						st.Reason = formatVAAPIFailureReason(uErr.Error())
					}
				} else {
					st.TestOutputExcerpt = clipExcerpt(uErr.Error())
					st.Reason = formatVAAPIFailureReason(uErr.Error())
				}
			}
		}
		if st.H264HWEncode {
			// Check hevc_vaapi / av1_vaapi encode readiness when VAAPI encoding is supported.
			hevcArgs := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-filter_hw_device", "va", "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "hevc_vaapi", "-f", "null", "-"}
			if _, _, hErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, hevcArgs...); hErr == nil {
				st.HEVCHWEncode = true
			}
			av1Args := []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-filter_hw_device", "va", "-i", samplePath, "-vf", "format=nv12,hwupload", "-c:v", "av1_vaapi", "-f", "null", "-"}
			if _, _, aErr := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, av1Args...); aErr == nil {
				st.AV1HWEncode = true
			}
		}
		st.HDRToneMapSupported = hasString(hdrFilters, "tonemap_vaapi") || hasString(hdrFilters, "tonemap")

	case "QSV":
		var qsvArgs []string
		if strings.TrimSpace(st.DevicePath) != "" {
			qsvArgs = []string{"-v", "error", "-init_hw_device", "vaapi=va:" + st.DevicePath, "-init_hw_device", "qsv=hw@va", "-hwaccel", "qsv", "-i", samplePath, "-c:v", "h264_qsv", "-f", "null", "-"}
		} else {
			qsvArgs = []string{"-v", "error", "-init_hw_device", "qsv=hw", "-hwaccel", "qsv", "-i", samplePath, "-c:v", "h264_qsv", "-f", "null", "-"}
		}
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

	case "OMX":
		h264SamplePath := filepath.Join(tmpDir, "h264_omx.mp4")
		if genH264Err := generate1080pH264Sample(ctx, ffmpegPath, h264SamplePath, 4); genH264Err != nil {
			st.Reason = "生成 1080p H.264 样片失败: " + genH264Err.Error()
		} else {
			omxDecArgs := []string{"-v", "error", "-c:v", "h264_omx_dec", "-i", h264SamplePath, "-f", "null", "-"}
			if _, _, err := runFFmpegTimed(ctx, ffmpegPath, 8*time.Second, omxDecArgs...); err == nil {
				st.H264HWDecode = true
				st.UsableV02 = true
				st.Reason = "已通过 1080p H.264 OpenMAX IL 硬件解码实测（运行时将使用 OMX 硬解 + CPU 编码混合通道）"
			} else {
				st.TestOutputExcerpt = clipExcerpt(err.Error())
				st.Reason = "OpenMAX IL 硬件解码实测失败，运行时将使用软解回退"
			}
			omxEncArgs := []string{"-v", "error", "-f", "lavfi", "-i", "color=c=black:s=256x144:r=24", "-frames:v", "2", "-vf", "format=yuv420p", "-c:v", "h264_omx", "-f", "null", "-"}
			if _, _, encErr := runFFmpegTimed(ctx, ffmpegPath, 6*time.Second, omxEncArgs...); encErr == nil {
				st.H264HWEncode = true
			}
		}
	}

	st.ProbeDurationMs = time.Since(start).Milliseconds()
	return st
}

// RunHardwareBenchmark executes a 1080p HEVC 10-bit hardware vs software benchmark and compares process CPU usage.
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
	hevc10Generated := false
	if _, _, hevcGenErr := runFFmpegTimed(ctx, ffPath, 10*time.Second,
		"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24",
		"-frames:v", "12", "-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-preset", "ultrafast", samplePath,
	); hevcGenErr == nil {
		hevc10Generated = true
	} else if err := generate1080pH264Sample(ctx, ffPath, samplePath, 12); err != nil {
		res.EffectiveMode = "failed"
		res.Error = "生成测试样片失败: " + err.Error()
		res.Detail = res.Error
		return res
	}

	swInputArgs := []string{"-v", "error"}
	if hevc10Generated {
		swInputArgs = append(swInputArgs, "-c:v", "hevc")
	} else {
		swInputArgs = append(swInputArgs, "-c:v", "h264")
	}
	swInputArgs = append(swInputArgs, "-i", samplePath, "-vf", "format=yuv420p", "-c:v", "libx264", "-preset", preset, "-f", "null", "-")
	swWall, swCPU, swErr := runFFmpegTimed(ctx, ffPath, 20*time.Second, swInputArgs...)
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
			res.H264HWDecode = true
			res.H264HWEncode = true
			res.HWWallMs = w.Milliseconds()
			res.HWCPUMs = c.Milliseconds()
			res.Detail = "VAAPI 全硬件 10-bit 解码与 H.264 编码成功"
		} else if w2, c2, uErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
			"-v", "error", "-init_hw_device", "vaapi=va:"+res.DevicePath, "-filter_hw_device", "va",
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
			h264SamplePath := filepath.Join(tmpDir, "bench_h264.mp4")
			if genErr := generate1080pH264Sample(ctx, ffPath, h264SamplePath, 12); genErr == nil {
				swW, swC, swH264Err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
					"-v", "error", "-i", h264SamplePath, "-vf", "scale=1280:720:flags=bilinear,format=yuv420p", "-c:v", "libx264", "-preset", preset, "-f", "null", "-",
				)
				hwW, hwC, hwDecErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
					"-v", "error", "-init_hw_device", "vaapi=va:"+res.DevicePath, "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-hwaccel_device", "va",
					"-i", h264SamplePath, "-vf", "scale_vaapi=w=1280:h=720:format=nv12,hwdownload,format=nv12", "-c:v", "libx264", "-preset", preset, "-f", "null", "-",
				)
				if swH264Err == nil && hwDecErr == nil {
					res.Success = true
					res.EffectiveMode = "hw_decode"
					res.H264HWDecode = true
					res.SampleDescription = "1080p H.264 8-bit → 720p (yuv420p, 12 frames)"
					res.SWWallMs = swW.Milliseconds()
					res.SWCPUMs = swC.Milliseconds()
					res.HWWallMs = hwW.Milliseconds()
					res.HWCPUMs = hwC.Milliseconds()
					res.Error = clipExcerpt(uErr.Error())
					res.Detail = "硬件不支持 VAAPI 编码，已验证 H.264 VAAPI 硬解+硬缩放 + CPU 编码混合通道可用"
				} else {
					res.Success = true
					res.EffectiveMode = "sw_fallback"
					res.Error = clipExcerpt(uErr.Error())
					res.Detail = "VAAPI 失败，软解回退基准可用"
				}
			} else {
				res.Success = true
				res.EffectiveMode = "sw_fallback"
				res.Error = clipExcerpt(uErr.Error())
				res.Detail = "VAAPI 失败，软解回退基准可用"
			}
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
	case "OMX":
		h264SamplePath := filepath.Join(tmpDir, "bench_omx_h264.mp4")
		if genErr := generate1080pH264Sample(ctx, ffPath, h264SamplePath, 12); genErr == nil {
			swW, swC, swH264Err := runFFmpegTimed(ctx, ffPath, 20*time.Second,
				"-v", "error", "-c:v", "h264", "-i", h264SamplePath, "-vf", "scale=1280:720:flags=bilinear,format=yuv420p", "-c:v", "libx264", "-preset", preset, "-f", "null", "-",
			)
			hwW, hwC, hwDecErr := runFFmpegTimed(ctx, ffPath, 20*time.Second,
				"-v", "error", "-c:v", "h264_omx_dec", "-i", h264SamplePath, "-vf", "scale=1280:720:flags=bilinear,format=yuv420p", "-c:v", "libx264", "-preset", preset, "-f", "null", "-",
			)
			if swH264Err == nil && hwDecErr == nil {
				res.Success = true
				res.EffectiveMode = "hw_decode"
				res.H264HWDecode = true
				res.SampleDescription = "1080p H.264 8-bit → 720p (yuv420p, 12 frames)"
				res.SWWallMs = swW.Milliseconds()
				res.SWCPUMs = swC.Milliseconds()
				res.HWWallMs = hwW.Milliseconds()
				res.HWCPUMs = hwC.Milliseconds()
				res.Detail = "已验证 OpenMAX IL H.264 硬件解码 + CPU 编码混合通道可用"
			} else {
				res.Success = true
				res.EffectiveMode = "sw_fallback"
				if hwDecErr != nil {
					res.Error = clipExcerpt(hwDecErr.Error())
				} else if swH264Err != nil {
					res.Error = clipExcerpt(swH264Err.Error())
				}
				res.Detail = "OpenMAX IL 失败，已验证软解回退可用"
			}
		} else {
			res.Success = true
			res.EffectiveMode = "sw_fallback"
			res.Error = clipExcerpt(genErr.Error())
			res.Detail = "OpenMAX IL 测试样片生成失败，已验证软解回退可用"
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
	return generate1080pH264Sample(ctx, ffmpegPath, outPath, frames)
}

func generate1080pH264Sample(ctx context.Context, ffmpegPath, outPath string, frames int) error {
	_, _, err := runFFmpegTimed(ctx, ffmpegPath, 10*time.Second,
		"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24",
		"-frames:v", strconv.Itoa(frames), "-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast", outPath,
	)
	return err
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

func isVAAPIDriverInitFailure(errMsg string) bool {
	low := strings.ToLower(errMsg)
	return strings.Contains(low, "failed to initialise vaapi connection") ||
		strings.Contains(low, "failed to initialize vaapi connection") ||
		strings.Contains(low, "_drv_video.so init failed") ||
		strings.Contains(low, "va_opendriver() returns")
}

func formatVAAPIFailureReason(errMsg string) string {
	low := strings.ToLower(errMsg)
	if isVAAPIDriverInitFailure(errMsg) {
		if strings.Contains(low, "ihd_drv_video.so") || strings.Contains(low, "i965_drv_video.so") {
			return "VAAPI 驱动初始化失败（iHD/i965 驱动无法识别当前 Intel 核显，常见于 UOS/Debian 旧版 intel-media-va-driver 18.x 或 i965-va-driver 2.3 缺少该显卡 PCI ID 支持）：请升级 intel-media-va-driver（>= 20.x）或使用自带新版驱动的 Docker 镜像，当前将自动使用软解回退"
		}
		if strings.Contains(low, "radeonsi_drv_video.so") || strings.Contains(low, "r600_drv_video.so") {
			return "VAAPI 驱动初始化失败（AMD Mesa radeonsi/r600 驱动未能初始化，请确认已安装 mesa-va-drivers 与 libva2，且内核 amdgpu 驱动及 /dev/dri 权限正常），当前将自动使用软解回退"
		}
		return "VAAPI 驱动初始化失败（无法建立 VAAPI 连接，请检查显卡驱动与 /dev/dri 权限），当前将自动使用软解回退"
	}
	if strings.Contains(low, "no usable encoding entrypoint") || strings.Contains(low, "no support for codec") {
		return "VAAPI 编解码入口不可用（部分发行版默认 mesa-va-drivers 禁用了 H.264/HEVC 硬件编解码，如 Fedora/openSUSE 需安装 mesa-va-drivers-freeworld 或改用官方 Docker 镜像），运行时将自动回退"
	}
	return "VAAPI 硬解/硬编实测失败，运行时将使用软解回退"
}

func formatQSVFailureReason(errMsg string) string {
	if isQSVMFXDeviceError17(errMsg) {
		return "QSV 不可用（MFX_ERR_DEVICE_FAILED / -17）：缺少 libmfx-gen / onevpl-intel-gpu 运行时导致回退旧版 MediaSDK 1.35，建议安装 Intel VPL GPU 运行时或改用已验证的 VAAPI"
	}
	if isVAAPIDriverInitFailure(errMsg) {
		return "QSV 不可用（底层 Intel VA-API 驱动 iHD/i965 初始化失败，常见于旧版 intel-media-va-driver 缺少该显卡 PCI ID 支持）：请升级 intel-media-va-driver（>= 20.x）或使用自带新版驱动的 Docker 镜像"
	}
	return "QSV 初始化/转码实测失败: " + clipExcerpt(errMsg)
}

func formatQSVBenchmarkDetail(errMsg string) string {
	if isQSVMFXDeviceError17(errMsg) {
		return "QSV 初始化失败 (-17：缺少 libmfx-gen/onevpl-intel-gpu 运行时，已验证软解回退可用；Intel 核显建议优先使用 VAAPI)"
	}
	if isVAAPIDriverInitFailure(errMsg) {
		return "QSV 初始化失败（底层 Intel VA-API 驱动 iHD/i965 初始化失败，请升级 intel-media-va-driver >= 20.x；已验证软解回退可用）"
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

var canonicalCodecOrder = []string{
	"H.264",
	"HEVC",
	"HEVC 10-bit",
	"MPEG-2",
	"VC-1",
	"VP8",
	"VP9",
	"AV1",
}

// DiscoverHardwareCandidates scans all accessible GPUs and video acceleration devices on the host.
func DiscoverHardwareCandidates(ctx context.Context) []HardwareCandidate {
	return discoverHardwareCandidatesFrom(ctx, "/dev", "/sys/class/drm")
}

func discoverHardwareCandidatesFrom(ctx context.Context, devRoot, sysfsDRMRoot string) []HardwareCandidate {
	var out []HardwareCandidate

	// 1. All DRI render nodes (VAAPI + Intel QSV).
	driDir := filepath.Join(devRoot, "dri")
	if entries, err := os.ReadDir(driDir); err == nil {
		var renders []string
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "renderD") && isNodeOrDirAccessible(filepath.Join(driDir, ent.Name())) {
				renders = append(renders, ent.Name())
			}
		}
		sort.Strings(renders)
		for _, rn := range renders {
			devPath := filepath.Join(driDir, rn)
			vendor, driver, devName := describeDRIRenderNodeDetail(sysfsDRMRoot, rn)
			if !isDisplayOnlySoCDRM(vendor, driver) {
				out = append(out, HardwareCandidate{
					ID:         "vaapi:" + devPath,
					Backend:    "vaapi",
					DevicePath: devPath,
					DeviceName: devName,
					Label:      fmt.Sprintf("VAAPI · %s (%s)", devName, devPath),
				})
			}
			// Only expose QSV on Intel (0x8086 / i915 / xe).
			if vendor == "0x8086" || driver == "i915" || driver == "xe" {
				qsvName := devName
				if qsvName == "" {
					qsvName = "Intel GPU"
				}
				out = append(out, HardwareCandidate{
					ID:         "qsv:" + devPath,
					Backend:    "qsv",
					DevicePath: devPath,
					DeviceName: qsvName,
					Label:      fmt.Sprintf("Intel QSV · %s (%s)", qsvName, devPath),
				})
			}
		}
	}

	// 2. All NVIDIA GPU nodes (/dev/nvidia0, /dev/nvidia1, ...).
	if entries, err := os.ReadDir(devRoot); err == nil {
		var nvNodes []string
		for _, ent := range entries {
			name := ent.Name()
			if !strings.HasPrefix(name, "nvidia") {
				continue
			}
			suffix := strings.TrimPrefix(name, "nvidia")
			if suffix == "" || !isDigitsOnly(suffix) {
				continue
			}
			p := filepath.Join(devRoot, name)
			if isNodeOrDirAccessible(p) {
				nvNodes = append(nvNodes, name)
			}
		}
		sort.Strings(nvNodes)
		nvNames := queryNvidiaDeviceNames(ctx)
		for _, name := range nvNodes {
			idx := strings.TrimPrefix(name, "nvidia")
			devPath := filepath.Join(devRoot, name)
			devName := nvNames[idx]
			if devName == "" {
				devName = "NVIDIA GPU #" + idx
			}
			out = append(out, HardwareCandidate{
				ID:         "nvenc:" + devPath,
				Backend:    "nvenc",
				DevicePath: devPath,
				DeviceName: devName,
				Label:      fmt.Sprintf("NVIDIA NVENC · %s (%s)", devName, devPath),
			})
		}
	}

	// 3. Rockchip MPP/VPU nodes.
	if rkNode, _, rkErr := detectRockchipNodesFrom(
		rebasePaths(devRoot, rockchipVPUDeviceNodes),
		rebasePaths(devRoot, rockchipAuxDeviceNodes),
	); rkErr == nil && rkNode != "" {
		out = append(out, HardwareCandidate{
			ID:         "rkmpp:" + rkNode,
			Backend:    "rkmpp",
			DevicePath: rkNode,
			DeviceName: "Rockchip VPU/RGA",
			Label:      fmt.Sprintf("Rockchip MPP · %s", rkNode),
		})
	}

	// 4. HiSilicon / Kirin OpenMAX IL VDEC node (/dev/hi_vdec).
	hiVdec := filepath.Join(devRoot, "hi_vdec")
	if isNodeOrDirAccessible(hiVdec) {
		boardName := readDeviceTreeModel()
		if boardName == "" {
			boardName = "HiSilicon VDEC"
		}
		out = append(out, HardwareCandidate{
			ID:         "omx:" + hiVdec,
			Backend:    "omx",
			DevicePath: hiVdec,
			DeviceName: boardName,
			Label:      fmt.Sprintf("OpenMAX IL · %s (%s)", boardName, hiVdec),
		})
	}

	// 5. V4L2 M2M nodes (/dev/video10, /dev/video11, /dev/video12).
	for _, name := range []string{"video10", "video11", "video12"} {
		p := filepath.Join(devRoot, name)
		if isNodeOrDirAccessible(p) {
			out = append(out, HardwareCandidate{
				ID:         "v4l2:" + p,
				Backend:    "v4l2",
				DevicePath: p,
				DeviceName: "V4L2 M2M",
				Label:      fmt.Sprintf("V4L2 M2M · %s", p),
			})
		}
	}

	return out
}

func rebasePaths(devRoot string, paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if strings.HasPrefix(p, "/dev/") {
			out[i] = filepath.Join(devRoot, strings.TrimPrefix(p, "/dev/"))
		} else {
			out[i] = p
		}
	}
	return out
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isDisplayOnlySoCDRM(vendor, driver string) bool {
	if vendor != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "hisi-drm", "rockchip", "sun4i-drm", "meson", "vc4", "v3d", "armada-drm", "exynos", "imx-drm", "msm", "tegra", "pl111", "stm":
		return true
	default:
		return false
	}
}

func readDeviceTreeModel() string {
	b, err := os.ReadFile("/proc/device-tree/model")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", ""))
}

func describeDRIRenderNode(sysfsDRMRoot, renderName string) (vendor string, name string) {
	vendor, _, name = describeDRIRenderNodeDetail(sysfsDRMRoot, renderName)
	return vendor, name
}

func describeDRIRenderNodeDetail(sysfsDRMRoot, renderName string) (vendor string, driver string, name string) {
	if sysfsDRMRoot == "" || renderName == "" {
		return "", "", "DRM GPU"
	}
	devDir := filepath.Join(sysfsDRMRoot, renderName, "device")
	vendor = strings.ToLower(readTrimmedFile(filepath.Join(devDir, "vendor")))
	pciDev := strings.ToLower(readTrimmedFile(filepath.Join(devDir, "device")))

	pciID := ""
	if uevent := readTrimmedFile(filepath.Join(devDir, "uevent")); uevent != "" {
		for _, line := range strings.Split(uevent, "\n") {
			if strings.HasPrefix(line, "DRIVER=") {
				driver = strings.TrimSpace(strings.TrimPrefix(line, "DRIVER="))
			} else if strings.HasPrefix(line, "PCI_ID=") {
				pciID = strings.TrimSpace(strings.TrimPrefix(line, "PCI_ID="))
			}
		}
	}

	for _, fname := range []string{"product_name", "label"} {
		if v := readTrimmedFile(filepath.Join(devDir, fname)); v != "" {
			return vendor, driver, v
		}
	}

	vendorPrefix := "GPU"
	switch vendor {
	case "0x1002":
		vendorPrefix = "AMD GPU"
		pciDevHex := strings.TrimPrefix(strings.ToLower(pciDev), "0x")
		if pciDevHex == "" && pciID != "" {
			if parts := strings.SplitN(pciID, ":", 2); len(parts) == 2 {
				pciDevHex = strings.TrimPrefix(strings.ToLower(parts[1]), "0x")
			}
		}
		if model := lookupAMDPCIModelName(pciDevHex); model != "" {
			vendorPrefix = model
		}
	case "0x8086":
		vendorPrefix = "Intel GPU"
	case "0x10de":
		vendorPrefix = "NVIDIA GPU"
	default:
		if driver != "" {
			vendorPrefix = driver
		}
	}
	if pciID != "" {
		return vendor, driver, fmt.Sprintf("%s (%s)", vendorPrefix, pciID)
	}
	if vendor != "" && pciDev != "" {
		return vendor, driver, fmt.Sprintf("%s (%s:%s)", vendorPrefix, strings.TrimPrefix(vendor, "0x"), strings.TrimPrefix(pciDev, "0x"))
	}
	return vendor, driver, vendorPrefix
}

func lookupAMDPCIModelName(pciDev string) string {
	id := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pciDev)), "0x")
	switch id {
	case "15dd", "15d8":
		return "AMD Radeon Vega (Ryzen 2000/3000)"
	case "1636", "164c":
		return "AMD Radeon Vega (Ryzen 4000/5000)"
	case "1638", "15e7":
		return "AMD Radeon Vega (Ryzen 5000)"
	case "1506":
		return "AMD Radeon 610M"
	case "163f", "1435":
		return "AMD Radeon (Van Gogh)"
	case "1681":
		return "AMD Radeon 680M/660M"
	case "164e", "13c0":
		return "AMD Radeon Graphics (Ryzen 7000/9000)"
	case "15bf", "15c8", "1900":
		return "AMD Radeon 780M/760M"
	case "150e", "1586", "1114":
		return "AMD Radeon 890M/880M"
	default:
		return ""
	}
}

func queryNvidiaDeviceNames(ctx context.Context) map[string]string {
	out := make(map[string]string)
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		if _, sErr := os.Stat("/usr/bin/nvidia-smi"); sErr == nil {
			bin = "/usr/bin/nvidia-smi"
		} else {
			return out
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(cctx, bin, "--query-gpu=index,name", "--format=csv,noheader").Output()
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.SplitN(line, ",", 2)
		if len(parts) == 2 {
			idx := strings.TrimSpace(parts[0])
			name := strings.TrimSpace(parts[1])
			if idx != "" && name != "" {
				out[idx] = name
			}
		}
	}
	return out
}

// ProbeHardwareTarget probes a single user-selected (backend, devicePath) and returns its verified codec capability table.
func ProbeHardwareTarget(ctx context.Context, ffmpegBin, backend, devicePath string) BackendStatus {
	now := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(ffmpegBin) == "" {
		ffmpegBin = "ffmpeg"
	}
	bk := strings.ToUpper(strings.TrimSpace(backend))
	if bk == "" {
		bk = "VAAPI"
	}
	dev := strings.TrimSpace(devicePath)
	if dev == "" {
		switch bk {
		case "VAAPI", "QSV":
			if d, err := findAccessibleDRI(); err == nil {
				dev = d
			}
		case "NVENC":
			if d, err := findAccessibleNode([]string{"/dev/nvidia0", "/dev/nvidiactl"}); err == nil {
				dev = d
			}
		case "RKMPP":
			if d, _, err := detectRockchipNodes(); err == nil {
				dev = d
			}
		case "OMX":
			if d, err := findAccessibleNode([]string{"/dev/hi_vdec"}); err == nil {
				dev = d
			}
		case "V4L2":
			if d, err := findAccessibleNode([]string{"/dev/video10", "/dev/video11", "/dev/video12"}); err == nil {
				dev = d
			}
		}
	}

	st := BackendStatus{
		Backend:      bk,
		Tier:         "experimental",
		TierLabel:    "实验",
		DevicePath:   dev,
		CheckedAtUTC: now,
	}
	if bk == "VAAPI" {
		st.Tier = "verified"
		st.TierLabel = "已验证"
		st.DefaultEnabled = true
	}
	if strings.HasPrefix(dev, "/dev/dri/renderD") {
		_, st.DeviceName = describeDRIRenderNode("/sys/class/drm", filepath.Base(dev))
	} else if strings.HasPrefix(dev, "/dev/nvidia") {
		idx := strings.TrimPrefix(dev, "/dev/nvidia")
		if name := queryNvidiaDeviceNames(ctx)[idx]; name != "" {
			st.DeviceName = name
		}
	} else if bk == "OMX" {
		if m := readDeviceTreeModel(); m != "" {
			st.DeviceName = m
		} else {
			st.DeviceName = "HiSilicon VDEC"
		}
	}

	if dev == "" || !isNodeOrDirAccessible(dev) {
		st.Detected = false
		st.CodecCapabilities = buildEmptyCodecCapabilities()
		st.Reason = fmt.Sprintf("设备节点不可用: %s", dev)
		return st
	}
	st.Detected = true

	ffPath, err := exec.LookPath(ffmpegBin)
	if err != nil {
		st.CodecCapabilities = buildEmptyCodecCapabilities()
		st.Reason = fmt.Sprintf("未找到可用的 ffmpeg (%s)", ffmpegBin)
		return st
	}

	_, hdrFilters := detectFFmpegMediaCaps(ctx, ffPath)
	res := verifyBackendReal(ctx, ffPath, st, hdrFilters)
	if bk == "VAAPI" && res.UsableV02 {
		res.Tier = "verified"
		res.TierLabel = "已验证"
		res.DefaultEnabled = true
	}

	caps := probeBackendCodecMatrix(ctx, ffPath, res)
	res.CodecCapabilities = caps
	res.DecodeCodecs, res.EncodeCodecs = summarizeCodecCapabilities(caps)
	if bk == "VAAPI" {
		syncVAAPIStatusFromCapabilities(&res, caps)
	} else if bk == "OMX" {
		syncOMXStatusFromCapabilities(&res, caps)
	}
	return res
}

func syncOMXStatusFromCapabilities(st *BackendStatus, caps []CodecCapability) {
	hasDec := false
	hasEnc := false
	for _, c := range caps {
		if c.Decode {
			hasDec = true
		}
		if c.Encode {
			hasEnc = true
		}
		switch c.Codec {
		case "H.264":
			st.H264HWDecode = c.Decode
			st.H264HWEncode = c.Encode
		case "HEVC 10-bit":
			st.HEVC10BitHWDecode = c.Decode
		}
	}
	st.UsableV02 = hasDec || hasEnc
}

func buildEmptyCodecCapabilities() []CodecCapability {
	out := make([]CodecCapability, len(canonicalCodecOrder))
	for i, c := range canonicalCodecOrder {
		out[i] = CodecCapability{Codec: c}
	}
	return out
}

func summarizeCodecCapabilities(caps []CodecCapability) (dec, enc []string) {
	for _, c := range caps {
		if c.Decode {
			dec = append(dec, c.Codec)
		}
		if c.Encode {
			enc = append(enc, c.Codec)
		}
	}
	return dec, enc
}

func syncVAAPIStatusFromCapabilities(st *BackendStatus, caps []CodecCapability) {
	hasDec := false
	hasEnc := false
	for _, c := range caps {
		if c.Decode {
			hasDec = true
		}
		if c.Encode {
			hasEnc = true
		}
		switch c.Codec {
		case "H.264":
			st.H264HWDecode = c.Decode
			st.H264HWEncode = c.Encode
		case "HEVC":
			if c.Encode {
				st.HEVCHWEncode = true
			}
		case "HEVC 10-bit":
			st.HEVC10BitHWDecode = c.Decode
		case "AV1":
			if c.Encode {
				st.AV1HWEncode = true
			}
		}
	}
	st.UsableV02 = hasDec || hasEnc
}

func probeBackendCodecMatrix(ctx context.Context, ffPath string, st BackendStatus) []CodecCapability {
	switch st.Backend {
	case "VAAPI":
		if !st.UsableV02 && isVAAPIDriverInitFailure(st.TestOutputExcerpt) {
			return buildEmptyCodecCapabilities()
		}
		if caps, ok := probeVAAPICodecsViaVAInfo(ctx, st.DevicePath); ok {
			return caps
		}
		return probeVAAPICodecsViaFFmpeg(ctx, ffPath, st.DevicePath)
	case "QSV":
		return probeQSVOrNVENCMatrix(ctx, ffPath, st, true)
	case "NVENC":
		return probeQSVOrNVENCMatrix(ctx, ffPath, st, false)
	case "RKMPP":
		caps := buildEmptyCodecCapabilities()
		for i := range caps {
			switch caps[i].Codec {
			case "H.264":
				caps[i].Decode = st.HEVC10BitHWDecode
				caps[i].Encode = st.H264HWEncode
			case "HEVC":
				caps[i].Decode = st.HEVC10BitHWDecode
				caps[i].Encode = st.HEVCHWEncode
			case "HEVC 10-bit", "VP9":
				caps[i].Decode = st.HEVC10BitHWDecode
			}
		}
		return caps
	case "V4L2":
		caps := buildEmptyCodecCapabilities()
		for i := range caps {
			if caps[i].Codec == "H.264" {
				caps[i].Encode = st.H264HWEncode
			}
		}
		return caps
	case "OMX":
		return probeOMXCodecsViaFFmpeg(ctx, ffPath)
	default:
		return buildEmptyCodecCapabilities()
	}
}

func probeOMXCodecsViaFFmpeg(ctx context.Context, ffPath string) []CodecCapability {
	caps := buildEmptyCodecCapabilities()
	tmpDir, err := os.MkdirTemp("", "yijie-omxcodecs-*")
	if err != nil {
		return caps
	}
	defer os.RemoveAll(tmpDir)

	type decSpec struct {
		codec   string
		decoder string
		ext     string
		encArgs []string
	}
	decSpecs := []decSpec{
		{codec: "H.264", decoder: "h264_omx_dec", ext: "mp4", encArgs: []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast"}},
		{codec: "HEVC", decoder: "hevc_omx_dec", ext: "mp4", encArgs: []string{"-c:v", "libx265", "-pix_fmt", "yuv420p", "-preset", "ultrafast"}},
		{codec: "HEVC 10-bit", decoder: "hevc_omx_dec", ext: "mp4", encArgs: []string{"-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-preset", "ultrafast"}},
		{codec: "MPEG-2", decoder: "mpeg2_omx_dec", ext: "mpg", encArgs: []string{"-c:v", "mpeg2video", "-pix_fmt", "yuv420p"}},
		{codec: "VP8", decoder: "vp8_omx_dec", ext: "webm", encArgs: []string{"-c:v", "libvpx"}},
		{codec: "VP9", decoder: "vp9_omx_dec", ext: "webm", encArgs: []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8"}},
	}

	decOK := make(map[string]bool)
	encOK := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)

	for _, ds := range decSpecs {
		ds := ds
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			sample := filepath.Join(tmpDir, strings.ReplaceAll(ds.codec, " ", "_")+"."+ds.ext)
			genArgs := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=256x144:r=24", "-frames:v", "2"}, ds.encArgs...)
			genArgs = append(genArgs, sample)
			if _, _, gErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, genArgs...); gErr != nil {
				return
			}
			decArgs := []string{"-v", "error", "-c:v", ds.decoder, "-i", sample, "-f", "null", "-"}
			if _, _, dErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, decArgs...); dErr == nil {
				mu.Lock()
				decOK[ds.codec] = true
				mu.Unlock()
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		sem <- struct{}{}
		defer func() { <-sem }()

		encArgs := []string{"-v", "error", "-f", "lavfi", "-i", "color=c=black:s=256x144:r=24", "-frames:v", "2", "-vf", "format=yuv420p", "-c:v", "h264_omx", "-f", "null", "-"}
		if _, _, eErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, encArgs...); eErr == nil {
			mu.Lock()
			encOK["H.264"] = true
			mu.Unlock()
		}
	}()

	wg.Wait()

	for i := range caps {
		caps[i].Decode = decOK[caps[i].Codec]
		caps[i].Encode = encOK[caps[i].Codec]
	}
	return caps
}

func probeVAAPICodecsViaVAInfo(ctx context.Context, devicePath string) ([]CodecCapability, bool) {
	if devicePath == "" {
		return nil, false
	}
	var bin string
	for _, cand := range []string{"vainfo", "/usr/lib/jellyfin-ffmpeg/vainfo"} {
		if p, err := exec.LookPath(cand); err == nil {
			bin = p
			break
		}
	}
	if bin == "" {
		return nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "--display", "drm", "--device", devicePath).CombinedOutput()
	if err != nil {
		return nil, false
	}
	caps := parseVAInfoOutput(string(out))
	any := false
	for _, c := range caps {
		if c.Decode || c.Encode {
			any = true
			break
		}
	}
	return caps, any
}

func parseVAInfoOutput(raw string) []CodecCapability {
	decSet := map[string]bool{}
	encSet := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "VAProfile") {
			continue
		}
		parts := strings.SplitN(trim, ":", 2)
		if len(parts) != 2 {
			continue
		}
		profile := strings.TrimSpace(parts[0])
		entry := strings.TrimSpace(parts[1])

		codec := ""
		switch {
		case strings.HasPrefix(profile, "VAProfileH264"):
			codec = "H.264"
		case profile == "VAProfileHEVCMain10" || profile == "VAProfileHEVCMain12":
			codec = "HEVC 10-bit"
		case strings.HasPrefix(profile, "VAProfileHEVC"):
			codec = "HEVC"
		case strings.HasPrefix(profile, "VAProfileMPEG2"):
			codec = "MPEG-2"
		case strings.HasPrefix(profile, "VAProfileVC1"):
			codec = "VC-1"
		case strings.HasPrefix(profile, "VAProfileVP8"):
			codec = "VP8"
		case strings.HasPrefix(profile, "VAProfileVP9"):
			codec = "VP9"
		case strings.HasPrefix(profile, "VAProfileAV1"):
			codec = "AV1"
		}
		if codec == "" {
			continue
		}
		if strings.Contains(entry, "VAEntrypointVLD") {
			decSet[codec] = true
		}
		if strings.Contains(entry, "VAEntrypointEncSlice") {
			encSet[codec] = true
		}
	}
	caps := buildEmptyCodecCapabilities()
	for i := range caps {
		caps[i].Decode = decSet[caps[i].Codec]
		caps[i].Encode = encSet[caps[i].Codec]
	}
	return caps
}

func probeVAAPICodecsViaFFmpeg(ctx context.Context, ffPath, devicePath string) []CodecCapability {
	caps := buildEmptyCodecCapabilities()
	tmpDir, err := os.MkdirTemp("", "yijie-vacodecs-*")
	if err != nil {
		return caps
	}
	defer os.RemoveAll(tmpDir)

	type decSpec struct {
		codec   string
		ext     string
		encArgs []string
	}
	decSpecs := []decSpec{
		{codec: "H.264", ext: "mp4", encArgs: []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "ultrafast"}},
		{codec: "HEVC", ext: "mp4", encArgs: []string{"-c:v", "libx265", "-pix_fmt", "yuv420p", "-preset", "ultrafast"}},
		{codec: "HEVC 10-bit", ext: "mp4", encArgs: []string{"-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-preset", "ultrafast"}},
		{codec: "MPEG-2", ext: "mpg", encArgs: []string{"-c:v", "mpeg2video", "-pix_fmt", "yuv420p"}},
		{codec: "VP8", ext: "webm", encArgs: []string{"-c:v", "libvpx"}},
		{codec: "VP9", ext: "webm", encArgs: []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8"}},
		{codec: "AV1", ext: "ivf", encArgs: []string{"-c:v", "libsvtav1", "-preset", "12", "-pix_fmt", "yuv420p"}},
	}

	type encSpec struct {
		codec   string
		encoder string
	}
	encSpecs := []encSpec{
		{codec: "H.264", encoder: "h264_vaapi"},
		{codec: "HEVC", encoder: "hevc_vaapi"},
		{codec: "VP9", encoder: "vp9_vaapi"},
		{codec: "AV1", encoder: "av1_vaapi"},
	}

	decOK := make(map[string]bool)
	encOK := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)

	for _, ds := range decSpecs {
		ds := ds
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			sample := filepath.Join(tmpDir, strings.ReplaceAll(ds.codec, " ", "_")+"."+ds.ext)
			genArgs := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "color=c=black:s=256x144:r=24", "-frames:v", "2"}, ds.encArgs...)
			genArgs = append(genArgs, sample)
			if _, _, gErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, genArgs...); gErr != nil {
				return
			}
			decArgs := []string{
				"-v", "error",
				"-init_hw_device", "vaapi=va:" + devicePath,
				"-hwaccel", "vaapi",
				"-hwaccel_output_format", "vaapi",
				"-hwaccel_device", "va",
				"-i", sample,
				"-vf", "scale_vaapi=format=nv12,hwdownload,format=nv12",
				"-f", "null", "-",
			}
			if _, _, dErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, decArgs...); dErr == nil {
				mu.Lock()
				decOK[ds.codec] = true
				mu.Unlock()
			}
		}()
	}

	for _, es := range encSpecs {
		es := es
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			encArgs := []string{
				"-v", "error",
				"-init_hw_device", "vaapi=va:" + devicePath,
				"-filter_hw_device", "va",
				"-f", "lavfi", "-i", "color=c=black:s=256x144:r=24",
				"-frames:v", "2",
				"-vf", "format=nv12,hwupload",
				"-c:v", es.encoder,
				"-f", "null", "-",
			}
			if _, _, eErr := runFFmpegTimed(ctx, ffPath, 6*time.Second, encArgs...); eErr == nil {
				mu.Lock()
				encOK[es.codec] = true
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	for i := range caps {
		caps[i].Decode = decOK[caps[i].Codec]
		caps[i].Encode = encOK[caps[i].Codec]
	}
	return caps
}

func probeQSVOrNVENCMatrix(ctx context.Context, ffPath string, st BackendStatus, isQSV bool) []CodecCapability {
	caps := buildEmptyCodecCapabilities()
	if !st.UsableV02 {
		return caps
	}
	var encodersTxt string
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if out, err := exec.CommandContext(cctx, ffPath, "-hide_banner", "-encoders").Output(); err == nil {
		encodersTxt = string(out)
	}
	cancel()

	for i := range caps {
		switch caps[i].Codec {
		case "H.264":
			caps[i].Decode = true
			caps[i].Encode = st.H264HWEncode
		case "HEVC":
			caps[i].Decode = st.HEVC10BitHWDecode
			if isQSV {
				caps[i].Encode = strings.Contains(encodersTxt, "hevc_qsv")
			} else {
				caps[i].Encode = strings.Contains(encodersTxt, "hevc_nvenc")
			}
		case "HEVC 10-bit":
			caps[i].Decode = st.HEVC10BitHWDecode
		case "MPEG-2", "VP9":
			caps[i].Decode = st.HEVC10BitHWDecode
		case "AV1":
			if isQSV {
				caps[i].Encode = strings.Contains(encodersTxt, "av1_qsv")
			} else {
				caps[i].Encode = strings.Contains(encodersTxt, "av1_nvenc")
			}
		}
	}
	return caps
}
