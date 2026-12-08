package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/scraper"
)

const (
	modeTMDBPrimary = "tmdb_primary"
	modeDoubanOnly  = "douban_only"
	modeUnconf      = "unconfigured"

	defaultSectionLimit = 18
	defaultSearchSize   = 20
	maxSearchPages      = 500
	crossEnrichTimeout  = 2500 * time.Millisecond
)

// Service orchestrates Discover recommendations, search, detail aggregation, feedback, and safe image proxying.
type Service struct {
	db         *sql.DB
	cfg        *config.Manager
	scr        *scraper.Service
	tmdb       *scraper.TMDBProvider
	douban     *scraper.DoubanProvider
	cache      *Cache
	images     *ImageProxy
	nowFn      func() time.Time
	wgMu       sync.RWMutex
	workGraph  *kernel.WorkGraph
	extCatalog ExternalCatalogProvider
}

// SetWorkGraph attaches the canonical WorkGraph so Discover favorites converge onto user_work_state.
func (s *Service) SetWorkGraph(wg *kernel.WorkGraph) {
	s.wgMu.Lock()
	s.workGraph = wg
	s.wgMu.Unlock()
}

// SetExternalCatalog attaches a v2 CatalogPlugin provider for external discovery feeds and search.
func (s *Service) SetExternalCatalog(p ExternalCatalogProvider) {
	s.wgMu.Lock()
	s.extCatalog = p
	s.wgMu.Unlock()
}

func (s *Service) getExternalCatalog() ExternalCatalogProvider {
	s.wgMu.RLock()
	p := s.extCatalog
	s.wgMu.RUnlock()
	return p
}

func (s *Service) effectiveWorkGraph() *kernel.WorkGraph {
	s.wgMu.RLock()
	wg := s.workGraph
	s.wgMu.RUnlock()
	if wg != nil {
		return wg
	}
	if s.db != nil {
		return kernel.NewWorkGraph(s.db, nil)
	}
	return nil
}

// NewService creates a Discover service sharing rate limiters and proxy clients with scraper.Service when provided.
func NewService(db *sql.DB, cfg *config.Manager, scr *scraper.Service) *Service {
	var tmdb *scraper.TMDBProvider
	var douban *scraper.DoubanProvider
	if scr != nil {
		tmdb = scr.TMDBProvider()
		douban = scr.DoubanProvider()
	}
	if tmdb == nil {
		tmdb = scraper.NewTMDBProvider(cfg, nil)
	}
	if douban == nil {
		douban = scraper.NewDoubanProvider(cfg, nil)
	}
	return &Service{
		db:     db,
		cfg:    cfg,
		scr:    scr,
		tmdb:   tmdb,
		douban: douban,
		cache:  newCache(db),
		images: newImageProxy(cfg),
		nowFn:  time.Now,
	}
}

// SetProvidersForTest replaces TMDB/Douban providers in unit tests.
func (s *Service) SetProvidersForTest(tmdb *scraper.TMDBProvider, douban *scraper.DoubanProvider) {
	if tmdb != nil {
		s.tmdb = tmdb
	}
	if douban != nil {
		s.douban = douban
	}
}

// ImageProxy returns the underlying safe image proxy (for handler dispatch or testing).
func (s *Service) ImageProxy() *ImageProxy {
	return s.images
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) readCfg() config.Config {
	if s.cfg != nil {
		return s.cfg.Get()
	}
	return config.DefaultConfig()
}

func (s *Service) primaryLang() string {
	langs := s.readCfg().MetadataLanguages
	if len(langs) > 0 && strings.TrimSpace(langs[0]) != "" {
		return strings.TrimSpace(langs[0])
	}
	return "zh-CN"
}

// ResetOnSettingsChanged resets circuit breakers and clears caches when scraper/network settings are saved.
func (s *Service) ResetOnSettingsChanged() {
	if s.douban != nil {
		s.douban.ResetCircuit()
	}
	if s.cache != nil {
		s.cache.ClearAllCaches(context.Background())
	}
}

// PruneExpiredCache prunes expired SQLite cache entries, caps discover_cache at 1000 rows, and enforces image disk LRU.
func (s *Service) PruneExpiredCache(ctx context.Context) {
	if s.cache != nil {
		s.cache.PruneExpired(ctx)
	}
	if s.images != nil {
		s.images.PruneDiskCache()
	}
}

// Status reports provider readiness and canonical genre options without leaking any secrets.
func (s *Service) Status() StatusResponse {
	c := s.readCfg()
	tmdbConfigured := strings.TrimSpace(c.TMDBAPIKey) != ""
	mode := modeUnconf
	if c.EnableTMDB && tmdbConfigured {
		mode = modeTMDBPrimary
	} else if c.EnableDouban {
		mode = modeDoubanOnly
	}
	return StatusResponse{
		Mode:           mode,
		TMDBEnabled:    c.EnableTMDB,
		TMDBConfigured: tmdbConfigured,
		DoubanEnabled:  c.EnableDouban,
		Genres:         BuildGenreCatalog(),
	}
}

func normalizeMediaTab(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie":
		return "movie"
	case "tv":
		return "tv"
	case "anime":
		return "anime"
	default:
		return "all"
	}
}

func (s *Service) getUserProfile(ctx context.Context, scope UserScope) *UserProfile {
	if prof, ok := s.cache.GetProfile(scope.UserID); ok {
		return prof
	}
	prof, err := buildUserProfile(ctx, s.db, scope, s.now())
	if err != nil {
		prof = &UserProfile{
			UserID:            scope.UserID,
			GenreWeights:      map[string]float64{},
			LangWeights:       map[string]float64{},
			PersonWeights:     map[string]float64{},
			MinRating:         6.2,
			WatchedTMDB:       map[string]bool{},
			WatchedDouban:     map[string]bool{},
			NotInterestedKeys: map[string]bool{},
			GenrePenalties:    map[string]float64{},
		}
	}
	s.cache.SetProfile(scope.UserID, prof)
	return prof
}

// Home builds the personalized multi-section Discover homepage for a user.
func (s *Service) Home(ctx context.Context, scope UserScope, mediaTab string, hideInLibrary bool) (*HomeResponse, error) {
	tab := normalizeMediaTab(mediaTab)
	st := s.Status()
	prof := s.getUserProfile(ctx, scope)

	if st.Mode == modeUnconf {
		pluginSections := s.buildPluginFeedSections(ctx, scope, prof, tab, hideInLibrary, nil)
		mode := modeUnconf
		if len(pluginSections) > 0 {
			mode = "plugin_catalog"
		} else {
			pluginSections = []DiscoverSection{}
		}
		return &HomeResponse{
			Meta: HomeMeta{
				Mode:         mode,
				Personalized: prof.Personalized,
				HasHistory:   prof.HasHistory,
			},
			Sections: pluginSections,
		}, nil
	}

	effectiveMode := st.Mode
	degradedReason := ""
	if effectiveMode == modeDoubanOnly {
		degradedReason = "tmdb_unconfigured"
	}

	var (
		sections []DiscoverSection
		err      error
	)
	if effectiveMode == modeTMDBPrimary {
		sections, err = s.buildTMDBHomeSections(ctx, scope, prof, tab, hideInLibrary)
		if err != nil && st.DoubanEnabled {
			// Graceful runtime fallback to Douban if TMDB is unreachable or key is rejected.
			if fbSections, fbErr := s.buildDoubanHomeSections(ctx, scope, prof, tab, hideInLibrary); fbErr == nil {
				effectiveMode = modeDoubanOnly
				degradedReason = "tmdb_unavailable"
				sections = fbSections
				err = nil
			}
		}
	} else {
		sections, err = s.buildDoubanHomeSections(ctx, scope, prof, tab, hideInLibrary)
	}
	if err != nil {
		return nil, err
	}

	if pluginSections := s.buildPluginFeedSections(ctx, scope, prof, tab, hideInLibrary, sections); len(pluginSections) > 0 {
		sections = append(sections, pluginSections...)
	}

	return &HomeResponse{
		Meta: HomeMeta{
			Mode:           effectiveMode,
			DegradedReason: degradedReason,
			Personalized:   prof.Personalized,
			HasHistory:     prof.HasHistory,
		},
		Sections: sections,
	}, nil
}

// RefreshSection returns the next batch of items for a single refreshable rail ("换一批").
func (s *Service) RefreshSection(ctx context.Context, scope UserScope, sectionID string, req RefreshSectionRequest) (*RefreshSectionResponse, error) {
	tab := normalizeMediaTab(req.MediaType)
	st := s.Status()
	if st.Mode == modeUnconf {
		return &RefreshSectionResponse{ID: sectionID, Batch: req.Batch, Items: []DiscoverCard{}, HasMore: false}, nil
	}
	prof := s.getUserProfile(ctx, scope)

	seenKey := tab + ":" + sectionID
	exclude := make(map[string]bool, len(req.ExcludeKeys)+seenRingCapacity)
	for k := range s.cache.GetSeen(scope.UserID, seenKey) {
		exclude[k] = true
	}
	for _, k := range req.ExcludeKeys {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			exclude[trimmed] = true
		}
	}

	nextBatch := req.Batch + 1
	if nextBatch < 1 {
		nextBatch = 1
	}

	var items []DiscoverCard
	var err error
	if st.Mode == modeTMDBPrimary {
		items, err = s.refreshTMDBSection(ctx, scope, prof, sectionID, tab, nextBatch, exclude, req.HideInLibrary)
		if err != nil && st.DoubanEnabled {
			items, err = s.refreshDoubanSection(ctx, scope, prof, sectionID, tab, nextBatch, exclude, req.HideInLibrary)
		}
	} else {
		items, err = s.refreshDoubanSection(ctx, scope, prof, sectionID, tab, nextBatch, exclude, req.HideInLibrary)
	}
	if err != nil {
		return nil, err
	}

	// If exhausted after excluding all seen keys, wrap around (clear ring) and fetch fresh page once.
	if len(items) == 0 && len(exclude) > 0 {
		wrapExclude := make(map[string]bool, len(req.ExcludeKeys))
		for _, k := range req.ExcludeKeys {
			wrapExclude[strings.TrimSpace(k)] = true
		}
		if st.Mode == modeTMDBPrimary {
			items, _ = s.refreshTMDBSection(ctx, scope, prof, sectionID, tab, nextBatch+1, wrapExclude, req.HideInLibrary)
		} else {
			items, _ = s.refreshDoubanSection(ctx, scope, prof, sectionID, tab, nextBatch+1, wrapExclude, req.HideInLibrary)
		}
	}

	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.CanonicalKey)
	}
	s.cache.RecordSeen(scope.UserID, seenKey, keys)

	return &RefreshSectionResponse{
		ID:      sectionID,
		Batch:   nextBatch,
		Items:   items,
		HasMore: len(items) > 0,
	}, nil
}

// Search handles both keyword search and filter-based browsing across all/movie/tv/anime.
func (s *Service) Search(ctx context.Context, scope UserScope, q SearchQuery) (*SearchResponse, error) {
	q.MediaType = normalizeMediaTab(q.MediaType)
	q.Q = strings.TrimSpace(q.Q)
	q.Genre = NormalizeGenreSlug(q.Genre)
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Page > maxSearchPages {
		q.Page = maxSearchPages
	}
	if q.PageSize <= 0 || q.PageSize > 40 {
		q.PageSize = defaultSearchSize
	}
	if q.Sort == "" {
		q.Sort = "recommended"
	}

	st := s.Status()
	prof := s.getUserProfile(ctx, scope)
	if st.Mode == modeUnconf {
		if merged := s.mergePluginSearchItems(ctx, scope, prof, q, nil); merged != nil {
			return merged, nil
		}
		return &SearchResponse{
			Mode:         modeUnconf,
			Page:         q.Page,
			PageSize:     q.PageSize,
			TotalPages:   0,
			TotalResults: 0,
			Items:        []DiscoverCard{},
		}, nil
	}

	if st.Mode == modeTMDBPrimary {
		res, err := s.searchTMDB(ctx, scope, prof, q)
		if err == nil {
			return s.mergePluginSearchItems(ctx, scope, prof, q, res), nil
		}
		if st.DoubanEnabled {
			if fb, fbErr := s.searchDouban(ctx, scope, prof, q); fbErr == nil {
				return s.mergePluginSearchItems(ctx, scope, prof, q, fb), nil
			}
		}
		return nil, err
	}
	res, err := s.searchDouban(ctx, scope, prof, q)
	if err != nil {
		return nil, err
	}
	return s.mergePluginSearchItems(ctx, scope, prof, q, res), nil
}

// Detail fetches full aggregated media metadata with bounded cross-provider enrichment and real-time local_match.
func (s *Service) Detail(ctx context.Context, scope UserScope, provider, mediaType, id string) (*DiscoverDetail, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	id = strings.TrimSpace(id)
	if !isSupportedDiscoverProvider(provider) {
		return nil, errors.New("不支持的数据源")
	}
	if mediaType != "movie" && mediaType != "tv" {
		return nil, errors.New("不支持的媒体类型")
	}
	if id == "" {
		return nil, errors.New("无效的条目编号")
	}
	if (provider == "tmdb" || provider == "douban") && !isDigits(id) {
		return nil, errors.New("无效的条目编号")
	}

	var detail *DiscoverDetail
	var err error
	switch {
	case provider == "tmdb":
		detail, err = s.fetchTMDBDetail(ctx, mediaType, id)
	case provider == "douban":
		detail, err = s.fetchDoubanDetail(ctx, mediaType, id)
	default:
		detail, err = s.fetchPluginDetail(ctx, scope, provider, mediaType, id)
	}
	if err != nil {
		return nil, err
	}

	// Never cache local_match: always resolve real-time against the current user's authorized libraries.
	detail.LocalMatch = s.lookupLocalDetailMatch(ctx, scope, detail.MediaType, detail.TMDBID, detail.DoubanID, detail.IMDBID)
	detail.Favorited = s.isFavorited(ctx, scope.UserID, detail.CanonicalKey, detail.MediaType, detail.TMDBID, detail.DoubanID)
	if len(detail.Similar) > 0 {
		s.enrichLocalMatchCards(ctx, scope, detail.Similar)
	}
	if detail.Genres == nil {
		detail.Genres = []GenreOpt{}
	}
	if detail.Directors == nil {
		detail.Directors = []PersonCredit{}
	}
	if detail.Cast == nil {
		detail.Cast = []PersonCredit{}
	}
	if detail.Similar == nil {
		detail.Similar = []DiscoverCard{}
	}
	return detail, nil
}

// SubmitFeedback persists a per-user feedback action ("not_interested") and invalidates user caches immediately.
func (s *Service) SubmitFeedback(ctx context.Context, userID string, req FeedbackRequest) error {
	if s.db == nil {
		return errors.New("数据库未初始化")
	}
	key := strings.TrimSpace(req.CanonicalKey)
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if key == "" {
		return errors.New("缺少条目标识")
	}
	if mt != "movie" && mt != "tv" {
		return errors.New("无效的媒体类型")
	}
	if action != "not_interested" && action != "interested" {
		return errors.New("无效的反馈类型")
	}
	genres := req.Genres
	if genres == nil {
		genres = []string{}
	}
	gBytes, _ := json.Marshal(genres)
	now := s.now().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO discover_user_feedback(id, user_id, media_type, tmdb_id, douban_id, canonical_key, action, title, genres_json, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, canonical_key) DO UPDATE SET
			action = excluded.action,
			tmdb_id = CASE WHEN excluded.tmdb_id != '' THEN excluded.tmdb_id ELSE discover_user_feedback.tmdb_id END,
			douban_id = CASE WHEN excluded.douban_id != '' THEN excluded.douban_id ELSE discover_user_feedback.douban_id END,
			title = CASE WHEN excluded.title != '' THEN excluded.title ELSE discover_user_feedback.title END,
			genres_json = CASE WHEN excluded.genres_json != '[]' THEN excluded.genres_json ELSE discover_user_feedback.genres_json END,
			updated_at = excluded.updated_at
	`, crypto.RandomGUID(), userID, mt, strings.TrimSpace(req.TMDBID), strings.TrimSpace(req.DoubanID), key, action, strings.TrimSpace(req.Title), string(gBytes), now, now)
	if err != nil {
		return err
	}
	if action == "not_interested" {
		s.clearWorkFavorite(ctx, userID, key, mt, strings.TrimSpace(req.TMDBID), strings.TrimSpace(req.DoubanID))
		_, _ = s.db.ExecContext(ctx, `DELETE FROM discover_favorites WHERE user_id = ? AND canonical_key = ?`, userID, key)
	}
	s.cache.InvalidateUser(userID)
	return nil
}

// DeleteFeedback removes a previously recorded per-user feedback entry by canonical_key.
func (s *Service) DeleteFeedback(ctx context.Context, userID, canonicalKey string) error {
	if s.db == nil {
		return errors.New("数据库未初始化")
	}
	key := strings.TrimSpace(canonicalKey)
	if key == "" {
		return errors.New("缺少条目标识")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM discover_user_feedback WHERE user_id = ? AND canonical_key = ?`, userID, key); err != nil {
		return err
	}
	s.cache.InvalidateUser(userID)
	return nil
}

// --- TMDB Home & Refresh ---

func (s *Service) pickDynamicGenres(prof *UserProfile, tab string) []string {
	limit := 2
	out := make([]string, 0, limit)
	for _, slug := range prof.TopGenres {
		if tab == "anime" && slug == "animation" {
			continue
		}
		if tab == "tv" && (slug == "horror" || slug == "thriller" || slug == "music") {
			continue
		}
		out = append(out, slug)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Service) buildTMDBHomeSections(ctx context.Context, scope UserScope, prof *UserProfile, tab string, hideInLibrary bool) ([]DiscoverSection, error) {
	dynamicGenres := s.pickDynamicGenres(prof, tab)

	type secRes struct {
		sec DiscoverSection
		err error
	}
	// Total rails: for_you + up to 2 genre rails + trending + top_rated.
	total := 3 + len(dynamicGenres)
	results := make([]secRes, total)
	var wg sync.WaitGroup

	// 0: For You
	wg.Add(1)
	go func() {
		defer wg.Done()
		items, err := s.recallTMDBForYou(ctx, scope, prof, tab, 0, nil, hideInLibrary)
		if err != nil {
			results[0].err = err
			return
		}
		s.recordSectionSeen(scope.UserID, tab, "for_you", items)
		results[0].sec = DiscoverSection{
			ID:          "for_you",
			Kind:        "for_you",
			Title:       "为你推荐",
			Refreshable: true,
			MediaType:   tab,
			Batch:       0,
			Items:       items,
		}
	}()

	// 1..len(dynamicGenres): Dynamic Genre Rails
	for i, slug := range dynamicGenres {
		idx := 1 + i
		gSlug := slug
		secID := "genre_" + gSlug
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := s.recallTMDBGenreRail(ctx, scope, prof, tab, gSlug, 0, nil, hideInLibrary)
			if err != nil {
				results[idx].err = err
				return
			}
			s.recordSectionSeen(scope.UserID, tab, secID, items)
			results[idx].sec = DiscoverSection{
				ID:          secID,
				Kind:        "genre",
				Title:       GenreName(gSlug) + "精选",
				Refreshable: true,
				MediaType:   tab,
				Genre:       gSlug,
				Batch:       0,
				ViewMoreParams: &ViewMoreParams{
					MediaType: tab,
					Genre:     gSlug,
					Sort:      "recommended",
				},
				Items: items,
			}
		}()
	}

	// Trending
	trendIdx := 1 + len(dynamicGenres)
	wg.Add(1)
	go func() {
		defer wg.Done()
		items, err := s.recallTMDBTrendingRail(ctx, scope, prof, tab, 1, hideInLibrary)
		if err != nil {
			results[trendIdx].err = err
			return
		}
		results[trendIdx].sec = DiscoverSection{
			ID:          "trending",
			Kind:        "trending",
			Title:       "近期热门",
			Refreshable: false,
			MediaType:   tab,
			Batch:       0,
			ViewMoreParams: &ViewMoreParams{
				MediaType: tab,
				Sort:      "trending",
			},
			Items: items,
		}
	}()

	// Top Rated
	topIdx := 2 + len(dynamicGenres)
	wg.Add(1)
	go func() {
		defer wg.Done()
		items, err := s.recallTMDBTopRatedRail(ctx, scope, prof, tab, 1, hideInLibrary)
		if err != nil {
			results[topIdx].err = err
			return
		}
		results[topIdx].sec = DiscoverSection{
			ID:          "top_rated",
			Kind:        "top_rated",
			Title:       "高分口碑",
			Refreshable: false,
			MediaType:   tab,
			Batch:       0,
			ViewMoreParams: &ViewMoreParams{
				MediaType: tab,
				Sort:      "rating",
			},
			Items: items,
		}
	}()

	wg.Wait()

	sections := make([]DiscoverSection, 0, total)
	var firstErr error
	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		if len(r.sec.Items) > 0 {
			sections = append(sections, r.sec)
		}
	}
	if len(sections) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return sections, nil
}

func (s *Service) refreshTMDBSection(ctx context.Context, scope UserScope, prof *UserProfile, sectionID, tab string, batch int, exclude map[string]bool, hideInLibrary bool) ([]DiscoverCard, error) {
	if sectionID == "for_you" {
		if batch > 0 {
			if cachedItems, err := s.recallTMDBForYou(ctx, scope, prof, tab, 0, exclude, hideInLibrary); err == nil && len(cachedItems) >= 8 {
				return cachedItems, nil
			}
		}
		return s.recallTMDBForYou(ctx, scope, prof, tab, batch, exclude, hideInLibrary)
	}
	if strings.HasPrefix(sectionID, "genre_") {
		slug := strings.TrimPrefix(sectionID, "genre_")
		if batch > 0 {
			if cachedItems, err := s.recallTMDBGenreRail(ctx, scope, prof, tab, slug, 0, exclude, hideInLibrary); err == nil && len(cachedItems) >= 8 {
				return cachedItems, nil
			}
		}
		return s.recallTMDBGenreRail(ctx, scope, prof, tab, slug, batch, exclude, hideInLibrary)
	}
	return nil, fmt.Errorf("栏目不支持刷新: %s", sectionID)
}

func (s *Service) recallTMDBForYou(ctx context.Context, scope UserScope, prof *UserProfile, tab string, batch int, exclude map[string]bool, hideInLibrary bool) ([]DiscoverCard, error) {
	animeOnly := tab == "anime"
	targetTypes := targetMediaTypesForTab(tab)
	page := 1 + (batch % 5)

	candMap := make(map[string]*scoredCandidate)
	var mu sync.Mutex
	addItem := func(it scraper.TMDBMediaItem, seedScore float64, seedTitle, seedKey string) {
		if animeOnly && !HasTMDBAnimation(it.GenreIDs) {
			return
		}
		if tab == "movie" && it.MediaType != "movie" {
			return
		}
		if tab == "tv" && it.MediaType != "tv" {
			return
		}
		key := fmt.Sprintf("tmdb:%s:%d", it.MediaType, it.ID)
		mu.Lock()
		defer mu.Unlock()
		if existing, ok := candMap[key]; ok {
			if seedScore > existing.SeedScore {
				existing.SeedScore = seedScore
				existing.SeedTitle = seedTitle
				existing.SeedKey = seedKey
			}
			if seedScore > 0 {
				existing.SeedCount++
			}
			return
		}
		candMap[key] = tmdbItemToScored(it, seedScore, seedTitle, seedKey)
	}

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	// Channel A: Discover by user top genres + rating floor.
	for _, mt := range targetTypes {
		targetMT := mt
		wg.Add(1)
		go func() {
			defer wg.Done()
			withGenres := ""
			if animeOnly {
				withGenres = strconv.Itoa(tmdbAnimationGenreID)
			} else if len(prof.TopGenres) > 0 {
				ids := make([]string, 0, 2)
				for _, g := range prof.TopGenres {
					if id := SlugToTMDBGenreID(targetMT, g); id > 0 {
						ids = append(ids, strconv.Itoa(id))
						if len(ids) == 2 {
							break
						}
					}
				}
				withGenres = strings.Join(ids, "|")
			}
			yearFrom := 0
			if prof.MeanYear > 0 {
				yearFrom = int(prof.MeanYear) - 15
				if yearFrom < 1970 {
					yearFrom = 1970
				}
			}
			res, err := s.cachedTMDBDiscover(ctx, scraper.TMDBDiscoverParams{
				MediaType:    targetMT,
				WithGenres:   withGenres,
				YearFrom:     yearFrom,
				SortBy:       "popularity.desc",
				VoteAvgGte:   prof.MinRating,
				VoteCountGte: 80,
				Page:         page,
				Lang:         s.primaryLang(),
			})
			if err != nil {
				recordErr(err)
				return
			}
			for _, it := range res.Items {
				addItem(it, 0, "", "")
			}
		}()
	}

	// Channel B: Seed-based /recommendations (fallback /similar if <8 results).
	var usableSeeds []SeedItem
	for _, sd := range prof.Seeds {
		if sd.TMDBID == "" {
			continue
		}
		if tab == "movie" && sd.MediaType != "movie" {
			continue
		}
		if tab == "tv" && sd.MediaType != "tv" {
			continue
		}
		usableSeeds = append(usableSeeds, sd)
	}
	if len(usableSeeds) > 0 {
		maxWeight := usableSeeds[0].Weight
		if maxWeight <= 0 {
			maxWeight = 1
		}
		// Rotate seeds across refresh batches.
		startIdx := 0
		if len(usableSeeds) > 3 {
			startIdx = batch % len(usableSeeds)
		}
		seedCount := minInt(3, len(usableSeeds))
		for i := 0; i < seedCount; i++ {
			sd := usableSeeds[(startIdx+i)%len(usableSeeds)]
			wg.Add(1)
			go func(seed SeedItem) {
				defer wg.Done()
				res, err := s.cachedTMDBRecs(ctx, seed.MediaType, seed.TMDBID, 1)
				if err != nil {
					recordErr(err)
					return
				}
				normW := clampFloat(seed.Weight/maxWeight, 0.25, 1.0)
				seedKey := seed.MediaType + ":" + seed.TMDBID
				for rank, it := range res.Items {
					sc := normW / (1.0 + 0.08*float64(rank))
					addItem(it, sc, seed.Title, seedKey)
				}
				if len(res.Items) < 8 {
					if simRes, sErr := s.cachedTMDBSimilar(ctx, seed.MediaType, seed.TMDBID, 1); sErr == nil {
						for rank, it := range simRes.Items {
							sc := 0.75 * normW / (1.0 + 0.08*float64(rank))
							addItem(it, sc, seed.Title, seedKey)
						}
					}
				}
			}(sd)
		}
	}

	// Channel C: Trending + serendipity exploration.
	wg.Add(1)
	go func() {
		defer wg.Done()
		tMT := tab
		if tMT == "anime" {
			tMT = "all"
		}
		res, err := s.cachedTMDBTrending(ctx, tMT, 1+(batch%3))
		if err != nil {
			recordErr(err)
			return
		}
		for _, it := range res.Items {
			addItem(it, 0, "", "")
		}
	}()

	wg.Wait()

	if len(candMap) == 0 && firstErr != nil {
		return nil, firstErr
	}

	// Convert to slice and batch-enrich local library status.
	candList := make([]*scoredCandidate, 0, len(candMap))
	cards := make([]DiscoverCard, 0, len(candMap))
	for _, c := range candMap {
		// Hard filter already watched from For You.
		if prof.WatchedTMDB[c.Card.MediaType+":"+c.Card.TMDBID] {
			continue
		}
		candList = append(candList, c)
		cards = append(cards, c.Card)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	filtered := make([]*scoredCandidate, 0, len(candList))
	for i := range candList {
		candList[i].Card = cards[i]
		if candList[i].Card.Watched {
			continue
		}
		if hideInLibrary && candList[i].Card.InLibrary {
			continue
		}
		filtered = append(filtered, candList[i])
	}

	// Try cached pool first (0 extra calls on refresh); if excluding seen leaves fewer than 8 items and batch > 0, we already paged above.
	return rankAndDiversify(filtered, prof, exclude, defaultSectionLimit, s.now()), nil
}

func (s *Service) recallTMDBGenreRail(ctx context.Context, scope UserScope, prof *UserProfile, tab, genreSlug string, batch int, exclude map[string]bool, hideInLibrary bool) ([]DiscoverCard, error) {
	animeOnly := tab == "anime"
	targetTypes := targetMediaTypesForTab(tab)
	page := 1 + (batch % 5)

	candMap := make(map[string]*scoredCandidate)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex

	for _, mt := range targetTypes {
		targetMT := mt
		wg.Add(1)
		go func() {
			defer wg.Done()
			withGenres := BuildTMDBWithGenres(targetMT, genreSlug, animeOnly)
			res, err := s.cachedTMDBDiscover(ctx, scraper.TMDBDiscoverParams{
				MediaType:    targetMT,
				WithGenres:   withGenres,
				SortBy:       "popularity.desc",
				VoteAvgGte:   6.5,
				VoteCountGte: 60,
				Page:         page,
				Lang:         s.primaryLang(),
			})
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				return
			}
			mu.Lock()
			for _, it := range res.Items {
				key := fmt.Sprintf("tmdb:%s:%d", it.MediaType, it.ID)
				if _, ok := candMap[key]; !ok {
					candMap[key] = tmdbItemToScored(it, 0, "", "")
				}
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(candMap) == 0 && firstErr != nil {
		return nil, firstErr
	}

	candList := make([]*scoredCandidate, 0, len(candMap))
	cards := make([]DiscoverCard, 0, len(candMap))
	for _, c := range candMap {
		candList = append(candList, c)
		cards = append(cards, c.Card)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	filtered := make([]*scoredCandidate, 0, len(candList))
	for i := range candList {
		candList[i].Card = cards[i]
		if hideInLibrary && candList[i].Card.InLibrary {
			continue
		}
		filtered = append(filtered, candList[i])
	}
	return rankAndDiversify(filtered, prof, exclude, defaultSectionLimit, s.now()), nil
}

func (s *Service) recallTMDBTrendingRail(ctx context.Context, scope UserScope, prof *UserProfile, tab string, page int, hideInLibrary bool) ([]DiscoverCard, error) {
	var rawItems []scraper.TMDBMediaItem
	if tab == "anime" {
		// For anime tab, trending uses popular recent animation movies+TV.
		for _, mt := range []string{"tv", "movie"} {
			res, err := s.cachedTMDBDiscover(ctx, scraper.TMDBDiscoverParams{
				MediaType:    mt,
				WithGenres:   strconv.Itoa(tmdbAnimationGenreID),
				SortBy:       "popularity.desc",
				VoteCountGte: 30,
				Page:         page,
				Lang:         s.primaryLang(),
			})
			if err == nil {
				rawItems = append(rawItems, res.Items...)
			}
		}
		sort.SliceStable(rawItems, func(i, j int) bool { return rawItems[i].Popularity > rawItems[j].Popularity })
	} else {
		res, err := s.cachedTMDBTrending(ctx, tab, page)
		if err != nil {
			return nil, err
		}
		rawItems = res.Items
	}

	cards := make([]DiscoverCard, 0, len(rawItems))
	seen := make(map[string]bool)
	for _, it := range rawItems {
		c := tmdbItemToCard(it)
		if seen[c.CanonicalKey] || prof.NotInterestedKeys[c.CanonicalKey] {
			continue
		}
		seen[c.CanonicalKey] = true
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	cards = filterHideInLibrary(cards, hideInLibrary)
	if len(cards) > defaultSectionLimit {
		cards = cards[:defaultSectionLimit]
	}
	return cards, nil
}

func (s *Service) recallTMDBTopRatedRail(ctx context.Context, scope UserScope, prof *UserProfile, tab string, page int, hideInLibrary bool) ([]DiscoverCard, error) {
	animeOnly := tab == "anime"
	targetTypes := targetMediaTypesForTab(tab)
	var rawItems []scraper.TMDBMediaItem
	var firstErr error
	for _, mt := range targetTypes {
		minVotes := 400
		if mt == "tv" || animeOnly {
			minVotes = 150
		}
		res, err := s.cachedTMDBDiscover(ctx, scraper.TMDBDiscoverParams{
			MediaType:    mt,
			WithGenres:   BuildTMDBWithGenres(mt, "", animeOnly),
			SortBy:       "vote_average.desc",
			VoteAvgGte:   7.5,
			VoteCountGte: minVotes,
			Page:         page,
			Lang:         s.primaryLang(),
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		rawItems = append(rawItems, res.Items...)
	}
	if len(rawItems) == 0 && firstErr != nil {
		return nil, firstErr
	}
	sort.SliceStable(rawItems, func(i, j int) bool {
		if rawItems[i].VoteAverage == rawItems[j].VoteAverage {
			return rawItems[i].VoteCount > rawItems[j].VoteCount
		}
		return rawItems[i].VoteAverage > rawItems[j].VoteAverage
	})

	cards := make([]DiscoverCard, 0, len(rawItems))
	seen := make(map[string]bool)
	for _, it := range rawItems {
		c := tmdbItemToCard(it)
		if seen[c.CanonicalKey] || prof.NotInterestedKeys[c.CanonicalKey] {
			continue
		}
		seen[c.CanonicalKey] = true
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	cards = filterHideInLibrary(cards, hideInLibrary)
	if len(cards) > defaultSectionLimit {
		cards = cards[:defaultSectionLimit]
	}
	return cards, nil
}

// --- Douban Fallback Home, Refresh & Search ---

func doubanCollectionsForTab(tab string) (hot []struct{ name, mt string }, top []struct{ name, mt string }) {
	switch tab {
	case "movie":
		return []struct{ name, mt string }{{"movie_hot_gaia", "movie"}, {"movie_showing", "movie"}},
			[]struct{ name, mt string }{{"movie_top250", "movie"}}
	case "tv":
		return []struct{ name, mt string }{{"tv_hot", "tv"}, {"tv_american", "tv"}},
			[]struct{ name, mt string }{{"tv_korean", "tv"}, {"tv_japanese", "tv"}}
	case "anime":
		return []struct{ name, mt string }{{"tv_animation", "tv"}},
			[]struct{ name, mt string }{{"tv_animation", "tv"}}
	default:
		return []struct{ name, mt string }{{"movie_hot_gaia", "movie"}, {"tv_hot", "tv"}},
			[]struct{ name, mt string }{{"movie_top250", "movie"}, {"tv_animation", "tv"}}
	}
}

func (s *Service) buildDoubanHomeSections(ctx context.Context, scope UserScope, prof *UserProfile, tab string, hideInLibrary bool) ([]DiscoverSection, error) {
	hotCols, topCols := doubanCollectionsForTab(tab)
	hotItems, err1 := s.collectDoubanItems(ctx, hotCols, 0, 24)
	topItems, err2 := s.collectDoubanItems(ctx, topCols, 0, 24)
	if len(hotItems) == 0 && len(topItems) == 0 {
		if err1 != nil {
			return nil, err1
		}
		if err2 != nil {
			return nil, err2
		}
		return []DiscoverSection{}, nil
	}

	merged := make([]scraper.DoubanChartItem, 0, len(hotItems)+len(topItems))
	merged = append(merged, hotItems...)
	merged = append(merged, topItems...)

	forYou := s.rankDoubanPool(ctx, scope, prof, merged, tab, "", nil, hideInLibrary, true)
	s.recordSectionSeen(scope.UserID, tab, "for_you", forYou)

	sections := make([]DiscoverSection, 0, 5)
	if len(forYou) > 0 {
		sections = append(sections, DiscoverSection{
			ID:          "for_you",
			Kind:        "for_you",
			Title:       "为你推荐",
			Refreshable: true,
			MediaType:   tab,
			Batch:       0,
			Items:       forYou,
		})
	}

	// Dynamic preferred genre rails filtered from Douban pool.
	for _, slug := range s.pickDynamicGenres(prof, tab) {
		gCards := s.rankDoubanPool(ctx, scope, prof, merged, tab, slug, nil, hideInLibrary, false)
		if len(gCards) >= 3 {
			secID := "genre_" + slug
			s.recordSectionSeen(scope.UserID, tab, secID, gCards)
			sections = append(sections, DiscoverSection{
				ID:          secID,
				Kind:        "genre",
				Title:       GenreName(slug) + "精选",
				Refreshable: true,
				MediaType:   tab,
				Genre:       slug,
				Batch:       0,
				ViewMoreParams: &ViewMoreParams{
					MediaType: tab,
					Genre:     slug,
					Sort:      "recommended",
				},
				Items: gCards,
			})
		}
	}

	if len(hotItems) > 0 {
		cards := s.doubanItemsToCards(ctx, scope, prof, hotItems, hideInLibrary)
		if len(cards) > defaultSectionLimit {
			cards = cards[:defaultSectionLimit]
		}
		if len(cards) > 0 {
			sections = append(sections, DiscoverSection{
				ID:          "trending",
				Kind:        "trending",
				Title:       "近期热门",
				Refreshable: false,
				MediaType:   tab,
				Batch:       0,
				ViewMoreParams: &ViewMoreParams{
					MediaType: tab,
					Sort:      "trending",
				},
				Items: cards,
			})
		}
	}

	if len(topItems) > 0 {
		sortedTop := append([]scraper.DoubanChartItem(nil), topItems...)
		sort.SliceStable(sortedTop, func(i, j int) bool { return sortedTop[i].Rating > sortedTop[j].Rating })
		cards := s.doubanItemsToCards(ctx, scope, prof, sortedTop, hideInLibrary)
		if len(cards) > defaultSectionLimit {
			cards = cards[:defaultSectionLimit]
		}
		if len(cards) > 0 {
			sections = append(sections, DiscoverSection{
				ID:          "top_rated",
				Kind:        "top_rated",
				Title:       "高分口碑",
				Refreshable: false,
				MediaType:   tab,
				Batch:       0,
				ViewMoreParams: &ViewMoreParams{
					MediaType: tab,
					Sort:      "rating",
				},
				Items: cards,
			})
		}
	}

	return sections, nil
}

func (s *Service) refreshDoubanSection(ctx context.Context, scope UserScope, prof *UserProfile, sectionID, tab string, batch int, exclude map[string]bool, hideInLibrary bool) ([]DiscoverCard, error) {
	hotCols, topCols := doubanCollectionsForTab(tab)
	start := (batch % 4) * 20
	pool, err := s.collectDoubanItems(ctx, append(hotCols, topCols...), start, 24)
	if len(pool) == 0 && err != nil {
		return nil, err
	}
	genreFilter := ""
	filterWatched := sectionID == "for_you"
	if strings.HasPrefix(sectionID, "genre_") {
		genreFilter = strings.TrimPrefix(sectionID, "genre_")
	}
	return s.rankDoubanPool(ctx, scope, prof, pool, tab, genreFilter, exclude, hideInLibrary, filterWatched), nil
}

func (s *Service) collectDoubanItems(ctx context.Context, cols []struct{ name, mt string }, start, count int) ([]scraper.DoubanChartItem, error) {
	out := make([]scraper.DoubanChartItem, 0, len(cols)*count)
	seen := make(map[string]bool)
	var firstErr error
	for _, col := range cols {
		items, err := s.cachedDoubanCollection(ctx, col.name, col.mt, start, count)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, it := range items {
			k := it.MediaType + ":" + it.ID
			if !seen[k] {
				seen[k] = true
				out = append(out, it)
			}
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (s *Service) rankDoubanPool(ctx context.Context, scope UserScope, prof *UserProfile, items []scraper.DoubanChartItem, tab, genreFilter string, exclude map[string]bool, hideInLibrary, filterWatched bool) []DiscoverCard {
	candList := make([]*scoredCandidate, 0, len(items))
	cards := make([]DiscoverCard, 0, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		if genreFilter != "" && !HasGenreSlug(it.Genres, genreFilter) {
			continue
		}
		if tab == "anime" && len(it.Genres) > 0 && !HasGenreSlug(it.Genres, "animation") {
			// Allow items from tv_animation even if genres list is empty, filter only when explicitly non-animation.
		}
		c := doubanItemToCard(it)
		if seen[c.CanonicalKey] {
			continue
		}
		seen[c.CanonicalKey] = true
		if filterWatched && prof.WatchedDouban[it.MediaType+":"+it.ID] {
			continue
		}
		sc := doubanItemToScored(it, c)
		candList = append(candList, sc)
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	filtered := make([]*scoredCandidate, 0, len(candList))
	for i := range candList {
		candList[i].Card = cards[i]
		if filterWatched && candList[i].Card.Watched {
			continue
		}
		if hideInLibrary && candList[i].Card.InLibrary {
			continue
		}
		filtered = append(filtered, candList[i])
	}
	return rankAndDiversify(filtered, prof, exclude, defaultSectionLimit, s.now())
}

func (s *Service) doubanItemsToCards(ctx context.Context, scope UserScope, prof *UserProfile, items []scraper.DoubanChartItem, hideInLibrary bool) []DiscoverCard {
	cards := make([]DiscoverCard, 0, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		c := doubanItemToCard(it)
		if seen[c.CanonicalKey] || prof.NotInterestedKeys[c.CanonicalKey] {
			continue
		}
		seen[c.CanonicalKey] = true
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	return filterHideInLibrary(cards, hideInLibrary)
}

// --- Search (TMDB + Douban) ---

func (s *Service) searchTMDB(ctx context.Context, scope UserScope, prof *UserProfile, q SearchQuery) (*SearchResponse, error) {
	animeOnly := q.MediaType == "anime"

	// Keyword search mode.
	if q.Q != "" {
		yearExact := 0
		if q.YearFrom > 0 && q.YearFrom == q.YearTo {
			yearExact = q.YearFrom
		}
		res, err := s.cachedTMDBSearch(ctx, q.Q, q.MediaType, yearExact, q.Page)
		if err != nil {
			return nil, err
		}
		cards := make([]DiscoverCard, 0, len(res.Items))
		for _, it := range res.Items {
			if animeOnly && !HasTMDBAnimation(it.GenreIDs) {
				continue
			}
			c := tmdbItemToCard(it)
			if q.Genre != "" && !HasGenreSlug(c.Genres, q.Genre) {
				continue
			}
			if q.YearFrom > 0 && (c.Year == 0 || c.Year < q.YearFrom) {
				continue
			}
			if q.YearTo > 0 && (c.Year == 0 || c.Year > q.YearTo) {
				continue
			}
			cards = append(cards, c)
		}
		s.enrichLocalMatchCards(ctx, scope, cards)
		cards = filterHideInLibrary(cards, q.HideInLibrary)
		totalPages := minInt(res.TotalPages, maxSearchPages)
		if len(cards) == 0 && totalPages == 0 {
			totalPages = 0
		}
		return &SearchResponse{
			Mode:         modeTMDBPrimary,
			Page:         q.Page,
			PageSize:     q.PageSize,
			TotalPages:   totalPages,
			TotalResults: res.TotalResults,
			Items:        cards,
		}, nil
	}

	// Filter / browse mode (no keyword q).
	// Special case: trending with no genre/year filter and not anime -> /trending.
	if q.Sort == "trending" && q.Genre == "" && q.YearFrom == 0 && q.YearTo == 0 && !animeOnly {
		res, err := s.cachedTMDBTrending(ctx, q.MediaType, q.Page)
		if err != nil {
			return nil, err
		}
		cards := make([]DiscoverCard, 0, len(res.Items))
		for _, it := range res.Items {
			cards = append(cards, tmdbItemToCard(it))
		}
		s.enrichLocalMatchCards(ctx, scope, cards)
		cards = filterHideInLibrary(cards, q.HideInLibrary)
		return &SearchResponse{
			Mode:         modeTMDBPrimary,
			Page:         q.Page,
			PageSize:     q.PageSize,
			TotalPages:   minInt(res.TotalPages, maxSearchPages),
			TotalResults: res.TotalResults,
			Items:        cards,
		}, nil
	}

	targetTypes := targetMediaTypesForTab(q.MediaType)
	var allItems []scraper.TMDBMediaItem
	maxTotalPages := 0
	totalResults := 0
	var firstErr error
	todayStr := s.now().Format("2006-01-02")

	for _, mt := range targetTypes {
		sortBy := "popularity.desc"
		voteCountGte := 0
		dateTo := ""
		switch q.Sort {
		case "rating":
			sortBy = "vote_average.desc"
			voteCountGte = 150
			if mt == "tv" || animeOnly || q.Genre != "" {
				voteCountGte = 60
			}
		case "newest":
			if mt == "tv" {
				sortBy = "first_air_date.desc"
			} else {
				sortBy = "primary_release_date.desc"
			}
			voteCountGte = 10
			if q.YearTo == 0 {
				dateTo = todayStr
			}
		case "trending":
			sortBy = "popularity.desc"
		default: // recommended
			sortBy = "popularity.desc"
		}
		res, err := s.cachedTMDBDiscover(ctx, scraper.TMDBDiscoverParams{
			MediaType:    mt,
			WithGenres:   BuildTMDBWithGenres(mt, q.Genre, animeOnly),
			YearFrom:     q.YearFrom,
			YearTo:       q.YearTo,
			DateTo:       dateTo,
			SortBy:       sortBy,
			VoteCountGte: voteCountGte,
			Page:         q.Page,
			Lang:         s.primaryLang(),
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		allItems = append(allItems, res.Items...)
		if res.TotalPages > maxTotalPages {
			maxTotalPages = res.TotalPages
		}
		totalResults += res.TotalResults
	}
	if len(allItems) == 0 && firstErr != nil {
		return nil, firstErr
	}

	// Merge and order combined movie+tv results cleanly.
	switch q.Sort {
	case "rating":
		sort.SliceStable(allItems, func(i, j int) bool {
			if allItems[i].VoteAverage == allItems[j].VoteAverage {
				return allItems[i].VoteCount > allItems[j].VoteCount
			}
			return allItems[i].VoteAverage > allItems[j].VoteAverage
		})
	case "newest":
		sort.SliceStable(allItems, func(i, j int) bool {
			return allItems[i].ReleaseDate > allItems[j].ReleaseDate
		})
	default:
		sort.SliceStable(allItems, func(i, j int) bool {
			return allItems[i].Popularity > allItems[j].Popularity
		})
	}

	cards := make([]DiscoverCard, 0, len(allItems))
	seen := make(map[string]bool)
	for _, it := range allItems {
		c := tmdbItemToCard(it)
		if seen[c.CanonicalKey] {
			continue
		}
		seen[c.CanonicalKey] = true
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	cards = filterHideInLibrary(cards, q.HideInLibrary)
	if len(cards) > q.PageSize {
		cards = cards[:q.PageSize]
	}
	// Light personalization rerank only on recommended sort when user has history and multiple items.
	if q.Sort == "recommended" && prof.HasHistory && len(cards) > 2 {
		cands := make([]*scoredCandidate, 0, len(cards))
		for _, c := range cards {
			sc := &scoredCandidate{Card: c}
			for _, g := range c.Genres {
				if slug := NormalizeGenreSlug(g); slug != "" {
					sc.GenreSlugs = append(sc.GenreSlugs, slug)
				}
			}
			cands = append(cands, sc)
		}
		cards = rankAndDiversify(cands, prof, nil, q.PageSize, s.now())
	}

	return &SearchResponse{
		Mode:         modeTMDBPrimary,
		Page:         q.Page,
		PageSize:     q.PageSize,
		TotalPages:   minInt(maxTotalPages, maxSearchPages),
		TotalResults: totalResults,
		Items:        cards,
	}, nil
}

func (s *Service) searchDouban(ctx context.Context, scope UserScope, prof *UserProfile, q SearchQuery) (*SearchResponse, error) {
	var raw []scraper.DoubanChartItem
	var err error
	if q.Q != "" {
		mt := "movie"
		if q.MediaType == "tv" || q.MediaType == "anime" {
			mt = "tv"
		}
		raw, err = s.cachedDoubanSearch(ctx, q.Q, mt)
		if err != nil {
			return nil, err
		}
	} else {
		hotCols, topCols := doubanCollectionsForTab(q.MediaType)
		cols := hotCols
		if q.Sort == "rating" {
			cols = append(topCols, hotCols...)
		} else {
			cols = append(hotCols, topCols...)
		}
		start := (q.Page - 1) * q.PageSize
		raw, err = s.collectDoubanItems(ctx, cols, start, q.PageSize)
		if err != nil {
			return nil, err
		}
	}

	cards := make([]DiscoverCard, 0, len(raw))
	for _, it := range raw {
		if q.MediaType == "movie" && it.MediaType != "movie" {
			continue
		}
		if q.MediaType == "tv" && it.MediaType != "tv" {
			continue
		}
		c := doubanItemToCard(it)
		if q.Genre != "" && !HasGenreSlug(c.Genres, q.Genre) {
			continue
		}
		if q.YearFrom > 0 && (c.Year == 0 || c.Year < q.YearFrom) {
			continue
		}
		if q.YearTo > 0 && (c.Year == 0 || c.Year > q.YearTo) {
			continue
		}
		cards = append(cards, c)
	}
	s.enrichLocalMatchCards(ctx, scope, cards)
	cards = filterHideInLibrary(cards, q.HideInLibrary)

	switch q.Sort {
	case "rating":
		sort.SliceStable(cards, func(i, j int) bool { return cards[i].Rating > cards[j].Rating })
	case "newest":
		sort.SliceStable(cards, func(i, j int) bool { return cards[i].Year > cards[j].Year })
	}

	totalResults := len(cards)
	totalPages := 1
	if totalResults == 0 {
		totalPages = 0
	}
	if len(cards) > q.PageSize {
		cards = cards[:q.PageSize]
	}

	return &SearchResponse{
		Mode:         modeDoubanOnly,
		Page:         q.Page,
		PageSize:     q.PageSize,
		TotalPages:   totalPages,
		TotalResults: totalResults,
		Items:        cards,
	}, nil
}

// --- Detail Aggregation & Cross-Source Enrichment ---

func (s *Service) fetchTMDBDetail(ctx context.Context, mediaType, id string) (*DiscoverDetail, error) {
	lang := s.primaryLang()
	cacheKey := fmt.Sprintf("tmdb:detail:%s:%s:%s", mediaType, id, lang)
	var raw scraper.TMDBRichDetail
	err := s.cache.GetOrFetch(ctx, cacheKey, "tmdb", "detail", ttlDetail, &raw, func(c context.Context) (any, error) {
		return s.tmdb.FetchRichDetail(c, mediaType, id, lang)
	})
	if err != nil {
		return nil, err
	}

	genres := make([]GenreOpt, 0, len(raw.Genres))
	seenSlug := make(map[string]bool)
	for _, g := range raw.Genres {
		slug := TMDBGenreIDToSlug(mediaType, g.ID)
		if slug == "" {
			slug = NormalizeGenreSlug(g.Name)
		}
		if slug == "" {
			slug = strconv.Itoa(g.ID)
		}
		if seenSlug[slug] {
			continue
		}
		seenSlug[slug] = true
		name := g.Name
		if cn := GenreName(slug); cn != slug {
			name = cn
		}
		genres = append(genres, GenreOpt{ID: slug, Name: name})
	}

	directors := make([]PersonCredit, 0, len(raw.Directors))
	for _, d := range raw.Directors {
		directors = append(directors, PersonCredit{
			Name:      d.Name,
			Role:      d.Job,
			AvatarURL: BuildTMDBProxyURL(d.ProfilePath, "w342"),
		})
	}
	cast := make([]PersonCredit, 0, len(raw.Cast))
	for _, c := range raw.Cast {
		cast = append(cast, PersonCredit{
			Name:      c.Name,
			Character: c.Character,
			Role:      "演员",
			AvatarURL: BuildTMDBProxyURL(c.ProfilePath, "w342"),
		})
	}
	similar := make([]DiscoverCard, 0, len(raw.Similar))
	for _, it := range raw.Similar {
		similar = append(similar, tmdbItemToCard(it))
	}

	detail := &DiscoverDetail{
		CanonicalKey:   fmt.Sprintf("tmdb:%s:%s", mediaType, id),
		Provider:       "tmdb",
		MediaType:      mediaType,
		TMDBID:         id,
		IMDBID:         raw.IMDBID,
		Title:          raw.Title,
		OriginalTitle:  raw.OriginalTitle,
		Year:           raw.Year,
		ReleaseDate:    raw.ReleaseDate,
		RuntimeMinutes: raw.RuntimeMinutes,
		SeasonsCount:   raw.SeasonsCount,
		EpisodesCount:  raw.EpisodesCount,
		OfficialRating: raw.OfficialRating,
		Overview:       raw.Overview,
		Genres:         genres,
		PosterURL:      BuildTMDBProxyURL(raw.PosterPath, "w500"),
		BackdropURL:    BuildTMDBProxyURL(raw.BackdropPath, "w1280"),
		Ratings: DetailRatings{
			TMDB:      raw.VoteAverage,
			TMDBVotes: raw.VoteCount,
		},
		Directors: directors,
		Cast:      cast,
		ExternalURLs: ExternalURLs{
			TMDB: fmt.Sprintf("https://www.themoviedb.org/%s/%s", mediaType, id),
		},
		Similar: similar,
	}
	if raw.IMDBID != "" {
		detail.ExternalURLs.IMDB = "https://www.imdb.com/title/" + raw.IMDBID
	}

	// Best-effort Douban dual-rating enrichment within 2.5s timeout (never fails TMDB response).
	s.enrichDetailWithDouban(ctx, detail)
	return detail, nil
}

func (s *Service) enrichDetailWithDouban(ctx context.Context, detail *DiscoverDetail) {
	if !s.readCfg().EnableDouban || s.douban == nil {
		return
	}
	if rec, ok := s.cache.LookupIDMapByTMDB(ctx, detail.MediaType, detail.TMDBID); ok {
		if rec.Found {
			detail.DoubanID = rec.DoubanID
			detail.Ratings.Douban = rec.DoubanRating
			detail.Ratings.DoubanVotes = rec.DoubanVotes
			detail.ExternalURLs.Douban = "https://movie.douban.com/subject/" + rec.DoubanID + "/"
		}
		return
	}
	if open, _ := s.douban.IsCircuitOpen(); open {
		return
	}

	subCtx, cancel := context.WithTimeout(ctx, crossEnrichTimeout)
	defer cancel()

	query := detail.Title
	if query == "" {
		query = detail.OriginalTitle
	}
	cands, err := s.douban.SearchDiscover(subCtx, query, detail.MediaType, detail.Year)
	if err != nil {
		return
	}
	matchedID := ""
	var matchedRating float64
	var matchedVotes int
	for _, c := range cands {
		if detail.Year > 0 && c.Year > 0 && absInt(c.Year-detail.Year) > 1 {
			continue
		}
		matchedID = c.ID
		matchedRating = c.Rating
		matchedVotes = c.Votes
		break
	}
	if matchedID == "" {
		s.cache.SaveIDMap(ctx, IDMapRecord{
			MediaType: detail.MediaType,
			TMDBID:    detail.TMDBID,
			IMDBID:    detail.IMDBID,
		}, false)
		return
	}

	// Fetch Douban detail for accurate rating/votes/overview if time remains.
	if dRich, dErr := s.douban.FetchRichDetail(subCtx, detail.MediaType, matchedID); dErr == nil && dRich != nil {
		if dRich.Rating > 0 {
			matchedRating = dRich.Rating
		}
		if dRich.Votes > 0 {
			matchedVotes = dRich.Votes
		}
		if strings.TrimSpace(detail.Overview) == "" && strings.TrimSpace(dRich.Overview) != "" {
			detail.Overview = dRich.Overview
		}
	}

	detail.DoubanID = matchedID
	detail.Ratings.Douban = matchedRating
	detail.Ratings.DoubanVotes = matchedVotes
	detail.ExternalURLs.Douban = "https://movie.douban.com/subject/" + matchedID + "/"

	s.cache.SaveIDMap(ctx, IDMapRecord{
		MediaType:    detail.MediaType,
		TMDBID:       detail.TMDBID,
		DoubanID:     matchedID,
		IMDBID:       detail.IMDBID,
		DoubanRating: matchedRating,
		DoubanVotes:  matchedVotes,
		Found:        true,
	}, true)
}

func (s *Service) fetchDoubanDetail(ctx context.Context, mediaType, id string) (*DiscoverDetail, error) {
	cacheKey := fmt.Sprintf("douban:detail:%s:%s", mediaType, id)
	var raw scraper.DoubanRichDetail
	err := s.cache.GetOrFetch(ctx, cacheKey, "douban", "detail", ttlDetail, &raw, func(c context.Context) (any, error) {
		return s.douban.FetchRichDetail(c, mediaType, id)
	})
	if err != nil {
		return nil, err
	}

	genres := make([]GenreOpt, 0, len(raw.Genres))
	seen := make(map[string]bool)
	for _, g := range raw.Genres {
		slug := NormalizeGenreSlug(g)
		if slug == "" {
			slug = strings.TrimSpace(g)
		}
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		genres = append(genres, GenreOpt{ID: slug, Name: GenreName(slug)})
	}
	directors := make([]PersonCredit, 0, len(raw.Directors))
	for _, d := range raw.Directors {
		directors = append(directors, PersonCredit{
			Name:      d.Name,
			Role:      "导演",
			AvatarURL: BuildDoubanProxyURL(d.Thumb),
		})
	}
	cast := make([]PersonCredit, 0, len(raw.Actors))
	for _, a := range raw.Actors {
		cast = append(cast, PersonCredit{
			Name:      a.Name,
			Character: a.Character,
			Role:      "演员",
			AvatarURL: BuildDoubanProxyURL(a.Thumb),
		})
	}

	return &DiscoverDetail{
		CanonicalKey:   fmt.Sprintf("douban:%s:%s", raw.MediaType, raw.ID),
		Provider:       "douban",
		MediaType:      raw.MediaType,
		DoubanID:       raw.ID,
		IMDBID:         raw.IMDBID,
		Title:          raw.Title,
		OriginalTitle:  raw.OriginalTitle,
		Year:           raw.Year,
		ReleaseDate:    raw.ReleaseDate,
		RuntimeMinutes: raw.RuntimeMinutes,
		EpisodesCount:  raw.EpisodesCount,
		Overview:       raw.Overview,
		Genres:         genres,
		PosterURL:      BuildDoubanProxyURL(raw.PosterURL),
		Ratings: DetailRatings{
			Douban:      raw.Rating,
			DoubanVotes: raw.Votes,
		},
		Directors: directors,
		Cast:      cast,
		ExternalURLs: ExternalURLs{
			Douban: "https://movie.douban.com/subject/" + raw.ID + "/",
		},
		Similar: []DiscoverCard{},
	}, nil
}

// --- Batch Local Library Matching (Zero N+1, Respecting UserScope.CanAccessLibrary) ---

type localHit struct {
	itemID        string
	libraryID     string
	libraryName   string
	mediaType     string // "movie" | "tv"
	watched       bool
	isFavorite    bool
	positionTicks int64
	runtimeTicks  int64
}

func (s *Service) enrichLocalMatchCards(ctx context.Context, scope UserScope, cards []DiscoverCard) {
	if s.db == nil || len(cards) == 0 {
		return
	}
	s.enrichFavoriteFlags(ctx, scope.UserID, cards)
	tmdbSet := make(map[string]bool)
	doubanSet := make(map[string]bool)
	for _, c := range cards {
		if c.TMDBID != "" {
			tmdbSet[c.TMDBID] = true
		}
		if c.DoubanID != "" {
			doubanSet[c.DoubanID] = true
		}
	}
	if len(tmdbSet) == 0 && len(doubanSet) == 0 {
		return
	}

	conds := make([]string, 0, 2)
	args := make([]any, 0, len(tmdbSet)+len(doubanSet)+1)
	args = append(args, scope.UserID)
	if len(tmdbSet) > 0 {
		ph := make([]string, 0, len(tmdbSet))
		for id := range tmdbSet {
			ph = append(ph, "?")
			args = append(args, id)
		}
		conds = append(conds, "m.tmdb_id IN ("+strings.Join(ph, ",")+")")
	}
	if len(doubanSet) > 0 {
		ph := make([]string, 0, len(doubanSet))
		for id := range doubanSet {
			ph = append(ph, "?")
			args = append(args, id)
		}
		conds = append(conds, "m.douban_id IN ("+strings.Join(ph, ",")+")")
	}

	query := `
		SELECT m.id, m.library_id, m.type, COALESCE(m.tmdb_id, ''), COALESCE(m.douban_id, ''),
		       COALESCE(u.played, 0), COALESCE(u.position_ticks, 0), m.runtime_ticks,
		       CASE WHEN m.type = 'Series' THEN (
		           SELECT COUNT(1) FROM media_items ep
		           JOIN user_item_data eu ON eu.item_id = ep.id AND eu.user_id = ?
		           WHERE ep.series_id = m.id AND ep.type = 'Episode' AND ep.missing = 0
		             AND (eu.played = 1 OR (ep.runtime_ticks > 0 AND eu.position_ticks * 100 >= ep.runtime_ticks * 15))
		       ) ELSE 0 END AS watched_eps
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE m.missing = 0 AND m.type IN ('Movie', 'Series') AND (` + strings.Join(conds, " OR ") + `)
	`
	fullArgs := append([]any{scope.UserID}, args...)
	rows, err := s.db.QueryContext(ctx, query, fullArgs...)
	if err != nil {
		return
	}
	defer rows.Close()

	byTMDB := make(map[string]localHit)
	byDouban := make(map[string]localHit)
	for rows.Next() {
		var id, libID, mType, tmdbID, doubanID string
		var played, watchedEps int
		var posTicks, rtTicks int64
		if rows.Scan(&id, &libID, &mType, &tmdbID, &doubanID, &played, &posTicks, &rtTicks, &watchedEps) != nil {
			continue
		}
		if !scope.CanAccessLibrary(libID) {
			continue
		}
		mt := "movie"
		if mType == "Series" {
			mt = "tv"
		}
		watched := played != 0 || (mt == "movie" && rtTicks > 0 && float64(posTicks)/float64(rtTicks) >= 0.80) || (mt == "tv" && watchedEps > 0)
		hit := localHit{
			itemID:    id,
			libraryID: libID,
			mediaType: mt,
			watched:   watched,
		}
		if tmdbID != "" {
			byTMDB[mt+":"+tmdbID] = hit
		}
		if doubanID != "" {
			byDouban[mt+":"+doubanID] = hit
		}
	}

	for i := range cards {
		var hit localHit
		var ok bool
		if cards[i].TMDBID != "" {
			hit, ok = byTMDB[cards[i].MediaType+":"+cards[i].TMDBID]
		}
		if !ok && cards[i].DoubanID != "" {
			hit, ok = byDouban[cards[i].MediaType+":"+cards[i].DoubanID]
		}
		if ok {
			cards[i].InLibrary = true
			cards[i].LocalItemID = hit.itemID
			cards[i].LocalLibraryID = hit.libraryID
			cards[i].Watched = hit.watched
		}
	}
}

func (s *Service) lookupLocalDetailMatch(ctx context.Context, scope UserScope, mediaType, tmdbID, doubanID, imdbID string) LocalMatchInfo {
	if s.db == nil || (tmdbID == "" && doubanID == "" && imdbID == "") {
		return LocalMatchInfo{}
	}
	wantType := "Movie"
	if mediaType == "tv" {
		wantType = "Series"
	}
	conds := make([]string, 0, 3)
	args := []any{scope.UserID, scope.UserID, wantType}
	if tmdbID != "" {
		conds = append(conds, "m.tmdb_id = ?")
		args = append(args, tmdbID)
	}
	if doubanID != "" {
		conds = append(conds, "m.douban_id = ?")
		args = append(args, doubanID)
	}
	if imdbID != "" {
		conds = append(conds, "m.imdb_id = ?")
		args = append(args, imdbID)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.library_id, COALESCE(l.name, ''), COALESCE(u.played, 0), COALESCE(u.is_favorite, 0),
		       COALESCE(u.position_ticks, 0), m.runtime_ticks,
		       CASE WHEN m.type = 'Series' THEN (
		           SELECT COUNT(1) FROM media_items ep
		           JOIN user_item_data eu ON eu.item_id = ep.id AND eu.user_id = ?
		           WHERE ep.series_id = m.id AND ep.type = 'Episode' AND ep.missing = 0
		             AND (eu.played = 1 OR (ep.runtime_ticks > 0 AND eu.position_ticks * 100 >= ep.runtime_ticks * 15))
		       ) ELSE 0 END AS watched_eps
		FROM media_items m
		LEFT JOIN libraries l ON l.id = m.library_id
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE m.missing = 0 AND m.type = ? AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY m.created_at DESC
	`, args...)
	if err != nil {
		return LocalMatchInfo{}
	}
	defer rows.Close()

	for rows.Next() {
		var itemID, libID, libName string
		var played, isFav, watchedEps int
		var posTicks, rtTicks int64
		if rows.Scan(&itemID, &libID, &libName, &played, &isFav, &posTicks, &rtTicks, &watchedEps) != nil {
			continue
		}
		if !scope.CanAccessLibrary(libID) {
			continue
		}
		watched := played != 0 || (mediaType == "movie" && rtTicks > 0 && float64(posTicks)/float64(rtTicks) >= 0.80) || (mediaType == "tv" && watchedEps > 0)
		return LocalMatchInfo{
			InLibrary:     true,
			ItemID:        itemID,
			LibraryID:     libID,
			LibraryName:   libName,
			Watched:       watched,
			IsFavorite:    isFav != 0,
			PositionTicks: posTicks,
			RuntimeTicks:  rtTicks,
		}
	}
	return LocalMatchInfo{}
}

// --- Cached Upstream Helpers ---

func (s *Service) cachedTMDBDiscover(ctx context.Context, p scraper.TMDBDiscoverParams) (*scraper.TMDBPagedResult, error) {
	key := fmt.Sprintf("tmdb:discover:%s:g=%s:yf=%d:yt=%d:dt=%s:s=%s:va=%.1f:vc=%d:p=%d:l=%s",
		p.MediaType, p.WithGenres, p.YearFrom, p.YearTo, p.DateTo, p.SortBy, p.VoteAvgGte, p.VoteCountGte, p.Page, p.Lang)
	var out scraper.TMDBPagedResult
	err := s.cache.GetOrFetch(ctx, key, "tmdb", "discover", ttlDiscover, &out, func(c context.Context) (any, error) {
		return s.tmdb.Discover(c, p)
	})
	return &out, err
}

func (s *Service) cachedTMDBTrending(ctx context.Context, mediaType string, page int) (*scraper.TMDBPagedResult, error) {
	lang := s.primaryLang()
	key := fmt.Sprintf("tmdb:trending:%s:week:p=%d:l=%s", mediaType, page, lang)
	var out scraper.TMDBPagedResult
	err := s.cache.GetOrFetch(ctx, key, "tmdb", "trending", ttlTrending, &out, func(c context.Context) (any, error) {
		return s.tmdb.Trending(c, mediaType, "week", page, lang)
	})
	return &out, err
}

func (s *Service) cachedTMDBRecs(ctx context.Context, mediaType, id string, page int) (*scraper.TMDBPagedResult, error) {
	lang := s.primaryLang()
	key := fmt.Sprintf("tmdb:rec:%s:%s:p=%d:l=%s", mediaType, id, page, lang)
	var out scraper.TMDBPagedResult
	err := s.cache.GetOrFetch(ctx, key, "tmdb", "rec", ttlDiscover, &out, func(c context.Context) (any, error) {
		return s.tmdb.Recommendations(c, mediaType, id, page, lang)
	})
	return &out, err
}

func (s *Service) cachedTMDBSimilar(ctx context.Context, mediaType, id string, page int) (*scraper.TMDBPagedResult, error) {
	lang := s.primaryLang()
	key := fmt.Sprintf("tmdb:similar:%s:%s:p=%d:l=%s", mediaType, id, page, lang)
	var out scraper.TMDBPagedResult
	err := s.cache.GetOrFetch(ctx, key, "tmdb", "similar", ttlDiscover, &out, func(c context.Context) (any, error) {
		return s.tmdb.Similar(c, mediaType, id, page, lang)
	})
	return &out, err
}

func (s *Service) cachedTMDBSearch(ctx context.Context, q, mediaType string, year, page int) (*scraper.TMDBPagedResult, error) {
	lang := s.primaryLang()
	key := fmt.Sprintf("tmdb:search:%s:q=%s:y=%d:p=%d:l=%s", mediaType, strings.ToLower(q), year, page, lang)
	var out scraper.TMDBPagedResult
	err := s.cache.GetOrFetch(ctx, key, "tmdb", "search", ttlSearch, &out, func(c context.Context) (any, error) {
		return s.tmdb.SearchDiscover(c, q, mediaType, year, page, lang)
	})
	return &out, err
}

func (s *Service) cachedDoubanCollection(ctx context.Context, collection, defaultMT string, start, count int) ([]scraper.DoubanChartItem, error) {
	key := fmt.Sprintf("douban:chart:%s:s=%d:c=%d", collection, start, count)
	var out []scraper.DoubanChartItem
	err := s.cache.GetOrFetch(ctx, key, "douban", "chart", ttlTrending, &out, func(c context.Context) (any, error) {
		items, _, fErr := s.douban.FetchCollection(c, collection, defaultMT, start, count)
		return items, fErr
	})
	return out, err
}

func (s *Service) cachedDoubanSearch(ctx context.Context, q, mediaType string) ([]scraper.DoubanChartItem, error) {
	key := fmt.Sprintf("douban:search:%s:q=%s", mediaType, strings.ToLower(q))
	var out []scraper.DoubanChartItem
	err := s.cache.GetOrFetch(ctx, key, "douban", "search", ttlSearch, &out, func(c context.Context) (any, error) {
		return s.douban.SearchDiscover(c, q, mediaType, 0)
	})
	return out, err
}

// --- Conversions & Utilities ---

func targetMediaTypesForTab(tab string) []string {
	switch tab {
	case "movie":
		return []string{"movie"}
	case "tv":
		return []string{"tv"}
	case "anime":
		return []string{"tv", "movie"}
	default:
		return []string{"movie", "tv"}
	}
}

func tmdbItemToCard(it scraper.TMDBMediaItem) DiscoverCard {
	idStr := strconv.Itoa(it.ID)
	genres := TMDBGenreIDsToNames(it.MediaType, it.GenreIDs)
	if genres == nil {
		genres = []string{}
	}
	return DiscoverCard{
		CanonicalKey:  fmt.Sprintf("tmdb:%s:%s", it.MediaType, idStr),
		Provider:      "tmdb",
		MediaType:     it.MediaType,
		TMDBID:        idStr,
		Title:         it.Title,
		OriginalTitle: it.OriginalTitle,
		Year:          it.Year,
		ReleaseDate:   it.ReleaseDate,
		Overview:      it.Overview,
		Genres:        genres,
		Rating:        math.Round(it.VoteAverage*10) / 10,
		RatingSource:  "tmdb",
		PosterURL:     BuildTMDBProxyURL(it.PosterPath, "w500"),
		BackdropURL:   BuildTMDBProxyURL(it.BackdropPath, "w780"),
	}
}

func tmdbItemToScored(it scraper.TMDBMediaItem, seedScore float64, seedTitle, seedKey string) *scoredCandidate {
	return &scoredCandidate{
		Card:         tmdbItemToCard(it),
		GenreSlugs:   TMDBGenreIDsToSlugs(it.MediaType, it.GenreIDs),
		VoteCount:    it.VoteCount,
		Popularity:   it.Popularity,
		OriginalLang: it.OriginalLanguage,
		SeedScore:    seedScore,
		SeedCount:    boolToIntCount(seedScore > 0),
		SeedTitle:    seedTitle,
		SeedKey:      seedKey,
	}
}

func doubanItemToCard(it scraper.DoubanChartItem) DiscoverCard {
	genres := make([]string, 0, len(it.Genres))
	seen := make(map[string]bool)
	for _, g := range it.Genres {
		if slug := NormalizeGenreSlug(g); slug != "" {
			if !seen[slug] {
				seen[slug] = true
				genres = append(genres, GenreName(slug))
			}
		} else if trimmed := strings.TrimSpace(g); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			genres = append(genres, trimmed)
		}
	}
	return DiscoverCard{
		CanonicalKey:  fmt.Sprintf("douban:%s:%s", it.MediaType, it.ID),
		Provider:      "douban",
		MediaType:     it.MediaType,
		DoubanID:      it.ID,
		Title:         it.Title,
		OriginalTitle: it.OriginalTitle,
		Year:          it.Year,
		Overview:      it.Overview,
		Genres:        genres,
		Rating:        math.Round(it.Rating*10) / 10,
		RatingSource:  "douban",
		PosterURL:     BuildDoubanProxyURL(it.PosterURL),
	}
}

func doubanItemToScored(it scraper.DoubanChartItem, card DiscoverCard) *scoredCandidate {
	slugs := make([]string, 0, len(it.Genres))
	seen := make(map[string]bool)
	for _, g := range it.Genres {
		if slug := NormalizeGenreSlug(g); slug != "" && !seen[slug] {
			seen[slug] = true
			slugs = append(slugs, slug)
		}
	}
	return &scoredCandidate{
		Card:         card,
		GenreSlugs:   slugs,
		VoteCount:    it.Votes,
		OriginalLang: inferLanguage(it.OriginalTitle, it.Countries),
	}
}

func filterHideInLibrary(cards []DiscoverCard, hide bool) []DiscoverCard {
	if !hide {
		return cards
	}
	out := make([]DiscoverCard, 0, len(cards))
	for _, c := range cards {
		if !c.InLibrary {
			out = append(out, c)
		}
	}
	return out
}

func (s *Service) recordSectionSeen(userID, tab, sectionID string, items []DiscoverCard) {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.CanonicalKey)
	}
	s.cache.RecordSeen(userID, tab+":"+sectionID, keys)
}

func boolToIntCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
