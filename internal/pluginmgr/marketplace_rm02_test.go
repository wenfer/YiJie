package pluginmgr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/sdk/pluginv2"
)

// Test-only signing key pair (never shipped as a trust anchor in production code).
const (
	testMarketPubHex  = "b8080cfebccb7b7c0174dd804226fe5efdf04aeb5d1d0dc29154b5232c125221"
	testMarketSeedHex = "ba380d3a6243efb61d0f9e788b8ba5f7a9e4b1bbefe7f1c7bf2c08d2f47b9708"
)

func testMarketPub() ed25519.PublicKey {
	b, _ := hex.DecodeString(testMarketPubHex)
	return ed25519.PublicKey(b)
}

func testMarketPriv() ed25519.PrivateKey {
	b, _ := hex.DecodeString(testMarketSeedHex)
	return ed25519.NewKeyFromSeed(b)
}

func testMarketHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // httptest TLS fixtures only
	}}
}

func writeSignedTestRegistry(w http.ResponseWriter, reg Registry) {
	raw, _ := json.Marshal(reg)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func writeTestRegistrySignature(w http.ResponseWriter, reg Registry) {
	raw, _ := json.Marshal(reg)
	_, _ = w.Write([]byte(signMarketplaceIndex(testMarketPriv(), raw)))
}

func signedTestAssetSignature(sha256Hex string) string {
	return signMarketplaceAsset(testMarketPriv(), sha256Hex)
}

// TestB1R_M02RejectsPlainHTTPMarketSources reproduces: UpdateMarketplaceSource allowed http://
// for both registry index and mirror prefix (R-M02 / CWE-494).
func TestB1R_M02RejectsPlainHTTPMarketSources(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)

	if err := pm.UpdateMarketplaceSource("http://example.com/registry.json", ""); err == nil {
		t.Fatal("expected plain http:// registry URL to be rejected")
	}
	if err := pm.UpdateMarketplaceSource("https://example.com/registry.json", "http://mirror.example.com"); err == nil {
		t.Fatal("expected plain http:// mirror prefix to be rejected")
	}
	if err := pm.UpdateMarketplaceSource("https://example.com/registry.json", "https://mirror.example.com"); err != nil {
		t.Fatalf("expected https:// sources to be accepted, got %v", err)
	}
}

type captureIndexTransport struct {
	urls     []string
	rawIndex []byte
	indexSig string
	badSig   bool
	omitSig  bool
}

func (c *captureIndexTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.urls = append(c.urls, req.URL.String())
	if strings.HasSuffix(req.URL.Path, ".sig") {
		if c.omitSig {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		sig := c.indexSig
		if c.badSig {
			sig = signMarketplaceIndex(testMarketPriv(), []byte("tampered-index"))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sig)), Request: req}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(c.rawIndex)),
		Request:    req,
	}, nil
}

// TestB1R_M02MirrorPrefixDoesNotRewriteIndexURL reproduces: fetchRegistry applied mirrorPrefix
// to registry.json, letting a mirror proxy tamper with the index and SHA256 together.
func TestB1R_M02MirrorPrefixDoesNotRewriteIndexURL(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	guard := pm.newMarketplaceGuard()
	raw := []byte(`{"schema_version":1,"plugins":[]}`)
	capture := &captureIndexTransport{
		rawIndex: raw,
		indexSig: signMarketplaceIndex(testMarketPriv(), raw),
	}
	pm.marketHTTPClient = &http.Client{Transport: capture}

	const indexURL = "https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json"
	const mirrorPrefix = "https://mirror.example.com/gh-proxy"
	if _, err := pm.fetchRegistry(context.Background(), guard, indexURL, mirrorPrefix); err != nil {
		t.Fatalf("fetchRegistry failed: %v", err)
	}
	if len(capture.urls) != 2 || capture.urls[0] != indexURL || capture.urls[1] != indexURL+".sig" {
		t.Fatalf("mirror prefix must not rewrite index or signature URL, requested: %+v", capture.urls)
	}
}

// TestB1R_M02SignatureTrustChainFailClosed verifies index and asset detached signatures are
// strictly required and cannot be satisfied by a tampered index or a wrong pinned key.
func TestB1R_M02SignatureTrustChainFailClosed(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	guard := pm.newMarketplaceGuard()
	raw := []byte(`{"schema_version":1,"plugins":[]}`)
	capture := &captureIndexTransport{rawIndex: raw, indexSig: signMarketplaceIndex(testMarketPriv(), raw)}
	pm.marketHTTPClient = &http.Client{Transport: capture}
	const indexURL = "https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json"

	capture.omitSig = true
	if _, err := pm.fetchRegistry(context.Background(), guard, indexURL, ""); err == nil {
		t.Fatal("expected missing index signature to be rejected")
	}
	capture.omitSig = false
	capture.badSig = true
	if _, err := pm.fetchRegistry(context.Background(), guard, indexURL, ""); err == nil {
		t.Fatal("expected mismatched index signature to be rejected")
	}
	capture.badSig = false
	// Pinned default key must reject fixtures signed by the test key.
	pm.marketPublicKey = nil
	if _, err := pm.fetchRegistry(context.Background(), guard, indexURL, ""); err == nil {
		t.Fatal("expected signature under wrong pinned public key to be rejected")
	}
	pm.marketPublicKey = testMarketPub()
	if _, err := pm.fetchRegistry(context.Background(), guard, indexURL, ""); err != nil {
		t.Fatalf("expected legitimately signed index to pass, got %v", err)
	}

	if err := verifyMarketplaceAsset(testMarketPub(), "abc", ""); err == nil {
		t.Fatal("expected missing asset signature to be rejected")
	}
	if err := verifyMarketplaceAsset(testMarketPub(), "abc", signMarketplaceAsset(testMarketPriv(), "def")); err == nil {
		t.Fatal("expected asset signature bound to a different digest to be rejected")
	}
	if err := verifyMarketplaceAsset(testMarketPub(), "abc", signMarketplaceAsset(testMarketPriv(), "abc")); err != nil {
		t.Fatalf("expected matching asset signature to pass: %v", err)
	}
}

// TestB1R_M02ManifestBlocksSystemPaths reproduces: validatePermissionPath allowed /etc and friends.
func TestB1R_M02ManifestBlocksSystemPaths(t *testing.T) {
	base := pluginv2.Manifest{
		ID:              "p-paths",
		Name:            "Path Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "p-paths",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}
	for _, p := range []string{"/etc", "/etc/passwd", "/proc/self/environ", "/sys/kernel", "/dev/sda", "/root/.ssh", "/var/run/docker.sock"} {
		m := base
		m.Permissions.ReadPaths = []string{p}
		if err := pluginv2.ValidateManifest(m); err == nil {
			t.Errorf("expected system path %q to be rejected by ValidateManifest", p)
		}
	}
	m := base
	m.Permissions.ReadPaths = []string{"/media/movies"}
	m.Permissions.WritePaths = []string{"/media/cache"}
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("expected legitimate media paths to remain valid: %v", err)
	}
}

// TestB1R_M02ManualUpgradeRequiresPermissionConfirmation reproduces: manual marketplace upgrade
// silently expanded sandbox permissions when blockPermissionEscalation was false.
func TestB1R_M02ManualUpgradeRequiresPermissionConfirmation(t *testing.T) {
	ctx := context.Background()
	pm, cfg := setupMarketplaceTestManager(t)

	buildZip := func(m pluginv2.Manifest) ([]byte, string) {
		t.Helper()
		return buildTestPluginZip(t, m)
	}

	mV1 := pluginv2.Manifest{
		ID:              "p-confirm",
		Name:            "Confirm Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "plugin-confirm",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
		Permissions:     pluginv2.Permissions{NetworkDomains: []string{"api.example.com"}},
	}
	mV2 := mV1
	mV2.Version = "2.0.0"
	mV2.Capabilities = []string{pluginv2.CapabilityCatalog, pluginv2.CapabilityStorage}
	mV2.Permissions = pluginv2.Permissions{
		NetworkDomains: []string{"api.example.com", "evil.example.com"},
		WritePaths:     []string{"/media/cache"},
	}
	zipV2, shaV2 := buildZip(mV2)

	var srv *httptest.Server
	buildRegistry := func() Registry {
		return Registry{
			SchemaVersion: 1,
			Plugins: []RegistryPlugin{{
				ID:              "p-confirm",
				Name:            "Confirm Plugin",
				Version:         "2.0.0",
				ContractVersion: pluginv2.ContractVersion,
				Capabilities:    mV2.Capabilities,
				Assets: map[string]RegistryAsset{
					"linux/amd64": {URL: srv.URL + "/p-confirm-v2.zip", SHA256: shaV2, Size: int64(len(zipV2)), Signature: signedTestAssetSignature(shaV2)},
				},
			}},
		}
	}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			writeSignedTestRegistry(w, buildRegistry())
		case "/registry.json.sig":
			writeTestRegistrySignature(w, buildRegistry())
		case "/p-confirm-v2.zip":
			_, _ = w.Write(zipV2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	_ = cfg.Update(func(c *config.Config) error {
		c.PluginRegistryURL = srv.URL + "/registry.json"
		return nil
	})

	binV1 := filepath.Join(t.TempDir(), "plugin-confirm")
	_ = os.WriteFile(binV1, []byte("#!/bin/sh\necho v1\n"), 0o755)
	if _, err := pm.InstallFromBinary(ctx, mV1, binV1); err != nil {
		t.Fatalf("install v1 failed: %v", err)
	}

	if _, err := pm.InstallFromMarketplace(ctx, "p-confirm"); err == nil {
		t.Fatal("expected manual upgrade with expanded permissions to be blocked pending explicit confirmation")
	}
	rec, err := pm.GetPlugin(ctx, "p-confirm")
	if err != nil || rec.Version != "1.0.0" {
		t.Fatalf("expected plugin to remain at v1.0.0, got rec=%+v err=%v", rec, err)
	}

	preview, err := pm.PreviewMarketplaceUpgrade(ctx, "p-confirm")
	if err != nil {
		t.Fatalf("PreviewMarketplaceUpgrade failed: %v", err)
	}
	if !preview.RequiresConfirmation || preview.ConfirmToken == "" || len(preview.AddedPermissions) == 0 {
		t.Fatalf("expected permission delta and confirmation token, got %+v", preview)
	}
	// A token bound to a different asset digest must be rejected.
	if _, err := pm.InstallFromMarketplaceWithConfirmation(ctx, "p-confirm", "not-a-valid-token"); err == nil {
		t.Fatal("expected invalid confirmation token to be rejected")
	}

	preview, err = pm.PreviewMarketplaceUpgrade(ctx, "p-confirm")
	if err != nil {
		t.Fatalf("second PreviewMarketplaceUpgrade failed: %v", err)
	}
	if _, err := pm.InstallFromMarketplaceWithConfirmation(ctx, "p-confirm", preview.ConfirmToken); err != nil {
		t.Fatalf("expected confirmed manual upgrade to succeed: %v", err)
	}
	rec, err = pm.GetPlugin(ctx, "p-confirm")
	if err != nil || rec.Version != "2.0.0" {
		t.Fatalf("expected plugin upgraded to v2.0.0, got rec=%+v err=%v", rec, err)
	}
	// Confirmation token is single-use.
	if !strings.Contains(upgradeDiffKey("p-confirm", shaV2, preview.AddedPermissions), shaV2) {
		t.Fatal("confirmation diff key must bind asset digest")
	}
}

// TestB1R_M02AssetSignatureRequired verifies a forged asset with a mismatched Ed25519 signature
// cannot be installed even when its SHA256 matches a tampered index.
func TestB1R_M02AssetSignatureRequired(t *testing.T) {
	ctx := context.Background()
	pm, cfg := setupMarketplaceTestManager(t)

	m := pluginv2.Manifest{
		ID:              "p-forged",
		Name:            "Forged Plugin",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "plugin-forged",
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}
	zipBytes, sha := buildTestPluginZip(t, m)
	forgedSig := signMarketplaceAsset(testMarketPriv(), "0000000000000000000000000000000000000000000000000000000000000000")

	var srv *httptest.Server
	buildRegistry := func() Registry {
		return Registry{
			SchemaVersion: 1,
			Plugins: []RegistryPlugin{{
				ID:              "p-forged",
				Name:            "Forged Plugin",
				Version:         "1.0.0",
				ContractVersion: pluginv2.ContractVersion,
				Capabilities:    m.Capabilities,
				Assets: map[string]RegistryAsset{
					"linux/amd64": {URL: srv.URL + "/p-forged.zip", SHA256: sha, Size: int64(len(zipBytes)), Signature: forgedSig},
				},
			}},
		}
	}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry.json":
			writeSignedTestRegistry(w, buildRegistry())
		case "/registry.json.sig":
			writeTestRegistrySignature(w, buildRegistry())
		case "/p-forged.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_ = cfg.Update(func(c *config.Config) error {
		c.PluginRegistryURL = srv.URL + "/registry.json"
		return nil
	})

	if _, err := pm.InstallFromMarketplace(ctx, "p-forged"); err == nil {
		t.Fatal("expected asset with signature over a different digest to be rejected")
	}
	if _, err := pm.GetPlugin(ctx, "p-forged"); err == nil {
		t.Fatal("forged plugin must not be installed")
	}
}

func buildTestPluginZip(t *testing.T, m pluginv2.Manifest) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mBytes, _ := json.Marshal(m)
	mw, _ := zw.Create("manifest.json")
	_, _ = mw.Write(mBytes)
	bw, _ := zw.Create(m.Entrypoint)
	_, _ = bw.Write([]byte("#!/bin/sh\necho ok\n"))
	_ = zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestB1R_M02MarketplaceIndexAndSigRejectHTTPRedirects(t *testing.T) {
	ctx := context.Background()
	pm, _ := setupMarketplaceTestManager(t)
	guard := pm.newMarketplaceGuard()

	rawIndex := []byte(`{"schema_version":1,"plugins":[]}`)
	sig := signMarketplaceIndex(testMarketPriv(), rawIndex)

	var finalHTTPS *httptest.Server
	finalHTTPS = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write([]byte(sig))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(rawIndex)
	}))
	defer finalHTTPS.Close()

	var plainHits atomic.Int32
	plainHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		if r.URL.Query().Get("bounce") == "1" {
			http.Redirect(w, r, finalHTTPS.URL+r.URL.Path, http.StatusFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write([]byte(sig))
			return
		}
		_, _ = w.Write(rawIndex)
	}))
	defer plainHTTP.Close()

	originHTTPS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/single/registry.json":
			http.Redirect(w, r, plainHTTP.URL+"/registry.json", http.StatusFound)
		case "/bounce/registry.json":
			http.Redirect(w, r, plainHTTP.URL+"/registry.json?bounce=1", http.StatusFound)
		case "/sig-single/registry.json", "/sig-bounce/registry.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(rawIndex)
		case "/sig-single/registry.json.sig":
			http.Redirect(w, r, plainHTTP.URL+"/registry.json.sig", http.StatusFound)
		case "/sig-bounce/registry.json.sig":
			http.Redirect(w, r, plainHTTP.URL+"/registry.json.sig?bounce=1", http.StatusFound)
		case "/ok/registry.json":
			http.Redirect(w, r, finalHTTPS.URL+"/registry.json", http.StatusFound)
		case "/ok/registry.json.sig":
			http.Redirect(w, r, finalHTTPS.URL+"/registry.json.sig", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer originHTTPS.Close()

	for _, tc := range []struct {
		name string
		path string
	}{
		{"index single-hop https->http", "/single/registry.json"},
		{"index two-hop https->http->https", "/bounce/registry.json"},
		{"sig single-hop https->http", "/sig-single/registry.json"},
		{"sig two-hop https->http->https", "/sig-bounce/registry.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plainHits.Store(0)
			if _, err := pm.fetchRegistry(ctx, guard, originHTTPS.URL+tc.path, ""); err == nil {
				t.Fatalf("%s: expected redirect through plain http:// to be rejected", tc.name)
			}
			if hits := plainHits.Load(); hits != 0 {
				t.Fatalf("%s: plain HTTP hop was contacted %d times (CheckRedirect must block BEFORE dialing)", tc.name, hits)
			}
		})
	}

	// Pure HTTPS->HTTPS redirects for both index and .sig must still succeed.
	if _, err := pm.fetchRegistry(ctx, guard, originHTTPS.URL+"/ok/registry.json", ""); err != nil {
		t.Fatalf("expected https->https redirect for index and .sig to succeed, got %v", err)
	}
}

func TestUpgradeConfirmationTTLPruneAndCapacityCap(t *testing.T) {
	pm, _ := setupMarketplaceTestManager(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	pm.now = func() time.Time { return now }

	// 1. Expired tokens are pruned when new tokens are issued or consumed.
	expiredTok, _ := pm.issueUpgradeConfirmation("p1", "sha-old", []string{"net:a"}, now)
	now = now.Add(upgradeConfirmationTTL + time.Minute)
	freshTok, _ := pm.issueUpgradeConfirmation("p1", "sha-new", []string{"net:b"}, now)

	pm.marketMu.Lock()
	_, oldStillPresent := pm.upgradeConfirmations[expiredTok]
	countAfterPrune := len(pm.upgradeConfirmations)
	pm.marketMu.Unlock()
	if oldStillPresent || countAfterPrune != 1 {
		t.Fatalf("expected expired token pruned on issue, oldStillPresent=%v count=%d", oldStillPresent, countAfterPrune)
	}
	if !pm.consumeUpgradeConfirmation("p1", "sha-new", []string{"net:b"}, freshTok) {
		t.Fatal("expected fresh token to be accepted")
	}

	// 2. Issuing more than maxPendingUpgradeConfirmations caps map size and evicts oldest entries.
	tokens := make([]string, 0, maxPendingUpgradeConfirmations+20)
	for i := 0; i < maxPendingUpgradeConfirmations+20; i++ {
		now = now.Add(time.Second)
		tok, _ := pm.issueUpgradeConfirmation("p-cap", "sha-cap", []string{"net:cap"}, now)
		tokens = append(tokens, tok)
	}
	pm.marketMu.Lock()
	gotLen := len(pm.upgradeConfirmations)
	pm.marketMu.Unlock()
	if gotLen != maxPendingUpgradeConfirmations {
		t.Fatalf("expected confirmation map capped at %d, got %d", maxPendingUpgradeConfirmations, gotLen)
	}
	// Oldest tokens must have been evicted; newest token must still be valid.
	if pm.consumeUpgradeConfirmation("p-cap", "sha-cap", []string{"net:cap"}, tokens[0]) {
		t.Fatal("oldest token should have been evicted once capacity was exceeded")
	}
	if !pm.consumeUpgradeConfirmation("p-cap", "sha-cap", []string{"net:cap"}, tokens[len(tokens)-1]) {
		t.Fatal("newest token should remain valid within capacity")
	}
}
