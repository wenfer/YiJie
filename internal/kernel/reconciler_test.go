package kernel_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"yijie/internal/kernel"
)

type fakeResolver struct {
	candidates []kernel.Candidate
	err        error
}

func (f *fakeResolver) ResolveCandidates(_ context.Context, _ kernel.ResolveRequest) ([]kernel.Candidate, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.candidates, nil
}

type fakeTransfer struct {
	submitCalls int
	immediate   *kernel.TransferMountedAsset
	pollStates  []kernel.TransferStatusResult
	pollIdx     int
}

func (f *fakeTransfer) SubmitTransfer(_ context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	f.submitCalls++
	return &kernel.TransferSubmitResult{
		TransferPluginID: "transfer_115",
		ExternalTaskID:   "ext_task_1",
		TargetProviderID: req.TargetProviderID,
		ImmediateSource:  f.immediate,
	}, nil
}

func (f *fakeTransfer) GetTransferStatus(_ context.Context, _, _ string) (*kernel.TransferStatusResult, error) {
	if f.pollIdx >= len(f.pollStates) {
		return &kernel.TransferStatusResult{State: kernel.AcqStateRunning, ProgressPct: 50}, nil
	}
	res := f.pollStates[f.pollIdx]
	f.pollIdx++
	return &res, nil
}

func (f *fakeTransfer) CancelTransfer(_ context.Context, _, _ string) error {
	return nil
}

func TestQualityProfileDeterministicScoring(t *testing.T) {
	profile := kernel.DefaultQualityProfile()
	profile.Rules.ExcludeKeywords = []string{"cam", "ts"}

	cands := []kernel.Candidate{
		{
			CandidateID:   "c_low_conf",
			Title:         "Dune.2021.1080p.HEVC.CHS",
			Resolution:    "1080p",
			Codec:         "x265",
			HDR:           "hdr10",
			SubtitleTags:  []string{"中字"},
			SizeBytes:     4 * 1024 * 1024 * 1024,
			Confidence:    0.40, // below 0.75 gate
			ResourceToken: "tok_low",
		},
		{
			CandidateID:   "c_good",
			Title:         "Dune.2021.1080p.HDR10.H265.CHS",
			Resolution:    "1080p",
			Codec:         "hevc",
			HDR:           "hdr10",
			SubtitleTags:  []string{"chs"},
			SizeBytes:     6 * 1024 * 1024 * 1024,
			Confidence:    0.95,
			ResourceToken: "tok_good",
		},
		{
			CandidateID:   "c_cam",
			Title:         "Dune.2021.1080p.CAM.Rip",
			Resolution:    "1080p",
			Codec:         "h264",
			SizeBytes:     2 * 1024 * 1024 * 1024,
			Confidence:    0.99,
			ResourceToken: "tok_cam",
		},
		{
			CandidateID:   "c_oversize",
			Title:         "Dune.2021.4K.Remux",
			Resolution:    "4k",
			Codec:         "hevc",
			HDR:           "dv",
			SubtitleTags:  []string{"zh"},
			SizeBytes:     60 * 1024 * 1024 * 1024, // exceeds 20GB limit
			Confidence:    0.95,
			ResourceToken: "tok_big",
		},
	}

	ranked := kernel.RankCandidates(profile, cands)
	if len(ranked) != 4 {
		t.Fatalf("expected 4 ranked candidates, got %d", len(ranked))
	}
	if ranked[0].Candidate.CandidateID != "c_good" || !ranked[0].Eligible {
		t.Fatalf("expected c_good ranked #1 and eligible, got %+v", ranked[0])
	}
	for _, sc := range ranked[1:] {
		if sc.Eligible {
			t.Fatalf("expected %s ineligible, got eligible with score %.2f", sc.Candidate.CandidateID, sc.Score)
		}
		if len(sc.RejectReasons) == 0 {
			t.Fatalf("expected reject reasons on %s", sc.Candidate.CandidateID)
		}
	}
}

func TestReconcilerAutoModeFullLifecycleAndZeroGuessMount(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	allCh, unsub := bus.SubscribeAll(64)
	defer unsub()

	graph := kernel.NewWorkGraph(d.DB, bus)
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "438631"},
		Title:         "Dune",
		Year:          2021,
	})
	if err != nil {
		t.Fatal(err)
	}

	res := &fakeResolver{
		candidates: []kernel.Candidate{
			{
				CandidateID:      "cand_best",
				ResolverPluginID: "resolver_demo",
				Title:            "Dune.2021.1080p.HEVC.HDR10.CHS",
				Resolution:       "1080p",
				Codec:            "hevc",
				HDR:              "hdr10",
				SubtitleTags:     []string{"zh"},
				SizeBytes:        5 * 1024 * 1024 * 1024,
				Confidence:       0.94,
				ResourceToken:    "magnet_or_share_token",
				ProviderHint:     "pan115",
			},
		},
	}
	xfer := &fakeTransfer{
		pollStates: []kernel.TransferStatusResult{
			{State: kernel.AcqStateRunning, ProgressPct: 45},
			{
				State:       kernel.AcqStateCompleted,
				ProgressPct: 100,
				MountedAsset: &kernel.TransferMountedAsset{
					ProviderID: "pan115",
					SourceKind: kernel.SourceKindVirtual,
					// Deliberately opaque non-parseable filename to prove zero filename guessing!
					RemoteRef: "opaque_pickcode_998877",
					Priority:  150,
				},
			},
		},
	}

	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: res,
		Transfer: xfer,
	})

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           work.ID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		QualityProfileID: "balanced_1080p",
		TargetProviderID: "pan115",
		TargetLibraryID:  "lib1",
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}

	reconciled, err := rec.ReconcileIntent(ctx, intent.ID)
	if err != nil {
		t.Fatalf("ReconcileIntent: %v", err)
	}
	if reconciled.Intent.State != kernel.IntentStateAcquiring || reconciled.Task == nil {
		t.Fatalf("expected auto intent acquiring with task, got %+v", reconciled)
	}

	// First poll: 45% running.
	task1, err := rec.PollAcquisition(ctx, reconciled.Task.ID)
	if err != nil {
		t.Fatalf("PollAcquisition #1: %v", err)
	}
	if task1.State != kernel.AcqStateRunning || task1.ProgressPct != 45 {
		t.Fatalf("expected running 45%%, got %+v", task1)
	}

	// Second poll: completed -> mounts MediaSource directly onto work.ID & fulfills intent!
	task2, err := rec.PollAcquisition(ctx, reconciled.Task.ID)
	if err != nil {
		t.Fatalf("PollAcquisition #2: %v", err)
	}
	if task2.State != kernel.AcqStateCompleted || task2.BoundSourceID == "" {
		t.Fatalf("expected completed task with bound source, got %+v", task2)
	}

	finalIntent, err := rec.GetIntent(ctx, intent.ID)
	if err != nil || finalIntent.State != kernel.IntentStateFulfilled {
		t.Fatalf("expected fulfilled intent, got %+v err=%v", finalIntent, err)
	}

	loadedWork, err := graph.GetWork(ctx, work.ID)
	if err != nil || len(loadedWork.Sources) != 1 {
		t.Fatalf("expected 1 mounted source on work %s, got %+v err=%v", work.ID, loadedWork, err)
	}
	src := loadedWork.Sources[0]
	if src.RemoteRef != "opaque_pickcode_998877" || src.LibraryID != "lib1" || src.ItemID == "" {
		t.Fatalf("expected direct zero-guess mount with lib1 projection, got %+v", src)
	}

	// Verify key domain events were published.
	topics := map[kernel.EventTopic]int{}
	for {
		select {
		case evt := <-allCh:
			topics[evt.Topic]++
		default:
			goto doneDrain
		}
	}
doneDrain:
	for _, wantTopic := range []kernel.EventTopic{
		kernel.TopicWorkUpserted,
		kernel.TopicIntentChanged,
		kernel.TopicAcquisitionUpdated,
		kernel.TopicSourceMounted,
	} {
		if topics[wantTopic] == 0 {
			t.Fatalf("expected event topic %s to be emitted, got topics=%+v", wantTopic, topics)
		}
	}
}

func TestReconcilerManualModeLowConfidenceAndAlreadyPlayable(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	// Case 1: Auto mode + low-confidence candidate pauses in awaiting_confirm.
	wLow, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "100"},
		Title:         "Ambiguous Film",
	})
	resLow := &fakeResolver{
		candidates: []kernel.Candidate{
			{
				CandidateID:   "c1",
				Title:         "Ambiguous.1080p.HEVC",
				Resolution:    "1080p",
				Codec:         "hevc",
				Confidence:    0.55, // below default 0.75
				ResourceToken: "tok_1",
			},
		},
	}
	xfer := &fakeTransfer{
		immediate: &kernel.TransferMountedAsset{
			ProviderID: "openlist",
			SourceKind: kernel.SourceKindVirtual,
			RemoteRef:  "/cloud/ambiguous.mkv",
		},
	}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: resLow,
		Transfer: xfer,
	})
	intLow, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       "u1",
		WorkID:       wLow.ID,
		IntentType:   kernel.IntentWant,
		AutonomyMode: kernel.AutonomyAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	outLow, err := rec.ReconcileIntent(ctx, intLow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outLow.Intent.State != kernel.IntentStateAwaitingConfirm || xfer.submitCalls != 0 {
		t.Fatalf("expected auto low-confidence intent paused in awaiting_confirm without transfer, got state=%s submits=%d", outLow.Intent.State, xfer.submitCalls)
	}

	// Manual confirmation triggers transfer (and immediate completion mounts source + fulfills intent!).
	task, err := rec.ConfirmCandidate(ctx, intLow.ID, "c1")
	if err != nil {
		t.Fatalf("ConfirmCandidate: %v", err)
	}
	if task.State != kernel.AcqStateCompleted || task.BoundSourceID == "" {
		t.Fatalf("expected immediate completion after ConfirmCandidate, got %+v", task)
	}
	afterConfirm, _ := rec.GetIntent(ctx, intLow.ID)
	if afterConfirm.State != kernel.IntentStateFulfilled {
		t.Fatalf("expected intent fulfilled after ConfirmCandidate, got %s", afterConfirm.State)
	}

	// Case 2: Manual mode pauses even when top candidate is high confidence.
	wManual, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "200"},
		Title:         "Manual Selection Film",
	})
	resHigh := &fakeResolver{
		candidates: []kernel.Candidate{
			{
				CandidateID:   "c_hi",
				Title:         "Manual.1080p.HEVC.CHS",
				Resolution:    "1080p",
				Codec:         "hevc",
				HDR:           "hdr10",
				SubtitleTags:  []string{"zh"},
				SizeBytes:     4 * 1024 * 1024 * 1024,
				Confidence:    0.98,
				ResourceToken: "tok_hi",
			},
		},
	}
	recManual := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: resHigh,
		Transfer: xfer,
	})
	intManual, _ := recManual.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       "u1",
		WorkID:       wManual.ID,
		IntentType:   kernel.IntentSubscribe,
		AutonomyMode: kernel.AutonomyManual,
	})
	outManual, err := recManual.ReconcileIntent(ctx, intManual.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outManual.Intent.State != kernel.IntentStateAwaitingConfirm {
		t.Fatalf("expected manual mode paused in awaiting_confirm, got %s", outManual.Intent.State)
	}

	// Case 3: Auto-fulfill when a playable source is ALREADY mounted.
	wAlready, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "300"},
		Title:         "Already In Library",
	})
	_, err = graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wAlready.ID,
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/already.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	intAlready, _ := recManual.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       "u1",
		WorkID:       wAlready.ID,
		IntentType:   kernel.IntentWant,
		AutonomyMode: kernel.AutonomyManual,
	})
	outAlready, err := recManual.ReconcileIntent(ctx, intAlready.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outAlready.Intent.State != kernel.IntentStateFulfilled || outAlready.Source == nil {
		t.Fatalf("expected immediate auto-fulfill for already-mounted work, got %+v", outAlready)
	}
}

func TestReconcilerEventListenerAndRateBudgetProtection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	budget.RecordRateLimit("pan115", 10*time.Second)

	res := &fakeResolver{
		candidates: []kernel.Candidate{
			{
				CandidateID:   "c1",
				Title:         "Movie.1080p.HEVC.CHS",
				Resolution:    "1080p",
				Codec:         "hevc",
				HDR:           "hdr10",
				SubtitleTags:  []string{"zh"},
				SizeBytes:     3 * 1024 * 1024 * 1024,
				Confidence:    0.95,
				ResourceToken: "tok_1",
				ProviderHint:  "pan115",
			},
		},
	}
	xfer := &fakeTransfer{}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: res,
		Transfer: xfer,
		Budget:   budget,
	})

	// Rate-limited provider must return ErrRateLimited without calling transfer plugin.
	wRL, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "400"},
		Title:         "Rate Limited Film",
	})
	intRL, _ := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           wRL.ID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "pan115",
	})
	if _, err := rec.ReconcileIntent(ctx, intRL.ID); !errors.Is(err, kernel.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited when provider is in backoff, got %v", err)
	}
	if xfer.submitCalls != 0 {
		t.Fatalf("expected 0 transfer calls when rate limited, got %d", xfer.submitCalls)
	}

	// Event-driven listener automatically fulfills open intent when source is mounted externally.
	stop := rec.StartEventListener(ctx)
	defer stop()

	wEvt, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "500"},
		Title:         "Event Fulfilled Film",
	})
	intEvt, _ := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:       "u1",
		WorkID:       wEvt.ID,
		IntentType:   kernel.IntentWant,
		AutonomyMode: kernel.AutonomyManual,
	})
	intentCh, unsub := bus.Subscribe(kernel.TopicIntentChanged, 8)
	defer unsub()

	if _, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wEvt.ID,
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/event_film.mkv",
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case evt := <-intentCh:
			if p, ok := evt.Payload.(kernel.IntentChangedEvent); ok && p.IntentID == intEvt.ID && p.State == kernel.IntentStateFulfilled {
				return
			}
		case <-deadline:
			cur, _ := rec.GetIntent(ctx, intEvt.ID)
			t.Fatalf("timed out waiting for event-driven fulfillment, current intent=%+v", cur)
		}
	}
}

type fakeLocalIntake struct {
	calls int
	err   error
}

func (f *fakeLocalIntake) IntakeLocalFile(_ context.Context, req kernel.LocalIntakeRequest) (*kernel.LocalIntakeResult, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &kernel.LocalIntakeResult{
		FinalPath: "/library" + req.SourcePath,
		RootPath:  "/library",
		LibraryID: req.TargetLibraryID,
		ModeUsed:  "hardlink",
		SizeBytes: 2048,
	}, nil
}

func TestReconcilerLocalArtifactsIntakeAndFailureHandling(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib_series")
	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	// Series + 2 local episode artifacts should mount with SourceKindLocal and post-intake FilePath.
	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "9527"},
		Title:         "Andor",
		Year:          2022,
	})
	if err != nil {
		t.Fatal(err)
	}

	res := &fakeResolver{
		candidates: []kernel.Candidate{
			{
				CandidateID:   "qb_c1",
				Title:         "Andor.S01.1080p.WEB-DL",
				Resolution:    "1080p",
				Codec:         "hevc",
				Confidence:    0.96,
				ResourceToken: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				ProviderHint:  "qbittorrent-transfer",
			},
		},
	}
	xfer := &fakeTransfer{
		pollStates: []kernel.TransferStatusResult{
			{
				State:       kernel.AcqStateCompleted,
				ProgressPct: 100,
				Artifacts: []kernel.TransferArtifact{
					{
						SourceKind:    kernel.SourceKindLocal,
						RemoteRef:     "deadbeef/Andor.S01E01.mkv",
						LocalPath:     "/downloads/Andor.S01E01.mkv",
						Label:         "Andor.S01E01.mkv",
						SeasonNumber:  1,
						EpisodeNumber: 1,
					},
					{
						SourceKind:    kernel.SourceKindLocal,
						RemoteRef:     "deadbeef/Andor.S01E02.mkv",
						LocalPath:     "/downloads/Andor.S01E02.mkv",
						Label:         "Andor.S01E02.mkv",
						SeasonNumber:  1,
						EpisodeNumber: 2,
					},
				},
			},
		},
	}
	intake := &fakeLocalIntake{}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver:    res,
		Transfer:    xfer,
		LocalIntake: intake,
	})

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           series.ID,
		IntentType:       kernel.IntentSubscribe,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "qbittorrent-transfer",
		TargetLibraryID:  "lib_series",
		TargetSeason:     1,
		TargetEpisodes:   []int{1, 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	reconcileOut, err := rec.ReconcileIntent(ctx, intent.ID)
	if err != nil || reconcileOut.Task == nil {
		t.Fatalf("ReconcileIntent failed: %v", err)
	}
	polled, err := rec.PollAcquisition(ctx, reconcileOut.Task.ID)
	if err != nil {
		t.Fatalf("PollAcquisition local artifacts failed: %v", err)
	}
	if polled.State != kernel.AcqStateCompleted || intake.calls != 2 {
		t.Fatalf("expected completed task with 2 intake calls, got state=%s calls=%d", polled.State, intake.calls)
	}

	// Verify episodes exist and mounted sources have SourceKindLocal + post-intake FilePath.
	eps, err := graph.ListWorks(ctx, kernel.ListWorksFilter{
		Kind:         kernel.WorkKindEpisode,
		ParentWorkID: series.ID,
	})
	if err != nil || len(eps) != 2 {
		t.Fatalf("expected 2 episodes mounted, got %d err=%v", len(eps), err)
	}
	for _, ep := range eps {
		srcs, sErr := graph.ListSources(ctx, ep.ID, false)
		if sErr != nil || len(srcs) != 1 {
			t.Fatalf("expected 1 source for episode %d, got %+v err=%v", ep.EpisodeNumber, srcs, sErr)
		}
		if srcs[0].SourceKind != kernel.SourceKindLocal || !strings.HasPrefix(srcs[0].FilePath, "/library/downloads/") {
			t.Fatalf("unexpected local episode source: %+v", srcs[0])
		}
	}

	// Intake failure must keep task non-completed.
	failFilm, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "9528"},
		Title:         "BadPathMovie",
	})
	failXfer := &fakeTransfer{
		pollStates: []kernel.TransferStatusResult{
			{
				State:       kernel.AcqStateCompleted,
				ProgressPct: 100,
				MountedAsset: &kernel.TransferMountedAsset{
					ProviderID: "qbittorrent-transfer",
					SourceKind: kernel.SourceKindLocal,
					RemoteRef:  "badhash/bad.mkv",
					FilePath:   "/forbidden/bad.mkv",
				},
			},
		},
	}
	failRec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver:    res,
		Transfer:    failXfer,
		LocalIntake: &fakeLocalIntake{err: errors.New("outside allowed root")},
	})
	failIntent, _ := failRec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           failFilm.ID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "qbittorrent-transfer",
	})
	failOut, _ := failRec.ReconcileIntent(ctx, failIntent.ID)
	if _, pErr := failRec.PollAcquisition(ctx, failOut.Task.ID); pErr == nil {
		t.Fatalf("expected PollAcquisition error when local intake rejects path")
	}
	curTask, _ := failRec.GetAcquisitionTask(ctx, failOut.Task.ID)
	if curTask.State == kernel.AcqStateCompleted {
		t.Fatalf("task must remain uncompleted after intake error")
	}
}
