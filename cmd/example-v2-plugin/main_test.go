package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/sdk/pluginv2"
)

func TestPrintManifest(t *testing.T) {
	var out bytes.Buffer
	if err := pluginv2.ServeArgs(exampleV2Manifest, NewExampleV2Plugin(), []string{"--print-manifest"}, &out); err != nil {
		t.Fatalf("ServeArgs --print-manifest failed: %v", err)
	}
	var m pluginv2.Manifest
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("unmarshal manifest failed: %v", err)
	}
	if err := pluginv2.ValidateManifest(m); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	if m.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("expected contract_version %q, got %q", pluginv2.ContractVersion, m.ContractVersion)
	}
	for _, slot := range []string{
		pluginv2.CapabilityCatalog,
		pluginv2.CapabilityStorage,
		pluginv2.CapabilityResolver,
		pluginv2.CapabilityTransfer,
	} {
		if !pluginv2.HasCapability(m.Capabilities, slot) {
			t.Fatalf("expected capability %q in manifest", slot)
		}
	}
}

func TestFullM1FourSlotLifecycleOverUDS(t *testing.T) {
	// Also verify local fixture_dir loading inside an allowed directory.
	fixtureDir := t.TempDir()
	samplePath := filepath.Join(fixtureDir, "Local.Fixture.2024.mp4")
	if err := os.WriteFile(samplePath, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	perms := exampleV2Manifest.Permissions
	perms.ReadPaths = append(append([]string(nil), perms.ReadPaths...), fixtureDir)

	impl := NewExampleV2PluginWithPermissions(perms)
	srv, err := pluginv2.NewServer(exampleV2Manifest, impl)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Stop()

	sockDir, err := os.MkdirTemp("/tmp", "yjex-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "ex.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	go func() { _ = srv.Serve(lis) }()

	cli, err := pluginv2.Dial("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Handshake + Health
	hs, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "2.0.0-m1",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"base_url":    "http://127.0.0.1:18080",
			"fixture_dir": fixtureDir,
		},
	})
	if err != nil || hs.PluginID != "example-v2" || hs.ContractVersion != "2.0" {
		t.Fatalf("Handshake failed: %+v err=%v", hs, err)
	}
	hl, err := cli.Health(ctx)
	if err != nil || !hl.Healthy {
		t.Fatalf("Health failed: %+v err=%v", hl, err)
	}

	// 2. Catalog: Discover feed + Search + Detail
	feed, err := cli.ListFeed(ctx, pluginv2.ListFeedRequest{FeedID: "trending"})
	if err != nil || len(feed.Items) < 3 {
		t.Fatalf("ListFeed failed: %+v err=%v", feed, err)
	}
	searchResp, err := cli.SearchCatalog(ctx, pluginv2.SearchCatalogRequest{Query: "Dune", Kind: "movie"})
	if err != nil || len(searchResp.Items) != 1 || searchResp.Items[0].CanonicalKeys.TMDB != "438631" {
		t.Fatalf("SearchCatalog failed: %+v err=%v", searchResp, err)
	}
	detail, err := cli.GetWorkDetail(ctx, pluginv2.GetWorkDetailRequest{
		CanonicalKeys: pluginv2.CanonicalKeys{TMDB: "83867"},
	})
	if err != nil || detail.Work.Title != "Andor" || len(detail.Episodes) != 3 {
		t.Fatalf("GetWorkDetail failed: %+v err=%v", detail, err)
	}

	// Capture baseline Storage change cursor before acquisition.
	baselineDir, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/"})
	if err != nil || len(baselineDir.Entries) < 2 {
		t.Fatalf("baseline ListDir failed (expected seeded + fixture_dir entry): %+v err=%v", baselineDir, err)
	}
	cursorBefore := baselineDir.ChangeCursor

	// 3. Resolver: ResolveCandidates for Dune
	cands, err := cli.ResolveCandidates(ctx, pluginv2.ResolveCandidatesRequest{
		WorkID:        "work-dune-2021",
		Kind:          "movie",
		CanonicalKeys: searchResp.Items[0].CanonicalKeys,
		Title:         searchResp.Items[0].Title,
		Year:          searchResp.Items[0].Year,
	})
	if err != nil || len(cands.Candidates) != 2 {
		t.Fatalf("ResolveCandidates failed: %+v err=%v", cands, err)
	}
	best := cands.Candidates[0]
	if best.TechProfile.Resolution != "2160p" || best.Confidence < 0.9 {
		t.Fatalf("unexpected top candidate: %+v", best)
	}

	// 4. Transfer: SubmitTransfer carrying work_id + resource_token
	sub, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:           "work-dune-2021",
		ResourceToken:    best.ResourceToken,
		TargetProviderID: "example-v2",
		TargetDir:        "/movies/dune",
		Title:            best.Title,
	})
	if err != nil || sub.TransferID == "" || sub.State != pluginv2.TransferStateRunning {
		t.Fatalf("SubmitTransfer failed: %+v err=%v", sub, err)
	}

	// 5. Transfer: Poll GetTransferStatus -> running -> completed with remote_ref & work_id
	st1, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: sub.TransferID})
	if err != nil || st1.State != pluginv2.TransferStateRunning || st1.ProgressPct != 60 {
		t.Fatalf("expected running on poll 1: %+v err=%v", st1, err)
	}
	st2, err := cli.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: sub.TransferID})
	if err != nil || st2.State != pluginv2.TransferStateCompleted || st2.WorkID != "work-dune-2021" || st2.RemoteRef == "" || len(st2.Artifacts) != 1 {
		t.Fatalf("expected completed with bound remote_ref on poll 2: %+v err=%v", st2, err)
	}

	// 6. Storage: ListDir & WatchChanges observe the materialized virtual asset
	acquiredDir, err := cli.ListDir(ctx, pluginv2.ListDirRequest{Path: "/movies/dune"})
	if err != nil || len(acquiredDir.Entries) != 1 || acquiredDir.Entries[0].RemoteRef != st2.RemoteRef {
		t.Fatalf("expected acquired asset in ListDir: %+v err=%v", acquiredDir, err)
	}
	changes, err := cli.WatchChanges(ctx, pluginv2.WatchChangesRequest{Cursor: cursorBefore})
	if err != nil || len(changes.Changes) != 1 || changes.Changes[0].Op != pluginv2.ChangeOpUpsert || changes.Changes[0].RemoteRef != st2.RemoteRef {
		t.Fatalf("expected WatchChanges upsert for %q: %+v err=%v", st2.RemoteRef, changes, err)
	}

	// 7. Storage: ResolveStream returns playable URL (redirect and proxy modes)
	streamResp, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:  st2.RemoteRef,
		ClientName: "Infuse",
	})
	if err != nil || !strings.HasPrefix(streamResp.URL, "http://127.0.0.1:18080/exv2/movies/dune/") || streamResp.DeliveryMode != pluginv2.DeliveryModeRedirect {
		t.Fatalf("ResolveStream redirect failed: %+v err=%v", streamResp, err)
	}
	proxyResp, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:     st2.RemoteRef,
		PreferredMode: pluginv2.DeliveryModeProxy,
	})
	if err != nil || proxyResp.DeliveryMode != pluginv2.DeliveryModeProxy || proxyResp.Headers["X-YiJie-Plugin"] != "example-v2" {
		t.Fatalf("ResolveStream proxy failed: %+v err=%v", proxyResp, err)
	}

	// 8. CancelTransfer & negative paths
	subCancel, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "work-cancel",
		ResourceToken: "tok:fallback:cancel-me",
	})
	if err != nil {
		t.Fatalf("SubmitTransfer for cancel failed: %v", err)
	}
	cancelResp, err := cli.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: subCancel.TransferID})
	if err != nil || !cancelResp.Canceled || cancelResp.State != pluginv2.TransferStateCanceled {
		t.Fatalf("CancelTransfer failed: %+v err=%v", cancelResp, err)
	}
	if _, err := cli.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:        "work-err",
		ResourceToken: "error://boom",
	}); err == nil {
		t.Fatalf("expected error:// token rejection")
	}
	if _, err := cli.ResolveStream(ctx, pluginv2.ResolveStreamRequest{RemoteRef: "nonexistent"}); err == nil {
		t.Fatalf("expected nonexistent remote_ref error")
	}
}
