package mediautil

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// ParsedMedia represents structured identification from a media filename/path.
type ParsedMedia struct {
	Title      string   `json:"title"`
	AltTitles  []string `json:"alt_titles,omitempty"`
	Year       int      `json:"year,omitempty"`
	Type       string   `json:"type"` // "Movie" or "Episode"
	Season     int      `json:"season,omitempty"`
	Episode    int      `json:"episode,omitempty"`
	TMDBID     string   `json:"tmdb_id,omitempty"`
	IMDBID     string   `json:"imdb_id,omitempty"`
	Confidence float64  `json:"confidence"` // 0.0 - 1.0
	Ambiguous  bool     `json:"ambiguous"`
	Reason     string   `json:"reason,omitempty"`
}

var (
	reTMDBTag = regexp.MustCompile(`(?i)[\{\[\(\s._-]tmdbid[-:=]?(\d{1,9})[\}\]\)]?|[\{\[\(]tmdb[-:=](\d{1,9})[\}\]\)]`)
	reIMDBTag = regexp.MustCompile(`(?i)[\{\[\(](?:imdb[-:=])?(tt\d{5,10})[\}\]\)]`)

	reSE            = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S(\d{1,2})[._ -]?E(\d{1,3})(?:[-–]E?\d{1,3})?(?:$|[\s._\-\]\)v])`)
	reSeasonEpisode = regexp.MustCompile(`(?i)\bSeason[._ -]?(\d{1,2})[._ -]+Episode[._ -]?(\d{1,3})\b`)
	reNxM           = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reEPOnly        = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:EP|E)[._]?(\d{1,3})(?:$|[\s._\-\]\).v])`)
	reChineseEp     = regexp.MustCompile(`第\s*(\d{1,3}|[一二三四五六七八九十百零两]+)\s*[集话話期]`)
	reChineseSea    = regexp.MustCompile(`第\s*(\d{1,2}|[一二三四五六七八九十]+)\s*[季部]`)
	reSeasonHint    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:Season[._ -]?|S)(\d{1,2})(?:$|[\s._\-\]\)])`)
	reTrailSeason   = regexp.MustCompile(`(?i)(?:[\s._\-]+(?:Season[._ -]?\d{1,2}|S\d{1,2}|第\s*(?:\d{1,2}|[一二三四五六七八九十]+)\s*[季部]))+$`)
	reAnimeDashEp   = regexp.MustCompile(`(?i)\s+[-–—]\s+(\d{1,3})(?:v\d+)?(?:\s*$|\s*[\[\(])`)
	reNumericOnly   = regexp.MustCompile(`^(\d{1,3})(?:v\d+)?$`)

	reSeasonDir = regexp.MustCompile(`(?i)^(?:Season|S)[._ -]?(\d{1,2})$`)
	reYearParen = regexp.MustCompile(`[\(\[]\s*((?:19\d{2}|20[0-3]\d))\s*[\)\]]`)
	reYearBare  = regexp.MustCompile(`\b(19\d{2}|20[0-3]\d)\b`)

	// Fixed release tag regex (no empty alternation), covering resolutions, HDR, codecs, platforms, audio, and editions.
	reReleaseTag    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:4320p|2160p|1080p|1080i|720p|576p|480p|4k|8k|uhd|fhd|hdr10\+|hdr10plus|hdr10|hdr|hlg|dovi|dolby[._ -]?vision|dv|sdr|(?:24|30|60|120)fps|(?:8|10|12)bit|hi10p|ma10p|hevc|h\.?265|x265|h\.?264|x264|av1|avc|vp9|xvid|divx|vc-?1|mpeg2|blu-?ray|bdrip|bdremux|brrip|remux|web[._ -]?dl|webdl|webrip|hdtvrip|hdtv|dvdrip|dvdremux|hdrip|hdcam|dvdscr|netflix|nf|amzn|amazon|dsnp|disney\+|atvp|appletv|hmax|hulu|pcok|pmtp|baha|b-?global|iqiyi|youku|wetv|mgtv|aac(?:\d\.\d)?|ac3|eac3|ddp?(?:\d\.\d)?|dd\+|ddpa|dts(?:-?hd)?(?:\.?ma)?|dts-?x|truehd|atmos|flac|lpcm|opus|(?:2|3)audio|dual[._ -]?audio|multi|imax|criterion|remastered|extended|unrated|uncut|director'?s?[._ -]?cut|theatrical|open[._ -]?matte|proper|repack|rerip|internal|complete|hybrid|chs|cht|eng|jpn|kor|subs?|subbed|dub|dubbed|korean|chinese|japanese)(?:$|[\s._\-\]\)])`)
	reCJKReleaseTag = regexp.MustCompile(`(?:蓝光原盘|原盘|蓝光|超清|高清|标清|4K修复|修复版|重制版|未删减版?|加长版|导演剪辑版|纯净版|抢先版|枪版|高码率|高帧率|杜比视界|杜比全景声|臻彩|帧享|国粤双语|国英双语|国语|粤语|英语|日语|韩语|双语|多音轨|中英双字|中英字幕|中文字幕|简繁中字|简繁字幕|特效字幕|内封字幕|内嵌字幕|外挂字幕|中字|简体|繁体|无水印|全集|完结|合集)`)

	reParenNoise   = regexp.MustCompile(`(?i)\(\s*(?:\d{3,4}p|[248]k|uhd|hdr\d*\+?|dv|hevc|x26[45]|h\.?26[45]|bluray|blu-?ray|web-?dl|webrip|aac|flac|opus|dts|atmos|10bit|chs|cht|eng|sub|unrated|extended|remastered|imax|[0-9a-f]{8}|[\p{Han}]{2,6}(?:字幕|双语|国语|粤语|中字|高清|超清|蓝光|无水印|未删减).*?)\s*\)`)
	reSquareBrk    = regexp.MustCompile(`\[([^\[\]]*)\]`)
	reBookTitle    = regexp.MustCompile(`《([^》]+)》`)
	reEmptyParen   = regexp.MustCompile(`\(\s*\)`)
	reMultiSpace   = regexp.MustCompile(`\s{2,}`)
	rePureNoise    = regexp.MustCompile(`(?i)^(?:sample|trailer|preview|test|video|movie|untitled|unknown|cam\d*|dsc\d*|img[\s_]?\d+|\d{1,4})$`)
	reCRC32Hex     = regexp.MustCompile(`^[0-9a-fA-F]{8}$`)
	reBracketEp    = regexp.MustCompile(`(?i)^(?:EP?|第)?\s*(\d{1,3})(?:[vV]\d+|[集话話])?$`)
	reFansubWords  = regexp.MustCompile(`(?i)(?:字幕组?|压制|发布|搬运|网盘|频道|公众号|资源|raws|subs?|rip|fansub|ani|nc-?raws|lilith|vcb|kiss|dmhy|bdmv|1080p|2160p|720p|4k|x26[45]|hevc|web-?dl|aac|flac|chs|cht|baha|bilibili|简[繁日]|繁[日英]|外挂|内封|内嵌|无水印|全\d+集)`)

	// Site / Ad / Handle stripping (careful not to touch English words like Fight.Club, La.La.Land, Mr.Robot).
	reFullURL        = regexp.MustCompile(`(?i)https?://\S+|www\.[a-z0-9-]+(?:\.[a-z0-9-]+)+`)
	reMultiLabelDom  = regexp.MustCompile(`(?i)(?:[a-z0-9-]+\.){2,}(?:com|cn|net|org|cc|xyz|gg|pw)\b`)
	reSafeDomain     = regexp.MustCompile(`(?i)[a-z0-9-]+\.(?:com|cn|net|org|cc|xyz|gg|pw)\b|[a-z0-9-]*\d[a-z0-9-]*\.(?:tv|me|io|co|la|top|vip|club|info|site|online|fun|live|pro)\b`)
	reChineseAdNoise = regexp.MustCompile(`(?i)(?:阳光电影网?|电影天堂网?|电影港|6v电影网?|飘花电影网?|人人影视|人人美剧|美剧天堂|高清电影网?|BT之家|MP4吧|MP4ba|迅雷电影|迅雷下载|夸克网盘|阿里云盘|百度网盘|115网盘|最新电影|高清首发|免费资源|公众号[^\s\]】]*|关注[^\s\]】]*|更多资源[^\s\]】]*|加微信[^\s\]】]*|微信号?[:：]?\s*[a-z0-9_-]+|QQ群[:：]?\s*\d+|电报群[^\s\]】]*|TG频道[^\s\]】]*|t\.me/[a-z0-9_]+|@[a-z0-9_]{3,})`)
	reLeadingStamp   = regexp.MustCompile(`^(?:\d{8,14})[_.-]+`)

	// Trailing release group / random obfuscation suffix.
	reTrailingGroup  = regexp.MustCompile(`(?i)[._-](?:FRDS|CHD|WiKi|HDSky|MTeam|CMCT|NTb|NTG|FLUX|SPARKS|RARBG|YTS|YIFY|QxR|FGT|BtsHD|BeiTai|OurBits|HHWEB|AGSV|PTer|HDHome|TTG|UBits|Audiences|ADWeb|DreamHD|QHstudIo|CMCTV|FRDSWEB|ZmWeb|ade|HH|CTRLHD|DON|ESiR|SbR|KiNGS|TEPES|NOGRP|EVO|ION10|GECKOS|AMIABLE|DRONES|SECTOR7|CAKES|NTb|SMURF|SYNCOPY|GLHF|EDGE2020|playWEB|BYNDR)$`)
	reTrailingHash   = regexp.MustCompile(`[_.-]([0-9a-fA-F]{8,32}|[A-Za-z0-9]{10,24})$`)
	reStripSep       = regexp.MustCompile(`^[\s._\-–—,:：;；~]+|[\s._\-–—,:：;；~]+$`)
)

var knownVideoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".mov": true, ".avi": true,
	".ts": true, ".m2ts": true, ".webm": true, ".flv": true, ".wmv": true,
	".mpg": true, ".mpeg": true, ".iso": true, ".rmvb": true,
}

func isKnownVideoExt(ext string) bool {
	return knownVideoExtensions[strings.ToLower(strings.TrimSpace(ext))]
}

// ParseFilename extracts title, alternate titles, year, media type, season, episode, and embedded external IDs.
func ParseFilename(fullPath string) ParsedMedia {
	base := filepath.Base(fullPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if strings.EqualFold(ext, ".strm") {
		if innerExt := filepath.Ext(stem); isKnownVideoExt(innerExt) {
			stem = strings.TrimSuffix(stem, innerExt)
		}
	}

	parent := filepath.Base(filepath.Dir(fullPath))
	grandParent := filepath.Base(filepath.Dir(filepath.Dir(fullPath)))

	res := ParsedMedia{
		Type:       "Movie",
		Confidence: 0.5,
	}

	// Extract embedded TMDB / IMDB IDs from filename and parent dirs before cleaning.
	work, tmdbFromFile, imdbFromFile := extractExternalIDs(normalizeRawText(stem))
	normParent, tmdbFromParent, imdbFromParent := extractExternalIDs(normalizeRawText(parent))
	normGrand, tmdbFromGrand, imdbFromGrand := extractExternalIDs(normalizeRawText(grandParent))
	res.TMDBID = firstNonEmpty(tmdbFromFile, tmdbFromParent, tmdbFromGrand)
	res.IMDBID = firstNonEmpty(imdbFromFile, imdbFromParent, imdbFromGrand)

	// Detect season directory (e.g., Season 01 / S01).
	dirSeason := 0
	seriesFromDir := ""
	seriesDirYear := 0
	if m := reSeasonDir.FindStringSubmatch(normParent); len(m) == 2 {
		dirSeason, _ = strconv.Atoi(m[1])
		if !isGenericDir(grandParent) {
			dp := parseCleanCore(normGrand, false)
			seriesFromDir = dp.title
			seriesDirYear = dp.year
		}
	}

	work = stripLeadingAdAndNoise(work)
	var bracketEpHint int
	work, bracketEpHint = processBrackets(work)

	// Detect episode markers.
	trailingHint := ""
	if loc := reSE.FindStringSubmatchIndex(work); len(loc) >= 6 {
		s, _ := strconv.Atoi(work[loc[2]:loc[3]])
		e, _ := strconv.Atoi(work[loc[4]:loc[5]])
		res.Type = "Episode"
		res.Season = s
		res.Episode = e
		res.Confidence = 0.95
		trailingHint = work[loc[1]:]
		work = work[:loc[0]]
	} else if loc := reSeasonEpisode.FindStringSubmatchIndex(work); len(loc) >= 6 {
		s, _ := strconv.Atoi(work[loc[2]:loc[3]])
		e, _ := strconv.Atoi(work[loc[4]:loc[5]])
		res.Type = "Episode"
		res.Season = s
		res.Episode = e
		res.Confidence = 0.93
		trailingHint = work[loc[1]:]
		work = work[:loc[0]]
	} else if loc := reNxM.FindStringSubmatchIndex(work); len(loc) >= 6 {
		s, _ := strconv.Atoi(work[loc[2]:loc[3]])
		e, _ := strconv.Atoi(work[loc[4]:loc[5]])
		res.Type = "Episode"
		res.Season = s
		res.Episode = e
		res.Confidence = 0.92
		trailingHint = work[loc[1]:]
		work = work[:loc[0]]
	} else if loc := reChineseEp.FindStringSubmatchIndex(work); len(loc) >= 4 {
		e := parseChineseOrArabicInt(work[loc[2]:loc[3]])
		if e > 0 {
			res.Type = "Episode"
			res.Episode = e
			if sm := reChineseSea.FindStringSubmatch(work); len(sm) == 2 {
				if sv := parseChineseOrArabicInt(sm[1]); sv > 0 {
					res.Season = sv
				}
			} else if sm := reSeasonHint.FindStringSubmatch(work); len(sm) == 2 {
				res.Season, _ = strconv.Atoi(sm[1])
			} else if dirSeason > 0 {
				res.Season = dirSeason
			} else {
				res.Season = 1
			}
			res.Confidence = 0.88
			trailingHint = work[loc[1]:]
			work = work[:loc[0]]
		}
	} else if loc := reEPOnly.FindStringSubmatchIndex(work); len(loc) >= 4 {
		e, _ := strconv.Atoi(work[loc[2]:loc[3]])
		res.Type = "Episode"
		res.Episode = e
		if sm := reSeasonHint.FindStringSubmatch(work[:loc[0]]); len(sm) == 2 {
			res.Season, _ = strconv.Atoi(sm[1])
		} else if sm := reChineseSea.FindStringSubmatch(work[:loc[0]]); len(sm) == 2 {
			res.Season = parseChineseOrArabicInt(sm[1])
		} else if dirSeason > 0 {
			res.Season = dirSeason
		} else {
			res.Season = 1
		}
		res.Confidence = 0.85
		trailingHint = work[loc[1]:]
		work = work[:loc[0]]
	} else if loc := reAnimeDashEp.FindStringSubmatchIndex(work); len(loc) >= 4 {
		e, _ := strconv.Atoi(work[loc[2]:loc[3]])
		prefix := strings.TrimSpace(work[:loc[0]])
		if e > 0 && e < 1900 && prefix != "" {
			res.Type = "Episode"
			res.Episode = e
			if sm := reSeasonHint.FindStringSubmatch(prefix); len(sm) == 2 {
				res.Season, _ = strconv.Atoi(sm[1])
			} else if sm := reChineseSea.FindStringSubmatch(prefix); len(sm) == 2 {
				res.Season = parseChineseOrArabicInt(sm[1])
			} else if dirSeason > 0 {
				res.Season = dirSeason
			} else {
				res.Season = 1
			}
			res.Confidence = 0.84
			trailingHint = work[loc[1]:]
			work = prefix
		}
	} else if bracketEpHint > 0 && strings.TrimSpace(work) != "" {
		res.Type = "Episode"
		res.Episode = bracketEpHint
		if dirSeason > 0 {
			res.Season = dirSeason
		} else {
			res.Season = 1
		}
		res.Confidence = 0.82
	} else if dirSeason > 0 {
		// Numeric-only filename inside Season dir (e.g., "01.mp4") can extract episode number.
		trimmedStem := strings.TrimSpace(normalizeRawText(stem))
		if nm := reNumericOnly.FindStringSubmatch(trimmedStem); len(nm) == 2 {
			e, _ := strconv.Atoi(nm[1])
			if e > 0 && e < 1900 {
				res.Type = "Episode"
				res.Season = dirSeason
				res.Episode = e
				res.Confidence = 0.80
				work = ""
			}
		}
		if res.Episode == 0 {
			res.Type = "Episode"
			res.Season = dirSeason
			res.Ambiguous = true
			res.Confidence = 0.45
			res.Reason = "in season directory but missing clear episode number"
		}
	} else if !isGenericDir(parent) {
		// Non-generic parent folder mentioning a season + pure numeric episode file (e.g. /downloads/庆余年.2019.S01/01.mp4).
		trimmedStem := strings.TrimSpace(normalizeRawText(stem))
		if nm := reNumericOnly.FindStringSubmatch(trimmedStem); len(nm) == 2 {
			parentCore := parseCleanCore(normParent, false)
			if parentCore.season > 0 {
				e, _ := strconv.Atoi(nm[1])
				if e > 0 && e < 1900 {
					res.Type = "Episode"
					res.Season = parentCore.season
					res.Episode = e
					res.Year = parentCore.year
					res.Confidence = 0.80
					work = parentCore.title
				}
			}
		}
	}

	if res.Type == "Episode" {
		work = stripTrailingSeasonTokens(work)
	}

	core := parseCleanCore(work, true)
	title := core.title
	year := core.year

	// Look for year in post-episode trailing tokens (e.g., Show.S01E05.2023.2160p.mp4) or parent dirs.
	if year == 0 && trailingHint != "" {
		if ty := extractYearStandalone(trailingHint); ty > 0 {
			year = ty
		}
	}
	if year == 0 && seriesDirYear > 0 {
		year = seriesDirYear
	}

	// If title came back empty and we have seriesFromDir (Season XX parent), recover series name.
	if title == "" && seriesFromDir != "" {
		title = seriesFromDir
	}

	// Numeric title like "1917" / "2046" / "1984" accompanied by a distinct release year (e.g. "1917 (2019)") is valid.
	isNumericWithYear := false
	if year > 0 && len(title) >= 3 && len(title) <= 4 {
		allDigits := true
		for _, r := range title {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		isNumericWithYear = allDigits
	}

	// Detect pure noise or random obfuscation hash filenames and fall back to non-generic parent folder.
	if title == "" || (rePureNoise.MatchString(title) && !isNumericWithYear) || isRandomHash(title) {
		recovered := recoverFromParentDirs(parent, grandParent, normParent, normGrand)
		if recovered.title != "" && !rePureNoise.MatchString(recovered.title) && !isRandomHash(recovered.title) {
			title = recovered.title
			if year == 0 {
				year = recovered.year
			}
			if res.Type == "Movie" && res.Confidence < 0.75 {
				res.Confidence = 0.78
			}
			res.Ambiguous = false
			res.Reason = ""
		} else {
			res.Title = strings.TrimSpace(stem)
			res.Year = year
			res.Confidence = 0.25
			res.Ambiguous = true
			res.Reason = "filename lacks identifiable title"
			return res
		}
	} else {
		// Inherit missing year / alt title from non-generic parent directory when available.
		dirCand := recoverFromParentDirs(parent, grandParent, normParent, normGrand)
		if year == 0 && dirCand.year > 0 {
			year = dirCand.year
		}
		if dirCand.title != "" && !strings.EqualFold(dirCand.title, title) && !strings.HasPrefix(title, dirCand.title) {
			res.AltTitles = appendUniqueTitle(res.AltTitles, dirCand.title)
		}
	}

	// Bilingual split (e.g., "盗梦空间 Inception" -> primary "盗梦空间", AltTitles ["Inception"]).
	primaryTitle, bilingualAlt := splitBilingualTitle(title)
	if primaryTitle != "" {
		title = primaryTitle
		if bilingualAlt != "" {
			res.AltTitles = appendUniqueTitle(res.AltTitles, bilingualAlt)
		}
	}

	if res.Type == "Movie" {
		if year == 0 && len([]rune(title)) <= 2 {
			res.Confidence = 0.4
			res.Ambiguous = true
			res.Reason = "short movie title without year"
		} else if year > 0 && !res.Ambiguous {
			res.Confidence = 0.92
		} else if !res.Ambiguous {
			res.Confidence = 0.78
		}
	}

	res.Year = year
	res.Title = title
	return res
}

// CleanMediaTitle strips obfuscation characters, ad domains, brackets, release tags, and CJK separator noise from a title string.
func CleanMediaTitle(raw string) string {
	s := normalizeRawText(raw)
	s, _, _ = extractExternalIDs(s)
	s = stripLeadingAdAndNoise(s)
	s, _ = processBrackets(s)
	s = stripTrailingSeasonTokens(s)
	c := parseCleanCore(s, true)
	if c.title != "" {
		return c.title
	}
	return cleanTokensOnly(s)
}

// BuildSearchQueries builds an ordered, deduplicated list of search queries for TMDB/Douban
// plus any embedded TMDB/IMDB IDs extracted from rawTitle or filePath.
func BuildSearchQueries(rawTitle, filePath string) ([]string, string, string) {
	var queries []string
	_, tmdbFromTitle, imdbFromTitle := extractExternalIDs(normalizeRawText(rawTitle))

	cleanFromRaw := CleanMediaTitle(rawTitle)
	if cleanFromRaw != "" {
		queries = appendUniqueTitle(queries, cleanFromRaw)
		p, alt := splitBilingualTitle(cleanFromRaw)
		if p != "" {
			queries = appendUniqueTitle(queries, p)
		}
		if alt != "" {
			queries = appendUniqueTitle(queries, alt)
		}
	}

	var tmdbFromFile, imdbFromFile string
	if strings.TrimSpace(filePath) != "" {
		parsed := ParseFilename(filePath)
		tmdbFromFile = parsed.TMDBID
		imdbFromFile = parsed.IMDBID
		if !parsed.Ambiguous && parsed.Title != "" && !rePureNoise.MatchString(parsed.Title) {
			queries = appendUniqueTitle(queries, parsed.Title)
		}
		for _, a := range parsed.AltTitles {
			queries = appendUniqueTitle(queries, a)
		}
	}

	// Raw fallback if CleanMediaTitle stripped everything unexpectedly.
	if trimmedRaw := strings.TrimSpace(rawTitle); trimmedRaw != "" && len(queries) == 0 {
		queries = appendUniqueTitle(queries, trimmedRaw)
	}

	// Main title before subtitle separator (":" / "：") as a final broadening fallback.
	if len(queries) > 0 {
		base := queries[0]
		for _, sep := range []string{"：", ":"} {
			if idx := strings.Index(base, sep); idx > 0 {
				prefix := strings.TrimSpace(base[:idx])
				if len([]rune(prefix)) >= 2 {
					queries = appendUniqueTitle(queries, prefix)
				}
			}
		}
	}

	if len(queries) > 6 {
		queries = queries[:6]
	}
	return queries, firstNonEmpty(tmdbFromTitle, tmdbFromFile), firstNonEmpty(imdbFromTitle, imdbFromFile)
}

type cleanCoreResult struct {
	title  string
	year   int
	season int
}

func parseCleanCore(work string, cutAtTrailingYear bool) cleanCoreResult {
	var out cleanCoreResult
	if sm := reSeasonHint.FindStringSubmatch(work); len(sm) == 2 {
		out.season, _ = strconv.Atoi(sm[1])
	} else if sm := reChineseSea.FindStringSubmatch(work); len(sm) == 2 {
		out.season = parseChineseOrArabicInt(sm[1])
	}

	// Extract year before cutting at release tags (which often come right after the year).
	trimmedWork, year := extractYearFromString(work, cutAtTrailingYear)
	out.year = year
	work = trimmedWork

	// Cut at technical release tags (Latin or CJK) when non-empty prefix remains.
	if loc := reReleaseTag.FindStringIndex(work); loc != nil && loc[1] > loc[0] && loc[0] > 0 {
		prefix := strings.TrimSpace(work[:loc[0]])
		if prefix != "" {
			work = prefix
		}
	}
	if loc := reCJKReleaseTag.FindStringIndex(work); loc != nil && loc[1] > loc[0] && loc[0] > 0 {
		prefix := strings.TrimSpace(work[:loc[0]])
		if prefix != "" {
			work = prefix
		}
	}

	out.title = cleanTokensOnly(work)
	return out
}

func extractYearStandalone(raw string) int {
	if m := reYearParen.FindStringSubmatch(raw); len(m) == 2 {
		y, _ := strconv.Atoi(m[1])
		return y
	}
	if locs := reYearBare.FindAllStringSubmatchIndex(raw, -1); len(locs) > 0 {
		for _, loc := range locs {
			if loc[0] > 0 && !strings.ContainsRune(" ._-([", rune(raw[loc[0]-1])) {
				continue
			}
			y, _ := strconv.Atoi(raw[loc[2]:loc[3]])
			return y
		}
	}
	return 0
}

func extractYearFromString(work string, allowBareYear bool) (string, int) {
	if m := reYearParen.FindAllStringSubmatchIndex(work, -1); len(m) > 0 {
		last := m[len(m)-1]
		y, _ := strconv.Atoi(work[last[2]:last[3]])
		prefix := strings.TrimSpace(work[:last[0]])
		if prefix != "" {
			return prefix, y
		}
	}
	if allowBareYear {
		if locs := reYearBare.FindAllStringSubmatchIndex(work, -1); len(locs) > 0 {
			for i := len(locs) - 1; i >= 0; i-- {
				loc := locs[i]
				// Require separator (or start) before the year so "请回答1988" isn't split while "1917.2019" matches 2019.
				if loc[0] > 0 {
					prev := rune(work[loc[0]-1])
					if !strings.ContainsRune(" ._-([", prev) {
						continue
					}
				}
				prefix := strings.TrimSpace(work[:loc[0]])
				if len([]rune(cleanTokensOnly(prefix))) >= 2 {
					y, _ := strconv.Atoi(work[loc[2]:loc[3]])
					return prefix, y
				}
			}
		}
	}
	return work, 0
}

func cleanTokensOnly(raw string) string {
	s := reParenNoise.ReplaceAllString(raw, " ")
	s = reEmptyParen.ReplaceAllString(s, " ")
	s = reTrailingGroup.ReplaceAllString(s, "")
	if m := reTrailingHash.FindStringSubmatchIndex(s); len(m) >= 4 {
		token := s[m[2]:m[3]]
		prefix := s[:m[0]]
		if len([]rune(strings.TrimSpace(prefix))) >= 2 && isRandomHash(token) {
			s = prefix
		}
	}
	s = collapseObfuscatedCJK(s)
	s = strings.ReplaceAll(s, ".", " ")
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "·", " ")
	s = reStripSep.ReplaceAllString(s, "")
	s = strings.Trim(s, "()[]{}")
	s = reMultiSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func normalizeRawText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff', '\u00ad', '\ufe0e', '\ufe0f':
			continue
		case '\u3000', '\u00a0':
			b.WriteRune(' ')
			continue
		}
		if r >= '！' && r <= '～' {
			r = r - 0xFEE0
		}
		// Replace decorative symbols and emojis often injected as filename obfuscation.
		if isDecorativeSymbol(r) {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isDecorativeSymbol(r rune) bool {
	switch r {
	case '★', '☆', '✦', '✧', '●', '○', '◆', '◇', '■', '□', '▲', '△', '※',
		'♠', '♥', '♣', '♦', '➕', '✖', '✳', '✴', '❄', '❀', '✿', '♪', '♫',
		'#', '|', '｜', '^', '$', '=', '✚', '❖':
		return true
	}
	return r >= 0x1F300 && r <= 0x1FAFF
}

func extractExternalIDs(s string) (cleaned, tmdbID, imdbID string) {
	cleaned = s
	if m := reTMDBTag.FindStringSubmatch(cleaned); len(m) >= 3 {
		tmdbID = firstNonEmpty(m[1], m[2])
		cleaned = reTMDBTag.ReplaceAllString(cleaned, " ")
	}
	if m := reIMDBTag.FindStringSubmatch(cleaned); len(m) >= 2 {
		imdbID = strings.ToLower(m[1])
		cleaned = reIMDBTag.ReplaceAllString(cleaned, " ")
	}
	return strings.TrimSpace(cleaned), tmdbID, imdbID
}

func stripLeadingAdAndNoise(s string) string {
	s = reFullURL.ReplaceAllString(s, " ")
	s = reMultiLabelDom.ReplaceAllString(s, " ")
	s = reSafeDomain.ReplaceAllString(s, " ")
	s = reChineseAdNoise.ReplaceAllString(s, " ")
	// Normalize 【...】 / 〔...〕 / 〖...〗 to [...] for uniform bracket processing.
	repl := strings.NewReplacer("【", "[", "】", "]", "〔", "[", "〕", "]", "〖", "[", "〗", "]")
	s = repl.Replace(s)
	// Strip leading numeric timestamp prefix only if real title follows.
	if loc := reLeadingStamp.FindStringIndex(s); loc != nil && strings.TrimSpace(s[loc[1]:]) != "" {
		s = s[loc[1]:]
	}
	return s
}

func processBrackets(s string) (string, int) {
	// Unwrap 《Title》 while guarding against empty brackets.
	s = reBookTitle.ReplaceAllString(s, " $1 ")

	matches := reSquareBrk.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s, 0
	}

	var epHint int
	outside := strings.TrimSpace(reSquareBrk.ReplaceAllString(s, " "))
	outside = strings.Trim(outside, " ._-")

	var bracketTokens []string
	var keptInside []string

	for _, loc := range matches {
		inner := strings.TrimSpace(s[loc[2]:loc[3]])
		if inner == "" {
			continue
		}
		if em := reBracketEp.FindStringSubmatch(inner); len(em) == 2 {
			if e, err := strconv.Atoi(em[1]); err == nil && e > 0 && e < 1900 && epHint == 0 {
				epHint = e
			}
			continue
		}
		if reYearParen.MatchString("["+inner+"]") {
			keptInside = append(keptInside, "("+inner+")")
			continue
		}
		if isNoiseBracketContent(inner) {
			continue
		}
		bracketTokens = append(bracketTokens, inner)
	}

	// If there is meaningful text outside brackets (normal releases like "[ANi] 葬送的芙莉莲 - 12 [1080P]"),
	// drop all bracket content except years.
	if outside != "" && len([]rune(reMultiSpace.ReplaceAllString(outside, " "))) >= 2 {
		if len(keptInside) > 0 {
			return reSquareBrk.ReplaceAllString(s, " ") + " " + strings.Join(keptInside, " "), epHint
		}
		return reSquareBrk.ReplaceAllString(s, " "), epHint
	}

	// Purely bracket-delimited filenames (e.g. "[字幕组][葬送的芙莉莲][05][1080P]" or "【流浪地球2】【4K】").
	if len(bracketTokens) > 0 {
		parts := []string{bracketTokens[0]}
		parts = append(parts, keptInside...)
		return strings.Join(parts, " "), epHint
	}
	return reSquareBrk.ReplaceAllString(s, " "), epHint
}

func isNoiseBracketContent(inner string) bool {
	if reCRC32Hex.MatchString(inner) || rePureNoise.MatchString(inner) {
		return true
	}
	if reFansubWords.MatchString(inner) || reChineseAdNoise.MatchString(inner) || reSafeDomain.MatchString(inner) {
		return true
	}
	if reReleaseTag.MatchString("["+inner+"]") || reCJKReleaseTag.MatchString(inner) {
		return true
	}
	return false
}

func stripTrailingSeasonTokens(s string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(s), " ._-")
	return reTrailSeason.ReplaceAllString(trimmed, "")
}

// collapseObfuscatedCJK removes single obfuscation separators inserted between individual CJK characters
// (e.g., "流-浪-地-球-2" -> "流浪地球2", "流 浪 地 球" -> "流浪地球", "盗_梦_空_间" -> "盗梦空间").
func collapseObfuscatedCJK(s string) string {
	runes := []rune(s)
	n := len(runes)
	if n < 3 {
		return s
	}

	isDelim := func(r rune) bool {
		switch r {
		case '.', '-', '_', ' ', '·', '*', '+':
			return true
		default:
			return false
		}
	}

	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < n {
		// Try matching a run of [CJK][delim][CJK]([delim][CJK])...
		if isCJKChar(runes[i]) && i+2 < n && isDelim(runes[i+1]) && isCJKChar(runes[i+2]) {
			// Ensure runes[i] is not immediately preceded by another CJK char so normal "电影 电视剧" isn't glued across words unless it's single-char obfuscation.
			prevIsCJK := i > 0 && isCJKChar(runes[i-1])
			if !prevIsCJK {
				j := i
				mergedRunes := []rune{runes[j]}
				pairs := 0
				for j+2 < n && isDelim(runes[j+1]) && isCJKChar(runes[j+2]) {
					// Stop if the CJK at j+2 is the start of a multi-CJK word unless we already saw single-CJK spacing.
					if pairs == 0 && j+3 < n && isCJKChar(runes[j+3]) {
						break
					}
					mergedRunes = append(mergedRunes, runes[j+2])
					j += 2
					pairs++
					// Once merged chars end inside a trailing CJK cluster (e.g. final char didn't have a next delim), absorb trailing contiguous CJK if already collapsed.
					if j+1 < n && isCJKChar(runes[j+1]) {
						for j+1 < n && isCJKChar(runes[j+1]) {
							j++
							mergedRunes = append(mergedRunes, runes[j])
						}
						break
					}
				}
				if pairs >= 1 {
					for _, mr := range mergedRunes {
						b.WriteRune(mr)
					}
					// If immediately followed by [delim][1-2 digits] (not a 4-digit year), merge sequel number like "流浪地球-2" -> "流浪地球2".
					if j+2 < n && isDelim(runes[j+1]) && unicode.IsDigit(runes[j+2]) {
						dEnd := j + 2
						for dEnd < n && unicode.IsDigit(runes[dEnd]) {
							dEnd++
						}
						digitLen := dEnd - (j + 2)
						if digitLen <= 2 && (dEnd == n || isDelim(runes[dEnd])) {
							for k := j + 2; k < dEnd; k++ {
								b.WriteRune(runes[k])
							}
							j = dEnd - 1
						}
					}
					i = j + 1
					continue
				}
			}
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

func isCJKChar(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		(r >= 0x3040 && r <= 0x30FF) || // Hiragana & Katakana
		(r >= 0xAC00 && r <= 0xD7AF) // Hangul syllables
}

func splitBilingualTitle(title string) (primary, alt string) {
	fields := strings.Fields(title)
	if len(fields) < 2 {
		return title, ""
	}
	var cjkParts, latinParts []string
	for _, f := range fields {
		hasCJK, hasLatin := false, false
		for _, r := range f {
			if isCJKChar(r) {
				hasCJK = true
			} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				hasLatin = true
			}
		}
		switch {
		case hasCJK && !hasLatin:
			cjkParts = append(cjkParts, f)
		case hasLatin && !hasCJK:
			latinParts = append(latinParts, f)
		case hasCJK && hasLatin:
			cjkParts = append(cjkParts, f)
		default:
			// Numbers/roman numerals belong to whichever script is currently collecting.
			if len(cjkParts) > 0 && len(latinParts) == 0 {
				cjkParts = append(cjkParts, f)
			} else if len(latinParts) > 0 {
				latinParts = append(latinParts, f)
			}
		}
	}
	cjkStr := strings.TrimSpace(strings.Join(cjkParts, " "))
	latinStr := strings.TrimSpace(strings.Join(latinParts, " "))
	if len([]rune(cjkStr)) >= 2 && countASCIIAlpha(latinStr) >= 3 && len(cjkParts)+len(latinParts) == len(fields) {
		return cjkStr, latinStr
	}
	return title, ""
}

func countASCIIAlpha(s string) int {
	n := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			n++
		}
	}
	return n
}

func isRandomHash(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 8 {
		return false
	}
	hasDigit := false
	hasHexAlpha := false
	hasOtherAlpha := false
	hasSpace := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'):
			hasHexAlpha = true
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			hasOtherAlpha = true
		case r == ' ':
			hasSpace = true
		default:
			return false
		}
	}
	if hasSpace {
		return false
	}
	// 8+ char pure hex hash containing both digits and letters (avoiding normal words/years).
	if len(s) >= 8 && hasDigit && hasHexAlpha && !hasOtherAlpha {
		return true
	}
	// 12+ char mixed alphanumeric obfuscation token with digits and multiple letters.
	if len(s) >= 12 && hasDigit && (hasHexAlpha || hasOtherAlpha) {
		return true
	}
	return false
}

func isGenericDir(name string) bool {
	clean := strings.ToLower(strings.TrimSpace(name))
	switch clean {
	case "", ".", "..", "/", "\\",
		"downloads", "download", "movies", "movie", "tv", "tvshows", "tv shows",
		"series", "anime", "media", "video", "videos", "films", "film",
		"share", "incoming", "complete", "completed", "data", "mnt", "tmp", "temp",
		"pt", "bt", "cloud", "strm", "bdmv", "stream", "video_ts", "root", "home", "users",
		"下载", "电影", "剧集", "电视剧", "动漫", "综艺", "纪录片", "媒体库", "网盘", "整理", "未整理", "影音":
		return true
	}
	return reSeasonDir.MatchString(name)
}

func recoverFromParentDirs(rawParent, rawGrand, normParent, normGrand string) cleanCoreResult {
	for _, pair := range [][2]string{{rawParent, normParent}, {rawGrand, normGrand}} {
		if isGenericDir(pair[0]) {
			continue
		}
		s := stripLeadingAdAndNoise(pair[1])
		s, _ = processBrackets(s)
		s = stripTrailingSeasonTokens(s)
		c := parseCleanCore(s, true)
		if c.title != "" && !rePureNoise.MatchString(c.title) && !isRandomHash(c.title) {
			return c
		}
	}
	return cleanCoreResult{}
}

func parseChineseOrArabicInt(raw string) int {
	raw = strings.TrimSpace(raw)
	if n, err := strconv.Atoi(raw); err == nil {
		return n
	}
	digits := map[rune]int{
		'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	units := map[rune]int{
		'十': 10, '百': 100,
	}
	total := 0
	cur := 0
	hasDigit := false
	for _, r := range raw {
		if d, ok := digits[r]; ok {
			cur = d
			hasDigit = true
		} else if u, ok := units[r]; ok {
			if cur == 0 {
				cur = 1
			}
			total += cur * u
			cur = 0
			hasDigit = true
		}
	}
	if !hasDigit {
		return 0
	}
	return total + cur
}

func appendUniqueTitle(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return list
	}
	for _, existing := range list {
		if strings.EqualFold(existing, item) {
			return list
		}
	}
	return append(list, item)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
