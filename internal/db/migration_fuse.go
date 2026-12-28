package db

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// migrationFusePath returns the upgrade fuse marker co-located with the DB file.
func migrationFusePath(dbPath string) string {
	return filepath.Clean(dbPath) + ".migration-fuse.json"
}

// MigrationFuseRecord describes a rolled-back upgrade that must not be retried
// automatically by the same or an older target schema version (R-G15).
type MigrationFuseRecord struct {
	FromVersion int    `json:"from_version"`
	ToVersion   int    `json:"to_version"`
	FailedStep  string `json:"failed_step"`
	BackupPath  string `json:"backup_path,omitempty"`
	CreatedAt   string `json:"created_at"`
}

func readMigrationFuse(dbPath string) (*MigrationFuseRecord, error) {
	raw, err := os.ReadFile(migrationFusePath(dbPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec MigrationFuseRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func writeMigrationFuse(dbPath string, rec MigrationFuseRecord) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	p := migrationFusePath(dbPath)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func clearMigrationFuse(dbPath string) {
	_ = os.Remove(migrationFusePath(dbPath))
}
