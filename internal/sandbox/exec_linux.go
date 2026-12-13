//go:build linux

package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	auditArchX86_64  uint32 = 0xc000003e
	auditArchAArch64 uint32 = 0xc00000b7

	seccompRetKillProcess uint32 = 0x80000000
	seccompRetErrno       uint32 = 0x00050000
	seccompRetAllow       uint32 = 0x7fff0000
)

// Policy defines the per-plugin OS sandbox parameters enforced by `yijie sandbox-exec`.
type Policy struct {
	PluginID       string   `json:"plugin_id"`
	WorkDir        string   `json:"work_dir"`
	DataDir        string   `json:"data_dir"`
	SockDir        string   `json:"sock_dir"`
	ReadDirs       []string `json:"read_dirs,omitempty"`
	WriteDirs      []string `json:"write_dirs,omitempty"`
	EnableNetNS    bool     `json:"enable_netns"`
	EnableLandlock bool     `json:"enable_landlock"`
	EnableSeccomp  bool     `json:"enable_seccomp"`
	MaxOpenFiles   uint64   `json:"max_open_files,omitempty"`
	MaxMemBytes    uint64   `json:"max_mem_bytes,omitempty"`
	MaxCPUMilli    uint32   `json:"max_cpu_milli,omitempty"`
	MaxPids        int      `json:"max_pids,omitempty"`
	Env            []string `json:"env,omitempty"`
}

// BuildSandboxedCmd wraps targetBin behind `<yijieBin> sandbox-exec --policy <policyFile> -- <targetBin> [args...]`.
// Note: CLONE_NEWUSER|CLONE_NEWNET must be passed via SysProcAttr.Cloneflags so the kernel applies namespaces
// inside fork before Go spawns OS threads in the helper process.
func BuildSandboxedCmd(yijieBin, policyPath, targetBin string, targetArgs []string, pol Policy) (*exec.Cmd, error) {
	data, err := json.MarshalIndent(pol, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(policyPath, data, 0o600); err != nil {
		return nil, err
	}

	args := append([]string{"sandbox-exec", "--policy", policyPath, "--", targetBin}, targetArgs...)
	cmd := exec.Command(yijieBin, args...)
	cmd.Dir = pol.WorkDir
	cmd.Env = pol.Env

	sysAttr := &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	if pol.EnableNetNS {
		sysAttr.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET
		sysAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}}
		sysAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
	}
	cmd.SysProcAttr = sysAttr
	return cmd, nil
}

// ApplyAndExec applies pdeathsig, no_new_privs, cgroup/prlimit, Landlock, and seccomp-bpf,
// then replaces the current process via execve(targetArgs[0], ...).
func ApplyAndExec(policyPath string, targetArgs []string) error {
	if len(targetArgs) == 0 {
		return errors.New("sandbox-exec: missing target binary")
	}
	raw, err := os.ReadFile(policyPath)
	if err != nil {
		return fmt.Errorf("read sandbox policy: %w", err)
	}
	var pol Policy
	if err := json.Unmarshal(raw, &pol); err != nil {
		return fmt.Errorf("parse sandbox policy: %w", err)
	}
	targetBin := targetArgs[0]

	// 1. Process isolation: die with parent & prevent privilege escalation.
	_ = unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0)
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("PR_SET_NO_NEW_PRIVS failed: %w", err)
	}

	// Bring up loopback inside isolated network namespace (only lo exists; no host/WAN routes).
	if pol.EnableNetNS {
		_ = bringUpLoopback()
	}

	// 2. Resource limits: cgroup v2 when delegated + prlimit enforcement.
	applyResourceLimits(pol)

	// 3. Filesystem isolation: Landlock ruleset (stays active across execve).
	if pol.EnableLandlock {
		if err := applyLandlock(pol, targetBin); err != nil {
			return fmt.Errorf("landlock restrict failed: %w", err)
		}
	}

	// 4. Syscall filter: seccomp-bpf (stays active across execve).
	if pol.EnableSeccomp {
		if err := applySeccomp(); err != nil {
			return fmt.Errorf("seccomp restrict failed: %w", err)
		}
	}

	env := pol.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	return unix.Exec(targetBin, targetArgs, env)
}

func bringUpLoopback() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifreq := make([]byte, 40)
	copy(ifreq, "lo")
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&ifreq[0]))); errno != 0 {
		return errno
	}
	flags := *(*uint16)(unsafe.Pointer(&ifreq[16]))
	flags |= unix.IFF_UP | unix.IFF_LOOPBACK | unix.IFF_RUNNING
	*(*uint16)(unsafe.Pointer(&ifreq[16])) = flags
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifreq[0]))); errno != 0 {
		return errno
	}
	return nil
}

func applyResourceLimits(pol Policy) {
	maxFiles := pol.MaxOpenFiles
	if maxFiles == 0 {
		maxFiles = 256
	}
	_ = unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: maxFiles, Max: maxFiles})

	if pol.MaxMemBytes > 0 {
		// Linux >= 4.7 counts private anonymous mmap reservations (Go heap arena + glibc thread stacks) against RLIMIT_DATA.
		// Keep at least 512 MiB so Go/CGO plugins are not aborted on pthread_create while still blocking multi-GB allocations.
		dataLimit := pol.MaxMemBytes
		const minGo64VirtualData = 512 * 1024 * 1024
		if dataLimit < minGo64VirtualData {
			dataLimit = minGo64VirtualData
		}
		_ = unix.Setrlimit(unix.RLIMIT_DATA, &unix.Rlimit{Cur: dataLimit, Max: dataLimit})
		// Go 64-bit runtime reserves PROT_NONE virtual pageAlloc summary at boot; allow >= 4GiB on 64-bit hosts
		// (including ARM64 16KB/64KB page kernels) while still blocking multi-GB mmap exhaustion bombs.
		asLimit := pol.MaxMemBytes
		const minGo64VirtualAS = 4 * 1024 * 1024 * 1024
		if asLimit < minGo64VirtualAS {
			asLimit = minGo64VirtualAS
		}
		_ = unix.Setrlimit(unix.RLIMIT_AS, &unix.Rlimit{Cur: asLimit, Max: asLimit})
	}
	_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0})

	// Best-effort cgroup v2 attachment only when subtree controllers (pids/memory) are actually delegated.
	if probeCgroupV2Writable() {
		raw, err := os.ReadFile("/proc/self/cgroup")
		if err == nil {
			rel := ""
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				parts := strings.SplitN(line, ":", 3)
				if len(parts) == 3 && parts[0] == "0" {
					rel = strings.TrimPrefix(parts[2], "/")
					break
				}
			}
			cgDir := filepath.Join("/sys/fs/cgroup", rel, fmt.Sprintf("yijie-plugin-%s-%d", pol.PluginID, os.Getpid()))
			if os.Mkdir(cgDir, 0o755) == nil {
				if pol.MaxMemBytes > 0 {
					_ = os.WriteFile(filepath.Join(cgDir, "memory.max"), []byte(fmt.Sprintf("%d", pol.MaxMemBytes)), 0o644)
				}
				if pol.MaxCPUMilli > 0 {
					// cgroup v2 cpu.max: "<quota_us> <period_us>"; 1000 milli-cores = 100000us / 100000us.
					quotaUS := uint64(pol.MaxCPUMilli) * 100
					_ = os.WriteFile(filepath.Join(cgDir, "cpu.max"), []byte(fmt.Sprintf("%d 100000", quotaUS)), 0o644)
				}
				if pol.MaxPids > 0 {
					_ = os.WriteFile(filepath.Join(cgDir, "pids.max"), []byte(fmt.Sprintf("%d", pol.MaxPids)), 0o644)
				}
				_ = os.WriteFile(filepath.Join(cgDir, "cgroup.procs"), []byte(fmt.Sprintf("%d", os.Getpid())), 0o644)
			}
		}
	}
}

func applyLandlock(pol Policy, targetBin string) error {
	abi, err := probeLandlockABI()
	if err != nil || abi < 1 {
		return fmt.Errorf("landlock unavailable: %w", err)
	}

	const (
		fsExecute    = uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE)
		fsWriteFile  = uint64(unix.LANDLOCK_ACCESS_FS_WRITE_FILE)
		fsReadFile   = uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE)
		fsReadDir    = uint64(unix.LANDLOCK_ACCESS_FS_READ_DIR)
		fsRemoveDir  = uint64(unix.LANDLOCK_ACCESS_FS_REMOVE_DIR)
		fsRemoveFile = uint64(unix.LANDLOCK_ACCESS_FS_REMOVE_FILE)
		fsMakeChar   = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_CHAR)
		fsMakeDir    = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_DIR)
		fsMakeReg    = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_REG)
		fsMakeSock   = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_SOCK)
		fsMakeFifo   = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_FIFO)
		fsMakeBlock  = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK)
		fsMakeSym    = uint64(unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	)
	handled := fsExecute | fsWriteFile | fsReadFile | fsReadDir | fsRemoveDir | fsRemoveFile |
		fsMakeChar | fsMakeDir | fsMakeReg | fsMakeSock | fsMakeFifo | fsMakeBlock | fsMakeSym
	if abi >= 2 {
		handled |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handled |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}

	attr := unix.LandlockRulesetAttr{Handled_access_fs: handled}
	rfd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return errno
	}
	rulesetFD := int(rfd)
	defer unix.Close(rulesetFD)

	roAccess := fsExecute | fsReadFile | fsReadDir
	rwAccess := handled &^ (fsMakeChar | fsMakeBlock)

	addPathRule := func(path string, access uint64) error {
		path = filepath.Clean(path)
		if path == "" || path == "/" {
			return nil // NEVER grant root '/' inside sandbox!
		}
		fd, oErr := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if oErr != nil {
			if os.IsNotExist(oErr) {
				return nil
			}
			return oErr
		}
		defer unix.Close(fd)

		st := unix.Stat_t{}
		if unix.Fstat(fd, &st) == nil && (st.Mode&unix.S_IFMT) != unix.S_IFDIR {
			// For regular files (e.g., /etc/ld.so.cache, /dev/null), restrict to file-safe flags.
			access &= (fsExecute | fsReadFile | fsWriteFile | unix.LANDLOCK_ACCESS_FS_TRUNCATE)
		}
		pb := unix.LandlockPathBeneathAttr{
			Allowed_access: access,
			Parent_fd:      int32(fd),
		}
		_, _, aErrno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(rulesetFD), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&pb)), 0, 0, 0)
		if aErrno != 0 {
			return fmt.Errorf("landlock add rule %s: %w", path, aErrno)
		}
		return nil
	}

	// Minimal Linux system runtime paths needed to exec ELF binaries and verify TLS certs.
	roPaths := []string{
		"/usr", "/lib", "/lib64", "/bin",
		"/etc/ssl", "/etc/ca-certificates", "/etc/ld.so.cache", "/etc/hosts", "/etc/resolv.conf",
		"/proc/self",
		targetBin,
	}
	roPaths = append(roPaths, pol.ReadDirs...)
	for _, p := range roPaths {
		if err := addPathRule(p, roAccess); err != nil {
			return err
		}
	}

	rwPaths := []string{pol.WorkDir, pol.DataDir, pol.SockDir, "/dev/null", "/dev/urandom"}
	rwPaths = append(rwPaths, pol.WriteDirs...)
	for _, p := range rwPaths {
		if err := addPathRule(p, rwAccess); err != nil {
			return err
		}
	}

	_, _, rErrno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rulesetFD), 0, 0)
	if rErrno != 0 {
		return rErrno
	}
	return nil
}

func applySeccomp() error {
	var expectedArch uint32
	switch runtime.GOARCH {
	case "amd64":
		expectedArch = auditArchX86_64
	case "arm64":
		expectedArch = auditArchAArch64
	default:
		return fmt.Errorf("unsupported arch %s for seccomp", runtime.GOARCH)
	}

	blocked := []uint32{
		unix.SYS_PTRACE,
		unix.SYS_PROCESS_VM_READV,
		unix.SYS_PROCESS_VM_WRITEV,
		unix.SYS_MOUNT,
		unix.SYS_UMOUNT2,
		unix.SYS_PIVOT_ROOT,
		unix.SYS_KEXEC_LOAD,
		unix.SYS_KEXEC_FILE_LOAD,
		unix.SYS_BPF,
		unix.SYS_INIT_MODULE,
		unix.SYS_FINIT_MODULE,
		unix.SYS_DELETE_MODULE,
		unix.SYS_REBOOT,
		unix.SYS_SWAPON,
		unix.SYS_SWAPOFF,
		unix.SYS_SETTIMEOFDAY,
		unix.SYS_ADJTIMEX,
		unix.SYS_UNSHARE,
		unix.SYS_SETNS,
		unix.SYS_OPEN_BY_HANDLE_AT,
		unix.SYS_NAME_TO_HANDLE_AT,
		unix.SYS_USERFAULTFD,
		unix.SYS_PERF_EVENT_OPEN,
		unix.SYS_KEYCTL,
		unix.SYS_ADD_KEY,
		unix.SYS_REQUEST_KEY,
		unix.SYS_IO_URING_SETUP,
	}
	blocked = append(blocked, blockedForkSyscalls()...)

	// BPF program layout:
	// 0..2: verify native arch -> kill on mismatch
	// 3: ld syscall nr
	// 4: jeq SYS_CLONE3 -> ret ENOSYS (forces fallback to SYS_CLONE so clone(CLONE_THREAD) guard applies)
	// 6: jeq SYS_CLONE -> check arg0 has CLONE_THREAD (0x10000); block non-thread forks with EPERM
	// blocked list -> ret EPERM
	// fallthrough -> ret ALLOW
	const (
		bpfLD  = 0x00
		bpfW   = 0x00
		bpfABS = 0x20
		bpfJMP = 0x05
		bpfJEQ = 0x10
		bpfJSET = 0x40
		bpfK   = 0x00
		bpfRET = 0x06

		cloneThreadFlag uint32 = 0x00010000
	)
	n := len(blocked)
	prog := make([]unix.SockFilter, 0, n+16)
	prog = append(prog,
		unix.SockFilter{Code: bpfLD | bpfW | bpfABS, K: 4},
		unix.SockFilter{Code: bpfJMP | bpfJEQ | bpfK, Jt: 1, Jf: 0, K: expectedArch},
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetKillProcess},
		unix.SockFilter{Code: bpfLD | bpfW | bpfABS, K: 0},
	)
	// Offset 4: SYS_CLONE3 -> ENOSYS (jump to final ENOSYS instruction)
	// Layout after index 3:
	// 4: jeq SYS_CLONE3 -> jt = (n + 5) to ENOSYS
	// 5: jeq SYS_CLONE -> jt=0, jf=4 (skip arg check -> goes to index 10)
	// 6: ld args[0] low 32 bits (seccomp_data.args[0] at byte offset 16)
	// 7: jset CLONE_THREAD -> jt=1 (ALLOW), jf=0
	// 8: ret EPERM
	// 9: ret ALLOW
	// 10..10+n-1: jeq blocked[i] -> jt = n - i + 1 (land on ret EPERM at 10+n+1)
	// 10+n: ret ALLOW
	// 10+n+1: ret EPERM
	// 10+n+2: ret ENOSYS
	prog = append(prog,
		unix.SockFilter{Code: bpfJMP | bpfJEQ | bpfK, Jt: uint8(7 + n), Jf: 0, K: unix.SYS_CLONE3},
		unix.SockFilter{Code: bpfJMP | bpfJEQ | bpfK, Jt: 0, Jf: 4, K: unix.SYS_CLONE},
		unix.SockFilter{Code: bpfLD | bpfW | bpfABS, K: 16},
		unix.SockFilter{Code: bpfJMP | bpfJSET | bpfK, Jt: 1, Jf: 0, K: cloneThreadFlag},
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetErrno | uint32(unix.EPERM)},
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetAllow},
	)
	for i, nr := range blocked {
		// PC after jeq is (10 + i + 1) = 11 + i; target EPERM is at (10 + n + 1) = 11 + n -> jt = n - i
		jt := uint8(n - i)
		prog = append(prog, unix.SockFilter{Code: bpfJMP | bpfJEQ | bpfK, Jt: jt, Jf: 0, K: nr})
	}
	prog = append(prog,
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetAllow},
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetErrno | uint32(unix.EPERM)},
		unix.SockFilter{Code: bpfRET | bpfK, K: seccompRetErrno | uint32(unix.ENOSYS)},
	)

	fprog := unix.SockFprog{
		Len:    uint16(len(prog)),
		Filter: &prog[0],
	}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		return err
	}
	return nil
}
