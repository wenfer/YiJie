package mediautil

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ParsedMedia represents structured identification from a media filename/path.
type ParsedMedia struct {
	Title      string  `json:"title"`
	Year       int     `json:"year,omitempty"`
	Type       string  `json:"type"` // "Movie" or "Episode"
	Season     int     `json:"season,omitempty"`
	Episode    int     `json:"episode,omitempty"`
	Confidence float64 `json:"confidence"` // 0.0 - 1.0
	Ambiguous  bool    `json:"ambiguous"`
	Reason     string  `json:"reason,omitempty"`
}

var (
	reSE         = regexp.MustCompile(`(?i)\bS(\d{1,2})[._ -]?E(\d{1,3})(?:[-–]E?\d{1,3})?\b`)
	reNxM        = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reEPOnly     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:EP|E)(\d{1,3})(?:$|[\s._\-\]\).v])`)
	reChineseEp  = regexp.MustCompile(`第\s*(\d{1,3})\s*[集话話]`)
	reChineseSea = regexp.MustCompile(`第\s*(\d{1,2})\s*季`)
	reSeasonDir  = regexp.MustCompile(`(?i)^(?:Season|S)[._ -]?(\d{1,2})$`)
	reYearParen  = regexp.MustCompile(`[\(\[\s._-](\b(?:19\d{2}|20[0-3]\d)\b)[\)\]\s._-]?`)
	reYearTrail  = regexp.MustCompile(`\b(19\d{2}|20[0-3]\d)\b`)
	reReleaseTag = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|8k|uhd|hdr10\+?||hdr|dv|dolby[._ -]?vision|hevc|h\.?265|x265|h\.?264|x264|av1|avc|bluray|blu-ray|bdrip|remux|web[._ -]?dl|webrip|hdtv|dvdrip|aac|ac3|eac3|dts(?:-hd)?|truehd|atmos|flac|10bit|8bit|proper|repack|internal|sub|chs|cht|eng)\b`)
	reBracketTag = regexp.MustCompile(`\[[^\]]*\]`)
	reEmptyParen = regexp.MustCompile(`\(\s*\)`)
	reMultiSpace = regexp.MustCompile(`\s{2,}`)
	rePureNoise  = regexp.MustCompile(`(?i)^(?:sample|trailer|preview|test|video|movie|untitled|unknown|cam\d*|dsc\d*|img_?\d+|\d{1,4})$`)
)

// ParseFilename extracts title, year, media type, season, and episode from a path/filename (FR-03).
func ParseFilename(fullPath string) ParsedMedia {
	base := filepath.Base(fullPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	// Handle .strm suffix if someone passes foo.mkv.strm
	if strings.EqualFold(ext, ".strm") {
		if innerExt := filepath.Ext(stem); innerExt != "" {
			stem = strings.TrimSuffix(stem, innerExt)
		}
	}

	parent := filepath.Base(filepath.Dir(fullPath))
	grandParent := filepath.Base(filepath.Dir(filepath.Dir(fullPath)))

	res := ParsedMedia{
		Type:       "Movie",
		Confidence: 0.5,
	}

	// Detect season from parent directory if it looks like "Season 01" or "S01".
	dirSeason := 0
	seriesFromDir := ""
	if m := reSeasonDir.FindStringSubmatch(parent); len(m) == 2 {
		dirSeason, _ = strconv.Atoi(m[1])
		if grandParent != "." && grandParent != string(filepath.Separator) && grandParent != "" {
			seriesFromDir = cleanTitle(grandParent)
		}
	}

	// Check SxxExx first (strongest TV indicator).
	work := stem
	if loc := reSE.FindStringSubmatchIndex(work); len(loc) >= 6 {
		s, _ := strconv.Atoi(work[loc[2]:loc[3]])
		e, _ := strconv.Atoi(work[loc[4]:loc[5]])
		res.Type = "Episode"
		res.Season = s
		res.Episode = e
		res.Confidence = 0.95
		work = work[:loc[0]]
	} else if loc := reNxM.FindStringSubmatchIndex(work); len(loc) >= 6 {
		s, _ := strconv.Atoi(work[loc[2]:loc[3]])
		e, _ := strconv.Atoi(work[loc[4]:loc[5]])
		res.Type = "Episode"
		res.Season = s
		res.Episode = e
		res.Confidence = 0.92
		work = work[:loc[0]]
	} else if loc := reChineseEp.FindStringSubmatchIndex(work); len(loc) >= 4 {
		e, _ := strconv.Atoi(work[loc[2]:loc[3]])
		res.Type = "Episode"
		res.Episode = e
		if sm := reChineseSea.FindStringSubmatch(work); len(sm) == 2 {
			res.Season, _ = strconv.Atoi(sm[1])
		} else if dirSeason > 0 {
			res.Season = dirSeason
		} else {
			res.Season = 1
		}
		res.Confidence = 0.88
		work = work[:loc[0]]
	} else if loc := reEPOnly.FindStringSubmatchIndex(work); len(loc) >= 4 {
		e, _ := strconv.Atoi(work[loc[2]:loc[3]])
		res.Type = "Episode"
		res.Episode = e
		if dirSeason > 0 {
			res.Season = dirSeason
		} else {
			res.Season = 1
		}
		res.Confidence = 0.85
		work = work[:loc[0]]
	} else if dirSeason > 0 {
		// Inside a Season directory without standard SxxExx: check leading/standalone number
		res.Type = "Episode"
		res.Season = dirSeason
		res.Ambiguous = true
		res.Confidence = 0.45
		res.Reason = "in season directory but missing clear episode number"
	}

	// Extract year from work (preferring parenthesized year or year before release tags).
	if m := reYearParen.FindAllStringSubmatchIndex(work, -1); len(m) > 0 {
		last := m[len(m)-1]
		y, _ := strconv.Atoi(work[last[2]:last[3]])
		// Only treat as release year if there is a non-empty title before it.
		prefix := strings.TrimSpace(work[:last[0]])
		if prefix != "" {
			res.Year = y
			work = work[:last[0]]
		}
	} else if loc := reYearTrail.FindAllStringIndex(work, -1); len(loc) > 0 {
		last := loc[len(loc)-1]
		prefix := strings.TrimSpace(work[:last[0]])
		if len([]rune(cleanTitle(prefix))) >= 2 {
			y, _ := strconv.Atoi(work[last[0]:last[1]])
			res.Year = y
			work = work[:last[0]]
		}
	}

	// Cut at first technical release tag if any remains.
	if loc := reReleaseTag.FindStringIndex(work); loc != nil && loc[0] > 0 {
		// Wait: reReleaseTag had an empty alternative in regex? Let's guard loc[1] > loc[0].
		if loc[1] > loc[0] {
			prefix := strings.TrimSpace(work[:loc[0]])
			if prefix != "" {
				work = prefix
			}
		}
	}

	title := cleanTitle(work)
	if title == "" && seriesFromDir != "" {
		title = seriesFromDir
	}

	if title == "" || rePureNoise.MatchString(title) {
		res.Title = strings.TrimSpace(stem)
		res.Confidence = 0.25
		res.Ambiguous = true
		res.Reason = "filename lacks identifiable title"
		return res
	}

	// Check for ambiguous markers (e.g. "Part", "CD1", random hash only)
	if res.Type == "Movie" && res.Year == 0 && len([]rune(title)) <= 2 {
		res.Confidence = 0.4
		res.Ambiguous = true
		res.Reason = "short movie title without year"
	} else if res.Type == "Movie" {
		if res.Year > 0 {
			res.Confidence = 0.92
		} else {
			res.Confidence = 0.78
		}
	}

	res.Title = title
	return res
}

func cleanTitle(raw string) string {
	s := reBracketTag.ReplaceAllString(raw, " ")
	s = reEmptyParen.ReplaceAllString(s, " ")
	// Strip release tags if still embedded
	s = strings.ReplaceAll(s, ".", " ")
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.Trim(s, " -–—()[]{}")
	s = reMultiSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}
