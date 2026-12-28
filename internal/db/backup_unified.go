package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultUnifiedBackupRetention keeps the newest N managed unified .tar.gz exports in backups_dir.
	DefaultUnifiedBackupRetention = 10
	// DefaultMaxUnifiedTarEntries bounds tar header count (including dirs) during unified archive extraction.
	DefaultMaxUnifiedTarEntries = 32
	// DefaultMaxUnifiedExtractedBytes bounds cumulative bytes extracted to disk from a unified archive (20 GiB).
	DefaultMaxUnifiedExtractedBytes int64 = 20 << 30
	// DefaultMaxUnifiedGzipTrailerBytes bounds trailing bytes drained after tar EOF to validate gzip CRC/ISIZE.
	DefaultMaxUnifiedGzipTrailerBytes int64 = 1 << 20
	pendingRestoreVerifySidecar             = ".pending-restore-verify.json"
	postRestoreConfigMarker                 = ".pending-post-restore.json"
)

func sha256AndSize(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256*1024)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// FileSHA256Hex streams a file's SHA-256 without loading it into memory.
func FileSHA256Hex(path string) (string, int64, error) { return sha256AndSize(path) }

func checkGzipHeader(path string, size int64) error {
	if size <= 0 {
		return errors.New("空文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [2]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != 0x1f || hdr[1] != 0x8b {
		return errors.New("非 gzip 归档文件")
	}
	return nil
}

func writePrivateFileAtomicSync(path string, raw []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writePendingRestoreVerifySidecar(backupDir, name, digest string) error {
	raw, err := json.Marshal(map[string]string{"name": name, "sha256": digest})
	if err != nil {
		return err
	}
	return writePrivateFileAtomicSync(filepath.Join(backupDir, pendingRestoreVerifySidecar), raw)
}

func readPendingRestoreVerifyDigest(backupDir, name string) string {
	raw, err := os.ReadFile(filepath.Join(backupDir, pendingRestoreVerifySidecar))
	if err != nil {
		return ""
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil || m["name"] != name {
		return ""
	}
	return strings.TrimSpace(m["sha256"])
}

func writePostRestoreConfigMarker(backupDir, base string) error {
	raw, err := json.Marshal(map[string]string{"base": base})
	if err != nil {
		return err
	}
	return writePrivateFileAtomicSync(filepath.Join(backupDir, postRestoreConfigMarker), raw)
}

func validRestoreBase(base string) bool {
	return base != "" && base != "." && base != ".." && filepath.Base(base) == base &&
		!strings.ContainsAny(base, "/\\") && strings.Contains(base, "..") == false
}

// PendingPostRestoreBase returns the staged restore base name when a DB swap completed and left
// deferred config/refill sidecars to apply once after restart.
func PendingPostRestoreBase(backupDir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(backupDir, postRestoreConfigMarker))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil || !validRestoreBase(m["base"]) {
		return "", errors.New("无效的延后恢复标记")
	}
	return m["base"], nil
}

// PostRestoreSidecarPaths returns the bundle and import-options sidecar file paths for a staged restore base.
func PostRestoreSidecarPaths(backupDir, base string) (bundlePath, optsPath string) {
	return filepath.Join(backupDir, base+".bundle.json"), filepath.Join(backupDir, base+".opts.json")
}

// ClearPendingPostRestore removes the post-restore marker and its sensitive sidecars after application.
func ClearPendingPostRestore(backupDir, base string) {
	bp, op := PostRestoreSidecarPaths(backupDir, base)
	_ = os.Remove(bp)
	_ = os.Remove(op)
	_ = os.Remove(filepath.Join(backupDir, postRestoreConfigMarker))
}

// PruneUnifiedBackups keeps only the newest `keep` managed yijie-unified-*.tar.gz archives in backupDir.
// Other .db backups or non-managed archives are never touched.
func PruneUnifiedBackups(backupDir string, keep int) (int, error) {
	if keep < 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	type uf struct {
		name string
		mod  time.Time
	}
	var list []uf
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if !strings.HasPrefix(lower, "yijie-unified-") || !strings.HasSuffix(lower, ".tar.gz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, uf{name: e.Name(), mod: info.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].mod.Equal(list[j].mod) {
			return list[i].mod.After(list[j].mod)
		}
		return list[i].name > list[j].name
	})
	removed := 0
	for i := keep; i < len(list); i++ {
		if err := os.Remove(filepath.Join(backupDir, list[i].name)); err != nil && !os.IsNotExist(err) {
			return removed, fmt.Errorf("清理过期统一备份 %s 失败: %w", list[i].name, err)
		}
		removed++
	}
	return removed, nil
}
