package pluginv2

import (
	"context"
	"testing"
	"time"
)

type sleepingPlugin struct {
	fullTestPlugin
	delay time.Duration
}

func (p *sleepingPlugin) ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error) {
	select {
	case <-time.After(p.delay):
		return &ListDirResponse{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestB2R_M15CallerDeadlineWinsOnHungRPC reproduces the missing per-RPC
// timeout: with a hung plugin RPC, a caller-supplied deadline must terminate
// the call instead of wedging the invoking goroutine indefinitely.
func TestB2R_M15CallerDeadlineWinsOnHungRPC(t *testing.T) {
	cli := StartTestPlugin(t, validV2Manifest(), &sleepingPlugin{delay: 30 * time.Second})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := cli.ListDir(ctx, ListDirRequest{Path: "/x"})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected hung ListDir to fail")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("caller deadline must bound the call, took %s", elapsed)
	}
	if _, err := cli.Handshake(context.Background(), HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: ContractVersion,
	}); err != nil {
		t.Fatalf("client must remain usable after deadline failure: %v", err)
	}
}

// TestB2R_M15DefaultRPCTimeoutCoversAllMethods locks the per-RPC timeout table.
func TestB2R_M15DefaultRPCTimeoutCoversAllMethods(t *testing.T) {
	if got := DefaultRPCTimeout("/yijie.plugin.v2.StoragePlugin/ListDir"); got != 30*time.Second {
		t.Fatalf("ListDir default = %s, want 30s", got)
	}
	if got := DefaultRPCTimeout("/yijie.plugin.v2.ResolverPlugin/ResolveCandidates"); got != 90*time.Second {
		t.Fatalf("ResolveCandidates default = %s, want 90s", got)
	}
	if got := DefaultRPCTimeout("Health"); got != 10*time.Second {
		t.Fatalf("Health default = %s, want 10s", got)
	}
	if got := DefaultRPCTimeout("/unknown/Method"); got != 30*time.Second {
		t.Fatalf("unknown method fallback = %s, want 30s", got)
	}
	for _, m := range []string{
		"Handshake", "Health", "QRAuthStart", "QRAuthPoll", "SearchCatalog",
		"GetWorkDetail", "ListFeed", "ListDir", "WatchChanges", "ResolveStream",
		"ResolveCandidates", "SubmitTransfer", "GetTransferStatus", "CancelTransfer",
	} {
		if _, ok := DefaultRPCTimeouts[m]; !ok {
			t.Fatalf("RPC %s missing from DefaultRPCTimeouts", m)
		}
	}
}
