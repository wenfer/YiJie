package pluginmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

func buildBinary(t *testing.T, pkg, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = filepath.Join("..", "..")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s failed: %v\n%s", pkg, err, string(raw))
	}
}

func readManifestFromBin(t *testing.T, binPath string) pluginv2.Manifest {
	t.Helper()
	raw, err := exec.Command(binPath, "--print-manifest").Output()
	if err != nil {
		t.Fatalf("print-manifest %s failed: %v", binPath, err)
	}
	var m pluginv2.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest failed: %v", err)
	}
	return m
}

func TestV2FourSlotContractAndAdapters(t *testing.T) {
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
	mgr := NewManager(d.DB, cfg, events, nil)
	defer mgr.ShutdownAll()

	v2Bin := filepath.Join(tmp, "example-v2-plugin")
	buildBinary(t, "./cmd/example-v2-plugin", v2Bin)
	m := readManifestFromBin(t, v2Bin)

	// Legacy v1 contract version must be rejected on install.
	badM := m
	badM.ID = "legacy-v1"
	badM.ContractVersion = "1.2"
	if _, err := mgr.InstallFromBinary(ctx, badM, v2Bin); err == nil {
		t.Fatalf("expected legacy 1.2 contract rejected")
	}

	if _, err := mgr.InstallFromBinary(ctx, m, v2Bin); err != nil {
		t.Fatalf("install v2 plugin failed: %v", err)
	}
	if runtime.GOOS != "linux" {
		// Non-Linux hosts have no 5-layer OS sandbox and must fail closed unless degraded mode is explicitly confirmed.
		if err := mgr.Enable(ctx, m.ID, true); err == nil {
			t.Fatalf("expected Enable to fail closed on %s without degraded confirmation", runtime.GOOS)
		}
		if err := mgr.Enable(ctx, m.ID, true, true); err != nil {
			t.Fatalf("enable v2 plugin with degraded confirmation failed: %v", err)
		}
	} else {
		if err := mgr.Enable(ctx, m.ID, true); err != nil {
			t.Fatalf("enable v2 plugin failed: %v", err)
		}
	}

	// Undeclared capability (auth.qrcode) rejected cleanly.
	if _, err := mgr.StartQRAuth(ctx, m.ID, "web"); !errors.Is(err, ErrCapabilityUnsupported) {
		t.Fatalf("expected ErrCapabilityUnsupported for undeclared auth.qrcode, got %v", err)
	}

	// Catalog slot + ExternalCatalogProvider adapter
	feed, err := mgr.ListFeed(ctx, m.ID, pluginv2.ListFeedRequest{FeedID: "trending"})
	if err != nil || len(feed.Items) == 0 {
		t.Fatalf("ListFeed failed: resp=%+v err=%v", feed, err)
	}
	catAdapter := NewCatalogProviderAdapter(mgr)
	extFeeds, err := catAdapter.ListPluginFeeds(ctx)
	if err != nil || len(extFeeds) != 1 || len(extFeeds[0].Items) == 0 {
		t.Fatalf("CatalogProviderAdapter.ListPluginFeeds failed: %+v err=%v", extFeeds, err)
	}
	extSearch, err := catAdapter.SearchPluginCatalog(ctx, "Dune", "movie", 1)
	if err != nil || len(extSearch) != 1 || extSearch[0].TMDBID != "438631" {
		t.Fatalf("CatalogProviderAdapter.SearchPluginCatalog failed: %+v err=%v", extSearch, err)
	}

	// Resolver + Transfer + Storage adapters end-to-end
	resAdapter := NewCandidateResolverAdapter(mgr)
	cands, err := resAdapter.ResolveCandidates(ctx, kernel.ResolveRequest{
		Work: kernel.Work{
			ID:            "wrk-dune",
			Kind:          kernel.WorkKindMovie,
			Title:         "Dune",
			Year:          2021,
			CanonicalKeys: kernel.CanonicalKeys{TMDB: "438631"},
		},
	})
	if err != nil || len(cands) == 0 {
		t.Fatalf("CandidateResolverAdapter failed: %+v err=%v", cands, err)
	}

	txAdapter := NewTransferSubmitterAdapter(mgr)
	sub, err := txAdapter.SubmitTransfer(ctx, kernel.TransferSubmitRequest{
		WorkID:           "wrk-dune",
		Candidate:        cands[0],
		TargetProviderID: m.ID,
	})
	if err != nil || sub.ExternalTaskID == "" {
		t.Fatalf("TransferSubmitterAdapter.SubmitTransfer failed: %+v err=%v", sub, err)
	}
	st1, err := txAdapter.GetTransferStatus(ctx, sub.TransferPluginID, sub.ExternalTaskID)
	if err != nil || st1.State != kernel.AcqStateRunning {
		t.Fatalf("expected running on poll 1: %+v err=%v", st1, err)
	}
	st2, err := txAdapter.GetTransferStatus(ctx, sub.TransferPluginID, sub.ExternalTaskID)
	if err != nil || st2.State != kernel.AcqStateCompleted || st2.MountedAsset == nil || st2.MountedAsset.RemoteRef == "" {
		t.Fatalf("expected completed with mounted asset on poll 2: %+v err=%v", st2, err)
	}

	streamAdapter := NewStreamResolverAdapter(mgr)
	resolved, err := streamAdapter.ResolveStream(ctx, delivery.ResolveRequest{
		ProviderID: st2.MountedAsset.ProviderID,
		RemoteRef:  st2.MountedAsset.RemoteRef,
		ClientName: "Infuse",
	})
	if err != nil || !strings.Contains(resolved.URL, "127.0.0.1:18080") {
		t.Fatalf("StreamResolverAdapter.ResolveStream failed: %+v err=%v", resolved, err)
	}

	// Auth error propagation via SetConfig re-handshake.
	if err := mgr.SetConfig(ctx, m.ID, map[string]string{"api_token": "invalid"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SearchCatalog(ctx, m.ID, pluginv2.SearchCatalogRequest{Query: "Dune"}); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("expected unauthorized error when api_token=invalid, got %v", err)
	}
}

func TestSandboxDegradedAuditAndRealHelperLaunchD46(t *testing.T) {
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
	mgr := NewManager(d.DB, cfg, events, nil)
	defer mgr.ShutdownAll()

	if runtime.GOOS == "linux" {
		yijieBin := filepath.Join(tmp, "yijie")
		buildBinary(t, "./cmd/yijie", yijieBin)
		mgr.WithSandboxHelperBin(yijieBin)
	}

	v2Bin := filepath.Join(tmp, "example-v2-plugin")
	buildBinary(t, "./cmd/example-v2-plugin", v2Bin)
	m := readManifestFromBin(t, v2Bin)
	if _, err := mgr.InstallFromBinary(ctx, m, v2Bin); err != nil {
		t.Fatal(err)
	}

	// Simulate low-kernel NAS host lacking Landlock & NetworkNS -> partial level!
	partial := mgr.SandboxReport()
	partial.Level = sandbox.LevelPartial
	partial.Landlock.Available = false
	partial.NetworkNS.Available = false
	partial.MissingLayers = []string{"Landlock 文件系统隔离", "user/net namespace 网络隔离"}
	mgr.WithSandboxHost(partial)

	if err := mgr.Enable(ctx, m.ID, true); err == nil {
		t.Fatalf("expected Enable refused on partial sandbox without degraded confirmation")
	}
	if err := mgr.Enable(ctx, m.ID, true, true); err != nil {
		t.Fatalf("expected degraded Enable to succeed when confirmed: %v", err)
	}
	ldDegraded, err := mgr.ListDir(ctx, m.ID, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(ldDegraded.Entries) == 0 {
		t.Fatalf("degraded ListDir failed: %+v err=%v", ldDegraded, err)
	}
	var auditCnt, alertCnt int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events WHERE event_name = 'sandbox_degraded_enable'`).Scan(&auditCnt)
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE code = 'PLUGIN_SANDBOX_DEGRADED'`).Scan(&alertCnt)
	if auditCnt == 0 || alertCnt == 0 {
		t.Fatalf("expected sandbox_degraded_enable audit & alert recorded, got audit=%d alert=%d", auditCnt, alertCnt)
	}
	_ = mgr.Disable(ctx, m.ID)

	if runtime.GOOS == "linux" {
		mgr.WithSandboxHost(sandbox.ProbeHost())
		if err := mgr.Enable(ctx, m.ID, true); err != nil {
			t.Fatalf("expected strict 5-layer sandboxed plugin enable to succeed: %v", err)
		}
		ld, err := mgr.ListDir(ctx, m.ID, pluginv2.ListDirRequest{Path: "/"})
		if err != nil || len(ld.Entries) == 0 {
			t.Fatalf("sandboxed ListDir failed: %+v err=%v", ld, err)
		}
	}
}

func TestHandshakeAndSandboxPolicyValidation(t *testing.T) {
	rec := &PluginRecord{
		ID:           "demo-plugin",
		Capabilities: []string{pluginv2.CapabilityCatalog, pluginv2.CapabilityStorage},
	}
	if err := validateHandshakeResponse(rec, &pluginv2.HandshakeResponse{
		PluginID:        "wrong-id",
		ContractVersion: pluginv2.ContractVersion,
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}); err == nil {
		t.Fatalf("expected mismatched PluginID rejected")
	}
	if err := validateHandshakeResponse(rec, &pluginv2.HandshakeResponse{
		PluginID:        "demo-plugin",
		ContractVersion: pluginv2.ContractVersion,
		Capabilities:    []string{pluginv2.CapabilityCatalog, pluginv2.CapabilityTransfer},
	}); err == nil {
		t.Fatalf("expected undeclared capability escalation rejected")
	}
	if err := validateHandshakeResponse(rec, &pluginv2.HandshakeResponse{
		PluginID:        "demo-plugin",
		ContractVersion: pluginv2.ContractVersion,
		Capabilities:    []string{pluginv2.CapabilityCatalog},
	}); err != nil {
		t.Fatalf("expected valid capability subset accepted, got %v", err)
	}

	mgr := &Manager{sandboxHost: sandbox.HostReport{Level: sandbox.LevelNone}}
	if err := mgr.validateSandboxLaunchPolicy("", false); err == nil {
		t.Fatalf("expected degraded host without approval to fail closed")
	}
	if err := mgr.validateSandboxLaunchPolicy("", true); err == nil {
		t.Fatalf("expected empty helperBin to fail closed in production even with explicit degraded approval")
	}
	if err := mgr.validateSandboxLaunchPolicyFor("", true, true); err != nil {
		t.Fatalf("expected degraded host with explicit approval and test spawn allowed, got %v", err)
	}
}
