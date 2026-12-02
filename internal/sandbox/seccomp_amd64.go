//go:build linux && amd64

package sandbox

import "golang.org/x/sys/unix"

func blockedForkSyscalls() []uint32 {
	return []uint32{unix.SYS_FORK, unix.SYS_VFORK}
}
