package kernel_test

import (
	"context"
	"testing"

	"yijie/internal/kernel"
)

// R-M06: Episode must derive its own LocalKey from (seriesKey, season, episode),
// never inherit the Series LocalKey, and zero-episode upserts must not merge into E01.
func TestB2R_M06EpisodeKeysIsolatedAndNoZeroEpisodeMerge(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	series, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "1396", LocalKey: "local:series:breaking-bad"},
		Title:         "Breaking Bad",
		Year:          2008,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate the pre-fix call sites that copied seriesWork.CanonicalKeys verbatim.
	e1Legacy, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: series.CanonicalKeys,
		Title:         "Breaking Bad S01E01",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e2Legacy, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: series.CanonicalKeys,
		Title:         "Breaking Bad S01E02",
		SeasonNumber:  1,
		EpisodeNumber: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e1Legacy.ID == e2Legacy.ID {
		t.Fatalf("R-M06 reproduced: S01E01 and S01E02 collapsed into the same Episode work %s", e1Legacy.ID)
	}
}

func TestB2R_M06DerivedEpisodeKeysAndSeasonEpisodeDedup(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	series, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "1396", LocalKey: "local:series:breaking-bad"},
		Title:         "Breaking Bad",
		Year:          2008,
	})
	if err != nil {
		t.Fatal(err)
	}

	e1, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, 1, 1),
		Title:         "Breaking Bad S01E01",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e2, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, 1, 2),
		Title:         "Breaking Bad S01E02",
		SeasonNumber:  1,
		EpisodeNumber: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e1.ID == e2.ID || e1.CanonicalKeys.LocalKey == e2.CanonicalKeys.LocalKey {
		t.Fatalf("expected distinct episode works/keys, got %+v vs %+v", e1, e2)
	}
	if e1.CanonicalKeys.LocalKey == series.CanonicalKeys.LocalKey {
		t.Fatalf("episode LocalKey must not equal series LocalKey: %q", e1.CanonicalKeys.LocalKey)
	}
	// Idempotent re-upsert of S01E02 must reuse the same work.
	e2Again, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, 1, 2),
		Title:         "Breaking Bad S01E02 (Renamed)",
		SeasonNumber:  1,
		EpisodeNumber: 2,
	})
	if err != nil || e2Again.ID != e2.ID {
		t.Fatalf("expected S01E02 dedup to %s, got %+v err=%v", e2.ID, e2Again, err)
	}
	// epNum=0 with series-wide keys must NOT merge into E01.
	zeroEp, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: series.CanonicalKeys,
		Title:         "Unknown Episode",
		SeasonNumber:  1,
		EpisodeNumber: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if zeroEp.ID == e1.ID || zeroEp.ID == e2.ID {
		t.Fatalf("zero-episode upsert must not merge into a numbered episode, got %s", zeroEp.ID)
	}
}

// R-M07: Projected Episode media_items rows must carry series_id (two-level Series->Episode),
// not the library ID, so Jellyfin /Shows/{id}/Episodes resolves them.
func TestB2R_M07EpisodeProjectionTwoLevelAndRepair(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	series, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{LocalKey: "local:series:show"},
		Title:         "Show",
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesSrc, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     series.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Show/series.marker",
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesItemID := seriesSrc.ItemID

	ep, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, 1, 1),
		Title:         "Show S01E01",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	epSrc, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     ep.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Show/S01E01.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}

	var parentID, seriesID, seasonID string
	if err := d.DB.QueryRow(`SELECT COALESCE(parent_id,''), COALESCE(series_id,''), COALESCE(season_id,'') FROM media_items WHERE id = ?`, epSrc.ItemID).Scan(&parentID, &seriesID, &seasonID); err != nil {
		t.Fatal(err)
	}
	if parentID != seriesItemID || seriesID != seriesItemID || seasonID != "" {
		t.Fatalf("R-M07 reproduced: episode projection parent=%q series=%q season=%q, want series item %q with empty season_id",
			parentID, seriesID, seasonID, seriesItemID)
	}
	var epCount int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_items WHERE series_id = ? AND type = 'Episode'`, seriesItemID).Scan(&epCount); err != nil || epCount != 1 {
		t.Fatalf("expected 1 episode under series item, got %d err=%v", epCount, err)
	}

	// Second mount on the same work must repair (not preserve) wrong hierarchy columns on the UPDATE path.
	if _, err := d.DB.Exec(`UPDATE media_items SET series_id = 'lib1', season_id = 'lib1' WHERE id = ?`, epSrc.ItemID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     ep.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Show/S01E01.mkv",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.QueryRow(`SELECT COALESCE(parent_id,''), COALESCE(series_id,''), COALESCE(season_id,'') FROM media_items WHERE id = ?`, epSrc.ItemID).Scan(&parentID, &seriesID, &seasonID); err != nil {
		t.Fatal(err)
	}
	if parentID != seriesItemID || seriesID != seriesItemID || seasonID != "" {
		t.Fatalf("UPDATE path did not repair hierarchy: parent=%q series=%q season=%q", parentID, seriesID, seasonID)
	}
}

// R-M08: MountSource must reuse an existing scanned media_items row (with real metadata)
// and must not zero out probed technical parameters or overwrite priority=0 as 100.
func TestB2R_M08MountSourcePreservesScannedItemAndTech(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	const seriesItemID = "itm-series-scan"
	const epItemID = "itm-ep-scan"
	const srcID = "src-scan"
	now := "2026-01-01T00:00:00Z"
	if _, err := d.DB.Exec(`
		INSERT INTO media_items(id, library_id, parent_id, series_id, type, title, overview, poster_path, season_number, episode_number, work_id, created_at, updated_at)
		VALUES(?, 'lib1', 'lib1', '', 'Series', 'Show', 'Series overview', '/poster.jpg', 0, 0, '', ?, ?)`, seriesItemID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`
		INSERT INTO media_items(id, library_id, parent_id, series_id, type, title, overview, poster_path, season_number, episode_number, work_id, created_at, updated_at)
		VALUES(?, 'lib1', ?, ?, 'Episode', 'Show S01E01', 'Episode overview', '/ep.jpg', 1, 1, '', ?, ?)`, epItemID, seriesItemID, seriesItemID, now, now); err != nil {
		t.Fatal(err)
	}

	series, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{LocalKey: "local:" + seriesItemID},
		Title:         "Show",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE media_items SET work_id = ? WHERE id = ?`, series.ID, seriesItemID); err != nil {
		t.Fatal(err)
	}
	ep, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindEpisode,
		ParentWorkID:  series.ID,
		CanonicalKeys: kernel.DeriveEpisodeCanonicalKeys(series, 1, 1),
		Title:         "Show S01E01",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE media_items SET work_id = ? WHERE id = ?`, ep.ID, epItemID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`
		INSERT INTO media_sources(id, item_id, library_id, work_id, provider_id, source_kind, remote_ref, root_path, file_path, kind,
			container, video_codec, audio_codec, width, height, bitrate, size_bytes, tech_profile_json, priority, health_state, created_at, updated_at)
		VALUES(?, ?, 'lib1', ?, 'local', 'local', '/media/Show/S01E01.mkv', '/media/Show', '/media/Show/S01E01.mkv', 'local',
			'mkv', 'hevc', 'truehd', 3840, 2160, 50000000, 9000000000, '{"video_codec":"hevc","width":3840,"height":2160,"bitrate":50000000}', 120, 'healthy', ?, ?)`,
		srcID, epItemID, ep.ID, now, now); err != nil {
		t.Fatal(err)
	}

	src, err := g.MountSource(ctx, kernel.MountSourceInput{
		ID:         srcID,
		WorkID:     ep.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		RemoteRef:  "/media/Show/S01E01.mkv",
		RootPath:   "/media/Show",
		FilePath:   "/media/Show/S01E01.mkv",
		TechProfile: kernel.TechProfile{
			Container: "mkv",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if src.ItemID != epItemID {
		t.Fatalf("R-M08 reproduced: expected existing scanned item %q, got %q", epItemID, src.ItemID)
	}
	var itemCount int
	if err := d.DB.QueryRow(`SELECT COUNT(1) FROM media_items`).Scan(&itemCount); err != nil || itemCount != 2 {
		t.Fatalf("expected exactly 2 scanned items (no bare stub), got %d err=%v", itemCount, err)
	}
	if src.TechProfile.VideoCodec != "hevc" || src.TechProfile.Width != 3840 || src.TechProfile.Bitrate != 50000000 {
		t.Fatalf("R-M08 reproduced: probed tech profile was zeroed: %+v", src.TechProfile)
	}
	if src.Priority != 120 {
		t.Fatalf("R-M08 reproduced: priority=0 must preserve existing 120, got %d", src.Priority)
	}
	var overview, poster string
	if err := d.DB.QueryRow(`SELECT overview, poster_path FROM media_items WHERE id = ?`, epItemID).Scan(&overview, &poster); err != nil {
		t.Fatal(err)
	}
	if overview != "Episode overview" || poster != "/ep.jpg" {
		t.Fatalf("scanned item metadata lost: overview=%q poster=%q", overview, poster)
	}
}
