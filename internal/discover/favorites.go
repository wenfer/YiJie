package discover

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"yijie/internal/crypto"
	"yijie/internal/kernel"
)

func sanitizeStoredImageURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/api/v1/discover/image?") {
		return trimmed
	}
	return ""
}

func discoverMediaTypeToWorkKind(mt string) kernel.WorkKind {
	if strings.EqualFold(strings.TrimSpace(mt), "tv") || strings.EqualFold(strings.TrimSpace(mt), "series") {
		return kernel.WorkKindSeries
	}
	return kernel.WorkKindMovie
}

func workKindToDiscoverMediaType(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "series", "season", "episode":
		return "tv"
	default:
		return "movie"
	}
}

func isSupportedDiscoverProvider(provider string) bool {
	return provider == "tmdb" || provider == "douban" ||
		(strings.HasPrefix(provider, "plugin:") && len(strings.TrimPrefix(provider, "plugin:")) > 0)
}

func parseCanonicalKeyExtraIDs(canonicalKey string) (imdbID, bangumiID string) {
	parts := strings.Split(strings.TrimSpace(canonicalKey), ":")
	if len(parts) == 3 {
		prov := strings.ToLower(parts[0])
		id := strings.TrimSpace(parts[2])
		if prov == "imdb" && id != "" {
			return strings.ToLower(id), ""
		}
		if prov == "bangumi" && id != "" {
			return "", id
		}
	}
	return "", ""
}

func parseCanonicalKeyHints(canonicalKey string) (workID, mediaType, tmdbID, doubanID string) {
	key := strings.TrimSpace(canonicalKey)
	if strings.HasPrefix(key, "work:") {
		return strings.TrimPrefix(key, "work:"), "", "", ""
	}
	parts := strings.Split(key, ":")
	if len(parts) == 3 {
		prov := strings.ToLower(parts[0])
		mt := strings.ToLower(parts[1])
		id := strings.TrimSpace(parts[2])
		if prov == "tmdb" && id != "" {
			return "", mt, id, ""
		}
		if prov == "douban" && id != "" {
			return "", mt, "", id
		}
	}
	return "", "", "", ""
}

func (s *Service) clearWorkFavorite(ctx context.Context, userID, canonicalKey, mediaType, tmdbID, doubanID string) {
	wg := s.effectiveWorkGraph()
	if wg == nil || s.db == nil || strings.TrimSpace(userID) == "" {
		return
	}
	if tmdbID == "" && doubanID == "" {
		var dbMT, dbTMDB, dbDouban string
		if s.db.QueryRowContext(ctx,
			`SELECT media_type, tmdb_id, douban_id FROM discover_favorites WHERE user_id = ? AND canonical_key = ?`,
			userID, canonicalKey,
		).Scan(&dbMT, &dbTMDB, &dbDouban) == nil {
			if mediaType == "" {
				mediaType = dbMT
			}
			tmdbID = dbTMDB
			doubanID = dbDouban
		}
	}
	hintWorkID, hintMT, hintTMDB, hintDouban := parseCanonicalKeyHints(canonicalKey)
	if mediaType == "" {
		mediaType = hintMT
	}
	if tmdbID == "" {
		tmdbID = hintTMDB
	}
	if doubanID == "" {
		doubanID = hintDouban
	}

	conds := []string{"local_key = ?"}
	args := []any{"discover:" + canonicalKey}
	if hintWorkID != "" {
		conds = append(conds, "id = ?")
		args = append(args, hintWorkID)
	}
	if tmdbID != "" {
		if mediaType != "" {
			conds = append(conds, "(kind = ? AND tmdb_id = ?)")
			args = append(args, string(discoverMediaTypeToWorkKind(mediaType)), tmdbID)
		} else {
			conds = append(conds, "tmdb_id = ?")
			args = append(args, tmdbID)
		}
	}
	if doubanID != "" {
		if mediaType != "" {
			conds = append(conds, "(kind = ? AND douban_id = ?)")
			args = append(args, string(discoverMediaTypeToWorkKind(mediaType)), doubanID)
		} else {
			conds = append(conds, "douban_id = ?")
			args = append(args, doubanID)
		}
	}

	rows, err := s.db.QueryContext(ctx, `SELECT id FROM media_works WHERE `+strings.Join(conds, " OR "), args...)
	if err != nil {
		return
	}
	var workIDs []string
	for rows.Next() {
		var wid string
		if rows.Scan(&wid) == nil && wid != "" {
			workIDs = append(workIDs, wid)
		}
	}
	_ = rows.Close()

	for _, wid := range workIDs {
		st, err := wg.GetUserWorkState(ctx, userID, wid)
		if err != nil || st == nil {
			continue
		}
		if st.IsFavorite {
			st.IsFavorite = false
			_, _ = wg.SetUserWorkState(ctx, *st)
		}
	}
}

// AddFavorite stores or updates a per-user favorite in WorkGraph/user_work_state and discover_favorites snapshot,
// removing any conflicting not_interested feedback.
func (s *Service) AddFavorite(ctx context.Context, userID string, req FavoriteRequest) error {
	if s.db == nil {
		return errors.New("数据库未初始化")
	}
	userID = strings.TrimSpace(userID)
	key := strings.TrimSpace(req.CanonicalKey)
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	title := strings.TrimSpace(req.Title)

	if userID == "" {
		return errors.New("缺少用户信息")
	}
	if key == "" {
		return errors.New("缺少条目标识")
	}
	if !isSupportedDiscoverProvider(provider) {
		return errors.New("不支持的数据源")
	}
	if mt != "movie" && mt != "tv" {
		return errors.New("无效的媒体类型")
	}
	if title == "" {
		return errors.New("缺少影片标题")
	}

	genres := make([]string, 0, len(req.Genres))
	seenG := make(map[string]bool)
	for _, g := range req.Genres {
		tg := strings.TrimSpace(g)
		if tg != "" && !seenG[tg] {
			seenG[tg] = true
			genres = append(genres, tg)
		}
	}
	genresBytes, _ := json.Marshal(genres)

	ratingSource := strings.ToLower(strings.TrimSpace(req.RatingSource))
	if !isSupportedDiscoverProvider(ratingSource) {
		ratingSource = provider
	}

	posterURL := sanitizeStoredImageURL(req.PosterURL)
	backdropURL := sanitizeStoredImageURL(req.BackdropURL)
	tmdbID := strings.TrimSpace(req.TMDBID)
	doubanID := strings.TrimSpace(req.DoubanID)

	now := s.now().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO discover_favorites(
			id, user_id, canonical_key, provider, media_type, tmdb_id, douban_id,
			title, original_title, year, release_date, overview, genres_json,
			rating, rating_source, poster_url, backdrop_url, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, canonical_key) DO UPDATE SET
			provider = excluded.provider,
			media_type = excluded.media_type,
			tmdb_id = CASE WHEN excluded.tmdb_id != '' THEN excluded.tmdb_id ELSE discover_favorites.tmdb_id END,
			douban_id = CASE WHEN excluded.douban_id != '' THEN excluded.douban_id ELSE discover_favorites.douban_id END,
			title = excluded.title,
			original_title = CASE WHEN excluded.original_title != '' THEN excluded.original_title ELSE discover_favorites.original_title END,
			year = CASE WHEN excluded.year > 0 THEN excluded.year ELSE discover_favorites.year END,
			release_date = CASE WHEN excluded.release_date != '' THEN excluded.release_date ELSE discover_favorites.release_date END,
			overview = CASE WHEN excluded.overview != '' THEN excluded.overview ELSE discover_favorites.overview END,
			genres_json = CASE WHEN excluded.genres_json != '[]' THEN excluded.genres_json ELSE discover_favorites.genres_json END,
			rating = CASE WHEN excluded.rating > 0 THEN excluded.rating ELSE discover_favorites.rating END,
			rating_source = excluded.rating_source,
			poster_url = CASE WHEN excluded.poster_url != '' THEN excluded.poster_url ELSE discover_favorites.poster_url END,
			backdrop_url = CASE WHEN excluded.backdrop_url != '' THEN excluded.backdrop_url ELSE discover_favorites.backdrop_url END,
			updated_at = excluded.updated_at
	`,
		crypto.RandomGUID(), userID, key, provider, mt,
		tmdbID, doubanID,
		title, strings.TrimSpace(req.OriginalTitle), req.Year, strings.TrimSpace(req.ReleaseDate),
		strings.TrimSpace(req.Overview), string(genresBytes),
		req.Rating, ratingSource, posterURL, backdropURL,
		now, now,
	)
	if err != nil {
		return err
	}

	// Converge favorite truth onto WorkGraph + user_work_state (preserving existing watch progress).
	if wg := s.effectiveWorkGraph(); wg != nil {
		meta := map[string]any{
			"provider":      provider,
			"rating_source": ratingSource,
		}
		if posterURL != "" {
			meta["poster_url"] = posterURL
		}
		if backdropURL != "" {
			meta["backdrop_url"] = backdropURL
		}
		if ov := strings.TrimSpace(req.Overview); ov != "" {
			meta["overview"] = ov
		}
		if len(genres) > 0 {
			meta["genres"] = genres
		}
		if req.Rating > 0 {
			meta["rating"] = req.Rating
		}
		if rd := strings.TrimSpace(req.ReleaseDate); rd != "" {
			meta["release_date"] = rd
		}
		imdbID, bangumiID := parseCanonicalKeyExtraIDs(key)
		if work, uErr := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
			Kind: discoverMediaTypeToWorkKind(mt),
			CanonicalKeys: kernel.CanonicalKeys{
				TMDB:     tmdbID,
				Douban:   doubanID,
				IMDB:     imdbID,
				Bangumi:  bangumiID,
				LocalKey: "discover:" + key,
			},
			Title:         title,
			OriginalTitle: strings.TrimSpace(req.OriginalTitle),
			Year:          req.Year,
			Metadata:      meta,
		}); uErr == nil && work != nil {
			nextState := kernel.UserWorkState{
				UserID:     userID,
				WorkID:     work.ID,
				IsFavorite: true,
			}
			if prev, pErr := wg.GetUserWorkState(ctx, userID, work.ID); pErr == nil && prev != nil {
				nextState.PositionTicks = prev.PositionTicks
				nextState.Played = prev.Played
				nextState.PlayCount = prev.PlayCount
				nextState.LastPlayedAt = prev.LastPlayedAt
			}
			_, _ = wg.SetUserWorkState(ctx, nextState)
		}
	}

	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM discover_user_feedback
		WHERE user_id = ? AND canonical_key = ? AND action = 'not_interested'
	`, userID, key)

	s.cache.InvalidateUser(userID)
	return nil
}

// RemoveFavorite removes a favorite item by canonical_key for the current user from both discover_favorites and user_work_state.
func (s *Service) RemoveFavorite(ctx context.Context, userID, canonicalKey string) error {
	if s.db == nil {
		return errors.New("数据库未初始化")
	}
	userID = strings.TrimSpace(userID)
	key := strings.TrimSpace(canonicalKey)
	if userID == "" {
		return errors.New("缺少用户信息")
	}
	if key == "" {
		return errors.New("缺少条目标识")
	}
	s.clearWorkFavorite(ctx, userID, key, "", "", "")
	if _, err := s.db.ExecContext(ctx, `DELETE FROM discover_favorites WHERE user_id = ? AND canonical_key = ?`, userID, key); err != nil {
		return err
	}
	s.cache.InvalidateUser(userID)
	return nil
}

// ListFavorites returns paginated unified favorites for scope.UserID (combining discover_favorites snapshots
// and Jellyfin/Web Cinema user_work_state.is_favorite = 1), defaulting to uncollected items only.
func (s *Service) ListFavorites(ctx context.Context, scope UserScope, q FavoritesQuery) (*FavoritesResponse, error) {
	if s.db == nil {
		return nil, errors.New("数据库未初始化")
	}
	tab := normalizeMediaTab(q.MediaType)
	needle := strings.ToLower(strings.TrimSpace(q.Q))
	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = defaultSearchSize
	} else if pageSize > 100 {
		pageSize = 100
	}

	// Query unified user_work_state for this user so Jellyfin/Web Cinema favorites & unfavorites stay in sync.
	unfavTMDB := make(map[string]bool)
	unfavDouban := make(map[string]bool)
	unfavLocalKey := make(map[string]bool)
	type workFavRow struct {
		workID        string
		kind          string
		tmdbID        string
		doubanID      string
		localKey      string
		title         string
		originalTitle string
		year          int
		metaJSON      string
	}
	var workFavs []workFavRow
	if uRows, uErr := s.db.QueryContext(ctx, `
		SELECT w.id, w.kind, w.tmdb_id, w.douban_id, w.local_key, w.title, w.original_title, w.year, w.metadata_json, u.is_favorite
		FROM user_work_state u
		JOIN media_works w ON w.id = u.work_id
		WHERE u.user_id = ? AND w.kind IN ('movie', 'series')
		ORDER BY u.updated_at DESC
	`, scope.UserID); uErr == nil {
		for uRows.Next() {
			var wf workFavRow
			var isFav int
			if uRows.Scan(&wf.workID, &wf.kind, &wf.tmdbID, &wf.doubanID, &wf.localKey, &wf.title, &wf.originalTitle, &wf.year, &wf.metaJSON, &isFav) != nil {
				continue
			}
			mt := workKindToDiscoverMediaType(wf.kind)
			if isFav != 0 {
				workFavs = append(workFavs, wf)
			} else {
				if wf.tmdbID != "" {
					unfavTMDB[mt+":"+wf.tmdbID] = true
				}
				if wf.doubanID != "" {
					unfavDouban[mt+":"+wf.doubanID] = true
				}
				if strings.HasPrefix(wf.localKey, "discover:") {
					unfavLocalKey[strings.TrimPrefix(wf.localKey, "discover:")] = true
				}
			}
		}
		_ = uRows.Close()
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT canonical_key, provider, media_type, tmdb_id, douban_id,
		       title, original_title, year, release_date, overview, genres_json,
		       rating, rating_source, poster_url, backdrop_url
		FROM discover_favorites
		WHERE user_id = ?
		ORDER BY created_at DESC, updated_at DESC
	`, scope.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	allCards := make([]DiscoverCard, 0)
	seenKey := make(map[string]bool)
	seenTMDB := make(map[string]bool)
	seenDouban := make(map[string]bool)

	for rows.Next() {
		var c DiscoverCard
		var genresJSON string
		if err := rows.Scan(
			&c.CanonicalKey, &c.Provider, &c.MediaType, &c.TMDBID, &c.DoubanID,
			&c.Title, &c.OriginalTitle, &c.Year, &c.ReleaseDate, &c.Overview, &genresJSON,
			&c.Rating, &c.RatingSource, &c.PosterURL, &c.BackdropURL,
		); err != nil {
			continue
		}
		// Respect explicit unfavorite written via unified user_work_state (e.g. Jellyfin / Web Cinema).
		if unfavLocalKey[c.CanonicalKey] ||
			(c.TMDBID != "" && unfavTMDB[c.MediaType+":"+c.TMDBID]) ||
			(c.DoubanID != "" && unfavDouban[c.MediaType+":"+c.DoubanID]) {
			continue
		}
		var gs []string
		_ = json.Unmarshal([]byte(genresJSON), &gs)
		if gs == nil {
			gs = []string{}
		}
		c.Genres = gs
		c.PosterURL = sanitizeStoredImageURL(c.PosterURL)
		c.BackdropURL = sanitizeStoredImageURL(c.BackdropURL)
		c.Favorited = true
		allCards = append(allCards, c)
		seenKey[c.CanonicalKey] = true
		if c.TMDBID != "" {
			seenTMDB[c.MediaType+":"+c.TMDBID] = true
		}
		if c.DoubanID != "" {
			seenDouban[c.MediaType+":"+c.DoubanID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Include works favorited from Jellyfin / Web Cinema via user_work_state.is_favorite = 1.
	for _, wf := range workFavs {
		mt := workKindToDiscoverMediaType(wf.kind)
		if (wf.tmdbID != "" && seenTMDB[mt+":"+wf.tmdbID]) ||
			(wf.doubanID != "" && seenDouban[mt+":"+wf.doubanID]) {
			continue
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(wf.metaJSON), &meta)
		ckey := "work:" + wf.workID
		provider := "tmdb"
		if wf.tmdbID != "" {
			ckey = "tmdb:" + mt + ":" + wf.tmdbID
			provider = "tmdb"
		} else if wf.doubanID != "" {
			ckey = "douban:" + mt + ":" + wf.doubanID
			provider = "douban"
		} else if strings.HasPrefix(wf.localKey, "discover:") {
			ckey = strings.TrimPrefix(wf.localKey, "discover:")
			if meta != nil {
				if mp, ok := meta["provider"].(string); ok && isSupportedDiscoverProvider(strings.ToLower(strings.TrimSpace(mp))) {
					provider = strings.ToLower(strings.TrimSpace(mp))
				}
			}
		}
		if seenKey[ckey] {
			continue
		}
		card := DiscoverCard{
			CanonicalKey:  ckey,
			Provider:      provider,
			MediaType:     mt,
			TMDBID:        wf.tmdbID,
			DoubanID:      wf.doubanID,
			Title:         wf.title,
			OriginalTitle: wf.originalTitle,
			Year:          wf.year,
			Genres:        []string{},
			Favorited:     true,
		}
		if meta != nil {
			if v, ok := meta["overview"].(string); ok {
				card.Overview = v
			}
			if v, ok := meta["poster_url"].(string); ok {
				card.PosterURL = sanitizeStoredImageURL(v)
			}
			if v, ok := meta["backdrop_url"].(string); ok {
				card.BackdropURL = sanitizeStoredImageURL(v)
			}
			if v, ok := meta["rating"].(float64); ok {
				card.Rating = v
			}
			if v, ok := meta["rating_source"].(string); ok {
				card.RatingSource = v
			}
			if v, ok := meta["release_date"].(string); ok {
				card.ReleaseDate = v
			}
			if rawG, ok := meta["genres"].([]any); ok {
				for _, item := range rawG {
					if gs, ok := item.(string); ok && strings.TrimSpace(gs) != "" {
						card.Genres = append(card.Genres, strings.TrimSpace(gs))
					}
				}
			}
		}
		allCards = append(allCards, card)
		seenKey[ckey] = true
		if wf.tmdbID != "" {
			seenTMDB[mt+":"+wf.tmdbID] = true
		}
		if wf.doubanID != "" {
			seenDouban[mt+":"+wf.doubanID] = true
		}
	}

	// Real-time local library matching respecting scope.CanAccessLibrary.
	s.enrichLocalMatchCards(ctx, scope, allCards)

	filtered := make([]DiscoverCard, 0, len(allCards))
	for _, c := range allCards {
		if !q.IncludeInLibrary && c.InLibrary {
			continue
		}
		switch tab {
		case "movie":
			if c.MediaType != "movie" {
				continue
			}
		case "tv":
			if c.MediaType != "tv" {
				continue
			}
		case "anime":
			if !HasGenreSlug(c.Genres, "animation") {
				continue
			}
		}
		if needle != "" {
			tMatch := strings.Contains(strings.ToLower(c.Title), needle)
			oMatch := strings.Contains(strings.ToLower(c.OriginalTitle), needle)
			if !tMatch && !oMatch {
				continue
			}
		}
		filtered = append(filtered, c)
	}

	totalResults := len(filtered)
	totalPages := 0
	if totalResults > 0 {
		totalPages = (totalResults + pageSize - 1) / pageSize
	}
	start := (page - 1) * pageSize
	var pageItems []DiscoverCard
	if start >= totalResults {
		pageItems = []DiscoverCard{}
	} else {
		end := start + pageSize
		if end > totalResults {
			end = totalResults
		}
		pageItems = filtered[start:end]
	}

	return &FavoritesResponse{
		Page:         page,
		PageSize:     pageSize,
		TotalPages:   totalPages,
		TotalResults: totalResults,
		Items:        pageItems,
	}, nil
}

func (s *Service) enrichFavoriteFlags(ctx context.Context, userID string, cards []DiscoverCard) {
	if s.db == nil || strings.TrimSpace(userID) == "" || len(cards) == 0 {
		return
	}

	byKey := make(map[string]bool)
	byTMDB := make(map[string]bool)
	byDouban := make(map[string]bool)

	if rows, err := s.db.QueryContext(ctx, `
		SELECT canonical_key, media_type, tmdb_id, douban_id
		FROM discover_favorites
		WHERE user_id = ?
	`, userID); err == nil {
		for rows.Next() {
			var key, mt, tmdbID, doubanID string
			if rows.Scan(&key, &mt, &tmdbID, &doubanID) != nil {
				continue
			}
			if key != "" {
				byKey[key] = true
			}
			if tmdbID != "" {
				byTMDB[mt+":"+tmdbID] = true
			}
			if doubanID != "" {
				byDouban[mt+":"+doubanID] = true
			}
		}
		_ = rows.Close()
	}

	// Merge unified user_work_state favorites (and clear explicitly unfavorited works).
	if wRows, wErr := s.db.QueryContext(ctx, `
		SELECT w.kind, w.tmdb_id, w.douban_id, w.local_key, u.is_favorite
		FROM user_work_state u
		JOIN media_works w ON w.id = u.work_id
		WHERE u.user_id = ? AND w.kind IN ('movie', 'series')
	`, userID); wErr == nil {
		for wRows.Next() {
			var kind, tmdbID, doubanID, localKey string
			var isFav int
			if wRows.Scan(&kind, &tmdbID, &doubanID, &localKey, &isFav) != nil {
				continue
			}
			mt := workKindToDiscoverMediaType(kind)
			fav := isFav != 0
			if tmdbID != "" {
				byTMDB[mt+":"+tmdbID] = fav
			}
			if doubanID != "" {
				byDouban[mt+":"+doubanID] = fav
			}
			if strings.HasPrefix(localKey, "discover:") {
				byKey[strings.TrimPrefix(localKey, "discover:")] = fav
			}
		}
		_ = wRows.Close()
	}

	for i := range cards {
		if byKey[cards[i].CanonicalKey] ||
			(cards[i].TMDBID != "" && byTMDB[cards[i].MediaType+":"+cards[i].TMDBID]) ||
			(cards[i].DoubanID != "" && byDouban[cards[i].MediaType+":"+cards[i].DoubanID]) {
			cards[i].Favorited = true
		}
	}
}

func (s *Service) isFavorited(ctx context.Context, userID, canonicalKey, mediaType, tmdbID, doubanID string) bool {
	if s.db == nil || strings.TrimSpace(userID) == "" {
		return false
	}
	// Check unified user_work_state first when matching work exists.
	workConds := []string{"w.local_key = ?"}
	workArgs := []any{userID, "discover:" + canonicalKey}
	if tmdbID != "" {
		workConds = append(workConds, "(w.kind = ? AND w.tmdb_id = ?)")
		workArgs = append(workArgs, string(discoverMediaTypeToWorkKind(mediaType)), tmdbID)
	}
	if doubanID != "" {
		workConds = append(workConds, "(w.kind = ? AND w.douban_id = ?)")
		workArgs = append(workArgs, string(discoverMediaTypeToWorkKind(mediaType)), doubanID)
	}
	var isFav int
	if err := s.db.QueryRowContext(ctx, `
		SELECT u.is_favorite
		FROM user_work_state u
		JOIN media_works w ON w.id = u.work_id
		WHERE u.user_id = ? AND (`+strings.Join(workConds, " OR ")+`)
		ORDER BY u.updated_at DESC
		LIMIT 1
	`, workArgs...).Scan(&isFav); err == nil {
		return isFav != 0
	}

	conds := []string{"canonical_key = ?"}
	args := []any{userID, canonicalKey}
	if tmdbID != "" {
		conds = append(conds, "(media_type = ? AND tmdb_id = ?)")
		args = append(args, mediaType, tmdbID)
	}
	if doubanID != "" {
		conds = append(conds, "(media_type = ? AND douban_id = ?)")
		args = append(args, mediaType, doubanID)
	}
	var dummy int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM discover_favorites
		WHERE user_id = ? AND (`+strings.Join(conds, " OR ")+`)
		LIMIT 1
	`, args...).Scan(&dummy)
	return err == nil
}
