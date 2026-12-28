package kernel_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"yijie/internal/kernel"
)

// TestWorkGraphBackfillsUserItemDataOnNewProjection verifies the favorite-before-ingest
// flow: user_work_state written before any media_items row exists must be projected
// into user_item_data synchronously within the MountSource projection transaction.
func TestWorkGraphBackfillsUserItemDataOnNewProjection(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	work, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603"},
		Title:         "The Matrix",
		Year:          1999,
	})
	if err != nil {
		t.Fatal(err)
	}

	// User favorites and records progress on the Work BEFORE any media_items exists.
	const wantPos int64 = 4_200_000_000
	const wantLastPlayed = "2026-12-28T10:00:00Z"
	if _, err := g.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:        "u1",
		WorkID:        work.ID,
		PositionTicks: wantPos,
		Played:        false,
		PlayCount:     2,
		IsFavorite:    true,
		LastPlayedAt:  wantLastPlayed,
	}); err != nil {
		t.Fatalf("SetUserWorkState: %v", err)
	}

	// Now ingest/mount a source into lib1 -> creates a new projected media_items row.
	src, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/The.Matrix.1999.mkv",
	})
	if err != nil {
		t.Fatalf("MountSource: %v", err)
	}
	if src.ItemID == "" {
		t.Fatal("expected projected item_id")
	}

	var pos int64
	var played, playCount, fav int
	var lastPlayed sql.NullString
	err = d.DB.QueryRowContext(ctx, `
		SELECT position_ticks, played, play_count, is_favorite, last_played_at
		FROM user_item_data WHERE user_id = 'u1' AND item_id = ?
	`, src.ItemID).Scan(&pos, &played, &playCount, &fav, &lastPlayed)
	if err != nil {
		t.Fatalf("expected user_item_data backfilled immediately on new projection, got err=%v", err)
	}
	if pos != wantPos || played != 0 || playCount != 2 || fav != 1 || lastPlayed.String != wantLastPlayed {
		t.Fatalf("backfilled user_item_data mismatch: pos=%d played=%d count=%d fav=%d last=%q",
			pos, played, playCount, fav, lastPlayed.String)
	}
}

// TestWorkGraphBackfillsUserItemDataOnRebindAndClearsStaleUsers verifies that
// rebinding an existing media_items row to another Work (via BindItemToWork or
// MountSource) synchronously projects the new Work's user_work_state and removes
// stale rows belonging only to the previous Work.
func TestWorkGraphBackfillsUserItemDataOnRebindAndClearsStaleUsers(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	seedUserAndLibrary(t, d, "u2", "")

	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	workA, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "1001"},
		Title:         "Film A",
	})
	if err != nil {
		t.Fatal(err)
	}
	workB, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "1002"},
		Title:         "Film B",
	})
	if err != nil {
		t.Fatal(err)
	}

	// u1 favorites Film A; u2 favorites Film B (and has progress).
	if _, err := g.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: "u1", WorkID: workA.ID, IsFavorite: true, PositionTicks: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID: "u2", WorkID: workB.ID, IsFavorite: true, PositionTicks: 900, PlayCount: 1, Played: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Create an item initially bound to workA.
	srcA, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     workA.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/film.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	itemID := srcA.ItemID

	// Rebind itemID from workA -> workB via BindItemToWork.
	if err := g.BindItemToWork(ctx, itemID, workB.ID); err != nil {
		t.Fatalf("BindItemToWork: %v", err)
	}

	// u2 must be backfilled from workB.
	var pos int64
	var played, playCount, fav int
	if err := d.DB.QueryRowContext(ctx, `
		SELECT position_ticks, played, play_count, is_favorite
		FROM user_item_data WHERE user_id = 'u2' AND item_id = ?
	`, itemID).Scan(&pos, &played, &playCount, &fav); err != nil {
		t.Fatalf("expected u2 backfilled after rebind, err=%v", err)
	}
	if pos != 900 || played != 1 || playCount != 1 || fav != 1 {
		t.Fatalf("unexpected u2 projection: pos=%d played=%d count=%d fav=%d", pos, played, playCount, fav)
	}

	// u1 had state only on workA -> stale projection on itemID must be cleared.
	var staleFav int
	err = d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = 'u1' AND item_id = ?`, itemID).Scan(&staleFav)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected stale u1 user_item_data deleted on rebind, got fav=%d err=%v", staleFav, err)
	}

	// Now rebind back to workA through MountSource(PreferredItemID) and verify u1 returns & u2 clears.
	if _, err := g.MountSource(ctx, kernel.MountSourceInput{
		ID:              srcA.ID,
		WorkID:          workA.ID,
		PreferredItemID: itemID,
		LibraryID:       "lib1",
		ProviderID:      "local",
		SourceKind:      kernel.SourceKindLocal,
		FilePath:        "/media/film.mkv",
	}); err != nil {
		t.Fatalf("MountSource rebind: %v", err)
	}
	if err := d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = 'u1' AND item_id = ?`, itemID).Scan(&fav); err != nil || fav != 1 {
		t.Fatalf("expected u1 favorite restored after MountSource rebind, fav=%d err=%v", fav, err)
	}
	err = d.DB.QueryRowContext(ctx, `SELECT is_favorite FROM user_item_data WHERE user_id = 'u2' AND item_id = ?`, itemID).Scan(&staleFav)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected stale u2 deleted after MountSource rebind, got fav=%d err=%v", staleFav, err)
	}
}
