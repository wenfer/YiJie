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
	"testing"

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
