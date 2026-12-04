package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrAccountLocked      = errors.New("account temporarily locked")
	ErrAccountDisabled    = errors.New("account disabled")
	ErrUnauthorized       = errors.New("unauthorized")
	ErrForbidden          = errors.New("forbidden")
)

type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	Role         Role   `json:"role"`
	Disabled     bool   `json:"disabled"`
	CanDelete    bool   `json:"can_delete"`
	TokenVersion int    `json:"token_version"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// AllowsDelete reports whether the user may delete media items and their folders via client/API.
func (u User) AllowsDelete() bool {
	return u.Role == RoleAdmin || u.CanDelete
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
	username = strings.TrimSpace(username)
	if username == "" || len(password) < 4 {
		return nil, errors.New("username required and password must be at least 4 characters")
	}
	if role != RoleAdmin && role != RoleUser {
		return nil, errors.New("invalid role")
	}
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	id := crypto.StableGUID("user", strings.ToLower(username))
	canDel := 0
	if role == RoleAdmin {
		canDel = 1
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO users(id, username, password_hash, role, disabled, can_delete, failed_attempts, token_version, created_at, updated_at) VALUES(?, ?, ?, ?, 0, ?, 0, 1, ?, ?)`,
		id, username, hash, string(role), canDel, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert user: %w", err)
	}
	return &User{
		ID:           id,
		Username:     username,
		Role:         role,
		CanDelete:    canDel != 0,
		TokenVersion: 1,
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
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
		lockedUntilRaw sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, role, disabled, can_delete, failed_attempts, locked_until, token_version, created_at, updated_at FROM users WHERE LOWER(username) = LOWER(?)`,
		username,
	).Scan(&u.ID, &u.Username, &passHash, &u.Role, &u.Disabled, &canDel, &failedAttempts, &lockedUntilRaw, &u.TokenVersion, &u.CreatedAt, &u.UpdatedAt)
	u.CanDelete = canDel != 0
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
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.token_kind, t.client_name, t.device_name, t.device_id, t.client_version, t.user_agent, t.remote_ip, t.last_active_at, t.token_version, t.expires_at, t.revoked,
		       u.id, u.username, u.role, u.disabled, u.can_delete, u.token_version, u.created_at, u.updated_at
		FROM auth_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ?
	`, hash).Scan(
		&sess.TokenID, &sess.TokenKind, &sess.Client.ClientName, &sess.Client.DeviceName,
		&sess.Client.DeviceID, &sess.Client.ClientVersion, &sess.Client.UserAgent, &prevIP,
		&lastActiveRaw, &tokVersion, &expiresRaw, &revoked,
		&sess.User.ID, &sess.User.Username, &sess.User.Role, &userDisabled, &userCanDelete, &sess.User.TokenVersion, &sess.User.CreatedAt, &sess.User.UpdatedAt,
	)
	if err != nil {
		return nil, ErrUnauthorized
	}
	sess.Client.RemoteIP = prevIP
	sess.User.Disabled = userDisabled != 0
	sess.User.CanDelete = userCanDelete != 0
	if revoked != 0 || sess.User.Disabled || tokVersion != sess.User.TokenVersion {
		return nil, ErrUnauthorized
	}
	now := s.now().UTC()
	exp, err := time.Parse(time.RFC3339Nano, expiresRaw)
	if err != nil || !now.Before(exp) {
		return nil, ErrUnauthorized
	}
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
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, role, disabled, can_delete, token_version, created_at, updated_at FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var dis, canDel int
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &dis, &canDel, &u.TokenVersion, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.Disabled = dis != 0
		u.CanDelete = canDel != 0
		out = append(out, u)
	}
	return out, rows.Err()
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
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	return err
}

func (s *Service) SetUserDisabled(ctx context.Context, userID string, disabled bool) error {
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
