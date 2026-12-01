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
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
)

func TestPluginLifecycleStrmGenerateRedirectProxyAnd403Refresh(t *testing.T) {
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

	// Build example-plugin binary into temp dir.
	binPath := filepath.Join(tmp, "example-plugin")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/example-plugin")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build example-plugin failed: %v\n%s", err, string(out))
	}

	// Contract mismatch 0.9 must be rejected (FR-33).
	badManifest := plugin.Manifest{
		ID:              "bad-plugin",
		Name:            "Bad",
		Version:         "0.1",
		ContractVersion: "0.9",
		Entrypoint:      "example-plugin",
		Capabilities:    []string{"L1.ListDir"},
	}
	if _, err := pm.InstallFromBinary(ctx, badManifest, binPath); err == nil {
		t.Fatalf("expected 0.9 contract rejected")
	}

	// Install valid example-storage plugin.
	manifest := plugin.Manifest{
		ID:              "example-storage",
		Name:            "example-storage",
		Version:         "0.1.0",
		ContractVersion: "1.0",
		Entrypoint:      "example-plugin",
		Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
		ConfigSchema:    []plugin.ConfigField{{Key: "cookie", Label: "Cookie", Type: "secret"}},
		Permissions:     plugin.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, manifest, binPath); err != nil {
		t.Fatal(err)
	}

	// Upstream mock server: returns 403 on first proxy request, then 200 on second!
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if r.Header.Get("Cookie") != "secret_cookie=xyz" {
			http.Error(w, "missing cookie", http.StatusUnauthorized)
			return
		}
		if n == 1 {
			http.Error(w, "expired direct link", http.StatusForbidden)
			return
		}
		w.Header().Set("Set-Cookie", "upstream_internal=leaked")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("STREAM_PAYLOAD_OK"))
	}))
	defer upstream.Close()

	// Set encrypted config with secret cookie (FR-35).
	if err := pm.SetConfig(ctx, "example-storage", map[string]string{
		"base_url": upstream.URL,
		"cookie":   "secret_cookie=xyz",
		"mode":     "proxy",
	}); err != nil {
		t.Fatal(err)
	}
	// Verify masked config does not expose plaintext cookie.
	masked, err := pm.GetMaskedConfig(ctx, "example-storage")
	if err != nil || masked["cookie"] == "secret_cookie=xyz" {
		t.Fatalf("cookie leaked in masked config: %+v", masked)
	}

	// Enabling without risk confirmation must fail (SEC-07).
	if err := pm.Enable(ctx, "example-storage", false); err == nil {
		t.Fatalf("expected risk confirmation required")
	}
	if err := pm.Enable(ctx, "example-storage", true); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	// Create strm library and run paginated strm generation task (FR-31).
	strmDir := filepath.Join(tmp, "strm_lib")
	_ = os.MkdirAll(strmDir, 0o755)
	// V0.1-SEC-01: pre-plant a symlink at Inception.2010.mp4.strm.tmp pointing outside strmDir
	victim := filepath.Join(tmp, "outside_victim.txt")
	_ = os.WriteFile(victim, []byte("DO_NOT_OVERWRITE"), 0o644)
	_ = os.Symlink(victim, filepath.Join(strmDir, "Inception.2010.mp4.strm.tmp"))

	lib, err := libSvc.CreateLibrary(ctx, "网盘", library.TypeMovie, []string{strmDir})
	if err != nil {
		t.Fatal(err)
	}

	strmSvc := NewService(d.DB, cfg, pm, libSvc, events)
	st, err := strmSvc.CreateStrmTask(ctx, StrmTask{
		Name:            "生成示例网盘 strm",
		PluginID:        "example-storage",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		TargetDir:       strmDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	count, err := strmSvc.RunStrmTask(ctx, st.ID)
	if err != nil || count != 3 {
		t.Fatalf("expected 3 strm files generated across pages, got count=%d err=%v", count, err)
	}
	// Verify victim file was NOT overwritten via .strm.tmp symlink (V0.1-SEC-01)
	if vb, _ := os.ReadFile(victim); string(vb) != "DO_NOT_OVERWRITE" {
		t.Fatalf("pre-planted symlink target was overwritten: %q", string(vb))
	}
	// Re-run does not overwrite or duplicate.
	count2, err := strmSvc.RunStrmTask(ctx, st.ID)
	if err != nil || count2 != 0 {
		t.Fatalf("expected 0 new strm on re-run, got %d err=%v", count2, err)
	}

	// V0.1-SEC-02: SSRF must block 127.0.0.1 / private IP / 169.254.169.254 when NOT in AllowedLANHosts
	recSSRF := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/Videos/x/stream", nil)
	if err := strmSvc.DeliverVirtualStrm(ctx, recSSRF, req, "item1", "src1", "example-storage", "movies/Inception.2010.mp4", "VidHub"); err == nil {
		t.Fatalf("expected SSRF block when 127.0.0.1 is not in AllowedLANHosts")
	}

	// Allow 127.0.0.1 explicitly as authorized NAS LAN source, then verify proxy 403 refresh succeeds
	_ = cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1"}
		return nil
	})
	rec := httptest.NewRecorder()
	err = strmSvc.DeliverVirtualStrm(ctx, rec, req, "item1", "src1", "example-storage", "movies/Inception.2010.mp4", "VidHub")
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

	// Even when 127.0.0.1 is allowlisted, 169.254.169.254 and redirect to 169.254.169.254 MUST be blocked!
	if err := strmSvc.validateRemoteURL("http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Fatalf("expected cloud metadata endpoint blocked")
	}

	// Switch to redirect mode (no cookie) and verify 302.
	_ = pm.SetConfig(ctx, "example-storage", map[string]string{
		"base_url": upstream.URL,
		"mode":     "redirect",
	})
	rec2 := httptest.NewRecorder()
	if err := strmSvc.DeliverVirtualStrm(ctx, rec2, req, "item1", "src1", "example-storage", "movies/Matrix.1999.mkv", "Infuse"); err != nil {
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

	binPath := filepath.Join(tmp, "example-plugin")
	if out, err := exec.Command("go", "build", "-o", binPath, "../../cmd/example-plugin").CombinedOutput(); err != nil {
		t.Fatalf("build example-plugin failed: %v\n%s", err, string(out))
	}
	manifest := plugin.Manifest{
		ID:              "example-storage",
		Name:            "example-storage",
		Version:         "0.1.0",
		ContractVersion: "1.0",
		Entrypoint:      "example-plugin",
		Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
		Permissions:     plugin.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pm.InstallFromBinary(ctx, manifest, binPath); err != nil {
		t.Fatal(err)
	}
	if err := pm.Enable(ctx, "example-storage", true); err != nil {
		t.Fatal(err)
	}

	strmDir := filepath.Join(tmp, "sched_strm")
	_ = os.MkdirAll(strmDir, 0o755)
	lib, _ := libSvc.CreateLibrary(ctx, "CloudSched", library.TypeMovie, []string{strmDir})
	strmSvc := NewService(d.DB, cfg, pm, libSvc, events)

	// Invalid cron expression must be rejected
	if _, err := strmSvc.CreateStrmTask(ctx, StrmTask{
		Name:            "bad-cron",
		PluginID:        "example-storage",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		TargetDir:       strmDir,
		CronExpr:        "not a valid cron",
	}); err == nil {
		t.Fatalf("expected invalid cron_expr rejected")
	}

	// Valid */5 cron task
	st, err := strmSvc.CreateStrmTask(ctx, StrmTask{
		Name:            "every-5m",
		PluginID:        "example-storage",
		RemotePath:      "/",
		TargetLibraryID: lib.ID,
		TargetDir:       strmDir,
		CronExpr:        "*/5 * * * *",
	})
	if err != nil {
		t.Fatalf("CreateStrmTask failed: %v", err)
	}

	// 12:03 -> not due
	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 3, 0, 0, time.UTC)); n != 0 {
		t.Fatalf("expected 0 triggered at :03, got %d", n)
	}
	// 12:05:10 -> due!
	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 5, 10, 0, time.UTC)); n != 1 {
		t.Fatalf("expected 1 triggered at :05:10, got %d", n)
	}
	// 12:05:40 -> same minute must NOT re-trigger
	if n := strmSvc.RunScheduledTasks(ctx, time.Date(2026, 12, 1, 12, 5, 40, 0, time.UTC)); n != 0 {
		t.Fatalf("expected 0 triggered in same minute :05:40, got %d", n)
	}
	// Confirm files were actually generated by scheduler
	entries, _ := os.ReadDir(strmDir)
	if len(entries) != 3 {
		t.Fatalf("expected 3 generated strm files via scheduler %s, got %d", st.ID, len(entries))
	}
}
