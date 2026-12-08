//go:build unix

package mediautil

import "syscall"

// DiskFreeBytes returns available free bytes on the filesystem containing path.
func DiskFreeBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
