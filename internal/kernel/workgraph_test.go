package kernel_test

import (
	"context"
	"testing"

	"yijie/internal/kernel"
)

func TestWorkGraphCanonicalDedupMergeAndLockedFields(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	// 1. Create via TMDB key.
	w1, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603"},
		Title:         "The Matrix",
		Year:          1999,
		Metadata:      map[string]any{"overview": "Neo discovers reality."},
	})
	if err != nil {
		t.Fatalf("UpsertWork #1: %v", err)
	}

	// 2. Upsert again with TMDB + IMDB + Douban + locked title.
	w2, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603", IMDB: "TT0133093", Douban: "1291843"},
		Title:         "黑客帝国",
		LockedFields:  []string{"title"},
		Metadata:      map[string]any{"rating": 9.1},
	})
	if err != nil {
		t.Fatalf("UpsertWork #2: %v", err)
	}
	if w2.ID != w1.ID {
		t.Fatalf("expected canonical dedup to reuse work %s, got %s", w1.ID, w2.ID)
	}
	if w2.CanonicalKeys.IMDB != "tt0133093" || w2.CanonicalKeys.Douban != "1291843" {
		t.Fatalf("expected merged canonical keys, got %+v", w2.CanonicalKeys)
	}

	// 3. Third upsert matching ONLY Douban must resolve to the SAME work and respect locked title.
	w3, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{Douban: "1291843", Bangumi: "bgm-99"},
		Title:         "Overwritten Title Should Be Ignored",
	})
	if err != nil {
		t.Fatalf("UpsertWork #3: %v", err)
	}
	if w3.ID != w1.ID {
		t.Fatalf("expected Douban lookup to merge into %s, got %s", w1.ID, w3.ID)
	}
	if w3.Title != "黑客帝国" {
		t.Fatalf("expected locked title preserved, got %q", w3.Title)
	}
	if w3.CanonicalKeys.Bangumi != "bgm-99" || w3.CanonicalKeys.TMDB != "603" {
		t.Fatalf("expected all four canonical keys merged, got %+v", w3.CanonicalKeys)
	}

	// 4. Unmatched home video uses local_key fallback without colliding with TMDB movies.
	home1, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindVideo,
		CanonicalKeys: kernel.CanonicalKeys{LocalKey: "local:/home/videos/trip-2026.mp4"},
		Title:         "Family Trip 2026",
	})
	if err != nil {
		t.Fatalf("UpsertWork home video: %v", err)
	}
	home2, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindVideo,
		CanonicalKeys: kernel.CanonicalKeys{LocalKey: "local:/home/videos/trip-2026.mp4"},
		Title:         "Family Trip 2026 (Edited)",
	})
	if err != nil {
		t.Fatalf("UpsertWork home video dedup: %v", err)
	}
	if home1.ID != home2.ID {
		t.Fatalf("expected local_key fallback dedup, got %s vs %s", home1.ID, home2.ID)
	}
}

func TestWorkGraphMultiSourceFallbackProjectionAndUserStateSurvival(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")

	bus := kernel.NewEventBus()
	defer bus.Close()
	g := kernel.NewWorkGraph(d.DB, bus)

	work, err := g.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "27205", IMDB: "tt1375666"},
		Title:         "Inception",
		Year:          2010,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mount a cloud virtual 4K source (priority 200) and a local 1080p backup source (priority 100) into lib1.
	srcCloud, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  "lib1",
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pickcode_inception_4k",
		Priority:   200,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			VideoCodec: "hevc",
			Width:      3840,
			Height:     2160,
			HDR:        "dv",
		},
	})
	if err != nil {
		t.Fatalf("MountSource cloud: %v", err)
	}
	srcLocal, err := g.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     work.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/Inception.1080p.mkv",
		RootPath:   "/media",
		Priority:   100,
		TechProfile: kernel.TechProfile{
			Container:  "mkv",
			VideoCodec: "h264",
			Width:      1920,
			Height:     1080,
		},
	})
	if err != nil {
		t.Fatalf("MountSource local: %v", err)
	}

	// Both sources must project onto the SAME single media_items row in lib1 for Jellyfin multi-version playback!
	if srcCloud.ItemID == "" || srcCloud.ItemID != srcLocal.ItemID {
		t.Fatalf("expected both sources projected to single media_items row, got cloud=%q local=%q", srcCloud.ItemID, srcLocal.ItemID)
	}
	if srcCloud.LegacyKind != "virtual_strm" {
		t.Fatalf("expected Jellyfin-compatible legacy kind virtual_strm, got %q", srcCloud.LegacyKind)
	}

	// Priority ordering: cloud (200) wins over local (100).
	best, err := g.BestPlayableSource(ctx, work.ID)
	if err != nil || best.ID != srcCloud.ID {
		t.Fatalf("expected cloud source (priority 200) as best, got %+v err=%v", best, err)
	}

	// Degrade cloud source -> local healthy source automatically becomes #1 fallback!
	if err := g.UpdateSourceHealth(ctx, srcCloud.ID, kernel.HealthDegraded); err != nil {
		t.Fatal(err)
	}
	best, err = g.BestPlayableSource(ctx, work.ID)
	if err != nil || best.ID != srcLocal.ID {
		t.Fatalf("expected healthy local source fallback when cloud degraded, got %+v err=%v", best, err)
	}

	// Record user watch progress & favorite state on the Work.
	_, err = g.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:        "u1",
		WorkID:        work.ID,
		PositionTicks: 42_000_000_000,
		Played:        false,
		PlayCount:     2,
		IsFavorite:    true,
		LastPlayedAt:  "2026-05-01T20:00:00Z",
	})
	if err != nil {
		t.Fatalf("SetUserWorkState: %v", err)
	}

	// Axiom 1 Invariant: Soft-unmount cloud source AND hard-delete local source -> user progress & favorite MUST survive!
	if err := g.UnmountSource(ctx, srcCloud.ID, false); err != nil {
		t.Fatalf("soft unmount cloud: %v", err)
	}
	if err := g.UnmountSource(ctx, srcLocal.ID, true); err != nil {
		t.Fatalf("hard unmount local: %v", err)
	}

	if _, err := g.BestPlayableSource(ctx, work.ID); err != kernel.ErrNotFound {
		t.Fatalf("expected no playable source after unmounting all, got err=%v", err)
	}

	// Work and UserWorkState MUST remain intact!
	loadedWork, err := g.GetWork(ctx, work.ID)
	if err != nil || loadedWork.Title != "Inception" {
		t.Fatalf("expected Work preserved after all sources removed, got %+v err=%v", loadedWork, err)
	}
	st, err := g.GetUserWorkState(ctx, "u1", work.ID)
	if err != nil {
		t.Fatalf("expected UserWorkState preserved after all sources removed: %v", err)
	}
	if st.PositionTicks != 42_000_000_000 || !st.IsFavorite || st.PlayCount != 2 {
		t.Fatalf("unexpected preserved UserWorkState: %+v", st)
	}

	// ListWorks with PlayableOnly=true excludes unmounted work; false includes it.
	playable, err := g.ListWorks(ctx, kernel.ListWorksFilter{PlayableOnly: true})
	if err != nil || len(playable) != 0 {
		t.Fatalf("expected 0 playable works, got %d err=%v", len(playable), err)
	}
	all, err := g.ListWorks(ctx, kernel.ListWorksFilter{Query: "Incep"})
	if err != nil || len(all) != 1 {
		t.Fatalf("expected 1 work matching query, got %d err=%v", len(all), err)
	}
}
