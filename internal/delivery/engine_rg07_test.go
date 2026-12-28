package delivery

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// TestRG07DefaultTraceRetentionRaisedTo100: the R-G07 defect — a global 5-row
// cap lets a few playbacks overwrite the failure scene before anyone can read
// it. The default retention must be 100 rows (R-G07 remediation).
func TestRG07DefaultTraceRetentionRaisedTo100(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	store := NewSQLiteTraceStore(db)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 105; i++ {
		if err := store.Record(ctx, DeliveryTrace{
			ID:         fmt.Sprintf("rg07-%03d", i),
			ClientName: "VidHub",
			Decision:   DecisionProxy,
			CreatedAt:  base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatalf("Record %d failed: %v", i, err)
		}
	}

	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_traces`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 100 {
		t.Fatalf("expected default retention of 100 delivery_traces rows, got %d", count)
	}
	// Oldest five (01..05) must be pruned; row 06 is the oldest survivor.
	got, err := store.List(ctx, TraceFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 || got[len(got)-1].ID != "rg07-006" || got[0].ID != "rg07-105" {
		t.Fatalf("unexpected survivors after prune: newest=%s oldest=%s len=%d", got[0].ID, got[len(got)-1].ID, len(got))
	}
}

// TestRG07TargetRefRoundTripAndFilter: strm item ids and LiveTV channel ids
// must no longer be shoehorned into the work_id column (R-G07 mixed-identity
// defect). They travel in a dedicated target_ref column, queryable via filter.
func TestRG07TargetRefRoundTripAndFilter(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC)

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	store := NewSQLiteTraceStore(db)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	items := []DeliveryTrace{
		{ID: "tr-strm", TargetRef: "item-abc", Decision: DecisionRedirect302, UpstreamStatus: http.StatusFound,
			CreatedAt: base.Add(1 * time.Second).Format(time.RFC3339Nano)},
		{ID: "tr-live", TargetRef: "channel-xyz", Decision: DecisionProxy, UpstreamStatus: http.StatusOK,
			CreatedAt: base.Add(2 * time.Second).Format(time.RFC3339Nano)},
		{ID: "tr-work", WorkID: "work-999", Decision: DecisionProxy, UpstreamStatus: http.StatusOK,
			CreatedAt: base.Add(3 * time.Second).Format(time.RFC3339Nano)},
	}
	for _, tr := range items {
		if err := store.Record(ctx, tr); err != nil {
			t.Fatalf("Record %s failed: %v", tr.ID, err)
		}
	}

	byTarget, err := store.List(ctx, TraceFilter{TargetRef: "item-abc", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(byTarget) != 1 || byTarget[0].ID != "tr-strm" || byTarget[0].TargetRef != "item-abc" {
		t.Fatalf("target_ref filter mismatch: %+v err=%v", byTarget, err)
	}

	byChannel, err := store.List(ctx, TraceFilter{TargetRef: "channel-xyz", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(byChannel) != 1 || byChannel[0].ID != "tr-live" {
		t.Fatalf("channel target_ref filter mismatch: %+v", byChannel)
	}

	// A work_id query must no longer pick up strm item ids / channel ids.
	byWork, err := store.List(ctx, TraceFilter{WorkID: "work-999", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(byWork) != 1 || byWork[0].ID != "tr-work" {
		t.Fatalf("work_id filter must not match target_ref rows: %+v", byWork)
	}
}

// TestRG07RecordPruneTransactionalUnderConcurrency: Record must keep the
// table within maxRows even under concurrent writers (INSERT and prune in one
// transaction instead of best-effort two-step).
func TestRG07RecordPruneTransactionalUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	store := NewSQLiteTraceStoreWithLimit(db, 20)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 30)
	for i := 1; i <= 30; i++ {
		go func(n int) {
			tr := DeliveryTrace{
				ID:             fmt.Sprintf("conc-%02d", n),
				Decision:       DecisionProxy,
				CreatedAt:      base.Add(time.Duration(n) * time.Second).Format(time.RFC3339Nano),
				FallbackReason: "rg07-concurrency",
			}
			done <- store.Record(ctx, tr)
		}(i)
	}
	for i := 0; i < 30; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Record failed: %v", err)
		}
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_traces`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 20 {
		t.Fatalf("delivery_traces exceeded retention cap under concurrency: %d rows", count)
	}
}

// TestSQLiteTraceStoreEnsureSchemaUpgradesLegacyDB: EnsureSchema on a pre-R-G07
// delivery_traces table (without target_ref column) must ALTER the table before
// creating idx_delivery_traces_target.
func TestSQLiteTraceStoreEnsureSchemaUpgradesLegacyDB(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed legacy schema lacking target_ref.
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE delivery_traces (
			id TEXT PRIMARY KEY,
			work_id TEXT NOT NULL DEFAULT '',
			source_id TEXT NOT NULL DEFAULT '',
			client_name TEXT NOT NULL DEFAULT '',
			decision TEXT NOT NULL CHECK (decision IN ('direct', 'redirect_302', 'proxy', 'transcode')),
			device TEXT NOT NULL DEFAULT '',
			codec TEXT NOT NULL DEFAULT '',
			fallback_reason TEXT NOT NULL DEFAULT '',
			upstream_status INTEGER NOT NULL DEFAULT 0,
			latency_ms INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`); err != nil {
		t.Fatal(err)
	}

	store := NewSQLiteTraceStore(db)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema failed on legacy delivery_traces table: %v", err)
	}
	if err := store.Record(ctx, DeliveryTrace{
		ID:        "legacy-upg-1",
		TargetRef: "chan-live-1",
		Decision:  DecisionProxy,
	}); err != nil {
		t.Fatalf("Record after legacy upgrade failed: %v", err)
	}
	got, err := store.List(ctx, TraceFilter{TargetRef: "chan-live-1"})
	if err != nil || len(got) != 1 || got[0].ID != "legacy-upg-1" {
		t.Fatalf("List by TargetRef after legacy upgrade failed: got=%+v err=%v", got, err)
	}
}

// TestMemoryTraceStoreListFiltersTargetRef: MemoryTraceStore.List must filter
// by TargetRef just like SQLiteTraceStore.List.
func TestMemoryTraceStoreListFiltersTargetRef(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryTraceStore(20)
	_ = mem.Record(ctx, DeliveryTrace{ID: "m1", TargetRef: "item-1", Decision: DecisionRedirect302})
	_ = mem.Record(ctx, DeliveryTrace{ID: "m2", TargetRef: "channel-2", Decision: DecisionProxy})
	_ = mem.Record(ctx, DeliveryTrace{ID: "m3", WorkID: "work-3", Decision: DecisionProxy})

	got, err := mem.List(ctx, TraceFilter{TargetRef: "channel-2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "m2" || got[0].TargetRef != "channel-2" {
		t.Fatalf("MemoryTraceStore TargetRef filter mismatch: %+v", got)
	}

	gotNone, err := mem.List(ctx, TraceFilter{TargetRef: "work-3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(gotNone) != 0 {
		t.Fatalf("expected 0 rows when filtering TargetRef by a WorkID value, got %+v", gotNone)
	}
}
