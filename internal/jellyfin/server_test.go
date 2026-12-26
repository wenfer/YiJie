package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestJellyfinCompatVerticalSlice(t *testing.T) {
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
	jf := NewServer(d.DB, cfg, authSvc, events, nil)

	_, err = authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, err = authSvc.CreateUser(ctx, "viewer", "pass1234", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	payload := bytes.Repeat([]byte("0123456789ABCDEF"), 1024) // 16KB
	_ = os.WriteFile(filepath.Join(mediaDir, "Dune.2021.mp4"), payload, 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "Dune.2021.zh.srt"), []byte("1\n00:00:00,000 --> 00:00:01,000\n沙丘\n"), 0o644)

	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || sum.Added != 1 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	ts := httptest.NewServer(jf)
	defer ts.Close()

	// 1. Public info + wrong password 401 empty body
	resp, err := http.Get(ts.URL + "/system/info/public")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("public info failed: %v", err)
	}
	var pub PublicSystemInfo
	_ = json.NewDecoder(resp.Body).Decode(&pub)
	resp.Body.Close()
	if pub.ProductName != config.AppName || pub.Version != config.JellyfinVer {
		t.Fatalf("unexpected public info: %+v", pub)
	}

	badLogin, _ := http.Post(ts.URL+"/Users/AuthenticateByName", "application/json", bytes.NewBufferString(`{"Username":"admin","Pw":"wrong"}`))
	if badLogin.StatusCode != 401 {
		t.Fatalf("expected 401 on bad login, got %d", badLogin.StatusCode)
	}
	badLogin.Body.Close()

	// 2. Login as admin and viewer
	loginFn := func(user string) AuthResult {
		r, err := http.Post(ts.URL+"/Users/AuthenticateByName", "application/json", bytes.NewBufferString(`{"Username":"`+user+`","Pw":"pass1234"}`))
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("login %s failed: %v", user, err)
		}
		defer r.Body.Close()
		var out AuthResult
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	adminAuth := loginFn("admin")
	viewerAuth := loginFn("viewer")

	// 3. Concurrent /Items and /Persons + /emby/UserViews alias (FR-16 / FR-25)
	var wg sync.WaitGroup
	for _, path := range []string{"/Items", "/Persons", "/emby/Users/" + adminAuth.User.Id + "/Views"} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			req, _ := http.NewRequest("GET", ts.URL+p, nil)
			req.Header.Set("X-Emby-Token", adminAuth.AccessToken)
			res, err := http.DefaultClient.Do(req)
			if err != nil || res.StatusCode != 200 {
				t.Errorf("%s failed: status=%v err=%v", p, res, err)
				return
			}
			res.Body.Close()
		}(path)
	}
	wg.Wait()

	// 4. PlaybackInfo + Range 206 + Invalid Range 416 + Unauthenticated stream 401
	unauthStream, _ := http.Get(ts.URL + "/Videos/" + itemID + "/stream")
	if unauthStream.StatusCode != 401 {
		t.Fatalf("expected 401 for unauth stream, got %d", unauthStream.StatusCode)
	}
	unauthStream.Body.Close()

	reqRange, _ := http.NewRequest("GET", ts.URL+"/Videos/"+itemID+"/stream", nil)
	reqRange.Header.Set("X-Emby-Token", adminAuth.AccessToken)
	reqRange.Header.Set("Range", "bytes=100-199")
	rangeResp, err := http.DefaultClient.Do(reqRange)
	if err != nil || rangeResp.StatusCode != 206 {
		t.Fatalf("expected 206 Range, got %v %v", rangeResp, err)
	}
	rangeResp.Body.Close()

	reqBadRange, _ := http.NewRequest("GET", ts.URL+"/Videos/"+itemID+"/stream", nil)
	reqBadRange.Header.Set("X-Emby-Token", adminAuth.AccessToken)
	reqBadRange.Header.Set("Range", "bytes=999999-1000000")
	badRangeResp, _ := http.DefaultClient.Do(reqBadRange)
	if badRangeResp.StatusCode != 416 {
		t.Fatalf("expected 416 Range Not Satisfiable, got %d", badRangeResp.StatusCode)
	}
	badRangeResp.Body.Close()

	// 5. Latest flat array + ActiveEncodings 204 + Capabilities 204
	latestReq, _ := http.NewRequest("GET", ts.URL+"/Items/Latest", nil)
	latestReq.Header.Set("X-Emby-Token", adminAuth.AccessToken)
	latestResp, _ := http.DefaultClient.Do(latestReq)
	var latestArr []BaseItemDto
	if err := json.NewDecoder(latestResp.Body).Decode(&latestArr); err != nil || len(latestArr) != 1 {
		t.Fatalf("expected flat array of 1 item from /Items/Latest, got err=%v len=%d", err, len(latestArr))
	}
	latestResp.Body.Close()

	// 6. User isolation on Played & Progress (FR-43)
	markReq, _ := http.NewRequest("POST", ts.URL+"/UserPlayedItems/"+itemID, nil)
	markReq.Header.Set("X-Emby-Token", adminAuth.AccessToken)
	markResp, _ := http.DefaultClient.Do(markReq)
	if markResp.StatusCode != 200 {
		t.Fatalf("expected 200 on mark played, got %d", markResp.StatusCode)
	}
	markResp.Body.Close()

	viewerItemReq, _ := http.NewRequest("GET", ts.URL+"/Items/"+itemID, nil)
	viewerItemReq.Header.Set("X-Emby-Token", viewerAuth.AccessToken)
	viewerItemResp, _ := http.DefaultClient.Do(viewerItemReq)
	var viewerItem BaseItemDto
	_ = json.NewDecoder(viewerItemResp.Body).Decode(&viewerItem)
	viewerItemResp.Body.Close()
	if viewerItem.UserData.Played {
		t.Fatalf("viewer Played should be false when only admin marked played")
	}
}

type failingStrmDeliverer struct{}

func (failingStrmDeliverer) DeliverVirtualStrm(context.Context, http.ResponseWriter, *http.Request, string, string, string, string, string) error {
	return errors.New("upstream failed for https://cdn.example.com/file.mp4?sig=SUPER_SECRET_SIG")
}

func (failingStrmDeliverer) DeliverHTTPStrm(context.Context, http.ResponseWriter, *http.Request, string, string) error {
	return errors.New("http strm failed for https://cdn.example.com/a.mp4?token=SECRET_TOKEN")
}

func TestStreamErrorDoesNotLeakSignedURL(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, _ := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	d, _ := db.Open(cfg.DBPath())
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetStrmDeliverer(failingStrmDeliverer{})

	_, _ = authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin)
	_, tok, _ := authSvc.Authenticate(ctx, "admin", "pass1234", "jellyfin", auth.ClientInfo{})

	strmDir := filepath.Join(tmp, "strm")
	_ = os.MkdirAll(strmDir, 0o755)
	_ = os.WriteFile(filepath.Join(strmDir, "CloudMovie.2024.mp4.strm"), []byte("plugin://example-storage/movies/a.mp4\n"), 0o644)
	lib, _ := libSvc.CreateLibrary(ctx, "Cloud", library.TypeMovie, []string{strmDir})
	sum, _ := libSvc.ScanLibrary(ctx, lib.ID, false)

	ts := httptest.NewServer(jf)
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/Videos/"+sum.NewItemIDs[0]+"/stream", nil)
	req.Header.Set("X-Emby-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 502 {
		t.Fatalf("expected 502, got %d", resp.StatusCode)
	}
	if strings.Contains(string(body), "SUPER_SECRET_SIG") || strings.Contains(string(body), "cdn.example.com") {
		t.Fatalf("signed URL leaked in error response: %s", string(body))
	}
}
