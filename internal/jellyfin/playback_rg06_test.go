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
)

// setupRG06Fixture mounts one cloud virtual source whose provider declares
// Mode=redirect with no forced headers, i.e. the plugin explicitly opts into
// 302 direct-link delivery.
func setupRG06Fixture(t *testing.T, upstreamBody string) (*httptest.Server, string, string, string, *delivery.Engine) {
	t.Helper()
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
	t.Cleanup(func() { d.Close() })

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	wg := kernel.NewWorkGraph(d.DB, nil)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	delEng := delivery.NewEngine(delivery.Options{
		DB: d.DB,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return cfg.Get().AllowedLANHosts },
		},
		Resolver: stubStreamResolver(func(_ context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
			return &delivery.ResolvedStream{
				URL:       upstream.URL + "/" + req.RemoteRef,
				Mode:      delivery.ModeRedirect, // provider opts into 302
				ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, nil
		}),
	})

	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetDeliveryEngine(delEng)
	jf.SetWorkGraph(wg)

	if _, err := authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	mediaDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "RG06Fixture",
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "999906"},
	})
	if err != nil {
		t.Fatal(err)
	}
	vSrc, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  lib.ID,
		ProviderID: "pan-rg06",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "rg06.mp4",
		Priority:   200,
		TechProfile: kernel.TechProfile{
			Container:    "mp4",
			RuntimeTicks: 6000 * 10_000_000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(jf)
	t.Cleanup(ts.Close)

	authBody, _ := json.Marshal(map[string]string{"Username": "admin", "Pw": "pass1234"})
	authReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/Users/AuthenticateByName", bytes.NewReader(authBody))
	authReq.Header.Set("Content-Type", "application/json")
	authReq.Header.Set("X-Emby-Authorization", `MediaBrowser Client="VidHub", Device="iPad", DeviceId="rg06", Version="1.0"`)
	authResp, err := http.DefaultClient.Do(authReq)
	if err != nil || authResp.StatusCode != http.StatusOK {
		t.Fatalf("auth failed: resp=%v err=%v", authResp, err)
	}
	var authOut struct {
		AccessToken string `json:"AccessToken"`
	}
	_ = json.NewDecoder(authResp.Body).Decode(&authOut)
	authResp.Body.Close()

	return ts, authOut.AccessToken, vSrc.ItemID, vSrc.ID, delEng
}

func rg06Do(t *testing.T, ts *httptest.Server, token, path string, followRedirect bool) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Emby-Token", token)
	client := http.DefaultClient
	if !followRedirect {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestRG06StreamForceProxyReentry: a 302 direct link that fails upstream (403)
// must be retryable in-band via ?force_proxy=1 — the client re-enters the same
// stream endpoint and the server proxies instead of redirecting again.
func TestRG06StreamForceProxyReentry(t *testing.T) {
	ts, token, itemID, _, _ := setupRG06Fixture(t, "PROXY_VIA_FORCE_PROXY")

	// Default: provider-declared redirect mode is honored with a 302.
	resp := rg06Do(t, ts, token, "/Videos/"+itemID+"/stream?Static=true", false)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect for provider-declared redirect mode, got %d", resp.StatusCode)
	}

	// Re-entry with force_proxy=1: must proxy through the server (200 body).
	respForce := rg06Do(t, ts, token, "/Videos/"+itemID+"/stream?Static=true&force_proxy=1", false)
	defer respForce.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(respForce.Body)
	if respForce.StatusCode != http.StatusOK || buf.String() != "PROXY_VIA_FORCE_PROXY" {
		t.Fatalf("expected force_proxy=1 re-entry to proxy the stream, got code=%d body=%q", respForce.StatusCode, buf.String())
	}
}

// TestRG08CloudSourceKeptWhenDirectDisabled: disabling direct play must NOT
// eject cloud sources from compatible sources (they cannot transcode anyway —
// ADR-010). The cloud source stays advertised as direct-play-only and the
// client decides, instead of a blanket 400 NoCompatibleStream.
func TestRG08CloudSourceKeptWhenDirectDisabled(t *testing.T) {
	ts, token, itemID, srcID, _ := setupRG06Fixture(t, "OK")

	body := `{"MediaSourceId":"` + srcID + `","EnableDirectPlay":false,"EnableDirectStream":false}`
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/Items/"+itemID+"/PlaybackInfo", bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Emby-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var pbOut PlaybackInfoResponse
	_ = json.NewDecoder(resp.Body).Decode(&pbOut)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with cloud source kept for client decision, got %d (R-G08: no blanket NoCompatibleStream)", resp.StatusCode)
	}
	if len(pbOut.MediaSources) != 1 {
		t.Fatalf("expected the cloud source to remain in MediaSources, got %d", len(pbOut.MediaSources))
	}
	src := pbOut.MediaSources[0]
	if !src.SupportsDirectPlay || src.SupportsTranscoding || src.TranscodingUrl != "" {
		t.Fatalf("cloud source must stay direct-play-only (SupportsTranscoding=false), got %+v", src)
	}
}

type stubProxyCapableStrm struct {
	httpRedirectCalls    int
	httpProxyCalls       int
	virtualRedirectCalls int
	virtualProxyCalls    int
}

func (s *stubProxyCapableStrm) DeliverHTTPStrm(_ context.Context, w http.ResponseWriter, _ *http.Request, _, targetURL string) error {
	s.httpRedirectCalls++
	w.Header().Set("Location", targetURL)
	w.WriteHeader(http.StatusFound)
	return nil
}

func (s *stubProxyCapableStrm) DeliverHTTPStrmProxy(_ context.Context, w http.ResponseWriter, _ *http.Request, _, _ string) error {
	s.httpProxyCalls++
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("HTTP_STRM_PROXIED"))
	return nil
}

func (s *stubProxyCapableStrm) DeliverVirtualStrm(_ context.Context, w http.ResponseWriter, _ *http.Request, _, _, _, _, _ string) error {
	s.virtualRedirectCalls++
	w.Header().Set("Location", "https://cdn.example.com/v.mp4")
	w.WriteHeader(http.StatusFound)
	return nil
}

func (s *stubProxyCapableStrm) DeliverVirtualStrmProxy(_ context.Context, w http.ResponseWriter, _ *http.Request, _, _, _, _, _ string) error {
	s.virtualProxyCalls++
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("VIRTUAL_STRM_PROXIED"))
	return nil
}

// TestRG06StrmFallbackHonorsForceProxy verifies that when Server.delivery is nil
// and Server falls back to s.strm, ?force_proxy=1 routes to DeliverHTTPStrmProxy
// and DeliverVirtualStrmProxy instead of dropping ForceProxy.
func TestRG06StrmFallbackHonorsForceProxy(t *testing.T) {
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
	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	stub := &stubProxyCapableStrm{}
	jf.SetStrmDeliverer(stub)

	if _, err := authSvc.CreateUser(ctx, "admin", "pass1234", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "admin", "pass1234", "jellyfin", auth.ClientInfo{ClientName: "VidHub"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib-strm','Strm','movie','[]',?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, created_at, updated_at) VALUES
		('itm-http','lib-strm','Movie','HttpStrm',?,?),
		('itm-virt','lib-strm','Movie','VirtStrm',?,?)
	`, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, work_id, provider_id, source_kind, remote_ref, file_path, kind, strm_target, plugin_id, plugin_file_id, container, priority, health_state, missing, created_at, updated_at) VALUES
		('src-http','itm-http','lib-strm',NULL,'http','virtual','https://cdn.example.com/a.mp4','/a.strm','http_strm','https://cdn.example.com/a.mp4','','','mp4',100,'healthy',0,?,?),
		('src-virt','itm-virt','lib-strm',NULL,'pan115','virtual','fid-1','/b.strm','virtual_strm','','pan115','fid-1','mp4',100,'healthy',0,?,?)
	`, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	// 1. http_strm default -> 302 redirect; ?force_proxy=1 -> proxy
	r1 := rg06Do(t, ts, tok, "/Videos/itm-http/stream?Static=true", false)
	r1.Body.Close()
	if r1.StatusCode != http.StatusFound || stub.httpRedirectCalls != 1 {
		t.Fatalf("http_strm default: code=%d redirectCalls=%d", r1.StatusCode, stub.httpRedirectCalls)
	}
	r2 := rg06Do(t, ts, tok, "/Videos/itm-http/stream?Static=true&force_proxy=1", false)
	var b2 bytes.Buffer
	_, _ = b2.ReadFrom(r2.Body)
	r2.Body.Close()
	if r2.StatusCode != http.StatusOK || b2.String() != "HTTP_STRM_PROXIED" || stub.httpProxyCalls != 1 {
		t.Fatalf("http_strm force_proxy=1: code=%d body=%q proxyCalls=%d", r2.StatusCode, b2.String(), stub.httpProxyCalls)
	}

	// 2. virtual_strm default -> 302 redirect; ?force_proxy=1 -> proxy
	r3 := rg06Do(t, ts, tok, "/Videos/itm-virt/stream?Static=true", false)
	r3.Body.Close()
	if r3.StatusCode != http.StatusFound || stub.virtualRedirectCalls != 1 {
		t.Fatalf("virtual_strm default: code=%d redirectCalls=%d", r3.StatusCode, stub.virtualRedirectCalls)
	}
	r4 := rg06Do(t, ts, tok, "/Videos/itm-virt/stream?Static=true&force_proxy=1", false)
	var b4 bytes.Buffer
	_, _ = b4.ReadFrom(r4.Body)
	r4.Body.Close()
	if r4.StatusCode != http.StatusOK || b4.String() != "VIRTUAL_STRM_PROXIED" || stub.virtualProxyCalls != 1 {
		t.Fatalf("virtual_strm force_proxy=1: code=%d body=%q proxyCalls=%d", r4.StatusCode, b4.String(), stub.virtualProxyCalls)
	}
}
