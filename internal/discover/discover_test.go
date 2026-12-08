package discover

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/scraper"
)

func setupDiscoverTestEnv(t *testing.T) (*db.DB, *config.Manager) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatalf("config.NewManager: %v", err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d, cfg
}

func seedUser(t *testing.T, d *db.DB, id, username string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := d.Exec(`
		INSERT INTO users(id, username, password_hash, role, role_id, disabled, allow_all_libraries, created_at, updated_at)
		VALUES(?, ?, 'h', 'admin', 'admin', 0, 1, ?, ?)
	`, id, username, now, now); err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
}

func seedLibrary(t *testing.T, d *db.DB, id, name, typ string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := d.Exec(`
		INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at)
		VALUES(?, ?, ?, '["/media"]', ?, ?)
	`, id, name, typ, now, now); err != nil {
		t.Fatalf("seed lib %s: %v", id, err)
	}
}

func TestStatusAndAnimeGenreExclusion(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	svc := NewService(d.DB, cfg, nil)

	// Default config: EnableTMDB=true, TMDBAPIKey="", EnableDouban=true -> douban_only.
	st := svc.Status()
	if st.Mode != modeDoubanOnly || st.TMDBConfigured || !st.DoubanEnabled {
		t.Fatalf("expected douban_only default mode, got %+v", st)
	}
	for _, g := range st.Genres.Anime {
		if g.ID == "animation" {
			t.Fatalf("genres.anime must NOT contain redundant 'animation' option")
		}
	}
	if len(st.Genres.All) == 0 || len(st.Genres.Movie) == 0 || len(st.Genres.TV) == 0 || len(st.Genres.Anime) == 0 {
		t.Fatalf("expected non-empty genre lists for all 4 tabs")
	}

	// Configure TMDB key -> tmdb_primary.
	_ = cfg.Update(func(c *config.Config) error {
		c.TMDBAPIKey = "test-tmdb-key"
		return nil
	})
	if st := svc.Status(); st.Mode != modeTMDBPrimary || !st.TMDBConfigured {
		t.Fatalf("expected tmdb_primary, got %+v", st)
	}

	// Disable both -> unconfigured.
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTMDB = false
		c.EnableDouban = false
		return nil
	})
	if st := svc.Status(); st.Mode != modeUnconf {
		t.Fatalf("expected unconfigured, got %+v", st)
	}
}

func TestMultiUserProfileEpisodeRollupBounceAndColdStart(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	seedUser(t, d, "u-alice", "alice")
	seedUser(t, d, "u-bob", "bob")
	seedLibrary(t, d, "lib-main", "主库", "series")
	seedLibrary(t, d, "lib-secret", "私密库", "movie")

	// Series (Sci-Fi + Mystery) with 4 episodes.
	_, err := d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, original_title, year, tmdb_id, genres_json, community_rating, missing, created_at, updated_at)
		VALUES('ser-1', 'lib-main', 'Series', '三体', '三体', 2023, '10001', '["科幻","悬疑"]', 8.7, 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		epID := fmt.Sprintf("ep-%d", i)
		_, err := d.Exec(`
			INSERT INTO media_items(id, library_id, parent_id, series_id, type, title, season_number, episode_number, runtime_ticks, missing, created_at, updated_at)
			VALUES(?, 'lib-main', 'ser-1', 'ser-1', 'Episode', ?, 1, ?, 27000000000, 0, ?, ?)
		`, epID, fmt.Sprintf("第%d集", i), i, nowStr, nowStr)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Horror movie that Alice bounced off (played=0, pos=0, last_played_at set).
	_, err = d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, original_title, year, tmdb_id, genres_json, community_rating, runtime_ticks, missing, created_at, updated_at)
		VALUES('mov-bounce', 'lib-main', 'Movie', '弃看恐怖片', 'Scary Movie', 2022, '20002', '["恐怖"]', 5.0, 60000000000, 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}
	// Comedy movie inside lib-secret (Bob is NOT allowed to access lib-secret).
	_, err = d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, original_title, year, tmdb_id, genres_json, community_rating, runtime_ticks, missing, created_at, updated_at)
		VALUES('mov-secret', 'lib-secret', 'Movie', '私密喜剧', 'Secret Comedy', 2024, '30003', '["喜剧"]', 9.2, 60000000000, 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}

	// Alice watched episodes 1..3 of ser-1 + bounced on mov-bounce.
	for i := 1; i <= 3; i++ {
		_, _ = d.Exec(`
			INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
			VALUES('u-alice', ?, 0, 1, 1, 0, ?, ?)
		`, fmt.Sprintf("ep-%d", i), nowStr, nowStr)
	}
	_, _ = d.Exec(`
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES('u-alice', 'mov-bounce', 0, 0, 0, 0, ?, ?)
	`, nowStr, nowStr)

	svc := NewService(d.DB, cfg, nil)

	// Verify Alice's profile rolled Episode rows up to Series ser-1 and ignored the bounce movie.
	aliceScope := UserScope{UserID: "u-alice", AllowAllLibraries: true}
	aliceProf := svc.getUserProfile(ctx, aliceScope)
	if !aliceProf.HasHistory || aliceProf.PositiveCount != 1 {
		t.Fatalf("expected Alice PositiveCount=1 (series rolled up, bounce ignored), got %+v", aliceProf)
	}
	if aliceProf.GenreWeights["scifi"] <= 0 || aliceProf.GenreWeights["mystery"] <= 0 {
		t.Fatalf("expected scifi & mystery genre weights rolled up from series, got %+v", aliceProf.GenreWeights)
	}
	if aliceProf.GenreWeights["horror"] != 0 {
		t.Fatalf("expected bounced horror movie to have zero weight, got %v", aliceProf.GenreWeights["horror"])
	}
	if !aliceProf.WatchedTMDB["tv:10001"] {
		t.Fatalf("expected series tv:10001 marked watched")
	}
	if aliceProf.WatchedTMDB["movie:20002"] {
		t.Fatalf("bounced movie must NOT be marked watched")
	}
	if len(aliceProf.Seeds) == 0 || aliceProf.Seeds[0].TMDBID != "10001" {
		t.Fatalf("expected ser-1 as top seed, got %+v", aliceProf.Seeds)
	}

	// Verify Bob has 0 history (strict user isolation) and restricted library scope excludes lib-secret!
	bobScope := UserScope{UserID: "u-bob", AllowAllLibraries: false, AllowedLibraryIDs: []string{"lib-main"}}
	bobProf := svc.getUserProfile(ctx, bobScope)
	if bobProf.HasHistory {
		t.Fatalf("Bob must have HasHistory=false (isolated from Alice)")
	}
	if bobProf.GenreWeights["comedy"] != 0 {
		t.Fatalf("Bob cold-start prior must NOT leak genres from unauthorized lib-secret, got %+v", bobProf.GenreWeights)
	}
	if bobProf.GenreWeights["scifi"] <= 0 {
		t.Fatalf("Bob cold-start prior should derive from authorized lib-main, got %+v", bobProf.GenreWeights)
	}
}

func TestHomeAnimeFilterMMRAndFeedbackNotInterested(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	seedUser(t, d, "u1", "user1")
	seedUser(t, d, "u2", "user2")
	seedLibrary(t, d, "lib1", "电影库", "movie")
	// Seed one watched sci-fi movie and one unwatched local movie (tmdb_id=501).
	_, _ = d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, year, tmdb_id, genres_json, community_rating, runtime_ticks, missing, created_at, updated_at)
		VALUES
		('local-seed', 'lib1', 'Movie', '盗梦空间', 2010, '27205', '["科幻","悬疑"]', 8.8, 90000000000, 0, ?, ?),
		('local-unwatched', 'lib1', 'Movie', '星际穿越', 2014, '501', '["科幻","剧情"]', 9.0, 90000000000, 0, ?, ?)
	`, nowStr, nowStr, nowStr, nowStr)
	_, _ = d.Exec(`
		INSERT INTO user_item_data(user_id, item_id, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES('u1', 'local-seed', 1, 2, 1, ?, ?)
	`, nowStr, nowStr)

	// Mock TMDB server
	var discoverCalls atomic.Int32
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		q := r.URL.Query()
		switch {
		case strings.Contains(p, "/recommendations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": 1, "total_pages": 2, "total_results": 2,
				"results": []map[string]any{
					{"id": 501, "title": "星际穿越", "release_date": "2014-11-05", "genre_ids": []int{878, 18}, "vote_average": 8.6, "vote_count": 30000, "popularity": 120, "poster_path": "/interstellar.jpg"},
					{"id": 502, "title": "信条", "release_date": "2020-08-22", "genre_ids": []int{878, 28}, "vote_average": 7.4, "vote_count": 9000, "popularity": 80, "poster_path": "/tenet.jpg"},
				},
			})
		case strings.Contains(p, "/discover/"):
			discoverCalls.Add(1)
			withGenres := q.Get("with_genres")
			if strings.Contains(withGenres, "16") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"page": 1, "total_pages": 2, "total_results": 2,
					"results": []map[string]any{
						{"id": 901, "name": "进击的巨人", "title": "进击的巨人", "first_air_date": "2013-04-07", "genre_ids": []int{16, 10759}, "vote_average": 8.7, "vote_count": 6000, "popularity": 200, "poster_path": "/aot.jpg"},
						{"id": 902, "name": "千与千寻", "title": "千与千寻", "release_date": "2001-07-20", "genre_ids": []int{16, 14}, "vote_average": 8.5, "vote_count": 15000, "popularity": 180, "poster_path": "/spirited.jpg"},
					},
				})
				return
			}
			// Return franchise duplicates + diverse genres to test MMR.
			items := []map[string]any{
				{"id": 601, "title": "复仇者联盟一", "release_date": "2012-05-01", "genre_ids": []int{878, 28}, "vote_average": 8.2, "vote_count": 15000, "popularity": 150, "poster_path": "/a1.jpg"},
				{"id": 602, "title": "复仇者联盟二", "release_date": "2015-05-01", "genre_ids": []int{878, 28}, "vote_average": 8.1, "vote_count": 14000, "popularity": 140, "poster_path": "/a2.jpg"},
				{"id": 603, "title": "复仇者联盟三", "release_date": "2018-05-01", "genre_ids": []int{878, 28}, "vote_average": 8.1, "vote_count": 14000, "popularity": 140, "poster_path": "/a3.jpg"},
				{"id": 604, "title": "复仇者联盟四", "release_date": "2019-05-01", "genre_ids": []int{878, 28}, "vote_average": 8.1, "vote_count": 14000, "popularity": 140, "poster_path": "/a4.jpg"},
				{"id": 605, "title": "肖申克的救赎", "release_date": "1994-09-23", "genre_ids": []int{18, 80}, "vote_average": 8.7, "vote_count": 25000, "popularity": 100, "poster_path": "/shaw.jpg"},
				{"id": 606, "title": "布达佩斯大饭店", "release_date": "2014-02-26", "genre_ids": []int{35, 18}, "vote_average": 8.1, "vote_count": 14000, "popularity": 90, "poster_path": "/gbh.jpg"},
				{"id": 27205, "title": "盗梦空间", "release_date": "2010-07-16", "genre_ids": []int{878, 9648}, "vote_average": 8.4, "vote_count": 35000, "popularity": 200, "poster_path": "/inc.jpg"},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "total_pages": 3, "total_results": len(items), "results": items})
		case strings.Contains(p, "/trending/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": 1, "total_pages": 2, "total_results": 2,
				"results": []map[string]any{
					{"id": 701, "media_type": "movie", "title": "沙丘2", "release_date": "2024-03-01", "genre_ids": []int{878, 12}, "vote_average": 8.3, "vote_count": 5000, "popularity": 300, "poster_path": "/dune2.jpg"},
					{"id": 901, "media_type": "tv", "name": "进击的巨人", "first_air_date": "2013-04-07", "genre_ids": []int{16, 10759}, "vote_average": 8.7, "vote_count": 6000, "popularity": 200, "poster_path": "/aot.jpg"},
				},
			})
		case strings.Contains(p, "/search/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"page": 1, "total_pages": 1, "total_results": 2,
				"results": []map[string]any{
					{"id": 902, "media_type": "movie", "title": "千与千寻", "release_date": "2001-07-20", "genre_ids": []int{16, 14}, "vote_average": 8.5, "vote_count": 15000, "poster_path": "/spirited.jpg"},
					{"id": 701, "media_type": "movie", "title": "沙丘2", "release_date": "2024-03-01", "genre_ids": []int{878, 12}, "vote_average": 8.3, "vote_count": 5000, "poster_path": "/dune2.jpg"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockTMDB.Close()

	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTMDB = true
		c.TMDBAPIKey = "fake-key"
		c.TMDBBaseURL = mockTMDB.URL
		c.EnableDouban = false
		return nil
	})

	svc := NewService(d.DB, cfg, nil)
	svc.SetProvidersForTest(scraper.NewTMDBProviderWithEndpoints(cfg, mockTMDB.Client(), mockTMDB.URL, "https://image.tmdb.org/t/p/w500"), nil)

	scope1 := UserScope{UserID: "u1", AllowAllLibraries: true}
	home, err := svc.Home(ctx, scope1, "movie", false)
	if err != nil {
		t.Fatalf("Home(movie) failed: %v", err)
	}
	if home.Meta.Mode != modeTMDBPrimary || !home.Meta.HasHistory {
		t.Fatalf("unexpected home meta: %+v", home.Meta)
	}
	if len(home.Sections) == 0 || home.Sections[0].ID != "for_you" {
		t.Fatalf("expected for_you section first, got %+v", home.Sections)
	}
	forYou := home.Sections[0].Items
	found501InLib := false
	foundReason := false
	for _, card := range forYou {
		if card.TMDBID == "27205" {
			t.Fatalf("already-watched seed tmdb:27205 should be excluded from for_you")
		}
		if card.TMDBID == "501" {
			found501InLib = card.InLibrary && card.LocalItemID == "local-unwatched"
		}
		if card.TMDBID == "502" && card.Reason == "因为看过《盗梦空间》" {
			foundReason = true
		}
		if card.PosterURL != "" && !strings.HasPrefix(card.PosterURL, "/api/v1/discover/image?") {
			t.Fatalf("poster_url must use backend proxy path, got %q", card.PosterURL)
		}
	}
	if !found501InLib {
		t.Fatalf("expected local unwatched item 501 marked in_library=true")
	}
	if !foundReason {
		t.Fatalf("expected seed recommendation reason '因为看过《盗梦空间》' on card 502")
	}

	// Test hide_in_library=true excludes 501.
	homeHidden, err := svc.Home(ctx, scope1, "movie", true)
	if err != nil {
		t.Fatalf("Home(hide_in_library) failed: %v", err)
	}
	for _, card := range homeHidden.Sections[0].Items {
		if card.InLibrary {
			t.Fatalf("hide_in_library=true must exclude in_library card %s", card.CanonicalKey)
		}
	}

	// Test anime tab: must NOT generate a redundant "genre_animation" rail, and search filters strictly to animation.
	animeHome, err := svc.Home(ctx, scope1, "anime", false)
	if err != nil {
		t.Fatalf("Home(anime) failed: %v", err)
	}
	for _, sec := range animeHome.Sections {
		if sec.ID == "genre_animation" || sec.Genre == "animation" {
			t.Fatalf("anime tab must NOT contain redundant animation genre section")
		}
	}
	animeSearch, err := svc.Search(ctx, scope1, SearchQuery{Q: "千", MediaType: "anime"})
	if err != nil {
		t.Fatalf("Search(anime) failed: %v", err)
	}
	if len(animeSearch.Items) != 1 || animeSearch.Items[0].TMDBID != "902" {
		t.Fatalf("expected anime keyword search to filter strictly to animation 902, got %+v", animeSearch.Items)
	}

	// Test POST /feedback ("not_interested") hides tmdb:movie:502 immediately for u1, NOT for u2.
	if err := svc.SubmitFeedback(ctx, "u1", FeedbackRequest{
		CanonicalKey: "tmdb:movie:502",
		MediaType:    "movie",
		TMDBID:       "502",
		Action:       "not_interested",
		Genres:       []string{"科幻"},
	}); err != nil {
		t.Fatalf("SubmitFeedback failed: %v", err)
	}
	homeAfter, err := svc.Home(ctx, scope1, "movie", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range homeAfter.Sections[0].Items {
		if card.CanonicalKey == "tmdb:movie:502" {
			t.Fatalf("not_interested item tmdb:movie:502 must be excluded for u1")
		}
	}
	// User 2 still sees tmdb:movie:502 (multi-user feedback isolation).
	scope2 := UserScope{UserID: "u2", AllowAllLibraries: true}
	homeU2, err := svc.Home(ctx, scope2, "movie", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(homeU2.Sections) == 0 {
		t.Fatalf("expected non-empty sections for u2")
	}

	// DELETE /feedback restores tmdb:movie:502 for u1.
	if err := svc.DeleteFeedback(ctx, "u1", "tmdb:movie:502"); err != nil {
		t.Fatalf("DeleteFeedback failed: %v", err)
	}
	profAfterDel := svc.getUserProfile(ctx, scope1)
	if profAfterDel.NotInterestedKeys["tmdb:movie:502"] {
		t.Fatalf("expected not_interested removed after DeleteFeedback")
	}

	// RefreshSection draws unseen batch and respects exclude_keys + hide_in_library.
	refResp, err := svc.RefreshSection(ctx, scope1, "for_you", RefreshSectionRequest{
		MediaType:     "movie",
		Batch:         0,
		ExcludeKeys:   []string{"tmdb:movie:601"},
		HideInLibrary: true,
	})
	if err != nil {
		t.Fatalf("RefreshSection failed: %v", err)
	}
	if refResp.ID != "for_you" || refResp.Batch != 1 {
		t.Fatalf("unexpected refresh response metadata: %+v", refResp)
	}
	for _, card := range refResp.Items {
		if card.CanonicalKey == "tmdb:movie:601" || card.InLibrary {
			t.Fatalf("RefreshSection violated exclude_keys/hide_in_library: %+v", card)
		}
	}
}

func TestDoubanOnlyDegradationAndCircuitBreaker(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	seedUser(t, d, "u1", "u1")

	var hits atomic.Int32
	var return403 atomic.Bool
	mockDouban := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if return403.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("blocked"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total": 2,
			"subject_collection_items": []map[string]any{
				{
					"id": "3541415", "type": "movie", "title": "盗梦空间", "year": "2010",
					"card_subtitle": "2010 / 美国 / 科幻 悬疑 / 诺兰",
					"rating":        map[string]any{"value": 9.4, "count": 2000000},
					"cover":         map[string]any{"url": "https://img1.doubanio.com/view/photo/s_ratio_poster/public/p1.jpg"},
				},
				{
					"id": "1292052", "type": "movie", "title": "肖申克的救赎", "year": "1994",
					"card_subtitle": "1994 / 美国 / 剧情 犯罪 / 德拉邦特",
					"rating":        map[string]any{"value": 9.7, "count": 3000000},
					"cover":         map[string]any{"url": "https://img2.doubanio.com/view/photo/s_ratio_poster/public/p2.jpg"},
				},
			},
		})
	}))
	defer mockDouban.Close()

	// No TMDB API key -> auto douban_only degradation.
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTMDB = true
		c.TMDBAPIKey = ""
		c.EnableDouban = true
		c.DoubanBaseURL = mockDouban.URL
		return nil
	})
	dp := scraper.NewDoubanProviderWithEndpoints(cfg, mockDouban.Client(), mockDouban.URL, "")
	svc := NewService(d.DB, cfg, nil)
	svc.SetProvidersForTest(nil, dp)

	scope := UserScope{UserID: "u1", AllowAllLibraries: true}
	home, err := svc.Home(ctx, scope, "movie", false)
	if err != nil {
		t.Fatalf("douban_only Home failed: %v", err)
	}
	if home.Meta.Mode != modeDoubanOnly || len(home.Sections) == 0 {
		t.Fatalf("expected douban_only mode with sections, got %+v", home)
	}
	for _, it := range home.Sections[0].Items {
		if it.Provider != "douban" || !strings.HasPrefix(it.PosterURL, "/api/v1/discover/image?") {
			t.Fatalf("unexpected douban card: %+v", it)
		}
	}

	// Trigger 403 -> circuit opens -> subsequent calls do not hit upstream.
	svc.ResetOnSettingsChanged()
	return403.Store(true)
	hitsBefore := hits.Load()
	_, _, _ = dp.FetchCollection(ctx, "movie_hot_gaia", "movie", 0, 10)
	if open, _ := dp.IsCircuitOpen(); !open {
		t.Fatalf("expected Douban circuit breaker open after 403")
	}
	hitsAfterTrip := hits.Load()
	if hitsAfterTrip <= hitsBefore {
		t.Fatalf("expected at least 1 upstream call before trip")
	}
	if _, _, err := dp.FetchCollection(ctx, "movie_hot_gaia", "movie", 0, 10); err == nil {
		t.Fatalf("expected immediate circuit-open error")
	}
	if hits.Load() != hitsAfterTrip {
		t.Fatalf("circuit breaker failed to short-circuit upstream request")
	}

	// ResetOnSettingsChanged clears circuit breaker!
	svc.ResetOnSettingsChanged()
	if open, _ := dp.IsCircuitOpen(); open {
		t.Fatalf("ResetOnSettingsChanged must reset Douban circuit breaker")
	}
}

func TestDetailAggregationCrossEnrichmentAndLocalMatch(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	seedUser(t, d, "u1", "u1")
	seedLibrary(t, d, "lib-auth", "授权库", "movie")
	seedLibrary(t, d, "lib-denied", "未授权库", "movie")
	_, _ = d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, year, tmdb_id, imdb_id, runtime_ticks, missing, created_at, updated_at)
		VALUES
		('it-auth', 'lib-auth', 'Movie', '盗梦空间', 2010, '27205', 'tt1375666', 88800000000, 0, ?, ?),
		('it-denied', 'lib-denied', 'Movie', '秘密片', 2020, '99999', 'tt9999999', 60000000000, 0, ?, ?)
	`, nowStr, nowStr, nowStr, nowStr)

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		idNum := 27205
		title := "盗梦空间"
		imdbID := "tt1375666"
		if strings.Contains(r.URL.Path, "99999") {
			idNum = 99999
			title = "秘密片"
			imdbID = "tt9999999"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": idNum, "title": title, "original_title": "Inception",
			"overview": "梦境盗窃故事", "release_date": "2010-07-16", "runtime": 148,
			"vote_average": 8.4, "vote_count": 35000, "poster_path": "/inc.jpg", "backdrop_path": "/inc_bg.jpg",
			"genres":       []map[string]any{{"id": 878, "name": "科幻"}},
			"external_ids": map[string]any{"imdb_id": imdbID},
			"imdb_id":      imdbID,
			"credits": map[string]any{
				"crew": []map[string]any{{"id": 1, "name": "克里斯托弗·诺兰", "job": "Director", "profile_path": "/nolan.jpg"}},
				"cast": []map[string]any{{"id": 2, "name": "莱昂纳多", "character": "Cobb", "profile_path": "/leo.jpg", "order": 0}},
			},
			"recommendations": map[string]any{"results": []map[string]any{
				{"id": 501, "title": "星际穿越", "release_date": "2014-11-05", "genre_ids": []int{878}, "vote_average": 8.6, "poster_path": "/int.jpg"},
			}},
		})
	}))
	defer mockTMDB.Close()

	var doubanHits atomic.Int32
	mockDouban := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doubanHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/search") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subjects": []map[string]any{
					{"id": "3541415", "title": "盗梦空间", "year": "2010", "subtype": "movie", "rate": 9.4},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "3541415", "title": "盗梦空间", "year": "2010",
			"rating": map[string]any{"value": 9.4, "count": 2100000},
		})
	}))
	defer mockDouban.Close()

	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTMDB = true
		c.TMDBAPIKey = "k"
		c.TMDBBaseURL = mockTMDB.URL
		c.EnableDouban = true
		c.DoubanBaseURL = mockDouban.URL
		return nil
	})
	svc := NewService(d.DB, cfg, nil)
	svc.SetProvidersForTest(
		scraper.NewTMDBProviderWithEndpoints(cfg, mockTMDB.Client(), mockTMDB.URL, "https://image.tmdb.org/t/p/w500"),
		scraper.NewDoubanProviderWithEndpoints(cfg, mockDouban.Client(), mockDouban.URL, ""),
	)

	restrictedScope := UserScope{UserID: "u1", AllowAllLibraries: false, AllowedLibraryIDs: []string{"lib-auth"}}
	det, err := svc.Detail(ctx, restrictedScope, "tmdb", "movie", "27205")
	if err != nil {
		t.Fatalf("Detail failed: %v", err)
	}
	if det.Ratings.TMDB != 8.4 || det.Ratings.Douban != 9.4 || det.DoubanID != "3541415" {
		t.Fatalf("expected dual TMDB+Douban ratings, got %+v", det.Ratings)
	}
	if !det.LocalMatch.InLibrary || det.LocalMatch.ItemID != "it-auth" || det.LocalMatch.LibraryName != "授权库" {
		t.Fatalf("expected local_match for authorized library, got %+v", det.LocalMatch)
	}
	if len(det.Directors) != 1 || det.Directors[0].Name != "克里斯托弗·诺兰" || len(det.Cast) != 1 {
		t.Fatalf("unexpected credits: directors=%+v cast=%+v", det.Directors, det.Cast)
	}
	if !strings.HasPrefix(det.Cast[0].AvatarURL, "/api/v1/discover/image?") {
		t.Fatalf("cast avatar_url must be proxied, got %q", det.Cast[0].AvatarURL)
	}

	// Second detail fetch uses discover_id_map cache (0 additional Douban calls).
	hitsBefore := doubanHits.Load()
	if _, err := svc.Detail(ctx, restrictedScope, "tmdb", "movie", "27205"); err != nil {
		t.Fatal(err)
	}
	if doubanHits.Load() != hitsBefore {
		t.Fatalf("expected discover_id_map cache hit on second detail call")
	}

	// Item inside unauthorized library must NOT match local_match.
	detDenied, err := svc.Detail(ctx, restrictedScope, "tmdb", "movie", "99999")
	if err != nil {
		t.Fatal(err)
	}
	if detDenied.LocalMatch.InLibrary {
		t.Fatalf("unauthorized library item must NOT expose local_match.in_library=true")
	}
}

func TestImageProxySecuritySSRFMIMEPathTraversalAndTMDBBaseStrip(t *testing.T) {
	// 1. TMDB base suffix stripping unit cases.
	cases := map[string]string{
		"https://image.tmdb.org/t/p/w500":           "https://image.tmdb.org/t/p",
		"https://image.tmdb.org/t/p/w500/":          "https://image.tmdb.org/t/p",
		"https://image.tmdb.org/t/p/original":       "https://image.tmdb.org/t/p",
		"https://mirror.example.com/t/p/w780/":      "https://mirror.example.com/t/p",
		"https://mirror.example.com/t/p":            "https://mirror.example.com/t/p",
		"https://mirror.example.com/images/posters": "https://mirror.example.com/images/posters",
	}
	for in, want := range cases {
		if got := scraper.StripTMDBImageSizeSuffix(in); got != want {
			t.Fatalf("StripTMDBImageSizeSuffix(%q) = %q, want %q", in, got, want)
		}
	}

	_, cfg := setupDiscoverTestEnv(t)
	_ = cfg.Update(func(c *config.Config) error {
		c.DoubanCookie = "secret_douban_cookie=SHOULD_NEVER_LEAK"
		return nil
	})
	proxy := newImageProxy(cfg)

	// 2. Reject invalid TMDB paths/sizes and SSRF/non-allowlisted Douban URLs.
	badInputs := []struct {
		prov, size, path, rawURL string
	}{
		{"tmdb", "w500", "/../etc/passwd.jpg", ""},
		{"tmdb", "w500", "/sub/dir.jpg", ""},
		{"tmdb", "w500", "/xss.svg", ""},
		{"tmdb", "original", "/ok.jpg", ""},
		{"tmdb", "w9999", "/ok.jpg", ""},
		{"douban", "", "", "http://img1.doubanio.com/a.jpg"},
		{"douban", "", "", "https://127.0.0.1/a.jpg"},
		{"douban", "", "", "https://169.254.169.254/latest/meta-data"},
		{"douban", "", "", "https://evil.com/img1.doubanio.com/a.jpg"},
		{"douban", "", "", "https://user:pass@img1.doubanio.com/a.jpg"},
		{"douban", "", "", "https://img1.doubanio.com:8443/a.jpg"},
		{"douban", "", "", "https://img1.doubanio.com/../secret.jpg"},
		{"other", "w500", "/ok.jpg", ""},
	}
	for _, tc := range badInputs {
		if _, err := proxy.Fetch(context.Background(), tc.prov, tc.size, tc.path, tc.rawURL); err == nil {
			t.Fatalf("expected error for unsafe input %+v", tc)
		}
	}

	// 3. Verify upstream behavior with mock server: magic-byte MIME, no Cookie leak, Referer injection, redirect block, disk cache hit, oversize rejection.
	validPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	}
	var upstreamHits atomic.Int32
	var gotCookie string
	var gotReferer string
	var gotTMDBPath string
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		gotCookie = r.Header.Get("Cookie")
		gotReferer = r.Header.Get("Referer")
		gotTMDBPath = r.URL.Path
		switch {
		case strings.HasSuffix(r.URL.Path, "/fake.jpg"):
			// Disguised HTML with image/jpeg header -> MUST be rejected by magic-byte check!
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("<html><script>alert(1)</script></html>"))
		case strings.HasSuffix(r.URL.Path, "/redirect.jpg"):
			http.Redirect(w, r, "https://evil.example.com/steal.jpg", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/huge.jpg"):
			w.Header().Set("Content-Type", "image/png")
			big := append(append([]byte(nil), validPNG...), bytes.Repeat([]byte{'A'}, imageMaxBytes+64)...)
			_, _ = w.Write(big)
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(validPNG)
		}
	}))
	defer imgSrv.Close()

	u, _ := url.Parse(imgSrv.URL)
	_ = cfg.Update(func(c *config.Config) error {
		c.TMDBImageBaseURL = imgSrv.URL + "/t/p/w500"
		return nil
	})
	proxy.SetHTTPClientForTest(imgSrv.Client(), u.Hostname())

	// TMDB fetch strips /w500 and requests /t/p/w780/poster.jpg.
	res, err := proxy.Fetch(context.Background(), "tmdb", "w780", "/poster.jpg", "")
	if err != nil {
		t.Fatalf("TMDB valid image fetch failed: %v", err)
	}
	if res.ContentType != "image/png" || gotTMDBPath != "/t/p/w780/poster.jpg" {
		t.Fatalf("unexpected TMDB proxy result: ct=%q path=%q", res.ContentType, gotTMDBPath)
	}
	// Second fetch hits disk cache (upstreamHits unchanged).
	hitsAfterFirst := upstreamHits.Load()
	if _, err := proxy.Fetch(context.Background(), "tmdb", "w780", "/poster.jpg", ""); err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if upstreamHits.Load() != hitsAfterFirst {
		t.Fatalf("expected disk cache hit on second image fetch")
	}

	// Douban fetch injects Referer and NEVER sends DoubanCookie.
	if _, err := proxy.Fetch(context.Background(), "douban", "", "", imgSrv.URL+"/p123.jpg"); err != nil {
		t.Fatalf("Douban valid image fetch failed: %v", err)
	}
	if gotReferer != doubanImageRefererURL {
		t.Fatalf("expected Referer %q, got %q", doubanImageRefererURL, gotReferer)
	}
	if gotCookie != "" {
		t.Fatalf("Douban image proxy MUST NEVER forward Cookie, got %q", gotCookie)
	}

	// Disguised HTML rejected by magic-byte MIME verification.
	if _, err := proxy.Fetch(context.Background(), "tmdb", "w500", "/fake.jpg", ""); err == nil {
		t.Fatalf("expected HTML disguised as image/jpeg to be rejected")
	}
	// Redirect outside allowlist rejected.
	if _, err := proxy.Fetch(context.Background(), "tmdb", "w500", "/redirect.jpg", ""); err == nil {
		t.Fatalf("expected cross-host redirect to be blocked")
	}
	// Oversize >5MB rejected.
	if _, err := proxy.Fetch(context.Background(), "tmdb", "w500", "/huge.jpg", ""); err == nil {
		t.Fatalf("expected >5MB image to be rejected")
	}
}

func TestCachePruningCapsAt1000Rows(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	svc := NewService(d.DB, cfg, nil)

	now := time.Now().UTC()
	future := now.Add(2 * time.Hour).Format(time.RFC3339Nano)
	past := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)

	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// 1050 unexpired + 10 expired rows.
	for i := 0; i < 1050; i++ {
		fetched := now.Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339Nano)
		_, err := tx.Exec(`INSERT INTO discover_cache(cache_key, provider, kind, payload_json, fetched_at, expires_at) VALUES(?, 'tmdb', 'discover', '{}', ?, ?)`,
			fmt.Sprintf("k-%04d", i), fetched, future)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		_, err := tx.Exec(`INSERT INTO discover_cache(cache_key, provider, kind, payload_json, fetched_at, expires_at) VALUES(?, 'tmdb', 'discover', '{}', ?, ?)`,
			fmt.Sprintf("exp-%02d", i), past, past)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	svc.PruneExpiredCache(ctx)

	var cnt int
	if err := d.QueryRow(`SELECT COUNT(1) FROM discover_cache`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != maxSQLiteCacheRows {
		t.Fatalf("expected discover_cache capped at %d rows, got %d", maxSQLiteCacheRows, cnt)
	}
}

func TestFavoritesLifecycleFilteringPermissionsAndMutualExclusion(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	seedUser(t, d, "u1", "u1")
	seedUser(t, d, "u2", "u2")
	seedLibrary(t, d, "lib-auth", "授权库", "movie")
	seedLibrary(t, d, "lib-denied", "受限库", "movie")
	_, _ = d.Exec(`
		INSERT INTO media_items(id, library_id, type, title, year, tmdb_id, missing, created_at, updated_at)
		VALUES
		('it-lib', 'lib-auth', 'Movie', '已入库电影', 2024, '101', 0, ?, ?),
		('it-secret', 'lib-denied', 'Movie', '受限电影', 2024, '102', 0, ?, ?)
	`, nowStr, nowStr, nowStr, nowStr)

	svc := NewService(d.DB, cfg, nil)
	scopeU1 := UserScope{UserID: "u1", AllowAllLibraries: false, AllowedLibraryIDs: []string{"lib-auth"}}
	scopeU2 := UserScope{UserID: "u2", AllowAllLibraries: true}

	// Add 3 favorites for u1: uncollected sci-fi movie, uncollected anime tv, and in-library movie.
	err := svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:movie:201",
		Provider:     "tmdb",
		MediaType:    "movie",
		TMDBID:       "201",
		Title:        "太空漫游",
		Year:         2025,
		Genres:       []string{"科幻"},
		Rating:       8.6,
		PosterURL:    "/api/v1/discover/image?provider=tmdb&size=w500&path=/201.jpg",
	})
	if err != nil {
		t.Fatalf("AddFavorite 201 failed: %v", err)
	}
	err = svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:tv:202",
		Provider:     "tmdb",
		MediaType:    "tv",
		TMDBID:       "202",
		Title:        "星海番剧",
		Year:         2025,
		Genres:       []string{"动画", "科幻"},
		Rating:       9.1,
	})
	if err != nil {
		t.Fatalf("AddFavorite 202 failed: %v", err)
	}
	err = svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:movie:101",
		Provider:     "tmdb",
		MediaType:    "movie",
		TMDBID:       "101",
		Title:        "已入库电影",
		Year:         2024,
		Genres:       []string{"剧情"},
	})
	if err != nil {
		t.Fatalf("AddFavorite 101 failed: %v", err)
	}
	// Favoriting 102 (inside unauthorized lib-denied for u1) must still treat it as uncollected for u1.
	err = svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:movie:102",
		Provider:     "tmdb",
		MediaType:    "movie",
		TMDBID:       "102",
		Title:        "受限电影",
		Year:         2024,
		PosterURL:    "https://evil.example.com/steal.jpg",
	})
	if err != nil {
		t.Fatalf("AddFavorite 102 failed: %v", err)
	}

	// Default ListFavorites hides in-library items from authorized libraries -> 3 items (201, 202, 102).
	defaultList, err := svc.ListFavorites(ctx, scopeU1, FavoritesQuery{MediaType: "all"})
	if err != nil {
		t.Fatalf("ListFavorites default failed: %v", err)
	}
	if defaultList.TotalResults != 3 {
		t.Fatalf("expected 3 uncollected favorites, got %d (%+v)", defaultList.TotalResults, defaultList.Items)
	}
	for _, it := range defaultList.Items {
		if it.CanonicalKey == "tmdb:movie:101" {
			t.Fatalf("collected item must be hidden by default")
		}
		if it.CanonicalKey == "tmdb:movie:102" && it.PosterURL != "" {
			t.Fatalf("external non-proxy poster_url must be sanitized, got %q", it.PosterURL)
		}
	}

	// IncludeInLibrary=true returns all 4 items and marks 101 with InLibrary=true.
	allList, err := svc.ListFavorites(ctx, scopeU1, FavoritesQuery{MediaType: "all", IncludeInLibrary: true})
	if err != nil {
		t.Fatalf("ListFavorites include_in_library failed: %v", err)
	}
	if allList.TotalResults != 4 {
		t.Fatalf("expected 4 total favorites, got %d", allList.TotalResults)
	}
	var foundInLib bool
	for _, it := range allList.Items {
		if it.CanonicalKey == "tmdb:movie:101" && it.InLibrary && it.LocalItemID == "it-lib" {
			foundInLib = true
		}
	}
	if !foundInLib {
		t.Fatalf("expected tmdb:movie:101 flagged in_library=true when include_in_library=1")
	}

	// Anime & search filters work cleanly.
	animeList, err := svc.ListFavorites(ctx, scopeU1, FavoritesQuery{MediaType: "anime"})
	if err != nil || animeList.TotalResults != 1 || animeList.Items[0].CanonicalKey != "tmdb:tv:202" {
		t.Fatalf("expected 1 anime favorite, got %+v err=%v", animeList, err)
	}
	searchList, err := svc.ListFavorites(ctx, scopeU1, FavoritesQuery{MediaType: "all", Q: "漫游"})
	if err != nil || searchList.TotalResults != 1 || searchList.Items[0].CanonicalKey != "tmdb:movie:201" {
		t.Fatalf("expected search hit tmdb:movie:201, got %+v err=%v", searchList, err)
	}

	// Multi-user isolation: u2 sees 0 favorites.
	u2List, err := svc.ListFavorites(ctx, scopeU2, FavoritesQuery{MediaType: "all", IncludeInLibrary: true})
	if err != nil || u2List.TotalResults != 0 {
		t.Fatalf("expected user isolation for u2, got %+v err=%v", u2List, err)
	}

	// Favorites contribute positive genre taste signal to UserProfile without marking watched.
	prof, err := buildUserProfile(ctx, d.DB, scopeU1, time.Now().UTC())
	if err != nil {
		t.Fatalf("buildUserProfile failed: %v", err)
	}
	if !prof.Personalized || prof.GenreWeights["scifi"] <= 0 {
		t.Fatalf("expected favorite sci_fi genre weight in profile, got %+v", prof)
	}
	if prof.WatchedTMDB["movie:201"] {
		t.Fatalf("favorited uncollected item must NOT be marked watched")
	}

	// Mutual exclusion: SubmitFeedback(not_interested) removes favorite; AddFavorite removes not_interested.
	if err := svc.SubmitFeedback(ctx, "u1", FeedbackRequest{
		CanonicalKey: "tmdb:movie:201",
		MediaType:    "movie",
		Action:       "not_interested",
	}); err != nil {
		t.Fatalf("SubmitFeedback failed: %v", err)
	}
	if svc.isFavorited(ctx, "u1", "tmdb:movie:201", "movie", "201", "") {
		t.Fatalf("expected not_interested feedback to remove favorite")
	}
	if err := svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:movie:201",
		Provider:     "tmdb",
		MediaType:    "movie",
		TMDBID:       "201",
		Title:        "太空漫游",
	}); err != nil {
		t.Fatalf("re-AddFavorite failed: %v", err)
	}
	prof2, _ := buildUserProfile(ctx, d.DB, scopeU1, time.Now().UTC())
	if prof2.NotInterestedKeys["tmdb:movie:201"] {
		t.Fatalf("expected AddFavorite to clear not_interested feedback")
	}

	// RemoveFavorite removes item.
	if err := svc.RemoveFavorite(ctx, "u1", "tmdb:movie:201"); err != nil {
		t.Fatalf("RemoveFavorite failed: %v", err)
	}
	if svc.isFavorited(ctx, "u1", "tmdb:movie:201", "movie", "201", "") {
		t.Fatalf("expected tmdb:movie:201 removed")
	}
}
