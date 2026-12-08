package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// TMDBMediaItem is a normalized item returned by TMDB discover/trending/search/recommendations endpoints.
type TMDBMediaItem struct {
	ID               int     `json:"id"`
	MediaType        string  `json:"media_type"` // "movie" | "tv"
	Title            string  `json:"title"`
	OriginalTitle    string  `json:"original_title,omitempty"`
	Overview         string  `json:"overview,omitempty"`
	ReleaseDate      string  `json:"release_date,omitempty"`
	Year             int     `json:"year,omitempty"`
	GenreIDs         []int   `json:"genre_ids,omitempty"`
	VoteAverage      float64 `json:"vote_average,omitempty"`
	VoteCount        int     `json:"vote_count,omitempty"`
	Popularity       float64 `json:"popularity,omitempty"`
	OriginalLanguage string  `json:"original_language,omitempty"`
	PosterPath       string  `json:"poster_path,omitempty"`
	BackdropPath     string  `json:"backdrop_path,omitempty"`
}

// TMDBPagedResult holds a paged list from TMDB v3 endpoints.
type TMDBPagedResult struct {
	Page         int             `json:"page"`
	TotalPages   int             `json:"total_pages"`
	TotalResults int             `json:"total_results"`
	Items        []TMDBMediaItem `json:"items"`
}

// TMDBDiscoverParams specifies query filters for /discover/{movie|tv}.
type TMDBDiscoverParams struct {
	MediaType    string  // "movie" | "tv"
	WithGenres   string  // comma-separated (AND) or pipe-separated (OR) TMDB genre IDs
	YearFrom     int
	YearTo       int
	DateTo       string // optional YYYY-MM-DD upper bound
	SortBy       string // e.g. popularity.desc, vote_average.desc, primary_release_date.desc
	VoteAvgGte   float64
	VoteCountGte int
	Page         int
	Lang         string
}

type TMDBGenre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type TMDBPerson struct {
	ID          int    `json:"id,omitempty"`
	Name        string `json:"name"`
	Character   string `json:"character,omitempty"`
	Job         string `json:"job,omitempty"`
	ProfilePath string `json:"profile_path,omitempty"`
	Order       int    `json:"order,omitempty"`
}

// TMDBRichDetail is the extended detail response used by Discover detail aggregation.
type TMDBRichDetail struct {
	ID               int             `json:"id"`
	MediaType        string          `json:"media_type"`
	IMDBID           string          `json:"imdb_id,omitempty"`
	Title            string          `json:"title"`
	OriginalTitle    string          `json:"original_title,omitempty"`
	Overview         string          `json:"overview,omitempty"`
	ReleaseDate      string          `json:"release_date,omitempty"`
	Year             int             `json:"year,omitempty"`
	RuntimeMinutes   int             `json:"runtime_minutes,omitempty"`
	SeasonsCount     int             `json:"seasons_count,omitempty"`
	EpisodesCount    int             `json:"episodes_count,omitempty"`
	OfficialRating   string          `json:"official_rating,omitempty"`
	VoteAverage      float64         `json:"vote_average,omitempty"`
	VoteCount        int             `json:"vote_count,omitempty"`
	OriginalLanguage string          `json:"original_language,omitempty"`
	PosterPath       string          `json:"poster_path,omitempty"`
	BackdropPath     string          `json:"backdrop_path,omitempty"`
	Genres           []TMDBGenre     `json:"genres,omitempty"`
	Directors        []TMDBPerson    `json:"directors,omitempty"`
	Cast             []TMDBPerson    `json:"cast,omitempty"`
	Similar          []TMDBMediaItem `json:"similar,omitempty"`
}

type tmdbRawListItem struct {
	ID               int     `json:"id"`
	MediaType        string  `json:"media_type"`
	Title            string  `json:"title"`
	Name             string  `json:"name"`
	OriginalTitle    string  `json:"original_title"`
	OriginalName     string  `json:"original_name"`
	Overview         string  `json:"overview"`
	ReleaseDate      string  `json:"release_date"`
	FirstAirDate     string  `json:"first_air_date"`
	GenreIDs         []int   `json:"genre_ids"`
	VoteAverage      float64 `json:"vote_average"`
	VoteCount        int     `json:"vote_count"`
	Popularity       float64 `json:"popularity"`
	OriginalLanguage string  `json:"original_language"`
	PosterPath       string  `json:"poster_path"`
	BackdropPath     string  `json:"backdrop_path"`
}

type tmdbRawPagedResp struct {
	Page         int               `json:"page"`
	TotalPages   int               `json:"total_pages"`
	TotalResults int               `json:"total_results"`
	Results      []tmdbRawListItem `json:"results"`
}

func (p *TMDBProvider) defaultLang(lang string) string {
	if s := strings.TrimSpace(lang); s != "" {
		return s
	}
	if langs := p.readCfg().MetadataLanguages; len(langs) > 0 && strings.TrimSpace(langs[0]) != "" {
		return strings.TrimSpace(langs[0])
	}
	return "zh-CN"
}

func (p *TMDBProvider) doTMDBJSON(ctx context.Context, path string, params url.Values, dest any) error {
	key := p.apiKey()
	if key == "" {
		return ErrInvalidAPIKey
	}
	if params == nil {
		params = url.Values{}
	}
	params.Set("api_key", key)
	endpoint := fmt.Sprintf("%s%s?%s", p.effectiveBaseURL(), path, params.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return sanitizeTMDBError(err, key)
	}
	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
	if err != nil {
		return sanitizeTMDBError(err, key)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return ErrInvalidAPIKey
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("tmdb status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
		return sanitizeTMDBError(err, key)
	}
	return nil
}

func convertTMDBRawItems(raw []tmdbRawListItem, defaultMediaType string) []TMDBMediaItem {
	out := make([]TMDBMediaItem, 0, len(raw))
	for _, r := range raw {
		mt := strings.ToLower(strings.TrimSpace(r.MediaType))
		if mt == "" {
			mt = defaultMediaType
		}
		if mt != "movie" && mt != "tv" {
			continue
		}
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = strings.TrimSpace(r.Name)
		}
		if r.ID <= 0 || title == "" {
			continue
		}
		orig := strings.TrimSpace(r.OriginalTitle)
		if orig == "" {
			orig = strings.TrimSpace(r.OriginalName)
		}
		dateStr := strings.TrimSpace(r.ReleaseDate)
		if dateStr == "" {
			dateStr = strings.TrimSpace(r.FirstAirDate)
		}
		yr := 0
		if len(dateStr) >= 4 {
			yr, _ = strconv.Atoi(dateStr[:4])
		}
		out = append(out, TMDBMediaItem{
			ID:               r.ID,
			MediaType:        mt,
			Title:            title,
			OriginalTitle:    orig,
			Overview:         strings.TrimSpace(r.Overview),
			ReleaseDate:      dateStr,
			Year:             yr,
			GenreIDs:         r.GenreIDs,
			VoteAverage:      normalizeRating(r.VoteAverage),
			VoteCount:        r.VoteCount,
			Popularity:       r.Popularity,
			OriginalLanguage: strings.ToLower(strings.TrimSpace(r.OriginalLanguage)),
			PosterPath:       strings.TrimSpace(r.PosterPath),
			BackdropPath:     strings.TrimSpace(r.BackdropPath),
		})
	}
	return out
}

func clampTMDBPage(page int) int {
	if page < 1 {
		return 1
	}
	if page > 500 {
		return 500
	}
	return page
}

// Discover queries TMDB /discover/{movie|tv}.
func (p *TMDBProvider) Discover(ctx context.Context, in TMDBDiscoverParams) (*TMDBPagedResult, error) {
	mt := "movie"
	if in.MediaType == "tv" {
		mt = "tv"
	}
	page := clampTMDBPage(in.Page)
	params := url.Values{}
	params.Set("language", p.defaultLang(in.Lang))
	params.Set("page", strconv.Itoa(page))
	params.Set("include_adult", "false")
	if strings.TrimSpace(in.WithGenres) != "" {
		params.Set("with_genres", strings.TrimSpace(in.WithGenres))
	}
	if strings.TrimSpace(in.SortBy) != "" {
		params.Set("sort_by", strings.TrimSpace(in.SortBy))
	} else {
		params.Set("sort_by", "popularity.desc")
	}
	if in.VoteAvgGte > 0 {
		params.Set("vote_average.gte", fmt.Sprintf("%.1f", in.VoteAvgGte))
	}
	if in.VoteCountGte > 0 {
		params.Set("vote_count.gte", strconv.Itoa(in.VoteCountGte))
	}
	if in.YearFrom > 0 {
		if mt == "tv" {
			params.Set("first_air_date.gte", fmt.Sprintf("%04d-01-01", in.YearFrom))
		} else {
			params.Set("primary_release_date.gte", fmt.Sprintf("%04d-01-01", in.YearFrom))
		}
	}
	if in.YearTo > 0 {
		if mt == "tv" {
			params.Set("first_air_date.lte", fmt.Sprintf("%04d-12-31", in.YearTo))
		} else {
			params.Set("primary_release_date.lte", fmt.Sprintf("%04d-12-31", in.YearTo))
		}
	} else if strings.TrimSpace(in.DateTo) != "" {
		if mt == "tv" {
			params.Set("first_air_date.lte", strings.TrimSpace(in.DateTo))
		} else {
			params.Set("primary_release_date.lte", strings.TrimSpace(in.DateTo))
		}
	}

	var raw tmdbRawPagedResp
	if err := p.doTMDBJSON(ctx, "/discover/"+mt, params, &raw); err != nil {
		return nil, err
	}
	totalPages := raw.TotalPages
	if totalPages > 500 {
		totalPages = 500
	}
	return &TMDBPagedResult{
		Page:         raw.Page,
		TotalPages:   totalPages,
		TotalResults: raw.TotalResults,
		Items:        convertTMDBRawItems(raw.Results, mt),
	}, nil
}

// Trending queries TMDB /trending/{all|movie|tv}/{day|week}.
func (p *TMDBProvider) Trending(ctx context.Context, mediaType, timeWindow string, page int, lang string) (*TMDBPagedResult, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "movie" && mt != "tv" {
		mt = "all"
	}
	tw := "week"
	if timeWindow == "day" {
		tw = "day"
	}
	params := url.Values{}
	params.Set("language", p.defaultLang(lang))
	params.Set("page", strconv.Itoa(clampTMDBPage(page)))

	var raw tmdbRawPagedResp
	if err := p.doTMDBJSON(ctx, fmt.Sprintf("/trending/%s/%s", mt, tw), params, &raw); err != nil {
		return nil, err
	}
	totalPages := raw.TotalPages
	if totalPages > 500 {
		totalPages = 500
	}
	defMT := mt
	if defMT == "all" {
		defMT = ""
	}
	return &TMDBPagedResult{
		Page:         raw.Page,
		TotalPages:   totalPages,
		TotalResults: raw.TotalResults,
		Items:        convertTMDBRawItems(raw.Results, defMT),
	}, nil
}

// Recommendations queries TMDB /{movie|tv}/{id}/recommendations.
func (p *TMDBProvider) Recommendations(ctx context.Context, mediaType, id string, page int, lang string) (*TMDBPagedResult, error) {
	mt := "movie"
	if mediaType == "tv" {
		mt = "tv"
	}
	params := url.Values{}
	params.Set("language", p.defaultLang(lang))
	params.Set("page", strconv.Itoa(clampTMDBPage(page)))

	var raw tmdbRawPagedResp
	if err := p.doTMDBJSON(ctx, fmt.Sprintf("/%s/%s/recommendations", mt, url.PathEscape(id)), params, &raw); err != nil {
		return nil, err
	}
	totalPages := raw.TotalPages
	if totalPages > 500 {
		totalPages = 500
	}
	return &TMDBPagedResult{
		Page:         raw.Page,
		TotalPages:   totalPages,
		TotalResults: raw.TotalResults,
		Items:        convertTMDBRawItems(raw.Results, mt),
	}, nil
}

// Similar queries TMDB /{movie|tv}/{id}/similar.
func (p *TMDBProvider) Similar(ctx context.Context, mediaType, id string, page int, lang string) (*TMDBPagedResult, error) {
	mt := "movie"
	if mediaType == "tv" {
		mt = "tv"
	}
	params := url.Values{}
	params.Set("language", p.defaultLang(lang))
	params.Set("page", strconv.Itoa(clampTMDBPage(page)))

	var raw tmdbRawPagedResp
	if err := p.doTMDBJSON(ctx, fmt.Sprintf("/%s/%s/similar", mt, url.PathEscape(id)), params, &raw); err != nil {
		return nil, err
	}
	totalPages := raw.TotalPages
	if totalPages > 500 {
		totalPages = 500
	}
	return &TMDBPagedResult{
		Page:         raw.Page,
		TotalPages:   totalPages,
		TotalResults: raw.TotalResults,
		Items:        convertTMDBRawItems(raw.Results, mt),
	}, nil
}

// SearchDiscover queries TMDB /search/multi (for all/anime) or /search/{movie|tv}.
func (p *TMDBProvider) SearchDiscover(ctx context.Context, query, mediaType string, year, page int, lang string) (*TMDBPagedResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return &TMDBPagedResult{Page: 1, Items: []TMDBMediaItem{}}, nil
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	endpoint := "/search/multi"
	defMT := ""
	switch mt {
	case "movie":
		endpoint = "/search/movie"
		defMT = "movie"
	case "tv":
		endpoint = "/search/tv"
		defMT = "tv"
	}

	params := url.Values{}
	params.Set("language", p.defaultLang(lang))
	params.Set("query", q)
	params.Set("include_adult", "false")
	params.Set("page", strconv.Itoa(clampTMDBPage(page)))
	if year > 0 {
		if mt == "movie" {
			params.Set("year", strconv.Itoa(year))
		} else if mt == "tv" {
			params.Set("first_air_date_year", strconv.Itoa(year))
		}
	}

	var raw tmdbRawPagedResp
	if err := p.doTMDBJSON(ctx, endpoint, params, &raw); err != nil {
		return nil, err
	}
	totalPages := raw.TotalPages
	if totalPages > 500 {
		totalPages = 500
	}
	return &TMDBPagedResult{
		Page:         raw.Page,
		TotalPages:   totalPages,
		TotalResults: raw.TotalResults,
		Items:        convertTMDBRawItems(raw.Results, defMT),
	}, nil
}

// FetchRichDetail fetches full Discover detail in a single TMDB request via append_to_response.
func (p *TMDBProvider) FetchRichDetail(ctx context.Context, mediaType, id, lang string) (*TMDBRichDetail, error) {
	mt := "movie"
	appendParts := "credits,external_ids,recommendations,release_dates"
	if mediaType == "tv" {
		mt = "tv"
		appendParts = "credits,external_ids,recommendations,content_ratings"
	}
	params := url.Values{}
	params.Set("language", p.defaultLang(lang))
	params.Set("append_to_response", appendParts)

	var raw struct {
		ID               int         `json:"id"`
		Title            string      `json:"title"`
		Name             string      `json:"name"`
		OriginalTitle    string      `json:"original_title"`
		OriginalName     string      `json:"original_name"`
		Overview         string      `json:"overview"`
		ReleaseDate      string      `json:"release_date"`
		FirstAirDate     string      `json:"first_air_date"`
		Runtime          int         `json:"runtime"`
		EpisodeRunTime   []int       `json:"episode_run_time"`
		NumberOfSeasons  int         `json:"number_of_seasons"`
		NumberOfEpisodes int         `json:"number_of_episodes"`
		VoteAverage      float64     `json:"vote_average"`
		VoteCount        int         `json:"vote_count"`
		OriginalLanguage string      `json:"original_language"`
		PosterPath       string      `json:"poster_path"`
		BackdropPath     string      `json:"backdrop_path"`
		Genres           []TMDBGenre `json:"genres"`
		ExternalIDs      struct {
			IMDBID string `json:"imdb_id"`
		} `json:"external_ids"`
		IMDBID  string `json:"imdb_id"`
		Credits struct {
			Cast []struct {
				ID          int    `json:"id"`
				Name        string `json:"name"`
				Character   string `json:"character"`
				ProfilePath string `json:"profile_path"`
				Order       int    `json:"order"`
			} `json:"cast"`
			Crew []struct {
				ID          int    `json:"id"`
				Name        string `json:"name"`
				Job         string `json:"job"`
				ProfilePath string `json:"profile_path"`
			} `json:"crew"`
		} `json:"credits"`
		CreatedBy []struct {
			ID          int    `json:"id"`
			Name        string `json:"name"`
			ProfilePath string `json:"profile_path"`
		} `json:"created_by"`
		Recommendations struct {
			Results []tmdbRawListItem `json:"results"`
		} `json:"recommendations"`
		ReleaseDates struct {
			Results []struct {
				ISO31661     string `json:"iso_3166_1"`
				ReleaseDates []struct {
					Certification string `json:"certification"`
				} `json:"release_dates"`
			} `json:"results"`
		} `json:"release_dates"`
		ContentRatings struct {
			Results []struct {
				ISO31661 string `json:"iso_3166_1"`
				Rating   string `json:"rating"`
			} `json:"results"`
		} `json:"content_ratings"`
	}

	if err := p.doTMDBJSON(ctx, fmt.Sprintf("/%s/%s", mt, url.PathEscape(id)), params, &raw); err != nil {
		return nil, err
	}

	title := strings.TrimSpace(raw.Title)
	if title == "" {
		title = strings.TrimSpace(raw.Name)
	}
	orig := strings.TrimSpace(raw.OriginalTitle)
	if orig == "" {
		orig = strings.TrimSpace(raw.OriginalName)
	}
	dateStr := strings.TrimSpace(raw.ReleaseDate)
	if dateStr == "" {
		dateStr = strings.TrimSpace(raw.FirstAirDate)
	}
	yr := 0
	if len(dateStr) >= 4 {
		yr, _ = strconv.Atoi(dateStr[:4])
	}
	runtimeMin := raw.Runtime
	if runtimeMin == 0 && len(raw.EpisodeRunTime) > 0 {
		runtimeMin = raw.EpisodeRunTime[0]
	}
	imdbID := strings.TrimSpace(raw.ExternalIDs.IMDBID)
	if imdbID == "" {
		imdbID = strings.TrimSpace(raw.IMDBID)
	}

	officialRating := ""
	if mt == "movie" {
		for _, wantRegion := range []string{"US", "HK", "TW", "CN"} {
			for _, entry := range raw.ReleaseDates.Results {
				if strings.EqualFold(entry.ISO31661, wantRegion) {
					for _, rd := range entry.ReleaseDates {
						if c := strings.TrimSpace(rd.Certification); c != "" {
							officialRating = c
							break
						}
					}
				}
				if officialRating != "" {
					break
				}
			}
			if officialRating != "" {
				break
			}
		}
	} else {
		for _, wantRegion := range []string{"US", "JP", "CN", "KR"} {
			for _, entry := range raw.ContentRatings.Results {
				if strings.EqualFold(entry.ISO31661, wantRegion) && strings.TrimSpace(entry.Rating) != "" {
					officialRating = strings.TrimSpace(entry.Rating)
					break
				}
			}
			if officialRating != "" {
				break
			}
		}
	}

	seenDir := make(map[string]bool)
	directors := make([]TMDBPerson, 0, 4)
	for _, cr := range raw.Credits.Crew {
		if strings.EqualFold(cr.Job, "Director") && strings.TrimSpace(cr.Name) != "" {
			name := strings.TrimSpace(cr.Name)
			if !seenDir[name] {
				seenDir[name] = true
				directors = append(directors, TMDBPerson{
					ID:          cr.ID,
					Name:        name,
					Job:         "导演",
					ProfilePath: strings.TrimSpace(cr.ProfilePath),
				})
			}
			if len(directors) >= 6 {
				break
			}
		}
	}
	if len(directors) == 0 && mt == "tv" {
		for _, cb := range raw.CreatedBy {
			name := strings.TrimSpace(cb.Name)
			if name != "" && !seenDir[name] {
				seenDir[name] = true
				directors = append(directors, TMDBPerson{
					ID:          cb.ID,
					Name:        name,
					Job:         "主创",
					ProfilePath: strings.TrimSpace(cb.ProfilePath),
				})
			}
			if len(directors) >= 6 {
				break
			}
		}
	}

	cast := make([]TMDBPerson, 0, 12)
	for i, c := range raw.Credits.Cast {
		if i >= 12 {
			break
		}
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		cast = append(cast, TMDBPerson{
			ID:          c.ID,
			Name:        strings.TrimSpace(c.Name),
			Character:   strings.TrimSpace(c.Character),
			ProfilePath: strings.TrimSpace(c.ProfilePath),
			Order:       c.Order,
		})
	}

	similar := convertTMDBRawItems(raw.Recommendations.Results, mt)
	if len(similar) > 12 {
		similar = similar[:12]
	}

	return &TMDBRichDetail{
		ID:               raw.ID,
		MediaType:        mt,
		IMDBID:           imdbID,
		Title:            title,
		OriginalTitle:    orig,
		Overview:         strings.TrimSpace(raw.Overview),
		ReleaseDate:      dateStr,
		Year:             yr,
		RuntimeMinutes:   runtimeMin,
		SeasonsCount:     raw.NumberOfSeasons,
		EpisodesCount:    raw.NumberOfEpisodes,
		OfficialRating:   officialRating,
		VoteAverage:      normalizeRating(raw.VoteAverage),
		VoteCount:        raw.VoteCount,
		OriginalLanguage: strings.ToLower(strings.TrimSpace(raw.OriginalLanguage)),
		PosterPath:       strings.TrimSpace(raw.PosterPath),
		BackdropPath:     strings.TrimSpace(raw.BackdropPath),
		Genres:           raw.Genres,
		Directors:        directors,
		Cast:             cast,
		Similar:          similar,
	}, nil
}
