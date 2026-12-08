package kernel

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"yijie/internal/db"
)

func openAuditTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "audit_p0.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestMigration016DiscoverFavoritesPluginProvider(t *testing.T) {
	ctx := context.Background()
	d := openAuditTestDB(t)

	var version int
	if err := d.DB.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if version < 16 {
		t.Fatalf("expected schema_migrations >= 16, got %d", version)
	}

	fkRows, err := d.DB.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatalf("unexpected foreign_key_check violation after migration 016")
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO users(id, username, password_hash, role, created_at, updated_at)
		VALUES('u-fav', 'favuser', 'hash', 'admin', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}

	for _, tc := range []struct {
		id       string
		provider string
		canonKey string
	}{
		{"df-1", "tmdb", "tmdb:movie:550"},
		{"df-2", "douban", "douban:movie:1292052"},
		{"df-3", "plugin:bangumi-v2", "plugin:bangumi-v2:tv:bgm-425998"},
	} {
		_, err := d.DB.ExecContext(ctx, `
			INSERT INTO discover_favorites(id, user_id, canonical_key, provider, media_type, title, created_at, updated_at)
			VALUES(?, 'u-fav', ?, ?, 'tv', 'Demo', ?, ?)
		`, tc.id, tc.canonKey, tc.provider, now, now)
		if err != nil {
			t.Fatalf("expected provider %q to succeed, got err: %v", tc.provider, err)
		}
	}

	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO discover_favorites(id, user_id, canonical_key, provider, media_type, title, created_at, updated_at)
		VALUES('df-bad', 'u-fav', 'unknown:movie:1', 'unknown-src', 'movie', 'Bad', ?, ?)
	`, now, now)
	if err == nil {
		t.Fatalf("expected CHECK constraint error for invalid provider")
	}
}

func TestSmartCollectionsLibraryScoping(t *testing.T) {
	ctx := context.Background()
	d := openAuditTestDB(t)
	bus := NewEventBus()
	defer bus.Close()
	wg := NewWorkGraph(d.DB, bus)
	sc := NewSmartCollections(d.DB)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, libID := range []string{"lib-a", "lib-b"} {
		_, err := d.DB.ExecContext(ctx, `
			INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at)
			VALUES(?, ?, 'movie', '[]', ?, ?)
		`, libID, libID, now, now)
		if err != nil {
			t.Fatalf("insert library %s: %v", libID, err)
		}
	}
	_, err := d.DB.ExecContext(ctx, `
		INSERT INTO users(id, username, password_hash, role, created_at, updated_at)
		VALUES('u-scope', 'scopeuser', 'hash', 'user', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}

	wA, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "Alpha Movie",
		Year:          2024,
		CanonicalKeys: CanonicalKeys{TMDB: "1001"},
	})
	if err != nil {
		t.Fatalf("UpsertWork A: %v", err)
	}
	wB, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "Beta Movie",
		Year:          2025,
		CanonicalKeys: CanonicalKeys{TMDB: "1002"},
	})
	if err != nil {
		t.Fatalf("UpsertWork B: %v", err)
	}

	if _, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:      wA.ID,
		LibraryID:   "lib-a",
		SourceKind:  SourceKindLocal,
		FilePath:    "/media/a/alpha.mkv",
		TechProfile: TechProfile{RuntimeTicks: 6000000000},
	}); err != nil {
		t.Fatalf("MountSource A: %v", err)
	}
	if _, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:      wB.ID,
		LibraryID:   "lib-b",
		SourceKind:  SourceKindLocal,
		FilePath:    "/media/b/beta.mkv",
		TechProfile: TechProfile{RuntimeTicks: 6000000000},
	}); err != nil {
		t.Fatalf("MountSource B: %v", err)
	}

	for _, wid := range []string{wA.ID, wB.ID} {
		if _, err := wg.SetUserWorkState(ctx, UserWorkState{
			UserID:        "u-scope",
			WorkID:        wid,
			PositionTicks: 1500000000,
			IsFavorite:    true,
			LastPlayedAt:  now,
		}); err != nil {
			t.Fatalf("SetUserWorkState %s: %v", wid, err)
		}
	}

	// Unrestricted (nil): sees both works.
	allCols, err := sc.ListForUserInLibraries(ctx, "u-scope", nil, 20)
	if err != nil {
		t.Fatalf("ListForUserInLibraries(nil): %v", err)
	}
	for _, col := range allCols {
		if col.Kind == CollectionRecentlyAdded || col.Kind == CollectionFavorites {
			if len(col.Items) != 2 {
				t.Fatalf("unrestricted %s expected 2 items, got %d", col.Kind, len(col.Items))
			}
		}
	}

	// Scoped to lib-a only: must never leak Beta Movie from lib-b.
	libACols, err := sc.ListForUserInLibraries(ctx, "u-scope", []string{"lib-a"}, 20)
	if err != nil {
		t.Fatalf("ListForUserInLibraries([lib-a]): %v", err)
	}
	for _, col := range libACols {
		if col.Kind == CollectionRecentlyAdded || col.Kind == CollectionFavorites {
			if len(col.Items) != 1 || col.Items[0].WorkID != wA.ID {
				t.Fatalf("scoped lib-a %s expected only %s, got %+v", col.Kind, wA.ID, col.Items)
			}
		}
	}

	// Non-nil empty slice: must return empty collections (deny all).
	emptyCols, err := sc.ListForUserInLibraries(ctx, "u-scope", []string{}, 20)
	if err != nil {
		t.Fatalf("ListForUserInLibraries([]): %v", err)
	}
	for _, col := range emptyCols {
		if len(col.Items) != 0 {
			t.Fatalf("empty allowed libs %s expected 0 items, got %d", col.Kind, len(col.Items))
		}
	}

	// Direct GetCollectionInLibraries check + Episode favorite support.
	favA, err := sc.GetCollectionInLibraries(ctx, "u-scope", CollectionFavorites, []string{"lib-a"}, 10)
	if err != nil {
		t.Fatalf("GetCollectionInLibraries: %v", err)
	}
	if len(favA.Items) != 1 || favA.Items[0].WorkID != wA.ID {
		t.Fatalf("expected only %s in lib-a favorites, got %+v", wA.ID, favA.Items)
	}

	// Verify favorited Episode appears in CollectionFavorites (for Jellyfin P1 contract).
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, created_at, updated_at)
		VALUES('ep-fav-1', 'lib-a', 'Episode', 'Fav Episode 1', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert episode: %v", err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, is_favorite, updated_at)
		VALUES('u-scope', 'ep-fav-1', 1, ?)
	`, now)
	if err != nil {
		t.Fatalf("insert ep favorite: %v", err)
	}
	favWithEp, err := sc.GetCollectionInLibraries(ctx, "u-scope", CollectionFavorites, []string{"lib-a"}, 10)
	if err != nil {
		t.Fatalf("GetCollectionInLibraries with episode: %v", err)
	}
	foundEp := false
	for _, it := range favWithEp.Items {
		if it.ID == "ep-fav-1" {
			foundEp = true
		}
	}
	if !foundEp {
		t.Fatalf("expected favorited Episode ep-fav-1 in favorites collection, got %+v", favWithEp.Items)
	}
}

type multiArtifactStubSubmitter struct {
	lastReq   TransferSubmitRequest
	artifacts []TransferArtifact
	submitErr error
	pollErr   error
}

func (s *multiArtifactStubSubmitter) SubmitTransfer(_ context.Context, req TransferSubmitRequest) (*TransferSubmitResult, error) {
	s.lastReq = req
	if s.submitErr != nil {
		return nil, s.submitErr
	}
	return &TransferSubmitResult{
		TransferPluginID: "pan115",
		ExternalTaskID:   "tx-pack-1",
		TargetProviderID: "pan115",
	}, nil
}

func (s *multiArtifactStubSubmitter) GetTransferStatus(_ context.Context, _, _ string) (*TransferStatusResult, error) {
	if s.pollErr != nil {
		return nil, s.pollErr
	}
	return &TransferStatusResult{
		State:       AcqStateCompleted,
		ProgressPct: 100,
		Artifacts:   s.artifacts,
	}, nil
}

func (s *multiArtifactStubSubmitter) CancelTransfer(_ context.Context, _, _ string) error {
	return nil
}

type staticCandidateResolver struct {
	cands []Candidate
	err   error
}

func (r *staticCandidateResolver) ResolveCandidates(_ context.Context, _ ResolveRequest) ([]Candidate, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.cands, nil
}

func TestReconcilerMultiArtifactSeasonPackAndRateLimitBackoff(t *testing.T) {
	ctx := context.Background()
	d := openAuditTestDB(t)
	bus := NewEventBus()
	defer bus.Close()
	wg := NewWorkGraph(d.DB, bus)
	budget := NewRateBudget(ProviderBudgetConfig{
		RatePerSec:     10,
		Burst:          10,
		InitialBackoff: 30 * time.Second,
		MaxBackoff:     5 * time.Minute,
		BackoffFactor:  2,
	})

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, uid := range []string{"u-pack", "u-rl"} {
		_, err := d.DB.ExecContext(ctx, `
			INSERT INTO users(id, username, password_hash, role, created_at, updated_at)
			VALUES(?, ?, 'hash', 'admin', ?, ?)
		`, uid, uid, now, now)
		if err != nil {
			t.Fatalf("insert user %s: %v", uid, err)
		}
	}

	seriesWork, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindSeries,
		Title:         "Multi Pack Show",
		Year:          2025,
		CanonicalKeys: CanonicalKeys{TMDB: "77777"},
	})
	if err != nil {
		t.Fatalf("UpsertWork series: %v", err)
	}

	resolver := &staticCandidateResolver{
		cands: []Candidate{{
			CandidateID:      "cand-s01-pack",
			ResolverPluginID: "resolver-v2",
			ProviderHint:     "pan115",
			Title:            "Multi Pack Show S01 2160p HDR",
			Resolution:       "2160p",
			HDR:              "HDR10",
			Codec:            "hevc",
			SubtitleTags:     []string{"chs"},
			SizeBytes:        20 * 1024 * 1024 * 1024,
			Confidence:       0.95,
			ResourceToken:    "share://pack-s01",
		}},
	}
	submitter := &multiArtifactStubSubmitter{
		artifacts: []TransferArtifact{
			{RemoteRef: "fid-ep1", Label: "S01E01", SeasonNumber: 1, EpisodeNumber: 1, TechProfile: TechProfile{Resolution: "2160p", HDR: "HDR10"}},
			{RemoteRef: "fid-ep2", Label: "S01E02", SeasonNumber: 1, EpisodeNumber: 2, TechProfile: TechProfile{Resolution: "2160p", HDR: "HDR10"}},
			{RemoteRef: "fid-ep3", Label: "S01E03", SeasonNumber: 1, EpisodeNumber: 3, TechProfile: TechProfile{Resolution: "2160p", HDR: "HDR10"}},
		},
	}

	rec := NewReconciler(d.DB, wg, bus, ReconcilerConfig{
		Resolver: resolver,
		Transfer: submitter,
		Budget:   budget,
	})
	intent, err := rec.CreateIntent(ctx, CreateIntentInput{
		UserID:       "u-pack",
		WorkID:       seriesWork.ID,
		IntentType:   IntentWant,
		AutonomyMode: AutonomyAuto,
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}

	if _, err := rec.ReconcileIntent(ctx, intent.ID); err != nil {
		t.Fatalf("ReconcileIntent: %v", err)
	}

	tasks, err := rec.ListAcquisitionTasks(ctx, intent.ID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("expected 1 acquisition task, got len=%d err=%v", len(tasks), err)
	}

	polled, err := rec.PollAcquisition(ctx, tasks[0].ID)
	if err != nil {
		t.Fatalf("PollAcquisition: %v", err)
	}
	if polled.State != AcqStateCompleted {
		t.Fatalf("expected completed acquisition, got %s", polled.State)
	}

	// Verify all 3 episode Works were created and each has a mounted virtual source.
	var epCount, srcCount int
	if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_works WHERE parent_work_id = ? AND kind = 'episode'`, seriesWork.ID).Scan(&epCount); err != nil {
		t.Fatalf("count episodes: %v", err)
	}
	if epCount != 3 {
		t.Fatalf("expected 3 child episode works, got %d", epCount)
	}
	if err := d.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM media_sources ms
		JOIN media_works mw ON mw.id = ms.work_id
		WHERE mw.parent_work_id = ? AND ms.source_kind = 'virtual' AND ms.missing = 0
	`, seriesWork.ID).Scan(&srcCount); err != nil {
		t.Fatalf("count episode sources: %v", err)
	}
	if srcCount != 3 {
		t.Fatalf("expected 3 mounted virtual episode sources, got %d", srcCount)
	}

	// Verify rate limit 429 error triggers RateBudget exponential backoff.
	rlWork, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "Rate Limited Film",
		CanonicalKeys: CanonicalKeys{TMDB: "88888"},
	})
	if err != nil {
		t.Fatalf("UpsertWork rl: %v", err)
	}
	rlSubmitter := &multiArtifactStubSubmitter{
		submitErr: errors.New("upstream returned HTTP 429 Too Many Requests"),
	}
	rlRec := NewReconciler(d.DB, wg, bus, ReconcilerConfig{
		Resolver: resolver,
		Transfer: rlSubmitter,
		Budget:   budget,
	})
	rlIntent, err := rlRec.CreateIntent(ctx, CreateIntentInput{
		UserID:       "u-rl",
		WorkID:       rlWork.ID,
		IntentType:   IntentWant,
		AutonomyMode: AutonomyAuto,
	})
	if err != nil {
		t.Fatalf("CreateIntent rl: %v", err)
	}
	_, _ = rlRec.ReconcileIntent(ctx, rlIntent.ID)

	st := budget.Status("pan115")
	if !st.InBackoff || st.ConsecutiveFailures == 0 {
		t.Fatalf("expected pan115 to enter rate-limit backoff after 429, got %+v", st)
	}
}

func TestReconcilerSourceRemovedDowngradesFulfilledIntent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := openAuditTestDB(t)
	bus := NewEventBus()
	defer bus.Close()
	wg := NewWorkGraph(d.DB, bus)
	rec := NewReconciler(d.DB, wg, bus, ReconcilerConfig{})
	rec.StartEventListener(ctx)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO users(id, username, password_hash, role, created_at, updated_at)
		VALUES('u-rm', 'u-rm', 'hash', 'admin', ?, ?)
	`, now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	w, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "Removable Source Film",
		Year:          2025,
		CanonicalKeys: CanonicalKeys{TMDB: "99001"},
	})
	if err != nil {
		t.Fatalf("UpsertWork: %v", err)
	}

	s1, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:     w.ID,
		ProviderID: "pan115",
		SourceKind: SourceKindVirtual,
		RemoteRef:  "fid-1",
	})
	if err != nil {
		t.Fatalf("MountSource s1: %v", err)
	}
	s2, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:     w.ID,
		ProviderID: "quark",
		SourceKind: SourceKindVirtual,
		RemoteRef:  "fid-2",
	})
	if err != nil {
		t.Fatalf("MountSource s2: %v", err)
	}

	intent, err := rec.CreateIntent(ctx, CreateIntentInput{
		UserID:       "u-rm",
		WorkID:       w.ID,
		IntentType:   IntentWant,
		AutonomyMode: AutonomyAuto,
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v", err)
	}
	res, err := rec.ReconcileIntent(ctx, intent.ID)
	if err != nil {
		t.Fatalf("ReconcileIntent: %v", err)
	}
	if res.Intent.State != IntentStateFulfilled {
		t.Fatalf("expected fulfilled intent, got %s", res.Intent.State)
	}

	// Unmounting 1 of 2 sources must keep intent fulfilled.
	if err := wg.UnmountSource(ctx, s1.ID, true); err != nil {
		t.Fatalf("UnmountSource s1: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	afterFirst, err := rec.GetIntent(ctx, intent.ID)
	if err != nil {
		t.Fatalf("GetIntent afterFirst: %v", err)
	}
	if afterFirst.State != IntentStateFulfilled {
		t.Fatalf("expected intent to stay fulfilled while s2 remains, got %s", afterFirst.State)
	}

	// Unmounting the last remaining source must downgrade intent to wanted (source_removed).
	if err := wg.UnmountSource(ctx, s2.ID, true); err != nil {
		t.Fatalf("UnmountSource s2: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var finalIntent *WorkIntent
	for time.Now().Before(deadline) {
		got, gErr := rec.GetIntent(ctx, intent.ID)
		if gErr == nil && got != nil && got.State == IntentStateWanted {
			finalIntent = got
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalIntent == nil {
		got, _ := rec.GetIntent(ctx, intent.ID)
		t.Fatalf("expected intent downgraded to wanted after last source removed, got %+v", got)
	}
	if finalIntent.LastReason != "source_removed" {
		t.Fatalf("expected last_reason=source_removed, got %q", finalIntent.LastReason)
	}
}

type noopMetadataEnricher struct{}

func (noopMetadataEnricher) EnrichWork(_ context.Context, w Work) (*MetadataPatch, error) {
	return &MetadataPatch{
		Title: w.Title,
		Metadata: map[string]any{
			"enriched_by": "stress_test",
		},
	}, nil
}

func TestConcurrentSQLiteWritesNoBusy(t *testing.T) {
	ctx := context.Background()
	d := openAuditTestDB(t)
	bus := NewEventBus()
	defer bus.Close()
	wg := NewWorkGraph(d.DB, bus)
	enr := NewEnrichmentPipeline(d.DB, wg, bus, nil, noopMetadataEnricher{}, nil)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := d.DB.ExecContext(ctx, `
		INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at)
		VALUES('lib-stress', 'Stress', 'movie', '[]', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}

	const workers = 12
	const opsPerWorker = 10
	errCh := make(chan error, workers*opsPerWorker*3)
	var group sync.WaitGroup

	// Concurrent writers: UpsertWork + MountSource + EnrichmentPipeline + readers.
	for g := 0; g < workers; g++ {
		group.Add(1)
		go func(workerID int) {
			defer group.Done()
			for i := 0; i < opsPerWorker; i++ {
				w, uErr := wg.UpsertWork(ctx, UpsertWorkInput{
					Kind:          WorkKindMovie,
					Title:         fmt.Sprintf("Concurrent Movie %d-%d", workerID, i),
					Year:          2025,
					CanonicalKeys: CanonicalKeys{TMDB: fmt.Sprintf("9%02d%03d", workerID, i)},
				})
				if uErr != nil {
					errCh <- fmt.Errorf("worker %d upsert %d: %w", workerID, i, uErr)
					continue
				}
				if _, mErr := wg.MountSource(ctx, MountSourceInput{
					WorkID:     w.ID,
					LibraryID:  "lib-stress",
					ProviderID: "pan115",
					SourceKind: SourceKindVirtual,
					RemoteRef:  fmt.Sprintf("/Movies/c_%d_%d.mkv", workerID, i),
					FilePath:   fmt.Sprintf("virtual://pan115/Movies/c_%d_%d.mkv", workerID, i),
				}); mErr != nil {
					errCh <- fmt.Errorf("worker %d mount %d: %w", workerID, i, mErr)
				}
			}
		}(g)
	}
	for r := 0; r < 3; r++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := 0; i < 8; i++ {
				if _, eErr := enr.EnrichPendingBatch(ctx, 15); eErr != nil {
					errCh <- fmt.Errorf("enrich batch: %w", eErr)
				}
				if _, lErr := wg.ListWorks(ctx, ListWorksFilter{Limit: 50}); lErr != nil {
					errCh <- fmt.Errorf("list works: %w", lErr)
				}
			}
		}()
	}

	group.Wait()
	close(errCh)

	var errs []error
	for e := range errCh {
		errs = append(errs, e)
	}
	if len(errs) > 0 {
		t.Fatalf("expected 0 SQLITE_BUSY/write errors under concurrency, got %d (first: %v)", len(errs), errs[0])
	}
}

func TestNoDuplicateOrphanStubOnVirtualMountAndAcquisition(t *testing.T) {
	ctx := context.Background()
	d := openAuditTestDB(t)
	bus := NewEventBus()
	defer bus.Close()
	wg := NewWorkGraph(d.DB, bus)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := d.DB.ExecContext(ctx, `
		INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at)
		VALUES('lib-movies', '电影', 'movie', '[]', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO users(id, username, password_hash, role, created_at, updated_at)
		VALUES('u-dune', 'dune', 'hash', 'admin', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// Step 1: VirtualMount syncs "/Movies/Dune.2021.1080p.mkv" (parsed English title "Dune", year 2021, no tmdb_id).
	vmWork, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:  WorkKindMovie,
		Title: "Dune",
		Year:  2021,
		CanonicalKeys: CanonicalKeys{
			LocalKey: "virtual:example-v2-plugin:/Movies/Dune.2021.1080p.mkv",
		},
	})
	if err != nil {
		t.Fatalf("UpsertWork virtual mount: %v", err)
	}
	vmSrc, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:     vmWork.ID,
		LibraryID:  "lib-movies",
		ProviderID: "example-v2-plugin",
		SourceKind: SourceKindVirtual,
		RemoteRef:  "/Movies/Dune.2021.1080p.mkv",
		FilePath:   "virtual://example-v2-plugin/Movies/Dune.2021.1080p.mkv",
	})
	if err != nil {
		t.Fatalf("MountSource virtual mount: %v", err)
	}
	// Mark user favorite on the initial virtual mount item so we also test state migration.
	_, err = d.DB.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, is_favorite, updated_at)
		VALUES('u-dune', ?, 1, ?)
	`, vmSrc.ItemID, now)
	if err != nil {
		t.Fatalf("insert user_item_data: %v", err)
	}

	// Step 2: Acquisition acquires "沙丘" (tmdb_id=438631, Chinese title only, no OriginalTitle)
	// and mounts the SAME (provider_id, remote_ref) into lib-movies.
	acqWork, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "沙丘",
		Year:          2021,
		CanonicalKeys: CanonicalKeys{TMDB: "438631"},
	})
	if err != nil {
		t.Fatalf("UpsertWork acquisition: %v", err)
	}
	acqSrc, err := wg.MountSource(ctx, MountSourceInput{
		WorkID:     acqWork.ID,
		LibraryID:  "lib-movies",
		ProviderID: "example-v2-plugin",
		SourceKind: SourceKindVirtual,
		RemoteRef:  "/Movies/Dune.2021.1080p.mkv",
		FilePath:   "virtual://example-v2-plugin/Movies/Dune.2021.1080p.mkv",
	})
	if err != nil {
		t.Fatalf("MountSource acquisition: %v", err)
	}

	// Verify ONLY ONE playable media_items and ONE media_works exist (zero orphan 0-source stubs).
	var itemCount, workCount, srcCount int
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE library_id = 'lib-movies'`).Scan(&itemCount)
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_works`).Scan(&workCount)
	_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE item_id = ? AND missing = 0`, acqSrc.ItemID).Scan(&srcCount)
	if itemCount != 1 {
		t.Fatalf("expected exactly 1 media_items (no orphan stub), got %d", itemCount)
	}
	if workCount != 1 {
		t.Fatalf("expected exactly 1 media_works after orphan cleanup, got %d", workCount)
	}
	if srcCount != 1 {
		t.Fatalf("expected 1 playable source attached to surviving item %s, got %d", acqSrc.ItemID, srcCount)
	}

	// Verify user favorite survived item merge.
	var fav int
	if err := d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = 'u-dune' AND item_id = ?`, acqSrc.ItemID).Scan(&fav); err != nil || fav != 1 {
		t.Fatalf("expected migrated is_favorite=1 on %s, got fav=%d err=%v", acqSrc.ItemID, fav, err)
	}

	// Step 3: UpsertWork with OriginalTitle matching an existing Work merges directly (no 2nd Work).
	wOrig, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:  WorkKindMovie,
		Title: "Interstellar",
		Year:  2014,
		CanonicalKeys: CanonicalKeys{
			LocalKey: "virtual:example-v2-plugin:/Movies/Interstellar.2014.mkv",
		},
	})
	if err != nil {
		t.Fatalf("UpsertWork Interstellar: %v", err)
	}
	wEnriched, err := wg.UpsertWork(ctx, UpsertWorkInput{
		Kind:          WorkKindMovie,
		Title:         "星际穿越",
		OriginalTitle: "Interstellar",
		Year:          2014,
		CanonicalKeys: CanonicalKeys{TMDB: "157336"},
	})
	if err != nil {
		t.Fatalf("UpsertWork 星际穿越: %v", err)
	}
	if wEnriched.ID != wOrig.ID {
		t.Fatalf("expected title+year merge into existing work %s, got new work %s", wOrig.ID, wEnriched.ID)
	}
	if wEnriched.CanonicalKeys.TMDB != "157336" {
		t.Fatalf("expected merged tmdb_id=157336, got %q", wEnriched.CanonicalKeys.TMDB)
	}
}
