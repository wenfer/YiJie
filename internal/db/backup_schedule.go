package db

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultScheduledBackupInterval is the default cadence for automatic online backups (R-G15).
	DefaultScheduledBackupInterval = 24 * time.Hour
	// DefaultScheduledBackupRetention keeps the newest N scheduled backups per directory.
	DefaultScheduledBackupRetention = 7
	scheduledBackupPrefix           = "scheduled-backup-"
)

// ScheduledBackupOptions configures RunScheduledBackupIfDue.
type ScheduledBackupOptions struct {
	BackupDir string
	// ExportDir optionally mirrors the newest scheduled backup to a second volume/path
	// (异盘导出) so host/disk loss of the main data volume can be survived (R-G15).
	ExportDir string
	Retention int
	Interval  time.Duration
	Timeout   time.Duration
	Now       func() time.Time
}

func listScheduledBackups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	type item struct {
		name string
		mod  time.Time
	}
	var list []item
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if !strings.HasPrefix(lower, scheduledBackupPrefix) || !strings.HasSuffix(lower, ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, item{name: e.Name(), mod: info.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].mod.Equal(list[j].mod) {
			return list[i].mod.After(list[j].mod)
		}
		return list[i].name > list[j].name
	})
	out := make([]string, 0, len(list))
	for _, it := range list {
		out = append(out, it.name)
	}
	return out, nil
}

// pruneScheduledBackups removes scheduled-backup-*.db beyond keep in dir.
func pruneScheduledBackups(dir string, keep int) (int, error) {
	if keep < 1 {
		keep = 1
	}
	names, err := listScheduledBackups(dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for i := keep; i < len(names); i++ {
		if err := os.Remove(filepath.Join(dir, names[i])); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// RunScheduledBackupIfDue performs an online scheduled backup when the newest
// scheduled-backup-*.db in BackupDir is older than Interval (or none exists).
// It verifies integrity, applies Retention, and optionally mirrors to ExportDir.
// Returns the new backup path, or "" when not due.
func RunScheduledBackupIfDue(ctx context.Context, d *DB, opts ScheduledBackupOptions) (string, error) {
	if d == nil || strings.TrimSpace(opts.BackupDir) == "" || opts.Interval <= 0 {
		return "", nil
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()
	existing, err := listScheduledBackups(opts.BackupDir)
	if err != nil {
		return "", err
	}
	if len(existing) > 0 {
		if info, sErr := os.Stat(filepath.Join(opts.BackupDir, existing[0])); sErr == nil {
			if now.Sub(info.ModTime()) < opts.Interval {
				return "", nil
			}
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultBackupTimeout
	}
	if err := os.MkdirAll(opts.BackupDir, 0o750); err != nil {
		return "", err
	}
	name := scheduledBackupPrefix + now.Format("20060102-150405") + ".db"
	dest := filepath.Join(opts.BackupDir, name)
	if _, sErr := os.Stat(dest); sErr == nil {
		// Same-second rerun: avoid VACUUM INTO overwriting an existing file.
		name = scheduledBackupPrefix + now.Format("20060102-150405") + fmt.Sprintf("-%d.db", now.Nanosecond())
		dest = filepath.Join(opts.BackupDir, name)
	}
	bCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := d.ConsistentBackup(bCtx, dest); err != nil {
		return "", fmt.Errorf("定时在线备份失败: %w", err)
	}
	_ = os.Chmod(dest, 0o600)
	vCtx, vCancel := context.WithTimeout(ctx, timeout)
	defer vCancel()
	if err := VerifyBackupIntegrity(vCtx, dest); err != nil {
		_ = os.Remove(dest)
		return "", fmt.Errorf("定时备份完整性校验失败: %w", err)
	}
	keep := opts.Retention
	if keep <= 0 {
		keep = DefaultScheduledBackupRetention
	}
	_, _ = pruneScheduledBackups(opts.BackupDir, keep)

	if exp := strings.TrimSpace(opts.ExportDir); exp != "" {
		if err := mirrorBackupToExportDir(dest, exp, name, keep); err != nil {
			return dest, fmt.Errorf("定时备份异盘导出失败（本机备份已保留）: %w", err)
		}
	}
	return dest, nil
}

func mirrorBackupToExportDir(srcPath, exportDir, name string, keep int) error {
	if err := os.MkdirAll(exportDir, 0o750); err != nil {
		return err
	}
	dst := filepath.Join(exportDir, name)
	tmp := dst + ".tmp"
	if err := copyFileSync(srcPath, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_, err := pruneScheduledBackups(exportDir, keep)
	return err
}
