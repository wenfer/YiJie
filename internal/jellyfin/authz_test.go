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

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/telemetry"
)

func TestJellyfinLibraryIsolationAndMediaPermissions(t *testing.T) {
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
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	liveSvc := livetv.NewService(d.DB, cfg, events)
	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetLiveTVService(liveSvc)

	dirA := filepath.Join(tmp, "adult")
	dirB := filepath.Join(tmp, "kids")
	_ = os.MkdirAll(dirA, 0o755)
	_ = os.MkdirAll(dirB, 0o755)
	payload := bytes.Repeat([]byte("0123456789ABCDEF"), 512)
	_ = os.WriteFile(filepath.Join(dirA, "Action.2024.mp4"), payload, 0o644)
	_ = os.WriteFile(filepath.Join(dirB, "Cartoon.2024.mp4"), payload, 0o644)

	libA, err := libSvc.CreateLibrary(ctx, "ActionMovies", library.TypeMovie, []string{dirA})
	if err != nil {
		t.Fatal(err)
	}
	sumA, err := libSvc.ScanLibrary(ctx, libA.ID, false)
	if err != nil || len(sumA.NewItemIDs) != 1 {
		t.Fatalf("scan libA failed: %+v %v", sumA, err)
	}
	itemA := sumA.NewItemIDs[0]

	libB, err := libSvc.CreateLibrary(ctx, "KidsAnime", library.TypeMovie, []string{dirB})
	if err != nil {
		t.Fatal(err)
	}
	sumB, err := libSvc.ScanLibrary(ctx, libB.ID, false)
	if err != nil || len(sumB.NewItemIDs) != 1 {
		t.Fatalf("scan libB failed: %+v %v", sumB, err)
	}
	itemB := sumB.NewItemIDs[0]

	// Seed enabled LiveTV channel
	if _, _, lErr := liveSvc.CreateSource(ctx, livetv.SourceInput{
		Name:       "IPTV",
		SourceType: "inline",
		Content:    "#EXTM3U\n#EXTINF:-1,CCTV-1\nhttp://example.com/live.m3u8\n",
	}); lErr != nil {
		t.Fatal(lErr)
	}

	// Create restricted kids account authorized ONLY for libB
	allowAllFalse := false
	kid, err := authSvc.CreateUserWithOptions(ctx, auth.CreateUserInput{
		Username:          "kid1",
		Password:          "kidpass",
		RoleID:            "kids",
		AllowAllLibraries: &allowAllFalse,
		AllowedLibraryIDs: []string{libB.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, kidTok, err := authSvc.Authenticate(ctx, "kid1", "kidpass", "jellyfin", auth.ClientInfo{ClientName: "Infuse", DeviceID: "ipad"})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	doReq := func(method, path string) *http.Response {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.Header.Set("X-Emby-Token", kidTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. UserViews returns libB (+ virtual boxsets view isolated to libB), never libA or Live TV (kids lacks media.livetv)
	resp := doReq("GET", "/Users/"+kid.ID+"/Views")
	var views QueryResult
	_ = json.NewDecoder(resp.Body).Decode(&views)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for kid Views, got %d", resp.StatusCode)
	}
	var sawLibB, sawLibA, sawLiveTV bool
	var boxsetsID string
	for _, v := range views.Items {
		switch {
		case v.Id == libB.ID:
			sawLibB = true
		case v.Id == libA.ID:
			sawLibA = true
		case v.CollectionType == "livetv":
			sawLiveTV = true
		case v.CollectionType == "boxsets":
			boxsetsID = v.Id
		}
	}
	if !sawLibB || sawLibA || sawLiveTV {
		t.Fatalf("unexpected Views for kid (sawLibB=%v sawLibA=%v sawLiveTV=%v): %+v", sawLibB, sawLibA, sawLiveTV, views.Items)
	}
	if boxsetsID != "" {
		rBox := doReq("GET", "/Users/"+kid.ID+"/Items?ParentId="+boxsetsID)
		var boxRes QueryResult
		_ = json.NewDecoder(rBox.Body).Decode(&boxRes)
		rBox.Body.Close()
		for _, bs := range boxRes.Items {
			rCh := doReq("GET", "/Users/"+kid.ID+"/Items?ParentId="+bs.Id)
			var chRes QueryResult
			_ = json.NewDecoder(rCh.Body).Decode(&chRes)
			rCh.Body.Close()
			for _, it := range chRes.Items {
				if it.Id == itemA {
					t.Fatalf("unauthorized itemA leaked inside smart BoxSet %q", bs.Name)
				}
			}
		}
	}

	// 2. Unauthorized item detail returns 404; stream & download return 403
	rDetailA := doReq("GET", "/Users/"+kid.ID+"/Items/"+itemA)
	rDetailA.Body.Close()
	if rDetailA.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unauthorized itemA detail, got %d", rDetailA.StatusCode)
	}
	rStreamA := doReq("GET", "/Videos/"+itemA+"/stream?Static=true")
	rStreamA.Body.Close()
	if rStreamA.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized itemA stream, got %d", rStreamA.StatusCode)
	}

	// 3. Authorized itemB stream returns 200, while Download is 403 because kids lacks media.download
	rStreamB := doReq("GET", "/Videos/"+itemB+"/stream?Static=true")
	rStreamB.Body.Close()
	if rStreamB.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authorized itemB stream, got %d", rStreamB.StatusCode)
	}
	rDownB := doReq("GET", "/Items/"+itemB+"/Download")
	rDownB.Body.Close()
	if rDownB.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on Download for kids role, got %d", rDownB.StatusCode)
	}

	// 4. LiveTv/Info reports IsEnabled=false for kids role
	rLiveInfo := doReq("GET", "/LiveTv/Info")
	var liveInfo map[string]any
	_ = json.NewDecoder(rLiveInfo.Body).Decode(&liveInfo)
	rLiveInfo.Body.Close()
	if enabled, _ := liveInfo["IsEnabled"].(bool); enabled {
		t.Fatalf("expected LiveTv IsEnabled=false for kids role, got %+v", liveInfo)
	}
}
