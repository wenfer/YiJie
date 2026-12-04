package auth

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

func setupRBACTest(t *testing.T) (*Service, *db.DB, time.Time, func(time.Time)) {
	t.Helper()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	svc := NewService(d.DB, cfg)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })
	return svc, d, now, func(next time.Time) { now = next }
}

func TestBuiltinRolesAndCustomRoleLifecycle(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _ := setupRBACTest(t)

	roles, err := svc.ListRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) < 4 {
		t.Fatalf("expected at least 4 built-in roles, got %d", len(roles))
	}
	seen := map[string]bool{}
	for _, r := range roles {
		seen[r.ID] = true
	}
	for _, id := range []string{"admin", "manager", "user", "kids"} {
		if !seen[id] {
			t.Fatalf("missing built-in role %q", id)
		}
	}

	// Creating custom role with admin.libraries must auto-include admin.access.
	created, err := svc.CreateRole(ctx, RoleInput{
		Name:        "片库专员",
		Description: "仅管理媒体库与播放",
		Permissions: []string{PermAdminLibraries, PermMediaPlay},
	})
	if err != nil {
		t.Fatalf("CreateRole failed: %v", err)
	}
	hasAccess := false
	for _, p := range created.Permissions {
		if p == PermAdminAccess {
			hasAccess = true
		}
	}
	if !hasAccess {
		t.Fatalf("expected %s auto-included, got %v", PermAdminAccess, created.Permissions)
	}

	// Built-in role cannot be deleted.
	if err := svc.DeleteRole(ctx, "kids"); err == nil {
		t.Fatalf("expected error deleting system role")
	}
	// Super admin role permissions cannot be stripped.
	if _, err := svc.UpdateRole(ctx, "admin", RoleInput{Name: "超级管理员", Permissions: []string{PermAdminAccess}}); err == nil {
		t.Fatalf("expected error reducing admin role permissions")
	}

	// Assign user to custom role -> role deletion must be blocked while in use.
	u, err := svc.CreateUserWithOptions(ctx, CreateUserInput{
		Username: "curator",
		Password: "secret",
		RoleID:   created.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !u.AllowsAdminPortal() || !u.HasPermission(PermAdminLibraries) || u.AllowsDownload() {
		t.Fatalf("unexpected permissions for custom role user: %+v", u.Permissions)
	}
	if err := svc.DeleteRole(ctx, created.ID); err == nil {
		t.Fatalf("expected error deleting role while assigned to user")
	}

	// Issue admin token, then remove admin.* permissions -> token must be revoked.
	_, adminTok, err := svc.Authenticate(ctx, "curator", "secret", "admin", ClientInfo{ClientName: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateToken(ctx, adminTok, ""); err != nil {
		t.Fatalf("expected valid admin token before role update: %v", err)
	}
	if _, err := svc.UpdateRole(ctx, created.ID, RoleInput{Name: "片库专员", Permissions: []string{PermMediaPlay}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateToken(ctx, adminTok, ""); err != ErrUnauthorized {
		t.Fatalf("expected ErrUnauthorized after admin.access removed, got %v", err)
	}

	// Reassign user to user role, then delete custom role succeeds.
	userRole := "user"
	if _, err := svc.UpdateUserAuthz(ctx, u.ID, UpdateUserAuthzInput{RoleID: &userRole}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteRole(ctx, created.ID); err != nil {
		t.Fatalf("expected custom role delete success once unused: %v", err)
	}
}

func TestUserLibraryAuthzExpirySessionLimitAndLastAdminGuard(t *testing.T) {
	ctx := context.Background()
	svc, d, now, setNow := setupRBACTest(t)

	// Seed two libraries.
	for _, lib := range [][2]string{{"lib1", "电影"}, {"lib2", "动画"}} {
		if _, err := d.ExecContext(ctx,
			`INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES(?, ?, 'movie', '["/media"]', ?, ?)`,
			lib[0], lib[1], now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano),
		); err != nil {
			t.Fatal(err)
		}
	}

	admin1, err := svc.CreateUser(ctx, "root", "pass1234", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	// Last active admin cannot be disabled, deleted, or demoted.
	if err := svc.SetUserDisabled(ctx, admin1.ID, true); err == nil {
		t.Fatalf("expected last admin disable blocked")
	}
	if err := svc.DeleteUser(ctx, admin1.ID); err == nil {
		t.Fatalf("expected last admin delete blocked")
	}
	demoteRole := "user"
	if _, err := svc.UpdateUserAuthz(ctx, admin1.ID, UpdateUserAuthzInput{RoleID: &demoteRole}); err == nil {
		t.Fatalf("expected last admin demotion blocked")
	}

	// Create restricted kids user with lib2 only, 1 concurrent session, and tomorrow expiry.
	allowAllFalse := false
	expTomorrow := now.Add(24 * time.Hour).Format("2006-01-02")
	kid, err := svc.CreateUserWithOptions(ctx, CreateUserInput{
		Username:          "kiddo",
		Password:          "kidpass",
		RoleID:            "kids",
		AllowAllLibraries: &allowAllFalse,
		AllowedLibraryIDs: []string{"lib2"},
		MaxActiveSessions: 1,
		ExpiresAt:         expTomorrow,
		Remark:            "儿童平板",
	})
	if err != nil {
		t.Fatal(err)
	}
	if kid.CanAccessLibrary("lib1") || !kid.CanAccessLibrary("lib2") {
		t.Fatalf("unexpected library access for kid: %+v", kid.AllowedLibraryIDs)
	}
	if !kid.AllowsPlay() || kid.AllowsTranscode() || kid.AllowsDownload() || kid.AllowsLiveTV() || kid.AllowsDelete() {
		t.Fatalf("unexpected capabilities for kids role: %+v", kid.Permissions)
	}

	// Session limit: Device 1 succeeds; Device 2 is blocked; Device 1 re-login replaces its own token cleanly.
	_, tok1, err := svc.Authenticate(ctx, "kiddo", "kidpass", "jellyfin", ClientInfo{DeviceID: "ipad-1"})
	if err != nil {
		t.Fatalf("first device login failed: %v", err)
	}
	if _, _, err := svc.Authenticate(ctx, "kiddo", "kidpass", "jellyfin", ClientInfo{DeviceID: "tv-2"}); err != ErrSessionLimitExceeded {
		t.Fatalf("expected ErrSessionLimitExceeded on 2nd device, got %v", err)
	}
	_, tok1New, err := svc.Authenticate(ctx, "kiddo", "kidpass", "jellyfin", ClientInfo{DeviceID: "ipad-1"})
	if err != nil {
		t.Fatalf("same device re-login failed: %v", err)
	}
	if _, err := svc.ValidateToken(ctx, tok1, ""); err != ErrUnauthorized {
		t.Fatalf("expected old token for same device revoked, got %v", err)
	}
	if _, err := svc.ValidateToken(ctx, tok1New, ""); err != nil {
		t.Fatalf("expected new token valid, got %v", err)
	}

	// Expiration: advance past tomorrow 23:59:59Z -> ValidateToken & Authenticate reject.
	setNow(now.Add(48 * time.Hour))
	if _, err := svc.ValidateToken(ctx, tok1New, ""); err != ErrUnauthorized {
		t.Fatalf("expected ErrUnauthorized for expired account, got %v", err)
	}
	if _, _, err := svc.Authenticate(ctx, "kiddo", "kidpass", "jellyfin", ClientInfo{DeviceID: "ipad-1"}); err != ErrAccountExpired {
		t.Fatalf("expected ErrAccountExpired, got %v", err)
	}
}
