//go:build unix && !linux

package organize

import "os"

// renameNoReplace 在非 Linux 平台上通过原子硬链接创建（已有目标即失败）实现不覆盖改名。
func renameNoReplace(old, new string) error {
	if err := os.Link(old, new); err != nil {
		return err
	}
	return os.Remove(old)
}
