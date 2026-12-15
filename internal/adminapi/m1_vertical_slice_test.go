package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

type testV2Bridge struct {
	pluginID string
	client   *pluginv2.Client
}

func (b *testV2Bridge) ResolveCandidates(ctx context.Context, req kernel.ResolveRequest) ([]kernel.Candidate, error) {
	resp, err := b.client.ResolveCandidates(ctx, pluginv2.ResolveCandidatesRequest{
		WorkID: req.Work.ID,
		Kind:   string(req.Work.Kind),
		CanonicalKeys: pluginv2.CanonicalKeys{
			TMDB:    req.Work.CanonicalKeys.TMDB,
			IMDB:    req.Work.CanonicalKeys.IMDB,
			Douban:  req.Work.CanonicalKeys.Douban,
			Bangumi: req.Work.CanonicalKeys.Bangumi,
		},
		Title: req.Work.Title,
		Year:  int32(req.Work.Year),
	})
	if err != nil {
		return nil, err
	}
	out := make([]kernel.Candidate, 0, len(resp.Candidates))
	for _, c := range resp.Candidates {
		out = append(out, kernel.Candidate{
			CandidateID:      c.CandidateID,
			ResolverPluginID: b.pluginID,
			Title:            c.Title,
			Resolution:       c.TechProfile.Resolution,
			Codec:            c.TechProfile.VideoCodec,
			HDR:              c.TechProfile.HDR,
			SubtitleTags:     c.TechProfile.SubtitleTags,
			SizeBytes:        c.TechProfile.SizeBytes,
			Confidence:       c.Confidence,
			ResourceToken:    c.ResourceToken,
			ProviderHint:     c.ProviderHint,
		})
	}
	return out, nil
}

func (b *testV2Bridge) SubmitTransfer(ctx context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	resp, err := b.client.SubmitTransfer(ctx, pluginv2.SubmitTransferRequest{
		WorkID:           req.WorkID,
		ResourceToken:    req.Candidate.ResourceToken,
		TargetProviderID: req.TargetProviderID,
		Title:            req.Candidate.Title,
	})
	if err != nil {
		return nil, err
	}
	return &kernel.TransferSubmitResult{
		TransferPluginID: b.pluginID,
		ExternalTaskID:   resp.TransferID,
		TargetProviderID: b.pluginID,
	}, nil
}

func (b *testV2Bridge) GetTransferStatus(ctx context.Context, _, externalTaskID string) (*kernel.TransferStatusResult, error) {
	resp, err := b.client.GetTransferStatus(ctx, pluginv2.GetTransferStatusRequest{TransferID: externalTaskID})
	if err != nil {
		return nil, err
	}
	state := kernel.AcquisitionState(resp.State)
	if resp.State == pluginv2.TransferStateQueued {
		state = kernel.AcqStatePending
	}
	res := &kernel.TransferStatusResult{
		State:       state,
		ProgressPct: int(resp.ProgressPct),
		ErrorDetail: resp.Message,
	}
	if resp.State == pluginv2.TransferStateCompleted {
		ref := resp.RemoteRef
		var tp kernel.TechProfile
		if len(resp.Artifacts) > 0 {
			if ref == "" {
				ref = resp.Artifacts[0].RemoteRef
			}
			if a := resp.Artifacts[0].TechProfile; a != nil {
				tp = kernel.TechProfile{
					Container:    a.Container,
					VideoCodec:   a.VideoCodec,
					AudioCodec:   a.AudioCodec,
					Resolution:   a.Resolution,
					HDR:          a.HDR,
					SizeBytes:    a.SizeBytes,
					SubtitleTags: a.SubtitleTags,
				}
			}
		}
		res.MountedAsset = &kernel.TransferMountedAsset{
			ProviderID:  b.pluginID,
			SourceKind:  kernel.SourceKindVirtual,
			RemoteRef:   ref,
			TechProfile: tp,
			Priority:    150,
		}
	}
	return res, nil
}

func (b *testV2Bridge) CancelTransfer(ctx context.Context, _, externalTaskID string) error {
	_, err := b.client.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: externalTaskID})
	return err
}

func (b *testV2Bridge) ResolveStream(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
	resp, err := b.client.ResolveStream(ctx, pluginv2.ResolveStreamRequest{
		RemoteRef:  req.RemoteRef,
		ClientName: req.ClientName,
		RemoteIP:   req.ClientIP,
	})
	if err != nil {
		return nil, err
	}
	exp := time.Now().UTC().Add(10 * time.Minute)
	if resp.ExpiresAtUnix > 0 {
		exp = time.Unix(resp.ExpiresAtUnix, 0).UTC()
	}
	return &delivery.ResolvedStream{
		URL:       resp.URL,
		Headers:   resp.Headers,
		Mode:      resp.DeliveryMode,
		Kind:      resp.StreamKind,
		ExpiresAt: exp,
	}, nil
}

func TestM1AdminAPIVerticalSliceEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	// 1. Upstream media server returning deterministic bytes for virtual stream delivery.
	const streamBody = "yijie-m1-e2e-adminapi-virtual-stream-bytes"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, streamBody)
	}))
	defer upstream.Close()

	// 2. Build & start live cmd/example-v2-plugin over a short UDS socket.
	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "example-v2-plugin")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binPath, "../../cmd/example-v2-plugin").CombinedOutput(); err != nil {
		t.Fatalf("build example-v2-plugin: %v\n%s", err, string(out))
	}
	sockDir, err := os.MkdirTemp("/tmp", "yjadm-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "p.sock")

	proc := exec.CommandContext(ctx, binPath, "--socket", sockPath)
	if err := proc.Start(); err != nil {
		t.Fatalf("start example-v2-plugin: %v", err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	v2Cli, err := pluginv2.Dial(sockPath)
	if err != nil {
		t.Fatalf("dial v2 plugin: %v", err)
	}
	defer v2Cli.Close()
	if _, err := v2Cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "m1-test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"base_url":      upstream.URL,
			"delivery_mode": pluginv2.DeliveryModeRedirect,
		},
	}); err != nil {
		t.Fatalf("handshake v2 plugin: %v", err)
	}

	// 3. Construct AdminAPI with Kernel + Reconciler + Unified Delivery Engine.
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
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)

	adminUser, err := authSvc.CreateUser(ctx, "m1admin", "secret123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := authSvc.Authenticate(ctx, "m1admin", "secret123", "admin", auth.ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}

	movieDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(movieDir, 0o755)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{movieDir})
	if err != nil {
		t.Fatal(err)
	}

	bus := kernel.NewEventBus()
	defer bus.Close()
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	wg := kernel.NewWorkGraph(d.DB, bus)
	bridge := &testV2Bridge{pluginID: "example-v2", client: v2Cli}
	rec := kernel.NewReconciler(d.DB, wg, bus, kernel.ReconcilerConfig{
		Resolver: bridge,
		Transfer: bridge,
		Budget:   budget,
	})
	delEng := delivery.NewEngine(delivery.Options{
		DB:       d.DB,
		Resolver: bridge,
		GuardOpts: delivery.GuardOptions{
			AllowedLANHosts: func() []string { return []string{"127.0.0.1", "localhost"} },
		},
		OnTrace: func(_ context.Context, tr delivery.DeliveryTrace) {
			bus.Publish(kernel.TopicDeliveryTraced, kernel.DeliveryTracedEvent{
				TraceID:        tr.ID,
				WorkID:         tr.WorkID,
				SourceID:       tr.SourceID,
				ClientName:     tr.ClientName,
				Decision:       tr.Decision,
				FallbackReason: tr.FallbackReason,
				UpstreamStatus: tr.UpstreamStatus,
				LatencyMs:      tr.LatencyMs,
			})
		},
	})

	srv := NewServer(Deps{
		DB:         d.DB,
		Cfg:        cfg,
		Auth:       authSvc,
		Lib:        libSvc,
		Events:     events,
		WorkGraph:  wg,
		Reconciler: rec,
		Delivery:   delEng,
		EventBus:   bus,
		RateBudget: budget,
	})

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		return rr
	}

	// 4. Verify quality profiles endpoint.
	qpRR := doJSON(http.MethodGet, "/api/v1/quality-profiles", nil)
	if qpRR.Code != http.StatusOK {
		t.Fatalf("GET /quality-profiles status=%d body=%s", qpRR.Code, qpRR.Body.String())
	}
	var qpResp struct {
		Items []qualityProfileView `json:"items"`
	}
	if err := json.Unmarshal(qpRR.Body.Bytes(), &qpResp); err != nil || len(qpResp.Items) < 3 {
		t.Fatalf("expected >= 3 quality profiles, got %+v err=%v", qpResp, err)
	}

	// 5. Discover -> POST /api/v1/intents (manual mode -> awaiting_confirm with scored candidates).
	createRR := doJSON(http.MethodPost, "/api/v1/intents", map[string]any{
		"title":              "Dune",
		"year":               2021,
		"kind":               "movie",
		"tmdb_id":            "438631",
		"intent_type":        "want",
		"autonomy_mode":      "manual",
		"quality_profile_id": "balanced_1080p",
		"target_provider_id": "example-v2",
		"target_library_id":  lib.ID,
		"auto_reconcile":     true,
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("POST /intents status=%d body=%s", createRR.Code, createRR.Body.String())
	}
	var createResp struct {
		Intent workIntentView `json:"intent"`
		WorkID string         `json:"work_id"`
	}
	if err := json.Unmarshal(createRR.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create intent: %v", err)
	}
	if createResp.Intent.State != kernel.IntentStateAwaitingConfirm || len(createResp.Intent.Candidates) == 0 {
		t.Fatalf("expected awaiting_confirm with scored candidates, got %+v", createResp.Intent)
	}

	// 6. Confirm candidate #0 -> starts transfer acquisition task.
	confirmRR := doJSON(http.MethodPost, "/api/v1/intents/"+createResp.Intent.ID+"/confirm", map[string]any{
		"candidate_index": 0,
	})
	if confirmRR.Code != http.StatusOK {
		t.Fatalf("POST /intents/{id}/confirm status=%d body=%s", confirmRR.Code, confirmRR.Body.String())
	}
	var confirmResp struct {
		Intent workIntentView      `json:"intent"`
		Task   acquisitionTaskView `json:"task"`
	}
	if err := json.Unmarshal(confirmRR.Body.Bytes(), &confirmResp); err != nil {
		t.Fatalf("decode confirm resp: %v", err)
	}
	if confirmResp.Task.ID == "" {
		t.Fatalf("expected acquisition task from confirm, got %+v", confirmResp)
	}

	// 7. Poll acquisition until completed -> directly mounts zero-.strm virtual source with work_id + projects media_items!
	var finalIntent workIntentView
	var finalTask acquisitionTaskView
	for i := 0; i < 5; i++ {
		pollRR := doJSON(http.MethodPost, "/api/v1/acquisitions/"+confirmResp.Task.ID+"/poll", nil)
		if pollRR.Code != http.StatusOK {
			t.Fatalf("POST /acquisitions/{id}/poll status=%d body=%s", pollRR.Code, pollRR.Body.String())
		}
		var pollResp struct {
			Task   acquisitionTaskView `json:"task"`
			Intent workIntentView      `json:"intent"`
		}
		_ = json.Unmarshal(pollRR.Body.Bytes(), &pollResp)
		finalTask = pollResp.Task
		finalIntent = pollResp.Intent
		if finalTask.State == kernel.AcqStateCompleted {
			break
		}
	}
	if finalTask.State != kernel.AcqStateCompleted || finalTask.BoundSourceID == "" {
		t.Fatalf("expected completed acquisition task, got %+v", finalTask)
	}
	if finalIntent.State != kernel.IntentStateFulfilled || finalIntent.ProjectedItemID == "" {
		t.Fatalf("expected fulfilled intent with projected_item_id, got %+v", finalIntent)
	}

	// Verify no .strm files were created on disk!
	entries, _ := os.ReadDir(movieDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".strm") {
			t.Fatalf("unexpected .strm file written to disk: %s", e.Name())
		}
	}

	// 8. Stream projected virtual item via Cinema Web Player (/api/v1/player/items/{id}/stream -> delivery.Engine proxy).
	streamRR := doJSON(http.MethodGet, "/api/v1/player/items/"+finalIntent.ProjectedItemID+"/stream", nil)
	if streamRR.Code != http.StatusOK || streamRR.Body.String() != streamBody {
		t.Fatalf("expected 200 stream payload, got status=%d body=%q", streamRR.Code, streamRR.Body.String())
	}

	// 9. Report player progress -> mirrored to WorkGraph UserWorkState!
	progRR := doJSON(http.MethodPost, "/api/v1/player/progress", map[string]any{
		"item_id":      finalIntent.ProjectedItemID,
		"position_sec": 120.0,
		"is_paused":    false,
	})
	if progRR.Code != http.StatusNoContent {
		t.Fatalf("POST /player/progress status=%d body=%s", progRR.Code, progRR.Body.String())
	}
	uws, err := wg.GetUserWorkState(ctx, adminUser.ID, createResp.WorkID)
	if err != nil || uws.PositionTicks != 120*10_000_000 {
		t.Fatalf("expected mirrored UserWorkState position=120s, got %+v err=%v", uws, err)
	}

	// 10. Query Console Delivery Traces -> trace recorded with decision=proxy & upstream_status=200!
	traceRR := doJSON(http.MethodGet, "/api/v1/delivery/traces?work_id="+createResp.WorkID+"&limit=20", nil)
	if traceRR.Code != http.StatusOK {
		t.Fatalf("GET /delivery/traces status=%d body=%s", traceRR.Code, traceRR.Body.String())
	}
	var traceResp struct {
		Items []delivery.DeliveryTrace `json:"items"`
	}
	if err := json.Unmarshal(traceRR.Body.Bytes(), &traceResp); err != nil || len(traceResp.Items) == 0 {
		t.Fatalf("expected >= 1 delivery trace for work %s, got %+v err=%v", createResp.WorkID, traceResp, err)
	}
	if traceResp.Items[0].SourceID != finalTask.BoundSourceID || traceResp.Items[0].Decision != delivery.DecisionProxy || traceResp.Items[0].UpstreamStatus != http.StatusOK {
		t.Fatalf("unexpected delivery trace: %+v", traceResp.Items[0])
	}

	// 11. Verify Virtual Mounts CRUD.
	vmCreateRR := doJSON(http.MethodPost, "/api/v1/virtual-mounts", map[string]any{
		"name":        "Cloud Movies",
		"plugin_id":   "example-v2",
		"remote_path": "/movies",
		"library_id":  lib.ID,
	})
	if vmCreateRR.Code != http.StatusCreated {
		t.Fatalf("POST /virtual-mounts status=%d body=%s", vmCreateRR.Code, vmCreateRR.Body.String())
	}
	var vm virtualMountView
	_ = json.Unmarshal(vmCreateRR.Body.Bytes(), &vm)
	vmListRR := doJSON(http.MethodGet, "/api/v1/virtual-mounts", nil)
	if vmListRR.Code != http.StatusOK || !strings.Contains(vmListRR.Body.String(), vm.ID) {
		t.Fatalf("GET /virtual-mounts status=%d body=%s", vmListRR.Code, vmListRR.Body.String())
	}
	vmDupRR := doJSON(http.MethodPost, "/api/v1/virtual-mounts", map[string]any{
		"name":        "Duplicate Cloud Movies",
		"plugin_id":   "example-v2",
		"remote_path": "/movies",
		"library_id":  lib.ID,
	})
	if vmDupRR.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate virtual mount, got %d body=%s", vmDupRR.Code, vmDupRR.Body.String())
	}
	vmDelRR := doJSON(http.MethodDelete, "/api/v1/virtual-mounts/"+vm.ID, nil)
	if vmDelRR.Code != http.StatusOK {
		t.Fatalf("DELETE /virtual-mounts status=%d body=%s", vmDelRR.Code, vmDelRR.Body.String())
	}
}
