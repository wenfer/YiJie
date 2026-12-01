package pluginmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
)

func buildBinary(t *testing.T, pkg, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = filepath.Join("..", "..")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s failed: %v\n%s", pkg, err, string(raw))
	}
}

func readManifestFromBin(t *testing.T, binPath string) plugin.Manifest {
	t.Helper()
	raw, err := exec.Command(binPath, "--print-manifest").Output()
	if err != nil {
		t.Fatalf("print-manifest %s failed: %v", binPath, err)
	}
	var m plugin.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest failed: %v", err)
	}
	return m
}

func TestV03TwoL1PluginsAndL2CapabilityDiscoveryFR38(t *testing.T) {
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

	l1Bin := filepath.Join(tmp, "example-plugin")
	l2Bin := filepath.Join(tmp, "example-l2-plugin")
	buildBinary(t, "./cmd/example-plugin", l1Bin)
	buildBinary(t, "./cmd/example-l2-plugin", l2Bin)

	m1 := readManifestFromBin(t, l1Bin)
	m2 := readManifestFromBin(t, l2Bin)

	if _, err := mgr.InstallFromBinary(ctx, m1, l1Bin); err != nil {
		t.Fatalf("install L1 plugin failed: %v", err)
	}
	if _, err := mgr.InstallFromBinary(ctx, m2, l2Bin); err != nil {
		t.Fatalf("install L2 plugin failed: %v", err)
	}
	if err := mgr.Enable(ctx, m1.ID, true); err != nil {
		t.Fatalf("enable L1 plugin failed: %v", err)
	}
	if err := mgr.Enable(ctx, m2.ID, true); err != nil {
		t.Fatalf("enable L2 plugin failed: %v", err)
	}

	// M7: Both independent L1 plugins must serve ListDir simultaneously (no regression without/with L2).
	for _, pid := range []string{m1.ID, m2.ID} {
		cli, err := mgr.GetClient(pid)
		if err != nil {
			t.Fatal(err)
		}
		dirResp, err := cli.ListDir(ctx, plugin.ListDirRequest{Path: "/", PageSize: 10})
		if err != nil || len(dirResp.Entries) == 0 {
			t.Fatalf("L1 ListDir failed for %s: resp=%+v err=%v", pid, dirResp, err)
		}
	}

	// FR-38: Calling L2 on L1-only plugin is cleanly rejected without impacting L1.
	if _, err := mgr.L2Search(ctx, m1.ID, "Dune", "movie"); !errors.Is(err, ErrCapabilityUnsupported) {
		t.Fatalf("expected ErrCapabilityUnsupported for L1-only plugin, got %v", err)
	}

	// FR-38: L2 Search / AddOffline / Download / TaskStatus interoperability.
	sResp, err := mgr.L2Search(ctx, m2.ID, "Dune", "movie")
	if err != nil || len(sResp.Items) == 0 || sResp.Items[0].ResourceID != "res-dune-2021" {
		t.Fatalf("L2Search failed: resp=%+v err=%v", sResp, err)
	}

	offResp, err := mgr.L2AddOffline(ctx, m2.ID, "https://cdn.example.com/dune.mkv", "/tmp")
	if err != nil || offResp.TaskID == "" {
		t.Fatalf("L2AddOffline failed: resp=%+v err=%v", offResp, err)
	}
	st1, err := mgr.L2TaskStatus(ctx, m2.ID, offResp.TaskID)
	if err != nil || st1.State != "running" {
		t.Fatalf("expected initial running task status, got %+v err=%v", st1, err)
	}
	st2, err := mgr.L2TaskStatus(ctx, m2.ID, offResp.TaskID)
	if err != nil || st2.State != "completed" || st2.ProgressPct != 100 {
		t.Fatalf("expected completed task on 2nd poll, got %+v err=%v", st2, err)
	}

	dlResp, err := mgr.L2Download(ctx, m2.ID, "https://cdn.example.com/interstellar.mkv", "/tmp", "interstellar.mkv")
	if err != nil || dlResp.TaskID == "" {
		t.Fatalf("L2Download failed: resp=%+v err=%v", dlResp, err)
	}

	// Error / unauthorized / path denial / cancellation checks (FR-38).
	if _, err := mgr.L2AddOffline(ctx, m2.ID, "error://bad", "/tmp"); err == nil {
		t.Fatalf("expected simulated error rejected")
	}
	if _, err := mgr.L2Download(ctx, m2.ID, "https://cdn.example.com/a.mkv", "/etc/forbidden", "x.mkv"); err == nil {
		t.Fatalf("expected forbidden target_dir rejected by permissions")
	}
	cancelCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	if _, err := mgr.L2Search(cancelCtx, m2.ID, "slow-cancel", "movie"); err == nil {
		t.Fatalf("expected cancelled L2Search to return context error")
	}

	if err := mgr.SetConfig(ctx, m2.ID, map[string]string{"api_token": "invalid", "base_url": "http://127.0.0.1:18080"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.L2Search(ctx, m2.ID, "Dune", "movie"); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("expected auth failure when api_token=invalid, got %v", err)
	}

	// Incompatible contract version (0.9) rejected on install.
	badM := m2
	badM.ID = "bad-ver-l2"
	badM.ContractVersion = "0.9"
	if _, err := mgr.InstallFromBinary(ctx, badM, l2Bin); err == nil {
		t.Fatalf("expected 0.9 contract rejected")
	}

	// Local plugin stats aggregated cleanly without external upload (Section 7.4).
	stats, err := events.GetPluginStats(ctx)
	if err != nil || stats.InstalledCount != 2 || stats.RunningCount != 2 || stats.TotalCalls < 6 {
		t.Fatalf("unexpected local plugin stats: %+v err=%v", stats, err)
	}
	var unused bool
	_ = unused
	if _, err := os.Stat(l2Bin); err != nil {
		t.Fatal(err)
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

	yijieBin := filepath.Join(tmp, "yijie")
	if out, bErr := exec.Command("go", "build", "-o", yijieBin, "../../cmd/yijie").CombinedOutput(); bErr != nil {
		t.Fatalf("build yijie helper failed: %v\n%s", bErr, string(out))
	}
	mgr.WithSandboxHelperBin(yijieBin)

	l1Bin := filepath.Join(tmp, "example-plugin")
	if out, bErr := exec.Command("go", "build", "-o", l1Bin, "../../cmd/example-plugin").CombinedOutput(); bErr != nil {
		t.Fatalf("build example-plugin failed: %v\n%s", bErr, string(out))
	}
	raw, _ := exec.Command(l1Bin, "--print-manifest").Output()
	var m1 plugin.Manifest
	_ = json.Unmarshal(raw, &m1)
	if _, err := mgr.InstallFromBinary(ctx, m1, l1Bin); err != nil {
		t.Fatal(err)
	}

	// Simulate low-kernel NAS host lacking Landlock & NetworkNS -> partial level!
	partial := mgr.SandboxReport()
	partial.Level = sandbox.LevelPartial
	partial.Landlock.Available = false
	partial.NetworkNS.Available = false
	partial.MissingLayers = []string{"Landlock 文件系统隔离", "user/net namespace 网络隔离"}
	mgr.WithSandboxHost(partial)

	// Enable WITHOUT degraded confirmation MUST be refused (DEC-12).
	if err := mgr.Enable(ctx, m1.ID, true); err == nil {
		t.Fatalf("expected Enable refused on partial sandbox without degraded confirmation")
	}

	// Enable WITH explicit degraded confirmation succeeds and records audit event + alert!
	if err := mgr.Enable(ctx, m1.ID, true, true); err != nil {
		t.Fatalf("expected degraded Enable to succeed when confirmed: %v", err)
	}
	var auditCnt, alertCnt int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events WHERE event_name = 'sandbox_degraded_enable'`).Scan(&auditCnt)
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM system_alerts WHERE code = 'PLUGIN_SANDBOX_DEGRADED'`).Scan(&alertCnt)
	if auditCnt == 0 || alertCnt == 0 {
		t.Fatalf("expected sandbox_degraded_enable audit & alert recorded, got audit=%d alert=%d", auditCnt, alertCnt)
	}
	_ = mgr.Disable(ctx, m1.ID)

	// Restore strict 5-layer sandbox host report & verify real example-plugin boots cleanly inside `yijie sandbox-exec`!
	mgr.WithSandboxHost(sandbox.ProbeHost())
	if err := mgr.Enable(ctx, m1.ID, true); err != nil {
		t.Fatalf("expected strict 5-layer sandboxed plugin enable to succeed: %v", err)
	}
	c, err := mgr.GetClient(m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	ld, err := c.ListDir(ctx, plugin.ListDirRequest{Path: "/"})
	if err != nil || len(ld.Entries) == 0 {
		t.Fatalf("sandboxed ListDir failed: %+v err=%v", ld, err)
	}
}
