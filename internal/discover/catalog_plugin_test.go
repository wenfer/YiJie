package discover

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"yijie/internal/config"
)

type stubExternalCatalog struct {
	feeds      []ExternalFeedSection
	feedErr    error
	searchRes  []ExternalCatalogItem
	searchErr  error
	lastQuery  string
	lastMT     string
	lastPage   int
}

func (s *stubExternalCatalog) ListPluginFeeds(context.Context) ([]ExternalFeedSection, error) {
	if s.feedErr != nil {
		return nil, s.feedErr
	}
	return s.feeds, nil
}

func (s *stubExternalCatalog) SearchPluginCatalog(_ context.Context, query, mediaType string, page int) ([]ExternalCatalogItem, error) {
	s.lastQuery = query
	s.lastMT = mediaType
	s.lastPage = page
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	return s.searchRes, nil
}

func TestExternalCatalogPluginFeedsSearchDedupAndDegradation(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	seedUser(t, d, "u1", "u1")

	// Disable TMDB & Douban to isolate plugin-only discovery mode cleanly first.
	if err := cfg.Update(func(c *config.Config) error {
		c.EnableTMDB = false
		c.TMDBAPIKey = ""
		c.EnableDouban = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(d.DB, cfg, nil)
	scope := UserScope{UserID: "u1", AllowAllLibraries: true}

	stub := &stubExternalCatalog{
		feeds: []ExternalFeedSection{
			{
				PluginID:   "bangumi-v2",
				PluginName: "Bangumi",
				FeedID:     "trending",
				Title:      "本周热番",
				MediaType:  "tv",
				Items: []ExternalCatalogItem{
					{
						PluginID:   "bangumi-v2",
						PluginName: "Bangumi",
						MediaType:  "tv",
						TMDBID:     "83867",
						BangumiID:  "bgm-1001",
						Title:      "Andor",
						Year:       2022,
						Genres:     []string{"Sci-Fi"},
						Rating:     8.5,
					},
					{
						PluginID:   "bangumi-v2",
						PluginName: "Bangumi",
						MediaType:  "movie",
						TMDBID:     "438631",
						Title:      "Dune",
						Year:       2021,
						Genres:     []string{"Sci-Fi"},
						Rating:     8.1,
					},
					// Duplicate TMDB ID within feed should be deduplicated automatically.
					{
						PluginID:   "bangumi-v2",
						PluginName: "Bangumi",
						MediaType:  "movie",
						TMDBID:     "438631",
						Title:      "Dune Duplicate",
						Year:       2021,
					},
				},
			},
		},
		searchRes: []ExternalCatalogItem{
			{
				PluginID:   "example-v2",
				PluginName: "Example v2",
				MediaType:  "movie",
				TMDBID:     "438631",
				IMDBID:     "tt1160419",
				Title:      "Dune",
				Year:       2021,
				Rating:     8.0,
			},
			{
				PluginID:   "bangumi-v2",
				PluginName: "Bangumi",
				MediaType:  "tv",
				BangumiID:  "bgm-2025",
				Title:      "Dune Chronicles Anime",
				Year:       2025,
				Genres:     []string{"动画"},
				Rating:     8.9,
			},
		},
	}
	svc.SetExternalCatalog(stub)

	// 1. Home renders external catalog feed with provider:"plugin:<id>" and canonical dedup.
	home, err := svc.Home(ctx, scope, "all", false)
	if err != nil {
		t.Fatalf("Home failed: %v", err)
	}
	if home.Meta.Mode != "plugin_catalog" || len(home.Sections) != 1 {
		t.Fatalf("expected plugin_catalog mode with 1 feed section, got meta=%+v sections=%d", home.Meta, len(home.Sections))
	}
	sec := home.Sections[0]
	if sec.ID != "plugin:bangumi-v2:trending" || len(sec.Items) != 2 {
		t.Fatalf("expected 2 deduplicated feed items, got id=%s items=%+v", sec.ID, sec.Items)
	}
	if sec.Items[0].Provider != "plugin:bangumi-v2" || sec.Items[0].BangumiID != "bgm-1001" {
		t.Fatalf("unexpected plugin card metadata: %+v", sec.Items[0])
	}

	// 2. Search aggregates external catalog items and deduplicates against existing canonical keys.
	searchRes, err := svc.Search(ctx, scope, SearchQuery{Q: "Dune", MediaType: "all", Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if searchRes.Mode != "plugin_catalog" || len(searchRes.Items) != 2 {
		t.Fatalf("expected 2 plugin search items, got %+v", searchRes)
	}
	if stub.lastQuery != "Dune" {
		t.Fatalf("expected plugin search invoked with query Dune, got %q", stub.lastQuery)
	}

	// Verify mergePluginSearchItems deduplicates a plugin item matching an existing TMDB card.
	base := &SearchResponse{
		Mode:         modeTMDBPrimary,
		Page:         1,
		PageSize:     20,
		TotalPages:   1,
		TotalResults: 1,
		Items: []DiscoverCard{{
			CanonicalKey: "tmdb:movie:438631",
			Provider:     "tmdb",
			MediaType:    "movie",
			TMDBID:       "438631",
			Title:        "Dune",
			Year:         2021,
		}},
	}
	merged := svc.mergePluginSearchItems(ctx, scope, nil, SearchQuery{Q: "Dune", MediaType: "all", Page: 1, PageSize: 20}, base)
	if len(merged.Items) != 2 || merged.TotalResults != 2 {
		t.Fatalf("expected Dune deduped + unique Bangumi anime appended (total 2), got %+v", merged)
	}
	if merged.Items[0].Provider != "tmdb" || merged.Items[1].Provider != "plugin:bangumi-v2" {
		t.Fatalf("unexpected merged providers: %+v", merged.Items)
	}

	// 3. Graceful degradation when plugin returns an error.
	stub.feedErr = errors.New("plugin crashed")
	stub.searchErr = errors.New("plugin timeout")
	degradedHome, err := svc.Home(ctx, scope, "all", false)
	if err != nil || degradedHome.Meta.Mode != modeUnconf || len(degradedHome.Sections) != 0 {
		t.Fatalf("expected graceful degradation on feed error, got %+v err=%v", degradedHome, err)
	}
	degradedSearch, err := svc.Search(ctx, scope, SearchQuery{Q: "Dune", MediaType: "all"})
	if err != nil || degradedSearch.Mode != modeUnconf || len(degradedSearch.Items) != 0 {
		t.Fatalf("expected graceful degradation on search error, got %+v err=%v", degradedSearch, err)
	}
}

type stubExternalCatalogWithDetail struct {
	stubExternalCatalog
	detailItem *ExternalCatalogItem
}

func (s *stubExternalCatalogWithDetail) GetPluginWorkDetail(_ context.Context, pluginID, mediaType, externalID string) (*ExternalCatalogItem, error) {
	if s.detailItem != nil && s.detailItem.PluginID == pluginID {
		return s.detailItem, nil
	}
	return nil, errors.New("not found")
}

func TestPluginCardFavoritesAndDetail(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()
	seedUser(t, d, "u1", "u1")

	svc := NewService(d.DB, cfg, nil)
	scope := UserScope{UserID: "u1", AllowAllLibraries: true}

	// 1. AddFavorite for provider:"plugin:bangumi-v2" succeeds with 016_audit_p0_fixes.sql migration.
	err := svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey:  "bangumi:tv:bgm-2025",
		Provider:      "plugin:bangumi-v2",
		MediaType:     "tv",
		Title:         "Frieren",
		OriginalTitle: "葬送のフリーレン",
		Year:          2023,
		Overview:      "After a ten-year quest...",
		Genres:        []string{"动画", "奇幻"},
		Rating:        9.1,
		RatingSource:  "plugin:bangumi-v2",
	})
	if err != nil {
		t.Fatalf("AddFavorite for plugin provider failed: %v", err)
	}

	favs, err := svc.ListFavorites(ctx, scope, FavoritesQuery{MediaType: "all", IncludeInLibrary: true})
	if err != nil {
		t.Fatalf("ListFavorites failed: %v", err)
	}
	if len(favs.Items) != 1 || favs.Items[0].Provider != "plugin:bangumi-v2" || favs.Items[0].Title != "Frieren" {
		t.Fatalf("unexpected plugin favorite list: %+v", favs.Items)
	}

	// 2. Detail falls back to discover_favorites snapshot when no external plugin is attached.
	favDetail, err := svc.Detail(ctx, scope, "plugin:bangumi-v2", "tv", "bgm-2025")
	if err != nil {
		t.Fatalf("Detail fallback from discover_favorites failed: %v", err)
	}
	if favDetail.Provider != "plugin:bangumi-v2" || favDetail.Title != "Frieren" || !favDetail.Favorited {
		t.Fatalf("unexpected detail from favorite fallback: %+v", favDetail)
	}

	// 3. Detail resolves from ExternalCatalogProvider feed fallback (non-numeric ID).
	svc.SetExternalCatalog(&stubExternalCatalog{
		feeds: []ExternalFeedSection{{
			PluginID:   "bangumi-v2",
			PluginName: "Bangumi",
			FeedID:     "hot",
			Title:      "热番",
			Items: []ExternalCatalogItem{{
				PluginID:  "bangumi-v2",
				MediaType: "tv",
				BangumiID: "bgm-9999",
				IMDBID:    "tt1234567",
				Title:     "Apothecary Diaries",
				Year:      2023,
				Genres:    []string{"动画"},
				Rating:    8.8,
			}},
		}},
	})
	feedDetail, err := svc.Detail(ctx, scope, "plugin:bangumi-v2", "tv", "bgm-9999")
	if err != nil {
		t.Fatalf("Detail from plugin feed failed: %v", err)
	}
	if feedDetail.Title != "Apothecary Diaries" || feedDetail.IMDBID != "tt1234567" || feedDetail.Provider != "plugin:bangumi-v2" {
		t.Fatalf("unexpected detail from plugin feed: %+v", feedDetail)
	}

	// 4. Detail prefers optional ExternalCatalogDetailProvider when implemented.
	svc.SetExternalCatalog(&stubExternalCatalogWithDetail{
		detailItem: &ExternalCatalogItem{
			PluginID:   "bangumi-v2",
			PluginName: "Bangumi Direct",
			MediaType:  "movie",
			IMDBID:     "tt9999999",
			Title:      "Direct Plugin Detail",
			Year:       2025,
			Overview:   "Resolved via GetPluginWorkDetail",
		},
	})
	directDetail, err := svc.Detail(ctx, scope, "plugin:bangumi-v2", "movie", "tt9999999")
	if err != nil {
		t.Fatalf("Detail from ExternalCatalogDetailProvider failed: %v", err)
	}
	if directDetail.Title != "Direct Plugin Detail" || directDetail.Overview != "Resolved via GetPluginWorkDetail" {
		t.Fatalf("unexpected direct plugin detail: %+v", directDetail)
	}

	// 5. Invalid providers and non-numeric TMDB IDs are still rejected.
	if _, err := svc.Detail(ctx, scope, "unknown", "movie", "123"); err == nil {
		t.Fatalf("expected unknown provider rejected")
	}
	if _, err := svc.Detail(ctx, scope, "tmdb", "movie", "not-digits"); err == nil {
		t.Fatalf("expected non-numeric tmdb id rejected")
	}

	// 6. RemoveFavorite cleans up plugin favorite cleanly.
	if err := svc.RemoveFavorite(ctx, "u1", "bangumi:tv:bgm-2025"); err != nil {
		t.Fatalf("RemoveFavorite failed: %v", err)
	}
	favsAfter, err := svc.ListFavorites(ctx, scope, FavoritesQuery{MediaType: "all", IncludeInLibrary: true})
	if err != nil || len(favsAfter.Items) != 0 {
		t.Fatalf("expected 0 favorites after removal, got %+v err=%v", favsAfter, err)
	}
}

func TestImageProxyRedirectStripsAuthorizationAndBlocksMetadata(t *testing.T) {
	// 1x1 valid PNG magic bytes
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}

	var gotAuth, gotCookie string
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer dst.Close()

	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-ok":
			http.Redirect(w, r, dst.URL+"/img.png", http.StatusFound)
		case "/redirect-imds":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/redirect-imds-v6":
			http.Redirect(w, r, "http://[fd00:ec2::254]/latest/meta-data/", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer src.Close()

	proxy := newImageProxy(nil)
	proxy.SetHTTPClientForTest(src.Client(), "127.0.0.1")

	// Inject Authorization & Cookie on initial transport round-trip to verify CheckRedirect strips them.
	baseTransport := proxy.client.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	injectedOnce := false
	proxy.client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if !injectedOnce {
				injectedOnce = true
				req.Header.Set("Authorization", "Bearer secret-token")
				req.Header.Set("Cookie", "sid=secret-cookie")
			}
			return baseTransport.RoundTrip(req)
		}),
	}

	res, err := proxy.Fetch(context.Background(), "douban", "", "", src.URL+"/redirect-ok")
	if err != nil {
		t.Fatalf("expected allowlisted redirect image fetch to succeed, got %v", err)
	}
	if res.ContentType != "image/png" {
		t.Fatalf("expected image/png, got %q", res.ContentType)
	}
	if gotAuth != "" || gotCookie != "" {
		t.Fatalf("expected Authorization and Cookie stripped on redirect, got auth=%q cookie=%q", gotAuth, gotCookie)
	}

	// Metadata redirects (IPv4 and IPv6 AWS IMDS) must be blocked.
	if _, err := proxy.Fetch(context.Background(), "douban", "", "", src.URL+"/redirect-imds"); err == nil {
		t.Fatalf("expected IPv4 metadata redirect blocked")
	}
	if _, err := proxy.Fetch(context.Background(), "douban", "", "", src.URL+"/redirect-imds-v6"); err == nil {
		t.Fatalf("expected IPv6 metadata redirect blocked")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
