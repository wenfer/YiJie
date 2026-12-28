package organize

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sqlitedrv "modernc.org/sqlite"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

// countingConnector wraps the modernc sqlite driver and counts top-level
// Query/Exec calls, so tests can assert that steady-state polls no longer
// issue per-file SQL (R-G13).
type countingConnector struct {
	inner       driver.Connector
	queries     *atomic.Int64
	beforeQuery func(string)
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, n: c.queries, beforeQuery: c.beforeQuery}, nil
}

func (c countingConnector) Driver() driver.Driver { return c.inner.Driver() }

type countingConn struct {
	driver.Conn
	n           *atomic.Int64
	beforeQuery func(string)
}

func (c *countingConn) n1() { c.n.Add(1) }

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.n1()
	if c.beforeQuery != nil {
		c.beforeQuery(query)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.n1()
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *countingConn) Close() error { return c.Conn.Close() }

func openCountingDB(t *testing.T, dbPath string, beforeQuery func(string)) (*countingDBHandle, error) {
	t.Helper()
	inner, err := sqlitedrv.NewConnector("file:" + dbPath + "?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	var queries atomic.Int64
	sqlDB := sql.OpenDB(countingConnector{inner: inner, queries: &queries, beforeQuery: beforeQuery})
	return &countingDBHandle{sqlDB: sqlDB, queries: &queries}, nil
}

type countingDBHandle struct {
	sqlDB   *sql.DB
	queries *atomic.Int64
}

func (h *countingDBHandle) Close() error { return h.sqlDB.Close() }

// TestRG13NoPerFileSQLForProcessedFiles: R-G13 — once every file in a watch
// dir is already recorded as an organize task, steady-state polls must NOT
// issue any per-file SELECT COUNT anymore. The defective implementation
// queried SQL for every video file on every 10s poll before ever consulting
// the in-memory seen state (10k files → 60k SQL per minute).
func TestRG13NoPerFileSQLForProcessedFiles(t *testing.T) {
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

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	lib, err := libSvc.CreateLibrary(ctx, "RG13电影", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}

	srcDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(srcDir, "Processed.Movie.2020.mkv")
	if err := os.WriteFile(video, []byte("fake video content"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-seed: watch dir row + an organize task for this exact file, so the
	// file is already organized and the poll is steady state.
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO watch_dirs(id, name, source_path, target_library_id, target_root_path, mode, min_size_mb, stable_seconds, auto_execute, enabled, status, created_at, updated_at)
		 VALUES('rg13wd0000000000000000000001', 'rg13', ?, ?, ?, 'move', 0, 0, 0, 1, 'active', '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z')`,
		srcDir, lib.ID, filepath.Join(tmp, "target")); err != nil {
		t.Fatalf("seed watch dir: %v", err)
	}
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO organize_tasks(id, watch_dir_id, source_path, source_size, source_mtime, planned_mode, status, created_at, updated_at)
		 VALUES('rg13task000000000000000000001', 'rg13wd0000000000000000000001', ?, ?, ?, 'move', 'completed', '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z')`,
		video, info.Size(), info.ModTime().Unix()); err != nil {
		t.Fatalf("seed task: %v", err)
	}

	handle, err := openCountingDB(t, cfg.DBPath(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()

	svc := &Service{
		db:   handle.sqlDB,
		cfg:  cfg,
		now:  func() time.Time { return time.Now().UTC() },
		seen: make(map[string]stabilityEntry),
	}

	// First poll: discovers the file, hits the task-exists SQL once.
	if _, err := svc.PollOnce(ctx); err != nil {
		t.Fatalf("PollOnce #1: %v", err)
	}
	// Subsequent polls: fully steady state — only the ListWatchDirs SELECT
	// remains; per-file task-existence SQL must be gone.
	for i := 2; i <= 4; i++ {
		handle.queries.Store(0)
		if _, err := svc.PollOnce(ctx); err != nil {
			t.Fatalf("PollOnce #%d: %v", i, err)
		}
		if n := handle.queries.Load(); n > 1 {
			t.Fatalf("steady-state poll #%d issued %d SQL queries (want only the watch-dir list), per-file SQL regression", i, n)
		}
	}
}

// TestRG13UnchangedDirSkipStillDetectsBackdatedAdditions: the dir-mtime skip
// must not miss new files added with a backdated mtime inside a directory
// whose mtime did change, and the periodic full re-scan must recover
// in-place changes made inside a directory whose mtime stayed unchanged.
func TestRG13UnchangedDirSkipStillDetectsBackdatedAdditions(t *testing.T) {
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

	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	lib, err := libSvc.CreateLibrary(ctx, "RG13剧集", library.TypeMovie, nil)
	if err != nil {
		t.Fatal(err)
	}

	srcDir := filepath.Join(tmp, "watch")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(d.DB, cfg, libSvc, events)
	svc.now = func() time.Time { return time.Now().UTC() }
	if _, err := d.DB.ExecContext(ctx,
		`INSERT INTO watch_dirs(id, name, source_path, target_library_id, target_root_path, mode, min_size_mb, stable_seconds, auto_execute, enabled, status, created_at, updated_at)
		 VALUES('rg13wd0000000000000000000002', 'rg13b', ?, ?, ?, 'move', 0, 0, 0, 1, 'active', '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z')`,
		srcDir, lib.ID, filepath.Join(tmp, "target")); err != nil {
		t.Fatalf("seed watch dir: %v", err)
	}

	taskCount := func(path string) int {
		var cnt int
		_ = d.DB.QueryRowContext(ctx, `SELECT COUNT(1) FROM organize_tasks WHERE source_path = ?`, path).Scan(&cnt)
		return cnt
	}

	// Baseline poll on an empty dir registers the dir mtime.
	if _, err := svc.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Phase A: a new file with an ancient mtime inside a directory whose mtime
	// DID change (file creation bumps dir mtime) must be discovered.
	video := filepath.Join(srcDir, "Backdated.Addition.2021.mkv")
	old := time.Now().Add(-72 * time.Hour)
	if err := os.WriteFile(video, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(video, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if taskCount(video) == 0 {
		t.Fatal("backdated file in a changed dir was not discovered")
	}

	// Phase B: in-place modification of the ALREADY-PROCESSED file inside a
	// dir whose mtime is forced back to the recorded value — the dir is
	// skipped within the full-rescan window (no pending files), and only the
	// periodic full re-scan recovers the change.
	recorded, err := os.Stat(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	grown, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("content")
	if err := os.WriteFile(video, append(original, []byte("+in-place-update")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(video, old, old); err != nil {
		t.Fatal(err)
	}
	// Force the dir mtime back to the recorded value, simulating an in-place
	// modification that never changed the directory entry.
	if err := os.Chtimes(srcDir, recorded.ModTime(), recorded.ModTime()); err != nil {
		t.Fatal(err)
	}
	_ = grown
	// Within the full-rescan window the unchanged dir (no pending files) is
	// skipped, so the modified file is not re-discovered.
	if _, err := svc.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var cntNew int
	_ = d.DB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM organize_tasks WHERE source_path = ? AND source_size = ?`,
		video, int64(len(original)+len("+in-place-update"))).Scan(&cntNew)
	if cntNew != 0 {
		t.Fatal("unchanged dir with no pending files should be skipped within the full-rescan window")
	}
	// Beyond the window the periodic full re-scan recovers the change.
	now := time.Now().UTC()
	svc.now = func() time.Time { return now.Add(31 * time.Minute) }
	if _, err := svc.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_ = d.DB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM organize_tasks WHERE source_path = ? AND source_size = ?`,
		video, int64(len(original)+len("+in-place-update"))).Scan(&cntNew)
	if cntNew == 0 {
		t.Fatal("periodic full re-scan did not recover the in-place modification")
	}
}

func setupRG13Watch(t *testing.T) (*Service, string) {
	t.Helper()
	ctx, _, _, _, svc := setupIntakeB1Service(t)
	root := t.TempDir()
	_, err := svc.CreateWatchDir(ctx, WatchDir{
		Name: "nested", SourcePath: root, TargetRootPath: t.TempDir(),
		MinSizeMB: 1, StableSeconds: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, root
}

func TestRG13NestedChangesAndPendingAccounting(t *testing.T) {
	svc, root := setupRG13Watch(t)
	middle := filepath.Join(root, "show")
	leaf := filepath.Join(middle, "season")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	svc.WithClock(func() time.Time { return now })
	poll := func(wantTasks, pending int) {
		t.Helper()
		if n, err := svc.PollOnce(t.Context()); err != nil || n != wantTasks {
			t.Fatalf("PollOnce = %d, %v, want %d tasks", n, err, wantTasks)
		}
		want := map[string]int{}
		if pending > 0 {
			want = map[string]int{root: pending, middle: pending, leaf: pending}
		}
		if !maps.Equal(svc.pendingDirs, want) {
			t.Fatalf("pendingDirs = %v, want %v", svc.pendingDirs, want)
		}
	}
	poll(0, 0) // Cache all three directories before a change affecting only the leaf.
	video := filepath.Join(leaf, "Show.S01E01.mkv")
	if err := os.WriteFile(video, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	const size = 1 << 20
	for i := int64(0); i < 3; i++ {
		if err := os.Truncate(video, size+i); err != nil {
			t.Fatal(err)
		}
		now = now.Add(20 * time.Second)
		poll(0, 1) // Each write resets stability without adding another pending file.
	}
	now = now.Add(30 * time.Second)
	poll(1, 0)

	// A changed leaf must re-stat processed files despite unchanged ancestors.
	info, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(video, size+3); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(leaf, now, now); err != nil {
		t.Fatal(err)
	}
	poll(0, 1)
	// Restoring the original version hits the existing SQL task and releases the hold.
	if err := os.Truncate(video, info.Size()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(video, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	poll(0, 0)
	if !svc.seen[video].processed {
		t.Fatal("existing task was not cached")
	}

	// A disappearing download must not keep the entire ancestor chain pending.
	other := filepath.Join(leaf, "Show.S01E02.mkv")
	if err := os.Link(video, other); err != nil {
		t.Fatal(err)
	}
	poll(0, 1)
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	poll(0, 0)
}

func TestRG13ConcurrentPollDiscardsStaleTaskLookup(t *testing.T) {
	svc, root := setupRG13Watch(t)
	path := filepath.Join(root, "Concurrent.2026.mkv")
	if err := os.WriteFile(path, make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	resume := make(chan struct{})
	var blocked atomic.Bool
	h, err := openCountingDB(t, svc.cfg.DBPath(), func(query string) {
		if strings.Contains(query, "FROM organize_tasks") && blocked.CompareAndSwap(false, true) {
			close(started)
			<-resume
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	svc.db = h.sqlDB
	done := make(chan error, 1)
	go func() {
		_, err := svc.PollOnce(t.Context())
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first poll returned without task lookup: %v", err)
	}
	// Always release the driver and join the first poll before closing the DB.
	func() {
		defer func() {
			close(resume)
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		if !svc.mu.TryLock() {
			t.Fatal("task query holds Service.mu")
		}
		svc.mu.Unlock()
		if err := os.Truncate(path, 2<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PollOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}()
	if got := svc.seen[path]; got.size != 2<<20 || got.processed || svc.pendingDirs[root] != 1 {
		t.Fatalf("stale lookup overwrote newer poll: entry=%+v pending=%v", got, svc.pendingDirs)
	}
}
