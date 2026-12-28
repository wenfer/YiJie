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
