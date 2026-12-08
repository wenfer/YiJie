package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

type fakeVirtualStrmDeliverer struct{}

func (f *fakeVirtualStrmDeliverer) DeliverVirtualStrm(_ context.Context, w http.ResponseWriter, _ *http.Request, _ string, _ string, pluginID, fileID, _ string) error {
	w.Header().Set("X-Plugin-ID", pluginID)
	w.WriteHeader(http.StatusFound)
	_, _ = io.WriteString(w, "virtual:"+fileID)
	return nil
}

func (f *fakeVirtualStrmDeliverer) DeliverHTTPStrm(_ context.Context, w http.ResponseWriter, r *http.Request, _ string, targetURL string) error {
	http.Redirect(w, r, targetURL, http.StatusFound)
	return nil
}

func writeTestPosterPNG(t *testing.T, p string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 220, A: 255})
		}
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func readSelfVmRSSBytes(t *testing.T) int64 {
	t.Helper()
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					kb, _ := strconv.ParseInt(fields[1], 10, 64)
					return kb * 1024
				}
			}
		}
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.Sys)
}

func TestJellyfinStandardSpecSelfClosureD07D08D19D20(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}

	// Pick a free ephemeral UDP port for deterministic FR-14 UDP LAN discovery test.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udpPort := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()

	_ = cfg.Update(func(c *config.Config) error {
		c.EnableUDPDiscovery = true
		c.UDPPort = udpPort
		c.ListenAddr = ":8096"
		return nil
	})
	if err := StartUDPDiscovery(ctx, cfg, nil); err != nil {
		t.Fatalf("StartUDPDiscovery failed: %v", err)
	}

	// 1. D07 UDP LAN discovery check (FR-14).
	uconn, err := net.DialTimeout("udp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(udpPort)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer uconn.Close()
	_ = uconn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := uconn.Write([]byte("who is JellyfinServer?")); err != nil {
		t.Fatal(err)
	}
	var buf [1024]byte
	n, err := uconn.Read(buf[:])
	if err != nil {
		t.Fatalf("UDP discovery read failed: %v", err)
	}
	var disc discoveryResponse
	if err := json.Unmarshal(buf[:n], &disc); err != nil {
		t.Fatalf("invalid discovery JSON %q: %v", string(buf[:n]), err)
	}
	if disc.Id != cfg.Get().ServerID || disc.Name != "YiJie" || !strings.Contains(disc.Address, ":8096") {
		t.Fatalf("unexpected UDP discovery payload: %+v", disc)
	}

	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	user, err := authSvc.CreateUser(ctx, "specuser", "Pass1234!", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := authSvc.Authenticate(ctx, "specuser", "Pass1234!", "jellyfin", auth.ClientInfo{
		ClientName: "Jellyfin Web", DeviceName: "Linux", DeviceID: "dev-spec",
	})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Real local mp4 + poster.png + external .zh.srt + all 3 strm variants.
	localMP4 := filepath.Join(mediaDir, "SpecLocal.2024.mp4")
	_ = os.WriteFile(localMP4, bytes.Repeat([]byte("0123456789ABCDEF"), 256), 0o644)
	writeTestPosterPNG(t, filepath.Join(mediaDir, "SpecLocal.2024-poster.png"), 300, 450)
	_ = os.WriteFile(filepath.Join(mediaDir, "SpecLocal.2024.zh.srt"), []byte("1\n00:00:00,000 --> 00:00:02,000\n标准字幕\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "SpecHTTP.2024.strm"), []byte("https://cdn.example.com/spec/movie.mkv\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "SpecMount.2024.strm"), []byte(localMP4+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "SpecVirtual.2024.strm"), []byte("plugin://example-storage/movies/spec.mkv\n"), 0o644)

	libSvc := library.NewService(d.DB, cfg, events)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) < 4 {
		t.Fatalf("scan expected >=4 items (local + 3 strm), got sum=%+v err=%v", sum, err)
	}

	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetStrmDeliverer(&fakeVirtualStrmDeliverer{})
	ts := httptest.NewServer(jf)
	defer ts.Close()

	// Find scanned items by title via Jellyfin Search/Items API (D07).
	getJSON := func(path string) map[string]any {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("X-Emby-Token", token)
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	searchRes := getJSON("/Users/" + user.ID + "/Items?SearchTerm=SpecLocal&Recursive=true")
	items, _ := searchRes["Items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 item for SearchTerm=SpecLocal, got %+v", searchRes)
	}
	localID := items[0].(map[string]any)["Id"].(string)

	// 2. D07 Image resize check (maxWidth=120 -> width <= 120).
	imgResp, err := http.Get(ts.URL + "/Items/" + localID + "/Images/Primary?maxWidth=120")
	if err != nil {
		t.Fatal(err)
	}
	imgCfg, _, err := image.DecodeConfig(imgResp.Body)
	_ = imgResp.Body.Close()
	if err != nil || imgResp.StatusCode != http.StatusOK || imgCfg.Width > 120 {
		t.Fatalf("expected resized image width<=120, status=%d width=%d err=%v", imgResp.StatusCode, imgCfg.Width, err)
	}

	// 3. D08 3x strm + local Range 206 + NFR-02 first-byte check (< 3s).
	noRedirClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	measureStream := func(itemTitle string, headers map[string]string, wantStatus int) *http.Response {
		sr := getJSON("/Users/" + user.ID + "/Items?SearchTerm=" + itemTitle + "&Recursive=true")
		arr := sr["Items"].([]any)
		id := arr[0].(map[string]any)["Id"].(string)
		start := time.Now()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/Videos/"+id+"/stream?Static=true", nil)
		req.Header.Set("X-Emby-Token", token)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := noRedirClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(start)
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s expected status %d, got %d", itemTitle, wantStatus, resp.StatusCode)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("%s violated NFR-02 first-byte latency <=3s: %v", itemTitle, elapsed)
		}
		return resp
	}

	rLocal := measureStream("SpecLocal", map[string]string{"Range": "bytes=0-127"}, http.StatusPartialContent)
	_ = rLocal.Body.Close()
	rMount := measureStream("SpecMount", map[string]string{"Range": "bytes=16-63"}, http.StatusPartialContent)
	_ = rMount.Body.Close()
	rHTTP := measureStream("SpecHTTP", nil, http.StatusFound)
	if loc := rHTTP.Header.Get("Location"); loc != "https://cdn.example.com/spec/movie.mkv" {
		t.Fatalf("expected http_strm 302 Location, got %q", loc)
	}
	_ = rHTTP.Body.Close()
	rVirt := measureStream("SpecVirtual", nil, http.StatusFound)
	_ = rVirt.Body.Close()

	// 4. D20 fault resilience: missing root triggers MOUNT_UNAVAILABLE alert WITHOUT deleting DB rows.
	_ = os.RemoveAll(mediaDir)
	_, _ = libSvc.ScanLibrary(ctx, lib.ID, false)
	var itemCount int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_items WHERE library_id = ?`, lib.ID).Scan(&itemCount)
	if itemCount < 4 {
		t.Fatalf("expected missing mount NOT to delete DB items, got %d", itemCount)
	}
	var alertCount int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM system_alerts WHERE code = 'MOUNT_UNAVAILABLE'`).Scan(&alertCount)
	if alertCount == 0 {
		t.Fatalf("expected MOUNT_UNAVAILABLE alert when root disappears")
	}

	// 5. D20 bare-metal RSS bound check (NFR-04 <= 300 MiB).
	rss := readSelfVmRSSBytes(t)
	t.Logf("Host Linux process VmRSS = %.2f MiB (NFR-04 budget <= 300 MiB)", float64(rss)/(1024*1024))
	if rss == 0 || rss > 300*1024*1024 {
		t.Fatalf("unexpected VmRSS %d bytes", rss)
	}
}
