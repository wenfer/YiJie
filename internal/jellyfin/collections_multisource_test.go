package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestSmartCollectionsBoxSetsAndMultiSourceSwitching(t *testing.T) {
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
	rec := kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/x-matroska")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("CLOUD_1080P_STREAM"))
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

	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetDeliveryEngine(delEng)
	jf.SetWorkGraph(wg)

	admin, err := authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	local4K := filepath.Join(mediaDir, "Interstellar.2014.4K.mkv")
	_ = os.WriteFile(local4K, []byte("LOCAL_4K_PAYLOAD_BYTES"), 0o644)

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	// Create canonical Work and mount 3 sources: healthy 4K local (priority 200), degraded 1080p cloud (priority 150), unavailable cloud (priority 300).
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "Interstellar",
		Year:          2014,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "157336"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srcLocal, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		RemoteRef:  local4K,
		FilePath:   local4K,
		Priority:   200,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			Resolution: "2160p",
			HDR:        "hdr10",
			VideoCodec: "hevc",
			Width:      3840,
			Height:     2160,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srcCloud, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "interstellar-1080p.mkv",
		Priority:   150,
		HealthState: kernel.HealthDegraded,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			Resolution: "1080p",
			VideoCodec: "h264",
			Width:      1920,
			Height:     1080,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:      work.ID,
		LibraryID:   lib.ID,
		ProviderID:  "broken-cloud",
		SourceKind:  kernel.SourceKindVirtual,
		RemoteRef:   "dead-link.mkv",
		Priority:    300,
		HealthState: kernel.HealthUnavailable,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Set community_rating on projected item so "高分精选" includes it.
	_, _ = d.DB.ExecContext(ctx, `UPDATE media_items SET community_rating = 8.9 WHERE id = ?`, srcLocal.ItemID)

	// Mark favorite via unified WorkGraph user_work_state AND create a fulfilled intent for "追更与想看已就绪".
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:     admin.ID,
		WorkID:     work.ID,
		IsFavorite: true,
	}); err != nil {
		t.Fatal(err)
	}
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       admin.ID,
		WorkID:       work.ID,
		IntentType:   kernel.IntentWant,
		AutonomyMode: kernel.AutonomyAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.ReconcileIntent(ctx, intent.ID); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	_, tok, err := authSvc.Authenticate(ctx, "admin", "pass1234", "jellyfin", auth.ClientInfo{ClientName: "Infuse", DeviceID: "atv-1"})
	if err != nil {
		t.Fatal(err)
	}

	doJSON := func(method, path string, body []byte, out any) int {
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Emby-Token", tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if out != nil && resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatalf("decode %s failed: %v", path, err)
			}
		}
		return resp.StatusCode
	}

	// 1. UserViews exposes virtual "精选片单" (CollectionType == "boxsets")
	var views QueryResult
	if code := doJSON(http.MethodGet, "/UserViews", nil, &views); code != http.StatusOK {
		t.Fatalf("UserViews failed: %d", code)
	}
	var boxsetsViewID string
	for _, v := range views.Items {
		if v.CollectionType == "boxsets" && v.Name == "精选片单" {
			boxsetsViewID = v.Id
		}
	}
	if boxsetsViewID == "" {
		t.Fatalf("expected 精选片单 boxsets view in UserViews, got %+v", views.Items)
	}

	// 2. Listing BoxSets via ParentId and IncludeItemTypes=BoxSet returns all 4 smart collections
	var boxList QueryResult
	if code := doJSON(http.MethodGet, "/Items?ParentId="+boxsetsViewID, nil, &boxList); code != http.StatusOK {
		t.Fatalf("list boxsets failed: %d", code)
	}
	if len(boxList.Items) != 4 {
		t.Fatalf("expected 4 smart BoxSets (favorites, subscribed_ready, top_rated, recently_added), got %d: %+v", len(boxList.Items), boxList.Items)
	}
	byName := make(map[string]BaseItemDto)
	for _, bs := range boxList.Items {
		if bs.Type != "BoxSet" || !bs.IsFolder || bs.ChildCount == nil || *bs.ChildCount < 1 {
			t.Fatalf("invalid BoxSet item: %+v", bs)
		}
		byName[bs.Name] = bs
	}
	for _, wantName := range []string{"我的收藏", "追更与想看已就绪", "高分精选", "最近入库"} {
		bs, ok := byName[wantName]
		if !ok {
			t.Fatalf("missing smart collection %q in %+v", wantName, boxList.Items)
		}
		// Detail endpoint for BoxSet
		var detail BaseItemDto
		if code := doJSON(http.MethodGet, "/Items/"+bs.Id, nil, &detail); code != http.StatusOK || detail.Type != "BoxSet" || detail.Name != wantName {
			t.Fatalf("GET /Items/%s failed: code=%d detail=%+v", bs.Id, code, detail)
		}
		// Children retrieval for BoxSet
		var children QueryResult
		if code := doJSON(http.MethodGet, "/Items?ParentId="+bs.Id, nil, &children); code != http.StatusOK || len(children.Items) != 1 || children.Items[0].Id != srcLocal.ItemID {
			t.Fatalf("GET children of %q failed: code=%d items=%+v", wantName, code, children.Items)
		}
	}

	var byType QueryResult
	if code := doJSON(http.MethodGet, "/Items?IncludeItemTypes=BoxSet&Recursive=true", nil, &byType); code != http.StatusOK || len(byType.Items) != 4 {
		t.Fatalf("IncludeItemTypes=BoxSet failed: code=%d len=%d", code, len(byType.Items))
	}

	// 3. Multi-source version presentation in PlaybackInfo and Item detail
	var pb PlaybackInfoResponse
	if code := doJSON(http.MethodPost, "/Items/"+srcLocal.ItemID+"/PlaybackInfo", []byte(`{"EnableDirectPlay":true}`), &pb); code != http.StatusOK {
		t.Fatalf("PlaybackInfo failed: %d", code)
	}
	if len(pb.MediaSources) != 2 {
		t.Fatalf("expected 2 healthy/degraded MediaSources (unavailable excluded), got %d: %+v", len(pb.MediaSources), pb.MediaSources)
	}
	if pb.MediaSources[0].Id != srcLocal.ID || !strings.Contains(pb.MediaSources[0].Name, "[本地]") || !strings.Contains(pb.MediaSources[0].Name, "4K") || !strings.Contains(pb.MediaSources[0].Name, "HEVC") {
		t.Fatalf("unexpected primary local MediaSource: %+v", pb.MediaSources[0])
	}
	if pb.MediaSources[1].Id != srcCloud.ID || !strings.Contains(pb.MediaSources[1].Name, "[云端]") || !strings.Contains(pb.MediaSources[1].Name, "1080p") || !strings.Contains(pb.MediaSources[1].Name, "H.264") {
		t.Fatalf("unexpected secondary cloud MediaSource: %+v", pb.MediaSources[1])
	}

	// 4. Switch version to secondary cloud MediaSourceId and deliver via delivery.Engine
	reqCloud, _ := http.NewRequest(http.MethodGet, ts.URL+"/Videos/"+srcLocal.ItemID+"/stream?Static=true&MediaSourceId="+srcCloud.ID, nil)
	reqCloud.Header.Set("X-Emby-Token", tok)
	respCloud, err := http.DefaultClient.Do(reqCloud)
	if err != nil {
		t.Fatal(err)
	}
	var cBuf bytes.Buffer
	_, _ = cBuf.ReadFrom(respCloud.Body)
	respCloud.Body.Close()
	if respCloud.StatusCode != http.StatusOK || cBuf.String() != "CLOUD_1080P_STREAM" {
		t.Fatalf("version switch to cloud failed: code=%d body=%q", respCloud.StatusCode, cBuf.String())
	}

	// Switch back to local version explicitly
	reqLocal, _ := http.NewRequest(http.MethodGet, ts.URL+"/Videos/"+srcLocal.ItemID+"/stream?Static=true&MediaSourceId="+srcLocal.ID, nil)
	reqLocal.Header.Set("X-Emby-Token", tok)
	respLocal, err := http.DefaultClient.Do(reqLocal)
	if err != nil {
		t.Fatal(err)
	}
	var lBuf bytes.Buffer
	_, _ = lBuf.ReadFrom(respLocal.Body)
	respLocal.Body.Close()
	if respLocal.StatusCode != http.StatusOK || lBuf.String() != "LOCAL_4K_PAYLOAD_BYTES" {
		t.Fatalf("version switch to local failed: code=%d body=%q", respLocal.StatusCode, lBuf.String())
	}

	traces, err := delEng.ListTraces(ctx, delivery.TraceFilter{WorkID: work.ID})
	if err != nil || len(traces) != 1 {
		t.Fatalf("expected 1 delivery trace (cloud version only, omitting direct local), got len=%d err=%v", len(traces), err)
	}
}
