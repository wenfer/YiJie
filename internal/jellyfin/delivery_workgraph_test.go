package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
	"yijie/internal/transcode"
)

type stubStreamResolver func(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error)

func (f stubStreamResolver) ResolveStream(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
	return f(ctx, req)
}

func TestJellyfinDeliveryEngineAndWorkGraphMirroring(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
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
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	bus := kernel.NewEventBus()
	wg := kernel.NewWorkGraph(d.DB, bus)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("VIRTUAL_CLOUD_STREAM_OK"))
	}))
	defer upstream.Close()

	delEng := delivery.NewEngine(delivery.Options{
		DB: d.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfg.Get().AllowedLANHosts },
		},
		Resolver: stubStreamResolver(func(_ context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
			return &delivery.ResolvedStream{
				URL:       upstream.URL + "/" + req.RemoteRef,
				Mode:      delivery.ModeProxy,
				ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, nil
		}),
	})

	tm := transcode.NewManager(d.DB, cfg, events, nil)
	defer tm.ShutdownAll()
	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetDeliveryEngine(delEng)
	jf.SetWorkGraph(wg)
	jf.SetTranscodeManager(tm)

	user, err := authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	localFile := filepath.Join(mediaDir, "Arrival.2016.mp4")
	_ = os.WriteFile(localFile, []byte("0123456789ABCDEF"), 0o644)

	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Arrival",
		Year:          2016,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "329865"},
	})
	if err != nil {
		t.Fatal(err)
	}
	vSrc, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "arrival-4k.mp4",
		Priority:   200,
		TechProfile: kernel.TechProfile{
			Container:    "mp4",
			RuntimeTicks: 7000 * 10_000_000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lSrc, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		RemoteRef:  localFile,
		FilePath:   localFile,
		Priority:   100,
		TechProfile: kernel.TechProfile{
			Container: "mp4",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	// Authenticate as admin
	authBody, _ := json.Marshal(map[string]string{"Username": "admin", "Pw": "pass1234"})
	authReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/Users/AuthenticateByName", bytes.NewReader(authBody))
	authReq.Header.Set("Content-Type", "application/json")
	authReq.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Infuse", Device="AppleTV", DeviceId="dev1", Version="8.0"`)
	authResp, err := http.DefaultClient.Do(authReq)
	if err != nil || authResp.StatusCode != http.StatusOK {
		t.Fatalf("auth failed: resp=%v err=%v", authResp, err)
	}
	var authOut struct {
		AccessToken string `json:"AccessToken"`
	}
	_ = json.NewDecoder(authResp.Body).Decode(&authOut)
	authResp.Body.Close()

	doReq := func(method, path string, body []byte, hdrs map[string]string) *http.Response {
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Emby-Token", authOut.AccessToken)
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Stream highest-priority virtual source through Delivery Engine
	respV := doReq(http.MethodGet, "/Videos/"+vSrc.ItemID+"/stream?Static=true", nil, nil)
	var vBuf bytes.Buffer
	_, _ = vBuf.ReadFrom(respV.Body)
	respV.Body.Close()
	if respV.StatusCode != http.StatusOK || vBuf.String() != "VIRTUAL_CLOUD_STREAM_OK" {
		t.Fatalf("virtual stream failed: code=%d body=%q", respV.StatusCode, vBuf.String())
	}

	// 2. Stream local source with Range 206 through Delivery Engine
	respL := doReq(http.MethodGet, "/Videos/"+lSrc.ItemID+"/stream?Static=true&MediaSourceId="+lSrc.ID, nil, map[string]string{
		"Range": "bytes=2-5",
	})
	var lBuf bytes.Buffer
	_, _ = lBuf.ReadFrom(respL.Body)
	respL.Body.Close()
	if respL.StatusCode != http.StatusPartialContent || lBuf.String() != "2345" {
		t.Fatalf("local range stream failed: code=%d body=%q", respL.StatusCode, lBuf.String())
	}

	// Verify virtual proxy delivery trace recorded against canonical work.ID (local direct stream is omitted)
	traces, err := delEng.ListTraces(ctx, delivery.TraceFilter{WorkID: work.ID})
	if err != nil || len(traces) != 1 {
		t.Fatalf("expected 1 delivery trace for work %s, got len=%d err=%v", work.ID, len(traces), err)
	}
	if traces[0].Decision != delivery.DecisionProxy || traces[0].SourceID != vSrc.ID {
		t.Fatalf("expected virtual proxy trace, got %+v", traces[0])
	}

	// 3. Favorite + Progress + Played mutations mirror into WorkGraph user_work_state
	respFav := doReq(http.MethodPost, "/Users/"+user.ID+"/FavoriteItems/"+vSrc.ItemID, nil, nil)
	respFav.Body.Close()
	if respFav.StatusCode != http.StatusOK {
		t.Fatalf("mark favorite failed: %d", respFav.StatusCode)
	}
	progBody, _ := json.Marshal(playbackProgressReq{
		ItemId:        vSrc.ItemID,
		MediaSourceId: vSrc.ID,
		PlaySessionId: "ps-1",
		PositionTicks: 1200 * 10_000_000,
	})
	respProg := doReq(http.MethodPost, "/Sessions/Playing/Progress", progBody, map[string]string{"Content-Type": "application/json"})
	respProg.Body.Close()
	if respProg.StatusCode != http.StatusNoContent {
		t.Fatalf("progress failed: %d", respProg.StatusCode)
	}

	st, err := wg.GetUserWorkState(ctx, user.ID, work.ID)
	if err != nil {
		t.Fatalf("expected mirrored user_work_state, got err: %v", err)
	}
	if !st.IsFavorite || st.PositionTicks != 1200*10_000_000 {
		t.Fatalf("unexpected mirrored user_work_state: %+v", st)
	}

	respPlayed := doReq(http.MethodPost, "/Users/"+user.ID+"/PlayedItems/"+vSrc.ItemID, nil, nil)
	respPlayed.Body.Close()
	if respPlayed.StatusCode != http.StatusOK {
		t.Fatalf("mark played failed: %d", respPlayed.StatusCode)
	}
	st2, err := wg.GetUserWorkState(ctx, user.ID, work.ID)
	if err != nil || !st2.Played || !st2.IsFavorite {
		t.Fatalf("expected played=true and favorite preserved in user_work_state, got %+v err=%v", st2, err)
	}

	// 4. Remote virtual source must NOT be forced into transcoding by passive bw.Estimate
	//    when EnableDirectPlay is omitted and no explicit bandwidth/adaptive cap is requested.
	jf.bw.SetExplicit("dev1", "", 1_500_000)
	_ = cfg.Update(func(c *config.Config) error {
		c.EnableTranscoding = true
		c.EnableAdaptiveTranscoding = true
		return nil
	})
	_, _ = d.DB.ExecContext(ctx, `UPDATE media_sources SET bitrate = 8000000 WHERE id = ?`, vSrc.ID)
	pbResp := doReq(http.MethodPost, "/Items/"+vSrc.ItemID+"/PlaybackInfo", []byte(`{"MediaSourceId":"`+vSrc.ID+`"}`), map[string]string{"Content-Type": "application/json"})
	var pbOut PlaybackInfoResponse
	_ = json.NewDecoder(pbResp.Body).Decode(&pbOut)
	pbResp.Body.Close()
	if pbResp.StatusCode != http.StatusOK || len(pbOut.MediaSources) != 1 || !pbOut.MediaSources[0].SupportsDirectPlay || pbOut.MediaSources[0].TranscodingUrl != "" {
		t.Fatalf("expected remote virtual source to keep DirectPlay without passive bw transcode, got status=%d pb=%+v", pbResp.StatusCode, pbOut)
	}

	// 5. Even with transcoding enabled, cloud/virtual sources MUST never advertise or execute transcoding.
	pbCapResp := doReq(http.MethodPost, "/Items/"+vSrc.ItemID+"/PlaybackInfo", []byte(`{"MediaSourceId":"`+vSrc.ID+`","MaxStreamingBitrate":1000000}`), map[string]string{"Content-Type": "application/json"})
	var pbCapOut PlaybackInfoResponse
	_ = json.NewDecoder(pbCapResp.Body).Decode(&pbCapOut)
	pbCapResp.Body.Close()
	if pbCapResp.StatusCode != http.StatusOK || len(pbCapOut.MediaSources) != 1 || !pbCapOut.MediaSources[0].SupportsDirectPlay || pbCapOut.MediaSources[0].SupportsTranscoding || pbCapOut.MediaSources[0].TranscodingUrl != "" {
		t.Fatalf("expected cloud source with low MaxStreamingBitrate to stay DirectPlay with SupportsTranscoding=false, got status=%d pb=%+v", pbCapResp.StatusCode, pbCapOut)
	}

	// R-G08: disabling direct play must keep the cloud source advertised as
	// direct-play-only for client decision (no blanket 400 NoCompatibleStream).
	pbNoDirectResp := doReq(http.MethodPost, "/Items/"+vSrc.ItemID+"/PlaybackInfo", []byte(`{"MediaSourceId":"`+vSrc.ID+`","EnableDirectPlay":false,"EnableDirectStream":false}`), map[string]string{"Content-Type": "application/json"})
	var pbNoDirectOut PlaybackInfoResponse
	_ = json.NewDecoder(pbNoDirectResp.Body).Decode(&pbNoDirectOut)
	pbNoDirectResp.Body.Close()
	if pbNoDirectResp.StatusCode != http.StatusOK || len(pbNoDirectOut.MediaSources) != 1 ||
		!pbNoDirectOut.MediaSources[0].SupportsDirectPlay || pbNoDirectOut.MediaSources[0].SupportsTranscoding ||
		pbNoDirectOut.MediaSources[0].TranscodingUrl != "" {
		t.Fatalf("expected cloud source kept direct-play-only when direct disabled (R-G08), got status=%d pb=%+v", pbNoDirectResp.StatusCode, pbNoDirectOut)
	}

	for _, ep := range []string{"master.m3u8", "main.m3u8"} {
		hlsResp := doReq(http.MethodGet, "/Videos/"+vSrc.ItemID+"/"+ep+"?MediaSourceId="+vSrc.ID, nil, nil)
		hlsResp.Body.Close()
		if hlsResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for cloud %s, got status=%d", ep, hlsResp.StatusCode)
		}
	}
}
