package livetv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
)

func TestParseM3UAndTXTPlaylists(t *testing.T) {
	m3u := "\xEF\xBB\xBF#EXTM3U x-tvg-url=\"https://epg.example.com/e.xml\"\n" +
		"#EXTINF:-1 tvg-id=\"cctv1\" tvg-name=\"CCTV-1\" tvg-logo=\"https://logo.example.com/1.png\" tvg-chno=\"1\" group-title=\"央视\",CCTV-1 综合\n" +
		"#EXTVLCOPT:http-user-agent=CustomUA/1.0\n" +
		"https://stream.example.com/cctv1.m3u8|Referer=https%3A%2F%2Ftv.example.com\n" +
		"#EXTINF:-1,未分组频道\n" +
		"http://stream.example.com/live2.ts\n"

	parsedM3U := ParsePlaylist(m3u)
	if parsedM3U.EPGURL != "https://epg.example.com/e.xml" {
		t.Fatalf("unexpected EPGURL: %q", parsedM3U.EPGURL)
	}
	if len(parsedM3U.Channels) != 2 {
		t.Fatalf("expected 2 M3U channels, got %d", len(parsedM3U.Channels))
	}
	ch0 := parsedM3U.Channels[0]
	if ch0.Name != "CCTV-1 综合" || ch0.GroupTitle != "央视" || ch0.TVGID != "cctv1" || ch0.ChannelNumber != "1" {
		t.Fatalf("unexpected ch0 metadata: %+v", ch0)
	}
	if ch0.Headers["User-Agent"] != "CustomUA/1.0" || ch0.Headers["Referer"] != "https://tv.example.com" {
		t.Fatalf("expected parsed VLCOPT+pipe headers, got %+v", ch0.Headers)
	}
	if parsedM3U.Channels[1].GroupTitle != "未分组" || parsedM3U.Channels[1].ChannelNumber != "2" {
		t.Fatalf("unexpected ch1 defaults: %+v", parsedM3U.Channels[1])
	}

	txt := "卫视,#genre#\n" +
		"湖南卫视,http://a.example.com/hn.m3u8#http://b.example.com/hn2.m3u8\n" +
		"浙江卫视,https://z.example.com/zj.ts\n"
	parsedTXT := ParsePlaylist(txt)
	if len(parsedTXT.Channels) != 2 {
		t.Fatalf("expected 2 TXT channels, got %d", len(parsedTXT.Channels))
	}
	if parsedTXT.Channels[0].GroupTitle != "卫视" || parsedTXT.Channels[0].StreamURL != "http://a.example.com/hn.m3u8" {
		t.Fatalf("unexpected TXT ch0: %+v", parsedTXT.Channels[0])
	}
}

func TestLiveTVSourceAutoSyncManageAndSchedule(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	playlistBody := "#EXTM3U x-tvg-url=\"https://epg.local/guide.xml\"\n" +
		"#EXTINF:-1 group-title=\"央视\" tvg-logo=\"https://logo.local/c1.png\",CCTV-1\n" +
		"http://127.0.0.1:9999/c1.m3u8\n" +
		"#EXTINF:-1 group-title=\"卫视\",江苏卫视\n" +
		"http://127.0.0.1:9999/js.m3u8\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(playlistBody))
	}))
	defer ts.Close()

	svc := NewService(database.DB, cfgMgr, nil)
	interval := 60
	src, syncRes, syncErr := svc.CreateSource(ctx, SourceInput{
		Name:                "家庭直播源",
		SourceType:          "url",
		URL:                 ts.URL + "/live.m3u",
		RefreshIntervalMins: &interval,
	})
	if syncErr != nil {
		t.Fatalf("initial auto sync failed: %v", syncErr)
	}
	if syncRes.Total != 2 || src.ChannelCount != 2 || src.EPGURL != "https://epg.local/guide.xml" {
		t.Fatalf("unexpected source/sync state: src=%+v sync=%+v", src, syncRes)
	}

	channels, total, err := svc.ListChannels(ctx, ChannelFilter{SourceID: src.ID, Limit: 50})
	if err != nil || total != 2 || len(channels) != 2 {
		t.Fatalf("ListChannels failed: total=%d len=%d err=%v", total, len(channels), err)
	}

	// Disable second channel and verify disabled state is preserved across re-sync.
	f := false
	if _, err := svc.UpdateChannel(ctx, channels[1].ID, ChannelPatch{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncSource(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	ch1, err := svc.GetChannel(ctx, channels[1].ID)
	if err != nil || ch1.Enabled {
		t.Fatalf("expected disabled flag preserved across sync, got %+v err=%v", ch1, err)
	}
	if got := svc.CountEnabledChannels(ctx); got != 1 {
		t.Fatalf("expected 1 enabled channel, got %d", got)
	}

	// Scheduled sync skips recently synced source and runs when interval elapses.
	if ran := svc.RunScheduledSyncs(ctx, time.Now().UTC()); ran != 0 {
		t.Fatalf("expected 0 scheduled syncs immediately after sync, got %d", ran)
	}
	if ran := svc.RunScheduledSyncs(ctx, time.Now().UTC().Add(65*time.Minute)); ran != 1 {
		t.Fatalf("expected 1 scheduled sync after 65m, got %d", ran)
	}

	m3uOut, err := svc.ExportM3U(ctx, src.ID, "", true)
	if err != nil || !strings.Contains(m3uOut, "CCTV-1") || strings.Contains(m3uOut, "江苏卫视") {
		t.Fatalf("unexpected exported M3U (enabled only): %s err=%v", m3uOut, err)
	}
}

func TestLiveTVSSRFProtection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	svc := NewService(database.DB, cfgMgr, nil)
	blockedURLs := []string{
		"http://127.0.0.1:8096/live.m3u",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/internal.m3u",
	}
	for _, u := range blockedURLs {
		if _, _, err := svc.CreateSource(ctx, SourceInput{
			Name:       "blocked",
			SourceType: "url",
			URL:        u,
		}); err == nil {
			t.Fatalf("expected SSRF URL %q to be rejected", u)
		}
	}
	if _, _, err := svc.CreateSource(ctx, SourceInput{
		Name:       "bad-epg",
		SourceType: "inline",
		Content:    "#EXTM3U\n#EXTINF:-1,CCTV1\nhttps://example.com/1.m3u8\n",
		EPGURL:     "http://100.64.0.5/epg.xml",
	}); err == nil {
		t.Fatalf("expected SSRF EPG URL to be rejected")
	}
}

func TestLiveTVStreamChannelUsesUnifiedDeliveryEngine(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "LiveTestUA/2.0" {
			http.Error(w, "unexpected UA", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:5.0,\nchunk1.ts\n"))
	}))
	defer streamSrv.Close()

	eng := delivery.NewEngine(delivery.Options{
		DB: database.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfgMgr.Get().AllowedLANHosts },
		},
	})
	svc := NewService(database.DB, cfgMgr, nil)
	svc.SetDeliveryEngine(eng)

	src, _, err := svc.CreateSource(ctx, SourceInput{
		Name:       "ProxyLive",
		SourceType: "inline",
		Content:    "#EXTM3U\n#EXTINF:-1,TestCh\n" + streamSrv.URL + "/live/index.m3u8\n",
		UserAgent:  "LiveTestUA/2.0",
		ProxyMode:  "proxy",
	})
	if err != nil {
		t.Fatal(err)
	}
	channels, _, err := svc.ListChannels(ctx, ChannelFilter{SourceID: src.ID})
	if err != nil || len(channels) != 1 {
		t.Fatalf("expected 1 channel, got len=%d err=%v", len(channels), err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/live/stream", nil)
	if err := svc.StreamChannel(ctx, rec, req, channels[0].ID); err != nil {
		t.Fatalf("StreamChannel proxy failed: %v", err)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), streamSrv.URL+"/live/chunk1.ts") {
		t.Fatalf("expected rewritten M3U8 via delivery engine, got code=%d body=%q", rec.Code, rec.Body.String())
	}

	traces, err := eng.ListTraces(ctx, delivery.TraceFilter{TargetRef: channels[0].ID})
	if err != nil || len(traces) != 1 || traces[0].Decision != delivery.DecisionProxy {
		t.Fatalf("expected 1 proxy delivery trace for channel, got traces=%+v err=%v", traces, err)
	}
}

func TestLiveTVChannelAvailabilityCheckAndSegmentTokens(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgMgr.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	tsHealth := make([]byte, 189)
	tsHealth[0] = 0x47
	tsHealth[188] = 0x47

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write(tsHealth)
		case "/dead":
			http.Error(w, "gone", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<!doctype html><html>error</html>"))
		}
	}))
	defer srv.Close()

	svc := NewService(database.DB, cfgMgr, nil)
	src, _, err := svc.CreateSource(ctx, SourceInput{
		Name:       "CheckSource",
		SourceType: "inline",
		Content: "#EXTM3U\n" +
			"#EXTINF:-1,OK-TS\n" + srv.URL + "/ok.ts\n" +
			"#EXTINF:-1,DEAD-404\n" + srv.URL + "/dead\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	st, err := svc.StartChannelCheck(ctx, ChannelCheckRequest{
		SourceID:    src.ID,
		Concurrency: 2,
		TimeoutMs:   2000,
		Sync:        true,
	})
	if err != nil {
		t.Fatalf("StartChannelCheck failed: %v", err)
	}
	if st.Running || st.Total != 2 || st.Checked != 2 || st.OK != 1 || st.Dead != 1 {
		t.Fatalf("unexpected check status: %+v", st)
	}

	channels, _, err := svc.ListChannels(ctx, ChannelFilter{SourceID: src.ID})
	if err != nil || len(channels) != 2 {
		t.Fatal(err)
	}
	var okCh, deadCh LiveChannel
	for _, ch := range channels {
		if ch.Name == "OK-TS" {
			okCh = ch
		} else {
			deadCh = ch
		}
	}
	if okCh.CheckStatus != "ok" || okCh.StreamFormat != "mpegts" || !okCh.Enabled {
		t.Fatalf("unexpected OK channel state: %+v", okCh)
	}
	if deadCh.CheckStatus != "dead" || deadCh.Enabled {
		t.Fatalf("expected dead channel disabled with check_status=dead: %+v", deadCh)
	}

	// Re-sync must preserve check status & disabled state.
	if _, err := svc.SyncSource(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	deadReloaded, err := svc.GetChannel(ctx, deadCh.ID)
	if err != nil || deadReloaded.CheckStatus != "dead" || deadReloaded.Enabled {
		t.Fatalf("expected sync to preserve dead check_status and disabled state, got %+v err=%v", deadReloaded, err)
	}

	// Segment token roundtrip + tamper rejection.
	tok, err := svc.sealSegmentToken(okCh.ID, srv.URL+"/ok.ts", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	gotURL, err := svc.openSegmentToken(okCh.ID, tok)
	if err != nil || gotURL != srv.URL+"/ok.ts" {
		t.Fatalf("openSegmentToken mismatch: got=%q err=%v", gotURL, err)
	}
	if _, err := svc.openSegmentToken(deadCh.ID, tok); err == nil {
		t.Fatalf("expected cross-channel segment token rejected")
	}
	if _, err := svc.openSegmentToken(okCh.ID, tok+"x"); err == nil {
		t.Fatalf("expected tampered segment token rejected")
	}
}
