package pluginmgr

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

type fakeLocalTransferPlugin struct {
	resp pluginv2.GetTransferStatusResponse
}

func (f *fakeLocalTransferPlugin) Configure(context.Context, map[string]string) error { return nil }
func (f *fakeLocalTransferPlugin) Health(context.Context) (*pluginv2.HealthResponse, error) {
	return &pluginv2.HealthResponse{Healthy: true}, nil
}
func (f *fakeLocalTransferPlugin) SubmitTransfer(context.Context, pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	return &pluginv2.SubmitTransferResponse{TransferID: "tx-local-1", State: pluginv2.TransferStateRunning}, nil
}
func (f *fakeLocalTransferPlugin) GetTransferStatus(context.Context, pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	out := f.resp
	return &out, nil
}
func (f *fakeLocalTransferPlugin) CancelTransfer(context.Context, pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	return &pluginv2.CancelTransferResponse{TransferID: "tx-local-1", Canceled: true, State: pluginv2.TransferStateCanceled}, nil
}

func startTempTransferClient(t *testing.T, id string, resp pluginv2.GetTransferStatusResponse) (*pluginv2.Client, func()) {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "yj-adp-*")
	if err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(sockDir, "p.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		_ = os.RemoveAll(sockDir)
		t.Fatal(err)
	}
	m := pluginv2.Manifest{
		ID:              id,
		Name:            id,
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "test",
		Capabilities:    []string{pluginv2.CapabilityTransfer},
	}
	srv, err := pluginv2.NewServer(m, &fakeLocalTransferPlugin{resp: resp})
	if err != nil {
		_ = lis.Close()
		_ = os.RemoveAll(sockDir)
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()

	cli, err := pluginv2.Dial("unix://" + sockPath)
	if err != nil {
		srv.Stop()
		_ = lis.Close()
		_ = os.RemoveAll(sockDir)
		t.Fatal(err)
	}
	return cli, func() {
		_ = cli.Close()
		srv.Stop()
		_ = lis.Close()
		_ = os.RemoveAll(sockDir)
	}
}

func TestTransferSubmitterAdapterLocalAndVirtualMapping(t *testing.T) {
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

	mgr := NewManager(d.DB, cfg, telemetry.NewEventStore(d.DB, nil), nil)
	adapter := NewTransferSubmitterAdapter(mgr)

	for _, id := range []string{"qbittorrent-transfer", "pan115-storage"} {
		if _, err := d.DB.ExecContext(ctx, `
			INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
			VALUES(?, ?, '2.0.0', '2.0', '["transfer"]', '{}', '[]', '/bin/true', 'running', 1, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
		`, id, id); err != nil {
			t.Fatal(err)
		}
	}

	qbCli, qbStop := startTempTransferClient(t, "qbittorrent-transfer", pluginv2.GetTransferStatusResponse{
		TransferID:       "hash123",
		State:            pluginv2.TransferStateCompleted,
		ProgressPct:      100,
		TargetProviderID: "qbittorrent-transfer",
		StorageKind:      pluginv2.StorageKindLocal,
		LocalPath:        "/downloads/Show.S01E01.mkv",
		RemoteRef:        "hash123/Show.S01E01.mkv",
		Artifacts: []pluginv2.BoundArtifact{
			{
				RemoteRef:   "hash123/Show.S01E01.mkv",
				Path:        "Show.S01/Show.S01E01.mkv",
				Name:        "Show.S01E01.mkv",
				SizeBytes:   1024,
				StorageKind: pluginv2.StorageKindLocal,
				LocalPath:   "/downloads/Show.S01/Show.S01E01.mkv",
			},
		},
	})
	defer qbStop()

	p115Cli, p115Stop := startTempTransferClient(t, "pan115-storage", pluginv2.GetTransferStatusResponse{
		TransferID:       "115-tx",
		State:            pluginv2.TransferStateCompleted,
		ProgressPct:      100,
		TargetProviderID: "pan115-storage",
		RemoteRef:        "pc_abc123",
	})
	defer p115Stop()

	mgr.mu.Lock()
	mgr.procs["qbittorrent-transfer"] = &runningProc{client: qbCli}
	mgr.procs["pan115-storage"] = &runningProc{client: p115Cli}
	mgr.mu.Unlock()

	localSt, err := adapter.GetTransferStatus(ctx, "qbittorrent-transfer", "hash123")
	if err != nil {
		t.Fatalf("GetTransferStatus local failed: %v", err)
	}
	if localSt.State != kernel.AcqStateCompleted || localSt.MountedAsset == nil {
		t.Fatalf("expected completed mounted asset, got %+v", localSt)
	}
	if localSt.MountedAsset.SourceKind != kernel.SourceKindLocal || localSt.MountedAsset.FilePath != "/downloads/Show.S01E01.mkv" {
		t.Fatalf("expected local MountedAsset FilePath, got %+v", localSt.MountedAsset)
	}
	if len(localSt.Artifacts) != 1 || localSt.Artifacts[0].SourceKind != kernel.SourceKindLocal || localSt.Artifacts[0].LocalPath != "/downloads/Show.S01/Show.S01E01.mkv" || localSt.Artifacts[0].EpisodeNumber != 1 {
		t.Fatalf("unexpected local artifact mapping: %+v", localSt.Artifacts)
	}

	virtSt, err := adapter.GetTransferStatus(ctx, "pan115-storage", "115-tx")
	if err != nil {
		t.Fatalf("GetTransferStatus virtual failed: %v", err)
	}
	if virtSt.MountedAsset == nil || virtSt.MountedAsset.SourceKind != kernel.SourceKindVirtual || virtSt.MountedAsset.FilePath != "virtual://pan115-storage/pc_abc123" {
		t.Fatalf("expected backward-compatible virtual MountedAsset, got %+v", virtSt.MountedAsset)
	}
}

func TestTransferSubmitterAdapterSchemeFilteringAndDefaultRouting(t *testing.T) {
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

	mgr := NewManager(d.DB, cfg, telemetry.NewEventStore(d.DB, nil), nil)
	adapter := NewTransferSubmitterAdapter(mgr)

	writePluginRow := func(id string, schemes []string) {
		pluginDir := filepath.Join(tmp, "plugins", id)
		_ = os.MkdirAll(pluginDir, 0o755)
		binPath := filepath.Join(pluginDir, id+"-bin")
		_ = os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755)
		m := pluginv2.Manifest{
			ID:              id,
			Name:            id,
			Version:         "2.0.0",
			ContractVersion: pluginv2.ContractVersion,
			Entrypoint:      id + "-bin",
			Capabilities:    []string{pluginv2.CapabilityTransfer},
			TransferSchemes: schemes,
			Permissions:     pluginv2.Permissions{NetworkDomains: []string{"*"}},
		}
		rawM, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(pluginDir, "manifest.json"), rawM, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.ExecContext(ctx, `
			INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
			VALUES(?, ?, '2.0.0', '2.0', '["transfer"]', '{}', '[]', ?, 'running', 1, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
		`, id, id, binPath); err != nil {
			t.Fatal(err)
		}
	}

	writePluginRow("pan115-storage", []string{"magnet", "ed2k", "http", "https"})
	writePluginRow("qbittorrent-transfer", []string{"magnet", "torrent+base64", "http", "https"})

	p115Cli, p115Stop := startTempTransferClient(t, "pan115-storage", pluginv2.GetTransferStatusResponse{State: pluginv2.TransferStateCompleted})
	defer p115Stop()
	qbCli, qbStop := startTempTransferClient(t, "qbittorrent-transfer", pluginv2.GetTransferStatusResponse{State: pluginv2.TransferStateCompleted})
	defer qbStop()

	mgr.mu.Lock()
	mgr.procs["pan115-storage"] = &runningProc{client: p115Cli}
	mgr.procs["qbittorrent-transfer"] = &runningProc{client: qbCli}
	mgr.mu.Unlock()

	// 1. torrent+base64 skips pan115-storage and routes automatically to qbittorrent-transfer.
	resTor, err := adapter.SubmitTransfer(ctx, kernel.TransferSubmitRequest{
		WorkID:    "w1",
		Candidate: kernel.Candidate{Title: "Film.torrent", ResourceToken: "torrent+base64:AAAA"},
	})
	if err != nil || resTor.TransferPluginID != "qbittorrent-transfer" {
		t.Fatalf("expected torrent+base64 routed to qbittorrent-transfer, got %+v err=%v", resTor, err)
	}

	// 2. ed2k routes automatically to pan115-storage even though qbittorrent-transfer exists.
	resEd2k, err := adapter.SubmitTransfer(ctx, kernel.TransferSubmitRequest{
		WorkID:    "w2",
		Candidate: kernel.Candidate{Title: "Film.ed2k", ResourceToken: "ed2k://|file|a.mkv|1|2|/"},
	})
	if err != nil || resEd2k.TransferPluginID != "pan115-storage" {
		t.Fatalf("expected ed2k routed to pan115-storage, got %+v err=%v", resEd2k, err)
	}

	// 3. Global DefaultTransferPluginID governs when both plugins support magnet:.
	if err := cfg.Update(func(c *config.Config) error {
		c.DefaultTransferPluginID = "qbittorrent-transfer"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resMag, err := adapter.SubmitTransfer(ctx, kernel.TransferSubmitRequest{
		WorkID:    "w3",
		Candidate: kernel.Candidate{Title: "Film.magnet", ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"},
	})
	if err != nil || resMag.TransferPluginID != "qbittorrent-transfer" {
		t.Fatalf("expected default_transfer_plugin_id qbittorrent-transfer for magnet, got %+v err=%v", resMag, err)
	}

	// 4. Explicit incompatible TargetProviderID fails with clear protocol mismatch error.
	if _, err := adapter.SubmitTransfer(ctx, kernel.TransferSubmitRequest{
		WorkID:           "w4",
		TargetProviderID: "pan115-storage",
		Candidate:        kernel.Candidate{Title: "Film.torrent", ResourceToken: "torrent+base64:AAAA"},
	}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("expected explicit incompatible plugin rejected, got %v", err)
	}
}
