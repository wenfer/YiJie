package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var integrityCheckCounter atomic.Int64

// IntegrityCheckCount returns how many PRAGMA integrity_check verifications have run in this process.
func IntegrityCheckCount() int64 { return integrityCheckCounter.Load() }

// DefaultBackupTimeout bounds online VACUUM INTO backups and pre-upgrade verification (R-G15).
// Slow NAS/spinning-disk hosts need far more than the old hard-coded 30s window.
const DefaultBackupTimeout = 10 * time.Minute

// DB wraps *sql.DB with SQLite WAL configuration and migration helpers.
type DB struct {
	*sql.DB
	path          string
	lastMigration MigrationOutcome
	backupTimeout time.Duration
}

// MigrationSpec defines one SQL migration step.
type MigrationSpec struct {
	Version int
	Name    string
	SQL     string
}

// MigrationOutcome records pre-upgrade consistent backup and rollback state (FR-55 / DEC-07).
type MigrationOutcome struct {
	FromVersion          int    `json:"from_version"`
	ToVersion            int    `json:"to_version"`
	PreUpgradeBackupPath string `json:"pre_upgrade_backup_path,omitempty"`
	AppliedVersions      []int  `json:"applied_versions,omitempty"`
	RolledBack           bool   `json:"rolled_back"`
}

// BackupFileInfo describes a SQLite backup file stored in backupsDir.
type BackupFileInfo struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	SizeBytes   int64  `json:"size_bytes"`
	ModifiedAt  string `json:"modified_at"`
	Kind        string `json:"kind,omitempty"` // "sqlite" or "unified"
	IntegrityOK bool   `json:"integrity_ok"`
	Error       string `json:"error,omitempty"`
}

// Open opens the SQLite database at dbPath without external pre-upgrade backup dir.
func Open(dbPath string) (*DB, error) {
	return OpenWithBackupDir(dbPath, "")
}

// OpenWithBackupDir opens SQLite with WAL mode and runs pending migrations, creating an online consistent backup beforehand when backupDir is provided (FR-55).
func OpenWithBackupDir(dbPath, backupDir string) (*DB, error) {
	return OpenWithBackupTimeout(dbPath, backupDir, DefaultBackupTimeout)
}

// OpenWithBackupTimeout opens SQLite like OpenWithBackupDir with a configurable backup/verify timeout (R-G15).
func OpenWithBackupTimeout(dbPath, backupDir string, backupTimeout time.Duration) (*DB, error) {
	if _, err := ApplyPendingRestore(dbPath, backupDir); err != nil {
		return nil, fmt.Errorf("apply pending restore: %w", err)
	}
	d, err := openRaw(dbPath)
	if err != nil {
		return nil, err
	}
	if backupTimeout > 0 {
		d.backupTimeout = backupTimeout
	}
	if _, err := d.MigrateWithBackup(backupDir); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return d, nil
}

func openRaw(dbPath string) (*DB, error) {
	// R-M16: cache_size -8192 = 8 MiB per-connection private page cache.
	// The previous -32000 (31.25 MiB) with 16 connections implied up to
	// 500 MiB of page cache alone, breaching the 100 MB-class resident
	// budget for 1-2 GB NAS hosts.
	dsn := fmt.Sprintf("file:%s?_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=cache_size(-8192)&_pragma=temp_store(MEMORY)", dbPath)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	sqlDB.SetMaxOpenConns(16)
	// R-M16: cap idle connections so the warm cache footprint stays bounded
	// (4 idle × 8 MiB = 32 MiB instead of 8 × 8 MiB = 64 MiB).
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return &DB{DB: sqlDB, path: dbPath, backupTimeout: DefaultBackupTimeout}, nil
}

// Path returns the filesystem path of the SQLite database file.
func (d *DB) Path() string {
	return d.path
}

// CurrentSchemaVersion returns the highest migration version recorded in schema_migrations.
func CurrentSchemaVersion(ctx context.Context, q *sql.DB) (int, error) {
	var v int
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

// MaxEmbeddedSchemaVersion returns the highest SQL migration version embedded in this build.
func MaxEmbeddedSchemaVersion() (int, error) {
	specs, err := loadEmbeddedMigrations()
	if err != nil {
		return 0, err
	}
	if len(specs) == 0 {
		return 0, nil
	}
	return specs[len(specs)-1].Version, nil
}

// LastMigration returns metadata about the most recent migration check/run.
func (d *DB) LastMigration() MigrationOutcome {
	return d.lastMigration
}

// Migrate applies embedded SQL migrations without writing an extra backup directory.
func (d *DB) Migrate() error {
	_, err := d.MigrateWithBackup("")
	return err
}

// MigrateWithBackup applies embedded migrations, taking an online VACUUM INTO backup before modifying an existing schema (FR-55 / DEC-07).
func (d *DB) MigrateWithBackup(backupDir string) (MigrationOutcome, error) {
	specs, err := loadEmbeddedMigrations()
	if err != nil {
		return MigrationOutcome{}, err
	}
	return d.ApplyMigrations(specs, backupDir)
}

func loadEmbeddedMigrations() ([]MigrationSpec, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var list []MigrationSpec
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(e.Name(), "_", 2)
		v, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("invalid migration filename %s: %w", e.Name(), err)
		}
		raw, err := fs.ReadFile(migrationsFS, "migrations/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		list = append(list, MigrationSpec{Version: v, Name: e.Name(), SQL: string(raw)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	return list, nil
}

// ApplyMigrations runs pending migrations atomically; on existing DBs, pre-upgrade consistent backup failure aborts upgrade and SQL failure rolls back to the verified backup (FR-55).
func (d *DB) ApplyMigrations(specs []MigrationSpec, backupDir string) (MigrationOutcome, error) {
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return MigrationOutcome{}, fmt.Errorf("ensure schema_migrations: %w", err)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Version < specs[j].Version })

	appliedSet := make(map[int]bool)
	curVer := 0
	rows, err := d.Query(`SELECT version FROM schema_migrations ORDER BY version ASC`)
	if err != nil {
		return MigrationOutcome{}, fmt.Errorf("query schema_migrations: %w", err)
	}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err == nil {
			appliedSet[v] = true
			if v > curVer {
				curVer = v
			}
		}
	}
	_ = rows.Close()

	var pending []MigrationSpec
	targetVer := curVer
	for _, m := range specs {
		if !appliedSet[m.Version] {
			pending = append(pending, m)
			if m.Version > targetVer {
				targetVer = m.Version
			}
		}
	}

	outcome := MigrationOutcome{
		FromVersion: curVer,
		ToVersion:   targetVer,
	}
	if len(pending) == 0 {
		d.lastMigration = outcome
		return outcome, nil
	}

	// R-G15: refuse to re-run the same failing upgrade that already rolled back
	// once. Without this fuse a bad migration + restart:unless-stopped loops
	// backup -> verify -> migrate fail -> rollback -> exit -> restart forever.
	if fuse, fErr := readMigrationFuse(d.path); fErr == nil && fuse != nil && fuse.ToVersion >= targetVer {
		return outcome, fmt.Errorf("检测到升级熔断标记 %s（v%d→v%d，%s，%s）：上次迁移失败已回滚，拒绝自动重试以免重启循环；请按 docs/recovery-guide.md 排查后删除该标记或升级到修复版本",
			migrationFusePath(d.path), fuse.FromVersion, fuse.ToVersion, fuse.FailedStep, fuse.CreatedAt)
	}

	backupTimeout := d.backupTimeout
	if backupTimeout <= 0 {
		backupTimeout = DefaultBackupTimeout
	}

	// FR-55: create and verify an online consistent backup BEFORE mutating an existing schema; block upgrade if backup fails.
	if curVer > 0 && strings.TrimSpace(backupDir) != "" {
		if err := os.MkdirAll(backupDir, 0o750); err != nil {
			return outcome, fmt.Errorf("升级前创建备份目录失败（已阻止升级）: %w", err)
		}
		bakName := fmt.Sprintf("pre-upgrade-v%d-to-v%d-%s.db", curVer, targetVer, time.Now().UTC().Format("20060102T150405Z"))
		bakPath := filepath.Join(backupDir, bakName)
		ctx, cancel := context.WithTimeout(context.Background(), backupTimeout)
		bakErr := d.ConsistentBackup(ctx, bakPath)
		cancel()
		if bakErr != nil {
			return outcome, fmt.Errorf("升级前一致性备份失败（已阻止升级）: %w", bakErr)
		}
		vCtx, vCancel := context.WithTimeout(context.Background(), backupTimeout)
		vErr := VerifyBackupIntegrity(vCtx, bakPath)
		vCancel()
		if vErr != nil {
			return outcome, fmt.Errorf("升级前备份校验失败（已阻止升级）: %w", vErr)
		}
		outcome.PreUpgradeBackupPath = bakPath
	}

	ctx := context.Background()
	for _, m := range pending {
		conn, err := d.Conn(ctx)
		if err != nil {
			d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
			return outcome, fmt.Errorf("acquire conn for migration %d: %w", m.Version, err)
		}
		disableFK := strings.Contains(strings.ToUpper(m.SQL), "PRAGMA FOREIGN_KEYS = OFF") || strings.Contains(strings.ToUpper(m.SQL), "PRAGMA FOREIGN_KEYS=OFF")
		if disableFK {
			if _, fkErr := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); fkErr != nil {
				_ = conn.Close()
				d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
				return outcome, fmt.Errorf("disable foreign_keys for migration %d: %w", m.Version, fkErr)
			}
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			if disableFK {
				_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
			}
			_ = conn.Close()
			d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
			return outcome, fmt.Errorf("begin migration %d: %w", m.Version, err)
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			_ = tx.Rollback()
			if disableFK {
				_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
			}
			_ = conn.Close()
			d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
			return outcome, fmt.Errorf("exec migration %s: %w", m.Name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`, m.Version, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			_ = tx.Rollback()
			if disableFK {
				_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
			}
			_ = conn.Close()
			d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
			return outcome, fmt.Errorf("record migration %d: %w", m.Version, err)
		}
		if err := tx.Commit(); err != nil {
			if disableFK {
				_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
			}
			_ = conn.Close()
			d.tryRollbackToPreBackup(&outcome, fmt.Sprintf("migration %d", m.Version))
			return outcome, fmt.Errorf("commit migration %d: %w", m.Version, err)
		}
		if disableFK {
			_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
		}
		_ = conn.Close()
		outcome.AppliedVersions = append(outcome.AppliedVersions, m.Version)
	}

	d.lastMigration = outcome
	clearMigrationFuse(d.path)
	return outcome, nil
}

func (d *DB) tryRollbackToPreBackup(outcome *MigrationOutcome, failedStep string) {
	if outcome.PreUpgradeBackupPath == "" {
		return
	}
	_ = d.DB.Close()
	rollbackErr := RestoreFromBackup(context.Background(), outcome.PreUpgradeBackupPath, d.path)
	if rollbackErr == nil {
		outcome.RolledBack = true
	}
	// R-G15: persist a fuse marker so a restart:unless-stopped container does
	// not re-run the same failing upgrade (and re-trigger backup/rollback) forever.
	rec := MigrationFuseRecord{
		FromVersion: outcome.FromVersion,
		ToVersion:   outcome.ToVersion,
		FailedStep:  failedStep,
		BackupPath:  outcome.PreUpgradeBackupPath,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if rollbackErr != nil {
		rec.FailedStep = failedStep + " (rollback error: " + rollbackErr.Error() + ")"
	}
	_ = writeMigrationFuse(d.path, rec)
}

// ConsistentBackup writes a consistent online SQLite backup using VACUUM INTO (DEC-07 / FR-55).
func (d *DB) ConsistentBackup(ctx context.Context, destPath string) error {
	clean := filepath.Clean(destPath)
	// SQLite VACUUM INTO takes a string literal; escape single quotes.
	escaped := strings.ReplaceAll(clean, "'", "''")
	if _, err := d.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("vacuum into %s: %w", clean, err)
	}
	return nil
}

// IntegrityCheck verifies the SQLite database passes PRAGMA integrity_check.
func (d *DB) IntegrityCheck(ctx context.Context) error {
	integrityCheckCounter.Add(1)
	var res string
	if err := d.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return err
	}
	if strings.ToLower(res) != "ok" {
		return fmt.Errorf("integrity_check failed: %s", res)
	}
	return nil
}

// VerifyBackupIntegrity opens a backup SQLite file read-only without running migrations and checks PRAGMA integrity_check.
func VerifyBackupIntegrity(ctx context.Context, backupPath string) error {
	clean := filepath.Clean(backupPath)
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("stat backup %s: %w", clean, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return fmt.Errorf("invalid backup file %s", clean)
	}
	integrityCheckCounter.Add(1)
	sqlDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro", clean))
	if err != nil {
		return fmt.Errorf("open backup %s: %w", clean, err)
	}
	defer sqlDB.Close()

	var res string
	if err := sqlDB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return fmt.Errorf("backup integrity_check failed: %w", err)
	}
	if strings.ToLower(res) != "ok" {
		return fmt.Errorf("backup integrity_check failed: %s", res)
	}
	return nil
}

// RestoreFromBackup verifies backup integrity and atomically replaces targetDBPath cleanly removing stale WAL/SHM sidecars (FR-55 / DEC-07).
func RestoreFromBackup(ctx context.Context, backupPath, targetDBPath string) error {
	return restoreFromBackup(ctx, backupPath, targetDBPath, false)
}

func restoreFromBackup(ctx context.Context, backupPath, targetDBPath string, skipIntegrityCheck bool) error {
	if !skipIntegrityCheck {
		if err := VerifyBackupIntegrity(ctx, backupPath); err != nil {
			return err
		}
	}
	cleanBak := filepath.Clean(backupPath)
	cleanTarget := filepath.Clean(targetDBPath)
	tmpTarget := cleanTarget + ".restore.tmp"

	src, err := os.Open(cleanBak)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(tmpTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpTarget)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpTarget)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpTarget)
		return err
	}
	_ = os.Remove(cleanTarget + "-wal")
	_ = os.Remove(cleanTarget + "-shm")
	if err := os.Rename(tmpTarget, cleanTarget); err != nil {
		_ = os.Remove(tmpTarget)
		return err
	}
	return nil
}

const pendingRestoreMarker = ".pending-restore"

// SchedulePendingRestore validates a backup inside backupDir and marks it for automatic atomic swap on next startup.
func SchedulePendingRestore(backupDir, backupName string) error {
	return SchedulePendingRestoreWithDigest(backupDir, backupName, "", false)
}

// SchedulePendingRestoreWithDigest schedules a staged .db snapshot for restart swap. When
// skipIntegrityCheck is true (caller already ran PRAGMA integrity_check and bound result via SHA-256),
// startup verifies the SHA-256 digest instead of re-running full integrity_check passes.
func SchedulePendingRestoreWithDigest(backupDir, backupName, sha256Hex string, skipIntegrityCheck bool) error {
	if strings.TrimSpace(backupDir) == "" {
		return fmt.Errorf("备份目录未配置")
	}
	name := filepath.Base(strings.TrimSpace(backupName))
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(strings.ToLower(name), ".db") {
		return fmt.Errorf("无效的备份文件名: %q", backupName)
	}
	fullPath := filepath.Join(backupDir, name)
	digest := strings.ToLower(strings.TrimSpace(sha256Hex))
	if skipIntegrityCheck {
		if digest == "" {
			return fmt.Errorf("跳过完整性检查时必须提供 SHA-256 摘要")
		}
		got, _, err := sha256AndSize(fullPath)
		if err != nil || got != digest {
			return fmt.Errorf("暂存备份 SHA-256 校验失败")
		}
	} else if err := VerifyBackupIntegrity(context.Background(), fullPath); err != nil {
		return fmt.Errorf("备份完整性校验失败: %w", err)
	}
	if digest == "" {
		d, _, hErr := sha256AndSize(fullPath)
		if hErr == nil {
			digest = d
		}
	}
	if digest != "" {
		_ = writePendingRestoreVerifySidecar(backupDir, name, digest)
	}
	markerPath := filepath.Join(backupDir, pendingRestoreMarker)
	tmpMarker := markerPath + ".tmp"
	if err := os.WriteFile(tmpMarker, []byte(name+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入恢复标记失败: %w", err)
	}
	if err := os.Rename(tmpMarker, markerPath); err != nil {
		_ = os.Remove(tmpMarker)
		return fmt.Errorf("提交恢复标记失败: %w", err)
	}
	return nil
}

// ApplyPendingRestore swaps in a scheduled backup database before opening SQLite on startup.
func ApplyPendingRestore(dbPath, backupDir string) (string, error) {
	if strings.TrimSpace(backupDir) == "" {
		return "", nil
	}
	markerPath := filepath.Join(backupDir, pendingRestoreMarker)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	name := filepath.Base(strings.TrimSpace(string(raw)))
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(strings.ToLower(name), ".db") {
		_ = os.Remove(markerPath)
		return "", fmt.Errorf("无效的待恢复备份文件名: %q", name)
	}
	stagedPath := filepath.Join(backupDir, name)
	ctx := context.Background()
	verifiedByDigest := false
	if expDigest := readPendingRestoreVerifyDigest(backupDir, name); expDigest != "" {
		gotDigest, _, sErr := sha256AndSize(stagedPath)
		if sErr == nil && strings.EqualFold(gotDigest, expDigest) {
			verifiedByDigest = true
		}
	}
	if !verifiedByDigest {
		if err := VerifyBackupIntegrity(ctx, stagedPath); err != nil {
			return "", err
		}
	}
	// R-G15: pre-swap safety snapshot must be a consistent online snapshot, not a
	// raw copy (WAL not checkpointed => inconsistent). Failure aborts restore.
	if _, statErr := os.Stat(dbPath); statErr == nil {
		ts := time.Now().UTC().Format("20060102-150405")
		preSwapPath := filepath.Join(backupDir, "pre-swap-"+ts+".db")
		pCtx, pCancel := context.WithTimeout(context.Background(), DefaultBackupTimeout)
		pErr := consistentBackupFile(pCtx, dbPath, preSwapPath)
		pCancel()
		if pErr != nil {
			return "", fmt.Errorf("恢复前在线快照失败（已中止恢复）: %w", pErr)
		}
		_ = os.Chmod(preSwapPath, 0o600)
	}
	// Already verified integrity once above (or bound by SHA-256 receipt): skip second integrity_check.
	if err := restoreFromBackup(ctx, stagedPath, dbPath, true); err != nil {
		return "", err
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if _, sErr := os.Stat(filepath.Join(backupDir, base+".bundle.json")); sErr == nil {
		_ = writePostRestoreConfigMarker(backupDir, base)
	}
	_ = os.Remove(markerPath)
	_ = os.Remove(filepath.Join(backupDir, pendingRestoreVerifySidecar))
	return stagedPath, nil
}

// consistentBackupFile snapshots an arbitrary (not currently opened) SQLite DB
// file using online VACUUM INTO so WAL content is included consistently (R-G15).
func consistentBackupFile(ctx context.Context, srcPath, destPath string) error {
	cleanSrc := filepath.Clean(srcPath)
	cleanDst := filepath.Clean(destPath)
	_ = os.Remove(cleanDst)
	sqlDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(15000)", cleanSrc))
	if err != nil {
		return fmt.Errorf("open source sqlite %s: %w", cleanSrc, err)
	}
	defer sqlDB.Close()
	escaped := strings.ReplaceAll(cleanDst, "'", "''")
	if _, err := sqlDB.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("vacuum into %s: %w", cleanDst, err)
	}
	return nil
}

func copyFileSync(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

// ListBackups enumerates SQLite (.db) and unified (.tar.gz) backups inside backupDir sorted newest first.
func ListBackups(ctx context.Context, backupDir string, verify bool) ([]BackupFileInfo, error) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BackupFileInfo{}, nil
		}
		return nil, err
	}
	out := make([]BackupFileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		isDB := strings.HasSuffix(lower, ".db")
		isTarGZ := strings.HasSuffix(lower, ".tar.gz")
		if !isDB && !isTarGZ {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(backupDir, e.Name())
		item := BackupFileInfo{
			Name:       e.Name(),
			Path:       p,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
			Kind:       "sqlite",
		}
		if isTarGZ {
			item.Kind = "unified"
			if verify {
				if gzErr := checkGzipHeader(p, info.Size()); gzErr != nil {
					item.Error = gzErr.Error()
				} else {
					item.IntegrityOK = true
				}
			}
		} else if verify {
			if vErr := VerifyBackupIntegrity(ctx, p); vErr != nil {
				item.Error = vErr.Error()
			} else {
				item.IntegrityOK = true
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModifiedAt != out[j].ModifiedAt {
			return out[i].ModifiedAt > out[j].ModifiedAt
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}
