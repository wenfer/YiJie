package transcode

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	reSRTTimestamp   = regexp.MustCompile(`(\d{2}:\d{2}:\d{2}),(\d{3})`)
	reVTTTimestamp   = regexp.MustCompile(`(\d{2}:\d{2}:\d{2})\.(\d{3})`)
	reASSOverrideTag = regexp.MustCompile(`\{[^}]*\}`)
)

// ConvertSubtitleFile converts an external SRT, ASS/SSA, or VTT subtitle file into targetFormat ("srt" or "vtt") while preserving UTF-8 and CJK timestamps (D25 / FR-52).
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
		if src == "ass" || src == "ssa" {
			return []byte(ASSToVTT(content)), "text/vtt; charset=utf-8", nil
		}
		return []byte(SRTToVTT(content)), "text/vtt; charset=utf-8", nil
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

// SRTToVTT converts an SRT subtitle document into WebVTT format.
func SRTToVTT(srt string) string {
	normalized := strings.ReplaceAll(strings.TrimPrefix(srt, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines)+2)
	out = append(out, "WEBVTT", "")
	for _, line := range lines {
		out = append(out, reSRTTimestamp.ReplaceAllString(line, "$1.$2"))
	}
	return strings.Join(out, "\n")
}

// ASSToVTT converts an ASS/SSA subtitle document into WebVTT format, stripping override tags and preserving multiline text.
func ASSToVTT(ass string) string {
	normalized := strings.ReplaceAll(strings.TrimPrefix(ass, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	type cue struct {
		startSec float64
		startVTT string
		endVTT   string
		text     string
		seq      int
	}

	inEvents := false
	startIdx, endIdx, textIdx := 1, 2, 9
	fieldCount := 10
	var cues []cue

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inEvents = strings.EqualFold(line, "[Events]")
			continue
		}
		if !inEvents {
			continue
		}
		if len(line) > 7 && strings.EqualFold(line[:7], "Format:") {
			cols := strings.Split(line[7:], ",")
			fieldCount = len(cols)
			for i, col := range cols {
				switch strings.ToLower(strings.TrimSpace(col)) {
				case "start":
					startIdx = i
				case "end":
					endIdx = i
				case "text":
					textIdx = i
				}
			}
			continue
		}
		if len(line) > 9 && strings.EqualFold(line[:9], "Dialogue:") {
			if fieldCount < textIdx+1 {
				fieldCount = textIdx + 1
			}
			parts := strings.SplitN(strings.TrimSpace(line[9:]), ",", fieldCount)
			if len(parts) <= textIdx {
				continue
			}
			startSec, startVTT, ok1 := parseASSTime(parts[startIdx])
			endSec, endVTT, ok2 := parseASSTime(parts[endIdx])
			if !ok1 || !ok2 || endSec <= startSec {
				continue
			}
			txt := reASSOverrideTag.ReplaceAllString(parts[textIdx], "")
			txt = strings.ReplaceAll(txt, `\N`, "\n")
			txt = strings.ReplaceAll(txt, `\n`, "\n")
			txt = strings.ReplaceAll(txt, `\h`, " ")
			txt = strings.TrimSpace(txt)
			if txt == "" {
				continue
			}
			cues = append(cues, cue{
				startSec: startSec,
				startVTT: startVTT,
				endVTT:   endVTT,
				text:     txt,
				seq:      len(cues),
			})
		}
	}

	sort.SliceStable(cues, func(i, j int) bool {
		if cues[i].startSec != cues[j].startSec {
			return cues[i].startSec < cues[j].startSec
		}
		return cues[i].seq < cues[j].seq
	})

	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		b.WriteString(c.startVTT)
		b.WriteString(" --> ")
		b.WriteString(c.endVTT)
		b.WriteString("\n")
		b.WriteString(c.text)
		b.WriteString("\n\n")
	}
	return b.String()
}

func parseASSTime(raw string) (float64, string, bool) {
	s := strings.TrimSpace(raw)
	colonParts := strings.Split(s, ":")
	if len(colonParts) != 3 {
		return 0, "", false
	}
	h, err1 := strconv.Atoi(colonParts[0])
	m, err2 := strconv.Atoi(colonParts[1])
	secParts := strings.Split(colonParts[2], ".")
	if err1 != nil || err2 != nil || len(secParts) != 2 {
		return 0, "", false
	}
	sec, err3 := strconv.Atoi(secParts[0])
	fracStr := secParts[1]
	if len(fracStr) > 3 {
		fracStr = fracStr[:3]
	}
	fracVal, err4 := strconv.Atoi(fracStr)
	if err3 != nil || err4 != nil {
		return 0, "", false
	}
	ms := fracVal
	switch len(secParts[1]) {
	case 1:
		ms = fracVal * 100
	case 2:
		ms = fracVal * 10
	}
	totalSec := float64(h*3600+m*60+sec) + float64(ms)/1000.0
	return totalSec, fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, sec, ms), true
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
