//go:build linux && arm64

package sandbox

// arm64 Linux omits legacy fork/vfork syscalls and routes process creation exclusively through clone/clone3.
func blockedForkSyscalls() []uint32 {
	return nil
}
