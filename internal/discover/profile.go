package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	decayHalfLifeDays = 45.0
	decayMinFloor     = 0.15
)

// SeedItem represents a high-engagement watched/favorited item used for seed recall & explainable reasons.
type SeedItem struct {
	LocalItemID string
	MediaType   string // "movie" | "tv"
	TMDBID      string
	DoubanID    string
	Title       string
	Weight      float64
	LastAt      time.Time
}

// UserProfile encapsulates a single user's inferred taste profile, seeds, watched sets, and feedback state.
type UserProfile struct {
	UserID            string
	HasHistory        bool
	Personalized      bool
	PositiveCount     int
	GenreWeights      map[string]float64 // canonical slug -> normalized weight
	TopGenres         []string           // sorted canonical slugs descending
	MeanYear          float64
	StdYear           float64
	LangWeights       map[string]float64 // "zh"|"en"|"ja"|"ko"|"other" -> weight
	PersonWeights     map[string]float64 // person name -> weight
	MinRating         float64
	MovieRatio        float64
	TVRatio           float64
	Seeds             []SeedItem
	WatchedTMDB       map[string]bool // "movie:123" or "tv:456"
	WatchedDouban     map[string]bool
	NotInterestedKeys map[string]bool
	GenrePenalties    map[string]float64 // canonical slug -> soft penalty (positive number subtracted in scoring)
}

type entityAgg struct {
	id            string
	libraryID     string
	mediaType     string // "movie" | "tv"
	title         string
	originalTitle string
	year          int
	rating        float64
	tmdbID        string
	doubanID      string
	genres        []string
	studios       []string
	tags          []string

	// Aggregated user interaction
	isFavorite     bool
	maxPlayCount   int
	playedDirect   bool
	moviePosRatio  float64
	watchedEpCount int
	epProgressSum  float64
	totalEpisodes  int
	lastAt         time.Time
	hasAnyPlayRow  bool
	isBounceOnly   bool
}

func buildUserProfile(ctx context.Context, db *sql.DB, scope UserScope, now time.Time) (*UserProfile, error) {
	prof := &UserProfile{
		UserID:            scope.UserID,
		GenreWeights:      make(map[string]float64),
		LangWeights:       make(map[string]float64),
		PersonWeights:     make(map[string]float64),
		MinRating:         6.2,
		MovieRatio:        0.5,
		TVRatio:           0.5,
		WatchedTMDB:       make(map[string]bool),
		WatchedDouban:     make(map[string]bool),
		NotInterestedKeys: make(map[string]bool),
		GenrePenalties:    make(map[string]float64),
	}
	if db == nil {
		return prof, nil
	}

	// 1. Load user's explicit feedback (strictly scoped by user_id).
	loadUserFeedback(ctx, db, scope.UserID, prof)

	// 2. Load user playback/favorite signals, rolling Episode rows up to parent Series.
	entities := loadUserEntityInteractions(ctx, db, scope)

	// Supplement with active playback_sessions if not yet stopped.
	mergeActivePlaybackSessions(ctx, db, scope, entities)

	// Compute total episode counts for engaged series.
	fillSeriesEpisodeTotals(ctx, db, entities)

	// 3. Score each interacted entity with 45-day half-life decay.
	lambda := math.Ln2 / decayHalfLifeDays
	rawGenres := make(map[string]float64)
	rawLangs := make(map[string]float64)
	var yearSum, yearWeightSum float64
	var yearsList []struct{ y, w float64 }
	var ratingSum, ratingWeightSum float64
	var movieW, tvW float64
	itemWeights := make(map[string]float64)

	for _, ent := range entities {
		// Bounce / accidental open detection: Movie with played=0, pos=0, not favorite, last_played_at set.
		if ent.isBounceOnly && !ent.isFavorite {
			continue
		}

		pEff := 0.0
		if ent.mediaType == "movie" {
			if ent.playedDirect {
				pEff = 1.0
			} else {
				pEff = clampFloat(ent.moviePosRatio, 0, 0.95)
			}
		} else {
			if ent.playedDirect {
				pEff = 1.0
			} else {
				ratio := 0.0
				if ent.totalEpisodes > 0 {
					ratio = ent.epProgressSum / float64(ent.totalEpisodes)
				}
				pEff = math.Min(1.0, math.Max(ratio, 0.25*float64(ent.watchedEpCount)))
			}
		}

		favBonus := 0.0
		if ent.isFavorite {
			favBonus = 0.6
		}
		rewatch := math.Min(math.Max(float64(ent.maxPlayCount-1), 0), 3) * 0.25
		wRaw := 1.0*pEff + favBonus + rewatch
		if wRaw <= 0.05 {
			continue
		}

		// Record watched status for filtering from For You.
		isWatched := ent.playedDirect || (ent.mediaType == "movie" && ent.moviePosRatio >= 0.80) || (ent.mediaType == "tv" && ent.watchedEpCount >= 1)
		if isWatched {
			if ent.tmdbID != "" {
				prof.WatchedTMDB[ent.mediaType+":"+ent.tmdbID] = true
			}
			if ent.doubanID != "" {
				prof.WatchedDouban[ent.mediaType+":"+ent.doubanID] = true
			}
		}

		ageDays := 0.0
		if !ent.lastAt.IsZero() && now.After(ent.lastAt) {
			ageDays = now.Sub(ent.lastAt).Hours() / 24.0
		}
		decay := math.Max(decayMinFloor, math.Exp(-lambda*ageDays))
		w := wRaw * decay

		prof.PositiveCount++
		itemWeights[ent.id] = w
		if ent.mediaType == "tv" {
			tvW += w
		} else {
			movieW += w
		}

		seenSlug := make(map[string]bool)
		for _, g := range ent.genres {
			slug := NormalizeGenreSlug(g)
			if slug != "" && !seenSlug[slug] {
				seenSlug[slug] = true
				rawGenres[slug] += w
			}
		}
		if ent.year >= 1900 && ent.year <= now.Year()+1 {
			yearSum += float64(ent.year) * w
			yearWeightSum += w
			yearsList = append(yearsList, struct{ y, w float64 }{float64(ent.year), w})
		}
		if ent.rating > 0 {
			ratingSum += ent.rating * w
			ratingWeightSum += w
		}
		if lang := inferLanguage(ent.originalTitle, ent.studios); lang != "" {
			rawLangs[lang] += w * 0.5
		}
		if ent.tmdbID != "" || ent.doubanID != "" {
			prof.Seeds = append(prof.Seeds, SeedItem{
				LocalItemID: ent.id,
				MediaType:   ent.mediaType,
				TMDBID:      ent.tmdbID,
				DoubanID:    ent.doubanID,
				Title:       ent.title,
				Weight:      w,
				LastAt:      ent.lastAt,
			})
		}
	}

	// 4. Populate person weights from item_persons JOIN persons for engaged items.
	if len(itemWeights) > 0 {
		loadPersonWeights(ctx, db, itemWeights, prof)
	}

	// 4b. Fold user's liked Discover favorites into positive taste signals (do NOT mark as watched).
	loadUserFavoritesProfileSignals(ctx, db, scope.UserID, now, lambda, prof, rawGenres, rawLangs, &yearSum, &yearWeightSum, &yearsList, &movieW, &tvW)

	// 5. Three-level smooth cold start:
	//    - Level 0 (>=3 positives): full personal profile
	//    - Level 1 (1..2 positives): 70% personal + 30% accessible local library top-rated prior
	//    - Level 2 (0 positives): 100% accessible local library prior (if non-empty) else pure trending/top-rated
	if prof.PositiveCount > 0 {
		prof.HasHistory = true
		prof.Personalized = true
	}
	if prof.PositiveCount < 3 {
		libGenres, libYearSum, libYearW := loadLibraryPrior(ctx, db, scope)
		if len(libGenres) > 0 {
			priorScale := 1.0
			if prof.PositiveCount > 0 {
				// Blend 70% personal / 30% library prior
				personalTotal := 0.0
				for _, v := range rawGenres {
					personalTotal += v
				}
				libTotal := 0.0
				for _, v := range libGenres {
					libTotal += v
				}
				if personalTotal > 0 && libTotal > 0 {
					priorScale = (personalTotal * 0.30 / 0.70) / libTotal
				}
			}
			for slug, v := range libGenres {
				rawGenres[slug] += v * priorScale
			}
			if yearWeightSum == 0 && libYearW > 0 {
				yearSum = libYearSum
				yearWeightSum = libYearW
			}
			prof.Personalized = true
		}
	}

	// Normalize genres (L2) and build sorted TopGenres.
	var normSq float64
	for _, v := range rawGenres {
		normSq += v * v
	}
	if normSq > 0 {
		denom := math.Sqrt(normSq)
		for slug, v := range rawGenres {
			prof.GenreWeights[slug] = v / denom
		}
	}
	type gPair struct {
		slug string
		w    float64
	}
	gList := make([]gPair, 0, len(prof.GenreWeights))
	for s, w := range prof.GenreWeights {
		gList = append(gList, gPair{s, w})
	}
	sort.Slice(gList, func(i, j int) bool {
		if gList[i].w == gList[j].w {
			return gList[i].slug < gList[j].slug
		}
		return gList[i].w > gList[j].w
	})
	for _, gp := range gList {
		prof.TopGenres = append(prof.TopGenres, gp.slug)
	}

	// Normalize language weights.
	langMax := 0.0
	for _, v := range rawLangs {
		if v > langMax {
			langMax = v
		}
	}
	if langMax > 0 {
		for k, v := range rawLangs {
			prof.LangWeights[k] = math.Min(1.0, v/langMax)
		}
	}

	// Year mean & std.
	if yearWeightSum > 0 {
		prof.MeanYear = yearSum / yearWeightSum
		var varSum float64
		for _, item := range yearsList {
			d := item.y - prof.MeanYear
			varSum += item.w * d * d
		}
		if varSum > 0 {
			prof.StdYear = math.Sqrt(varSum / yearWeightSum)
		}
		if prof.StdYear < 8 {
			prof.StdYear = 8
		}
	}

	// Rating preference floor.
	if ratingWeightSum > 0 {
		meanR := ratingSum / ratingWeightSum
		prof.MinRating = clampFloat(meanR-1.2, 5.5, 7.5)
	}

	// Media type mix.
	if movieW+tvW > 0 {
		prof.MovieRatio = movieW / (movieW + tvW)
		prof.TVRatio = tvW / (movieW + tvW)
	}

	// Sort seeds by weight (preferring recent 90 days), keep Top-5.
	cutoff90 := now.Add(-90 * 24 * time.Hour)
	sort.Slice(prof.Seeds, func(i, j int) bool {
		wi := prof.Seeds[i].Weight
		wj := prof.Seeds[j].Weight
		if prof.Seeds[i].LastAt.After(cutoff90) {
			wi *= 1.15
		}
		if prof.Seeds[j].LastAt.After(cutoff90) {
			wj *= 1.15
		}
		if wi == wj {
			return prof.Seeds[i].Title < prof.Seeds[j].Title
		}
		return wi > wj
	})
	if len(prof.Seeds) > 5 {
		prof.Seeds = prof.Seeds[:5]
	}

	return prof, nil
}

func loadUserFavoritesProfileSignals(
	ctx context.Context,
	db *sql.DB,
	userID string,
	now time.Time,
	lambda float64,
	prof *UserProfile,
	rawGenres map[string]float64,
	rawLangs map[string]float64,
	yearSum, yearWeightSum *float64,
	yearsList *[]struct{ y, w float64 },
	movieW, tvW *float64,
) {
	rows, err := db.QueryContext(ctx, `
		SELECT media_type, tmdb_id, douban_id, title, original_title, year, genres_json, updated_at
		FROM discover_favorites
		WHERE user_id = ?
		ORDER BY updated_at DESC
		LIMIT 100
	`, userID)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var mt, tmdbID, doubanID, title, origTitle, genresJSON, updatedAt string
		var year int
		if rows.Scan(&mt, &tmdbID, &doubanID, &title, &origTitle, &year, &genresJSON, &updatedAt) != nil {
			continue
		}
		ts := parseTimestamp(updatedAt)
		ageDays := 0.0
		if !ts.IsZero() && now.After(ts) {
			ageDays = now.Sub(ts).Hours() / 24.0
		}
		w := 0.8 * math.Max(decayMinFloor, math.Exp(-lambda*ageDays))
		prof.PositiveCount++
		if mt == "tv" {
			*tvW += w
		} else {
			*movieW += w
		}

		var gs []string
		_ = json.Unmarshal([]byte(genresJSON), &gs)
		seenSlug := make(map[string]bool)
		for _, g := range gs {
			slug := NormalizeGenreSlug(g)
			if slug != "" && !seenSlug[slug] {
				seenSlug[slug] = true
				rawGenres[slug] += w
			}
		}
		if year >= 1900 && year <= now.Year()+1 {
			*yearSum += float64(year) * w
			*yearWeightSum += w
			*yearsList = append(*yearsList, struct{ y, w float64 }{float64(year), w})
		}
		if lang := inferLanguage(origTitle, nil); lang != "" {
			rawLangs[lang] += w * 0.4
		}
		if tmdbID != "" || doubanID != "" {
			prof.Seeds = append(prof.Seeds, SeedItem{
				MediaType: mt,
				TMDBID:    tmdbID,
				DoubanID:  doubanID,
				Title:     title,
				Weight:    w,
				LastAt:    ts,
			})
		}
	}
}

func loadUserFeedback(ctx context.Context, db *sql.DB, userID string, prof *UserProfile) {
	rows, err := db.QueryContext(ctx, `
		SELECT canonical_key, action, genres_json
		FROM discover_user_feedback
		WHERE user_id = ?
	`, userID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key, action, genresJSON string
		if rows.Scan(&key, &action, &genresJSON) != nil {
			continue
		}
		if action == "not_interested" {
			prof.NotInterestedKeys[key] = true
			var gs []string
			_ = json.Unmarshal([]byte(genresJSON), &gs)
			if len(gs) > 0 {
				if slug := NormalizeGenreSlug(gs[0]); slug != "" {
					prof.GenrePenalties[slug] = math.Min(0.20, prof.GenrePenalties[slug]+0.08)
				}
			}
		}
	}
}

func loadUserEntityInteractions(ctx context.Context, db *sql.DB, scope UserScope) map[string]*entityAgg {
	entities := make(map[string]*entityAgg)
	rows, err := db.QueryContext(ctx, `
		SELECT
			m.id, m.library_id, m.type, m.title, m.original_title, COALESCE(m.year, 0),
			COALESCE(m.community_rating, 0), m.runtime_ticks, m.tmdb_id, COALESCE(m.douban_id, ''),
			m.genres_json, m.studios_json, m.tags_json,
			COALESCE(s.id, ''), COALESCE(s.library_id, ''), COALESCE(s.title, ''), COALESCE(s.original_title, ''),
			COALESCE(s.year, 0), COALESCE(s.community_rating, 0), COALESCE(s.tmdb_id, ''), COALESCE(s.douban_id, ''),
			COALESCE(s.genres_json, '[]'), COALESCE(s.studios_json, '[]'), COALESCE(s.tags_json, '[]'),
			u.position_ticks, u.played, u.play_count, u.is_favorite, COALESCE(u.last_played_at, ''), u.updated_at
		FROM user_item_data u
		JOIN media_items m ON m.id = u.item_id
		LEFT JOIN media_items s ON s.id = m.series_id AND m.type = 'Episode'
		WHERE u.user_id = ? AND m.missing = 0 AND (s.id IS NULL OR s.missing = 0)
		ORDER BY u.updated_at DESC
		LIMIT 500
	`, scope.UserID)
	if err != nil {
		return entities
	}
	defer rows.Close()

	for rows.Next() {
		var (
			mID, mLib, mType, mTitle, mOrig, mTMDB, mDouban, mGenres, mStudios, mTags string
			sID, sLib, sTitle, sOrig, sTMDB, sDouban, sGenres, sStudios, sTags        string
			mYear, sYear                                                              int
			mRating, sRating                                                          float64
			mRuntime, posTicks                                                        int64
			played, playCount, isFav                                                  int
			lastPlayed, updatedAt                                                     string
		)
		if err := rows.Scan(
			&mID, &mLib, &mType, &mTitle, &mOrig, &mYear,
			&mRating, &mRuntime, &mTMDB, &mDouban,
			&mGenres, &mStudios, &mTags,
			&sID, &sLib, &sTitle, &sOrig,
			&sYear, &sRating, &sTMDB, &sDouban,
			&sGenres, &sStudios, &sTags,
			&posTicks, &played, &playCount, &isFav, &lastPlayed, &updatedAt,
		); err != nil {
			continue
		}

		// Determine canonical entity: Episode rolls up to parent Series.
		entID := mID
		entLib := mLib
		entType := "movie"
		entTitle := mTitle
		entOrig := mOrig
		entYear := mYear
		entRating := mRating
		entTMDB := strings.TrimSpace(mTMDB)
		entDouban := strings.TrimSpace(mDouban)
		entGenresRaw := mGenres
		entStudiosRaw := mStudios
		entTagsRaw := mTags
		isEpisodeRow := false

		switch mType {
		case "Movie", "Video":
			entType = "movie"
		case "Series":
			entType = "tv"
		case "Episode":
			if sID == "" {
				continue
			}
			isEpisodeRow = true
			entID = sID
			entLib = sLib
			entType = "tv"
			entTitle = sTitle
			entOrig = sOrig
			entYear = sYear
			entRating = sRating
			entTMDB = strings.TrimSpace(sTMDB)
			entDouban = strings.TrimSpace(sDouban)
			entGenresRaw = sGenres
			entStudiosRaw = sStudios
			entTagsRaw = sTags
		default:
			continue
		}

		if !scope.CanAccessLibrary(entLib) {
			continue
		}

		agg, ok := entities[entID]
		if !ok {
			var gs, st, tg []string
			_ = json.Unmarshal([]byte(entGenresRaw), &gs)
			_ = json.Unmarshal([]byte(entStudiosRaw), &st)
			_ = json.Unmarshal([]byte(entTagsRaw), &tg)
			agg = &entityAgg{
				id:            entID,
				libraryID:     entLib,
				mediaType:     entType,
				title:         entTitle,
				originalTitle: entOrig,
				year:          entYear,
				rating:        entRating,
				tmdbID:        entTMDB,
				doubanID:      entDouban,
				genres:        gs,
				studios:       st,
				tags:          tg,
				isBounceOnly:  true,
			}
			entities[entID] = agg
		}

		ts := parseTimestamp(lastPlayed)
		if ts.IsZero() {
			ts = parseTimestamp(updatedAt)
		}
		if ts.After(agg.lastAt) {
			agg.lastAt = ts
		}
		if isFav != 0 {
			agg.isFavorite = true
			agg.isBounceOnly = false
		}
		if playCount > agg.maxPlayCount {
			agg.maxPlayCount = playCount
		}

		if isEpisodeRow {
			epRatio := 0.0
			if played != 0 {
				epRatio = 1.0
				agg.watchedEpCount++
				agg.isBounceOnly = false
			} else if mRuntime > 0 && posTicks > 0 {
				epRatio = clampFloat(float64(posTicks)/float64(mRuntime), 0, 0.95)
				if epRatio >= 0.15 {
					agg.watchedEpCount++
					agg.isBounceOnly = false
				}
			}
			agg.epProgressSum += epRatio
			agg.hasAnyPlayRow = true
		} else {
			if played != 0 {
				agg.playedDirect = true
				agg.isBounceOnly = false
			} else if posTicks > 0 {
				agg.isBounceOnly = false
				if mRuntime > 0 {
					ratio := clampFloat(float64(posTicks)/float64(mRuntime), 0, 0.95)
					if ratio > agg.moviePosRatio {
						agg.moviePosRatio = ratio
					}
				} else {
					// Unprobed STRM with saved progress (>30s): assign moderate completion.
					if agg.moviePosRatio < 0.4 {
						agg.moviePosRatio = 0.4
					}
				}
			} else if lastPlayed != "" && played == 0 && posTicks == 0 && isFav == 0 {
				// Bounce row; keep agg.isBounceOnly true unless another signal clears it.
				agg.hasAnyPlayRow = true
			}
		}
	}
	return entities
}

func mergeActivePlaybackSessions(ctx context.Context, db *sql.DB, scope UserScope, entities map[string]*entityAgg) {
	rows, err := db.QueryContext(ctx, `
		SELECT COALESCE(s.id, m.id), COALESCE(s.library_id, m.library_id), m.type, m.runtime_ticks, ps.position_ticks, ps.last_activity_at
		FROM playback_sessions ps
		JOIN media_items m ON m.id = ps.item_id
		LEFT JOIN media_items s ON s.id = m.series_id AND m.type = 'Episode'
		WHERE ps.user_id = ? AND ps.state = 'playing' AND ps.position_ticks > 0 AND m.missing = 0
	`, scope.UserID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var entID, libID, mType, lastAct string
		var runtimeTicks, posTicks int64
		if rows.Scan(&entID, &libID, &mType, &runtimeTicks, &posTicks, &lastAct) != nil {
			continue
		}
		if !scope.CanAccessLibrary(libID) {
			continue
		}
		agg, ok := entities[entID]
		if !ok {
			continue
		}
		agg.isBounceOnly = false
		if ts := parseTimestamp(lastAct); ts.After(agg.lastAt) {
			agg.lastAt = ts
		}
		if runtimeTicks > 0 {
			ratio := clampFloat(float64(posTicks)/float64(runtimeTicks), 0, 0.95)
			if mType == "Episode" && ratio >= 0.15 && agg.watchedEpCount == 0 {
				agg.watchedEpCount = 1
				agg.epProgressSum = math.Max(agg.epProgressSum, ratio)
			} else if ratio > agg.moviePosRatio {
				agg.moviePosRatio = ratio
			}
		}
	}
}

func fillSeriesEpisodeTotals(ctx context.Context, db *sql.DB, entities map[string]*entityAgg) {
	seriesIDs := make([]string, 0)
	for _, ent := range entities {
		if ent.mediaType == "tv" {
			seriesIDs = append(seriesIDs, ent.id)
		}
	}
	if len(seriesIDs) == 0 {
		return
	}
	placeholders := make([]string, len(seriesIDs))
	args := make([]any, len(seriesIDs))
	for i, id := range seriesIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.QueryContext(ctx,
		`SELECT series_id, COUNT(1) FROM media_items WHERE type = 'Episode' AND missing = 0 AND series_id IN (`+strings.Join(placeholders, ",")+`) GROUP BY series_id`,
		args...,
	)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sid string
		var cnt int
		if rows.Scan(&sid, &cnt) == nil {
			if ent, ok := entities[sid]; ok {
				ent.totalEpisodes = cnt
			}
		}
	}
}

func loadPersonWeights(ctx context.Context, db *sql.DB, itemWeights map[string]float64, prof *UserProfile) {
	ids := make([]string, 0, len(itemWeights))
	for id := range itemWeights {
		ids = append(ids, id)
	}
	if len(ids) > 100 {
		sort.Slice(ids, func(i, j int) bool { return itemWeights[ids[i]] > itemWeights[ids[j]] })
		ids = ids[:100]
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.QueryContext(ctx, `
		SELECT ip.item_id, p.name, ip.character_name, ip.role, ip.sort_order
		FROM item_persons ip
		JOIN persons p ON p.id = ip.person_id
		WHERE ip.item_id IN (`+strings.Join(placeholders, ",")+`)
	`, args...)
	if err != nil {
		return
	}
	defer rows.Close()

	raw := make(map[string]float64)
	for rows.Next() {
		var itemID, name, charName, role string
		var order int
		if rows.Scan(&itemID, &name, &charName, &role, &order) != nil {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		baseW := itemWeights[itemID]
		if baseW <= 0 {
			continue
		}
		if order < 0 {
			order = 0
		}
		mult := 1.0 / (1.0 + 0.25*float64(order))
		if strings.EqualFold(role, "Director") || charName == "导演" {
			mult *= 1.5
		}
		raw[name] += baseW * mult
	}
	type pair struct {
		name string
		w    float64
	}
	list := make([]pair, 0, len(raw))
	for n, w := range raw {
		list = append(list, pair{n, w})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].w > list[j].w })
	if len(list) > 20 {
		list = list[:20]
	}
	if len(list) > 0 && list[0].w > 0 {
		maxW := list[0].w
		for _, p := range list {
			prof.PersonWeights[p.name] = p.w / maxW
		}
	}
}

func loadLibraryPrior(ctx context.Context, db *sql.DB, scope UserScope) (map[string]float64, float64, float64) {
	genres := make(map[string]float64)
	var yearSum, yearW float64

	rows, err := db.QueryContext(ctx, `
		SELECT library_id, COALESCE(year, 0), COALESCE(community_rating, 0), genres_json
		FROM media_items
		WHERE missing = 0 AND type IN ('Movie', 'Series') AND genres_json != '[]' AND genres_json != ''
		ORDER BY COALESCE(community_rating, 0) DESC, created_at DESC
		LIMIT 120
	`)
	if err != nil {
		return genres, 0, 0
	}
	defer rows.Close()

	used := 0
	type libRow struct {
		year   int
		rating float64
		genres []string
	}
	highRated := make([]libRow, 0, 50)
	fallback := make([]libRow, 0, 50)
	for rows.Next() && len(highRated) < 50 {
		var libID, genresJSON string
		var year int
		var rating float64
		if rows.Scan(&libID, &year, &rating, &genresJSON) != nil {
			continue
		}
		if !scope.CanAccessLibrary(libID) {
			continue
		}
		var gs []string
		_ = json.Unmarshal([]byte(genresJSON), &gs)
		if len(gs) == 0 {
			continue
		}
		rec := libRow{year: year, rating: rating, genres: gs}
		if rating >= 7.0 {
			highRated = append(highRated, rec)
		} else if len(fallback) < 50 {
			fallback = append(fallback, rec)
		}
	}
	chosen := highRated
	if len(chosen) == 0 {
		chosen = fallback
	}
	for _, rec := range chosen {
		used++
		w := 1.0
		if rec.rating >= 7.0 {
			w = 1.0 + (rec.rating-7.0)*0.25
		}
		seen := make(map[string]bool)
		for _, g := range rec.genres {
			slug := NormalizeGenreSlug(g)
			if slug != "" && !seen[slug] {
				seen[slug] = true
				genres[slug] += w
			}
		}
		if rec.year >= 1900 {
			yearSum += float64(rec.year) * w
			yearW += w
		}
	}
	_ = used
	return genres, yearSum, yearW
}

func inferLanguage(originalTitle string, studios []string) string {
	// First check studios_json (Douban writes country names here).
	for _, s := range studios {
		ls := strings.ToLower(strings.TrimSpace(s))
		switch {
		case strings.Contains(ls, "中国") || strings.Contains(ls, "香港") || strings.Contains(ls, "台湾"):
			return "zh"
		case strings.Contains(ls, "日本"):
			return "ja"
		case strings.Contains(ls, "韩国"):
			return "ko"
		case strings.Contains(ls, "美国") || strings.Contains(ls, "英国"):
			return "en"
		}
	}
	// Fallback to Unicode script distribution of original_title.
	var han, kana, hangul, latin int
	for _, r := range originalTitle {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.In(r, unicode.Hangul):
			hangul++
		case unicode.In(r, unicode.Han):
			han++
		case unicode.In(r, unicode.Latin):
			latin++
		}
	}
	switch {
	case kana > 0:
		return "ja"
	case hangul > 0:
		return "ko"
	case han >= latin && han > 0:
		return "zh"
	case latin > 0:
		return "en"
	default:
		return ""
	}
}

func parseTimestamp(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
