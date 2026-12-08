package discover

import (
	"context"
	"errors"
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
