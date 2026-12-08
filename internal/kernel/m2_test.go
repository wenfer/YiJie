package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/db"
	"yijie/internal/kernel"
)

func TestMigration014SeriesColumnsAndFKClean(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "v13_to_v14.db")

	v13Specs := loadMigrationSpecsUpTo(t, 13)
	v14Specs := loadMigrationSpecsUpTo(t, 14)
	if len(v14Specs) < 14 {
		t.Fatalf("expected >= 14 migrations, got %d", len(v14Specs))
	}

	d, err := openEmptyForMigrationTest(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.ApplyMigrations(v13Specs, ""); err != nil {
		t.Fatalf("apply v1..v13: %v", err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := d.ExecContext(ctx, `INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at) VALUES('u1', 'bob', 'h', 'admin', 0, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO media_works(id, kind, title, created_at, updated_at) VALUES('wrk_s1', 'series', 'Silo', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO work_intents(id, user_id, work_id, intent_type, autonomy_mode, quality_profile_id, state, created_at, updated_at) VALUES('int_1', 'u1', 'wrk_s1', 'subscribe', 'auto', 'balanced_1080p', 'wanted', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}

	outcome, err := d.ApplyMigrations(v14Specs, filepath.Join(tmp, "bak"))
	if err != nil {
		t.Fatalf("upgrade v13->v14 failed: %v", err)
	}
	if outcome.FromVersion != 13 || outcome.ToVersion != 14 {
		t.Fatalf("unexpected migration outcome: %+v", outcome)
	}

	fkRows, err := d.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatalf("foreign_key_check failed after migration 014")
	}

	var targetSeason, fulfilled, total int
	var epsJSON string
	if err := d.QueryRowContext(ctx, `SELECT target_season, target_episodes_json, fulfilled_episodes, total_episodes FROM work_intents WHERE id = 'int_1'`).
		Scan(&targetSeason, &epsJSON, &fulfilled, &total); err != nil {
		t.Fatalf("read new work_intents columns: %v", err)
	}
	if targetSeason != 0 || epsJSON != "[]" || fulfilled != 0 || total != 0 {
		t.Fatalf("unexpected defaults: season=%d eps=%q fulfilled=%d total=%d", targetSeason, epsJSON, fulfilled, total)
	}

	for _, idx := range []string{"idx_media_works_parent_kind", "idx_work_intents_type_state"} {
		var name string
		if err := d.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil {
			t.Fatalf("expected index %s: %v", idx, err)
		}
	}
	if err := d.IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck: %v", err)
	}
}

func TestKernelSchedulerNonOverlapPanicRecoveryEventTriggerAndRunNow(t *testing.T) {
	bus := kernel.NewEventBus()
	defer bus.Close()

	sched := kernel.NewKernelScheduler(bus)

	// 1. Slow periodic job verifying non-overlapping atomic guard + RunNow conflict.
	var active atomic.Int32
	var overlaps atomic.Int32
	var slowRuns atomic.Int32
	startedCh := make(chan struct{}, 4)
	releaseCh := make(chan struct{})

	if err := sched.Register(kernel.SchedulerJobSpec{
		ID:       "slow_job",
		Name:     "Slow Periodic",
		Interval: 15 * time.Millisecond,
		Run: func(ctx context.Context) error {
			if active.Add(1) > 1 {
				overlaps.Add(1)
			}
			defer active.Add(-1)
			slowRuns.Add(1)
			select {
			case startedCh <- struct{}{}:
			default:
			}
			select {
			case <-releaseCh:
			case <-ctx.Done():
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Panicking job verifying panic recovery into last_error.
	if err := sched.Register(kernel.SchedulerJobSpec{
		ID:   "panic_job",
		Name: "Panic Job",
		Run: func(_ context.Context) error {
			panic("boom-recoverable")
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Event-triggered job on TopicSourceMounted.
	var evtTriggered atomic.Int32
	evtDoneCh := make(chan struct{}, 2)
	if err := sched.Register(kernel.SchedulerJobSpec{
		ID:            "event_job",
		Name:          "Event Triggered",
		TriggerTopics: []kernel.EventTopic{kernel.TopicSourceMounted},
		Run: func(_ context.Context) error {
			evtTriggered.Add(1)
			select {
			case evtDoneCh <- struct{}{}:
			default:
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)

	// Wait for slow_job to enter Run, then verify RunNow returns ErrJobRunning and ticks do not overlap.
	select {
	case <-startedCh:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for slow_job periodic start")
	}
	if err := sched.RunNow(ctx, "slow_job"); !errors.Is(err, kernel.ErrJobRunning) {
		t.Fatalf("expected ErrJobRunning while slow_job active, got %v", err)
	}
	time.Sleep(45 * time.Millisecond) // allow multiple ticks while slow_job is held
	close(releaseCh)

	if overlaps.Load() != 0 {
		t.Fatalf("expected 0 overlapping runs, got %d", overlaps.Load())
	}

	// Unknown job -> ErrNotFound.
	if err := sched.RunNow(ctx, "does_not_exist"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Panic job recovers cleanly and records last_error.
	if err := sched.RunNow(ctx, "panic_job"); err == nil {
		t.Fatalf("expected error from recovered panic")
	}

	// EventBus trigger invokes event_job.
	bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{SourceID: "s1", WorkID: "w1"})
	select {
	case <-evtDoneCh:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for event_job trigger")
	}

	sched.Stop()

	statuses := sched.ListJobStatus()
	if len(statuses) != 3 {
		t.Fatalf("expected 3 job statuses, got %d", len(statuses))
	}
	byID := map[string]kernel.SchedulerJobStatus{}
	for _, st := range statuses {
		byID[st.ID] = st
	}
	if byID["slow_job"].RunCount < 1 || byID["slow_job"].Running {
		t.Fatalf("unexpected slow_job status after Stop: %+v", byID["slow_job"])
	}
	if byID["panic_job"].RunCount != 1 || byID["panic_job"].LastError == "" {
		t.Fatalf("expected panic_job recovered error recorded, got %+v", byID["panic_job"])
	}
	if evtTriggered.Load() < 1 || byID["event_job"].RunCount < 1 {
		t.Fatalf("expected event_job run_count >= 1, got %+v", byID["event_job"])
	}
}

func TestRateBudgetListProviderStatuses(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	rb := kernel.NewRateBudget(kernel.ProviderBudgetConfig{
		RatePerSec:     2,
		Burst:          4,
		InitialBackoff: 10 * time.Second,
		MaxBackoff:     60 * time.Second,
		BackoffFactor:  2,
	}).WithClock(func() time.Time { return now })

	rb.Allow("pan115")
	rb.Allow("openlist")
	rb.RecordRateLimit("pan115", 0)

	list := rb.ListProviderStatuses()
	if len(list) != 2 {
		t.Fatalf("expected 2 provider statuses, got %d", len(list))
	}
	// Sorted alphabetically: openlist, pan115.
	if list[0].ProviderID != "openlist" || list[0].InBackoff || list[0].TokensRemaining != 3 {
		t.Fatalf("unexpected openlist status: %+v", list[0])
	}
	if list[1].ProviderID != "pan115" || !list[1].InBackoff || list[1].Consecutive429 != 1 || list[1].BackoffUntil == "" {
		t.Fatalf("unexpected pan115 status: %+v", list[1])
	}
}

type seriesFakeResolver struct {
	mu           sync.Mutex
	resolvedEps  []int
	confidence   float64
}

func (r *seriesFakeResolver) ResolveCandidates(_ context.Context, req kernel.ResolveRequest) ([]kernel.Candidate, error) {
	r.mu.Lock()
	r.resolvedEps = append(r.resolvedEps, req.EpisodeNumber)
	r.mu.Unlock()
	conf := r.confidence
	if conf == 0 {
		conf = 0.95
	}
	return []kernel.Candidate{
		{
			CandidateID:      fmt.Sprintf("cand_s%02de%02d", req.SeasonNumber, req.EpisodeNumber),
			ResolverPluginID: "resolver_v2",
			Title:            fmt.Sprintf("%s.S%02dE%02d.1080p.HEVC.CHS", req.Work.Title, req.SeasonNumber, req.EpisodeNumber),
			Resolution:       "1080p",
			Codec:            "hevc",
			HDR:              "hdr10",
			SubtitleTags:     []string{"zh"},
			SizeBytes:        2 * 1024 * 1024 * 1024,
			Confidence:       conf,
			ResourceToken:    fmt.Sprintf("tok_s%02de%02d", req.SeasonNumber, req.EpisodeNumber),
			ProviderHint:     "pan115",
		},
	}, nil
}

type seriesFakeTransfer struct {
	mu        sync.Mutex
	submitted map[string]string // extTaskID -> workID
	completed map[string]bool   // extTaskID -> ready to complete
	seq       int
}

func (x *seriesFakeTransfer) SubmitTransfer(_ context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.submitted == nil {
		x.submitted = make(map[string]string)
	}
	x.seq++
	extID := fmt.Sprintf("ext_%d", x.seq)
	x.submitted[extID] = req.WorkID
	return &kernel.TransferSubmitResult{
		TransferPluginID: "transfer_v2",
		ExternalTaskID:   extID,
		TargetProviderID: "pan115",
	}, nil
}

func (x *seriesFakeTransfer) GetTransferStatus(_ context.Context, _, extID string) (*kernel.TransferStatusResult, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.completed[extID] {
		return &kernel.TransferStatusResult{
			State:       kernel.AcqStateCompleted,
			ProgressPct: 100,
			MountedAsset: &kernel.TransferMountedAsset{
				ProviderID: "pan115",
				SourceKind: kernel.SourceKindVirtual,
				RemoteRef:  "pick_" + extID,
				Priority:   150,
			},
		}, nil
	}
	return &kernel.TransferStatusResult{
		State:       kernel.AcqStateRunning,
		ProgressPct: 50,
	}, nil
}

func (x *seriesFakeTransfer) CancelTransfer(_ context.Context, _, _ string) error { return nil }

func TestReconcilerSeriesSubscriptionGapCompletionAndPolling(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib_tv")
	// Make lib_tv type='series'.
	_, _ = d.Exec(`UPDATE libraries SET type = 'series' WHERE id = 'lib_tv'`)

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "125988"},
		Title:         "Silo",
		Year:          2023,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Episode 1 is already present locally!
	ep1, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: series.CanonicalKeys,
		Title:         "Silo S01E01",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     ep1.ID,
		LibraryID:  "lib_tv",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Silo/S01E01.mkv",
	}); err != nil {
		t.Fatal(err)
	}

	res := &seriesFakeResolver{}
	xfer := &seriesFakeTransfer{completed: map[string]bool{}}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: res,
		Transfer: xfer,
	})

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           series.ID,
		IntentType:       kernel.IntentSubscribe,
		AutonomyMode:     kernel.AutonomyAuto,
		QualityProfileID: "balanced_1080p",
		TargetProviderID: "pan115",
		TargetLibraryID:  "lib_tv",
		TargetSeason:     1,
		TargetEpisodes:   []int{1, 2, 3},
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}

	// Reconcile: should skip ep 1 and create transfers ONLY for missing episodes 2 & 3!
	sRes, err := rec.ReconcileSeriesSubscription(ctx, intent.ID)
	if err != nil {
		t.Fatalf("ReconcileSeriesSubscription: %v", err)
	}
	if sRes.TotalEpisodes != 3 || sRes.FulfilledEpisodes != 1 || len(sRes.CreatedTasks) != 2 {
		t.Fatalf("unexpected series reconcile result: %+v", sRes)
	}
	if len(res.resolvedEps) != 2 || res.resolvedEps[0] != 2 || res.resolvedEps[1] != 3 {
		t.Fatalf("expected resolver called ONLY for missing episodes [2,3], got %v", res.resolvedEps)
	}
	if sRes.Intent.State != kernel.IntentStateAcquiring {
		t.Fatalf("expected intent acquiring, got %s", sRes.Intent.State)
	}

	// Re-running ReconcileDueSubscriptions while tasks are active must NOT double-submit!
	reconciledCount, err := rec.ReconcileDueSubscriptions(ctx)
	if err != nil || reconciledCount != 1 {
		t.Fatalf("ReconcileDueSubscriptions: count=%d err=%v", reconciledCount, err)
	}
	if len(xfer.submitted) != 2 {
		t.Fatalf("expected no duplicate transfers, got %d", len(xfer.submitted))
	}

	// Complete ep 2 first -> fulfilled_episodes becomes 2/3, intent remains acquiring!
	xfer.mu.Lock()
	xfer.completed["ext_1"] = true
	xfer.mu.Unlock()
	if _, err := rec.PollActiveAcquisitions(ctx); err != nil {
		t.Fatalf("PollActiveAcquisitions #1: %v", err)
	}
	midIntent, _ := rec.GetIntent(ctx, intent.ID)
	if midIntent.FulfilledEpisodes != 2 || midIntent.TotalEpisodes != 3 || midIntent.State == kernel.IntentStateFulfilled {
		t.Fatalf("expected 2/3 acquiring after ep 2 completes, got %+v", midIntent)
	}

	// Complete ep 3 -> fulfilled_episodes becomes 3/3, intent transitions to fulfilled!
	xfer.mu.Lock()
	xfer.completed["ext_2"] = true
	xfer.mu.Unlock()
	if _, err := rec.PollActiveAcquisitions(ctx); err != nil {
		t.Fatalf("PollActiveAcquisitions #2: %v", err)
	}
	doneIntent, _ := rec.GetIntent(ctx, intent.ID)
	if doneIntent.FulfilledEpisodes != 3 || doneIntent.TotalEpisodes != 3 || doneIntent.State != kernel.IntentStateFulfilled {
		t.Fatalf("expected 3/3 fulfilled after ep 3 completes, got %+v", doneIntent)
	}
}

func TestSmartCollectionsUnifiedSources(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{})

	// Movie A: favorited via user_work_state + high rating 9.2 + fulfilled intent.
	wA, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "11"},
		Title:         "Interstellar",
		Year:          2014,
		Metadata:      map[string]any{"poster_url": "https://img.example/interstellar.jpg"},
	})
	srcA, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wA.ID,
		LibraryID:  "lib1",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Interstellar.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.Exec(`UPDATE media_items SET community_rating = 9.2 WHERE id = ?`, srcA.ItemID)
	_, err = graph.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:     "u1",
		WorkID:     wA.ID,
		IsFavorite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	intA, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:     "u1",
		WorkID:     wA.ID,
		IntentType: kernel.IntentWant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.ReconcileIntent(ctx, intA.ID); err != nil {
		t.Fatal(err)
	}

	// Movie B: not favorited, lower rating 7.5, mounted later (most recent).
	wB, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "22"},
		Title:         "Tenet",
		Year:          2020,
	})
	srcB, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     wB.ID,
		LibraryID:  "lib1",
		SourceKind: kernel.SourceKindVirtual,
		ProviderID: "pan115",
		RemoteRef:  "pick_tenet",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.Exec(`UPDATE media_items SET community_rating = 7.5, poster_path = '/data/images/tenet_poster.jpg' WHERE id = ?`, srcB.ItemID)

	sc := kernel.NewSmartCollections(d.DB)
	cols, err := sc.ListForUser(ctx, "u1", 10)
	if err != nil {
		t.Fatalf("ListForUser: %v", err)
	}
	if len(cols) != 4 {
		t.Fatalf("expected 4 standard collections, got %d", len(cols))
	}

	byKind := map[kernel.CollectionKind]kernel.SmartCollection{}
	for _, c := range cols {
		byKind[c.Kind] = c
	}

	if fav := byKind[kernel.CollectionFavorites]; fav.ItemCount != 1 || fav.Items[0].ID != srcA.ItemID {
		t.Fatalf("expected Interstellar in favorites, got %+v", fav)
	}
	if sub := byKind[kernel.CollectionSubscribedReady]; sub.ItemCount != 1 || sub.Items[0].ID != srcA.ItemID {
		t.Fatalf("expected Interstellar in subscribed_ready, got %+v", sub)
	}
	if top := byKind[kernel.CollectionTopRated]; top.ItemCount != 2 || top.Items[0].ID != srcA.ItemID || top.Items[1].ID != srcB.ItemID {
		t.Fatalf("expected Interstellar (9.2) before Tenet (7.5) in top_rated, got %+v", top)
	} else {
		if top.Items[0].PosterURL != "https://img.example/interstellar.jpg" {
			t.Fatalf("expected external poster_url preserved, got %q", top.Items[0].PosterURL)
		}
		wantLocalPoster := "/Items/" + srcB.ItemID + "/Images/Primary"
		if top.Items[1].PosterURL != wantLocalPoster {
			t.Fatalf("expected local disk poster_path mapped to %q, got %q", wantLocalPoster, top.Items[1].PosterURL)
		}
	}
	if recCol := byKind[kernel.CollectionRecentlyAdded]; recCol.ItemCount != 2 || len(recCol.ItemIDs()) != 2 {
		t.Fatalf("expected 2 items in recently_added, got %+v", recCol)
	}
	// Verify schema version is at least 14 in fresh openTestDB.
	ver, err := db.CurrentSchemaVersion(ctx, d.DB)
	if err != nil || ver < 14 {
		t.Fatalf("expected schema version >= 14, got %d err=%v", ver, err)
	}
}
