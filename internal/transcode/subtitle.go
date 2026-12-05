package transcode

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	reSRTTimestamp = regexp.MustCompile(`(\d{2}:\d{2}:\d{2}),(\d{3})`)
	reVTTTimestamp = regexp.MustCompile(`(\d{2}:\d{2}:\d{2})\.(\d{3})`)
)

// ConvertSubtitleFile converts an external SRT or VTT subtitle file into targetFormat ("srt" or "vtt") while preserving UTF-8 and CJK timestamps (D25 / FR-52).
func ConvertSubtitleFile(path, sourceCodec, targetFormat string) ([]byte, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	src := strings.ToLower(strings.TrimSpace(sourceCodec))
	dst := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(targetFormat), "."))
	content := strings.TrimPrefix(string(raw), "\uFEFF") // strip UTF-8 BOM if present

	switch dst {
	case "vtt":
		if src == "vtt" {
			return []byte(content), "text/vtt; charset=utf-8", nil
		}
		converted := srtToVTT(content)
		return []byte(converted), "text/vtt; charset=utf-8", nil
	case "srt":
		if src == "srt" {
			return []byte(content), "application/x-subrip; charset=utf-8", nil
		}
		converted := vttToSRT(content)
		return []byte(converted), "application/x-subrip; charset=utf-8", nil
	case "ass", "ssa":
		return []byte(content), "text/plain; charset=utf-8", nil
	default:
		if src == "ass" || src == "ssa" {
			return []byte(content), "text/plain; charset=utf-8", nil
		}
		if src == "vtt" {
			return []byte(content), "text/vtt; charset=utf-8", nil
		}
		return []byte(content), "application/x-subrip; charset=utf-8", nil
	}
}

func srtToVTT(srt string) string {
	normalized := strings.ReplaceAll(srt, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines)+2)
	out = append(out, "WEBVTT", "")
	for _, line := range lines {
		out = append(out, reSRTTimestamp.ReplaceAllString(line, "$1.$2"))
	}
	return strings.Join(out, "\n")
}

func vttToSRT(vtt string) string {
	normalized := strings.ReplaceAll(vtt, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var cues []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		cues = append(cues, strings.Join(cur, "\n"))
		cur = nil
	}
	skipHeader := true
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if skipHeader {
			if trim == "" {
				skipHeader = false
			}
			continue
		}
		if trim == "" {
			flush()
			continue
		}
		cur = append(cur, reVTTTimestamp.ReplaceAllString(line, "$1,$2"))
	}
	flush()
	out := make([]string, 0, len(cues))
	for i, c := range cues {
		out = append(out, fmt.Sprintf("%d\n%s", i+1, c))
	}
	return strings.Join(out, "\n\n") + "\n"
}
