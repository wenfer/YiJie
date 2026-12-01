package scraper

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
)

var (
	ErrRateLimited    = errors.New("metadata provider rate limited (429)")
	ErrInvalidAPIKey  = errors.New("metadata provider API key invalid (401)")
	ErrNoSearchResult = errors.New("no matching metadata found")
)

type SearchCandidate struct {
	ExternalID    string  `json:"external_id"`
	Provider      string  `json:"provider"`
	MediaType     string  `json:"media_type"` // movie, tv
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title,omitempty"`
	Overview      string  `json:"overview,omitempty"`
	Year          int     `json:"year,omitempty"`
	PosterURL     string  `json:"poster_url,omitempty"`
	Rating        float64 `json:"rating,omitempty"`
}

type MetadataDetail struct {
	ExternalID    string   `json:"external_id"`
	IMDBID        string   `json:"imdb_id,omitempty"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Year          int      `json:"year,omitempty"`
	PremiereDate  string   `json:"premiere_date,omitempty"`
	Rating        float64  `json:"rating,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Studios       []string `json:"studios,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	BackdropURL   string   `json:"backdrop_url,omitempty"`
	StillURL      string   `json:"still_url,omitempty"`
	Actors        []Actor  `json:"actors,omitempty"`
}

type Actor struct {
	Name      string `json:"name"`
	Character string `json:"character,omitempty"`
	Order     int    `json:"order,omitempty"`
}

// Provider abstracts TMDB or test-fixture metadata sources (D06).
type Provider interface {
	Name() string
	Search(ctx context.Context, query string, year int, mediaType, lang string) ([]SearchCandidate, error)
	FetchDetail(ctx context.Context, externalID, mediaType string, season, episode int, lang string) (*MetadataDetail, error)
	DownloadImage(ctx context.Context, imageURL string) ([]byte, error)
}

type EditableMetadata struct {
	Title         *string  `json:"title,omitempty"`
	OriginalTitle *string  `json:"original_title,omitempty"`
	Overview      *string  `json:"overview,omitempty"`
	Year          *int     `json:"year,omitempty"`
	SeasonNumber  *int     `json:"season_number,omitempty"`
	EpisodeNumber *int     `json:"episode_number,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	LockEdited    bool     `json:"lock_edited"`
}

// Service handles NFO-first automatic scraping, retry/backoff, manual rematch, direct editing, and NFO/image disk writes (D06).
type Service struct {
	db       *sql.DB
	cfg      *config.Manager
	events   *telemetry.EventStore
	provider Provider
	sleepFn  func(context.Context, time.Duration) error
	autoStop bool
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore, provider Provider) *Service {
	if provider == nil {
		provider = NewTMDBProvider(cfg, nil)
	}
	return &Service{
		db:       db,
		cfg:      cfg,
		events:   events,
		provider: provider,
		sleepFn: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
	}
}

func (s *Service) WithSleep(fn func(context.Context, time.Duration) error) { s.sleepFn = fn }
func (s *Service) IsAutoScrapeStopped() bool                              { return s.autoStop }
func (s *Service) ResumeAutoScrape()                                      { s.autoStop = false }

func (s *Service) Search(ctx context.Context, query string, year int, mediaType string) ([]SearchCandidate, error) {
	langs := s.cfg.Get().MetadataLanguages
	lang := "zh-CN"
	if len(langs) > 0 {
		lang = langs[0]
	}
	return s.provider.Search(ctx, query, year, mediaType, lang)
}

// ScrapeItem scrapes an item (respecting NFO priority unless forceRemote=true) with exponential backoff (FR-10/11/12).
func (s *Service) ScrapeItem(ctx context.Context, itemID, externalID string, forceRemote, overwriteLocked bool) error {
	start := time.Now()
	var (
		typ, title, lockedJSON, nfoPath, curTMDB, seriesID string
		year, sea, ep                                      sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT type, title, COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0), locked_fields_json, COALESCE(nfo_path,''), COALESCE(tmdb_id,''), COALESCE(series_id,'')
		FROM media_items WHERE id = ?
	`, itemID).Scan(&typ, &title, &year, &sea, &ep, &lockedJSON, &nfoPath, &curTMDB, &seriesID)
	if err != nil {
		return err
	}

	// FR-10: NFO priority when not forced remote.
	if !forceRemote && externalID == "" && nfoPath != "" {
		if nfo, nErr := mediautil.ReadNFO(nfoPath); nErr == nil && nfo.Title != "" {
			_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = 'completed', scrape_error = '', updated_at = ? WHERE id = ?`,
				time.Now().UTC().Format(time.RFC3339Nano), itemID)
			return nil
		}
	}

	mediaType := "movie"
	if typ == "Series" || typ == "Season" || typ == "Episode" {
		mediaType = "tv"
	}
	langs := s.cfg.Get().MetadataLanguages
	if len(langs) == 0 {
		langs = []string{"zh-CN", "en-US"}
	}

	if externalID == "" {
		externalID = curTMDB
	}

	// Episodes/Seasons belong to a parent Series: resolve/scrape parent Series first so we match TMDB by series title + TV ID instead of "第 N 集".
	if (typ == "Episode" || typ == "Season") && seriesID != "" && externalID == "" {
		var parentTMDB string
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(tmdb_id,'') FROM media_items WHERE id = ?`, seriesID).Scan(&parentTMDB)
		if parentTMDB == "" {
			if pErr := s.ScrapeItem(ctx, seriesID, "", forceRemote, overwriteLocked); pErr != nil {
				if errors.Is(pErr, ErrInvalidAPIKey) {
					return pErr
				}
			}
			_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(tmdb_id,'') FROM media_items WHERE id = ?`, seriesID).Scan(&parentTMDB)
		}
		externalID = parentTMDB
	}

	var detail *MetadataDetail
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<(attempt-1)) * 500 * time.Millisecond
			if err := s.sleepFn(ctx, backoff); err != nil {
				return err
			}
		}

		extID := externalID
		if extID == "" {
			searchTitle := title
			searchYear := int(year.Int64)
			if (typ == "Episode" || typ == "Season") && seriesID != "" {
				var st string
				var sy int
				if _ = s.db.QueryRowContext(ctx, `SELECT title, COALESCE(year,0) FROM media_items WHERE id = ?`, seriesID).Scan(&st, &sy); st != "" {
					searchTitle = st
					if sy > 0 {
						searchYear = sy
					}
				}
			}
			var cands []SearchCandidate
			var sErr error
			for _, lang := range langs {
				cands, sErr = s.provider.Search(ctx, searchTitle, searchYear, mediaType, lang)
				if sErr != nil || len(cands) > 0 {
					break
				}
			}
			if sErr != nil {
				lastErr = sErr
				if errors.Is(sErr, ErrInvalidAPIKey) {
					s.handleInvalidKey(ctx, itemID, sErr)
					return sErr
				}
				if isRetryable(sErr) && attempt < 3 {
					continue
				}
				break
			}
			if len(cands) == 0 {
				lastErr = ErrNoSearchResult
				break
			}
			extID = cands[0].ExternalID
		}

		detail, lastErr = s.provider.FetchDetail(ctx, extID, mediaType, int(sea.Int64), int(ep.Int64), langs[0])
		if lastErr == nil && detail != nil && strings.TrimSpace(detail.Overview) == "" && len(langs) > 1 {
			if fb, fbErr := s.provider.FetchDetail(ctx, extID, mediaType, int(sea.Int64), int(ep.Int64), langs[1]); fbErr == nil && fb != nil {
				if detail.Title == "" {
					detail.Title = fb.Title
				}
				if detail.Overview == "" {
					detail.Overview = fb.Overview
				}
				if detail.PosterURL == "" {
					detail.PosterURL = fb.PosterURL
				}
				if detail.BackdropURL == "" {
					detail.BackdropURL = fb.BackdropURL
				}
				if detail.StillURL == "" {
					detail.StillURL = fb.StillURL
				}
			}
		}
		if lastErr == nil {
			break
		}
		if errors.Is(lastErr, ErrInvalidAPIKey) {
			s.handleInvalidKey(ctx, itemID, lastErr)
			return lastErr
		}
		if !isRetryable(lastErr) || attempt == 3 {
			break
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if lastErr != nil || detail == nil {
		msg := "刮削失败"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = 'failed', scrape_error = ?, updated_at = ? WHERE id = ?`, msg, now, itemID)
		s.recordScrape(ctx, itemID, detail, "failed", msg, time.Since(start))
		return lastErr
	}

	var locked []string
	_ = json.Unmarshal([]byte(lockedJSON), &locked)
	isLocked := func(field string) bool {
		if overwriteLocked {
			return false
		}
		for _, f := range locked {
			if f == field {
				return true
			}
		}
		return false
	}

	// Update DB respecting locked fields (FR-11).
	genresJSON, _ := json.Marshal(detail.Genres)
	studiosJSON, _ := json.Marshal(detail.Studios)
	if !isLocked("title") && detail.Title != "" {
		title = detail.Title
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE media_items
		SET title = ?,
		    original_title = CASE WHEN ? THEN original_title ELSE ? END,
		    overview = CASE WHEN ? THEN overview ELSE ? END,
		    year = CASE WHEN ? THEN year ELSE COALESCE(NULLIF(?,0), year) END,
		    premiere_date = CASE WHEN ? THEN premiere_date ELSE ? END,
		    tmdb_id = ?, imdb_id = ?, genres_json = ?, studios_json = ?, community_rating = ?, updated_at = ?
		WHERE id = ?
	`, title,
		isLocked("original_title"), detail.OriginalTitle,
		isLocked("overview"), detail.Overview,
		isLocked("year"), detail.Year,
		isLocked("premiere_date"), detail.PremiereDate,
		detail.ExternalID, detail.IMDBID, string(genresJSON), string(studiosJSON), detail.Rating, now, itemID)
	if err != nil {
		return err
	}

	s.syncActors(ctx, itemID, detail.Actors)

	// Persist NFO + images alongside media source (FR-12). Disk write failure marks partial_failed without breaking playback!
	diskErr := s.persistToDisk(ctx, itemID, typ, detail)
	status := "completed"
	errMsg := ""
	if diskErr != nil {
		status = "partial_failed"
		errMsg = "数据库已更新，但落盘失败: " + diskErr.Error()
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = ?, scrape_error = ?, updated_at = ? WHERE id = ?`, status, errMsg, now, itemID)
	s.recordScrape(ctx, itemID, detail, status, errMsg, time.Since(start))
	return nil
}

// EditMetadata updates user-edited metadata directly with validation and optional field locking (FR-11).
func (s *Service) EditMetadata(ctx context.Context, itemID string, edit EditableMetadata) error {
	if edit.Year != nil && (*edit.Year < 1880 || *edit.Year > 2100) {
		return errors.New("无效年份：必须在 1880-2100 之间")
	}
	if edit.SeasonNumber != nil && *edit.SeasonNumber < 0 {
		return errors.New("无效季号：不能小于 0")
	}
	if edit.EpisodeNumber != nil && *edit.EpisodeNumber < 0 {
		return errors.New("无效集号：不能小于 0")
	}

	var lockedRaw string
	if err := s.db.QueryRowContext(ctx, `SELECT locked_fields_json FROM media_items WHERE id = ?`, itemID).Scan(&lockedRaw); err != nil {
		return err
	}
	var locked []string
	_ = json.Unmarshal([]byte(lockedRaw), &locked)
	lockSet := make(map[string]bool)
	for _, f := range locked {
		lockSet[f] = true
	}

	sets := []string{}
	args := []any{}
	if edit.Title != nil {
		t := strings.TrimSpace(*edit.Title)
		if t == "" {
			return errors.New("标题不能为空")
		}
		sets = append(sets, "title = ?", "sort_title = ?")
		args = append(args, t, t)
		if edit.LockEdited {
			lockSet["title"] = true
		}
	}
	if edit.OriginalTitle != nil {
		sets = append(sets, "original_title = ?")
		args = append(args, strings.TrimSpace(*edit.OriginalTitle))
		if edit.LockEdited {
			lockSet["original_title"] = true
		}
	}
	if edit.Overview != nil {
		sets = append(sets, "overview = ?")
		args = append(args, strings.TrimSpace(*edit.Overview))
		if edit.LockEdited {
			lockSet["overview"] = true
		}
	}
	if edit.Year != nil {
		sets = append(sets, "year = ?")
		args = append(args, *edit.Year)
		if edit.LockEdited {
			lockSet["year"] = true
		}
	}
	if edit.SeasonNumber != nil {
		sets = append(sets, "season_number = ?")
		args = append(args, *edit.SeasonNumber)
	}
	if edit.EpisodeNumber != nil {
		sets = append(sets, "episode_number = ?")
		args = append(args, *edit.EpisodeNumber)
	}
	if edit.Genres != nil {
		gJSON, _ := json.Marshal(edit.Genres)
		sets = append(sets, "genres_json = ?")
		args = append(args, string(gJSON))
	}

	newLocked := make([]string, 0, len(lockSet))
	for k := range lockSet {
		newLocked = append(newLocked, k)
	}
	lJSON, _ := json.Marshal(newLocked)
	sets = append(sets, "locked_fields_json = ?", "updated_at = ?")
	args = append(args, string(lJSON), time.Now().UTC().Format(time.RFC3339Nano), itemID)

	q := "UPDATE media_items SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

func (s *Service) handleInvalidKey(ctx context.Context, itemID string, err error) {
	s.autoStop = true
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = 'failed', scrape_error = ?, updated_at = ? WHERE id = ?`, err.Error(), now, itemID)
	if s.events != nil {
		s.events.RecordAlert(ctx, "error", "scraper", "INVALID_METADATA_KEY", "元数据源 API Key 无效，已暂停自动刮削，请在系统设置中更新 Key")
	}
}

func (s *Service) syncActors(ctx context.Context, itemID string, actors []Actor) {
	if len(actors) == 0 {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM item_persons WHERE item_id = ?`, itemID)
	for _, a := range actors {
		if strings.TrimSpace(a.Name) == "" {
			continue
		}
		pid := crypto.StableGUID("person", a.Name+":Actor")
		_, _ = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO persons(id, name, role_type) VALUES(?, ?, 'Actor')`, pid, a.Name)
		_, _ = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO item_persons(item_id, person_id, character_name, role, sort_order) VALUES(?, ?, ?, 'Actor', ?)`, pid, itemID, a.Character, a.Order)
	}
}

func (s *Service) persistToDisk(ctx context.Context, itemID, itemType string, d *MetadataDetail) error {
	var filePath, dir, stem string
	err := s.db.QueryRowContext(ctx, `SELECT file_path FROM media_sources WHERE item_id = ? AND missing = 0 LIMIT 1`, itemID).Scan(&filePath)
	if err != nil {
		if itemType == "Series" {
			var epFile string
			if eErr := s.db.QueryRowContext(ctx, `
				SELECT ms.file_path FROM media_sources ms
				JOIN media_items mi ON ms.item_id = mi.id
				WHERE mi.series_id = ? AND ms.missing = 0 LIMIT 1
			`, itemID).Scan(&epFile); eErr == nil && epFile != "" {
				epDir := filepath.Dir(epFile)
				baseLower := strings.ToLower(filepath.Base(epDir))
				if strings.HasPrefix(baseLower, "season") || (strings.HasPrefix(baseLower, "s") && len(baseLower) <= 4) {
					dir = filepath.Dir(epDir)
				} else {
					dir = epDir
				}
			}
		}
		if dir == "" {
			return nil
		}
	} else {
		dir = filepath.Dir(filePath)
		stem = strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	}

	nfoTarget := filepath.Join(dir, stem+".nfo")
	rootElem := "movie"
	if itemType == "Series" {
		nfoTarget = filepath.Join(dir, "tvshow.nfo")
		rootElem = "tvshow"
	} else if itemType == "Episode" {
		rootElem = "episodedetails"
	}

	nfoActors := make([]mediautil.NFOActor, 0, len(d.Actors))
	for _, a := range d.Actors {
		nfoActors = append(nfoActors, mediautil.NFOActor{Name: a.Name, Role: a.Character, Order: a.Order})
	}
	if err := mediautil.WriteNFO(nfoTarget, rootElem, mediautil.NFOData{
		Title:         d.Title,
		OriginalTitle: d.OriginalTitle,
		Plot:          d.Overview,
		Year:          d.Year,
		Premiered:     d.PremiereDate,
		Rating:        d.Rating,
		TMDBID:        d.ExternalID,
		IMDBID:        d.IMDBID,
		Genres:        d.Genres,
		Studios:       d.Studios,
		Actors:        nfoActors,
	}); err != nil {
		return err
	}

	var posterPath, backdropPath, thumbPath string
	if d.PosterURL != "" {
		if b, err := s.provider.DownloadImage(ctx, d.PosterURL); err == nil && len(b) > 0 {
			p := filepath.Join(dir, stem+"-poster.jpg")
			if itemType == "Series" {
				p = filepath.Join(dir, "poster.jpg")
			}
			if wErr := os.WriteFile(p, b, 0o644); wErr != nil {
				return wErr
			}
			posterPath = p
		}
	}
	if d.BackdropURL != "" {
		if b, err := s.provider.DownloadImage(ctx, d.BackdropURL); err == nil && len(b) > 0 {
			p := filepath.Join(dir, stem+"-fanart.jpg")
			if itemType == "Series" {
				p = filepath.Join(dir, "fanart.jpg")
			}
			if wErr := os.WriteFile(p, b, 0o644); wErr != nil {
				return wErr
			}
			backdropPath = p
		}
	}
	if d.StillURL != "" {
		if b, err := s.provider.DownloadImage(ctx, d.StillURL); err == nil && len(b) > 0 {
			p := filepath.Join(dir, stem+"-thumb.jpg")
			if wErr := os.WriteFile(p, b, 0o644); wErr != nil {
				return wErr
			}
			thumbPath = p
		}
	}

	_, _ = s.db.ExecContext(ctx, `
		UPDATE media_items
		SET nfo_path = ?,
		    poster_path = COALESCE(NULLIF(?,''), poster_path),
		    backdrop_path = COALESCE(NULLIF(?,''), backdrop_path),
		    thumb_path = COALESCE(NULLIF(?,''), thumb_path)
		WHERE id = ?
	`, nfoTarget, posterPath, backdropPath, thumbPath, itemID)
	return nil
}

func (s *Service) recordScrape(ctx context.Context, itemID string, d *MetadataDetail, status, errMsg string, dur time.Duration) {
	extID := ""
	if d != nil {
		extID = d.ExternalID
	}
	_, _ = s.db.ExecContext(ctx, `INSERT INTO scrape_records(id, item_id, provider, external_id, status, error_message, duration_ms, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		crypto.RandomGUID(), itemID, s.provider.Name(), extID, status, errMsg, dur.Milliseconds(), time.Now().UTC().Format(time.RFC3339Nano))
	if s.events != nil {
		s.events.RecordEvent(ctx, "scrape_finished", map[string]any{
			"item_id":     itemID,
			"result":      status,
			"duration_ms": dur.Milliseconds(),
			"provider":    s.provider.Name(),
		})
	}
}

func isRetryable(err error) bool {
	return errors.Is(err, ErrRateLimited) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout")
}

// TMDBProvider implements Provider against TMDB v3 HTTP API.
type TMDBProvider struct {
	cfg     *config.Manager
	client  *http.Client
	baseURL string
	imgBase string
}

func NewTMDBProvider(cfg *config.Manager, client *http.Client) *TMDBProvider {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &TMDBProvider{
		cfg:     cfg,
		client:  client,
		baseURL: "https://api.themoviedb.org/3",
		imgBase: "https://image.tmdb.org/t/p/w500",
	}
}

func (p *TMDBProvider) Name() string { return "tmdb" }

func (p *TMDBProvider) apiKey() string {
	return strings.TrimSpace(p.cfg.Get().TMDBAPIKey)
}

func (p *TMDBProvider) Search(ctx context.Context, query string, year int, mediaType, lang string) ([]SearchCandidate, error) {
	key := p.apiKey()
	if key == "" {
		return nil, ErrInvalidAPIKey
	}
	if mediaType != "tv" {
		mediaType = "movie"
	}
	params := url.Values{}
	params.Set("api_key", key)
	params.Set("query", query)
	params.Set("language", lang)
	if year > 0 {
		if mediaType == "tv" {
			params.Set("first_air_date_year", strconv.Itoa(year))
		} else {
			params.Set("year", strconv.Itoa(year))
		}
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/search/%s?%s", p.baseURL, mediaType, params.Encode()), nil)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, sanitizeTMDBError(err, key)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrInvalidAPIKey
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("tmdb search status %d", resp.StatusCode)
	}

	var parsed struct {
		Results []struct {
			ID            int     `json:"id"`
			Title         string  `json:"title"`
			Name          string  `json:"name"`
			OriginalTitle string  `json:"original_title"`
			OriginalName  string  `json:"original_name"`
			Overview      string  `json:"overview"`
			ReleaseDate   string  `json:"release_date"`
			FirstAirDate  string  `json:"first_air_date"`
			PosterPath    string  `json:"poster_path"`
			VoteAverage   float64 `json:"vote_average"`
			Popularity    float64 `json:"popularity"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}

	// Prefer exact year + exact title + higher popularity so undated low-popularity items don't outrank exact matches.
	qLower := strings.ToLower(strings.TrimSpace(query))
	scoreResult := func(title, origTitle, dateStr string, pop float64) float64 {
		sc := math.Log1p(pop) * 10
		if yr := 0; len(dateStr) >= 4 {
			if y, err := strconv.Atoi(dateStr[:4]); err == nil {
				yr = y
			}
			if year > 0 && yr == year {
				sc += 100
			} else if year > 0 && yr > 0 && yr != year {
				sc -= 50
			}
		}
		if strings.ToLower(strings.TrimSpace(title)) == qLower || strings.ToLower(strings.TrimSpace(origTitle)) == qLower {
			sc += 80
		}
		return sc
	}
	sort.SliceStable(parsed.Results, func(i, j int) bool {
		ri, rj := parsed.Results[i], parsed.Results[j]
		ti, tj := ri.Title, rj.Title
		if ti == "" {
			ti = ri.Name
		}
		if tj == "" {
			tj = rj.Name
		}
		oti, otj := ri.OriginalTitle, rj.OriginalTitle
		if oti == "" {
			oti = ri.OriginalName
		}
		if otj == "" {
			otj = rj.OriginalName
		}
		di, dj := ri.ReleaseDate, rj.ReleaseDate
		if di == "" {
			di = ri.FirstAirDate
		}
		if dj == "" {
			dj = rj.FirstAirDate
		}
		return scoreResult(ti, oti, di, ri.Popularity) > scoreResult(tj, otj, dj, rj.Popularity)
	})
	out := make([]SearchCandidate, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		t := r.Title
		if t == "" {
			t = r.Name
		}
		ot := r.OriginalTitle
		if ot == "" {
			ot = r.OriginalName
		}
		dateStr := r.ReleaseDate
		if dateStr == "" {
			dateStr = r.FirstAirDate
		}
		yr := 0
		if len(dateStr) >= 4 {
			yr, _ = strconv.Atoi(dateStr[:4])
		}
		poster := ""
		if r.PosterPath != "" {
			poster = p.imgBase + r.PosterPath
		}
		out = append(out, SearchCandidate{
			ExternalID:    strconv.Itoa(r.ID),
			Provider:      "tmdb",
			MediaType:     mediaType,
			Title:         t,
			OriginalTitle: ot,
			Overview:      r.Overview,
			Year:          yr,
			PosterURL:     poster,
			Rating:        r.VoteAverage,
		})
	}
	return out, nil
}

func (p *TMDBProvider) FetchDetail(ctx context.Context, externalID, mediaType string, season, episode int, lang string) (*MetadataDetail, error) {
	key := p.apiKey()
	if key == "" {
		return nil, ErrInvalidAPIKey
	}
	if mediaType != "tv" {
		mediaType = "movie"
	}
	params := url.Values{}
	params.Set("api_key", key)
	params.Set("language", lang)
	params.Set("append_to_response", "credits,external_ids")

	endpoint := fmt.Sprintf("%s/%s/%s?%s", p.baseURL, mediaType, url.PathEscape(externalID), params.Encode())
	if mediaType == "tv" && season > 0 && episode > 0 {
		endpoint = fmt.Sprintf("%s/tv/%s/season/%d/episode/%d?%s", p.baseURL, url.PathEscape(externalID), season, episode, params.Encode())
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, sanitizeTMDBError(err, key)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrInvalidAPIKey
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("tmdb detail status %d", resp.StatusCode)
	}

	var raw struct {
		ID            int     `json:"id"`
		Title         string  `json:"title"`
		Name          string  `json:"name"`
		OriginalTitle string  `json:"original_title"`
		OriginalName  string  `json:"original_name"`
		Overview      string  `json:"overview"`
		ReleaseDate   string  `json:"release_date"`
		FirstAirDate  string  `json:"first_air_date"`
		AirDate       string  `json:"air_date"`
		VoteAverage   float64 `json:"vote_average"`
		PosterPath    string  `json:"poster_path"`
		BackdropPath  string  `json:"backdrop_path"`
		StillPath     string  `json:"still_path"`
		Genres        []struct {
			Name string `json:"name"`
		} `json:"genres"`
		ProductionCompanies []struct {
			Name string `json:"name"`
		} `json:"production_companies"`
		ExternalIDs struct {
			IMDBID string `json:"imdb_id"`
		} `json:"external_ids"`
		Credits struct {
			Cast []struct {
				Name      string `json:"name"`
				Character string `json:"character"`
				Order     int    `json:"order"`
			} `json:"cast"`
		} `json:"credits"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}

	t := raw.Title
	if t == "" {
		t = raw.Name
	}
	ot := raw.OriginalTitle
	if ot == "" {
		ot = raw.OriginalName
	}
	date := raw.ReleaseDate
	if date == "" {
		date = raw.FirstAirDate
	}
	if date == "" {
		date = raw.AirDate
	}
	yr := 0
	if len(date) >= 4 {
		yr, _ = strconv.Atoi(date[:4])
	}
	d := &MetadataDetail{
		ExternalID:    externalID,
		IMDBID:        raw.ExternalIDs.IMDBID,
		Title:         t,
		OriginalTitle: ot,
		Overview:      raw.Overview,
		Year:          yr,
		PremiereDate:  date,
		Rating:        raw.VoteAverage,
	}
	for _, g := range raw.Genres {
		d.Genres = append(d.Genres, g.Name)
	}
	for _, c := range raw.ProductionCompanies {
		d.Studios = append(d.Studios, c.Name)
	}
	if raw.PosterPath != "" {
		d.PosterURL = p.imgBase + raw.PosterPath
	}
	if raw.BackdropPath != "" {
		d.BackdropURL = p.imgBase + raw.BackdropPath
	}
	if raw.StillPath != "" {
		d.StillURL = p.imgBase + raw.StillPath
	}
	for i, c := range raw.Credits.Cast {
		if i >= 12 {
			break
		}
		d.Actors = append(d.Actors, Actor{Name: c.Name, Character: c.Character, Order: c.Order})
	}
	return d, nil
}

func (p *TMDBProvider) DownloadImage(ctx context.Context, imageURL string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("image status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
}

func sanitizeTMDBError(err error, key string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "[REDACTED]")
	}
	return errors.New(msg)
}
