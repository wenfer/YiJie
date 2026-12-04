package livetv

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type ParsedChannel struct {
	Name          string
	GroupTitle    string
	ChannelNumber string
	TVGID         string
	TVGName       string
	LogoURL       string
	StreamURL     string
	Headers       map[string]string
}

type ParsedPlaylist struct {
	EPGURL   string
	Channels []ParsedChannel
}

var reAttr = regexp.MustCompile(`([A-Za-z0-9_-]+)=("([^"]*)"|'([^']*)'|([^\s,]*))`)

// ParsePlaylist parses standard M3U/M3U8 playlists and Chinese TXT (#genre#) channel lists.
func ParsePlaylist(raw string) ParsedPlaylist {
	clean := strings.TrimPrefix(raw, "\xEF\xBB\xBF")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	lines := strings.Split(clean, "\n")

	isM3U := false
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#EXTM3U") || strings.HasPrefix(t, "#EXTINF") {
			isM3U = true
			break
		}
	}

	var out ParsedPlaylist
	if isM3U {
		out = parseM3U(lines)
	} else {
		out = parseTXT(lines)
	}

	// Deduplicate identical (Name, StreamURL) pairs and fill missing group/channel numbers.
	dedup := make([]ParsedChannel, 0, len(out.Channels))
	seen := make(map[string]bool, len(out.Channels))
	seq := 1
	for _, ch := range out.Channels {
		ch.Name = strings.TrimSpace(ch.Name)
		ch.StreamURL = strings.TrimSpace(ch.StreamURL)
		if ch.StreamURL == "" {
			continue
		}
		if ch.Name == "" {
			ch.Name = "频道 " + strconv.Itoa(seq)
		}
		if strings.TrimSpace(ch.GroupTitle) == "" {
			ch.GroupTitle = "未分组"
		} else {
			ch.GroupTitle = strings.TrimSpace(ch.GroupTitle)
		}
		key := ch.Name + "\x00" + ch.StreamURL
		if seen[key] {
			continue
		}
		seen[key] = true
		if strings.TrimSpace(ch.ChannelNumber) == "" {
			ch.ChannelNumber = strconv.Itoa(seq)
		}
		seq++
		dedup = append(dedup, ch)
	}
	out.Channels = dedup
	return out
}

func parseM3U(lines []string) ParsedPlaylist {
	var res ParsedPlaylist
	var cur *ParsedChannel

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTM3U") {
			attrs := parseAttrs(line)
			if v := firstNonEmpty(attrs["x-tvg-url"], attrs["url-tvg"]); v != "" {
				res.EPGURL = v
			}
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			attrs, title := parseExtInf(line)
			ch := ParsedChannel{
				Name:          title,
				GroupTitle:    attrs["group-title"],
				ChannelNumber: firstNonEmpty(attrs["tvg-chno"], attrs["channel-id"]),
				TVGID:         attrs["tvg-id"],
				TVGName:       attrs["tvg-name"],
				LogoURL:       attrs["tvg-logo"],
				Headers:       make(map[string]string),
			}
			if ch.Name == "" {
				ch.Name = ch.TVGName
			}
			cur = &ch
			continue
		}
		if strings.HasPrefix(line, "#EXTGRP:") {
			if cur != nil {
				g := strings.TrimSpace(strings.TrimPrefix(line, "#EXTGRP:"))
				if g != "" {
					cur.GroupTitle = g
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#EXTVLCOPT:") {
			if cur != nil {
				opt := strings.TrimSpace(strings.TrimPrefix(line, "#EXTVLCOPT:"))
				if idx := strings.Index(opt, "="); idx > 0 {
					k := strings.ToLower(strings.TrimSpace(opt[:idx]))
					v := strings.TrimSpace(opt[idx+1:])
					switch k {
					case "http-user-agent":
						cur.Headers["User-Agent"] = v
					case "http-referrer", "http-referer":
						cur.Headers["Referer"] = v
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}

		streamURL, pipeHeaders := splitPipeHeaders(line)
		if !isSupportedStreamURL(streamURL) {
			cur = nil
			continue
		}
		if cur == nil {
			cur = &ParsedChannel{Headers: make(map[string]string)}
		}
		for hk, hv := range pipeHeaders {
			cur.Headers[hk] = hv
		}
		cur.StreamURL = streamURL
		if len(cur.Headers) == 0 {
			cur.Headers = nil
		}
		res.Channels = append(res.Channels, *cur)
		cur = nil
	}
	return res
}

func parseTXT(lines []string) ParsedPlaylist {
	var res ParsedPlaylist
	currentGroup := "未分组"

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		// Group header: "央视,#genre#" or "央视频道 , #genre#"
		if strings.Contains(line, "#genre#") {
			idx := strings.Index(line, ",")
			if idx > 0 {
				grp := strings.TrimSpace(line[:idx])
				if grp != "" {
					currentGroup = grp
				}
			}
			continue
		}
		commaIdx := strings.Index(line, ",")
		if commaIdx <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:commaIdx])
		rawURLs := strings.TrimSpace(line[commaIdx+1:])
		if name == "" || rawURLs == "" {
			continue
		}
		// Some TXT playlists list fallback URLs separated by '#'
		candidates := strings.Split(rawURLs, "#")
		for _, cand := range candidates {
			streamURL, pipeHeaders := splitPipeHeaders(strings.TrimSpace(cand))
			if isSupportedStreamURL(streamURL) {
				res.Channels = append(res.Channels, ParsedChannel{
					Name:       name,
					GroupTitle: currentGroup,
					StreamURL:  streamURL,
					Headers:    pipeHeaders,
				})
				break
			}
		}
	}
	return res
}

func parseExtInf(line string) (map[string]string, string) {
	// Find the last comma outside double/single quotes.
	inQuote := byte(0)
	lastComma := -1
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == ',' {
			lastComma = i
		}
	}
	metaPart := line
	title := ""
	if lastComma >= 0 {
		metaPart = line[:lastComma]
		title = strings.TrimSpace(line[lastComma+1:])
	}
	return parseAttrs(metaPart), title
}

func parseAttrs(s string) map[string]string {
	out := make(map[string]string)
	for _, m := range reAttr.FindAllStringSubmatch(s, -1) {
		key := strings.ToLower(strings.TrimSpace(m[1]))
		val := firstNonEmpty(m[3], m[4], m[5])
		if key != "" && val != "" {
			out[key] = strings.TrimSpace(val)
		}
	}
	return out
}

func splitPipeHeaders(raw string) (string, map[string]string) {
	idx := strings.Index(raw, "|")
	if idx < 0 {
		return strings.TrimSpace(raw), nil
	}
	streamURL := strings.TrimSpace(raw[:idx])
	hdrRaw := strings.TrimSpace(raw[idx+1:])
	if hdrRaw == "" {
		return streamURL, nil
	}
	hdrs := make(map[string]string)
	for _, part := range strings.Split(hdrRaw, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		v, err := url.QueryUnescape(strings.TrimSpace(kv[1]))
		if err != nil {
			v = strings.TrimSpace(kv[1])
		}
		switch strings.ToLower(k) {
		case "user-agent":
			hdrs["User-Agent"] = v
		case "referer", "referrer":
			hdrs["Referer"] = v
		case "cookie":
			hdrs["Cookie"] = v
		}
	}
	if len(hdrs) == 0 {
		return streamURL, nil
	}
	return streamURL, hdrs
}

func isSupportedStreamURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "rtmp", "rtsp", "rtp", "udp":
		return u.Host != ""
	default:
		return false
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
