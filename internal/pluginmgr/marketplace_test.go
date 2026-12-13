package pluginmgr

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/sdk/pluginv2"
)

func buildMarketplaceTestTarGz(t *testing.T, m pluginv2.Manifest) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	manifestBytes, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name: "manifest.json",
		Mode: 0o644,
		Size: int64(len(manifestBytes)),
	}); err != nil {
		t.Fatalf("write manifest header: %v", err)
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		t.Fatalf("write manifest body: %v", err)
	}

	binBody := []byte("#!/bin/sh\necho ok\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: m.Entrypoint,
		Mode: 0o755,
		Size: int64(len(binBody)),
	}); err != nil {
		t.Fatalf("write entrypoint header: %v", err)
	}
	if _, err := tw.Write(binBody); err != nil {
		t.Fatalf("write entrypoint body: %v", err)
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func setupMarketplaceTestManager(t *testing.T) (*Manager, *config.Manager) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatalf("NewManager config: %v", err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1", "localhost"}
		return nil
	}); err != nil {
		t.Fatalf("update AllowedLANHosts: %v", err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	pm := NewManager(d.DB, cfg, nil, nil)
	pm.marketPlatform = "linux/amd64"
	t.Cleanup(pm.ShutdownAll)
	return pm, cfg
}

func TestCompareVersionAndApplyMirrorPrefix(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"26.50.10", "26.50.2", 1},
		{"26.50.2", "26.50.10", -1},
		{"v1.2.0", "1.2.0", 0},
		{"1.2", "1.2.0", 0},
		{"26.50.1", "dev", 1},
		{"dev", "26.50.1", -1},
		{"dev", "dev", 0},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"1.0.0-rc.2", "1.0.0-rc.10", -1},
	}
	for _, tc := range cases {
		if got := compareVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersion(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}

	gotGH := applyMirrorPrefix("https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json", "https://gh-proxy.com/")
	wantGH := "https://gh-proxy.com/https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json"
	if gotGH != wantGH {
		t.Fatalf("applyMirrorPrefix GitHub = %q, want %q", gotGH, wantGH)
	}

	gotNonGH := applyMirrorPrefix("https://example.com/registry.json", "https://gh-proxy.com")
	if gotNonGH != "https://example.com/registry.json" {
		t.Fatalf("expected non-GitHub URL unchanged, got %q", gotNonGH)
	}

	gotAlready := applyMirrorPrefix(wantGH, "https://gh-proxy.com")
	if gotAlready != wantGH {
		t.Fatalf("expected already-prefixed URL unchanged, got %q", gotAlready)
	}

	catCases := []struct {
		explicit string
		caps     []string
		want     string
	}{
		{"Datasource", []string{pluginv2.CapabilityTransfer}, "datasource"},
		{" DOWNLOADER ", []string{pluginv2.CapabilityStorage}, "downloader"},
		{"", []string{pluginv2.CapabilityStorage, pluginv2.CapabilityTransfer}, "datasource"},
		{"", []string{pluginv2.CapabilityCatalog}, "datasource"},
		{"", []string{pluginv2.CapabilityResolver}, "datasource"},
		{"", []string{pluginv2.CapabilityTransfer}, "downloader"},
		{"", nil, ""},
	}
	for _, tc := range catCases {
		if got := resolvePluginCategory(tc.explicit, tc.caps); got != tc.want {
			t.Errorf("resolvePluginCategory(%q, %v) = %q, want %q", tc.explicit, tc.caps, got, tc.want)
		}
	}
}

func TestMarketplaceEndToEndInstallUpgradeAndGuards(t *testing.T) {
	ctx := context.Background()
	pm, _ := setupMarketplaceTestManager(t)

	now := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	pm.WithClock(func() time.Time { return now })

	mV1 := pluginv2.Manifest{
		ID:              "demo-storage",
		Name:            "Demo Storage",
		Version:         "26.50.1",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "demo-plugin",
		Description:     "v1",
		Capabilities:    []string{pluginv2.CapabilityStorage},
	}
	mV2 := mV1
	mV2.Version = "26.50.2"
	mV2.Description = "v2"

	mMismatchID := mV1
	mMismatchID.ID = "wrong-plugin-id"

	arcV1, shaV1 := buildMarketplaceTestTarGz(t, mV1)
	arcV2, shaV2 := buildMarketplaceTestTarGz(t, mV2)
	arcMismatch, shaMismatch := buildMarketplaceTestTarGz(t, mMismatchID)

	var (
		regHits        atomic.Int32
		activeRegistry atomic.Value
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/registry.json":
			regHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(activeRegistry.Load().([]byte))
		case "/releases/demo-v1-linux-amd64.tar.gz":
			_, _ = w.Write(arcV1)
		case "/releases/demo-v2-linux-amd64.tar.gz":
			_, _ = w.Write(arcV2)
		case "/releases/bad-sha-linux-amd64.tar.gz":
			_, _ = w.Write([]byte("corrupted archive bytes"))
		case "/releases/mismatch-linux-amd64.tar.gz":
			_, _ = w.Write(arcMismatch)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	setRegistry := func(rel string, plugins []RegistryPlugin) {
		reg := Registry{
			SchemaVersion: 1,
			GeneratedAt:   now.Format(time.RFC3339),
			Release:       rel,
			Plugins:       plugins,
		}
		raw, _ := json.Marshal(reg)
		activeRegistry.Store(raw)
	}

	setRegistry("26.50.1", []RegistryPlugin{
		{
			ID:              "demo-storage",
			Name:            "Demo Storage",
			Version:         "26.50.1",
			ContractVersion: pluginv2.ContractVersion,
			Category:        "datasource",
			Capabilities:    []string{pluginv2.CapabilityStorage},
			Assets: map[string]RegistryAsset{
				"linux/amd64": {URL: "demo-v1-linux-amd64.tar.gz", SHA256: shaV1, Size: int64(len(arcV1))},
			},
		},
		{
			ID:              "arm-only",
			Name:            "ARM Only",
			Version:         "26.50.1",
			ContractVersion: pluginv2.ContractVersion,
			Capabilities:    []string{pluginv2.CapabilityTransfer},
			Assets: map[string]RegistryAsset{
				"linux/arm64": {URL: "arm-only.tar.gz", SHA256: shaV1, Size: 100},
			},
		},
		{
			ID:              "legacy-v1",
			Name:            "Legacy",
			Version:         "1.0.0",
			ContractVersion: "1.0",
			Capabilities:    []string{pluginv2.CapabilityStorage},
			Assets: map[string]RegistryAsset{
				"linux/amd64": {URL: "demo-v1-linux-amd64.tar.gz", SHA256: shaV1, Size: 100},
			},
		},
		{
			ID:              "bad-sha",
			Name:            "Bad SHA",
			Version:         "26.50.1",
			ContractVersion: pluginv2.ContractVersion,
			Capabilities:    []string{pluginv2.CapabilityStorage},
			Assets: map[string]RegistryAsset{
				"linux/amd64": {URL: "bad-sha-linux-amd64.tar.gz", SHA256: shaV1, Size: 100},
			},
		},
		{
			ID:              "mismatch-plugin",
			Name:            "Mismatch ID",
			Version:         "26.50.1",
			ContractVersion: pluginv2.ContractVersion,
			Capabilities:    []string{pluginv2.CapabilityStorage},
			Assets: map[string]RegistryAsset{
				"linux/amd64": {URL: "mismatch-linux-amd64.tar.gz", SHA256: shaMismatch, Size: int64(len(arcMismatch))},
			},
		},
	})

	// Reject SSRF / invalid scheme source updates.
	if err := pm.UpdateMarketplaceSource("http://169.254.169.254/latest/meta-data", ""); err == nil {
		t.Fatalf("expected SSRF metadata URL rejected")
	}
	if err := pm.UpdateMarketplaceSource("ftp://example.com/registry.json", ""); err == nil {
		t.Fatalf("expected non-http scheme rejected")
	}

	if err := pm.UpdateMarketplaceSource(srv.URL+"/releases/registry.json", ""); err != nil {
		t.Fatalf("UpdateMarketplaceSource failed: %v", err)
	}

	// 1. First list hits server, second list within 5m hits cache.
	resp1, err := pm.ListMarketplace(ctx, false)
	if err != nil {
		t.Fatalf("ListMarketplace failed: %v", err)
	}
	if regHits.Load() != 1 {
		t.Fatalf("expected 1 registry fetch, got %d", regHits.Load())
	}
	if _, err := pm.ListMarketplace(ctx, false); err != nil {
		t.Fatalf("cached ListMarketplace failed: %v", err)
	}
	if regHits.Load() != 1 {
		t.Fatalf("expected cache hit (still 1 fetch), got %d", regHits.Load())
	}

	// Legacy v1 plugin is filtered out; arm-only has compatible=false; demo-storage has not_installed.
	itemByID := map[string]MarketplaceItem{}
	for _, it := range resp1.Items {
		itemByID[it.ID] = it
	}
	if _, ok := itemByID["legacy-v1"]; ok {
		t.Fatalf("expected legacy contract_version 1.0 filtered out")
	}
	if itemByID["arm-only"].Compatible {
		t.Fatalf("expected arm-only compatible=false on linux/amd64")
	}
	if itemByID["arm-only"].Category != "downloader" {
		t.Fatalf("expected arm-only derived category=downloader, got %q", itemByID["arm-only"].Category)
	}
	if !itemByID["demo-storage"].Compatible || itemByID["demo-storage"].State != "not_installed" || itemByID["demo-storage"].Category != "datasource" {
		t.Fatalf("unexpected demo-storage item: %+v", itemByID["demo-storage"])
	}

	// 2. SHA256 mismatch and manifest ID mismatch must be rejected.
	if _, err := pm.InstallFromMarketplace(ctx, "bad-sha"); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected SHA256 error for bad-sha, got %v", err)
	}
	if _, err := pm.InstallFromMarketplace(ctx, "mismatch-plugin"); err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("expected ID mismatch error, got %v", err)
	}

	// 3. Install demo-storage v26.50.1 -> state becomes installed.
	rec, err := pm.InstallFromMarketplace(ctx, "demo-storage")
	if err != nil {
		t.Fatalf("InstallFromMarketplace v1 failed: %v", err)
	}
	if rec.Version != "26.50.1" {
		t.Fatalf("expected installed version 26.50.1, got %s", rec.Version)
	}
	resp2, err := pm.ListMarketplace(ctx, false)
	if err != nil {
		t.Fatalf("ListMarketplace after install failed: %v", err)
	}
	for _, it := range resp2.Items {
		if it.ID == "demo-storage" && it.State != "installed" {
			t.Fatalf("expected state=installed after install, got %s", it.State)
		}
	}

	// 4. Publish v26.50.2 and force refresh -> state becomes update_available -> upgrade succeeds.
	setRegistry("26.50.2", []RegistryPlugin{
		{
			ID:              "demo-storage",
			Name:            "Demo Storage",
			Version:         "26.50.2",
			ContractVersion: pluginv2.ContractVersion,
			Capabilities:    []string{pluginv2.CapabilityStorage},
			Assets: map[string]RegistryAsset{
				"linux/amd64": {URL: srv.URL + "/releases/demo-v2-linux-amd64.tar.gz", SHA256: shaV2, Size: int64(len(arcV2))},
			},
		},
	})
	resp3, err := pm.ListMarketplace(ctx, true)
	if err != nil || len(resp3.Items) != 1 || resp3.Items[0].State != "update_available" || resp3.Items[0].InstalledVersion != "26.50.1" {
		t.Fatalf("expected update_available after v2 release, got resp=%+v err=%v", resp3, err)
	}

	upgraded, err := pm.InstallFromMarketplace(ctx, "demo-storage")
	if err != nil {
		t.Fatalf("upgrade from marketplace failed: %v", err)
	}
	if upgraded.Version != "26.50.2" {
		t.Fatalf("expected upgraded version 26.50.2, got %s", upgraded.Version)
	}
	resp4, err := pm.ListMarketplace(ctx, false)
	if err != nil || resp4.Items[0].State != "installed" {
		t.Fatalf("expected state=installed after upgrade, got resp=%+v err=%v", resp4, err)
	}
}

func TestMarketplaceMirrorRedirectReadStallAndAsyncInstall(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	pm.marketReadStallTimeout = 120 * time.Millisecond

	m := pluginv2.Manifest{
		ID:              "arm-plugin",
		Name:            "ARM Plugin",
		Version:         "26.50.5",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "arm-plugin",
		Capabilities:    []string{pluginv2.CapabilityTransfer},
	}
	arc, sha := buildMarketplaceTestTarGz(t, m)

	var mirrorHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			reg := Registry{
				SchemaVersion: 1,
				GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
				Release:       "26.50.5",
				Plugins: []RegistryPlugin{
					{
						ID:              "arm-plugin",
						Name:            "ARM Plugin",
						Version:         "26.50.5",
						ContractVersion: pluginv2.ContractVersion,
						Capabilities:    []string{pluginv2.CapabilityTransfer},
						Assets: map[string]RegistryAsset{
							"linux/amd64": {URL: "/asset.tar.gz", SHA256: sha, Size: int64(len(arc))},
							"linux/arm64": {URL: "/asset.tar.gz", SHA256: sha, Size: int64(len(arc))},
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(reg)
		case "/asset.tar.gz":
			_, _ = w.Write(arc)
		case "/stall.tar.gz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0x1f, 0x8b})
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		case "/mirror/https://release-assets.githubusercontent.com/sub.tar.gz":
			mirrorHits.Add(1)
			_, _ = w.Write(arc)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Verify CheckRedirect preserves mirror prefix onto GitHub CDN hosts.
	guard := pm.newMarketplaceGuard()
	dlCli := pm.marketplaceDownloadClient(guard, srv.URL+"/mirror/", 5*time.Second)
	req := httptest.NewRequest(http.MethodGet, srv.URL+"/asset.tar.gz", nil)
	via := []*http.Request{httptest.NewRequest(http.MethodGet, srv.URL+"/mirror/https://github.com/wenfer/YiJie-plugins/releases/download/x/a.tar.gz", nil)}
	redirReq, err := http.NewRequest(http.MethodGet, "https://release-assets.githubusercontent.com/sub.tar.gz", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := dlCli.CheckRedirect(redirReq, via); err != nil {
		t.Fatalf("CheckRedirect failed: %v", err)
	}
	wantRedir := srv.URL + "/mirror/https://release-assets.githubusercontent.com/sub.tar.gz"
	if redirReq.URL.String() != wantRedir {
		t.Fatalf("expected mirror-preserved redirect %q, got %q (orig %q)", wantRedir, redirReq.URL.String(), req.URL.String())
	}

	// 2. Read-stall watchdog aborts hung downloads promptly without waiting 5 minutes.
	start := time.Now()
	if _, err := pm.downloadAndVerifyAsset(context.Background(), guard, srv.URL+"/stall.tar.gz", "", ".tar.gz", sha); err == nil || !strings.Contains(err.Error(), "卡住") {
		t.Fatalf("expected read-stall error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("expected stalled download to fail fast, took %v", elapsed)
	}

	// 3. Async install lifecycle completes and reports succeeded with live progress & logs.
	if err := pm.UpdateMarketplaceSource(srv.URL+"/registry.json", ""); err != nil {
		t.Fatal(err)
	}
	st, err := pm.StartInstallFromMarketplaceAsync("arm-plugin")
	if err != nil || st.Status != "running" || st.TaskID == "" {
		t.Fatalf("StartInstallFromMarketplaceAsync unexpected: st=%+v err=%v", st, err)
	}

	snap, ch, cancel, ok := pm.SubscribeInstallTask(st.TaskID)
	if !ok {
		t.Fatalf("SubscribeInstallTask(%q) returned ok=false", st.TaskID)
	}
	defer cancel()

	var finalState MarketplaceInstallState
	if snap.Status == "succeeded" || snap.Status == "failed" {
		finalState = snap
	} else {
		timeout := time.After(5 * time.Second)
	loop:
		for {
			select {
			case upd, open := <-ch:
				if !open {
					break loop
				}
				finalState = upd
				if upd.Status == "succeeded" || upd.Status == "failed" {
					break loop
				}
			case <-timeout:
				t.Fatalf("async install stream did not finish before deadline")
			}
		}
	}
	if finalState.Status != "succeeded" {
		t.Fatalf("async install failed: %+v", finalState)
	}
	if finalState.Progress != 100 || finalState.DownloadedBytes <= 0 || len(finalState.Logs) < 3 {
		t.Fatalf("expected progress=100, downloaded_bytes>0 and logs>=3, got %+v", finalState)
	}
	cur, ok := pm.GetMarketplaceInstallState("arm-plugin")
	if !ok || cur.TaskID != st.TaskID || cur.Status != "succeeded" {
		t.Fatalf("GetMarketplaceInstallState mismatch: cur=%+v ok=%v", cur, ok)
	}
}

func TestArchiveAsyncInstallProgressAndFailureStream(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	m := pluginv2.Manifest{
		ID:              "local-async-plugin",
		Name:            "Local Async Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "local-async-plugin",
		Capabilities:    []string{pluginv2.CapabilityStorage},
	}
	arc, _ := buildMarketplaceTestTarGz(t, m)
	tmpFile := filepath.Join(t.TempDir(), "local-async-plugin.tar.gz")
	if err := os.WriteFile(tmpFile, arc, 0o644); err != nil {
		t.Fatal(err)
	}

	cleaned := make(chan struct{}, 1)
	st, err := pm.StartInstallFromArchiveAsync(tmpFile, "local-async-plugin.tar.gz", "upload", func() {
		select {
		case cleaned <- struct{}{}:
		default:
		}
	})
	if err != nil || st.TaskID == "" {
		t.Fatalf("StartInstallFromArchiveAsync failed: st=%+v err=%v", st, err)
	}

	snap, ch, cancel, ok := pm.SubscribeInstallTask(st.TaskID)
	if !ok {
		t.Fatalf("SubscribeInstallTask failed")
	}
	defer cancel()

	final := snap
	if final.Status != "succeeded" && final.Status != "failed" {
		timeout := time.After(5 * time.Second)
		for upd := range ch {
			final = upd
			if upd.Status == "succeeded" || upd.Status == "failed" {
				break
			}
			select {
			case <-timeout:
				t.Fatalf("archive async install timeout")
			default:
			}
		}
	}
	if final.Status != "succeeded" || final.Progress != 100 || final.PluginID != "local-async-plugin" {
		t.Fatalf("unexpected archive install final state: %+v", final)
	}
	select {
	case <-cleaned:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected cleanup callback to be invoked")
	}

	// Failure case: invalid archive path should emit failed state with error log and close stream.
	badSt, err := pm.StartInstallFromArchiveAsync(filepath.Join(t.TempDir(), "missing.tar.gz"), "missing.tar.gz", "path", nil)
	if err != nil {
		t.Fatalf("StartInstallFromArchiveAsync(missing) unexpected sync err: %v", err)
	}
	badSnap, badCh, badCancel, ok := pm.SubscribeInstallTask(badSt.TaskID)
	if !ok {
		t.Fatalf("SubscribeInstallTask(bad) failed")
	}
	defer badCancel()
	badFinal := badSnap
	if badFinal.Status != "failed" {
		for upd := range badCh {
			badFinal = upd
		}
	}
	if badFinal.Status != "failed" || badFinal.Error == "" || len(badFinal.Logs) == 0 {
		t.Fatalf("expected failed state with error and logs, got %+v", badFinal)
	}
}
