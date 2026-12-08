//go:build linux

package strm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

func TestPluginV2LifecycleVirtualMountRedirectProxyAnd403Refresh(t *testing.T) {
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
	libSvc := library.NewService(d.DB, cfg, events)
	pm := pluginmgr.NewManager(d.DB, cfg, events, nil)
	defer pm.ShutdownAll()

	// Build example-v2-plugin binary into temp dir.
	binPath := filepath.Join(tmp, "example-v2-plugin")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/example-v2-plugin")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build example-v2-plugin failed: %v\n%s", err, string(out))
	}

	// Legacy contract version 1.0 must be rejected.
	badManifest := pluginv2.Manifest{
		ID:              "bad-plugin",
		Name:            "Bad",
		Version:         "1.0.0",
		ContractVersion: "1.0",
		Entrypoint:      "example-v2-plugin",
		Capabilities:    []string{pluginv2.CapabilityStorage},
	}
	if _, err := pm.InstallFromBinary(ctx, badManifest, binPath); err == nil {
		t.Fatalf("expected 1.0 contract rejected")
	}

	// Install valid v2 four-slot reference plugin.
	manifest := pluginv2.Manifest{
		ID:              "example-v2",
		Name:            "example-v2",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "example-v2-plugin",
		Capabilities: []string{
			pluginv2.CapabilityCatalog,
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityResolver,
			pluginv2.CapabilityTransfer,
		},
		ConfigSchema: []pluginv2.ConfigField{
			{Key: "base_url", Label: "Base URL", Type: "string"},
			{Key: "delivery_mode", Label: "Delivery Mode", Type: "string"},
			{Key: "api_token", Label: "API Token", Type: "secret"},
		},
		Permissions: pluginv2.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, manifest, binPath); err != nil {
		t.Fatal(err)
	}

	// Upstream mock server: returns 403 on first proxy request, then 200 on second!
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			http.Error(w, "expired direct link", http.StatusForbidden)
			return
		}
		w.Header().Set("Set-Cookie", "upstream_internal=leaked")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("STREAM_PAYLOAD_OK"))
	}))
	defer upstream.Close()

	// Set encrypted config with secret api_token.
	if err := pm.SetConfig(ctx, "example-v2", map[string]string{
		"base_url":      upstream.URL,
		"delivery_mode": "proxy",
		"api_token":     "secret_token_xyz",
	}); err != nil {
		t.Fatal(err)
	}
	masked, err := pm.GetMaskedConfig(ctx, "example-v2")
	if err != nil || masked["api_token"] == "secret_token_xyz" {
		t.Fatalf("api_token leaked in masked config: %+v", masked)
	}

	// Enabling without risk confirmation must fail.
	if err := pm.Enable(ctx, "example-v2", false); err == nil {
		t.Fatalf("expected risk confirmation required")
	}
	if err := pm.Enable(ctx, "example-v2", true); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	// Create library + native VirtualMount (zero .strm files written to disk).
	strmDir := filepath.Join(tmp, "strm_lib")
	_ = os.MkdirAll(strmDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "网盘", library.TypeMovie, []string{strmDir})
	if err != nil {
		t.Fatal(err)
	}

	wg := kernel.NewWorkGraph(d.DB, kernel.NewEventBus())
	strmSvc := NewService(d.DB, cfg, pm, libSvc, events)
	strmSvc.SetWorkGraph(wg)

	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name:            "示例虚拟挂载",
		PluginID:        "example-v2",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateVirtualMount failed: %v", err)
	}
	syncRes, err := strmSvc.SyncVirtualMount(ctx, vm.ID)
	if err != nil || syncRes.Mounted < 1 {
		t.Fatalf("SyncVirtualMount failed: res=%+v err=%v", syncRes, err)
	}
	// Verify zero .strm files were written to strmDir by SyncVirtualMount!
	diskEntries, _ := os.ReadDir(strmDir)
	if len(diskEntries) != 0 {
		t.Fatalf("expected zero .strm disk files from SyncVirtualMount, found %d", len(diskEntries))
	}

	// Verify SyncDueVirtualMounts runs incremental sync cleanly via WatchChanges with zero .strm files.
	if err := strmSvc.SyncDueVirtualMounts(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("SyncDueVirtualMounts failed: %v", err)
	}
	diskEntries2, _ := os.ReadDir(strmDir)
	if len(diskEntries2) != 0 {
		t.Fatalf("expected zero .strm disk files after SyncDueVirtualMounts, found %d", len(diskEntries2))
	}

	// SSRF must block 127.0.0.1 when NOT in AllowedLANHosts.
	recSSRF := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/Videos/x/stream", nil)
	if err := strmSvc.DeliverVirtualStrm(ctx, recSSRF, req, "work1", "src1", "example-v2", "exv2/movies/Library.Sample.2024.1080p.mkv", "VidHub"); err == nil {
		t.Fatalf("expected SSRF block when 127.0.0.1 is not in AllowedLANHosts")
	}

	// Allow 127.0.0.1 explicitly as authorized LAN source, then verify proxy 403 refresh succeeds.
	_ = cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})
	rec := httptest.NewRecorder()
	err = strmSvc.DeliverVirtualStrm(ctx, rec, req, "work1", "src1", "example-v2", "exv2/movies/Library.Sample.2024.1080p.mkv", "VidHub")
	if err != nil {
		t.Fatalf("DeliverVirtualStrm failed: %v", err)
	}
	body, _ := io.ReadAll(rec.Result().Body)
	if rec.Code != 200 || string(body) != "STREAM_PAYLOAD_OK" {
		t.Fatalf("unexpected proxy response: code=%d body=%q", rec.Code, string(body))
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("Set-Cookie leaked to client!")
	}

	// Cloud metadata endpoint MUST always be blocked.
	if err := strmSvc.validateRemoteURL("http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatalf("expected cloud metadata endpoint blocked")
	}

	// Switch to redirect mode and verify 302.
	_ = pm.SetConfig(ctx, "example-v2", map[string]string{
		"base_url":      upstream.URL,
		"delivery_mode": "redirect",
	})
	rec2 := httptest.NewRecorder()
	if err := strmSvc.DeliverVirtualStrm(ctx, rec2, req, "work1", "src1", "example-v2", "exv2/movies/Library.Sample.2024.1080p.mkv", "Infuse"); err != nil {
		t.Fatalf("redirect delivery failed: %v", err)
	}
	if rec2.Code != 302 || !strings.HasPrefix(rec2.Header().Get("Location"), upstream.URL) {
		t.Fatalf("expected 302 redirect, got code=%d loc=%q", rec2.Code, rec2.Header().Get("Location"))
	}
}

func TestStrmCronSchedulerAndValidation(t *testing.T) {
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
	libSvc := library.NewService(d.DB, cfg, events)
	pm := pluginmgr.NewManager(d.DB, cfg, events, nil)
	defer pm.ShutdownAll()

	binPath := filepath.Join(tmp, "example-v2-plugin")
	if out, err := exec.Command("go", "build", "-o", binPath, "../../cmd/example-v2-plugin").CombinedOutput(); err != nil {
		t.Fatalf("build example-v2-plugin failed: %v\n%s", err, string(out))
	}
	manifest := pluginv2.Manifest{
		ID:              "example-v2",
		Name:            "example-v2",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "example-v2-plugin",
		Capabilities: []string{
			pluginv2.CapabilityCatalog,
			pluginv2.CapabilityStorage,
			pluginv2.CapabilityResolver,
			pluginv2.CapabilityTransfer,
		},
		Permissions: pluginv2.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, manifest, binPath); err != nil {
		t.Fatal(err)
	}
	if err := pm.Enable(ctx, "example-v2", true); err != nil {
		t.Fatal(err)
	}

	strmDir := filepath.Join(tmp, "sched_strm")
	_ = os.MkdirAll(strmDir, 0o755)
	lib, _ := libSvc.CreateLibrary(ctx, "CloudSched", library.TypeMovie, []string{strmDir})
	strmSvc := NewService(d.DB, cfg, pm, libSvc, events)

	if _, err := strmSvc.CreateStrmTask(ctx, StrmTask{
		Name:            "bad-cron",
		PluginID:        "example-v2",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		TargetDir:       strmDir,
		CronExpr:        "not a valid cron",
	}); err == nil {
		t.Fatalf("expected invalid cron_expr rejected")
	}

	st, err := strmSvc.CreateStrmTask(ctx, StrmTask{
		Name:            "every-5m",
		PluginID:        "example-v2",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		TargetDir:       strmDir,
		CronExpr:        "*/5 * * * *",
	})
	if err != nil {
		t.Fatalf("CreateStrmTask failed: %v", err)
	}

	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 3, 0, 0, time.UTC)); n != 0 {
		t.Fatalf("expected 0 triggered at :03, got %d", n)
	}
	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 5, 10, 0, time.UTC)); n != 1 {
		t.Fatalf("expected 1 triggered at :05:10, got %d", n)
	}
	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 5, 40, 0, time.UTC)); n != 0 {
		t.Fatalf("expected 0 triggered in same minute :05:40, got %d", n)
	}
	entries, _ := os.ReadDir(strmDir)
	if len(entries) < 1 {
		t.Fatalf("expected generated strm files via scheduler %s, got %d", st.ID, len(entries))
	}
}
