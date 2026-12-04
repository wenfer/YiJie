package scraper

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/mediautil"
	"yijie/internal/telemetry"
)

type fakeProvider struct {
	fail429Count int
	invalidKey   bool
}

func (f *fakeProvider) Name() string { return "fake" }

func (f *fakeProvider) Search(_ context.Context, query string, _ int, mediaType, _ string) ([]SearchCandidate, error) {
	if f.invalidKey {
		return nil, ErrInvalidAPIKey
	}
	if f.fail429Count > 0 {
		f.fail429Count--
		return nil, ErrRateLimited
	}
	return []SearchCandidate{{
		ExternalID: "27205",
		Provider:   "fake",
		MediaType:  mediaType,
		Title:      "盗梦空间",
		Year:       2010,
	}}, nil
}

func (f *fakeProvider) FetchDetail(_ context.Context, externalID, _ string, _, _ int, _ string) (*MetadataDetail, error) {
	if f.invalidKey {
		return nil, ErrInvalidAPIKey
	}
	return &MetadataDetail{
		ExternalID:    externalID,
		Title:         "盗梦空间",
		OriginalTitle: "Inception",
		Overview:      "梦境建筑师进入潜意识窃取情报。",
		Year:          2010,
		Rating:        8.8,
		Genres:        []string{"科幻", "动作"},
		PosterURL:     "http://fake/poster.jpg",
		Actors:        []Actor{{Name: "Leonardo DiCaprio", Character: "Cobb", Order: 0}},
	}, nil
}

func (f *fakeProvider) DownloadImage(_ context.Context, _ string) ([]byte, error) {
	return []byte("FAKE_JPEG"), nil
}

func TestScrapeRetryEditLockAndInvalidKey(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir, "Inception.2010.mkv"), []byte("video"), 0o644)

	lib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	sum, _ := libSvc.ScanLibrary(ctx, lib.ID, false)
	itemID := sum.NewItemIDs[0]

	prov := &fakeProvider{fail429Count: 2}
	scr := NewService(d.DB, cfg, events, prov)
	scr.WithSleep(func(context.Context, time.Duration) error { return nil })

	// Succeeds after 2 rate-limit retries and writes NFO + poster (FR-10/FR-12).
	if err := scr.ScrapeItem(ctx, itemID, "", true, false); err != nil {
		t.Fatalf("ScrapeItem failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Inception.2010.nfo")); err != nil {
		t.Fatalf("expected NFO written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Inception.2010-poster.jpg")); err != nil {
		t.Fatalf("expected poster written: %v", err)
	}

	// Direct edit with lock + invalid year rejection (FR-11).
	badYear := 1700
	if err := scr.EditMetadata(ctx, itemID, EditableMetadata{Year: &badYear}); err == nil {
		t.Fatalf("expected invalid year rejected")
	}
	customTitle := "我自定义的标题"
	if err := scr.EditMetadata(ctx, itemID, EditableMetadata{Title: &customTitle, LockEdited: true}); err != nil {
		t.Fatalf("EditMetadata failed: %v", err)
	}

	// Re-scrape without overwriteLocked=true preserves locked title.
	if err := scr.ScrapeItem(ctx, itemID, "27205", true, false); err != nil {
		t.Fatalf("rescrape failed: %v", err)
	}
	var gotTitle string
	_ = d.QueryRow(`SELECT title FROM media_items WHERE id = ?`, itemID).Scan(&gotTitle)
	if gotTitle != customTitle {
		t.Fatalf("locked title overwritten: got %q want %q", gotTitle, customTitle)
	}

	// Invalid key stops auto-scrape (EX-06).
	prov.invalidKey = true
	if err := scr.ScrapeItem(ctx, itemID, "", true, false); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("expected ErrInvalidAPIKey, got %v", err)
	}
	if !scr.IsAutoScrapeStopped() {
		t.Fatalf("expected auto scrape stopped on invalid API key")
	}
}

func TestSeriesEpisodeScrapeAndKeyErrorRedaction(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	tvRoot := filepath.Join(tmp, "tv")
	epDir := filepath.Join(tvRoot, "Breaking Bad (2008)", "Season 01")
	_ = os.MkdirAll(epDir, 0o755)
	_ = os.WriteFile(filepath.Join(epDir, "Breaking.Bad.S01E01.mp4.strm"), []byte("http://127.0.0.1:9/ep1.mp4"), 0o644)

	libSvc := library.NewService(d.DB, cfg, nil)
	lib, err := libSvc.CreateLibrary(ctx, "TV", library.TypeSeries, []string{tvRoot})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) != 1 {
		t.Fatalf("scan TV failed: sum=%+v err=%v", sum, err)
	}
	epID := sum.NewItemIDs[0]

	scr := NewService(d.DB, cfg, nil, &fakeProvider{})
	if err := scr.ScrapeItem(ctx, epID, "", true, false); err != nil {
		t.Fatalf("episode ScrapeItem failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tvRoot, "Breaking Bad (2008)", "tvshow.nfo")); err != nil {
		t.Fatalf("expected series tvshow.nfo persisted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tvRoot, "Breaking Bad (2008)", "poster.jpg")); err != nil {
		t.Fatalf("expected series poster.jpg persisted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(epDir, "Breaking.Bad.S01E01.mp4.nfo")); err != nil {
		t.Fatalf("expected episode nfo persisted: %v", err)
	}

	redacted := sanitizeTMDBError(errors.New(`Get "https://api.themoviedb.org/3/movie/1?api_key=SECRET123": timeout`), "SECRET123")
	if strings.Contains(redacted.Error(), "SECRET123") {
		t.Fatalf("expected API key redacted in error, got %q", redacted.Error())
	}
}

// TestLiveTMDBFrozenBenchmarkD06 runs sequential live TMDB validation across a 20-item frozen sample (movies + multi-season TV episodes) when TMDB_API_KEY env var is supplied.
func TestLiveTMDBFrozenBenchmarkD06(t *testing.T) {
	key := strings.TrimSpace(os.Getenv("TMDB_API_KEY"))
	if key == "" {
		t.Skip("TMDB_API_KEY not set; skipping live TMDB integration benchmark")
	}

	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.TMDBAPIKey = key
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	scr := NewService(d.DB, cfg, events, nil) // real TMDBProvider

	movieDir := filepath.Join(tmp, "movies")
	tvDir := filepath.Join(tmp, "tv")
	_ = os.MkdirAll(movieDir, 0o755)

	movieSamples := []string{
		"Inception (2010).mp4.strm",
		"Interstellar (2014).mp4.strm",
		"The Dark Knight (2008).mp4.strm",
		"The Matrix (1999).mp4.strm",
		"Parasite (2019).mp4.strm",
		"Spirited Away (2001).mp4.strm",
		"Avatar (2009).mp4.strm",
		"Titanic (1997).mp4.strm",
		"Dune (2021).mp4.strm",
		"Oppenheimer (2023).mp4.strm",
		"The Godfather (1972).mp4.strm",
		"Pulp Fiction (1994).mp4.strm",
		"Forrest Gump (1994).mp4.strm",
		"The Shawshank Redemption (1994).mp4.strm",
	}
	for _, fn := range movieSamples {
		_ = os.WriteFile(filepath.Join(movieDir, fn), []byte("http://127.0.0.1:9/video.mp4\n"), 0o644)
	}

	tvSamples := []struct {
		series string
		epFile string
	}{
		{"Breaking Bad (2008)", "Breaking.Bad.S01E01.mp4.strm"},
		{"Breaking Bad (2008)", "Breaking.Bad.S02E01.mp4.strm"},
		{"Game of Thrones (2011)", "Game.of.Thrones.S01E01.mp4.strm"},
		{"Chernobyl (2019)", "Chernobyl.S01E01.mp4.strm"},
		{"Stranger Things (2016)", "Stranger.Things.S01E01.mp4.strm"},
		{"The Last of Us (2023)", "The.Last.of.Us.S01E01.mp4.strm"},
	}
	for _, ts := range tvSamples {
		epDir := filepath.Join(tvDir, ts.series, "Season 01")
		if strings.Contains(ts.epFile, "S02") {
			epDir = filepath.Join(tvDir, ts.series, "Season 02")
		}
		_ = os.MkdirAll(epDir, 0o755)
		_ = os.WriteFile(filepath.Join(epDir, ts.epFile), []byte("http://127.0.0.1:9/ep.mp4\n"), 0o644)
	}

	libMovie, _ := libSvc.CreateLibrary(ctx, "LiveMovies", library.TypeMovie, []string{movieDir})
	libTV, _ := libSvc.CreateLibrary(ctx, "LiveTV", library.TypeSeries, []string{tvDir})

	sumMovie, err := libSvc.ScanLibrary(ctx, libMovie.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	sumTV, err := libSvc.ScanLibrary(ctx, libTV.ID, false)
	if err != nil {
		t.Fatal(err)
	}

	allItems := append([]string{}, sumMovie.NewItemIDs...)
	allItems = append(allItems, sumTV.NewItemIDs...)
	if len(allItems) != 20 {
		t.Fatalf("expected 20 frozen items, got %d", len(allItems))
	}

	complete := 0
	for _, id := range allItems {
		if err := scr.ScrapeItem(ctx, id, "", true, false); err != nil {
			t.Logf("WARN scrape failed for %s: %v", id, err)
			continue
		}
		var typ, tmdbID, overview, poster, thumb, nfoPath, seriesID string
		if err := d.QueryRow(`SELECT type, tmdb_id, overview, poster_path, thumb_path, nfo_path, series_id FROM media_items WHERE id = ?`, id).
			Scan(&typ, &tmdbID, &overview, &poster, &thumb, &nfoPath, &seriesID); err != nil {
			continue
		}
		if typ == "Movie" {
			if tmdbID != "" && overview != "" && poster != "" && nfoPath != "" {
				complete++
			} else {
				t.Logf("INCOMPLETE Movie %s: tmdb=%s overview=%t poster=%t nfo=%t", id, tmdbID, overview != "", poster != "", nfoPath != "")
			}
		} else if typ == "Episode" {
			var sOverview, sPoster, sNFO string
			_ = d.QueryRow(`SELECT overview, poster_path, nfo_path FROM media_items WHERE id = ?`, seriesID).Scan(&sOverview, &sPoster, &sNFO)
			if tmdbID != "" && sOverview != "" && sPoster != "" && sNFO != "" && nfoPath != "" {
				complete++
			} else {
				t.Logf("INCOMPLETE Episode %s: epTMDB=%s epNFO=%t sOverview=%t sPoster=%t sNFO=%t thumb=%t", id, tmdbID, nfoPath != "", sOverview != "", sPoster != "", sNFO != "", thumb != "")
			}
		}
	}

	rate := float64(complete) / float64(len(allItems)) * 100.0
	t.Logf("Live TMDB Frozen Sample Completeness: %d/%d = %.1f%%", complete, len(allItems), rate)
	if rate < 95.0 {
		t.Fatalf("expected completeness >= 95%%, got %.1f%% (%d/%d)", rate, complete, len(allItems))
	}

	// Verify D06/D14 Search + manual rematch against live TMDB API.
	cands, err := scr.Search(ctx, "千与千寻", 2001, "movie")
	if err != nil || len(cands) == 0 {
		t.Fatalf("live TMDB search failed: cands=%+v err=%v", cands, err)
	}
	targetID := sumMovie.NewItemIDs[0]
	if err := scr.ScrapeItem(ctx, targetID, cands[0].ExternalID, true, true); err != nil {
		t.Fatalf("manual rematch failed: %v", err)
	}
	var gotTitle string
	_ = d.QueryRow(`SELECT title FROM media_items WHERE id = ?`, targetID).Scan(&gotTitle)
	if gotTitle == "" {
		t.Fatalf("expected rematched title persisted")
	}
	t.Logf("Live TMDB Search+Rematch OK: query='千与千寻' -> tmdb=%s title=%q (cands=%d)", cands[0].ExternalID, gotTitle, len(cands))
}

func TestDoubanProviderAndMultiSourceFallback(t *testing.T) {
	ctx := context.Background()
	var imgServerURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rexxar/search":
			// Simulate Rexxar search returning empty so subject_suggest fallback is exercised too.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"subjects":[]}`))
		case r.URL.Path == "/suggest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"1292052","title":"盗梦空间","sub_title":"Inception","type":"movie","year":"2010","img":"` + imgServerURL + `/poster.jpg"}]`))
		case r.URL.Path == "/rexxar/movie/1292052":
			if got := r.Header.Get("Cookie"); got != "bid=test_cookie" {
				t.Errorf("expected Douban Cookie header, got %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"1292052",
				"title":"盗梦空间",
				"original_title":"Inception",
				"year":"2010",
				"pubdates":["2010-09-01(中国大陆)"],
				"intro":"道姆·柯布是一名经验老道的窃贼。",
				"genres":["剧情","科幻","悬疑"],
				"countries":["美国","英国"],
				"rating":{"value":9.4},
				"pic":{"large":"` + imgServerURL + `/poster.jpg"},
				"actors":[{"name":"莱昂纳多·迪卡普里奥","character":"柯布"}]
			}`))
		case r.URL.Path == "/poster.jpg":
			_, _ = w.Write([]byte("DOUBAN_POSTER_JPEG"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	imgServerURL = srv.URL

	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ScrapePrimaryProvider = "tmdb"
		c.ScrapeFallbackEnabled = true
		c.EnableTMDB = true
		c.TMDBAPIKey = "" // Missing TMDB key triggers fallback to Douban
		c.EnableDouban = true
		c.DoubanCookie = "bid=test_cookie"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir, "盗梦空间.2010.mkv"), []byte("video"), 0o644)

	lib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	sum, _ := libSvc.ScanLibrary(ctx, lib.ID, false)
	itemID := sum.NewItemIDs[0]

	scr := NewService(d.DB, cfg, events, nil)
	scr.RegisterProvider(NewDoubanProviderWithEndpoints(cfg, srv.Client(), srv.URL+"/rexxar", srv.URL+"/suggest"))
	scr.WithSleep(func(context.Context, time.Duration) error { return nil })

	// 1. Search with douban provider (exercises suggest fallback + ranking)
	cands, err := scr.SearchWithProvider(ctx, "盗梦空间", 2010, "movie", "douban")
	if err != nil || len(cands) != 1 || cands[0].Provider != "douban" || cands[0].ExternalID != "1292052" {
		t.Fatalf("douban search unexpected: cands=%+v err=%v", cands, err)
	}

	// 2. Auto scrape falls back from unconfigured TMDB to Douban and writes douban_id + NFO + poster
	if err := scr.ScrapeItem(ctx, itemID, "", true, false); err != nil {
		t.Fatalf("auto scrape fallback to douban failed: %v", err)
	}

	var gotTMDB, gotDouban, gotTitle, nfoPath string
	if err := d.QueryRow(`SELECT COALESCE(tmdb_id,''), COALESCE(douban_id,''), title, COALESCE(nfo_path,'') FROM media_items WHERE id = ?`, itemID).
		Scan(&gotTMDB, &gotDouban, &gotTitle, &nfoPath); err != nil {
		t.Fatal(err)
	}
	if gotDouban != "1292052" || gotTMDB != "" || gotTitle != "盗梦空间" {
		t.Fatalf("unexpected DB fields: tmdb=%q douban=%q title=%q", gotTMDB, gotDouban, gotTitle)
	}
	nfo, err := mediautil.ReadNFO(nfoPath)
	if err != nil || nfo.DoubanID != "1292052" || nfo.TMDBID != "" {
		t.Fatalf("unexpected NFO: %+v err=%v", nfo, err)
	}
}

type fallbackStubProvider struct {
	queriesSeen []string
	yearsSeen   []int
	detailIDs   []string
}

func (f *fallbackStubProvider) Name() string { return "tmdb" }

func (f *fallbackStubProvider) Search(_ context.Context, query string, year int, mediaType, _ string) ([]SearchCandidate, error) {
	f.queriesSeen = append(f.queriesSeen, query)
	f.yearsSeen = append(f.yearsSeen, year)
	// Simulate Season 2 year mismatch: only returns result when year == 0 on clean series title "庆余年".
	if query == "庆余年" && year == 0 {
		return []SearchCandidate{{
			ExternalID: "91994",
			Provider:   "tmdb",
			MediaType:  mediaType,
			Title:      "庆余年",
			Year:       2019,
		}}, nil
	}
	return nil, nil
}

func (f *fallbackStubProvider) FetchDetail(_ context.Context, externalID, _ string, _, _ int, _ string) (*MetadataDetail, error) {
	f.detailIDs = append(f.detailIDs, externalID)
	return &MetadataDetail{
		ExternalID: externalID,
		Provider:   "tmdb",
		Title:      "庆余年",
		Overview:   "范闲初入京都。",
		Year:       2019,
		Rating:     8.0,
	}, nil
}

func (f *fallbackStubProvider) DownloadImage(_ context.Context, _ string) ([]byte, error) {
	return nil, errors.New("no image")
}

func TestScraperYearRelaxationAndEmbeddedTMDBID(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)

	tvDir := filepath.Join(tmp, "tv")
	epDir := filepath.Join(tvDir, "庆余年")
	_ = os.MkdirAll(epDir, 0o755)
	_ = os.WriteFile(filepath.Join(epDir, "庆余年.Joy.of.Life.S02E01.2024.4K.mp4"), []byte("video"), 0o644)

	tvLib, _ := libSvc.CreateLibrary(ctx, "TV", library.TypeSeries, []string{tvDir})
	_, _ = libSvc.ScanLibrary(ctx, tvLib.ID, false)

	var seriesID string
	if err := d.QueryRow(`SELECT id FROM media_items WHERE type = 'Series' LIMIT 1`).Scan(&seriesID); err != nil {
		t.Fatal(err)
	}

	movDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(movDir, 0o755)
	_ = os.WriteFile(filepath.Join(movDir, "ObfuscatedName {tmdb-27205}.mkv"), []byte("video"), 0o644)
	movLib, _ := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movDir})
	movSum, _ := libSvc.ScanLibrary(ctx, movLib.ID, false)
	movID := movSum.NewItemIDs[0]

	stub := &fallbackStubProvider{}
	scr := NewService(d.DB, cfg, events, stub)
	scr.WithSleep(func(context.Context, time.Duration) error { return nil })

	// 1. Series with bilingual + year=2024 triggers alt-title / year-relaxed fallback and finds 庆余年 (2019).
	if err := scr.ScrapeItem(ctx, seriesID, "", true, false); err != nil {
		t.Fatalf("ScrapeItem fallback failed: %v (queries=%v years=%v)", err, stub.queriesSeen, stub.yearsSeen)
	}
	var gotSeriesTMDB string
	_ = d.QueryRow(`SELECT tmdb_id FROM media_items WHERE id = ?`, seriesID).Scan(&gotSeriesTMDB)
	if gotSeriesTMDB != "91994" {
		t.Fatalf("expected series tmdb_id=91994, got %q", gotSeriesTMDB)
	}

	// 2. Movie with embedded {tmdb-27205} skips search completely and fetches detail directly by ID.
	searchCountBefore := len(stub.queriesSeen)
	if err := scr.ScrapeItem(ctx, movID, "", true, false); err != nil {
		t.Fatalf("ScrapeItem embedded tmdb failed: %v", err)
	}
	if len(stub.queriesSeen) != searchCountBefore {
		t.Fatalf("expected embedded TMDB ID to skip search, got extra queries: %v", stub.queriesSeen[searchCountBefore:])
	}
	if len(stub.detailIDs) < 2 || stub.detailIDs[len(stub.detailIDs)-1] != "27205" {
		t.Fatalf("expected direct detail fetch for 27205, got %v", stub.detailIDs)
	}
}
