package scraper

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yijie/internal/crypto"
)

var (
	xunleiSubtitleEndpoint  = "https://api-shoulei-ssl.xunlei.com/oracle/subtitle"
	shooterSubtitleEndpoint = "https://www.shooter.cn/api/subapi.php"
)

const maxSubtitleDownloadBytes = 10 << 20

var allowedSubtitleExts = map[string]bool{
	"srt": true,
	"ass": true,
	"ssa": true,
	"vtt": true,
}

// SubtitleCandidate represents one matched external subtitle from a provider.
type SubtitleCandidate struct {
	ID        string   `json:"id"`
	Provider  string   `json:"provider"`
	Name      string   `json:"name"`
	Ext       string   `json:"ext"`
	Language  string   `json:"language"`
	Languages []string `json:"languages,omitempty"`
	Score     float64  `json:"score"`
	URL       string   `json:"url"`
	MatchType string   `json:"match_type"`
}

// SubtitleSearchResult aggregates provider subtitle candidates and non-fatal warnings.
type SubtitleSearchResult struct {
	Query        string              `json:"query"`
	HasLocalFile bool                `json:"has_local_file"`
	Results      []SubtitleCandidate `json:"results"`
	Warnings     []string            `json:"warnings,omitempty"`
}

// ComputeShooterHash computes Shooter.cn's 4-chunk 4KB MD5 file hash joined by semicolons.
func ComputeShooterHash(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()
	if size < 8192 {
		return "", fmt.Errorf("file size too small for shooter hash: %d", size)
	}

	offsets := []int64{
		4096,
		size / 3,
		(size / 3) * 2,
		size - 8192,
	}
	buf := make([]byte, 4096)
	parts := make([]string, 0, len(offsets))
	for _, off := range offsets {
		n, readErr := f.ReadAt(buf, off)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", readErr
		}
		sum := md5.Sum(buf[:n])
		parts = append(parts, hex.EncodeToString(sum[:]))
	}
	return strings.Join(parts, ";"), nil
}

// SearchSubtitles queries Xunlei (by keyword) and Shooter (by local file hash) for external subtitles.
func (s *Service) SearchSubtitles(ctx context.Context, query, localPath, provider, lang string) (*SubtitleSearchResult, error) {
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		prov = "auto"
	}
	prefLang := normalizePreferredSubLang(lang)

	q := strings.TrimSpace(query)
	if q == "" && localPath != "" {
		base := filepath.Base(localPath)
		q = strings.TrimSuffix(base, filepath.Ext(base))
	}

	hasLocal := false
	if localPath != "" {
		if st, err := os.Stat(localPath); err == nil && !st.IsDir() && st.Size() >= 8192 {
			hasLocal = true
		}
	}

	res := &SubtitleSearchResult{
		Query:        q,
		HasLocalFile: hasLocal,
		Results:      []SubtitleCandidate{},
	}

	proxyFn := func() string {
		if s != nil && s.cfg != nil {
			return s.cfg.Get().ScrapeProxyURL
		}
		return ""
	}
	client := NewProxyHTTPClient(18*time.Second, proxyFn)

	wantShooter := (prov == "auto" || prov == "shooter")
	wantXunlei := (prov == "auto" || prov == "xunlei")

	var combined []SubtitleCandidate
	if wantShooter {
		if !hasLocal {
			if prov == "shooter" {
				res.Warnings = append(res.Warnings, "当前媒体无可读本地文件（如 STRM 远程链接），无法通过射手文件哈希检索，请切换为迅雷关键字搜索")
			}
		} else {
			items, err := queryShooterSubtitles(ctx, client, localPath, prefLang)
			if err != nil {
				res.Warnings = append(res.Warnings, "射手字幕查询失败: "+err.Error())
			} else {
				combined = append(combined, items...)
			}
		}
	}

	if wantXunlei {
		if q == "" {
			if prov == "xunlei" {
				res.Warnings = append(res.Warnings, "请输入片名或关键词后再搜索")
			}
		} else {
			items, err := queryXunleiSubtitles(ctx, client, q)
			if err != nil {
				res.Warnings = append(res.Warnings, "迅雷字幕查询失败: "+err.Error())
			} else {
				combined = append(combined, items...)
			}
		}
	}

	// Deduplicate by URL and optionally filter by language.
	seenURL := make(map[string]bool, len(combined))
	filtered := make([]SubtitleCandidate, 0, len(combined))
	for _, c := range combined {
		if c.URL == "" || seenURL[c.URL] {
			continue
		}
		seenURL[c.URL] = true
		if prefLang == "en" && c.Language == "zh" {
			continue
		}
		filtered = append(filtered, c)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.MatchType != b.MatchType {
			return a.MatchType == "hash"
		}
		if prefLang != "all" {
			aPref := a.Language == prefLang
			bPref := b.Language == prefLang
			if aPref != bPref {
				return aPref
			}
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.Name < b.Name
	})

	if len(filtered) > 40 {
		filtered = filtered[:40]
	}
	res.Results = filtered
	return res, nil
}

// validateSubtitleMediaPath ensures the subtitle is only ever written beside
// an absolute local media file. URL-scheme paths (plugin://, http://...) or
// relative paths must be rejected before any filesystem side effect
// (R-G10: "plugin://video/x.mkv" used to create a "plugin:" directory in CWD).
func validateSubtitleMediaPath(mediaPath string) error {
	trimmed := strings.TrimSpace(mediaPath)
	if trimmed == "" {
		return errors.New("媒体文件路径为空")
	}
	if strings.Contains(trimmed, "://") {
		return errors.New("字幕仅支持写入本地媒体文件旁边，不接受远程地址: " + trimmed)
	}
	if !filepath.IsAbs(trimmed) {
		return errors.New("字幕仅支持写入绝对本地路径: " + trimmed)
	}
	return nil
}

// writeSubtitleAtomic writes data to targetPath via a unique temp file in the
// same directory (os.CreateTemp) so concurrent downloads never share — and
// tear — a fixed "<target>.yijie.tmp" file (R-G10, CWE-379).
func writeSubtitleAtomic(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		return mkErr
	}
	// Keep existing access restrictions without following a symlink at the destination.
	mode := os.FileMode(0o644)
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode().IsRegular() {
			mode = info.Mode().Perm()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".yijie-sub-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if _, err = tmpFile.Write(data); err == nil {
		err = tmpFile.Chmod(mode)
	}
	if closeErr := tmpFile.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpPath, targetPath)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}

// DownloadSubtitleToMedia validates, downloads, decompresses if gzipped, and atomically writes a sidecar subtitle beside mediaPath.
func (s *Service) DownloadSubtitleToMedia(ctx context.Context, mediaPath, rawURL, ext, lang string) (string, error) {
	if err := validateSubtitleMediaPath(mediaPath); err != nil {
		return "", err
	}
	if err := validateSubtitleDownloadURL(rawURL); err != nil {
		return "", err
	}

	normExt := normalizeSubtitleExt(ext, rawURL)
	if normExt == "" {
		return "", errors.New("不支持的字幕格式（仅支持 srt / ass / ssa / vtt）")
	}
	normLang := sanitizeSubtitleLang(lang)

	proxyFn := func() string {
		if s != nil && s.cfg != nil {
			return s.cfg.Get().ScrapeProxyURL
		}
		return ""
	}
	client := NewSafePublicHTTPClient(25*time.Second, proxyFn)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向次数过多")
		}
		return validateSubtitleDownloadURL(req.URL.String())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; YiJie/1.0)")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("字幕下载失败: HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleDownloadBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSubtitleDownloadBytes {
		return "", errors.New("字幕文件过大（超过 10MB 限制）")
	}
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		gz, gErr := gzip.NewReader(bytes.NewReader(data))
		if gErr != nil {
			return "", fmt.Errorf("解压 gzip 字幕失败: %w", gErr)
		}
		decompressed, dErr := io.ReadAll(io.LimitReader(gz, maxSubtitleDownloadBytes+1))
		_ = gz.Close()
		if dErr != nil {
			return "", fmt.Errorf("读取解压字幕失败: %w", dErr)
		}
		if len(decompressed) > maxSubtitleDownloadBytes {
			return "", errors.New("解压后字幕文件过大")
		}
		data = decompressed
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "", errors.New("下载到的字幕内容为空")
	}
	prefixLower := strings.ToLower(string(trimmed[:minInt(len(trimmed), 128)]))
	if strings.HasPrefix(prefixLower, "<!doctype html") || strings.HasPrefix(prefixLower, "<html") {
		return "", errors.New("字幕链接返回网页而非字幕文件")
	}

	targetPath := buildSubtitleTargetPath(mediaPath, normLang, normExt)
	if wErr := writeSubtitleAtomic(targetPath, data); wErr != nil {
		return "", wErr
	}
	return targetPath, nil
}

func queryXunleiSubtitles(ctx context.Context, client *http.Client, query string) ([]SubtitleCandidate, error) {
	u, err := url.Parse(xunleiSubtitleEndpoint)
	if err != nil {
		return nil, err
	}
	params := u.Query()
	params.Set("name", query)
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; YiJie/1.0)")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Code int `json:"code"`
		Data []struct {
			GCID      string   `json:"gcid"`
			CID       string   `json:"cid"`
			URL       string   `json:"url"`
			Ext       string   `json:"ext"`
			Name      string   `json:"name"`
			Duration  int64    `json:"duration"`
			Languages []string `json:"languages"`
			Score     float64  `json:"score"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if parsed.Code != 0 && len(parsed.Data) == 0 {
		return nil, fmt.Errorf("status code %d", parsed.Code)
	}

	out := make([]SubtitleCandidate, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		if validateSubtitleDownloadURL(item.URL) != nil {
			continue
		}
		ext := normalizeSubtitleExt(item.Ext, item.URL)
		if ext == "" {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = "字幕文件." + ext
		}
		lang := inferSubtitleLanguage(item.Languages, name)
		out = append(out, SubtitleCandidate{
			ID:        crypto.StableGUID("subcand", "xunlei:"+item.URL),
			Provider:  "xunlei",
			Name:      name,
			Ext:       ext,
			Language:  lang,
			Languages: item.Languages,
			Score:     item.Score,
			URL:       item.URL,
			MatchType: "name",
		})
	}
	return out, nil
}

func queryShooterSubtitles(ctx context.Context, client *http.Client, localPath, prefLang string) ([]SubtitleCandidate, error) {
	hash, err := ComputeShooterHash(localPath)
	if err != nil {
		return nil, err
	}

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	_ = mw.WriteField("filehash", hash)
	_ = mw.WriteField("pathinfo", filepath.Base(localPath))
	_ = mw.WriteField("format", "json")
	if prefLang == "en" {
		_ = mw.WriteField("lang", "Eng")
	} else {
		_ = mw.WriteField("lang", "Chn")
	}
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, shooterSubtitleEndpoint, &bodyBuf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", "SPlayer Build 1476")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (len(trimmed) == 1 && trimmed[0] == 0xff) {
		return nil, nil
	}

	var items []struct {
		Desc  string `json:"Desc"`
		Delay int32  `json:"Delay"`
		Files []struct {
			Ext  string `json:"Ext"`
			Link string `json:"Link"`
		} `json:"Files"`
	}
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}

	baseStem := strings.TrimSuffix(filepath.Base(localPath), filepath.Ext(localPath))
	out := make([]SubtitleCandidate, 0, len(items))
	for idx, it := range items {
		for fIdx, f := range it.Files {
			if validateSubtitleDownloadURL(f.Link) != nil {
				continue
			}
			ext := normalizeSubtitleExt(f.Ext, f.Link)
			if ext == "" {
				continue
			}
			name := strings.TrimSpace(it.Desc)
			if name == "" {
				name = fmt.Sprintf("%s.%d.%s", baseStem, idx+1, ext)
			}
			lang := inferSubtitleLanguage(nil, name)
			if lang == "und" && prefLang != "en" {
				lang = "zh"
			}
			out = append(out, SubtitleCandidate{
				ID:        crypto.StableGUID("subcand", fmt.Sprintf("shooter:%s:%d:%d", f.Link, idx, fIdx)),
				Provider:  "shooter",
				Name:      name,
				Ext:       ext,
				Language:  lang,
				Score:     100,
				URL:       f.Link,
				MatchType: "hash",
			})
		}
	}
	return out, nil
}

func validateSubtitleDownloadURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return errors.New("无效的字幕下载地址")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("仅支持 http/https 字幕下载协议")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("字幕地址缺少主机名")
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return errors.New("禁止访问本地或内网地址")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedPublicIP(ip) {
			return errors.New("禁止访问内网或回环 IP 地址")
		}
	}
	return nil
}

func normalizeSubtitleExt(ext, rawURL string) string {
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if allowedSubtitleExts[clean] {
		return clean
	}
	if u, err := url.Parse(rawURL); err == nil {
		uExt := strings.TrimPrefix(strings.ToLower(filepath.Ext(u.Path)), ".")
		if allowedSubtitleExts[uExt] {
			return uExt
		}
	}
	return ""
}

func normalizePreferredSubLang(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "en", "eng", "english":
		return "en"
	case "all", "any":
		return "all"
	default:
		return "zh"
	}
}

func sanitizeSubtitleLang(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.IndexAny(lower, `/\`); idx >= 0 {
		lower = lower[:idx]
	}
	var b strings.Builder
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 16 {
			break
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "zh"
	}
	return out
}

func inferSubtitleLanguage(langs []string, name string) string {
	joined := strings.ToLower(strings.Join(langs, " ") + " " + name)
	switch {
	case strings.Contains(joined, "chs") || strings.Contains(joined, "cht") ||
		strings.Contains(joined, "zh") || strings.Contains(joined, "中文") ||
		strings.Contains(joined, "简体") || strings.Contains(joined, "繁体") ||
		strings.Contains(joined, "双语") || strings.Contains(joined, "默认"):
		return "zh"
	case strings.Contains(joined, ".eng") || strings.Contains(joined, "english") || strings.Contains(joined, "英文"):
		return "en"
	default:
		return "und"
	}
}

func buildSubtitleTargetPath(mediaPath, lang, ext string) string {
	dir := filepath.Dir(mediaPath)
	base := filepath.Base(mediaPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	candidate := filepath.Join(dir, fmt.Sprintf("%s.%s.%s", stem, lang, ext))
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	for i := 2; i < 1000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s.%s.%d.%s", stem, lang, i, ext))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s.%s.%d.%s", stem, lang, time.Now().Unix(), ext))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
