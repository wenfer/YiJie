package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/scraper"
)

const (
	defaultTMDBPosterBase = "https://image.tmdb.org/t/p"
	doubanRefererURL      = "https://movie.douban.com/"
	posterBrowserUA       = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	maxPosterBytes        = 4 << 20 // 4 MiB
)

// resolvePosterURL converts internal discover image proxy paths into direct upstream HTTPS URLs
// usable by IM adapters or server-side image uploaders.
func resolvePosterURL(rawURL string, cfg *config.Manager) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/api/v1/discover/image?") {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	q := u.Query()
	switch strings.ToLower(strings.TrimSpace(q.Get("provider"))) {
	case "tmdb":
		imgPath := strings.TrimSpace(q.Get("path"))
		if !strings.HasPrefix(imgPath, "/") || strings.Contains(imgPath, "..") {
			return ""
		}
		size := strings.TrimSpace(q.Get("size"))
		if size == "" {
			size = "w500"
		}
		base := defaultTMDBPosterBase
		if cfg != nil {
			if custom := strings.TrimSpace(cfg.Get().TMDBImageBaseURL); custom != "" {
				base = custom
			}
		}
		root := scraper.StripTMDBImageSizeSuffix(base)
		if root == "" {
			root = defaultTMDBPosterBase
		}
		return strings.TrimRight(root, "/") + "/" + size + imgPath

	case "douban":
		target := strings.TrimSpace(q.Get("url"))
		if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
			return target
		}
		return ""

	default:
		return ""
	}
}

func isDoubanImageURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "doubanio.com" || strings.HasSuffix(host, ".doubanio.com")
}

func fetchPosterBytes(ctx context.Context, guard *delivery.Guard, cli *http.Client, imgURL string) ([]byte, string, error) {
	if guard != nil {
		if err := guard.ValidateHTTPURL(imgURL); err != nil {
			return nil, "", err
		}
	}
	if cli == nil {
		cli = &http.Client{Timeout: 5 * time.Second}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, imgURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", posterBrowserUA)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.8")
	if isDoubanImageURL(imgURL) {
		req.Header.Set("Referer", doubanRefererURL)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("poster HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPosterBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 || len(data) > maxPosterBytes {
		return nil, "", errors.New("poster image size out of range")
	}

	ct := http.DetectContentType(data)
	if !strings.HasPrefix(ct, "image/") {
		return nil, "", fmt.Errorf("unexpected poster content-type %q", ct)
	}

	filename := "poster.jpg"
	switch ct {
	case "image/png":
		filename = "poster.png"
	case "image/webp":
		filename = "poster.webp"
	case "image/gif":
		filename = "poster.gif"
	}
	return data, filename, nil
}
