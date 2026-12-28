package library

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/telemetry"
)

// TestSyncItemToWorkGraphBackfillsUserItemData verifies that syncing local
// Movie and Series media_items into WorkGraph synchronously backfills
// user_item_data from pre-existing authoritative user_work_state (favorite
// before ingest, and rebinding after TMDB correction).
func TestSyncItemToWorkGraphBackfillsUserItemData(t *testing.T) {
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

	now := "2026-12-28T00:00:00Z"
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO users(id, username, password_hash, role, disabled, created_at, updated_at)
		VALUES('u1', 'viewer1', 'hash', 'user', 0, ?, ?),
		      ('u2', 'viewer2', 'hash', 'user', 0, ?, ?)
	`, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)
	events := telemetry.NewEventStore(d.DB, nil)
	svc := NewService(d.DB, cfg, events)
	svc.SetWorkGraph(wg)
	svc.SetEventBus(bus)

	lib, err := svc.CreateLibrary(ctx, "混合库", TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-create canonical Works (Movie + Series) and favorite them BEFORE local items exist.
	movieWork, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "27205"},
		Title:         "Inception",
		Year:          2010,
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesWork, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "1396"},
		Title:         "Breaking Bad",
		Year:          2008,
	})
	if err != nil {
		t.Fatal(err)
	}
	altMovieWork, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "157336"},
		Title:         "Interstellar",
		Year:          2014,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: "u1", WorkID: movieWork.ID, IsFavorite: true, PositionTicks: 1_234_000_000, PlayCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: "u1", WorkID: seriesWork.ID, IsFavorite: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: "u2", WorkID: altMovieWork.ID, IsFavorite: true, PositionTicks: 777_000_000, PlayCount: 2,
	}); err != nil {
		t.Fatal(err)
	}
	// Keep a cloud source on movieWork so it remains a live canonical work (not an
	// orphaned stub) when itm-mov is later rebound to altMovieWork.
	if _, err := wg.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     movieWork.ID,
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pick_inception_cloud",
	}); err != nil {
		t.Fatal(err)
	}

	// Seed local scanned items (Series has 0 media_sources; Movie has 1 local source).
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, year, tmdb_id, missing, created_at, updated_at)
		VALUES('itm-mov', ?, 'Movie', 'Inception', 2010, '27205', 0, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_sources(id, item_id, library_id, file_path, kind, priority, created_at, updated_at)
		VALUES('src-mov', 'itm-mov', ?, '/media/Inception.2010.mkv', 'local', 100, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, type, title, year, tmdb_id, missing, created_at, updated_at)
		VALUES('itm-ser', ?, 'Series', 'Breaking Bad', 2008, '1396', 0, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `
		INSERT INTO media_items(id, library_id, parent_id, series_id, type, title, season_number, episode_number, missing, created_at, updated_at)
		VALUES('itm-ep1', ?, 'itm-ser', 'itm-ser', 'Episode', 'Pilot', 1, 1, 0, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}

	// Sync movie item -> binds to movieWork and backfills user_item_data.
	gotMovieWorkID, err := svc.SyncItemToWorkGraph(ctx, "itm-mov")
	if err != nil {
		t.Fatalf("SyncItemToWorkGraph(itm-mov): %v", err)
	}
	if gotMovieWorkID != movieWork.ID {
		t.Fatalf("expected itm-mov bound to %s, got %s", movieWork.ID, gotMovieWorkID)
	}
	var fav, playCount int
	var pos int64
	if err := d.DB.QueryRowContext(ctx, `
		SELECT is_favorite, position_ticks, play_count FROM user_item_data WHERE user_id = 'u1' AND item_id = 'itm-mov'
	`).Scan(&fav, &pos, &playCount); err != nil {
		t.Fatalf("expected movie user_item_data backfilled, err=%v", err)
	}
	if fav != 1 || pos != 1_234_000_000 || playCount != 1 {
		t.Fatalf("movie user_item_data mismatch: fav=%d pos=%d count=%d", fav, pos, playCount)
	}

	// Sync episode item -> triggers ensureSeriesWork for itm-ser (0 media_sources) and backfills series user_item_data.
	if _, err := svc.SyncItemToWorkGraph(ctx, "itm-ep1"); err != nil {
		t.Fatalf("SyncItemToWorkGraph(itm-ep1): %v", err)
	}
	if err := d.DB.QueryRowContext(ctx, `
		SELECT is_favorite FROM user_item_data WHERE user_id = 'u1' AND item_id = 'itm-ser'
	`).Scan(&fav); err != nil || fav != 1 {
		t.Fatalf("expected series user_item_data backfilled via ensureSeriesWork, fav=%d err=%v", fav, err)
	}

	// Re-match movie item to altMovieWork (where u2 favorited it and u1 has no state).
	if _, err := d.DB.ExecContext(ctx, `UPDATE media_items SET tmdb_id = '157336', title = 'Interstellar', year = 2014 WHERE id = 'itm-mov'`); err != nil {
		t.Fatal(err)
	}
	reboundWorkID, err := svc.SyncItemMetadataToWorkGraph(ctx, "itm-mov")
	if err != nil {
		t.Fatalf("SyncItemMetadataToWorkGraph rebind: %v", err)
	}
	if reboundWorkID != altMovieWork.ID {
		t.Fatalf("expected rebind to %s, got %s", altMovieWork.ID, reboundWorkID)
	}
	// u2's authoritative state on altMovieWork must be synchronously backfilled.
	if err := d.DB.QueryRowContext(ctx, `
		SELECT is_favorite, position_ticks, play_count FROM user_item_data WHERE user_id = 'u2' AND item_id = 'itm-mov'
	`).Scan(&fav, &pos, &playCount); err != nil {
		t.Fatalf("expected u2 user_item_data backfilled after rebind, err=%v", err)
	}
	if fav != 1 || pos != 777_000_000 || playCount != 2 {
		t.Fatalf("u2 backfilled user_item_data mismatch: fav=%d pos=%d count=%d", fav, pos, playCount)
	}
	// u1's stale projection from movieWork must be cleared.
	err = d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = 'u1' AND item_id = 'itm-mov'`).Scan(&fav)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected stale u1 user_item_data cleared after rebind, got fav=%d err=%v", fav, err)
	}
}
