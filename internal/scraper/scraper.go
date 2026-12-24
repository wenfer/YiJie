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
	"sync/atomic"
	"time"
	"unicode"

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
	Provider      string   `json:"provider,omitempty"`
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
	Thumb     string `json:"thumb,omitempty"`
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
	Title           *string   `json:"title,omitempty"`
	OriginalTitle   *string   `json:"original_title,omitempty"`
	SortTitle       *string   `json:"sort_title,omitempty"`
	Overview        *string   `json:"overview,omitempty"`
	Year            *int      `json:"year,omitempty"`
	PremiereDate    *string   `json:"premiere_date,omitempty"`
	RuntimeMinutes  *int      `json:"runtime_minutes,omitempty"`
	CommunityRating *float64  `json:"community_rating,omitempty"`
	OfficialRating  *string   `json:"official_rating,omitempty"`
	TMDBID          *string   `json:"tmdb_id,omitempty"`
	DoubanID        *string   `json:"douban_id,omitempty"`
	IMDBID          *string   `json:"imdb_id,omitempty"`
	SeasonNumber    *int      `json:"season_number,omitempty"`
	EpisodeNumber   *int      `json:"episode_number,omitempty"`
	Genres          *[]string `json:"genres,omitempty"`
	Studios         *[]string `json:"studios,omitempty"`
	Tags            *[]string `json:"tags,omitempty"`
	Actors          *[]Actor  `json:"actors,omitempty"`
	LockedFields    *[]string `json:"locked_fields,omitempty"`
	LockEdited      bool      `json:"lock_edited"`
	WriteNFO        *bool     `json:"write_nfo,omitempty"`
}

type ItemNFOSnapshot struct {
	RootElement  string            `json:"nfo_root"`
	TargetPath   string            `json:"nfo_target_path,omitempty"`
	ExistsOnDisk bool              `json:"nfo_exists"`
	PreviewXML   string            `json:"nfo_preview_xml"`
	DiskXML      string            `json:"nfo_disk_xml,omitempty"`
	Data         mediautil.NFOData `json:"nfo_data"`
}

// Service handles NFO-first automatic scraping, retry/backoff, manual rematch, direct editing, and NFO/image disk writes (D06).
type Service struct {
	db             *sql.DB
	cfg            *config.Manager
	events         *telemetry.EventStore
	provider       Provider
	providers      map[string]Provider
	customProvider bool
	sleepFn        func(context.Context, time.Duration) error
	autoStop       atomic.Bool
}

func NewService(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore, provider Provider) *Service {
	providers := make(map[string]Provider)
	custom := false
	if provider != nil {
		custom = true
		providers[provider.Name()] = provider
	} else {
		tmdb := NewTMDBProvider(cfg, nil)
		douban := NewDoubanProvider(cfg, nil)
		provider = tmdb
		providers["tmdb"] = tmdb
		providers["douban"] = douban
	}
	return &Service{
		db:             db,
		cfg:            cfg,
		events:         events,
		provider:       provider,
		providers:      providers,
		customProvider: custom,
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

// RegisterProvider registers or replaces a named metadata provider (e.g. for tests or custom backends).
func (s *Service) RegisterProvider(p Provider) {
	if p == nil {
		return
	}
	if s.providers == nil {
		s.providers = make(map[string]Provider)
	}
	s.providers[p.Name()] = p
	if s.customProvider {
		s.customProvider = false
	}
}

func (s *Service) WithSleep(fn func(context.Context, time.Duration) error) { s.sleepFn = fn }
func (s *Service) IsAutoScrapeStopped() bool                              { return s.autoStop.Load() }
func (s *Service) ResumeAutoScrape()                                      { s.autoStop.Store(false) }

// TMDBProvider returns the shared TMDBProvider instance managed by this scraper service (if registered).
func (s *Service) TMDBProvider() *TMDBProvider {
	if s == nil {
		return nil
	}
	if p, ok := s.providers["tmdb"].(*TMDBProvider); ok {
		return p
	}
	if p, ok := s.provider.(*TMDBProvider); ok {
		return p
	}
	return nil
}

// DoubanProvider returns the shared DoubanProvider instance managed by this scraper service (if registered).
func (s *Service) DoubanProvider() *DoubanProvider {
	if s == nil {
		return nil
	}
	if p, ok := s.providers["douban"].(*DoubanProvider); ok {
		return p
	}
	if p, ok := s.provider.(*DoubanProvider); ok {
		return p
	}
	return nil
}

func (s *Service) resolveProviders(requested string, manualAll bool) []Provider {
	if s.customProvider && s.provider != nil {
		return []Provider{s.provider}
	}
	req := strings.ToLower(strings.TrimSpace(requested))
	if req != "" && req != "auto" {
		if p, ok := s.providers[req]; ok && p != nil {
			return []Provider{p}
		}
		return nil
	}
	c := s.cfg.Get()
	primary := strings.ToLower(strings.TrimSpace(c.ScrapePrimaryProvider))
	if primary != "douban" {
		primary = "tmdb"
	}
	secondary := "douban"
	if primary == "douban" {
		secondary = "tmdb"
	}
	isEnabled := func(name string) bool {
		if name == "tmdb" {
			return c.EnableTMDB
		}
		if name == "douban" {
			return c.EnableDouban
		}
		return true
	}
	out := make([]Provider, 0, 2)
	if isEnabled(primary) {
		if p := s.providers[primary]; p != nil {
			out = append(out, p)
		}
	}
	if (manualAll || c.ScrapeFallbackEnabled) && isEnabled(secondary) {
		if p := s.providers[secondary]; p != nil {
			out = append(out, p)
		}
	}
	if len(out) == 0 && s.provider != nil {
		out = append(out, s.provider)
	}
	return out
}

func (s *Service) Search(ctx context.Context, query string, year int, mediaType string) ([]SearchCandidate, error) {
	return s.SearchWithProvider(ctx, query, year, mediaType, "auto")
}

func (s *Service) SearchWithProvider(ctx context.Context, query string, year int, mediaType, providerName string) ([]SearchCandidate, error) {
	langs := s.cfg.Get().MetadataLanguages
	lang := "zh-CN"
	if len(langs) > 0 {
		lang = langs[0]
	}
	req := strings.ToLower(strings.TrimSpace(providerName))
	searchOnce := func(prov Provider) ([]SearchCandidate, error) {
		cands, err := prov.Search(ctx, query, year, mediaType, lang)
		if err == nil && len(cands) == 0 {
			if cleaned := mediautil.CleanMediaTitle(query); cleaned != "" && !strings.EqualFold(cleaned, strings.TrimSpace(query)) {
				cands, err = prov.Search(ctx, cleaned, year, mediaType, lang)
			}
		}
		return cands, err
	}
	if req != "" && req != "auto" {
		providers := s.resolveProviders(req, false)
		if len(providers) == 0 {
			return nil, fmt.Errorf("未找到刮削源: %s", req)
		}
		return searchOnce(providers[0])
	}

	providers := s.resolveProviders("auto", true)
	var merged []SearchCandidate
	var firstErr error
	for _, prov := range providers {
		cands, err := searchOnce(prov)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		merged = append(merged, cands...)
	}
	if len(merged) > 0 {
		return merged, nil
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return []SearchCandidate{}, nil
}

// ScrapeItem scrapes an item (respecting NFO priority unless forceRemote=true) with exponential backoff (FR-10/11/12).
func (s *Service) ScrapeItem(ctx context.Context, itemID, externalID string, forceRemote, overwriteLocked bool) error {
	return s.ScrapeItemWithProvider(ctx, itemID, externalID, "", forceRemote, overwriteLocked)
}

// ScrapeItemWithProvider scrapes an item using a specific provider ("tmdb"/"douban") or configured auto priority.
func (s *Service) ScrapeItemWithProvider(ctx context.Context, itemID, externalID, providerName string, forceRemote, overwriteLocked bool) error {
	start := time.Now()
	var (
		typ, title, lockedJSON, nfoPath, curTMDB, curDouban, seriesID string
		year, sea, ep                                                 sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT type, title, COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0), locked_fields_json, COALESCE(nfo_path,''), COALESCE(tmdb_id,''), COALESCE(douban_id,''), COALESCE(series_id,'')
		FROM media_items WHERE id = ?
	`, itemID).Scan(&typ, &title, &year, &sea, &ep, &lockedJSON, &nfoPath, &curTMDB, &curDouban, &seriesID)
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

	reqProv := strings.ToLower(strings.TrimSpace(providerName))
	if strings.HasPrefix(externalID, "douban:") {
		reqProv = "douban"
		externalID = strings.TrimPrefix(externalID, "douban:")
	} else if strings.HasPrefix(externalID, "tmdb:") {
		reqProv = "tmdb"
		externalID = strings.TrimPrefix(externalID, "tmdb:")
	}

	if externalID == "" {
		if reqProv == "douban" {
			externalID = curDouban
		} else if reqProv == "tmdb" {
			externalID = curTMDB
		} else if curTMDB != "" {
			externalID = curTMDB
			if !s.customProvider {
				reqProv = "tmdb"
			}
		} else if curDouban != "" {
			externalID = curDouban
			if !s.customProvider {
				reqProv = "douban"
			}
		}
	}

	// Episodes/Seasons belong to a parent Series: resolve/scrape parent Series first so we match by series title + TV ID instead of "第 N 集".
	if (typ == "Episode" || typ == "Season") && seriesID != "" && externalID == "" {
		var parentTMDB, parentDouban string
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(tmdb_id,''), COALESCE(douban_id,'') FROM media_items WHERE id = ?`, seriesID).Scan(&parentTMDB, &parentDouban)
		if parentTMDB == "" && parentDouban == "" {
			if pErr := s.ScrapeItemWithProvider(ctx, seriesID, "", reqProv, forceRemote, overwriteLocked); pErr != nil {
				if errors.Is(pErr, ErrInvalidAPIKey) {
					return pErr
				}
			}
			_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(tmdb_id,''), COALESCE(douban_id,'') FROM media_items WHERE id = ?`, seriesID).Scan(&parentTMDB, &parentDouban)
		}
		if parentTMDB != "" {
			externalID = parentTMDB
			if reqProv == "" && !s.customProvider {
				reqProv = "tmdb"
			}
		} else if parentDouban != "" {
			externalID = parentDouban
			if reqProv == "" && !s.customProvider {
				reqProv = "douban"
			}
		}
	}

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

	sourcePath := s.sampleSourcePath(ctx, itemID, typ)
	queries, embTMDB, _ := mediautil.BuildSearchQueries(searchTitle, sourcePath)
	if externalID == "" && embTMDB != "" && (reqProv == "" || reqProv == "tmdb" || s.customProvider) {
		externalID = embTMDB
	}

	candidatesProviders := s.resolveProviders(reqProv, false)
	if len(candidatesProviders) == 0 {
		return fmt.Errorf("无可用刮削源")
	}

	var detail *MetadataDetail
	var usedProvider Provider
	var lastErr error
	for pIdx, prov := range candidatesProviders {
		hasNextProvider := pIdx < len(candidatesProviders)-1
		usedProvider = prov
		detail = nil
		lastErr = nil
		for attempt := 0; attempt < 4; attempt++ {
			if attempt > 0 {
				backoff := time.Duration(1<<(attempt-1)) * 500 * time.Millisecond
				if err := s.sleepFn(ctx, backoff); err != nil {
					return err
				}
			}

			extID := externalID
			if extID == "" {
				cands, sErr := searchWithFallbacks(ctx, prov, queries, searchYear, mediaType, langs)
				if sErr != nil {
					lastErr = sErr
					if errors.Is(sErr, ErrInvalidAPIKey) {
						if !hasNextProvider {
							s.handleInvalidKey(ctx, itemID, sErr)
							return sErr
						}
						break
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

			detail, lastErr = prov.FetchDetail(ctx, extID, mediaType, int(sea.Int64), int(ep.Int64), langs[0])
			if lastErr == nil && detail != nil && strings.TrimSpace(detail.Overview) == "" && len(langs) > 1 {
				if fb, fbErr := prov.FetchDetail(ctx, extID, mediaType, int(sea.Int64), int(ep.Int64), langs[1]); fbErr == nil && fb != nil {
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
				if !hasNextProvider {
					s.handleInvalidKey(ctx, itemID, lastErr)
					return lastErr
				}
				break
			}
			if !isRetryable(lastErr) || attempt == 3 {
				break
			}
		}
		if lastErr == nil && detail != nil {
			if detail.Provider == "" {
				detail.Provider = prov.Name()
			}
			break
		}
		// If explicit externalID failed on the chosen provider, don't feed a TMDB ID to Douban or vice versa.
		if externalID != "" {
			break
		}
	}

	provName := "tmdb"
	if usedProvider != nil {
		provName = usedProvider.Name()
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if lastErr != nil || detail == nil {
		msg := "刮削失败"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = 'failed', scrape_error = ?, updated_at = ? WHERE id = ?`, msg, now, itemID)
		s.recordScrape(ctx, itemID, provName, detail, "failed", msg, time.Since(start))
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
	newTMDB := curTMDB
	newDouban := curDouban
	if detail.Provider == "douban" {
		newDouban = detail.ExternalID
	} else {
		newTMDB = detail.ExternalID
	}
	detail.Rating = normalizeRating(detail.Rating)
	_, err = s.db.ExecContext(ctx, `
		UPDATE media_items
		SET title = ?,
		    original_title = CASE WHEN ? THEN original_title ELSE ? END,
		    overview = CASE WHEN ? THEN overview ELSE ? END,
		    year = CASE WHEN ? THEN year ELSE COALESCE(NULLIF(?,0), year) END,
		    premiere_date = CASE WHEN ? THEN premiere_date ELSE ? END,
		    tmdb_id = ?, douban_id = ?, imdb_id = ?, genres_json = ?, studios_json = ?, community_rating = ?, updated_at = ?
		WHERE id = ?
	`, title,
		isLocked("original_title"), detail.OriginalTitle,
		isLocked("overview"), detail.Overview,
		isLocked("year"), detail.Year,
		isLocked("premiere_date"), detail.PremiereDate,
		newTMDB, newDouban, detail.IMDBID, string(genresJSON), string(studiosJSON), detail.Rating, now, itemID)
	if err != nil {
		return err
	}

	s.syncActors(ctx, itemID, detail.Actors)

	// Persist NFO + images alongside media source (FR-12). Disk write failure marks partial_failed without breaking playback!
	diskErr := s.persistToDisk(ctx, usedProvider, itemID, typ, detail)
	status := "completed"
	errMsg := ""
	if diskErr != nil {
		status = "partial_failed"
		errMsg = "数据库已更新，但落盘失败: " + diskErr.Error()
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = ?, scrape_error = ?, updated_at = ? WHERE id = ?`, status, errMsg, now, itemID)
	s.recordScrape(ctx, itemID, provName, detail, status, errMsg, time.Since(start))
	return nil
}

// EditMetadata updates user-edited metadata directly with validation, optional field locking, and NFO sync (FR-11/FR-12).
func (s *Service) EditMetadata(ctx context.Context, itemID string, edit EditableMetadata) error {
	if edit.Year != nil && *edit.Year != 0 && (*edit.Year < 1880 || *edit.Year > 2100) {
		return errors.New("无效年份：必须在 1880-2100 之间")
	}
	if edit.CommunityRating != nil && (*edit.CommunityRating < 0 || *edit.CommunityRating > 10) {
		return errors.New("无效评分：必须在 0-10 之间")
	}
	if edit.RuntimeMinutes != nil && *edit.RuntimeMinutes < 0 {
		return errors.New("无效时长：不能小于 0")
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
	if edit.LockedFields != nil {
		for _, f := range mediautil.CleanStringList(*edit.LockedFields) {
			lockSet[f] = true
		}
	} else {
		for _, f := range locked {
			lockSet[f] = true
		}
	}

	sets := []string{}
	args := []any{}
	if edit.Title != nil {
		t := strings.TrimSpace(*edit.Title)
		if t == "" {
			return errors.New("标题不能为空")
		}
		sets = append(sets, "title = ?")
		args = append(args, t)
		if edit.SortTitle == nil {
			sets = append(sets, "sort_title = ?")
			args = append(args, t)
		}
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
	if edit.SortTitle != nil {
		sets = append(sets, "sort_title = ?")
		args = append(args, strings.TrimSpace(*edit.SortTitle))
		if edit.LockEdited {
			lockSet["sort_title"] = true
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
		if *edit.Year == 0 {
			sets = append(sets, "year = NULL")
		} else {
			sets = append(sets, "year = ?")
			args = append(args, *edit.Year)
		}
		if edit.LockEdited {
			lockSet["year"] = true
		}
	}
	if edit.PremiereDate != nil {
		sets = append(sets, "premiere_date = ?")
		args = append(args, strings.TrimSpace(*edit.PremiereDate))
		if edit.LockEdited {
			lockSet["premiere_date"] = true
		}
	}
	if edit.RuntimeMinutes != nil {
		ticks := int64(*edit.RuntimeMinutes) * 60 * 10_000_000
		sets = append(sets, "runtime_ticks = ?")
		args = append(args, ticks)
		if edit.LockEdited {
			lockSet["runtime_minutes"] = true
		}
	}
	if edit.CommunityRating != nil {
		sets = append(sets, "community_rating = ?")
		args = append(args, math.Round(*edit.CommunityRating*10)/10)
		if edit.LockEdited {
			lockSet["community_rating"] = true
		}
	}
	if edit.OfficialRating != nil {
		sets = append(sets, "official_rating = ?")
		args = append(args, strings.TrimSpace(*edit.OfficialRating))
		if edit.LockEdited {
			lockSet["official_rating"] = true
		}
	}
	if edit.TMDBID != nil {
		sets = append(sets, "tmdb_id = ?")
		args = append(args, strings.TrimSpace(*edit.TMDBID))
		if edit.LockEdited {
			lockSet["tmdb_id"] = true
		}
	}
	if edit.DoubanID != nil {
		sets = append(sets, "douban_id = ?")
		args = append(args, strings.TrimSpace(*edit.DoubanID))
		if edit.LockEdited {
			lockSet["douban_id"] = true
		}
	}
	if edit.IMDBID != nil {
		sets = append(sets, "imdb_id = ?")
		args = append(args, strings.TrimSpace(*edit.IMDBID))
		if edit.LockEdited {
			lockSet["imdb_id"] = true
		}
	}
	if edit.SeasonNumber != nil {
		sets = append(sets, "season_number = ?")
		args = append(args, *edit.SeasonNumber)
		if edit.LockEdited {
			lockSet["season_number"] = true
		}
	}
	if edit.EpisodeNumber != nil {
		sets = append(sets, "episode_number = ?")
		args = append(args, *edit.EpisodeNumber)
		if edit.LockEdited {
			lockSet["episode_number"] = true
		}
	}
	if edit.Genres != nil {
		cleaned := mediautil.CleanStringList(*edit.Genres)
		if cleaned == nil {
			cleaned = []string{}
		}
		gJSON, _ := json.Marshal(cleaned)
		sets = append(sets, "genres_json = ?")
		args = append(args, string(gJSON))
		if edit.LockEdited {
			lockSet["genres"] = true
		}
	}
	if edit.Studios != nil {
		cleaned := mediautil.CleanStringList(*edit.Studios)
		if cleaned == nil {
			cleaned = []string{}
		}
		sJSON, _ := json.Marshal(cleaned)
		sets = append(sets, "studios_json = ?")
		args = append(args, string(sJSON))
		if edit.LockEdited {
			lockSet["studios"] = true
		}
	}
	if edit.Tags != nil {
		cleaned := mediautil.CleanStringList(*edit.Tags)
		if cleaned == nil {
			cleaned = []string{}
		}
		tJSON, _ := json.Marshal(cleaned)
		sets = append(sets, "tags_json = ?")
		args = append(args, string(tJSON))
		if edit.LockEdited {
			lockSet["tags"] = true
		}
	}
	if edit.Actors != nil {
		s.replaceActors(ctx, itemID, *edit.Actors)
		if edit.LockEdited {
			lockSet["actors"] = true
		}
	}

	newLocked := make([]string, 0, len(lockSet))
	for k := range lockSet {
		newLocked = append(newLocked, k)
	}
	sort.Strings(newLocked)
	lJSON, _ := json.Marshal(newLocked)
	sets = append(sets, "locked_fields_json = ?", "updated_at = ?")
	args = append(args, string(lJSON), time.Now().UTC().Format(time.RFC3339Nano), itemID)

	q := "UPDATE media_items SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
		return err
	}

	if edit.WriteNFO == nil || *edit.WriteNFO {
		if snap, err := s.BuildItemNFO(ctx, itemID); err == nil && snap != nil && snap.TargetPath != "" {
			if fi, statErr := os.Stat(filepath.Dir(snap.TargetPath)); statErr == nil && fi.IsDir() {
				if wErr := mediautil.WriteNFO(snap.TargetPath, snap.RootElement, snap.Data); wErr == nil {
					_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET nfo_path = ? WHERE id = ? AND COALESCE(nfo_path,'') = ''`, snap.TargetPath, itemID)
				}
			}
		}
	}
	return nil
}

// BuildItemNFO builds the current Kodi/Jellyfin NFO snapshot and reads any existing on-disk NFO XML.
func (s *Service) BuildItemNFO(ctx context.Context, itemID string) (*ItemNFOSnapshot, error) {
	var (
		ityp, title, orig, sortTitle, overview, premiered, tmdbID, doubanID, imdbID string
		genresJSON, studiosJSON, tagsJSON, officialRating, nfoPath                  string
		year, sea, ep                                                               int
		ticks                                                                       int64
		rating                                                                      float64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT type, title, original_title, sort_title, overview,
		       COALESCE(year,0), COALESCE(premiere_date,''), COALESCE(season_number,0), COALESCE(episode_number,0),
		       runtime_ticks, tmdb_id, COALESCE(douban_id,''), imdb_id,
		       genres_json, studios_json, tags_json, official_rating, COALESCE(community_rating,0), COALESCE(nfo_path,'')
		FROM media_items WHERE id = ?
	`, itemID).Scan(
		&ityp, &title, &orig, &sortTitle, &overview,
		&year, &premiered, &sea, &ep,
		&ticks, &tmdbID, &doubanID, &imdbID,
		&genresJSON, &studiosJSON, &tagsJSON, &officialRating, &rating, &nfoPath,
	)
	if err != nil {
		return nil, err
	}

	var genres, studios, tags []string
	_ = json.Unmarshal([]byte(genresJSON), &genres)
	_ = json.Unmarshal([]byte(studiosJSON), &studios)
	_ = json.Unmarshal([]byte(tagsJSON), &tags)

	actors := s.ListItemActors(ctx, itemID)
	nfoActors := make([]mediautil.NFOActor, 0, len(actors))
	for _, a := range actors {
		nfoActors = append(nfoActors, mediautil.NFOActor{
			Name:  a.Name,
			Role:  a.Character,
			Thumb: a.Thumb,
			Order: a.Order,
		})
	}

	rootElem := "movie"
	if ityp == "Series" {
		rootElem = "tvshow"
	} else if ityp == "Episode" {
		rootElem = "episodedetails"
	}

	targetPath := strings.TrimSpace(nfoPath)
	if targetPath == "" {
		targetPath = s.resolveNFOTargetPath(ctx, itemID, ityp)
	}

	data := mediautil.NFOData{
		Title:         title,
		OriginalTitle: orig,
		SortTitle:     sortTitle,
		Plot:          overview,
		Year:          year,
		Premiered:     premiered,
		Runtime:       int(ticks / (60 * 10_000_000)),
		Rating:        rating,
		MPAA:          officialRating,
		TMDBID:        tmdbID,
		DoubanID:      doubanID,
		IMDBID:        imdbID,
		Genres:        mediautil.CleanStringList(genres),
		Studios:       mediautil.CleanStringList(studios),
		Tags:          mediautil.CleanStringList(tags),
		Season:        sea,
		Episode:       ep,
		Actors:        nfoActors,
	}
	xmlBytes, err := mediautil.MarshalNFO(rootElem, data)
	if err != nil {
		return nil, err
	}

	snap := &ItemNFOSnapshot{
		RootElement: rootElem,
		TargetPath:  targetPath,
		PreviewXML:  string(xmlBytes),
		Data:        data,
	}
	if targetPath != "" {
		if raw, rErr := os.ReadFile(targetPath); rErr == nil {
			snap.ExistsOnDisk = true
			snap.DiskXML = string(raw)
		}
	}
	return snap, nil
}

// ListItemActors returns ordered actors linked to an item.
func (s *Service) ListItemActors(ctx context.Context, itemID string) []Actor {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.name, ip.character_name, COALESCE(p.image_path,''), ip.sort_order
		FROM item_persons ip
		JOIN persons p ON p.id = ip.person_id
		WHERE ip.item_id = ?
		ORDER BY ip.sort_order ASC, p.name ASC
	`, itemID)
	if err != nil {
		return []Actor{}
	}
	defer rows.Close()
	out := make([]Actor, 0)
	for rows.Next() {
		var a Actor
		if rows.Scan(&a.Name, &a.Character, &a.Thumb, &a.Order) == nil {
			out = append(out, a)
		}
	}
	return out
}

func (s *Service) handleInvalidKey(ctx context.Context, itemID string, err error) {
	s.autoStop.Store(true)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET scrape_status = 'failed', scrape_error = ?, updated_at = ? WHERE id = ?`, err.Error(), now, itemID)
	if s.events != nil {
		s.events.RecordAlert(ctx, "error", "scraper", "INVALID_METADATA_KEY", "元数据源 API Key 无效，已暂停自动刮削，请在刮削配置中更新 Key")
	}
}

func (s *Service) syncActors(ctx context.Context, itemID string, actors []Actor) {
	if len(actors) == 0 {
		return
	}
	s.replaceActors(ctx, itemID, actors)
}

func (s *Service) replaceActors(ctx context.Context, itemID string, actors []Actor) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM item_persons WHERE item_id = ?`, itemID)
	for i, a := range actors {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		thumb := strings.TrimSpace(a.Thumb)
		pid := crypto.StableGUID("person", name+":Actor")
		_, _ = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO persons(id, name, role_type, image_path) VALUES(?, ?, 'Actor', ?)`, pid, name, thumb)
		if thumb != "" {
			_, _ = s.db.ExecContext(ctx, `UPDATE persons SET image_path = ? WHERE id = ? AND COALESCE(image_path,'') = ''`, thumb, pid)
		}
		order := a.Order
		if order == 0 {
			order = i
		}
		_, _ = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO item_persons(item_id, person_id, character_name, role, sort_order) VALUES(?, ?, ?, 'Actor', ?)`, itemID, pid, strings.TrimSpace(a.Character), order)
	}
}

func (s *Service) resolveMediaItemDir(ctx context.Context, itemID, itemType string) (dir, stem string) {
	var filePath string
	err := s.db.QueryRowContext(ctx, `SELECT file_path FROM media_sources WHERE item_id = ? AND missing = 0 LIMIT 1`, itemID).Scan(&filePath)
	if err != nil {
		if itemType == "Series" {
			var epFile string
			if eErr := s.db.QueryRowContext(ctx, `
				SELECT ms.file_path FROM media_sources ms
				JOIN media_items mi ON ms.item_id = mi.id
				WHERE mi.series_id = ? AND ms.missing = 0 LIMIT 1
			`, itemID).Scan(&epFile); eErr == nil && epFile != "" {
				if strings.Contains(epFile, "://") {
					if s.cfg != nil {
						return filepath.Join(s.cfg.MetadataCacheDir(), itemID), "metadata"
					}
					return "", ""
				}
				epDir := filepath.Dir(epFile)
				baseLower := strings.ToLower(filepath.Base(epDir))
				if strings.HasPrefix(baseLower, "season") || (strings.HasPrefix(baseLower, "s") && len(baseLower) <= 4) {
					return filepath.Dir(epDir), ""
				}
				return epDir, ""
			}
		}
		return "", ""
	}
	if strings.Contains(filePath, "://") {
		if s.cfg != nil {
			return filepath.Join(s.cfg.MetadataCacheDir(), itemID), "metadata"
		}
		return "", ""
	}
	return filepath.Dir(filePath), strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
}

func (s *Service) resolveNFOTargetPath(ctx context.Context, itemID, itemType string) string {
	dir, stem := s.resolveMediaItemDir(ctx, itemID, itemType)
	if dir == "" {
		return ""
	}
	if itemType == "Series" {
		return filepath.Join(dir, "tvshow.nfo")
	}
	if stem == "" {
		return ""
	}
	return filepath.Join(dir, stem+".nfo")
}

func (s *Service) persistToDisk(ctx context.Context, imgProv Provider, itemID, itemType string, d *MetadataDetail) error {
	dir, stem := s.resolveMediaItemDir(ctx, itemID, itemType)
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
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
	tmdbID, doubanID := "", ""
	if d.Provider == "douban" {
		doubanID = d.ExternalID
	} else {
		tmdbID = d.ExternalID
	}
	if err := mediautil.WriteNFO(nfoTarget, rootElem, mediautil.NFOData{
		Title:         d.Title,
		OriginalTitle: d.OriginalTitle,
		Plot:          d.Overview,
		Year:          d.Year,
		Premiered:     d.PremiereDate,
		Rating:        d.Rating,
		TMDBID:        tmdbID,
		DoubanID:      doubanID,
		IMDBID:        d.IMDBID,
		Genres:        d.Genres,
		Studios:       d.Studios,
		Actors:        nfoActors,
	}); err != nil {
		return err
	}

	if imgProv == nil {
		imgProv = s.provider
	}
	var posterPath, backdropPath, thumbPath string
	if d.PosterURL != "" {
		if b, err := imgProv.DownloadImage(ctx, d.PosterURL); err == nil && len(b) > 0 {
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
		if b, err := imgProv.DownloadImage(ctx, d.BackdropURL); err == nil && len(b) > 0 {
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
		if b, err := imgProv.DownloadImage(ctx, d.StillURL); err == nil && len(b) > 0 {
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

func (s *Service) recordScrape(ctx context.Context, itemID, provName string, d *MetadataDetail, status, errMsg string, dur time.Duration) {
	extID := ""
	if d != nil {
		extID = d.ExternalID
	}
	_, _ = s.db.ExecContext(ctx, `INSERT INTO scrape_records(id, item_id, provider, external_id, status, error_message, duration_ms, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		crypto.RandomGUID(), itemID, provName, extID, status, errMsg, dur.Milliseconds(), time.Now().UTC().Format(time.RFC3339Nano))
	if s.events != nil {
		s.events.RecordEvent(ctx, "scrape_finished", map[string]any{
			"item_id":     itemID,
			"result":      status,
			"duration_ms": dur.Milliseconds(),
			"provider":    provName,
		})
	}
}

func isRetryable(err error) bool {
	return errors.Is(err, ErrRateLimited) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout")
}

// TMDBProvider implements Provider against TMDB v3 HTTP API.
type TMDBProvider struct {
	cfg     *config.Manager
	cfgFn   func() config.Config
	client  *http.Client
	limiter *rateLimiter
	baseURL string
	imgBase string
}

func NewTMDBProvider(cfg *config.Manager, client *http.Client) *TMDBProvider {
	var fn func() config.Config
	if cfg != nil {
		fn = cfg.Get
	}
	p := &TMDBProvider{
		cfg:     cfg,
		cfgFn:   fn,
		limiter: newRateLimiter(250 * time.Millisecond),
		baseURL: "https://api.themoviedb.org/3",
		imgBase: "https://image.tmdb.org/t/p/w500",
	}
	if client == nil {
		client = NewProxyHTTPClient(30*time.Second, func() string { return p.readCfg().ScrapeProxyURL })
	}
	p.client = client
	return p
}

func NewTMDBProviderWithEndpoints(cfg *config.Manager, client *http.Client, baseURL, imgBase string) *TMDBProvider {
	p := NewTMDBProvider(cfg, client)
	if strings.TrimSpace(baseURL) != "" {
		p.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	if strings.TrimSpace(imgBase) != "" {
		p.imgBase = strings.TrimRight(strings.TrimSpace(imgBase), "/")
	}
	return p
}

func (p *TMDBProvider) Name() string { return "tmdb" }

func (p *TMDBProvider) readCfg() config.Config {
	if p.cfgFn != nil {
		return p.cfgFn()
	}
	if p.cfg != nil {
		return p.cfg.Get()
	}
	return config.DefaultConfig()
}

func (p *TMDBProvider) apiKey() string {
	return strings.TrimSpace(p.readCfg().TMDBAPIKey)
}

func (p *TMDBProvider) effectiveBaseURL() string {
	if custom := strings.TrimRight(strings.TrimSpace(p.readCfg().TMDBBaseURL), "/"); custom != "" {
		return custom
	}
	return p.baseURL
}

func (p *TMDBProvider) effectiveImgBase() string {
	if custom := strings.TrimRight(strings.TrimSpace(p.readCfg().TMDBImageBaseURL), "/"); custom != "" {
		return custom
	}
	return p.imgBase
}

// EffectiveImgBaseRoot returns the TMDB image base URL with any trailing size segment (/w500, /original, etc.) stripped.
func (p *TMDBProvider) EffectiveImgBaseRoot() string {
	return StripTMDBImageSizeSuffix(p.effectiveImgBase())
}

// StripTMDBImageSizeSuffix removes a trailing /w<digits> or /original segment from a TMDB image base URL.
func StripTMDBImageSizeSuffix(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		return "https://image.tmdb.org/t/p"
	}
	idx := strings.LastIndex(b, "/")
	if idx <= 0 {
		return b
	}
	last := b[idx+1:]
	if strings.EqualFold(last, "original") {
		return b[:idx]
	}
	if len(last) >= 2 && (last[0] == 'w' || last[0] == 'W') {
		allDigits := true
		for i := 1; i < len(last); i++ {
			if last[i] < '0' || last[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return b[:idx]
		}
	}
	return b
}

// TestProvider executes a live search against the requested provider using a config snapshot (without mutating persisted config).
func TestProvider(ctx context.Context, cfgSnapshot config.Config, providerName, query string) ([]SearchCandidate, error) {
	if strings.TrimSpace(query) == "" {
		query = "盗梦空间"
	}
	lang := "zh-CN"
	if len(cfgSnapshot.MetadataLanguages) > 0 {
		lang = cfgSnapshot.MetadataLanguages[0]
	}
	snapshotFn := func() config.Config { return cfgSnapshot }
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "douban":
		p := NewDoubanProvider(nil, nil)
		p.cfgFn = snapshotFn
		return p.Search(ctx, query, 0, "movie", lang)
	case "tmdb":
		p := NewTMDBProvider(nil, nil)
		p.cfgFn = snapshotFn
		return p.Search(ctx, query, 0, "movie", lang)
	default:
		return nil, fmt.Errorf("不支持的刮削源: %s", providerName)
	}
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

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/search/%s?%s", p.effectiveBaseURL(), mediaType, params.Encode()), nil)
	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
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

	// Prefer exact year (with ±1 tolerance), normalized title match, and higher popularity.
	normQ := normalizeCompareTitle(query)
	scoreResult := func(title, origTitle, dateStr string, pop float64) float64 {
		sc := math.Log1p(pop) * 10
		if len(dateStr) >= 4 {
			if yr, err := strconv.Atoi(dateStr[:4]); err == nil && year > 0 && yr > 0 {
				diff := yr - year
				if diff < 0 {
					diff = -diff
				}
				switch {
				case diff == 0:
					sc += 100
				case diff == 1:
					sc += 40
				default:
					sc -= 30
				}
			}
		}
		normT := normalizeCompareTitle(title)
		normOT := normalizeCompareTitle(origTitle)
		if normQ != "" {
			if normT == normQ || normOT == normQ {
				sc += 80
			} else if strings.Contains(normT, normQ) || strings.Contains(normOT, normQ) {
				sc += 25
			}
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
			poster = p.effectiveImgBase() + r.PosterPath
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
			Rating:        normalizeRating(r.VoteAverage),
		})
	}
	return out, nil
}

func normalizeRating(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v > 10 {
		v = 10
	}
	return math.Round(v*10) / 10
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

	endpoint := fmt.Sprintf("%s/%s/%s?%s", p.effectiveBaseURL(), mediaType, url.PathEscape(externalID), params.Encode())
	if mediaType == "tv" && season > 0 && episode > 0 {
		endpoint = fmt.Sprintf("%s/tv/%s/season/%d/episode/%d?%s", p.effectiveBaseURL(), url.PathEscape(externalID), season, episode, params.Encode())
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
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
		Provider:      "tmdb",
		IMDBID:        raw.ExternalIDs.IMDBID,
		Title:         t,
		OriginalTitle: ot,
		Overview:      raw.Overview,
		Year:          yr,
		PremiereDate:  date,
		Rating:        normalizeRating(raw.VoteAverage),
	}
	for _, g := range raw.Genres {
		d.Genres = append(d.Genres, g.Name)
	}
	for _, c := range raw.ProductionCompanies {
		d.Studios = append(d.Studios, c.Name)
	}
	if raw.PosterPath != "" {
		d.PosterURL = p.effectiveImgBase() + raw.PosterPath
	}
	if raw.BackdropPath != "" {
		d.BackdropURL = p.effectiveImgBase() + raw.BackdropPath
	}
	if raw.StillPath != "" {
		d.StillURL = p.effectiveImgBase() + raw.StillPath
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
	resp, err := doWithRetry(ctx, p.client, req, p.limiter, 2)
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

func (s *Service) sampleSourcePath(ctx context.Context, itemID, typ string) string {
	var fp string
	if _ = s.db.QueryRowContext(ctx, `SELECT file_path FROM media_sources WHERE item_id = ? AND missing = 0 ORDER BY created_at ASC LIMIT 1`, itemID).Scan(&fp); fp != "" {
		return fp
	}
	if typ == "Series" || typ == "Season" {
		_ = s.db.QueryRowContext(ctx, `
			SELECT ms.file_path
			FROM media_sources ms
			JOIN media_items m ON m.id = ms.item_id
			WHERE m.series_id = ? AND ms.missing = 0
			ORDER BY ms.created_at ASC
			LIMIT 1
		`, itemID).Scan(&fp)
	}
	return fp
}

func searchWithFallbacks(ctx context.Context, prov Provider, queries []string, year int, mediaType string, langs []string) ([]SearchCandidate, error) {
	if len(queries) == 0 {
		return nil, nil
	}
	// Pass 1: search each candidate title with strict year (clean titles succeed on first query+lang = 1 API call).
	for _, q := range queries {
		for _, lang := range langs {
			cands, err := prov.Search(ctx, q, year, mediaType, lang)
			if err != nil {
				return nil, err
			}
			if len(cands) > 0 {
				return cands, nil
			}
		}
	}
	// Pass 2: if year-constrained search returned nothing, retry top queries without year constraint (handles Season 2+ or +/-1 release years).
	if year > 0 {
		maxPass2 := len(queries)
		if maxPass2 > 3 {
			maxPass2 = 3
		}
		for _, q := range queries[:maxPass2] {
			for _, lang := range langs {
				cands, err := prov.Search(ctx, q, 0, mediaType, lang)
				if err != nil {
					return nil, err
				}
				if len(cands) > 0 {
					sort.SliceStable(cands, func(i, j int) bool {
						return absYearDiff(cands[i].Year, year) < absYearDiff(cands[j].Year, year)
					})
					return cands, nil
				}
			}
		}
	}
	return nil, nil
}

func absYearDiff(candYear, wantYear int) int {
	if candYear <= 0 || wantYear <= 0 {
		return 1000
	}
	d := candYear - wantYear
	if d < 0 {
		return -d
	}
	return d
}

func normalizeCompareTitle(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
