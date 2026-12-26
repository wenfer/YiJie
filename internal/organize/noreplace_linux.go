//go:build linux

package organize

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace atomically renames old to new without ever overwriting an existing file.
func renameNoReplace(old, new string) error {
	err := unix.Renameat2(unix.AT_FDCWD, old, unix.AT_FDCWD, new, unix.RENAME_NOREPLACE)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		// 内核不支持 RENAME_NOREPLACE 时回退硬链接+删除：link 对已有目标原子返回 EEXIST。
		if linkErr := os.Link(old, new); linkErr != nil {
			return linkErr
		}
		return os.Remove(old)
	}
	return err
}
