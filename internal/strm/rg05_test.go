package strm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/sdk/pluginv2"
)

func TestRiskControlClassificationIsStructured(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"kernel sentinel", kernel.ErrRateLimited, true},
		{"grpc resource exhausted", status.Error(codes.ResourceExhausted, "quota"), true},
		{"too many requests text", errors.New("429 too many requests"), true},
		{"risk token", errors.New("upstream risk_control triggered"), true},
		{"403 substring must not trigger", errors.New("file id 4031 not found"), false},
		{"generic validation word must not trigger", errors.New("参数验证失败: bad payload"), false},
		{"plain timeout", errors.New("context deadline exceeded"), false},
	}
	for _, c := range cases {
		if got := isRiskControlError(c.err); got != c.want {
			t.Errorf("%s: isRiskControlError=%v want %v (err=%v)", c.name, got, c.want, c.err)
		}
	}
}

func TestPickStrmFileNameStableHashOnCollision(t *testing.T) {
	used := map[string]string{}
	n1 := pickStrmFileName("Movie.mkv", "ref-a", used)
	n2 := pickStrmFileName("Movie.mp4", "ref-b", used)
	if n1 != "Movie.strm" {
		t.Fatalf("first name = %q", n1)
	}
	if n2 != "Movie_"+stableRefHash("ref-b")+".strm" {
		t.Fatalf("collision name = %q", n2)
	}
	// Reverse order with preloaded disk map yields the same names (no cross-round drift).
	used2 := map[string]string{n1: "ref-a", n2: "ref-b"}
	if got := pickStrmFileName("Movie.mp4", "ref-b", used2); got != n2 {
		t.Fatalf("reverse order should keep %q, got %q", n2, got)
	}
	if got := pickStrmFileName("Movie.mkv", "ref-a", used2); got != n1 {
		t.Fatalf("reverse order should keep %q, got %q", n1, got)
	}
}

func TestSafeCleanupRatioThresholdProtectsPartialListing(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 10; i++ {
		name := filepath.Join(root, "f"+string(rune('0'+i))+".strm")
		if err := os.WriteFile(name, []byte("plugin://pan115/ref-"+string(rune('0'+i))+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		seen["f"+string(rune('0'+i))+".strm"] = true
	}
	deleted, skipped, _ := safeCleanupStaleStrms(root, "pan115", seen, 50)
	if !skipped || deleted != 0 {
		t.Fatalf("expected ratio protection to skip cleanup, deleted=%d skipped=%v", deleted, skipped)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 10 {
		t.Fatalf("expected all 10 files kept, got %d", len(entries))
	}

	// 9/10 seen (>=80%) may remove the single stale file.
	seen2 := map[string]bool{}
	for i := 0; i < 9; i++ {
		seen2["f"+string(rune('0'+i))+".strm"] = true
	}
	deleted, skipped, _ = safeCleanupStaleStrms(root, "pan115", seen2, 50)
	if skipped || deleted != 1 {
		t.Fatalf("expected 1 stale file removed when ratio is healthy, deleted=%d skipped=%v", deleted, skipped)
	}
}

func TestSyncSplitsLastAttemptAndLastSuccessAndRejectsManualCooldown(t *testing.T) {
	ctx := context.Background()
	_, _, _, _, rb, libSvc, strmSvc := setupStrmSyncTestEnv(t)
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	strmSvc.WithClock(func() time.Time { return now })
	rb.WithClock(func() time.Time { return now })

	lib, _ := libSvc.CreateLibrary(ctx, "冷却测试", library.TypeMovie, nil)
	fail := true
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			if fail {
				return nil, errors.New("upstream storage temporarily unavailable")
			}
			return &pluginv2.ListDirResponse{
				Entries: []pluginv2.StorageEntry{{Name: "A.mkv", RemoteRef: "ref-a", SizeBytes: 500 << 20}},
			}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name: "冷却挂载", PluginID: "pan115", RemotePath: "/a", TargetLibraryID: lib.ID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err == nil {
		t.Fatalf("expected transient failure")
	}
	afterFail, err := strmSvc.GetVirtualMount(ctx, vm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.LastSyncAt != "" {
		t.Fatalf("failed attempt must not advance last_sync_at, got %q", afterFail.LastSyncAt)
	}
	if afterFail.LastAttemptAt == "" {
		t.Fatalf("failed attempt must record last_attempt_at")
	}
	if afterFail.NextRetryAt == "" || afterFail.LastStatus != "failed" {
		t.Fatalf("expected failed + next_retry_at, got %+v", afterFail)
	}

	// Manual sync during cooldown must return RetryCooldownError without calling upstream again.
	callsBefore := len(browser.listCalls)
	_, err = strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full")
	var cdErr *RetryCooldownError
	if !errors.As(err, &cdErr) {
		t.Fatalf("expected RetryCooldownError, got %v", err)
	}
	if cdErr.RetryAfter <= 0 {
		t.Fatalf("expected positive retry_after, got %v", cdErr.RetryAfter)
	}
	if len(browser.listCalls) != callsBefore {
		t.Fatalf("cooldown rejection must not call plugin, calls %d -> %d", callsBefore, len(browser.listCalls))
	}

	// After cooldown, success advances last_sync_at and clears retry window.
	fail = false
	now = now.Add(10 * time.Minute)
	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); err != nil {
		t.Fatalf("sync after cooldown failed: %v", err)
	}
	afterOK, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
	if afterOK.LastStatus != "completed" || afterOK.LastSyncAt == "" || afterOK.LastAttemptAt == "" || afterOK.NextRetryAt != "" {
		t.Fatalf("unexpected mount state after success: %+v", afterOK)
	}
}

func TestLocalTransientFailureCooldownDoesNotPoisonPluginRateBudget(t *testing.T) {
	ctx := context.Background()
	_, d, _, _, rb, libSvc, strmSvc := setupStrmSyncTestEnv(t)
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	strmSvc.WithClock(func() time.Time { return now })
	rb.WithClock(func() time.Time { return now })

	lib, _ := libSvc.CreateLibrary(ctx, "隔离测试", library.TypeMovie, nil)
	browser := &fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			if req.Path == "/mount-a" {
				return nil, errors.New("local temporary network glitch")
			}
			return &pluginv2.ListDirResponse{
				Entries: []pluginv2.StorageEntry{{Name: "B.mkv", RemoteRef: "ref-b", SizeBytes: 500 << 20}},
			}, nil
		},
	}
	strmSvc.SetStorageBrowser(browser)

	vmA, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name: "MountA", PluginID: "pan115", RemotePath: "/mount-a", TargetLibraryID: lib.ID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	vmB, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name: "MountB", PluginID: "pan115", RemotePath: "/mount-b", TargetLibraryID: lib.ID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// MountA hits a local transient error -> status="failed" with NextRetryAt.
	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vmA.ID, "full"); err == nil {
		t.Fatal("expected MountA transient failure")
	}
	if rb.Status("pan115").InBackoff {
		t.Fatal("local transient error must not trigger plugin-wide RateBudget backoff")
	}

	// Retrying MountA inside its NextRetryAt window returns RetryCooldownError,
	// but MUST NOT hydrate/poison the shared plugin-wide RateBudget.
	_, err = strmSvc.SyncVirtualMountWithMode(ctx, vmA.ID, "full")
	var cdErr *RetryCooldownError
	if !errors.As(err, &cdErr) {
		t.Fatalf("expected RetryCooldownError for MountA, got %v", err)
	}
	if rb.Status("pan115").InBackoff {
		t.Fatal("retrying a locally failed mount must NOT poison plugin-wide RateBudget")
	}

	// Sibling MountB on the same plugin must continue syncing cleanly.
	resB, err := strmSvc.SyncVirtualMountWithMode(ctx, vmB.ID, "full")
	if err != nil {
		t.Fatalf("sibling MountB should not be circuit-broken by MountA local failure: %v", err)
	}
	if resB.Generated != 1 {
		t.Fatalf("expected MountB to generate 1 .strm, got %d", resB.Generated)
	}

	// Conversely, a genuinely persisted rate_limited mount (e.g. after process restart
	// with a fresh RateBudget) MUST hydrate plugin-wide backoff on retry.
	freshRB := kernel.NewRateBudget(kernel.ConservativeProviderBudgetConfig()).WithClock(func() time.Time { return now })
	strmSvc.SetRateBudget(freshRB)
	rlUntil := now.Add(20 * time.Minute).Format(time.RFC3339Nano)
	if _, err := d.DB.Exec(`UPDATE virtual_mounts SET last_status = 'rate_limited', next_retry_at = ?, consecutive_errors = 1 WHERE id = ?`, rlUntil, vmA.ID); err != nil {
		t.Fatal(err)
	}
	_, err = strmSvc.SyncVirtualMountWithMode(ctx, vmA.ID, "full")
	if !errors.As(err, &cdErr) {
		t.Fatalf("expected RetryCooldownError for rate_limited MountA, got %v", err)
	}
	if !freshRB.Status("pan115").InBackoff {
		t.Fatal("persisted rate_limited mount must hydrate plugin-wide RateBudget backoff")
	}
}

func TestWaitBudgetTimeoutAndCancelDoNotTriggerGlobalRiskControl(t *testing.T) {
	if isRiskControlError(pluginmgr.ErrRateBudgetWaitTimeout) {
		t.Fatal("local pacing wait timeout must not be classified as upstream risk control")
	}
	if isRiskControlError(context.Canceled) {
		t.Fatal("context.Canceled must not be classified as upstream risk control")
	}

	ctx := context.Background()
	_, _, _, _, rb, libSvc, strmSvc := setupStrmSyncTestEnv(t)
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	strmSvc.WithClock(func() time.Time { return now })
	rb.WithClock(func() time.Time { return now })

	lib, _ := libSvc.CreateLibrary(ctx, "PacingTest", library.TypeMovie, nil)
	vm, err := strmSvc.CreateVirtualMount(ctx, VirtualMount{
		Name: "PacingMount", PluginID: "pan115", RemotePath: "/p", TargetLibraryID: lib.ID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Local pacing queue timeout must NOT escalate into global RateBudget backoff.
	strmSvc.SetStorageBrowser(&fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			return nil, pluginmgr.ErrRateBudgetWaitTimeout
		},
	})
	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); !errors.Is(err, pluginmgr.ErrRateBudgetWaitTimeout) {
		t.Fatalf("expected ErrRateBudgetWaitTimeout, got %v", err)
	}
	if rb.Status("pan115").InBackoff {
		t.Fatal("local pacing wait timeout must not trigger global RateBudget backoff")
	}
	afterTimeout, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
	if afterTimeout.LastStatus != "failed" {
		t.Fatalf("expected transient failed status (not rate_limited), got %q", afterTimeout.LastStatus)
	}

	// 2. Context cancellation must record cancelled with no global backoff and no next_retry_at.
	now = now.Add(15 * time.Minute)
	strmSvc.SetStorageBrowser(&fakeStorageBrowser{
		listFn: func(_ context.Context, _ string, _ pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
			return nil, context.Canceled
		},
	})
	if _, err := strmSvc.SyncVirtualMountWithMode(ctx, vm.ID, "full"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if rb.Status("pan115").InBackoff {
		t.Fatal("cancellation must not trigger global RateBudget backoff")
	}
	afterCancel, _ := strmSvc.GetVirtualMount(ctx, vm.ID)
	if afterCancel.LastStatus != "cancelled" || afterCancel.NextRetryAt != "" {
		t.Fatalf("expected cancelled with empty next_retry_at, got %+v", afterCancel)
	}
}
