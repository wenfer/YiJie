package kernel_test

import (
	"context"
	"testing"
	"time"

	"yijie/internal/kernel"
)

func TestM2EndToEndSchedulerSeriesMultiSourceAndCollections(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	d := openTestDB(t)
	seedUserAndLibrary(t, d, "u1", "lib1")
	_, _ = d.Exec(`UPDATE libraries SET type = 'series' WHERE id = 'lib1'`)

	bus := kernel.NewEventBus()
	defer bus.Close()
	budget := kernel.NewRateBudget(kernel.DefaultProviderBudgetConfig())
	graph := kernel.NewWorkGraph(d.DB, bus)
	cols := kernel.NewSmartCollections(d.DB)

	res := &seriesFakeResolver{}
	xfer := &seriesFakeTransfer{completed: map[string]bool{"ext_1": true, "ext_2": true}}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver: res,
		Transfer: xfer,
		Budget:   budget,
	})

	sched := kernel.NewKernelScheduler(bus)
	if err := sched.Register(kernel.SchedulerJobSpec{
		ID:            "reconciler_subscriptions",
		Name:          "Series Subscriptions & Polling",
		Interval:      time.Hour,
		TriggerTopics: []kernel.EventTopic{kernel.TopicIntentChanged},
		Run: func(jobCtx context.Context) error {
			_, err1 := rec.ReconcileDueSubscriptions(jobCtx)
			_, err2 := rec.PollActiveAcquisitions(jobCtx)
			if err1 != nil {
				return err1
			}
			return err2
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Multi-source movie (local + virtual) merged under one canonical Work and favorited.
	movie, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "603", IMDB: "tt0133093"},
		Title:         "The Matrix",
		Year:          1999,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcLocal, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     movie.ID,
		LibraryID:  "lib1",
		ProviderID: "local",
		SourceKind: kernel.SourceKindLocal,
		FilePath:   "/media/matrix.1080p.mkv",
		Priority:   100,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcCloud, err := graph.MountSource(ctx, kernel.MountSourceInput{
		WorkID:     movie.ID,
		LibraryID:  "lib1",
		ProviderID: "pan115",
		SourceKind: kernel.SourceKindVirtual,
		RemoteRef:  "pick_matrix_4k",
		Priority:   200,
	})
	if err != nil {
		t.Fatal(err)
	}
	if srcLocal.ItemID != srcCloud.ItemID {
		t.Fatalf("expected local & virtual merged onto one projected item, got %q vs %q", srcLocal.ItemID, srcCloud.ItemID)
	}
	_, _ = graph.SetUserWorkState(ctx, kernel.UserWorkState{UserID: "u1", WorkID: movie.ID, IsFavorite: true})

	// 2. Series subscription driven through KernelScheduler.RunNow (pass 1: submit & poll -> complete!).
	series, err := graph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "95396"},
		Title:         "Severance",
		Year:          2022,
	})
	if err != nil {
		t.Fatal(err)
	}
	subIntent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u1",
		WorkID:           series.ID,
		IntentType:       kernel.IntentSubscribe,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "pan115",
		TargetLibraryID:  "lib1",
		TargetSeason:     1,
		TargetEpisodes:   []int{1, 2},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := sched.RunNow(ctx, "reconciler_subscriptions"); err != nil {
		t.Fatalf("scheduler RunNow: %v", err)
	}

	gotIntent, err := rec.GetIntent(ctx, subIntent.ID)
	if err != nil || gotIntent.FulfilledEpisodes != 2 || gotIntent.TotalEpisodes != 2 || gotIntent.State != kernel.IntentStateFulfilled {
		t.Fatalf("expected 2/2 fulfilled series subscription via KernelScheduler, got %+v err=%v", gotIntent, err)
	}

	// 3. Verify scheduler observability & RateBudget statuses.
	jobs := sched.ListJobStatus()
	if len(jobs) != 1 || jobs[0].RunCount != 1 || jobs[0].LastError != "" {
		t.Fatalf("unexpected scheduler job status: %+v", jobs)
	}
	budgets := budget.ListProviderStatuses()
	if len(budgets) == 0 || budgets[0].ProviderID != "pan115" {
		t.Fatalf("expected pan115 tracked in RateBudget.ListProviderStatuses, got %+v", budgets)
	}

	// 4. Verify SmartCollections includes favorited movie.
	allCols, err := cols.ListForUser(ctx, "u1", 10)
	if err != nil || len(allCols) != 4 {
		t.Fatalf("ListForUser: len=%d err=%v", len(allCols), err)
	}
	if allCols[0].Kind != kernel.CollectionFavorites || allCols[0].ItemCount != 1 || allCols[0].Items[0].ID != srcLocal.ItemID {
		t.Fatalf("expected The Matrix in favorites collection, got %+v", allCols[0])
	}
}
