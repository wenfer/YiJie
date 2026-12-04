package auth

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
)

var (
	ErrInvalidCredentials   = errors.New("invalid username or password")
	ErrAccountLocked        = errors.New("account temporarily locked")
	ErrAccountDisabled      = errors.New("account disabled")
	ErrAccountExpired       = errors.New("account expired")
	ErrSessionLimitExceeded = errors.New("max active sessions exceeded")
	ErrUnauthorized         = errors.New("unauthorized")
	ErrForbidden            = errors.New("forbidden")
)

type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

type User struct {
	ID                string   `json:"id"`
	Username          string   `json:"username"`
	Role              Role     `json:"role"`
	RoleID            string   `json:"role_id"`
	RoleName          string   `json:"role_name"`
	Permissions       []string `json:"permissions"`
	Disabled          bool     `json:"disabled"`
	CanDelete         bool     `json:"can_delete"`
	AllowAllLibraries bool     `json:"allow_all_libraries"`
	AllowedLibraryIDs []string `json:"allowed_library_ids"`
	MaxActiveSessions int      `json:"max_active_sessions"`
	ExpiresAt         string   `json:"expires_at,omitempty"`
	Remark            string   `json:"remark,omitempty"`
	TokenVersion      int      `json:"token_version"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

// IsAdmin reports whether the user holds the super-administrator role.
func (u User) IsAdmin() bool {
	return u.Role == RoleAdmin || u.RoleID == "admin"
}

// HasPermission reports whether the user holds the specified RBAC permission.
func (u User) HasPermission(perm string) bool {
	if u.IsAdmin() {
		return true
	}
	if perm == PermMediaDelete && u.CanDelete {
		return true
	}
	for _, p := range u.Permissions {
		if p == perm {
			return true
		}
	}
	return false
}

// AllowsAdminPortal reports whether the user may sign in to the Web Admin console.
func (u User) AllowsAdminPortal() bool {
	return u.IsAdmin() || u.HasPermission(PermAdminAccess)
}

// AllowsDelete reports whether the user may delete media items and their folders via client/API.
func (u User) AllowsDelete() bool {
	return u.HasPermission(PermMediaDelete)
}

// AllowsPlay reports whether the user may play media items.
func (u User) AllowsPlay() bool {
	return u.HasPermission(PermMediaPlay)
}

// AllowsTranscode reports whether the user may request server-side HLS transcoding.
func (u User) AllowsTranscode() bool {
	return u.HasPermission(PermMediaTranscode)
}

// AllowsDownload reports whether the user may download media items.
func (u User) AllowsDownload() bool {
	return u.HasPermission(PermMediaDownload)
}

// AllowsLiveTV reports whether the user may access Live TV views and channels.
func (u User) AllowsLiveTV() bool {
	return u.HasPermission(PermMediaLiveTV)
}

// CanAccessLibrary reports whether the user is authorized to browse and play items in libraryID.
func (u User) CanAccessLibrary(libraryID string) bool {
	if u.IsAdmin() || u.AllowAllLibraries {
		return true
	}
	for _, id := range u.AllowedLibraryIDs {
		if id == libraryID {
			return true
		}
	}
	return false
}

// IsExpired reports whether the user's expiration timestamp has passed at now.
func (u User) IsExpired(now time.Time) bool {
	t, has, err := ParseExpiry(u.ExpiresAt)
	if err != nil || !has {
		return false
	}
	return !now.UTC().Before(t)
}

type ClientInfo struct {
	ClientName    string `json:"client_name"`
	DeviceName    string `json:"device_name"`
	DeviceID      string `json:"device_id"`
	ClientVersion string `json:"client_version"`
	UserAgent     string `json:"user_agent"`
	RemoteIP      string `json:"remote_ip"`
}

type AuthSession struct {
	TokenID   string
	User      User
	TokenKind string
	Client    ClientInfo
	ExpiresAt time.Time
}

type TokenRecord struct {
	ID            string `json:"id"`
	UserID        string `json:"user_id"`
	Username      string `json:"username"`
	TokenKind     string `json:"token_kind"`
	ClientName    string `json:"client_name"`
	DeviceName    string `json:"device_name"`
	DeviceID      string `json:"device_id"`
	ClientVersion string `json:"client_version"`
	RemoteIP      string `json:"remote_ip"`
	LastActiveAt  string `json:"last_active_at"`
	ExpiresAt     string `json:"expires_at"`
	CreatedAt     string `json:"created_at"`
}

// Service handles users, authentication, tokens, lockout, and revocation.
type Service struct {
	db     *sql.DB
	cfg    *config.Manager
	now    func() time.Time
	authMu sync.Mutex
}

func NewService(db *sql.DB, cfg *config.Manager) *Service {
	return &Service{
		db:  db,
		cfg: cfg,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides clock for deterministic unit tests.
func (s *Service) WithClock(fn func() time.Time) {
	s.now = fn
}

func (s *Service) HasAnyAdmin(ctx context.Context) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM users WHERE role = 'admin'`).Scan(&count)
	return count > 0, err
}

func (s *Service) CreateUser(ctx context.Context, username, password string, role Role) (*User, error) {
	if role != RoleAdmin && role != RoleUser {
		return nil, errors.New("invalid role")
	}
	return s.CreateUserWithOptions(ctx, CreateUserInput{
		Username: username,
		Password: password,
		Role:     role,
		RoleID:   string(role),
	})
}

func (s *Service) loadUserAllowedLibraries(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id FROM user_library_access WHERE user_id = ? ORDER BY created_at ASC`, userID)
	if err != nil {
		return []string{}, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var libID string
		if err := rows.Scan(&libID); err == nil && libID != "" {
			out = append(out, libID)
		}
	}
	return out, rows.Err()
}

func (s *Service) hydrateUserAccess(ctx context.Context, u *User) error {
	if u.Permissions == nil {
		u.Permissions = []string{}
	}
	if u.IsAdmin() || u.AllowAllLibraries {
		u.AllowedLibraryIDs = []string{}
		return nil
	}
	libs, err := s.loadUserAllowedLibraries(ctx, u.ID)
	if err != nil {
		u.AllowedLibraryIDs = []string{}
		return err
	}
	u.AllowedLibraryIDs = libs
	return nil
}

func (s *Service) GetUser(ctx context.Context, userID string) (*User, error) {
	var (
		u         User
		dis       int
		canDel    int
		allowAll  int
		permsJSON string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.role, u.role_id, COALESCE(r.name, u.role_id), COALESCE(r.permissions_json, '[]'),
		       u.disabled, u.can_delete, u.allow_all_libraries, u.max_active_sessions, u.expires_at, u.remark,
		       u.token_version, u.created_at, u.updated_at
		FROM users u
		LEFT JOIN roles r ON r.id = u.role_id
		WHERE u.id = ?
	`, userID).Scan(
		&u.ID, &u.Username, &u.Role, &u.RoleID, &u.RoleName, &permsJSON,
		&dis, &canDel, &allowAll, &u.MaxActiveSessions, &u.ExpiresAt, &u.Remark,
		&u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	u.Disabled = dis != 0
	u.CanDelete = canDel != 0
	u.AllowAllLibraries = allowAll != 0
	u.Permissions = decodePermissionsJSON(permsJSON)
	_ = s.hydrateUserAccess(ctx, &u)
	return &u, nil
}

func (s *Service) enforceSessionLimit(ctx context.Context, u User, client ClientInfo, now time.Time) error {
	if u.MaxActiveSessions <= 0 {
		return nil
	}
	if devID := strings.TrimSpace(client.DeviceID); devID != "" {
		_, _ = s.db.ExecContext(ctx,
			`UPDATE auth_tokens SET revoked = 1 WHERE user_id = ? AND device_id = ? AND revoked = 0`,
			u.ID, devID,
		)
	}
	var active int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM auth_tokens WHERE user_id = ? AND revoked = 0 AND expires_at > ?`,
		u.ID, now.UTC().Format(time.RFC3339Nano),
	).Scan(&active)
	if err != nil {
		return err
	}
	if active >= u.MaxActiveSessions {
		return ErrSessionLimitExceeded
	}
	return nil
}

// Authenticate verifies username/password with brute-force lockout protection (SEC-05) and issues a session token.
func (s *Service) Authenticate(ctx context.Context, username, password, tokenKind string, client ClientInfo) (*AuthSession, string, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, "", ErrInvalidCredentials
	}
	if tokenKind != "admin" {
		tokenKind = "jellyfin"
	}

	var (
		u              User
		passHash       string
		failedAttempts int
		canDel         int
		allowAll       int
		permsJSON      string
		lockedUntilRaw sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.role_id, COALESCE(r.name, u.role_id), COALESCE(r.permissions_json, '[]'),
		       u.disabled, u.can_delete, u.allow_all_libraries, u.max_active_sessions, u.expires_at, u.remark,
		       u.failed_attempts, u.locked_until, u.token_version, u.created_at, u.updated_at
		FROM users u
		LEFT JOIN roles r ON r.id = u.role_id
		WHERE LOWER(u.username) = LOWER(?)
	`, username).Scan(
		&u.ID, &u.Username, &passHash, &u.Role, &u.RoleID, &u.RoleName, &permsJSON,
		&u.Disabled, &canDel, &allowAll, &u.MaxActiveSessions, &u.ExpiresAt, &u.Remark,
		&failedAttempts, &lockedUntilRaw, &u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
	)
	u.CanDelete = canDel != 0
	u.AllowAllLibraries = allowAll != 0
	u.Permissions = decodePermissionsJSON(permsJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Perform dummy bcrypt work? Keep response consistent to avoid username enumeration (SEC-05).
			return nil, "", ErrInvalidCredentials
		}
		return nil, "", err
	}
	if u.Disabled {
		return nil, "", ErrAccountDisabled
	}

	now := s.now().UTC()
	if u.IsExpired(now) {
		return nil, "", ErrAccountExpired
	}
	if lockedUntilRaw.Valid && lockedUntilRaw.String != "" {
		if until, parseErr := time.Parse(time.RFC3339Nano, lockedUntilRaw.String); parseErr == nil && now.Before(until) {
			return nil, "", ErrAccountLocked
		}
	}

	c := s.cfg.Get()
	maxFail := c.LoginMaxFailures
	if maxFail <= 0 {
		maxFail = 5
	}
	lockMins := c.LoginLockMinutes
	if lockMins <= 0 {
		lockMins = 5
	}

	if !crypto.VerifyPassword(passHash, password) {
		s.authMu.Lock()
		defer s.authMu.Unlock()

		var curFails int
		var curLock sql.NullString
		if qErr := s.db.QueryRowContext(ctx, `SELECT failed_attempts, locked_until FROM users WHERE id = ?`, u.ID).Scan(&curFails, &curLock); qErr == nil {
			if curLock.Valid && curLock.String != "" {
				if until, pErr := time.Parse(time.RFC3339Nano, curLock.String); pErr == nil {
					if now.Before(until) {
						return nil, "", ErrAccountLocked
					}
					// Lockout expired -> reset counter before recording this new failure.
					curFails = 0
				}
			}
			curFails++
			var lockVal any = nil
			if curFails >= maxFail {
				lockVal = now.Add(time.Duration(lockMins) * time.Minute).Format(time.RFC3339Nano)
			}
			_, _ = s.db.ExecContext(ctx,
				`UPDATE users SET failed_attempts = ?, locked_until = ?, updated_at = ? WHERE id = ?`,
				curFails, lockVal, now.Format(time.RFC3339Nano), u.ID,
			)
			if lockVal != nil {
				return nil, "", ErrAccountLocked
			}
		}
		return nil, "", ErrInvalidCredentials
	}

	// Re-check lockout atomically before issuing a token so concurrent failures don't race past lockout (V0.1-FUNC-06).
	s.authMu.Lock()
	var curLock sql.NullString
	if qErr := s.db.QueryRowContext(ctx, `SELECT locked_until FROM users WHERE id = ?`, u.ID).Scan(&curLock); qErr == nil && curLock.Valid && curLock.String != "" {
		if until, pErr := time.Parse(time.RFC3339Nano, curLock.String); pErr == nil && now.Before(until) {
			s.authMu.Unlock()
			return nil, "", ErrAccountLocked
		}
	}
	_, _ = s.db.ExecContext(ctx,
		`UPDATE users SET failed_attempts = 0, locked_until = NULL, updated_at = ? WHERE id = ?`,
		now.Format(time.RFC3339Nano), u.ID,
	)
	s.authMu.Unlock()

	if err := s.enforceSessionLimit(ctx, u, client, now); err != nil {
		return nil, "", err
	}
	_ = s.hydrateUserAccess(ctx, &u)

	rawToken, err := crypto.RandomToken(32)
	if err != nil {
		return nil, "", err
	}
	ttl := 30 * 24 * time.Hour
	if tokenKind == "admin" {
		days := c.AdminSessionDays
		if days <= 0 {
			days = 7
		}
		ttl = time.Duration(days) * 24 * time.Hour
	}
	expiresAt := now.Add(ttl)
	tokenID := crypto.RandomGUID()
	nowStr := now.Format(time.RFC3339Nano)

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO auth_tokens(id, user_id, token_hash, token_kind, client_name, device_name, device_id, client_version, user_agent, remote_ip, token_version, last_active_at, expires_at, revoked, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		tokenID, u.ID, crypto.HashToken(rawToken), tokenKind,
		client.ClientName, client.DeviceName, client.DeviceID, client.ClientVersion,
		client.UserAgent, client.RemoteIP, u.TokenVersion, nowStr, expiresAt.Format(time.RFC3339Nano), nowStr,
	)
	if err != nil {
		return nil, "", err
	}

	return &AuthSession{
		TokenID:   tokenID,
		User:      u,
		TokenKind: tokenKind,
		Client:    client,
		ExpiresAt: expiresAt,
	}, rawToken, nil
}

// IssueSessionForUser issues a new auth token directly for an active user (e.g. QuickConnect authorization).
func (s *Service) IssueSessionForUser(ctx context.Context, userID, tokenKind string, client ClientInfo) (*AuthSession, string, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, "", ErrInvalidCredentials
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, "", ErrInvalidCredentials
	}
	if u.Disabled {
		return nil, "", ErrAccountDisabled
	}

	now := s.now().UTC()
	if u.IsExpired(now) {
		return nil, "", ErrAccountExpired
	}
	if err := s.enforceSessionLimit(ctx, *u, client, now); err != nil {
		return nil, "", err
	}
	c := s.cfg.Get()
	rawToken, err := crypto.RandomToken(32)
	if err != nil {
		return nil, "", err
	}
	ttl := 30 * 24 * time.Hour
	if tokenKind == "admin" {
		days := c.AdminSessionDays
		if days <= 0 {
			days = 7
		}
		ttl = time.Duration(days) * 24 * time.Hour
	}
	expiresAt := now.Add(ttl)
	tokenID := crypto.RandomGUID()
	nowStr := now.Format(time.RFC3339Nano)

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO auth_tokens(id, user_id, token_hash, token_kind, client_name, device_name, device_id, client_version, user_agent, remote_ip, token_version, last_active_at, expires_at, revoked, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		tokenID, u.ID, crypto.HashToken(rawToken), tokenKind,
		client.ClientName, client.DeviceName, client.DeviceID, client.ClientVersion,
		client.UserAgent, client.RemoteIP, u.TokenVersion, nowStr, expiresAt.Format(time.RFC3339Nano), nowStr,
	)
	if err != nil {
		return nil, "", err
	}

	return &AuthSession{
		TokenID:   tokenID,
		User:      *u,
		TokenKind: tokenKind,
		Client:    client,
		ExpiresAt: expiresAt,
	}, rawToken, nil
}

// ValidateToken validates a raw bearer/Emby token and updates last_active_at.
func (s *Service) ValidateToken(ctx context.Context, rawToken, remoteIP string) (*AuthSession, error) {
	if rawToken == "" {
		return nil, ErrUnauthorized
	}
	hash := crypto.HashToken(rawToken)
	var (
		sess          AuthSession
		expiresRaw    string
		lastActiveRaw string
		prevIP        string
		revoked       int
		tokVersion    int
		userDisabled  int
		userCanDelete int
		allowAll      int
		permsJSON     string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.token_kind, t.client_name, t.device_name, t.device_id, t.client_version, t.user_agent, t.remote_ip, t.last_active_at, t.token_version, t.expires_at, t.revoked,
		       u.id, u.username, u.role, u.role_id, COALESCE(r.name, u.role_id), COALESCE(r.permissions_json, '[]'),
		       u.disabled, u.can_delete, u.allow_all_libraries, u.max_active_sessions, u.expires_at, u.remark,
		       u.token_version, u.created_at, u.updated_at
		FROM auth_tokens t
		JOIN users u ON u.id = t.user_id
		LEFT JOIN roles r ON r.id = u.role_id
		WHERE t.token_hash = ?
	`, hash).Scan(
		&sess.TokenID, &sess.TokenKind, &sess.Client.ClientName, &sess.Client.DeviceName,
		&sess.Client.DeviceID, &sess.Client.ClientVersion, &sess.Client.UserAgent, &prevIP,
		&lastActiveRaw, &tokVersion, &expiresRaw, &revoked,
		&sess.User.ID, &sess.User.Username, &sess.User.Role, &sess.User.RoleID, &sess.User.RoleName, &permsJSON,
		&userDisabled, &userCanDelete, &allowAll, &sess.User.MaxActiveSessions, &sess.User.ExpiresAt, &sess.User.Remark,
		&sess.User.TokenVersion, &sess.User.CreatedAt, &sess.User.UpdatedAt,
	)
	if err != nil {
		return nil, ErrUnauthorized
	}
	sess.Client.RemoteIP = prevIP
	sess.User.Disabled = userDisabled != 0
	sess.User.CanDelete = userCanDelete != 0
	sess.User.AllowAllLibraries = allowAll != 0
	sess.User.Permissions = decodePermissionsJSON(permsJSON)
	now := s.now().UTC()
	if revoked != 0 || sess.User.Disabled || sess.User.IsExpired(now) || tokVersion != sess.User.TokenVersion {
		return nil, ErrUnauthorized
	}
	exp, err := time.Parse(time.RFC3339Nano, expiresRaw)
	if err != nil || !now.Before(exp) {
		return nil, ErrUnauthorized
	}
	_ = s.hydrateUserAccess(ctx, &sess.User)
	sess.ExpiresAt = exp

	needUpdate := false
	if remoteIP != "" && remoteIP != prevIP {
		sess.Client.RemoteIP = remoteIP
		needUpdate = true
	}
	if lastAct, pErr := time.Parse(time.RFC3339Nano, lastActiveRaw); pErr != nil || now.Sub(lastAct) >= 60*time.Second {
		needUpdate = true
	}
	// Debounce last_active_at writes so concurrent read endpoints stay pure SQLite read transactions (NFR-01).
	if needUpdate {
		_, _ = s.db.ExecContext(ctx,
			`UPDATE auth_tokens SET last_active_at = ?, remote_ip = COALESCE(NULLIF(?, ''), remote_ip) WHERE id = ?`,
			now.Format(time.RFC3339Nano), remoteIP, sess.TokenID,
		)
	}
	return &sess, nil
}

func (s *Service) RevokeTokenByID(ctx context.Context, tokenID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE auth_tokens SET revoked = 1 WHERE id = ?`, tokenID)
	return err
}

func (s *Service) RevokeRawToken(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE auth_tokens SET revoked = 1 WHERE token_hash = ?`, crypto.HashToken(rawToken))
	return err
}

func (s *Service) RevokeAllUserTokens(ctx context.Context, userID string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE auth_tokens SET revoked = 1 WHERE user_id = ?`, userID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE users SET token_version = token_version + 1, updated_at = ? WHERE id = ?`, now, userID)
	return err
}

// ChangePassword updates password hash and revokes existing sessions (SEC-06).
func (s *Service) ChangePassword(ctx context.Context, userID, newPassword string) error {
	if len(newPassword) < 4 {
		return errors.New("password must be at least 4 characters")
	}
	hash, err := crypto.HashPassword(newPassword)
	if err != nil {
		return err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ?, token_version = token_version + 1, updated_at = ? WHERE id = ?`, hash, now, userID); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE auth_tokens SET revoked = 1 WHERE user_id = ?`, userID)
	return err
}

func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.username, u.role, u.role_id, COALESCE(r.name, u.role_id), COALESCE(r.permissions_json, '[]'),
		       u.disabled, u.can_delete, u.allow_all_libraries, u.max_active_sessions, u.expires_at, u.remark,
		       u.token_version, u.created_at, u.updated_at
		FROM users u
		LEFT JOIN roles r ON r.id = u.role_id
		ORDER BY u.created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]User, 0)
	for rows.Next() {
		var u User
		var dis, canDel, allowAll int
		var permsJSON string
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Role, &u.RoleID, &u.RoleName, &permsJSON,
			&dis, &canDel, &allowAll, &u.MaxActiveSessions, &u.ExpiresAt, &u.Remark,
			&u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
		u.Disabled = dis != 0
		u.CanDelete = canDel != 0
		u.AllowAllLibraries = allowAll != 0
		u.Permissions = decodePermissionsJSON(permsJSON)
		u.AllowedLibraryIDs = []string{}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Attach library access map in one query.
	accessRows, err := s.db.QueryContext(ctx, `SELECT user_id, library_id FROM user_library_access ORDER BY created_at ASC`)
	if err == nil {
		defer accessRows.Close()
		byUser := make(map[string][]string)
		for accessRows.Next() {
			var uid, libID string
			if err := accessRows.Scan(&uid, &libID); err == nil {
				byUser[uid] = append(byUser[uid], libID)
			}
		}
		for i := range out {
			if !out[i].IsAdmin() && !out[i].AllowAllLibraries {
				if libs := byUser[out[i].ID]; len(libs) > 0 {
					out[i].AllowedLibraryIDs = libs
				}
			}
		}
	}
	return out, nil
}

func (s *Service) SetUserCanDelete(ctx context.Context, userID string, allow bool) error {
	v := 0
	if allow {
		v = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE users SET can_delete = ?, updated_at = ? WHERE id = ?`, v, now, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Service) DeleteUser(ctx context.Context, userID string) error {
	cur, err := s.GetUser(ctx, userID)
	if err == nil && cur.IsAdmin() && !cur.Disabled {
		otherAdmins, err := s.countEnabledAdminsExcluding(ctx, cur.ID)
		if err != nil {
			return err
		}
		if otherAdmins == 0 {
			return errors.New("至少需要保留一个可用的超级管理员账号")
		}
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	return err
}

func (s *Service) SetUserDisabled(ctx context.Context, userID string, disabled bool) error {
	if disabled {
		cur, err := s.GetUser(ctx, userID)
		if err == nil && cur.IsAdmin() && !cur.Disabled {
			otherAdmins, err := s.countEnabledAdminsExcluding(ctx, cur.ID)
			if err != nil {
				return err
			}
			if otherAdmins == 0 {
				return errors.New("至少需要保留一个可用的超级管理员账号")
			}
		}
	}
	d := 0
	if disabled {
		d = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET disabled = ?, updated_at = ? WHERE id = ?`, d, now, userID); err != nil {
		return err
	}
	if disabled {
		return s.RevokeAllUserTokens(ctx, userID)
	}
	return nil
}

func (s *Service) ListActiveTokens(ctx context.Context) ([]TokenRecord, error) {
	nowStr := s.now().UTC().Format(time.RFC3339Nano)
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.user_id, u.username, t.token_kind, t.client_name, t.device_name, t.device_id, t.client_version, t.remote_ip, t.last_active_at, t.expires_at, t.created_at
		FROM auth_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.revoked = 0 AND t.expires_at > ?
		ORDER BY t.last_active_at DESC
	`, nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TokenRecord
	for rows.Next() {
		var r TokenRecord
		if err := rows.Scan(&r.ID, &r.UserID, &r.Username, &r.TokenKind, &r.ClientName, &r.DeviceName, &r.DeviceID, &r.ClientVersion, &r.RemoteIP, &r.LastActiveAt, &r.ExpiresAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

var (
	authTokenRe   = regexp.MustCompile(`(?i)Token="([^"]+)"`)
	authClientRe  = regexp.MustCompile(`(?i)Client="([^"]+)"`)
	authDeviceRe  = regexp.MustCompile(`(?i)Device="([^"]+)"`)
	authDevIDRe   = regexp.MustCompile(`(?i)DeviceId="([^"]+)"`)
	authVersionRe = regexp.MustCompile(`(?i)Version="([^"]+)"`)
)

// ExtractJellyfinToken prioritizes Jellyfin 12.x standard headers/params (Authorization: MediaBrowser/Bearer, ?ApiKey=)
// and preserves legacy X-Emby-* / ?api_key= only as trailing fallback (FR-13 / DEC-18).
func ExtractJellyfinToken(r *http.Request) string {
	q := r.URL.Query()
	for _, h := range []string{r.Header.Get("Authorization"), r.Header.Get("X-Emby-Authorization")} {
		if m := authTokenRe.FindStringSubmatch(h); len(m) == 2 && m[1] != "" {
			return m[1]
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(h)), "bearer ") {
			return strings.TrimSpace(h[7:])
		}
	}
	if v := strings.TrimSpace(q.Get("ApiKey")); v != "" {
		return v
	}
	if t := strings.TrimSpace(r.Header.Get("X-Emby-Token")); t != "" {
		return t
	}
	for _, k := range []string{"api_key", "X-Emby-Token"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

// ExtractClientInfo parses client identity preferring Jellyfin 12.x standard Authorization headers (FR-42).
func ExtractClientInfo(r *http.Request, trustedProxies []string) ClientInfo {
	info := ClientInfo{
		UserAgent: r.UserAgent(),
		RemoteIP:  ExtractRemoteIP(r, trustedProxies),
	}
	header := r.Header.Get("Authorization")
	if header == "" {
		header = r.Header.Get("X-Emby-Authorization")
	}
	if m := authClientRe.FindStringSubmatch(header); len(m) == 2 {
		info.ClientName = m[1]
	}
	if m := authDeviceRe.FindStringSubmatch(header); len(m) == 2 {
		info.DeviceName = m[1]
	}
	if m := authDevIDRe.FindStringSubmatch(header); len(m) == 2 {
		info.DeviceID = m[1]
	}
	if m := authVersionRe.FindStringSubmatch(header); len(m) == 2 {
		info.ClientVersion = m[1]
	}
	if info.ClientName == "" {
		ua := strings.ToLower(info.UserAgent)
		switch {
		case strings.Contains(ua, "infuse"):
			info.ClientName = "Infuse"
		case strings.Contains(ua, "vidhub"):
			info.ClientName = "VidHub"
		case strings.Contains(ua, "senplayer"):
			info.ClientName = "SenPlayer"
		case strings.Contains(ua, "fileball"):
			info.ClientName = "Fileball"
		case info.UserAgent != "":
			info.ClientName = "Web/Other"
		}
	}
	return info
}

// ExtractRemoteIP returns client IP, trusting X-Forwarded-For / X-Real-IP only when remote addr matches trustedProxies (FR-42).
func ExtractRemoteIP(r *http.Request, trustedProxies []string) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if len(trustedProxies) > 0 && isTrustedProxy(host, trustedProxies) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
				return strings.TrimSpace(parts[0])
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	return host
}

func isTrustedProxy(ip string, trusted []string) bool {
	parsed := net.ParseIP(ip)
	for _, entry := range trusted {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == ip {
			return true
		}
		if parsed != nil && strings.Contains(entry, "/") {
			if _, cidr, err := net.ParseCIDR(entry); err == nil && cidr.Contains(parsed) {
				return true
			}
		}
	}
	return false
}
