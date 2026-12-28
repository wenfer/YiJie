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
