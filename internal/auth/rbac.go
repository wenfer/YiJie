package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"yijie/internal/crypto"
)

const (
	PermAdminAccess    = "admin.access"
	PermAdminLibraries = "admin.libraries"
	PermAdminOrganize  = "admin.organize"
	PermAdminLiveTV    = "admin.livetv"
	PermAdminPlayback  = "admin.playback"
	PermAdminPlugins   = "admin.plugins"
	PermAdminUsers     = "admin.users"
	PermAdminSettings  = "admin.settings"

	PermMediaPlay      = "media.play"
	PermMediaTranscode = "media.transcode"
	PermMediaDownload  = "media.download"
	PermMediaLiveTV    = "media.livetv"
	PermMediaDelete    = "media.delete"
)

// PermissionDef describes one RBAC capability assignable to a role.
type PermissionDef struct {
	Key         string `json:"key"`
	Group       string `json:"group"` // "admin" | "media"
	Label       string `json:"label"`
	Description string `json:"description"`
}

var permissionCatalog = []PermissionDef{
	{Key: PermAdminAccess, Group: "admin", Label: "登录管理端 / 仪表盘", Description: "允许登录 Web 管理端并查看仪表盘与后台任务"},
	{Key: PermAdminLibraries, Group: "admin", Label: "媒体库与刮削", Description: "创建/编辑/删除媒体库、触发扫描、刮削与元数据编辑"},
	{Key: PermAdminOrganize, Group: "admin", Label: "监控整理、入库与虚拟挂载", Description: "管理监控目录、自动整理任务、意图入库、画质策略与虚拟挂载"},
	{Key: PermAdminLiveTV, Group: "admin", Label: "电视直播源管理", Description: "导入并同步 M3U/TXT 直播源、管理电视频道"},
	{Key: PermAdminPlayback, Group: "admin", Label: "播放探测器与转码", Description: "运行硬件探测、转码压测与中止转码会话"},
	{Key: PermAdminPlugins, Group: "admin", Label: "插件管理", Description: "安装、升级、启停、配置及授权网盘与工具插件"},
	{Key: PermAdminUsers, Group: "admin", Label: "用户、角色与设备", Description: "管理多用户账号、角色权限矩阵、设备下线与 QuickConnect"},
	{Key: PermAdminSettings, Group: "admin", Label: "系统设置与备份", Description: "修改系统设置、查看日志、导出/恢复配置包与备份"},

	{Key: PermMediaPlay, Group: "media", Label: "播放媒体", Description: "允许在客户端浏览并播放已授权媒体库的视频"},
	{Key: PermMediaTranscode, Group: "media", Label: "服务端转码 / 自适应码率", Description: "允许请求 HLS 实时转码与 ABR 自适应流"},
	{Key: PermMediaDownload, Group: "media", Label: "原片下载", Description: "允许通过客户端下载媒体文件或获取下载直链"},
	{Key: PermMediaLiveTV, Group: "media", Label: "观看电视直播", Description: "允许在客户端查看电视直播分类并播放直播频道"},
	{Key: PermMediaDelete, Group: "media", Label: "删除媒体文件", Description: "允许在客户端直接删除媒体条目及其磁盘文件"},
}

// AllPermissions returns the canonical list of assignable RBAC permissions.
func AllPermissions() []PermissionDef {
	out := make([]PermissionDef, len(permissionCatalog))
	copy(out, permissionCatalog)
	return out
}

// NormalizePermissions validates, deduplicates, and canonically orders permission keys.
// Whenever any admin.* permission is granted, admin.access is automatically included.
func NormalizePermissions(perms []string) ([]string, error) {
	selected := make(map[string]bool, len(perms))
	hasAdminSub := false
	for _, raw := range perms {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		valid := false
		for _, def := range permissionCatalog {
			if def.Key == p {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("未知权限标识: %s", p)
		}
		selected[p] = true
		if strings.HasPrefix(p, "admin.") && p != PermAdminAccess {
			hasAdminSub = true
		}
	}
	if hasAdminSub {
		selected[PermAdminAccess] = true
	}

	out := make([]string, 0, len(selected))
	for _, def := range permissionCatalog {
		if selected[def.Key] {
			out = append(out, def.Key)
		}
	}
	return out, nil
}

// RoleDef represents a built-in or custom RBAC role.
type RoleDef struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	IsSystem    bool     `json:"is_system"`
	Permissions []string `json:"permissions"`
	UserCount   int      `json:"user_count"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

// RoleInput specifies fields for creating or updating a role.
type RoleInput struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

// CreateUserInput creates a user with explicit role and authorization constraints.
type CreateUserInput struct {
	Username          string   `json:"username"`
	Password          string   `json:"password"`
	Role              Role     `json:"role"`
	RoleID            string   `json:"role_id"`
	CanDelete         *bool    `json:"can_delete"`
	AllowAllLibraries *bool    `json:"allow_all_libraries"`
	AllowedLibraryIDs []string `json:"allowed_library_ids"`
	MaxActiveSessions int      `json:"max_active_sessions"`
	ExpiresAt         string   `json:"expires_at"`
	Remark            string   `json:"remark"`
}

// UpdateUserAuthzInput updates a user's role assignment and authorization settings.
type UpdateUserAuthzInput struct {
	RoleID            *string   `json:"role_id"`
	CanDelete         *bool     `json:"can_delete"`
	AllowAllLibraries *bool     `json:"allow_all_libraries"`
	AllowedLibraryIDs *[]string `json:"allowed_library_ids"`
	MaxActiveSessions *int      `json:"max_active_sessions"`
	ExpiresAt         *string   `json:"expires_at"`
	Remark            *string   `json:"remark"`
}

// ParseExpiry parses a stored expiration timestamp (YYYY-MM-DD or RFC3339).
func ParseExpiry(raw string) (time.Time, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, nil
	}
	if len(s) == 10 && s[4] == '-' && s[7] == '-' {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("无效的过期日期 %q", raw)
		}
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC), true, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true, nil
	}
	return time.Time{}, false, fmt.Errorf("无效的过期时间格式 %q", raw)
}

// NormalizeExpiry validates and normalizes an expiration string into RFC3339 UTC (or empty string).
func NormalizeExpiry(raw string) (string, error) {
	t, has, err := ParseExpiry(raw)
	if err != nil {
		return "", err
	}
	if !has {
		return "", nil
	}
	return t.UTC().Format(time.RFC3339), nil
}

func decodePermissionsJSON(raw string) []string {
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return []string{}
	}
	return out
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, x := range a {
		set[x] = true
	}
	for _, y := range b {
		if !set[y] {
			return false
		}
	}
	return true
}

func (s *Service) ListRoles(ctx context.Context) ([]RoleDef, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.name, r.description, r.is_system, r.permissions_json,
		       (SELECT COUNT(1) FROM users u WHERE u.role_id = r.id) AS user_count,
		       r.created_at, r.updated_at
		FROM roles r
		ORDER BY r.is_system DESC, r.created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RoleDef, 0)
	for rows.Next() {
		var r RoleDef
		var isSys int
		var permsJSON string
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &isSys, &permsJSON, &r.UserCount, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.IsSystem = isSys != 0
		r.Permissions = decodePermissionsJSON(permsJSON)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) GetRole(ctx context.Context, roleID string) (*RoleDef, error) {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return nil, sql.ErrNoRows
	}
	var r RoleDef
	var isSys int
	var permsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT r.id, r.name, r.description, r.is_system, r.permissions_json,
		       (SELECT COUNT(1) FROM users u WHERE u.role_id = r.id) AS user_count,
		       r.created_at, r.updated_at
		FROM roles r
		WHERE r.id = ?
	`, roleID).Scan(&r.ID, &r.Name, &r.Description, &isSys, &permsJSON, &r.UserCount, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	r.IsSystem = isSys != 0
	r.Permissions = decodePermissionsJSON(permsJSON)
	return &r, nil
}

func (s *Service) CreateRole(ctx context.Context, input RoleInput) (*RoleDef, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, errors.New("角色名称不能为空")
	}
	perms, err := NormalizePermissions(input.Permissions)
	if err != nil {
		return nil, err
	}
	permsBytes, err := json.Marshal(perms)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	id := crypto.RandomGUID()
	desc := strings.TrimSpace(input.Description)

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO roles(id, name, description, is_system, permissions_json, created_at, updated_at) VALUES(?, ?, ?, 0, ?, ?, ?)`,
		id, name, desc, string(permsBytes), now, now,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, errors.New("角色名称已存在")
		}
		return nil, fmt.Errorf("create role: %w", err)
	}
	return s.GetRole(ctx, id)
}

func (s *Service) UpdateRole(ctx context.Context, roleID string, input RoleInput) (*RoleDef, error) {
	existing, err := s.GetRole(ctx, roleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("角色不存在")
		}
		return nil, err
	}

	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = existing.Name
	}
	desc := strings.TrimSpace(input.Description)

	perms, err := NormalizePermissions(input.Permissions)
	if err != nil {
		return nil, err
	}

	if existing.ID == "admin" {
		fullAdminKeys := make([]string, 0, len(permissionCatalog))
		for _, def := range permissionCatalog {
			fullAdminKeys = append(fullAdminKeys, def.Key)
		}
		if !sameStringSet(perms, fullAdminKeys) {
			return nil, errors.New("超级管理员角色的权限不可削减")
		}
		perms = fullAdminKeys
	}

	permsBytes, err := json.Marshal(perms)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().Format(time.RFC3339Nano)

	if _, err := s.db.ExecContext(ctx,
		`UPDATE roles SET name = ?, description = ?, permissions_json = ?, updated_at = ? WHERE id = ?`,
		name, desc, string(permsBytes), now, existing.ID,
	); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, errors.New("角色名称已存在")
		}
		return nil, fmt.Errorf("update role: %w", err)
	}

	// If admin.access was removed from this role, revoke active Web Admin tokens for users with this role.
	hasAdminAccess := false
	for _, p := range perms {
		if p == PermAdminAccess {
			hasAdminAccess = true
			break
		}
	}
	if !hasAdminAccess && existing.ID != "admin" {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE auth_tokens SET revoked = 1
			WHERE token_kind = 'admin'
			  AND user_id IN (SELECT id FROM users WHERE role_id = ?)
		`, existing.ID)
	}

	return s.GetRole(ctx, existing.ID)
}

func (s *Service) DeleteRole(ctx context.Context, roleID string) error {
	role, err := s.GetRole(ctx, roleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("角色不存在")
		}
		return err
	}
	if role.IsSystem {
		return errors.New("系统内置角色不可删除")
	}
	if role.UserCount > 0 {
		return fmt.Errorf("该角色仍被 %d 个用户使用，请先调整这些用户的角色", role.UserCount)
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM roles WHERE id = ?`, role.ID)
	return err
}

func (s *Service) countEnabledAdminsExcluding(ctx context.Context, excludeUserID string) (int, error) {
	now := s.now().UTC()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, expires_at FROM users WHERE (role = 'admin' OR role_id = 'admin') AND disabled = 0 AND id != ?`,
		excludeUserID,
	)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var uid, expRaw string
		if err := rows.Scan(&uid, &expRaw); err != nil {
			return 0, err
		}
		if t, has, err := ParseExpiry(expRaw); err == nil && has && !now.Before(t) {
			continue
		}
		count++
	}
	return count, rows.Err()
}

func (s *Service) CreateUserWithOptions(ctx context.Context, input CreateUserInput) (*User, error) {
	username := strings.TrimSpace(input.Username)
	if username == "" || len(input.Password) < 4 {
		return nil, errors.New("username required and password must be at least 4 characters")
	}
	roleID := strings.TrimSpace(input.RoleID)
	if roleID == "" {
		if input.Role == RoleAdmin || input.Role == RoleUser {
			roleID = string(input.Role)
		} else if input.Role != "" {
			return nil, errors.New("invalid role")
		} else {
			roleID = string(RoleUser)
		}
	}
	if _, err := s.GetRole(ctx, roleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("角色不存在: %s", roleID)
		}
		return nil, err
	}

	if input.MaxActiveSessions < 0 {
		return nil, errors.New("最大同时在线设备数不能为负数")
	}
	expiresAt, err := NormalizeExpiry(input.ExpiresAt)
	if err != nil {
		return nil, err
	}

	hash, err := crypto.HashPassword(input.Password)
	if err != nil {
		return nil, err
	}

	legacyRole := RoleUser
	if roleID == string(RoleAdmin) {
		legacyRole = RoleAdmin
	}

	allowAll := true
	if roleID != string(RoleAdmin) && input.AllowAllLibraries != nil {
		allowAll = *input.AllowAllLibraries
	}
	libIDs := []string{}
	if !allowAll {
		libIDs = dedupeStrings(input.AllowedLibraryIDs)
	}

	canDel := roleID == string(RoleAdmin) || (input.CanDelete != nil && *input.CanDelete)
	canDelInt := 0
	if canDel {
		canDelInt = 1
	}
	allowAllInt := 0
	if allowAll {
		allowAllInt = 1
	}

	now := s.now().UTC().Format(time.RFC3339Nano)
	id := crypto.StableGUID("user", strings.ToLower(username))
	remark := strings.TrimSpace(input.Remark)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO users(
			id, username, password_hash, role, role_id, disabled, can_delete,
			allow_all_libraries, max_active_sessions, expires_at, remark,
			failed_attempts, token_version, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, 0, 1, ?, ?)
	`, id, username, hash, string(legacyRole), roleID, canDelInt,
		allowAllInt, input.MaxActiveSessions, expiresAt, remark,
		now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("insert user: %w", err)
	}

	for _, libID := range libIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO user_library_access(user_id, library_id, created_at) VALUES(?, ?, ?)`,
			id, libID, now,
		); err != nil {
			return nil, fmt.Errorf("grant library access: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetUser(ctx, id)
}

func (s *Service) UpdateUserAuthz(ctx context.Context, userID string, input UpdateUserAuthzInput) (*User, error) {
	cur, err := s.GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("用户不存在")
		}
		return nil, err
	}

	targetRoleID := cur.RoleID
	if input.RoleID != nil && strings.TrimSpace(*input.RoleID) != "" {
		targetRoleID = strings.TrimSpace(*input.RoleID)
	}
	if _, err := s.GetRole(ctx, targetRoleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("角色不存在: %s", targetRoleID)
		}
		return nil, err
	}

	targetCanDelete := cur.CanDelete
	if input.CanDelete != nil {
		targetCanDelete = *input.CanDelete
	}
	if targetRoleID == string(RoleAdmin) {
		targetCanDelete = true
	}

	targetAllowAll := cur.AllowAllLibraries
	if input.AllowAllLibraries != nil {
		targetAllowAll = *input.AllowAllLibraries
	}
	if targetRoleID == string(RoleAdmin) {
		targetAllowAll = true
	}

	targetLibs := cur.AllowedLibraryIDs
	if input.AllowedLibraryIDs != nil {
		targetLibs = dedupeStrings(*input.AllowedLibraryIDs)
	}
	if targetAllowAll {
		targetLibs = []string{}
	}

	targetMaxSessions := cur.MaxActiveSessions
	if input.MaxActiveSessions != nil {
		if *input.MaxActiveSessions < 0 {
			return nil, errors.New("最大同时在线设备数不能为负数")
		}
		targetMaxSessions = *input.MaxActiveSessions
	}

	targetExpiresAt := cur.ExpiresAt
	if input.ExpiresAt != nil {
		normExp, err := NormalizeExpiry(*input.ExpiresAt)
		if err != nil {
			return nil, err
		}
		targetExpiresAt = normExp
	}

	targetRemark := cur.Remark
	if input.Remark != nil {
		targetRemark = strings.TrimSpace(*input.Remark)
	}

	// Guardrail: cannot demote or immediately expire the last active super admin.
	if cur.IsAdmin() && !cur.Disabled {
		demoting := targetRoleID != string(RoleAdmin)
		expiringNow := false
		if t, has, pErr := ParseExpiry(targetExpiresAt); pErr == nil && has && !s.now().UTC().Before(t) {
			expiringNow = true
		}
		if demoting || expiringNow {
			otherAdmins, err := s.countEnabledAdminsExcluding(ctx, cur.ID)
			if err != nil {
				return nil, err
			}
			if otherAdmins == 0 {
				return nil, errors.New("至少需要保留一个可用的超级管理员账号")
			}
		}
	}

	legacyRole := RoleUser
	if targetRoleID == string(RoleAdmin) {
		legacyRole = RoleAdmin
	}
	canDelInt := 0
	if targetCanDelete {
		canDelInt = 1
	}
	allowAllInt := 0
	if targetAllowAll {
		allowAllInt = 1
	}
	now := s.now().UTC().Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET role = ?, role_id = ?, can_delete = ?, allow_all_libraries = ?, max_active_sessions = ?, expires_at = ?, remark = ?, updated_at = ?
		WHERE id = ?
	`, string(legacyRole), targetRoleID, canDelInt, allowAllInt, targetMaxSessions, targetExpiresAt, targetRemark, now, cur.ID); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id = ?`, cur.ID); err != nil {
		return nil, err
	}
	if !targetAllowAll {
		for _, libID := range targetLibs {
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO user_library_access(user_id, library_id, created_at) VALUES(?, ?, ?)`,
				cur.ID, libID, now,
			); err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	updated, err := s.GetUser(ctx, cur.ID)
	if err != nil {
		return nil, err
	}
	if !updated.AllowsAdminPortal() {
		_, _ = s.db.ExecContext(ctx, `UPDATE auth_tokens SET revoked = 1 WHERE user_id = ? AND token_kind = 'admin'`, updated.ID)
	}
	return updated, nil
}
