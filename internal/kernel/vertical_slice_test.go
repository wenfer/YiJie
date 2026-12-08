package kernel_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/sdk/pluginv2"
)

type v2PluginBridge struct {
	pluginID string
	client   *pluginv2.Client
}

func (b *v2PluginBridge) ResolveCandidates(ctx context.Context, req kernel.ResolveRequest) ([]kernel.Candidate, error) {
	var epRange *pluginv2.EpisodeRange
	if req.SeasonNumber > 0 || req.EpisodeNumber > 0 {
		epRange = &pluginv2.EpisodeRange{
			Season:       int32(req.SeasonNumber),
			EpisodeStart: int32(req.EpisodeNumber),
			EpisodeEnd:   int32(req.EpisodeNumber),
		}
	}
	resp, err := b.client.ResolveCandidates(ctx, pluginv2.ResolveCandidatesRequest{
		WorkID: req.Work.ID,
		Kind:   string(req.Work.Kind),
		CanonicalKeys: pluginv2.CanonicalKeys{
			TMDB:    req.Work.CanonicalKeys.TMDB,
			IMDB:    req.Work.CanonicalKeys.IMDB,
			Douban:  req.Work.CanonicalKeys.Douban,
			Bangumi: req.Work.CanonicalKeys.Bangumi,
		},
		Title:        req.Work.Title,
		Year:         int32(req.Work.Year),
		EpisodeRange: epRange,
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

func (b *v2PluginBridge) SubmitTransfer(ctx context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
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

func (b *v2PluginBridge) GetTransferStatus(ctx context.Context, _, externalTaskID string) (*kernel.TransferStatusResult, error) {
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

func (b *v2PluginBridge) CancelTransfer(ctx context.Context, _, externalTaskID string) error {
	_, err := b.client.CancelTransfer(ctx, pluginv2.CancelTransferRequest{TransferID: externalTaskID})
	return err
}

func (b *v2PluginBridge) ResolveStream(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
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

func TestM1VerticalSliceWithLiveExampleV2Plugin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Start a local upstream media HTTP server serving fake MP4 bytes.
	const samplePayload = "yijie-m1-vertical-slice-virtual-stream-payload"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, samplePayload)
	}))
	defer upstream.Close()

	// 2. Build and launch cmd/example-v2-plugin over a real POSIX UDS socket.
	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "example-v2-plugin")
	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, "../../cmd/example-v2-plugin")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build example-v2-plugin: %v\n%s", err, string(out))
	}

	sockDir, err := os.MkdirTemp("/tmp", "yjv2-*")
	if err != nil {
		t.Fatalf("mkdirtemp sock dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "p.sock")
	proc := exec.CommandContext(ctx, binPath, "--socket", sockPath)
	proc.Stdout = os.Stdout
	proc.Stderr = os.Stderr
	if err := proc.Start(); err != nil {
		t.Fatalf("start example-v2-plugin: %v", err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	client, err := pluginv2.Dial(sockPath)
	if err != nil {
		t.Fatalf("dial example-v2-plugin: %v", err)
	}
	defer client.Close()

	hs, err := client.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
		Config: map[string]string{
			"base_url":      upstream.URL,
			"delivery_mode": pluginv2.DeliveryModeProxy,
		},
	})
	if err != nil || hs.ContractVersion != pluginv2.ContractVersion {
		t.Fatalf("handshake failed: hs=%+v err=%v", hs, err)
	}

	// 3. Wire clean-slate kernel + Unified Delivery Engine against SQLite.
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib_movies")
	bus := kernel.NewEventBus()
	defer bus.Close()

	bridge := &v2PluginBridge{pluginID: "example-v2", client: client}
	graph := kernel.NewWorkGraph(d.DB, bus)
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: bridge,
		Transfer: bridge,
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

	// 4. Discover -> UpsertWork (Dune TMDB 438631) -> CreateIntent(auto) -> ReconcileIntent -> PollAcquisition.
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "438631"},
		Title:         "Dune",
		Year:          2021,
	})
	if err != nil {
		t.Fatalf("UpsertWork: %v", err)
	}
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           work.ID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		QualityProfileID: "balanced_1080p",
		TargetProviderID: "example-v2",
		TargetLibraryID:  "lib_movies",
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}
	recRes, err := rec.ReconcileIntent(ctx, intent.ID)
	if err != nil {
		t.Fatalf("ReconcileIntent: %v", err)
	}
	if recRes.Task == nil || recRes.Intent.State != kernel.IntentStateAcquiring {
		t.Fatalf("expected acquiring task from example-v2-plugin, got %+v", recRes)
	}

	// Poll until example-v2-plugin completes and Reconciler mounts MediaSource directly with work_id (zero .strm files).
	var task *kernel.AcquisitionTask
	for i := 0; i < 5; i++ {
		task, err = rec.PollAcquisition(ctx, recRes.Task.ID)
		if err != nil {
			t.Fatalf("PollAcquisition #%d: %v", i, err)
		}
		if task.State == kernel.AcqStateCompleted {
			break
		}
	}
	if task == nil || task.State != kernel.AcqStateCompleted || task.BoundSourceID == "" {
		t.Fatalf("expected completed acquisition with bound source, got %+v", task)
	}

	best, err := graph.BestPlayableSource(ctx, work.ID)
	if err != nil {
		t.Fatalf("BestPlayableSource: %v", err)
	}
	if best.SourceKind != kernel.SourceKindVirtual || best.ItemID == "" || strings.HasSuffix(best.FilePath, ".strm") {
		t.Fatalf("expected zero-.strm virtual source projected to media_items, got %+v", best)
	}

	// 5. Play mounted virtual source through Unified Delivery Engine & verify delivery_traces!
	httpReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/stream/%s", best.ID), nil)
	rr := httptest.NewRecorder()
	if err := delEng.DeliverVirtual(ctx, rr, httpReq, delivery.DeliveryRequest{
		WorkID:     work.ID,
		SourceID:   best.ID,
		ProviderID: best.ProviderID,
		RemoteRef:  best.RemoteRef,
		ClientName: "Infuse",
	}); err != nil {
		t.Fatalf("DeliverVirtual: %v", err)
	}
	if rr.Code != http.StatusOK || rr.Body.String() != samplePayload {
		t.Fatalf("expected 200 with sample payload, got status=%d body=%q", rr.Code, rr.Body.String())
	}

	traces, err := delEng.ListTraces(ctx, delivery.TraceFilter{WorkID: work.ID, Limit: 10})
	if err != nil || len(traces) == 0 {
		t.Fatalf("expected delivery trace recorded for work %s, got %+v err=%v", work.ID, traces, err)
	}
	if traces[0].SourceID != best.ID || traces[0].Decision != delivery.DecisionProxy || traces[0].UpstreamStatus != http.StatusOK {
		t.Fatalf("unexpected delivery trace: %+v", traces[0])
	}
}
