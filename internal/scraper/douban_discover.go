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
	"strconv"
	"strings"
	"time"
)

// ErrDoubanCircuitOpen indicates Douban requests are temporarily paused due to upstream rate-limit/anti-bot protection.
var ErrDoubanCircuitOpen = fmt.Errorf("%w: douban circuit open", ErrRateLimited)

var reDurationMins = regexp.MustCompile(`(\d+)\s*(?:分钟|min)`)

// DoubanChartItem is a normalized item returned by Douban subject_collection or search endpoints.
type DoubanChartItem struct {
	ID            string   `json:"id"`
	MediaType     string   `json:"media_type"` // "movie" | "tv"
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          int      `json:"year,omitempty"`
	Rating        float64  `json:"rating,omitempty"`
	Votes         int      `json:"votes,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Countries     []string `json:"countries,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
}

// DoubanRichDetail holds extended metadata parsed from Douban Rexxar detail endpoint.
type DoubanRichDetail struct {
	ID             string   `json:"id"`
	MediaType      string   `json:"media_type"`
	IMDBID         string   `json:"imdb_id,omitempty"`
	Title          string   `json:"title"`
	OriginalTitle  string   `json:"original_title,omitempty"`
	Overview       string   `json:"overview,omitempty"`
	Year           int      `json:"year,omitempty"`
	ReleaseDate    string   `json:"release_date,omitempty"`
	RuntimeMinutes int      `json:"runtime_minutes,omitempty"`
	EpisodesCount  int      `json:"episodes_count,omitempty"`
	Rating         float64  `json:"rating,omitempty"`
	Votes          int      `json:"votes,omitempty"`
	Genres         []string `json:"genres,omitempty"`
	Countries      []string `json:"countries,omitempty"`
	PosterURL      string   `json:"poster_url,omitempty"`
	Directors      []Actor  `json:"directors,omitempty"`
	Actors         []Actor  `json:"actors,omitempty"`
}

func (p *DoubanProvider) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

// SetCircuitConfigForTest customizes circuit cooldown and clock in unit tests.
func (p *DoubanProvider) SetCircuitConfigForTest(cooldown time.Duration, nowFn func() time.Time) {
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	if cooldown > 0 {
		p.cbCooldown = cooldown
	}
	if nowFn != nil {
		p.nowFn = nowFn
	}
}

// IsCircuitOpen reports whether Douban remote requests are currently in cooldown.
func (p *DoubanProvider) IsCircuitOpen() (bool, string) {
	if p == nil {
		return false, ""
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	if !p.cbUntil.IsZero() && p.now().Before(p.cbUntil) {
		return true, p.cbReason
	}
	return false, ""
}

// TripCircuit opens the Douban circuit breaker for the configured cooldown window (default 15m).
func (p *DoubanProvider) TripCircuit(reason string) {
	if p == nil {
		return
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	cd := p.cbCooldown
	if cd <= 0 {
		cd = 15 * time.Minute
	}
	p.cbUntil = p.now().Add(cd)
	p.cbReason = strings.TrimSpace(reason)
}

// ResetCircuit clears any active Douban circuit breaker (e.g. after settings update).
func (p *DoubanProvider) ResetCircuit() {
	if p == nil {
		return
	}
	p.cbMu.Lock()
	defer p.cbMu.Unlock()
	p.cbUntil = time.Time{}
	p.cbReason = ""
}

// FetchCollection retrieves a Douban Rexxar subject_collection (e.g. movie_hot_gaia, tv_hot, tv_animation, movie_top250).
func (p *DoubanProvider) FetchCollection(ctx context.Context, collection, defaultMediaType string, start, count int) ([]DoubanChartItem, int, error) {
	if open, reason := p.IsCircuitOpen(); open {
		return nil, 0, fmt.Errorf("%w (%s)", ErrDoubanCircuitOpen, reason)
	}
	if start < 0 {
		start = 0
	}
	if count <= 0 || count > 50 {
		count = 20
	}
	params := url.Values{}
	params.Set("start", strconv.Itoa(start))
	params.Set("count", strconv.Itoa(count))
	params.Set("for_mobile", "1")

	endpoint := fmt.Sprintf("%s/subject_collection/%s/items?%s", p.effectiveBaseURL(), url.PathEscape(collection), params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	p.applyHeaders(req, "https://m.douban.com/movie/")

	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 1)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 || resp.StatusCode == http.StatusForbidden {
		p.TripCircuit(fmt.Sprintf("HTTP %d", resp.StatusCode))
		return nil, 0, fmt.Errorf("%w: status %d", ErrDoubanCircuitOpen, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, 0, fmt.Errorf("douban collection %s status %d", collection, resp.StatusCode)
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, 0, err
	}
	if strings.HasPrefix(strings.TrimSpace(string(rawBytes)), "<") {
		p.TripCircuit("HTML anti-bot response")
		return nil, 0, ErrDoubanCircuitOpen
	}

	var parsed struct {
		Total int                  `json:"total"`
		Items []doubanCollectionIt `json:"subject_collection_items"`
		Alt   []doubanCollectionIt `json:"items"`
	}
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return nil, 0, err
	}
	nodes := parsed.Items
	if len(nodes) == 0 {
		nodes = parsed.Alt
	}

	out := make([]DoubanChartItem, 0, len(nodes))
	for _, n := range nodes {
		id := strings.TrimSpace(n.ID)
		title := strings.TrimSpace(n.Title)
		if id == "" || title == "" {
			continue
		}
		mt := defaultMediaType
		if strings.EqualFold(n.Type, "tv") || strings.EqualFold(n.Subtype, "tv") {
			mt = "tv"
		} else if strings.EqualFold(n.Type, "movie") || strings.EqualFold(n.Subtype, "movie") {
			mt = "movie"
		}
		if mt != "tv" {
			mt = "movie"
		}
		yr, _ := strconv.Atoi(strings.TrimSpace(n.Year))
		if yr == 0 && n.CardSubtitle != "" {
			if m := reDatePrefix.FindStringSubmatch(n.CardSubtitle); len(m) > 1 && len(m[1]) >= 4 {
				yr, _ = strconv.Atoi(m[1][:4])
			}
		}
		var rating float64
		var votes int
		if n.Rating != nil {
			rating = normalizeRating(n.Rating.Value)
			votes = n.Rating.Count
		}
		poster := strings.TrimSpace(n.CoverURL)
		if n.Cover != nil && strings.TrimSpace(n.Cover.URL) != "" {
			poster = strings.TrimSpace(n.Cover.URL)
		}
		if n.Pic != nil {
			poster = firstNonEmpty(n.Pic.Normal, n.Pic.Large, poster)
		}
		genres := n.Genres
		if len(genres) == 0 && n.CardSubtitle != "" {
			genres = parseDoubanSubtitleGenres(n.CardSubtitle)
		}
		out = append(out, DoubanChartItem{
			ID:            id,
			MediaType:     mt,
			Title:         title,
			OriginalTitle: strings.TrimSpace(n.OriginalTitle),
			Year:          yr,
			Rating:        rating,
			Votes:         votes,
			Overview:      strings.TrimSpace(firstNonEmpty(n.Description, n.CardSubtitle)),
			Genres:        genres,
			Countries:     n.Countries,
			PosterURL:     poster,
		})
	}
	total := parsed.Total
	if total < len(out) {
		total = len(out)
	}
	return out, total, nil
}

type doubanCollectionIt struct {
	ID            string   `json:"id"`
	Type          string   `json:"type"`
	Subtype       string   `json:"subtype"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title"`
	Year          string   `json:"year"`
	CardSubtitle  string   `json:"card_subtitle"`
	Description   string   `json:"description"`
	Genres        []string `json:"genres"`
	Countries     []string `json:"countries"`
	CoverURL      string   `json:"cover_url"`
	Cover         *struct {
		URL string `json:"url"`
	} `json:"cover"`
	Pic *struct {
		Normal string `json:"normal"`
		Large  string `json:"large"`
	} `json:"pic"`
	Rating *struct {
		Value float64 `json:"value"`
		Count int     `json:"count"`
	} `json:"rating"`
}

func parseDoubanSubtitleGenres(sub string) []string {
	parts := strings.Split(sub, "/")
	if len(parts) < 3 {
		return nil
	}
	// Typical Douban card_subtitle: "2024 / 中国大陆 / 科幻 悬疑 / 导演 / 主演"
	tokens := strings.Fields(strings.TrimSpace(parts[2]))
	out := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// SearchDiscover searches Douban honoring the circuit breaker and converts results to DoubanChartItem.
func (p *DoubanProvider) SearchDiscover(ctx context.Context, query, mediaType string, year int) ([]DoubanChartItem, error) {
	if open, reason := p.IsCircuitOpen(); open {
		return nil, fmt.Errorf("%w (%s)", ErrDoubanCircuitOpen, reason)
	}
	cands, err := p.Search(ctx, query, year, mediaType, "zh-CN")
	if err != nil {
		if errors.Is(err, ErrRateLimited) || strings.Contains(err.Error(), "风控") {
			p.TripCircuit(err.Error())
		}
		return nil, err
	}
	out := make([]DoubanChartItem, 0, len(cands))
	for _, c := range cands {
		out = append(out, DoubanChartItem{
			ID:            c.ExternalID,
			MediaType:     c.MediaType,
			Title:         c.Title,
			OriginalTitle: c.OriginalTitle,
			Year:          c.Year,
			Rating:        normalizeRating(c.Rating),
			Overview:      c.Overview,
			Genres:        parseDoubanSubtitleGenres(c.Overview),
			PosterURL:     c.PosterURL,
		})
	}
	return out, nil
}

// FetchRichDetail retrieves extended detail from Douban mobile Rexxar API with circuit breaker protection.
func (p *DoubanProvider) FetchRichDetail(ctx context.Context, mediaType, externalID string) (*DoubanRichDetail, error) {
	if open, reason := p.IsCircuitOpen(); open {
		return nil, fmt.Errorf("%w (%s)", ErrDoubanCircuitOpen, reason)
	}
	id := strings.TrimPrefix(strings.TrimSpace(externalID), "douban:")
	if id == "" {
		return nil, ErrNoSearchResult
	}
	if mediaType != "tv" {
		mediaType = "movie"
	}
	detail, err := p.fetchRichDetailEndpoint(ctx, mediaType, id)
	if err != nil {
		var statusErr *doubanStatusError
		if errors.As(err, &statusErr) && statusErr.code == http.StatusNotFound {
			alt := "tv"
			if mediaType == "tv" {
				alt = "movie"
			}
			if d2, err2 := p.fetchRichDetailEndpoint(ctx, alt, id); err2 == nil {
				return d2, nil
			}
		}
		return nil, err
	}
	return detail, nil
}

func (p *DoubanProvider) fetchRichDetailEndpoint(ctx context.Context, mediaType, id string) (*DoubanRichDetail, error) {
	endpoint := fmt.Sprintf("%s/%s/%s?for_mobile=1", p.effectiveBaseURL(), mediaType, url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	p.applyHeaders(req, "https://m.douban.com/")

	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 1)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 || resp.StatusCode == http.StatusForbidden {
		p.TripCircuit(fmt.Sprintf("HTTP %d", resp.StatusCode))
		return nil, fmt.Errorf("%w: status %d", ErrDoubanCircuitOpen, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, &doubanStatusError{code: resp.StatusCode}
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(strings.TrimSpace(string(rawBytes)), "<") {
		p.TripCircuit("HTML anti-bot response")
		return nil, ErrDoubanCircuitOpen
	}

	var raw struct {
		ID            string   `json:"id"`
		Title         string   `json:"title"`
		OriginalTitle string   `json:"original_title"`
		Aka           []string `json:"aka"`
		Year          string   `json:"year"`
		Pubdate       []string `json:"pubdate"`
		Pubdates      []string `json:"pubdates"`
		Durations     []string `json:"durations"`
		EpisodesCount int      `json:"episodes_count"`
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
			Count int     `json:"count"`
		} `json:"rating"`
		Actors []struct {
			Name      string `json:"name"`
			Character string `json:"character"`
			Avatar    *struct {
				Normal string `json:"normal"`
				Large  string `json:"large"`
			} `json:"avatar"`
		} `json:"actors"`
		Directors []struct {
			Name   string `json:"name"`
			Avatar *struct {
				Normal string `json:"normal"`
				Large  string `json:"large"`
			} `json:"avatar"`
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
	runtimeMins := 0
	for _, dur := range raw.Durations {
		if m := reDurationMins.FindStringSubmatch(dur); len(m) > 1 {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				runtimeMins = v
				break
			}
		}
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
	var votes int
	if raw.Rating != nil {
		rating = normalizeRating(raw.Rating.Value)
		votes = raw.Rating.Count
	}

	out := &DoubanRichDetail{
		ID:             firstNonEmpty(strings.TrimSpace(raw.ID), id),
		MediaType:      mediaType,
		Title:          strings.TrimSpace(raw.Title),
		OriginalTitle:  origTitle,
		Overview:       strings.TrimSpace(raw.Intro),
		Year:           yr,
		ReleaseDate:    premiere,
		RuntimeMinutes: runtimeMins,
		EpisodesCount:  raw.EpisodesCount,
		Rating:         rating,
		Votes:          votes,
		Genres:         raw.Genres,
		Countries:      raw.Countries,
		PosterURL:      poster,
	}
	for i, d := range raw.Directors {
		if i >= 6 || strings.TrimSpace(d.Name) == "" {
			continue
		}
		thumb := ""
		if d.Avatar != nil {
			thumb = firstNonEmpty(d.Avatar.Normal, d.Avatar.Large)
		}
		out.Directors = append(out.Directors, Actor{
			Name:      strings.TrimSpace(d.Name),
			Character: "导演",
			Thumb:     thumb,
			Order:     i,
		})
	}
	for i, a := range raw.Actors {
		if i >= 12 || strings.TrimSpace(a.Name) == "" {
			continue
		}
		thumb := ""
		if a.Avatar != nil {
			thumb = firstNonEmpty(a.Avatar.Normal, a.Avatar.Large)
		}
		out.Actors = append(out.Actors, Actor{
			Name:      strings.TrimSpace(a.Name),
			Character: strings.TrimSpace(a.Character),
			Thumb:     thumb,
			Order:     i,
		})
	}
	return out, nil
}
