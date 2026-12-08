package discover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ExternalCatalogItem represents a normalized discovery work returned by a v2 CatalogPlugin.
type ExternalCatalogItem struct {
	PluginID      string   `json:"plugin_id"`
	PluginName    string   `json:"plugin_name,omitempty"`
	MediaType     string   `json:"media_type"` // "movie" | "tv"
	TMDBID        string   `json:"tmdb_id,omitempty"`
	IMDBID        string   `json:"imdb_id,omitempty"`
	DoubanID      string   `json:"douban_id,omitempty"`
	BangumiID     string   `json:"bangumi_id,omitempty"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          int      `json:"year,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Rating        float64  `json:"rating,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	BackdropURL   string   `json:"backdrop_url,omitempty"`
}

// ExternalFeedSection represents a discovery feed rail supplied by a running v2 CatalogPlugin.
type ExternalFeedSection struct {
	PluginID   string                `json:"plugin_id"`
	PluginName string                `json:"plugin_name,omitempty"`
	FeedID     string                `json:"feed_id"`
	Title      string                `json:"title"`
	MediaType  string                `json:"media_type,omitempty"` // "all" | "movie" | "tv" | "anime"
	Items      []ExternalCatalogItem `json:"items"`
}

// ExternalCatalogProvider decouples discover from pluginmgr so external v2 CatalogPlugins
// work seamlessly across macOS and Linux.
type ExternalCatalogProvider interface {
	ListPluginFeeds(ctx context.Context) ([]ExternalFeedSection, error)
	SearchPluginCatalog(ctx context.Context, query, mediaType string, page int) ([]ExternalCatalogItem, error)
}

// ExternalCatalogDetailProvider is optionally implemented by an ExternalCatalogProvider
// to resolve full metadata for a single CatalogPlugin work without scanning feeds.
type ExternalCatalogDetailProvider interface {
	GetPluginWorkDetail(ctx context.Context, pluginID, mediaType, externalID string) (*ExternalCatalogItem, error)
}

func normalizeExternalMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "series", "season", "episode":
		return "tv"
	default:
		return "movie"
	}
}

func pluginCardCanonicalKey(it ExternalCatalogItem, mt string) string {
	if id := strings.TrimSpace(it.TMDBID); id != "" {
		return "tmdb:" + mt + ":" + id
	}
	if id := strings.TrimSpace(it.DoubanID); id != "" {
		return "douban:" + mt + ":" + id
	}
	if id := strings.TrimSpace(it.BangumiID); id != "" {
		return "bangumi:" + mt + ":" + id
	}
	if id := strings.ToLower(strings.TrimSpace(it.IMDBID)); id != "" {
		return "imdb:" + mt + ":" + id
	}
	slug := strings.ToLower(strings.TrimSpace(it.Title))
	slug = strings.ReplaceAll(slug, " ", "-")
	if it.Year > 0 {
		return fmt.Sprintf("plugin:%s:%s:%s:%d", strings.TrimSpace(it.PluginID), mt, slug, it.Year)
	}
	return fmt.Sprintf("plugin:%s:%s:%s", strings.TrimSpace(it.PluginID), mt, slug)
}

func externalItemToCard(it ExternalCatalogItem) DiscoverCard {
	mt := normalizeExternalMediaType(it.MediaType)
	pluginID := strings.TrimSpace(it.PluginID)
	providerTag := "plugin:" + pluginID
	if pluginID == "" {
		providerTag = "plugin:external"
	}
	genres := make([]string, 0, len(it.Genres))
	for _, g := range it.Genres {
		if tg := strings.TrimSpace(g); tg != "" {
			genres = append(genres, tg)
		}
	}
	reason := ""
	if strings.TrimSpace(it.PluginName) != "" {
		reason = "来自插件 " + strings.TrimSpace(it.PluginName)
	}
	return DiscoverCard{
		CanonicalKey:  pluginCardCanonicalKey(it, mt),
		Provider:      providerTag,
		MediaType:     mt,
		TMDBID:        strings.TrimSpace(it.TMDBID),
		IMDBID:        strings.ToLower(strings.TrimSpace(it.IMDBID)),
		DoubanID:      strings.TrimSpace(it.DoubanID),
		BangumiID:     strings.TrimSpace(it.BangumiID),
		Title:         strings.TrimSpace(it.Title),
		OriginalTitle: strings.TrimSpace(it.OriginalTitle),
		Year:          it.Year,
		Overview:      strings.TrimSpace(it.Overview),
		Genres:        genres,
		Rating:        it.Rating,
		RatingSource:  providerTag,
		PosterURL:     strings.TrimSpace(it.PosterURL),
		BackdropURL:   strings.TrimSpace(it.BackdropURL),
		Reason:        reason,
	}
}

type canonicalDedupSet struct {
	keys    map[string]bool
	tmdb    map[string]bool
	imdb    map[string]bool
	douban  map[string]bool
	bangumi map[string]bool
}

func newCanonicalDedupSet() *canonicalDedupSet {
	return &canonicalDedupSet{
		keys:    make(map[string]bool),
		tmdb:    make(map[string]bool),
		imdb:    make(map[string]bool),
		douban:  make(map[string]bool),
		bangumi: make(map[string]bool),
	}
}

func (d *canonicalDedupSet) has(c DiscoverCard) bool {
	if c.CanonicalKey != "" && d.keys[c.CanonicalKey] {
		return true
	}
	mt := normalizeExternalMediaType(c.MediaType)
	if c.TMDBID != "" && d.tmdb[mt+":"+c.TMDBID] {
		return true
	}
	if c.IMDBID != "" && d.imdb[mt+":"+strings.ToLower(c.IMDBID)] {
		return true
	}
	if c.DoubanID != "" && d.douban[mt+":"+c.DoubanID] {
		return true
	}
	if c.BangumiID != "" && d.bangumi[mt+":"+c.BangumiID] {
		return true
	}
	return false
}

func (d *canonicalDedupSet) add(c DiscoverCard) {
	if c.CanonicalKey != "" {
		d.keys[c.CanonicalKey] = true
	}
	mt := normalizeExternalMediaType(c.MediaType)
	if c.TMDBID != "" {
		d.tmdb[mt+":"+c.TMDBID] = true
	}
	if c.IMDBID != "" {
		d.imdb[mt+":"+strings.ToLower(c.IMDBID)] = true
	}
	if c.DoubanID != "" {
		d.douban[mt+":"+c.DoubanID] = true
	}
	if c.BangumiID != "" {
		d.bangumi[mt+":"+c.BangumiID] = true
	}
}

func matchesMediaTab(card DiscoverCard, tab string) bool {
	switch tab {
	case "movie":
		return card.MediaType == "movie"
	case "tv":
		return card.MediaType == "tv"
	case "anime":
		return HasGenreSlug(card.Genres, "animation") || card.BangumiID != ""
	default:
		return true
	}
}

func (s *Service) buildPluginFeedSections(ctx context.Context, scope UserScope, prof *UserProfile, tab string, hideInLibrary bool, existing []DiscoverSection) []DiscoverSection {
	ext := s.getExternalCatalog()
	if ext == nil {
		return nil
	}
	feeds, err := ext.ListPluginFeeds(ctx)
	if err != nil || len(feeds) == 0 {
		return nil
	}

	dedup := newCanonicalDedupSet()
	for _, sec := range existing {
		for _, it := range sec.Items {
			dedup.add(it)
		}
	}

	var out []DiscoverSection
	for _, feed := range feeds {
		cards := make([]DiscoverCard, 0, len(feed.Items))
		for _, item := range feed.Items {
			if strings.TrimSpace(item.Title) == "" {
				continue
			}
			card := externalItemToCard(item)
			if !matchesMediaTab(card, tab) {
				continue
			}
			if prof != nil && prof.NotInterestedKeys[card.CanonicalKey] {
				continue
			}
			if dedup.has(card) {
				continue
			}
			cards = append(cards, card)
		}
		if len(cards) == 0 {
			continue
		}
		s.enrichLocalMatchCards(ctx, scope, cards)
		s.enrichFavoriteFlags(ctx, scope.UserID, cards)

		filtered := make([]DiscoverCard, 0, len(cards))
		for _, c := range cards {
			if hideInLibrary && c.InLibrary {
				continue
			}
			if dedup.has(c) {
				continue
			}
			dedup.add(c)
			filtered = append(filtered, c)
		}
		if len(filtered) == 0 {
			continue
		}

		title := strings.TrimSpace(feed.Title)
		if title == "" {
			title = "插件片单"
		}
		if pn := strings.TrimSpace(feed.PluginName); pn != "" && !strings.Contains(title, pn) {
			title = fmt.Sprintf("%s · %s", title, pn)
		}
		feedID := strings.TrimSpace(feed.FeedID)
		if feedID == "" {
			feedID = "default"
		}
		secMT := normalizeMediaTab(feed.MediaType)
		if tab != "all" {
			secMT = tab
		}
		out = append(out, DiscoverSection{
			ID:          fmt.Sprintf("plugin:%s:%s", strings.TrimSpace(feed.PluginID), feedID),
			Kind:        "plugin_feed",
			Title:       title,
			Refreshable: false,
			MediaType:   secMT,
			Batch:       1,
			Items:       filtered,
		})
	}
	return out
}

func (s *Service) mergePluginSearchItems(ctx context.Context, scope UserScope, prof *UserProfile, q SearchQuery, base *SearchResponse) *SearchResponse {
	ext := s.getExternalCatalog()
	if ext == nil || strings.TrimSpace(q.Q) == "" {
		return base
	}
	extItems, err := ext.SearchPluginCatalog(ctx, q.Q, q.MediaType, q.Page)
	if err != nil || len(extItems) == 0 {
		return base
	}

	dedup := newCanonicalDedupSet()
	if base != nil {
		for _, it := range base.Items {
			dedup.add(it)
		}
	}

	candidates := make([]DiscoverCard, 0, len(extItems))
	for _, it := range extItems {
		if strings.TrimSpace(it.Title) == "" {
			continue
		}
		card := externalItemToCard(it)
		if !matchesMediaTab(card, q.MediaType) {
			continue
		}
		if q.Genre != "" && !HasGenreSlug(card.Genres, q.Genre) {
			continue
		}
		if q.YearFrom > 0 && card.Year > 0 && card.Year < q.YearFrom {
			continue
		}
		if q.YearTo > 0 && card.Year > 0 && card.Year > q.YearTo {
			continue
		}
		if prof != nil && prof.NotInterestedKeys[card.CanonicalKey] {
			continue
		}
		if dedup.has(card) {
			continue
		}
		candidates = append(candidates, card)
	}
	if len(candidates) == 0 {
		return base
	}

	s.enrichLocalMatchCards(ctx, scope, candidates)
	s.enrichFavoriteFlags(ctx, scope.UserID, candidates)

	added := make([]DiscoverCard, 0, len(candidates))
	for _, c := range candidates {
		if q.HideInLibrary && c.InLibrary {
			continue
		}
		if dedup.has(c) {
			continue
		}
		dedup.add(c)
		added = append(added, c)
	}
	if len(added) == 0 {
		return base
	}

	if base == nil {
		total := len(added)
		totalPages := 1
		if q.PageSize > 0 {
			totalPages = (total + q.PageSize - 1) / q.PageSize
		}
		return &SearchResponse{
			Mode:         "plugin_catalog",
			Page:         q.Page,
			PageSize:     q.PageSize,
			TotalPages:   totalPages,
			TotalResults: total,
			Items:        added,
		}
	}

	base.Items = append(base.Items, added...)
	base.TotalResults += len(added)
	if base.TotalPages < 1 && base.TotalResults > 0 {
		base.TotalPages = 1
	}
	return base
}

func externalItemMatchesID(it ExternalCatalogItem, mt, targetID string) bool {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(it.TMDBID), targetID) ||
		strings.EqualFold(strings.TrimSpace(it.DoubanID), targetID) ||
		strings.EqualFold(strings.TrimSpace(it.BangumiID), targetID) ||
		strings.EqualFold(strings.TrimSpace(it.IMDBID), targetID) {
		return true
	}
	ckey := pluginCardCanonicalKey(it, mt)
	if strings.EqualFold(ckey, targetID) {
		return true
	}
	parts := strings.Split(ckey, ":")
	if len(parts) >= 4 && parts[0] == "plugin" {
		tail := strings.Join(parts[3:], ":")
		if strings.EqualFold(tail, targetID) {
			return true
		}
	}
	if len(parts) >= 3 && strings.EqualFold(parts[len(parts)-1], targetID) {
		return true
	}
	return false
}

func externalItemToDetail(it ExternalCatalogItem, provider string) *DiscoverDetail {
	mt := normalizeExternalMediaType(it.MediaType)
	ckey := pluginCardCanonicalKey(it, mt)
	genres := make([]GenreOpt, 0, len(it.Genres))
	seen := make(map[string]bool)
	for _, g := range it.Genres {
		slug := NormalizeGenreSlug(g)
		if slug == "" {
			slug = strings.TrimSpace(g)
		}
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		name := strings.TrimSpace(g)
		if cn := GenreName(slug); cn != slug {
			name = cn
		}
		genres = append(genres, GenreOpt{ID: slug, Name: name})
	}
	reason := ""
	if pn := strings.TrimSpace(it.PluginName); pn != "" {
		reason = "来自插件 " + pn
	}
	tmdbID := strings.TrimSpace(it.TMDBID)
	doubanID := strings.TrimSpace(it.DoubanID)
	imdbID := strings.ToLower(strings.TrimSpace(it.IMDBID))

	extURLs := ExternalURLs{}
	if tmdbID != "" {
		extURLs.TMDB = fmt.Sprintf("https://www.themoviedb.org/%s/%s", mt, tmdbID)
	}
	if doubanID != "" {
		extURLs.Douban = "https://movie.douban.com/subject/" + doubanID + "/"
	}
	if imdbID != "" {
		extURLs.IMDB = "https://www.imdb.com/title/" + imdbID
	}

	ratings := DetailRatings{}
	if it.Rating > 0 {
		if doubanID != "" && tmdbID == "" {
			ratings.Douban = it.Rating
		} else {
			ratings.TMDB = it.Rating
		}
	}

	return &DiscoverDetail{
		CanonicalKey:  ckey,
		Provider:      provider,
		MediaType:     mt,
		TMDBID:        tmdbID,
		DoubanID:      doubanID,
		IMDBID:        imdbID,
		Title:         strings.TrimSpace(it.Title),
		OriginalTitle: strings.TrimSpace(it.OriginalTitle),
		Year:          it.Year,
		Overview:      strings.TrimSpace(it.Overview),
		Genres:        genres,
		PosterURL:     strings.TrimSpace(it.PosterURL),
		BackdropURL:   strings.TrimSpace(it.BackdropURL),
		Reason:        reason,
		Ratings:       ratings,
		Directors:     []PersonCredit{},
		Cast:          []PersonCredit{},
		ExternalURLs:  extURLs,
		Similar:       []DiscoverCard{},
	}
}

func (s *Service) fetchPluginDetail(ctx context.Context, scope UserScope, provider, mediaType, id string) (*DiscoverDetail, error) {
	pluginID := strings.TrimPrefix(provider, "plugin:")
	if ext := s.getExternalCatalog(); ext != nil {
		if dp, ok := ext.(ExternalCatalogDetailProvider); ok {
			if item, err := dp.GetPluginWorkDetail(ctx, pluginID, mediaType, id); err == nil && item != nil && strings.TrimSpace(item.Title) != "" {
				if strings.TrimSpace(item.PluginID) == "" {
					item.PluginID = pluginID
				}
				if strings.TrimSpace(item.MediaType) == "" {
					item.MediaType = mediaType
				}
				return externalItemToDetail(*item, provider), nil
			}
		}

		if feeds, err := ext.ListPluginFeeds(ctx); err == nil {
			for _, feed := range feeds {
				if feed.PluginID != "" && !strings.EqualFold(strings.TrimSpace(feed.PluginID), pluginID) {
					continue
				}
				for _, it := range feed.Items {
					if it.PluginID == "" {
						it.PluginID = feed.PluginID
					}
					if it.PluginName == "" {
						it.PluginName = feed.PluginName
					}
					mt := normalizeExternalMediaType(it.MediaType)
					if mt != mediaType {
						continue
					}
					if externalItemMatchesID(it, mt, id) {
						return externalItemToDetail(it, provider), nil
					}
				}
			}
		}

		if items, err := ext.SearchPluginCatalog(ctx, id, mediaType, 1); err == nil {
			for _, it := range items {
				if it.PluginID != "" && !strings.EqualFold(strings.TrimSpace(it.PluginID), pluginID) {
					continue
				}
				mt := normalizeExternalMediaType(it.MediaType)
				if mt != mediaType {
					continue
				}
				if externalItemMatchesID(it, mt, id) {
					if it.PluginID == "" {
						it.PluginID = pluginID
					}
					return externalItemToDetail(it, provider), nil
				}
			}
		}
	}

	// Fallback: check persisted discover_favorites snapshot for this user so saved plugin cards always open.
	if s.db != nil && strings.TrimSpace(scope.UserID) != "" {
		rows, err := s.db.QueryContext(ctx, `
			SELECT canonical_key, media_type, tmdb_id, douban_id,
			       title, original_title, year, release_date, overview, genres_json,
			       rating, poster_url, backdrop_url
			FROM discover_favorites
			WHERE user_id = ? AND provider = ? AND media_type = ?
			ORDER BY updated_at DESC
		`, scope.UserID, provider, mediaType)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var ckey, mt, tmdbID, doubanID, title, origTitle, relDate, overview, genresJSON, posterURL, backdropURL string
				var year int
				var rating float64
				if rows.Scan(&ckey, &mt, &tmdbID, &doubanID, &title, &origTitle, &year, &relDate, &overview, &genresJSON, &rating, &posterURL, &backdropURL) != nil {
					continue
				}
				imdbID, bangumiID := parseCanonicalKeyExtraIDs(ckey)
				cand := ExternalCatalogItem{
					PluginID:      pluginID,
					MediaType:     mt,
					TMDBID:        tmdbID,
					DoubanID:      doubanID,
					IMDBID:        imdbID,
					BangumiID:     bangumiID,
					Title:         title,
					OriginalTitle: origTitle,
					Year:          year,
					Overview:      overview,
					Rating:        rating,
					PosterURL:     posterURL,
					BackdropURL:   backdropURL,
				}
				var gs []string
				_ = json.Unmarshal([]byte(genresJSON), &gs)
				cand.Genres = gs
				if strings.EqualFold(ckey, id) || externalItemMatchesID(cand, mt, id) {
					d := externalItemToDetail(cand, provider)
					d.CanonicalKey = ckey
					d.ReleaseDate = relDate
					return d, nil
				}
			}
		}
	}

	return nil, errors.New("未找到该插件作品详情")
}
