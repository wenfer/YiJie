package scraper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
)

const (
	defaultDoubanBaseURL    = "https://m.douban.com/rexxar/api/v2"
	defaultDoubanSuggestURL = "https://movie.douban.com/j/subject_suggest"
	doubanMobileUA          = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.42 NetType/WIFI Language/zh_CN"
)

var reDatePrefix = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2}|\d{4})\b`)

// DoubanProvider implements Provider against Douban mobile Rexxar API with subject_suggest fallback.
type DoubanProvider struct {
	cfg        *config.Manager
	cfgFn      func() config.Config
	client     *http.Client
	limiter    *rateLimiter
	baseURL    string
	suggestURL string

	cbMu       sync.Mutex
	cbUntil    time.Time
	cbReason   string
	cbCooldown time.Duration
	nowFn      func() time.Time
}

func NewDoubanProvider(cfg *config.Manager, client *http.Client) *DoubanProvider {
	var fn func() config.Config
	if cfg != nil {
		fn = cfg.Get
	}
	p := &DoubanProvider{
		cfg:        cfg,
		cfgFn:      fn,
		limiter:    newRateLimiter(1200 * time.Millisecond),
		baseURL:    defaultDoubanBaseURL,
		suggestURL: defaultDoubanSuggestURL,
		cbCooldown: 15 * time.Minute,
		nowFn:      time.Now,
	}
	if client == nil {
		client = NewProxyHTTPClient(20*time.Second, func() string { return p.readCfg().ScrapeProxyURL })
	}
	p.client = client
	return p
}

func NewDoubanProviderWithEndpoints(cfg *config.Manager, client *http.Client, baseURL, suggestURL string) *DoubanProvider {
	p := NewDoubanProvider(cfg, client)
	if strings.TrimSpace(baseURL) != "" {
		p.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	if suggestURL != "" {
		p.suggestURL = strings.TrimRight(strings.TrimSpace(suggestURL), "/")
	}
	return p
}

func (p *DoubanProvider) Name() string { return "douban" }

func (p *DoubanProvider) readCfg() config.Config {
	if p.cfgFn != nil {
		return p.cfgFn()
	}
	if p.cfg != nil {
		return p.cfg.Get()
	}
	return config.DefaultConfig()
}

func (p *DoubanProvider) effectiveBaseURL() string {
	if custom := strings.TrimRight(strings.TrimSpace(p.readCfg().DoubanBaseURL), "/"); custom != "" {
		return custom
	}
	return p.baseURL
}

func (p *DoubanProvider) cookie() string {
	return strings.TrimSpace(p.readCfg().DoubanCookie)
}

func (p *DoubanProvider) applyHeaders(req *http.Request, referer string) {
	req.Header.Set("User-Agent", doubanMobileUA)
	req.Header.Set("Referer", referer)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if ck := p.cookie(); ck != "" {
		req.Header.Set("Cookie", ck)
	}
}

func (p *DoubanProvider) Search(ctx context.Context, query string, year int, mediaType, _ string) ([]SearchCandidate, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if mediaType != "tv" {
		mediaType = "movie"
	}

	cands, rErr := p.searchRexxar(ctx, query, year, mediaType)
	if rErr == nil && len(cands) > 0 {
		return cands, nil
	}

	if p.suggestURL != "" {
		sCands, sErr := p.searchSuggest(ctx, query, year, mediaType)
		if sErr == nil && len(sCands) > 0 {
			return sCands, nil
		}
		if rErr != nil {
			return nil, rErr
		}
		return sCands, sErr
	}
	return cands, rErr
}

func (p *DoubanProvider) searchRexxar(ctx context.Context, query string, year int, mediaType string) ([]SearchCandidate, error) {
	params := url.Values{}
	params.Set("q", query)
	params.Set("type", mediaType)
	params.Set("start", "0")
	params.Set("count", "15")

	endpoint := fmt.Sprintf("%s/search?%s", p.effectiveBaseURL(), params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	p.applyHeaders(req, "https://m.douban.com/")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")

	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: 豆瓣检索返回状态 %d（可能触发频控，请在刮削配置中补充 Cookie）", ErrRateLimited, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("douban search status %d", resp.StatusCode)
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(rawBytes))
	if strings.HasPrefix(trimmed, "<") {
		return nil, errors.New("豆瓣返回了风控校验页，可尝试在刮削配置中填写豆瓣 Cookie")
	}

	var parsed struct {
		Subjects []doubanSearchNode `json:"subjects"`
		Items    []struct {
			TargetType string           `json:"target_type"`
			Target     doubanSearchNode `json:"target"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return nil, err
	}

	nodes := make([]doubanSearchNode, 0, len(parsed.Subjects)+len(parsed.Items))
	nodes = append(nodes, parsed.Subjects...)
	for _, it := range parsed.Items {
		if it.Target.ID != "" {
			if it.Target.Subtype == "" {
				it.Target.Subtype = it.TargetType
			}
			nodes = append(nodes, it.Target)
		}
	}

	out := make([]SearchCandidate, 0, len(nodes))
	for _, n := range nodes {
		id := strings.TrimSpace(n.ID)
		if id == "" || strings.TrimSpace(n.Title) == "" {
			continue
		}
		yr, _ := strconv.Atoi(strings.TrimSpace(n.Year))
		mtype := mediaType
		if strings.EqualFold(n.Subtype, "tv") {
			mtype = "tv"
		} else if strings.EqualFold(n.Subtype, "movie") {
			mtype = "movie"
		}
		rating := n.Rate
		if rating == 0 && n.Rating != nil {
			rating = n.Rating.Value
		}
		poster := n.CoverURL
		if poster == "" && n.Pic != nil {
			poster = firstNonEmpty(n.Pic.Normal, n.Pic.Large)
		}
		out = append(out, SearchCandidate{
			ExternalID:    id,
			Provider:      "douban",
			MediaType:     mtype,
			Title:         strings.TrimSpace(n.Title),
			OriginalTitle: strings.TrimSpace(n.OriginalTitle),
			Overview:      strings.TrimSpace(n.CardSubtitle),
			Year:          yr,
			PosterURL:     poster,
			Rating:        rating,
		})
	}
	rankDoubanCandidates(out, query, year, mediaType)
	return out, nil
}

func (p *DoubanProvider) searchSuggest(ctx context.Context, query string, year int, mediaType string) ([]SearchCandidate, error) {
	params := url.Values{}
	params.Set("q", query)
	endpoint := fmt.Sprintf("%s?%s", p.suggestURL, params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	p.applyHeaders(req, "https://movie.douban.com/")

	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: 豆瓣联想检索返回状态 %d", ErrRateLimited, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("douban suggest status %d", resp.StatusCode)
	}

	var rows []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		SubTitle string `json:"sub_title"`
		Type     string `json:"type"`
		Year     string `json:"year"`
		Img      string `json:"img"`
		Episode  string `json:"episode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, err
	}

	out := make([]SearchCandidate, 0, len(rows))
	for _, r := range rows {
		if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Title) == "" {
			continue
		}
		yr, _ := strconv.Atoi(strings.TrimSpace(r.Year))
		mtype := "movie"
		if strings.EqualFold(r.Type, "tv") || strings.TrimSpace(r.Episode) != "" {
			mtype = "tv"
		}
		out = append(out, SearchCandidate{
			ExternalID:    strings.TrimSpace(r.ID),
			Provider:      "douban",
			MediaType:     mtype,
			Title:         strings.TrimSpace(r.Title),
			OriginalTitle: strings.TrimSpace(r.SubTitle),
			Year:          yr,
			PosterURL:     strings.TrimSpace(r.Img),
		})
	}
	rankDoubanCandidates(out, query, year, mediaType)
	return out, nil
}

func (p *DoubanProvider) FetchDetail(ctx context.Context, externalID, mediaType string, _, _ int, _ string) (*MetadataDetail, error) {
	id := strings.TrimPrefix(strings.TrimSpace(externalID), "douban:")
	if id == "" {
		return nil, ErrNoSearchResult
	}
	if mediaType != "tv" {
		mediaType = "movie"
	}

	detail, err := p.fetchDetailEndpoint(ctx, mediaType, id)
	if err != nil {
		var statusErr *doubanStatusError
		if errors.As(err, &statusErr) && statusErr.code == http.StatusNotFound {
			altType := "tv"
			if mediaType == "tv" {
				altType = "movie"
			}
			if alt, altErr := p.fetchDetailEndpoint(ctx, altType, id); altErr == nil {
				return alt, nil
			}
		}
		return nil, err
	}
	return detail, nil
}

type doubanStatusError struct {
	code int
}

func (e *doubanStatusError) Error() string {
	return fmt.Sprintf("douban detail status %d", e.code)
}

func (p *DoubanProvider) fetchDetailEndpoint(ctx context.Context, mediaType, id string) (*MetadataDetail, error) {
	endpoint := fmt.Sprintf("%s/%s/%s?for_mobile=1", p.effectiveBaseURL(), mediaType, url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	p.applyHeaders(req, "https://m.douban.com/")

	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: 豆瓣详情接口返回状态 %d（请在刮削配置中补充 Cookie 后重试）", ErrRateLimited, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, &doubanStatusError{code: resp.StatusCode}
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(strings.TrimSpace(string(rawBytes)), "<") {
		return nil, errors.New("豆瓣详情返回了风控校验页，可尝试在刮削配置中填写豆瓣 Cookie")
	}

	var raw struct {
		ID            string   `json:"id"`
		Title         string   `json:"title"`
		OriginalTitle string   `json:"original_title"`
		Aka           []string `json:"aka"`
		Year          string   `json:"year"`
		Pubdate       []string `json:"pubdate"`
		Pubdates      []string `json:"pubdates"`
		Intro         string   `json:"intro"`
		Genres        []string `json:"genres"`
		Countries     []string `json:"countries"`
		CoverURL      string   `json:"cover_url"`
		Pic           *struct {
			Large  string `json:"large"`
			Normal string `json:"normal"`
		} `json:"pic"`
		Cover *struct {
			Image *struct {
				Large *struct {
					URL string `json:"url"`
				} `json:"large"`
				Normal *struct {
					URL string `json:"url"`
				} `json:"normal"`
			} `json:"image"`
		} `json:"cover"`
		Rating *struct {
			Value float64 `json:"value"`
		} `json:"rating"`
		Actors []struct {
			Name      string `json:"name"`
			Character string `json:"character"`
		} `json:"actors"`
		Directors []struct {
			Name string `json:"name"`
		} `json:"directors"`
	}
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		return nil, err
	}

	yr, _ := strconv.Atoi(strings.TrimSpace(raw.Year))
	origTitle := strings.TrimSpace(raw.OriginalTitle)
	if origTitle == "" && len(raw.Aka) > 0 {
		origTitle = strings.TrimSpace(raw.Aka[0])
	}

	premiere := ""
	pubList := raw.Pubdates
	if len(pubList) == 0 {
		pubList = raw.Pubdate
	}
	for _, pStr := range pubList {
		if m := reDatePrefix.FindStringSubmatch(pStr); len(m) > 1 {
			premiere = m[1]
			break
		}
	}
	if premiere == "" && yr > 0 {
		premiere = strconv.Itoa(yr)
	}

	poster := strings.TrimSpace(raw.CoverURL)
	if raw.Pic != nil {
		poster = firstNonEmpty(raw.Pic.Large, raw.Pic.Normal, poster)
	}
	if poster == "" && raw.Cover != nil && raw.Cover.Image != nil {
		if raw.Cover.Image.Large != nil {
			poster = raw.Cover.Image.Large.URL
		}
		if poster == "" && raw.Cover.Image.Normal != nil {
			poster = raw.Cover.Image.Normal.URL
		}
	}

	var rating float64
	if raw.Rating != nil {
		rating = raw.Rating.Value
	}

	out := &MetadataDetail{
		ExternalID:    firstNonEmpty(strings.TrimSpace(raw.ID), id),
		Provider:      "douban",
		Title:         strings.TrimSpace(raw.Title),
		OriginalTitle: origTitle,
		Overview:      strings.TrimSpace(raw.Intro),
		Year:          yr,
		PremiereDate:  premiere,
		Rating:        rating,
		Genres:        raw.Genres,
		Studios:       raw.Countries,
		PosterURL:     poster,
	}
	for i, a := range raw.Actors {
		if i >= 12 {
			break
		}
		out.Actors = append(out.Actors, Actor{
			Name:      strings.TrimSpace(a.Name),
			Character: strings.TrimSpace(a.Character),
			Order:     i,
		})
	}
	if len(out.Actors) == 0 {
		for i, d := range raw.Directors {
			if i >= 6 {
				break
			}
			out.Actors = append(out.Actors, Actor{
				Name:      strings.TrimSpace(d.Name),
				Character: "导演",
				Order:     i,
			})
		}
	}
	return out, nil
}

func (p *DoubanProvider) DownloadImage(ctx context.Context, imageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	p.applyHeaders(req, "https://movie.douban.com/")
	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("douban image status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
}

type doubanSearchNode struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title"`
	Subtype       string  `json:"subtype"`
	Year          string  `json:"year"`
	Rate          float64 `json:"rate"`
	CardSubtitle  string  `json:"card_subtitle"`
	CoverURL      string  `json:"cover_url"`
	Pic           *struct {
		Normal string `json:"normal"`
		Large  string `json:"large"`
	} `json:"pic"`
	Rating *struct {
		Value float64 `json:"value"`
	} `json:"rating"`
}

func rankDoubanCandidates(cands []SearchCandidate, query string, year int, mediaType string) {
	qLower := strings.ToLower(strings.TrimSpace(query))
	score := func(c SearchCandidate) int {
		s := 0
		if c.MediaType == mediaType {
			s += 30
		}
		if year > 0 && c.Year == year {
			s += 100
		} else if year > 0 && c.Year > 0 && c.Year != year {
			s -= 40
		}
		if strings.ToLower(strings.TrimSpace(c.Title)) == qLower || strings.ToLower(strings.TrimSpace(c.OriginalTitle)) == qLower {
			s += 80
		}
		return s
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return score(cands[i]) > score(cands[j])
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
