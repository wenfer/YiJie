package transcode

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

// TestRG07PruneDBSessionsKeepsHistoryDespiteRunning: running sessions must not
// occupy the retention window of the prune query (R-G07 defect — a handful of
// long-running sessions could wipe every non-running history row).
func TestRG07PruneDBSessionsKeepsHistoryDespiteRunning(t *testing.T) {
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

	m := NewManager(d.DB, cfg, nil, nil)
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

	insert := func(id, status string, started time.Time) {
		t.Helper()
		_, err := d.ExecContext(ctx, `
			INSERT INTO transcode_sessions(id, play_session_id, status, started_at)
			VALUES(?, ?, ?, ?)
		`, id, "ps-"+id, status, started.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatalf("seed session %s failed: %v", id, err)
		}
	}

	// MaxRetainedSessions running sessions, all newer than any history row.
	for i := 1; i <= MaxRetainedSessions; i++ {
		insert("running-"+string(rune('0'+i)), "running", base.Add(time.Duration(100+i)*time.Minute))
	}
	// Three completed history rows, older than every running session.
	for i := 1; i <= 3; i++ {
		insert("hist-"+string(rune('0'+i)), "stopped", base.Add(time.Duration(i)*time.Minute))
	}

	m.pruneDBSessions()

	var runningCount, histCount int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM transcode_sessions WHERE status='running'`).Scan(&runningCount); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM transcode_sessions WHERE status!='running'`).Scan(&histCount); err != nil {
		t.Fatal(err)
	}
	if runningCount != MaxRetainedSessions {
		t.Fatalf("running sessions must never be pruned, got %d running", runningCount)
	}
	if histCount != 3 {
		t.Fatalf("3 stopped history rows must survive prune (running sessions must not occupy the retention window), got %d", histCount)
	}

	// Overflow: with more history than the retention window, only the newest
	// MaxRetainedSessions non-running rows survive.
	for i := 4; i <= 12; i++ {
		insert("hist-"+string(rune('0'+i)), "stopped", base.Add(time.Duration(i)*time.Minute))
	}
	m.pruneDBSessions()
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM transcode_sessions WHERE status!='running'`).Scan(&histCount); err != nil {
		t.Fatal(err)
	}
	if histCount != MaxRetainedSessions {
		t.Fatalf("expected exactly %d non-running history rows after prune, got %d", MaxRetainedSessions, histCount)
	}
}
