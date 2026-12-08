package discover

import (
	"context"
	"testing"

	"yijie/internal/kernel"
)

func TestFavoritesConvergeWithWorkGraphUserWorkState(t *testing.T) {
	d, cfg := setupDiscoverTestEnv(t)
	ctx := context.Background()

	seedUser(t, d, "u1", "u1")
	bus := kernel.NewEventBus()
	defer bus.Close()
	wg := kernel.NewWorkGraph(d.DB, bus)

	svc := NewService(d.DB, cfg, nil)
	svc.SetWorkGraph(wg)
	scope := UserScope{UserID: "u1", AllowAllLibraries: true}

	// 1. AddFavorite in Discover writes canonical Work + user_work_state.is_favorite = 1.
	if err := svc.AddFavorite(ctx, "u1", FavoriteRequest{
		CanonicalKey: "tmdb:movie:438631",
		Provider:     "tmdb",
		MediaType:    "movie",
		TMDBID:       "438631",
		Title:        "Dune",
		Year:         2021,
		Genres:       []string{"科幻"},
		Rating:       8.1,
	}); err != nil {
		t.Fatalf("AddFavorite failed: %v", err)
	}

	// Verify WorkGraph reflects is_favorite = 1.
	works, err := wg.ListWorks(ctx, kernel.ListWorksFilter{Query: "Dune"})
	if err != nil || len(works) != 1 {
		t.Fatalf("expected canonical Work created for favorite, got %+v err=%v", works, err)
	}
	st, err := wg.GetUserWorkState(ctx, "u1", works[0].ID)
	if err != nil || !st.IsFavorite {
		t.Fatalf("expected user_work_state.is_favorite=true, got %+v err=%v", st, err)
	}

	// 2. Favorite added externally via Jellyfin/Web Cinema (WorkGraph.SetUserWorkState) appears in Discover ListFavorites!
	jfWork, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "872585"},
		Title:         "Oppenheimer",
		Year:          2023,
		Metadata:      map[string]any{"overview": "Biographical thriller", "rating": 8.4},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wg.SetUserWorkState(ctx, kernel.UserWorkState{
		UserID:        "u1",
		WorkID:        jfWork.ID,
		PositionTicks: 123456,
		IsFavorite:    true,
	}); err != nil {
		t.Fatal(err)
	}

	list, err := svc.ListFavorites(ctx, scope, FavoritesQuery{MediaType: "all", IncludeInLibrary: true})
	if err != nil || list.TotalResults != 2 {
		t.Fatalf("expected 2 unified favorites (Discover + Jellyfin/WorkGraph), got %+v err=%v", list, err)
	}
	if !svc.isFavorited(ctx, "u1", "tmdb:movie:872585", "movie", "872585", "") {
		t.Fatalf("expected Jellyfin-favorited work to report isFavorited=true")
	}

	// 3. RemoveFavorite clears user_work_state.is_favorite while preserving watch progress!
	if err := svc.RemoveFavorite(ctx, "u1", "tmdb:movie:872585"); err != nil {
		t.Fatalf("RemoveFavorite failed: %v", err)
	}
	stAfter, err := wg.GetUserWorkState(ctx, "u1", jfWork.ID)
	if err != nil || stAfter.IsFavorite || stAfter.PositionTicks != 123456 {
		t.Fatalf("expected is_favorite=false with position_ticks preserved, got %+v err=%v", stAfter, err)
	}
}
