//go:build linux

package pluginmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/plugin"
)

func TestOpenListBridgePluginInStrictSandboxD37(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Simulated user-hosted OpenList v3 API server.
	openListSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "success",
				"data":    map[string]any{"token": "mock-openlist-jwt-token"},
			})
		case "/api/fs/list":
			if r.Header.Get("Authorization") != "mock-openlist-jwt-token" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "unauthorized"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "success",
				"data": map[string]any{
					"total": 1,
					"content": []map[string]any{
						{
							"name":     "Dune.2021.2160p.mkv",
							"size":     4294967296,
							"is_dir":   false,
							"modified": "2026-12-01T10:00:00Z",
						},
					},
				},
			})
		case "/api/fs/get":
			if r.Header.Get("Authorization") != "mock-openlist-jwt-token" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "unauthorized"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "success",
				"data": map[string]any{
					"name":    "Dune.2021.2160p.mkv",
					"raw_url": "https://cdn.example.com/d/Movies/Dune.2021.2160p.mkv?sign=ok",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer openListSrv.Close()

	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	// Authorize local mock OpenList loopback address explicitly via AllowedLANHosts (SEC-02).
	if err := cfg.Update(func(c *config.Config) error {
		c.AllowedLANHosts = []string{"127.0.0.1", "localhost"}
		return nil
	}); err != nil {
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

	if mgr.SandboxReport().Level != sandbox.LevelStrict {
		t.Fatalf("expected strict sandbox on test host, got %s", mgr.SandboxReport().Level)
	}

	yijieBin := filepath.Join(tmp, "yijie")
	if out, bErr := exec.Command("go", "build", "-o", yijieBin, "../../cmd/yijie").CombinedOutput(); bErr != nil {
		t.Fatalf("build yijie helper failed: %v\n%s", bErr, string(out))
	}
	mgr.WithSandboxHelperBin(yijieBin)

	olBin := filepath.Join(tmp, "openlist-plugin")
	if out, bErr := exec.Command("go", "build", "-o", olBin, "../../cmd/openlist-plugin").CombinedOutput(); bErr != nil {
		t.Fatalf("build openlist-plugin failed: %v\n%s", bErr, string(out))
	}
	rawMan, err := exec.Command(olBin, "--print-manifest").Output()
	if err != nil {
		t.Fatal(err)
	}
	var man plugin.Manifest
	if err := json.Unmarshal(rawMan, &man); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromBinary(ctx, man, olBin); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetConfig(ctx, man.ID, map[string]string{
		"base_url":  openListSrv.URL,
		"username":  "nasadmin",
		"password":  "secretpass",
		"root_path": "/Movies",
		"mode":      "redirect",
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Enable(ctx, man.ID, true); err != nil {
		t.Fatalf("enable openlist-plugin inside strict 5-layer sandbox failed: %v", err)
	}

	cli, err := mgr.GetClient(man.ID)
	if err != nil {
		t.Fatal(err)
	}
	ld, err := cli.ListDir(ctx, plugin.ListDirRequest{Path: "/"})
	if err != nil || len(ld.Entries) != 1 || ld.Entries[0].Name != "Dune.2021.2160p.mkv" {
		t.Fatalf("OpenList ListDir via UDS OutboundProxy failed: %+v err=%v", ld, err)
	}
	pu, err := cli.GetPlayURL(ctx, plugin.GetPlayURLRequest{FileID: ld.Entries[0].FileID})
	if err != nil || pu.URL != "https://cdn.example.com/d/Movies/Dune.2021.2160p.mkv?sign=ok" {
		t.Fatalf("OpenList GetPlayURL via UDS OutboundProxy failed: %+v err=%v", pu, err)
	}
}
