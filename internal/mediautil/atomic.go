package mediautil

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to path via a unique hidden temp file in the same
// directory (os.CreateTemp), applies perm, optionally fsyncs the file and parent
// directory, and atomically renames over path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode, syncFile, syncDir bool) error {
	dir := filepath.Dir(path)
	tmpFile, err := os.CreateTemp(dir, ".yijie-atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if syncFile {
		if err := tmpFile.Sync(); err != nil {
			_ = tmpFile.Close()
			return err
		}
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	if syncDir {
		if df, err := os.Open(dir); err == nil {
			_ = df.Sync()
			_ = df.Close()
		}
	}
	return nil
}
