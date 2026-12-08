package transcode

import "math"

// AdaptiveProfile represents one HLS adaptive bitrate/resolution variant rung.
type AdaptiveProfile struct {
	Name           string `json:"name"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	VideoBitrate   int64  `json:"video_bitrate"`
	AudioBitrate   int64  `json:"audio_bitrate"`
	TotalBandwidth int64  `json:"total_bandwidth"`
}

// AdaptiveTarget holds the resolved output dimensions, non-upscaling caps, and bitrates for a transcode session.
type AdaptiveTarget struct {
	Width        int
	Height       int
	CapWidth     int
	CapHeight    int
	VideoBitrate int64
	AudioBitrate int64
}

var defaultAdaptiveLadder = []AdaptiveProfile{
	{Name: "2160p", Width: 3840, Height: 2160, VideoBitrate: 14_000_000, AudioBitrate: 192_000, TotalBandwidth: 14_192_000},
	{Name: "1080p-high", Width: 1920, Height: 1080, VideoBitrate: 8_000_000, AudioBitrate: 192_000, TotalBandwidth: 8_192_000},
	{Name: "1080p", Width: 1920, Height: 1080, VideoBitrate: 4_500_000, AudioBitrate: 128_000, TotalBandwidth: 4_628_000},
	{Name: "720p", Width: 1280, Height: 720, VideoBitrate: 2_500_000, AudioBitrate: 128_000, TotalBandwidth: 2_628_000},
	{Name: "480p", Width: 854, Height: 480, VideoBitrate: 1_200_000, AudioBitrate: 96_000, TotalBandwidth: 1_296_000},
	{Name: "360p", Width: 640, Height: 360, VideoBitrate: 600_000, AudioBitrate: 64_000, TotalBandwidth: 664_000},
}

// SelectAdaptiveTarget computes an aspect-preserving, never-upscaling target resolution
// and balanced video/audio bitrate allocation from client bandwidth and dimension caps.
func SelectAdaptiveTarget(srcW, srcH int, maxBitrate int64, maxW, maxH int) AdaptiveTarget {
	var target AdaptiveTarget

	if maxBitrate > 0 {
		target.AudioBitrate = selectAudioBitrate(maxBitrate)
		v := maxBitrate - target.AudioBitrate
		minVideo := maxBitrate * 75 / 100
		if minVideo < 96_000 {
			minVideo = 96_000
		}
		if v < minVideo {
			v = minVideo
		}
		target.VideoBitrate = v
	} else {
		target.AudioBitrate = 128_000
	}

	capW, capH := resolutionCapForBitrate(maxBitrate)
	if maxW > 0 && (capW == 0 || maxW < capW) {
		capW = maxW
	}
	if maxH > 0 && (capH == 0 || maxH < capH) {
		capH = maxH
	}

	target.CapWidth = capW
	target.CapHeight = capH
	if (capW > 0 || capH > 0) && srcW > 0 && srcH > 0 {
		target.Width, target.Height = fitBoxEven(srcW, srcH, capW, capH)
	} else if srcW <= 0 && srcH <= 0 && (maxW > 0 || maxH > 0) {
		// Only apply fixed target dimensions when caller explicitly requested MaxWidth/MaxHeight.
		target.Width, target.Height = fitBoxEven(0, 0, maxW, maxH)
	}
	return target
}

// BuildAdaptiveLadder returns descending HLS ABR variants bounded by source dimensions,
// source bitrate, and client network/dimension limits.
func BuildAdaptiveLadder(srcW, srcH int, srcBitrate, maxBitrate int64, maxW, maxH int) []AdaptiveProfile {
	var out []AdaptiveProfile
	seen := make(map[int64]bool)

	for _, rung := range defaultAdaptiveLadder {
		// Only discard a rung on bitrate when it exceeds an explicit client maxBitrate cap.
		if maxBitrate > 0 && rung.TotalBandwidth > maxBitrate {
			continue
		}
		if maxW > 0 && rung.Width > maxW {
			continue
		}
		if maxH > 0 && rung.Height > maxH {
			continue
		}
		// Never include a rung larger than source resolution when source dims are known.
		// Require BOTH width and height to exceed source so widescreen movies (e.g. 1920x800, 3840x1600)
		// keep their native 1080p / 2160p tier.
		if srcW > 0 && srcH > 0 {
			if rung.Height > srcH && rung.Width > srcW {
				continue
			}
		}
		w, h := fitBoxEven(srcW, srcH, rung.Width, rung.Height)
		if w <= 0 || h <= 0 {
			w, h = rung.Width, rung.Height
		}

		vBps := rung.VideoBitrate
		aBps := rung.AudioBitrate
		totalBps := rung.TotalBandwidth
		// For efficient HEVC/AV1 sources whose bitrate is lower than a rung's default H.264 target,
		// clamp the rung's bandwidth down to srcBitrate instead of discarding the resolution tier.
		if srcBitrate > 0 && totalBps > srcBitrate {
			aBps = selectAudioBitrate(srcBitrate)
			if aBps >= srcBitrate/2 {
				aBps = 64_000
			}
			vBps = srcBitrate - aBps
			if vBps < 96_000 {
				vBps = 96_000
			}
			totalBps = vBps + aBps
		}

		// Key deduplication on dimensions + bitrate so same-res tiers (1080p-high/1080p) stay distinct
		// unless both were clamped to the exact same bandwidth.
		key := (int64(w) << 40) | (int64(h) << 24) | totalBps
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AdaptiveProfile{
			Name:           rung.Name,
			Width:          w,
			Height:         h,
			VideoBitrate:   vBps,
			AudioBitrate:   aBps,
			TotalBandwidth: totalBps,
		})
	}

	if len(out) == 0 {
		fallbackMax := maxBitrate
		if srcBitrate > 0 && (fallbackMax <= 0 || srcBitrate < fallbackMax) {
			fallbackMax = srcBitrate
		}
		if fallbackMax <= 0 {
			fallbackMax = 2_500_000
		}
		tgt := SelectAdaptiveTarget(srcW, srcH, fallbackMax, maxW, maxH)
		w, h := tgt.Width, tgt.Height
		if w <= 0 || h <= 0 {
			w, h = 640, 360
		}
		vBps := tgt.VideoBitrate
		if vBps <= 0 {
			vBps = 600_000
		}
		aBps := tgt.AudioBitrate
		if aBps <= 0 {
			aBps = 64_000
		}
		out = append(out, AdaptiveProfile{
			Name:           "adaptive",
			Width:          w,
			Height:         h,
			VideoBitrate:   vBps,
			AudioBitrate:   aBps,
			TotalBandwidth: vBps + aBps,
		})
	}
	return out
}

func selectAudioBitrate(totalBps int64) int64 {
	switch {
	case totalBps >= 6_000_000:
		return 192_000
	case totalBps >= 1_500_000:
		return 128_000
	case totalBps >= 700_000:
		return 96_000
	default:
		return 64_000
	}
}

func resolutionCapForBitrate(bps int64) (int, int) {
	if bps <= 0 {
		return 0, 0
	}
	switch {
	case bps >= 12_000_000:
		return 3840, 2160
	case bps >= 4_000_000:
		return 1920, 1080
	case bps >= 2_000_000:
		return 1280, 720
	case bps >= 900_000:
		return 854, 480
	default:
		return 640, 360
	}
}

// fitBoxEven scales (srcW, srcH) down to fit within (capW, capH) without upscaling,
// returning even dimensions (>= 2) suitable for YUV420 encoders.
func fitBoxEven(srcW, srcH, capW, capH int) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		if capW > 0 && capH > 0 {
			return makeEven(capW), makeEven(capH)
		}
		if capH > 0 {
			return makeEven(capH * 16 / 9), makeEven(capH)
		}
		if capW > 0 {
			return makeEven(capW), makeEven(capW * 9 / 16)
		}
		return 0, 0
	}

	if capW <= 0 {
		capW = srcW
	}
	if capH <= 0 {
		capH = srcH
	}

	// Never upscale beyond source resolution.
	if srcW <= capW && srcH <= capH {
		return makeEven(srcW), makeEven(srcH)
	}

	// Compare srcW/srcH against capW/capH using cross-multiplication to avoid precision drift.
	if int64(srcW)*int64(capH) >= int64(capW)*int64(srcH) {
		w := capW
		h := roundEvenClamped(float64(srcH)*float64(capW)/float64(srcW), capH)
		return makeEven(w), h
	}
	h := capH
	w := roundEvenClamped(float64(srcW)*float64(capH)/float64(srcH), capW)
	return w, makeEven(h)
}

func roundEvenClamped(v float64, maxVal int) int {
	n := int(math.Round(v))
	if n%2 != 0 {
		if maxVal <= 0 || n+1 <= maxVal {
			n++
		} else {
			n--
		}
	}
	if maxVal > 0 && n > maxVal {
		n = makeEven(maxVal)
	}
	if n < 2 {
		return 2
	}
	return n
}

func makeEven(v int) int {
	if v <= 2 {
		return 2
	}
	if v%2 != 0 {
		v--
	}
	if v < 2 {
		return 2
	}
	return v
}
