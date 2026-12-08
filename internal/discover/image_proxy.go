package discover

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/scraper"
)

const (
	imageMaxBytes         = 5 << 20   // 5 MB
	imageDiskCacheCap     = 256 << 20 // 256 MB
	imageDiskCacheTTL     = 7 * 24 * time.Hour
	imageMaxConcurrency   = 6
	imageProxyBrowserUA   = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	doubanImageRefererURL = "https://movie.douban.com/"
)

var (
	reTMDBImagePath   = regexp.MustCompile(`^/[A-Za-z0-9_.-]+\.(jpg|jpeg|png|webp)$`)
	reDoubanImageHost = regexp.MustCompile(`^img[0-9]+\.doubanio\.com$`)
)

var allowedTMDBSizes = map[string]bool{
	"w342":  true,
	"w500":  true,
	"w780":  true,
	"w1280": true,
}

// ImageProxyError carries an HTTP status code for proxy validation/upstream failures.
type ImageProxyError struct {
	Status  int
	Message string
}

func (e *ImageProxyError) Error() string { return e.Message }

// ImageResult is a verified image payload ready to stream to the browser.
type ImageResult struct {
	Data        []byte
	ContentType string
}

// ImageProxy safely proxies and disk-caches remote TMDB/Douban images with SSRF and MIME enforcement.
type ImageProxy struct {
	cfg      *config.Manager
	cacheDir string
	client   *http.Client
	flight   *flightGroup
	sem      chan struct{}
	diskMu   sync.Mutex
	maxBytes int64
	diskCap  int64
	ttl      time.Duration

	// Test-only override for custom client / loopback mock URL validation.
	testAllowCustomHost string
}

func newImageProxy(cfg *config.Manager) *ImageProxy {
	cacheDir := ""
	if cfg != nil {
		cacheDir = cfg.DiscoverImagesDir()
	}
	p := &ImageProxy{
		cfg:      cfg,
		cacheDir: cacheDir,
		flight:   newFlightGroup(),
		sem:      make(chan struct{}, imageMaxConcurrency),
		maxBytes: imageMaxBytes,
		diskCap:  imageDiskCacheCap,
		ttl:      imageDiskCacheTTL,
	}
	p.client = p.buildHTTPClient()
	return p
}

func (p *ImageProxy) newGuard() *delivery.Guard {
	proxyFn := func() string {
		if p.cfg != nil {
			return p.cfg.Get().ScrapeProxyURL
		}
		return ""
	}
	opts := delivery.GuardOptions{
		ProxyURL:              proxyFn,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxRedirects:          3,
	}
	if p.testAllowCustomHost != "" {
		allow := p.testAllowCustomHost
		opts.AllowedLANHosts = func() []string { return []string{allow} }
	}
	return delivery.NewGuard(opts)
}

func (p *ImageProxy) buildHTTPClient() *http.Client {
	return p.newGuard().HTTPClient(15 * time.Second)
}

// SetHTTPClientForTest injects a test HTTP client and optional allowed host (for httptest servers only).
func (p *ImageProxy) SetHTTPClientForTest(client *http.Client, allowHost string) {
	if client != nil {
		p.client = client
	}
	p.testAllowCustomHost = strings.ToLower(strings.TrimSpace(allowHost))
}

// BuildTMDBProxyURL returns a relative backend image proxy URL for a TMDB image path.
func BuildTMDBProxyURL(path, size string) string {
	path = strings.TrimSpace(path)
	if !isValidTMDBImagePath(path) {
		return ""
	}
	if !allowedTMDBSizes[size] {
		size = "w500"
	}
	q := url.Values{}
	q.Set("provider", "tmdb")
	q.Set("size", size)
	q.Set("path", path)
	return "/api/v1/discover/image?" + q.Encode()
}

// BuildDoubanProxyURL returns a relative backend image proxy URL for an allowlisted Douban image URL.
func BuildDoubanProxyURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if strings.HasPrefix(rawURL, "http://") {
		rawURL = "https://" + strings.TrimPrefix(rawURL, "http://")
	}
	if err := validateDoubanImageURL(rawURL, ""); err != nil {
		return ""
	}
	q := url.Values{}
	q.Set("provider", "douban")
	q.Set("url", rawURL)
	return "/api/v1/discover/image?" + q.Encode()
}

func isValidTMDBImagePath(p string) bool {
	if !reTMDBImagePath.MatchString(p) {
		return false
	}
	if strings.Contains(p, "..") {
		return false
	}
	return true
}

func validateDoubanImageURL(rawURL, testAllowHost string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "无效的图片地址"}
	}
	if u.User != nil {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "图片地址不允许包含凭据"}
	}
	if u.Fragment != "" {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "无效的图片地址"}
	}
	if strings.Contains(u.Path, "..") || strings.Contains(rawURL, "..") {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "非法图片路径"}
	}
	hostLower := strings.ToLower(u.Hostname())
	if testAllowHost != "" && hostLower == testAllowHost && (u.Scheme == "http" || u.Scheme == "https") {
		return nil
	}
	if u.Scheme != "https" {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "仅支持 HTTPS 豆瓣图片地址"}
	}
	if u.Port() != "" {
		return &ImageProxyError{Status: http.StatusBadRequest, Message: "图片地址不允许指定端口"}
	}
	if !reDoubanImageHost.MatchString(hostLower) {
		return &ImageProxyError{Status: http.StatusForbidden, Message: "图片域名不在允许列表中"}
	}
	return nil
}

func (p *ImageProxy) resolveUpstream(provider, size, imgPath, rawURL string) (targetURL string, allowedHost string, isDouban bool, err error) {
	prov := strings.ToLower(strings.TrimSpace(provider))
	switch prov {
	case "tmdb":
		sz := strings.TrimSpace(size)
		if sz == "" {
			sz = "w500"
		}
		if !allowedTMDBSizes[sz] {
			return "", "", false, &ImageProxyError{Status: http.StatusBadRequest, Message: "不支持的图片尺寸"}
		}
		if !isValidTMDBImagePath(imgPath) {
			return "", "", false, &ImageProxyError{Status: http.StatusBadRequest, Message: "无效的 TMDB 图片路径"}
		}
		imgBase := "https://image.tmdb.org/t/p/w500"
		if p.cfg != nil {
			if custom := strings.TrimSpace(p.cfg.Get().TMDBImageBaseURL); custom != "" {
				imgBase = custom
			}
		}
		root := scraper.StripTMDBImageSizeSuffix(imgBase)
		parsedRoot, pErr := url.Parse(root)
		if pErr != nil || (parsedRoot.Scheme != "https" && parsedRoot.Scheme != "http") || parsedRoot.Hostname() == "" || parsedRoot.User != nil {
			return "", "", false, &ImageProxyError{Status: http.StatusBadRequest, Message: "无效的 TMDB 图片基址配置"}
		}
		if parsedRoot.Scheme != "https" && (p.testAllowCustomHost == "" || !strings.EqualFold(parsedRoot.Hostname(), p.testAllowCustomHost)) {
			return "", "", false, &ImageProxyError{Status: http.StatusBadRequest, Message: "TMDB 图片基址必须使用 HTTPS"}
		}
		return root + "/" + sz + imgPath, strings.ToLower(parsedRoot.Hostname()), false, nil

	case "douban":
		if vErr := validateDoubanImageURL(rawURL, p.testAllowCustomHost); vErr != nil {
			return "", "", true, vErr
		}
		u, _ := url.Parse(strings.TrimSpace(rawURL))
		return u.String(), strings.ToLower(u.Hostname()), true, nil

	default:
		return "", "", false, &ImageProxyError{Status: http.StatusBadRequest, Message: "不支持的图片来源"}
	}
}

// Fetch validates parameters, serves from disk cache if valid, or safely fetches from upstream with singleflight + concurrency cap.
func (p *ImageProxy) Fetch(ctx context.Context, provider, size, imgPath, rawURL string) (*ImageResult, error) {
	targetURL, allowedHost, isDouban, err := p.resolveUpstream(provider, size, imgPath, rawURL)
	if err != nil {
		return nil, err
	}

	cacheHash := sha256Hex(targetURL)
	if res, ok := p.readDiskCache(cacheHash); ok {
		return res, nil
	}

	val, err := p.flight.Do(cacheHash, func() (any, error) {
		if res, ok := p.readDiskCache(cacheHash); ok {
			return res, nil
		}
		// Bound concurrent upstream image downloads (cap 6).
		select {
		case p.sem <- struct{}{}:
			defer func() { <-p.sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		res, fErr := p.downloadAndVerify(ctx, targetURL, allowedHost, isDouban)
		if fErr != nil {
			return nil, fErr
		}
		p.writeDiskCache(cacheHash, res)
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*ImageResult), nil
}

func (p *ImageProxy) downloadAndVerify(ctx context.Context, targetURL, allowedHost string, isDouban bool) (*ImageResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, &ImageProxyError{Status: http.StatusBadRequest, Message: "无法构造图片请求"}
	}
	req.Header.Set("User-Agent", imageProxyBrowserUA)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.8")
	if isDouban {
		// Inject Referer for Douban hotlink protection; NEVER forward DoubanCookie!
		req.Header.Set("Referer", doubanImageRefererURL)
	}

	// Copy client with strict delivery.Guard SSRF + host allowlist redirect check.
	guard := p.newGuard()
	cli := *p.client
	cli.CheckRedirect = func(nextReq *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("重定向次数过多")
		}
		if nextReq.URL == nil || nextReq.URL.User != nil {
			return errors.New("非法的重定向地址")
		}
		if err := guard.ValidateHTTPURL(nextReq.URL.String()); err != nil {
			return err
		}
		// Never leak Cookie, Authorization, or other credential headers across redirects.
		delivery.StripSensitiveHeaders(nextReq.Header)
		nextHost := strings.ToLower(nextReq.URL.Hostname())
		if isDouban {
			if err := validateDoubanImageURL(nextReq.URL.String(), p.testAllowCustomHost); err != nil {
				return err
			}
			nextReq.Header.Set("Referer", doubanImageRefererURL)
			return nil
		}
		if nextReq.URL.Scheme != "https" && (p.testAllowCustomHost == "" || nextHost != p.testAllowCustomHost) {
			return errors.New("禁止重定向到非 HTTPS 地址")
		}
		if nextHost != allowedHost && nextHost != "image.tmdb.org" {
			return errors.New("禁止重定向到白名单外域名")
		}
		return nil
	}

	resp, err := cli.Do(req)
	if err != nil {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: "图片加载失败"}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, &ImageProxyError{Status: http.StatusNotFound, Message: "图片不存在"}
	}
	if resp.StatusCode >= 400 {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: fmt.Sprintf("上游图片返回状态 %d", resp.StatusCode)}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, p.maxBytes+1))
	if err != nil {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: "读取图片失败"}
	}
	if int64(len(data)) > p.maxBytes {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: "图片体积超出限制"}
	}
	if len(data) == 0 {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: "图片内容为空"}
	}

	mimeType, ok := detectAllowedImageMIME(data)
	if !ok {
		return nil, &ImageProxyError{Status: http.StatusBadGateway, Message: "上游返回非允许的图片类型"}
	}
	return &ImageResult{Data: data, ContentType: mimeType}, nil
}

// detectAllowedImageMIME inspects magic bytes (never trusting upstream Content-Type) and allows only jpeg/png/webp/gif/avif.
func detectAllowedImageMIME(data []byte) (string, bool) {
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := string(data[8:12])
		if brand == "avif" || brand == "avis" {
			return "image/avif", true
		}
	}
	detected := http.DetectContentType(data)
	switch detected {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return detected, true
	default:
		return "", false
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (p *ImageProxy) readDiskCache(hash string) (*ImageResult, bool) {
	if p.cacheDir == "" {
		return nil, false
	}
	imgPath := filepath.Join(p.cacheDir, hash+".img")
	info, err := os.Stat(imgPath)
	if err != nil || info.IsDir() {
		return nil, false
	}
	if time.Since(info.ModTime()) > p.ttl {
		_ = os.Remove(imgPath)
		return nil, false
	}
	raw, err := os.ReadFile(imgPath)
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	mimeType, ok := detectAllowedImageMIME(raw)
	if !ok {
		_ = os.Remove(imgPath)
		return nil, false
	}
	// Touch mtime for LRU ordering (best-effort).
	now := time.Now()
	_ = os.Chtimes(imgPath, now, now)
	return &ImageResult{Data: raw, ContentType: mimeType}, true
}

func (p *ImageProxy) writeDiskCache(hash string, res *ImageResult) {
	if p.cacheDir == "" || res == nil || len(res.Data) == 0 {
		return
	}
	if err := os.MkdirAll(p.cacheDir, 0o750); err != nil {
		return
	}
	dst := filepath.Join(p.cacheDir, hash+".img")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, res.Data, 0o640); err != nil {
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return
	}
	go p.pruneDiskCache()
}

// PruneDiskCache evicts expired image files and trims total cache size under 256MB (LRU by mtime).
func (p *ImageProxy) PruneDiskCache() {
	p.pruneDiskCache()
}

func (p *ImageProxy) pruneDiskCache() {
	if p.cacheDir == "" {
		return
	}
	p.diskMu.Lock()
	defer p.diskMu.Unlock()

	entries, err := os.ReadDir(p.cacheDir)
	if err != nil {
		return
	}
	type fileRec struct {
		path  string
		size  int64
		mtime time.Time
	}
	now := time.Now()
	var total int64
	kept := make([]fileRec, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		full := filepath.Join(p.cacheDir, name)
		info, iErr := e.Info()
		if iErr != nil {
			continue
		}
		if strings.HasSuffix(name, ".tmp") && now.Sub(info.ModTime()) > 10*time.Minute {
			_ = os.Remove(full)
			continue
		}
		if !strings.HasSuffix(name, ".img") {
			continue
		}
		if now.Sub(info.ModTime()) > p.ttl {
			_ = os.Remove(full)
			continue
		}
		total += info.Size()
		kept = append(kept, fileRec{path: full, size: info.Size(), mtime: info.ModTime()})
	}
	if total <= p.diskCap {
		return
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].mtime.Before(kept[j].mtime) })
	for _, f := range kept {
		if total <= p.diskCap {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}
