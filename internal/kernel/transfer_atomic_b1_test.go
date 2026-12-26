package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"yijie/internal/db"
	"yijie/internal/kernel"
)

type recordingTransfer struct {
	mu           sync.Mutex
	submitCalls  int
	submitErr    error
	lastReq      kernel.TransferSubmitRequest
	submitResult *kernel.TransferSubmitResult
	pollResult   *kernel.TransferStatusResult
	cancelCalls  []string
}

func (f *recordingTransfer) SubmitTransfer(_ context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitCalls++
	f.lastReq = req
	if f.submitErr != nil {
		return nil, f.submitErr
	}
	if f.submitResult != nil {
		return f.submitResult, nil
	}
	return &kernel.TransferSubmitResult{
		TransferPluginID: "transfer_test",
		ExternalTaskID:   fmt.Sprintf("ext-%d", f.submitCalls),
		TargetProviderID: req.TargetProviderID,
	}, nil
}

func (f *recordingTransfer) GetTransferStatus(_ context.Context, _, _ string) (*kernel.TransferStatusResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pollResult != nil {
		return f.pollResult, nil
	}
	return &kernel.TransferStatusResult{State: kernel.AcqStateRunning, ProgressPct: 50}, nil
}

func (f *recordingTransfer) CancelTransfer(_ context.Context, pluginID, externalTaskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelCalls = append(f.cancelCalls, pluginID+":"+externalTaskID)
	return nil
}

func newB1TestReconciler(t *testing.T, workKind kernel.WorkKind, tmdb string, xfer *recordingTransfer, intake kernel.LocalIntakeHandler, cands []kernel.Candidate) (*kernel.Reconciler, *kernel.WorkGraph, *db.DB, string) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "b1_acq.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	seedUserAndLibrary(t, d, "u_rm12", "lib_rm12")
	bus := kernel.NewEventBus()
	t.Cleanup(func() { bus.Close() })
	graph := kernel.NewWorkGraph(d.DB, bus)
	work, err := graph.UpsertWork(context.Background(), kernel.UpsertWorkInput{
		Kind:          workKind,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: tmdb},
		Title:         "B1RM12Title",
		Year:          2026,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cands == nil {
		cands = []kernel.Candidate{{
			CandidateID:   "cand_b1",
			Title:         "B1RM12Title.2026.1080p",
			Resolution:    "1080p",
			Confidence:    0.95,
			ResourceToken: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			ProviderHint:  "transfer_test",
		}}
	}
	rec := kernel.NewReconciler(d.DB, graph, bus, kernel.ReconcilerConfig{
		Resolver:    &fakeResolver{candidates: cands},
		Transfer:    xfer,
		LocalIntake: intake,
	})
	return rec, graph, d, work.ID
}

// R-M12a: 必须先落库 acquisition_tasks 再调外部 SubmitTransfer；预插入失败时不得产生远端孤儿任务。
func TestB1TransferDoesNotCallExternalWhenTaskInsertFails(t *testing.T) {
	ctx := context.Background()
	xfer := &recordingTransfer{}
	rec, _, d, workID := newB1TestReconciler(t, kernel.WorkKindMovie, "b1-rm12-insert", xfer, nil, nil)

	if _, err := d.Exec(`CREATE TRIGGER b1_fail_acq_insert BEFORE INSERT ON acquisition_tasks BEGIN SELECT RAISE(ABORT, 'forced acq insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d.Exec(`DROP TRIGGER IF EXISTS b1_fail_acq_insert`) }()

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           "u_rm12",
		WorkID:           workID,
		IntentType:       kernel.IntentWant,
		AutonomyMode:     kernel.AutonomyAuto,
		TargetProviderID: "transfer_test",
		TargetLibraryID:  "lib_rm12",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rec.ReconcileIntent(ctx, intent.ID)
	if err == nil {
		t.Fatal("expected reconcile error when acquisition_tasks insert fails")
	}
	if xfer.submitCalls != 0 {
		t.Fatalf("R-M12 regression: external SubmitTransfer called %d times despite DB task insert failure (orphan remote task)", xfer.submitCalls)
	}
}

// R-M12b: 外部提交携带幂等键（与本地任务 ID 绑定）；外部成功但回写 external_task_id 失败时补偿 CancelTransfer。
func TestB1TransferIdempotencyKeyAndCancelCompensation(t *testing.T) {
	ctx := context.Background()

	// Case 1: idempotency key present in Options and matches persisted task ID.
	xfer1 := &recordingTransfer{}
	rec1, _, _, workID1 := newB1TestReconciler(t, kernel.WorkKindMovie, "b1-rm12-idem", xfer1, nil, nil)
	intent1, err := rec1.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID: "u_rm12", WorkID: workID1, IntentType: kernel.IntentWant,
		AutonomyMode: kernel.AutonomyAuto, TargetProviderID: "transfer_test", TargetLibraryID: "lib_rm12",
	})
	if err != nil {
		t.Fatal(err)
	}
	out1, err := rec1.ReconcileIntent(ctx, intent1.ID)
	if err != nil || out1.Task == nil {
		t.Fatalf("expected task created, out=%+v err=%v", out1, err)
	}
	key := xfer1.lastReq.Options["idempotency_key"]
	if key == "" || key != out1.Task.ID {
		t.Fatalf("R-M12: expected idempotency_key in Options matching task ID (%s), got %q", out1.Task.ID, key)
	}

	// Case 2: external submit succeeds, UPDATE external_task_id fails -> CancelTransfer compensates orphan.
	xfer2 := &recordingTransfer{}
	rec2, _, d2, workID2 := newB1TestReconciler(t, kernel.WorkKindMovie, "b1-rm12-cancel", xfer2, nil, nil)
	if _, err := d2.Exec(`CREATE TRIGGER b1_fail_acq_ext_update BEFORE UPDATE ON acquisition_tasks
		WHEN NEW.external_task_id != '' AND OLD.external_task_id = ''
		BEGIN SELECT RAISE(ABORT, 'forced external_task_id update failure'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d2.Exec(`DROP TRIGGER IF EXISTS b1_fail_acq_ext_update`) }()

	intent2, err := rec2.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID: "u_rm12", WorkID: workID2, IntentType: kernel.IntentWant,
		AutonomyMode: kernel.AutonomyAuto, TargetProviderID: "transfer_test", TargetLibraryID: "lib_rm12",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rec2.ReconcileIntent(ctx, intent2.ID)
	if err == nil {
		t.Fatal("expected error when external_task_id update fails")
	}
	if len(xfer2.cancelCalls) != 1 || xfer2.cancelCalls[0] != "transfer_test:ext-1" {
		t.Fatalf("R-M12 regression: expected CancelTransfer compensation for orphan ext-1, got %v", xfer2.cancelCalls)
	}
}

// movingIntake simulates a move-mode intake: the source file is renamed away on success.
type movingIntake struct {
	mu       sync.Mutex
	failOnce map[string]bool
	calls    []string
}

func (m *movingIntake) IntakeLocalFile(_ context.Context, req kernel.LocalIntakeRequest) (*kernel.LocalIntakeResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, req.SourcePath)
	if m.failOnce[req.SourcePath] {
		delete(m.failOnce, req.SourcePath)
		return nil, errors.New("simulated transient intake failure")
	}
	if _, err := os.Stat(req.SourcePath); err != nil {
		return nil, fmt.Errorf("source missing (already moved?): %w", err)
	}
	dst := req.SourcePath + ".moved"
	if err := os.Rename(req.SourcePath, dst); err != nil {
		return nil, err
	}
	return &kernel.LocalIntakeResult{FinalPath: dst, RootPath: "/lib", LibraryID: req.TargetLibraryID, ModeUsed: "move"}, nil
}

// R-M12c: 多 artifact 入库中途失败后重试，已成功移动入库的子项必须跳过，不得因源已移走而永久失败。
func TestB1MultiArtifactPartialFailureRetryResumes(t *testing.T) {
	p1 := filepath.Join(t.TempDir(), "ep1.mkv")
	p2 := filepath.Join(t.TempDir(), "ep2.mkv")
	p3 := filepath.Join(t.TempDir(), "ep3.mkv")
	for _, p := range []string{p1, p2, p3} {
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	intake := &movingIntake{failOnce: map[string]bool{p2: true}}
	xfer := &recordingTransfer{
		pollResult: &kernel.TransferStatusResult{
			State:       kernel.AcqStateCompleted,
			ProgressPct: 100,
			Artifacts: []kernel.TransferArtifact{
				{SourceKind: kernel.SourceKindLocal, RemoteRef: "batch/art1", LocalPath: p1, Label: "p1", EpisodeNumber: 1},
				{SourceKind: kernel.SourceKindLocal, RemoteRef: "batch/art2", LocalPath: p2, Label: "p2", EpisodeNumber: 2},
				{SourceKind: kernel.SourceKindLocal, RemoteRef: "batch/art3", LocalPath: p3, Label: "p3", EpisodeNumber: 3},
			},
		},
	}
	cands := []kernel.Candidate{{
		CandidateID: "cand_multi", Title: "B1MultiArt.2026", Resolution: "1080p", Confidence: 0.97,
		ResourceToken: "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ProviderHint: "transfer_test",
	}}
	rec, graph, _, workID := newB1TestReconciler(t, kernel.WorkKindMovie, "b1-rm12-multi", xfer, intake, cands)
	ctx := context.Background()

	intent, err := rec.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID: "u_rm12", WorkID: workID, IntentType: kernel.IntentWant, AutonomyMode: kernel.AutonomyAuto,
		TargetProviderID: "transfer_test", TargetLibraryID: "lib_rm12",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := rec.ReconcileIntent(ctx, intent.ID)
	if err != nil || out.Task == nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	taskID := out.Task.ID

	// First poll: item 2 fails transiently after item 1 was moved to target.
	if _, err := rec.PollAcquisition(ctx, taskID); err == nil {
		t.Fatal("expected first PollAcquisition to fail on item 2")
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("expected item1 source moved away on first attempt, stat err=%v", err)
	}

	// Second poll: must skip already-ingested item1 and complete items 2 and 3.
	task, err := rec.PollAcquisition(ctx, taskID)
	if err != nil {
		t.Fatalf("R-M12 regression: retry PollAcquisition failed after partial move: %v", err)
	}
	if task.State != kernel.AcqStateCompleted {
		t.Fatalf("expected completed state after retry, got %s", task.State)
	}

	intake.mu.Lock()
	countP1 := 0
	for _, c := range intake.calls {
		if c == p1 {
			countP1++
		}
	}
	intake.mu.Unlock()
	if countP1 != 1 {
		t.Fatalf("expected item1 intake attempted exactly once, got %d (calls=%v)", countP1, intake.calls)
	}

	// Each artifact must have exactly one mounted media_source (no duplicate mount on retry).
	sources, err := graph.ListSources(ctx, workID, true)
	if err != nil {
		t.Fatal(err)
	}
	byRef := map[string]int{}
	for _, s := range sources {
		byRef[s.RemoteRef]++
	}
	if byRef["batch/art1"] != 1 || byRef["batch/art2"] != 1 || byRef["batch/art3"] != 1 {
		t.Fatalf("expected each artifact mounted once, got %+v", byRef)
	}
}
