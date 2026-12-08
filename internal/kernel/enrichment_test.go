package kernel_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"yijie/internal/db"
	"yijie/internal/kernel"
)

type fakeEnricher struct {
	patch *kernel.MetadataPatch
	err   error
	calls atomic.Int32
}

func (f *fakeEnricher) EnrichWork(_ context.Context, _ kernel.Work) (*kernel.MetadataPatch, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.patch, nil
}

type fakeProber struct {
	tp    *kernel.TechProfile
	err   error
	calls atomic.Int32
}

func (f *fakeProber) ProbeSource(_ context.Context, _ kernel.MediaSource) (*kernel.TechProfile, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.tp, nil
}

func TestMigration015NotificationChannelsAndEnrichmentIndex(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "v14_to_v15.db")

	v14Specs := loadMigrationSpecsUpTo(t, 14)
	v15Specs := loadMigrationSpecsUpTo(t, 15)
	if len(v15Specs) < 15 {
		t.Fatalf("expected >= 15 migrations, got %d", len(v15Specs))
	}

	d, err := openEmptyForMigrationTest(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.ApplyMigrations(v14Specs, ""); err != nil {
		t.Fatalf("apply v1..v14: %v", err)
	}
	outcome, err := d.ApplyMigrations(v15Specs, filepath.Join(tmp, "bak"))
	if err != nil {
		t.Fatalf("upgrade v14->v15 failed: %v", err)
	}
	if outcome.FromVersion != 14 || outcome.ToVersion != 15 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}

	fkRows, err := d.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatalf("PRAGMA foreign_key_check reported violations after migration 015")
	}

	var tbl string
	if err := d.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='notification_channels'`).Scan(&tbl); err != nil {
		t.Fatalf("expected notification_channels table: %v", err)
	}
	for _, idx := range []string{"idx_notification_channels_enabled", "idx_media_works_enrichment"} {
		var name string
		if err := d.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil {
			t.Fatalf("expected index %s: %v", idx, err)
		}
	}
	ver, err := db.CurrentSchemaVersion(ctx, d.DB)
	if err != nil || ver < 15 {
		t.Fatalf("expected schema version >= 15, got %d err=%v", ver, err)
	}
	if err := d.IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck: %v", err)
	}
}

func TestEnrichmentPipelineRespectsLockedFieldsAndRateBudget(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig()).WithClock(func() time.Time { return now })
	graph := kernel.NewWorkGraph(d.DB, bus)

	// 1. Create a basic Work with locked title & locked overview, plus an unprobed cloud virtual source.
	work, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603"},
		Title:         "自定义片名（锁定）",
		LockedFields:  []string{"title", "overview"},
		Metadata:      map[string]any{"overview": "手动锁定的简介"},
	})
	if err != nil {
		t.Fatal(err)
	}
	src, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  "lib1",
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pick_matrix",
	})
	if err != nil {
		t.Fatal(err)
	}

	enricher := &fakeEnricher{
		patch: &kernel.MetadataPatch{
			Title:         "Should Not Overwrite Locked Title",
			OriginalTitle: "The Matrix",
			Year:          1999,
			CanonicalKeys: kernel.CanonicalKeys{IMDB: "tt0133093", Douban: "1291843"},
			Metadata: map[string]any{
				"overview":         "Should Not Overwrite Locked Overview",
				"poster_url":       "https://img.example/matrix.jpg",
				"community_rating": 8.8,
			},
		},
	}
	prober := &fakeProber{
		tp: &kernel.TechProfile{
			Container:    "mkv",
			VideoCodec:   "hevc",
			AudioCodec:   "eac3",
			Width:        3840,
			Height:       2160,
			HDR:          "dv",
			RuntimeTicks: 81_600_000_000,
		},
	}

	pipe := kernel.NewEnrichmentPipeline(d.DB, graph, bus, budget, enricher, prober)

	// Put pan115 into RateBudget backoff -> enrichment MUST defer probing (skip without calling prober!) and remain basic!
	budget.RecordRateLimit("pan115", 30*time.Second)

	batch1, err := pipe.EnrichPendingBatch(ctx, 10)
	if err != nil {
		t.Fatalf("EnrichPendingBatch #1: %v", err)
	}
	if batch1.Processed != 1 || batch1.Skipped != 1 || batch1.Enriched != 0 || batch1.Failed != 0 {
		t.Fatalf("expected 1 skipped when provider in backoff, got %+v", batch1)
	}
	if prober.calls.Load() != 0 {
		t.Fatalf("expected 0 probe calls while pan115 in RateBudget backoff, got %d", prober.calls.Load())
	}

	// Advance clock past backoff -> batch #2 succeeds, updates TechProfile & unlocked metadata while preserving locked title & overview!
	now = now.Add(35 * time.Second)
	batch2, err := pipe.EnrichPendingBatch(ctx, 10)
	if err != nil {
		t.Fatalf("EnrichPendingBatch #2: %v", err)
	}
	if batch2.Processed != 1 || batch2.Enriched != 1 || batch2.Failed != 0 {
		t.Fatalf("expected 1 enriched after backoff cleared, got %+v", batch2)
	}
	if prober.calls.Load() != 1 {
		t.Fatalf("expected 1 probe call after backoff cleared, got %d", prober.calls.Load())
	}

	gotWork, err := graph.GetWork(ctx, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotWork.EnrichmentState != kernel.EnrichmentEnriched {
		t.Fatalf("expected enriched state, got %s", gotWork.EnrichmentState)
	}
	if gotWork.Title != "自定义片名（锁定）" || gotWork.Metadata["overview"] != "手动锁定的简介" {
		t.Fatalf("locked fields were overwritten! title=%q overview=%v", gotWork.Title, gotWork.Metadata["overview"])
	}
	if gotWork.CanonicalKeys.IMDB != "tt0133093" || gotWork.CanonicalKeys.Douban != "1291843" || gotWork.Year != 1999 {
		t.Fatalf("expected unlocked keys & year enriched, got %+v", gotWork)
	}

	gotSrc, err := graph.GetSource(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSrc.TechProfile.VideoCodec != "hevc" || gotSrc.TechProfile.Height != 2160 || gotSrc.TechProfile.HDR != "dv" {
		t.Fatalf("expected probed tech_profile persisted, got %+v", gotSrc.TechProfile)
	}

	// Idempotent: re-running EnrichWorkByID on already-enriched work returns (false, nil) without calling enricher/prober.
	prevEnrichCalls := enricher.calls.Load()
	enrichedAgain, err := pipe.EnrichWorkByID(ctx, work.ID)
	if err != nil || enrichedAgain || enricher.calls.Load() != prevEnrichCalls {
		t.Fatalf("expected idempotent no-op for enriched work, enriched=%v err=%v", enrichedAgain, err)
	}
}

func TestEnrichmentPipelineEventListenerAsync(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	d := openTestDB(t)
	bus := kernel.NewEventBus()
	defer bus.Close()
	graph := kernel.NewWorkGraph(d.DB, bus)

	prober := &fakeProber{
		tp: &kernel.TechProfile{VideoCodec: "h264", Width: 1920, Height: 1080},
	}
	pipe := kernel.NewEnrichmentPipeline(d.DB, graph, bus, nil, nil, prober)
	stop := pipe.StartEventListener(ctx)
	defer stop()

	w, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "777"},
		Title:         "Async Enrich Test",
	})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := graph.GetWork(ctx, w.ID)
		if err == nil && got.EnrichmentState == kernel.EnrichmentEnriched {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, _ := graph.GetWork(ctx, w.ID)
	t.Fatalf("timed out waiting for async event enrichment, state=%s", got.EnrichmentState)
}

func TestQualityProfileValidationAndSafeDeletion(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	// Validation errors.
	if err := kernel.ValidateQualityProfile(kernel.QualityProfile{Name: ""}); !errors.Is(err, kernel.ErrInvalidInput) {
		t.Fatalf("expected empty name rejected, got %v", err)
	}
	if err := kernel.ValidateQualityProfile(kernel.QualityProfile{
		Name:  "Bad Size",
		Rules: kernel.QualityRules{MinSizeBytes: 500, MaxSizeBytes: 100},
	}); !errors.Is(err, kernel.ErrInvalidInput) {
		t.Fatalf("expected min>max rejected, got %v", err)
	}
	if err := kernel.ValidateQualityProfile(kernel.QualityProfile{
		Name:  "Bad Conf",
		Rules: kernel.QualityRules{MinConfidence: 1.5},
	}); !errors.Is(err, kernel.ErrInvalidInput) {
		t.Fatalf("expected confidence>1 rejected, got %v", err)
	}

	// Create custom HDR-required profile.
	custom, err := kernel.UpsertQualityProfile(ctx, d.DB, kernel.QualityProfile{
		ID:          "custom_dv",
		Name:        "Custom DV Only",
		Description: "Require HDR",
		Rules: kernel.QualityRules{
			PreferredResolutions: []string{"2160p", "1080p"},
			RequireHDR:           true,
			MinConfidence:        0.8,
		},
	})
	if err != nil {
		t.Fatalf("UpsertQualityProfile: %v", err)
	}

	// Verify RequireHDR gate rejects SDR candidate.
	sdrScored := kernel.ScoreCandidate(*custom, kernel.Candidate{
		CandidateID: "c_sdr",
		Title:       "Movie.2160p.SDR",
		Resolution:  "2160p",
		HDR:         "sdr",
		Confidence:  0.95,
	})
	if sdrScored.Eligible {
		t.Fatalf("expected SDR rejected when RequireHDR=true")
	}

	// Deleting default profile must be refused.
	if err := kernel.DeleteQualityProfile(ctx, d.DB, "balanced_1080p"); !errors.Is(err, kernel.ErrInvalidInput) {
		t.Fatalf("expected deleting default profile refused, got %v", err)
	}

	// Attach custom profile to a WorkIntent -> deletion must be refused while referenced!
	graph := kernel.NewWorkGraph(d.DB, nil)
	rec := kernel.NewReconciler(d.DB, graph, nil, kernel.ReconcilerConfig{})
	w, _ := graph.UpsertWork(ctx, kernel.UpsertWorkInput{Kind: kernel.WorkKindMovie, Title: "Ref Movie"})
	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           w.ID,
		IntentType:       kernel.IntentWant,
		QualityProfileID: custom.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := kernel.DeleteQualityProfile(ctx, d.DB, custom.ID); !errors.Is(err, kernel.ErrInvalidInput) {
		t.Fatalf("expected deleting referenced profile refused, got %v", err)
	}

	// Remove referencing intent -> deletion now succeeds!
	_, _ = d.Exec(`DELETE FROM work_intents WHERE id = ?`, intent.ID)
	if err := kernel.DeleteQualityProfile(ctx, d.DB, custom.ID); err != nil {
		t.Fatalf("expected unreferenced custom profile deletion to succeed, got %v", err)
	}
	if err := kernel.DeleteQualityProfile(ctx, d.DB, custom.ID); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}
}
