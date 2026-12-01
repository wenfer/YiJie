package auth

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

func TestLockoutAndPasswordRevocation(t *testing.T) {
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

	svc := NewService(d.DB, cfg)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })

	u, err := svc.CreateUser(ctx, "alice", "secret123", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	// 5 failed logins trigger lockout (SEC-05).
	for i := 0; i < 4; i++ {
		if _, _, err := svc.Authenticate(ctx, "alice", "wrong", "jellyfin", ClientInfo{ClientName: "VidHub"}); err != ErrInvalidCredentials {
			t.Fatalf("attempt %d: expected ErrInvalidCredentials, got %v", i+1, err)
		}
	}
	if _, _, err := svc.Authenticate(ctx, "alice", "wrong", "jellyfin", ClientInfo{}); err != ErrAccountLocked {
		t.Fatalf("attempt 5: expected ErrAccountLocked, got %v", err)
	}
	// Even with correct password during lockout window, login must be rejected.
	if _, _, err := svc.Authenticate(ctx, "alice", "secret123", "jellyfin", ClientInfo{}); err != ErrAccountLocked {
		t.Fatalf("expected ErrAccountLocked with correct password, got %v", err)
	}

	// Advance 6 minutes -> unlocked.
	now = now.Add(6 * time.Minute)
	sess, tok, err := svc.Authenticate(ctx, "alice", "secret123", "jellyfin", ClientInfo{ClientName: "VidHub"})
	if err != nil {
		t.Fatalf("expected login success after lockout: %v", err)
	}
	if sess.User.ID != u.ID {
		t.Fatalf("user mismatch")
	}

	if _, err := svc.ValidateToken(ctx, tok, "192.168.1.2"); err != nil {
		t.Fatalf("ValidateToken failed: %v", err)
	}

	// Password change revokes old token (SEC-06).
	if err := svc.ChangePassword(ctx, u.ID, "newsecret123"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateToken(ctx, tok, "192.168.1.2"); err != ErrUnauthorized {
		t.Fatalf("expected ErrUnauthorized after password change, got %v", err)
	}
}

func TestExtractJellyfinTokenThreeWays(t *testing.T) {
	r1 := httptest.NewRequest("GET", "/Items", nil)
	r1.Header.Set("X-Emby-Token", "tok1")
	if got := ExtractJellyfinToken(r1); got != "tok1" {
		t.Fatalf("got %q want tok1", got)
	}

	r2 := httptest.NewRequest("GET", "/Items", nil)
	r2.Header.Set("Authorization", `MediaBrowser Client="Infuse", Device="iPhone", DeviceId="d1", Version="8.0", Token="tok2"`)
	if got := ExtractJellyfinToken(r2); got != "tok2" {
		t.Fatalf("got %q want tok2", got)
	}

	r3 := httptest.NewRequest("GET", "/Videos/1/stream?api_key=tok3", nil)
	if got := ExtractJellyfinToken(r3); got != "tok3" {
		t.Fatalf("got %q want tok3", got)
	}
}

func TestConcurrentLoginLockoutNoBypass(t *testing.T) {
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

	svc := NewService(d.DB, cfg)
	if _, err := svc.CreateUser(ctx, "bob", "pass1234", RoleUser); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var lockedCount int
	var mu sync.Mutex
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := svc.Authenticate(ctx, "bob", "wrong", "jellyfin", ClientInfo{})
			if err == ErrAccountLocked {
				mu.Lock()
				lockedCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if lockedCount < 6 {
		t.Fatalf("expected >=6 locked results out of 10 concurrent failures, got %d", lockedCount)
	}
	// Correct password must now be locked out!
	if _, _, err := svc.Authenticate(ctx, "bob", "pass1234", "jellyfin", ClientInfo{}); err != ErrAccountLocked {
		t.Fatalf("expected ErrAccountLocked after 10 concurrent failures, got %v", err)
	}
}
