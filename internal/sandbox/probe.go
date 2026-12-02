//go:build linux

package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	LevelStrict  = "strict"
	LevelPartial = "partial"
	LevelNone    = "none"
)

type LayerStatus struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Mode      string `json:"mode,omitempty"`
	Detail    string `json:"detail"`
}

// HostReport describes the Linux sandbox capability probe result (D45 / DEC-12).
type HostReport struct {
	KernelVersion    string      `json:"kernel_version"`
	Arch             string      `json:"arch"`
	Level            string      `json:"level"`
	CgroupV2Writable bool        `json:"cgroup_v2_writable"`
	LandlockABI      int         `json:"landlock_abi"`
	ProcessIsolation LayerStatus `json:"process_isolation"`
	ResourceLimit    LayerStatus `json:"resource_limit"`
	Landlock         LayerStatus `json:"landlock"`
	Seccomp          LayerStatus `json:"seccomp"`
	NetworkNS        LayerStatus `json:"network_ns"`
	MissingLayers    []string    `json:"missing_layers,omitempty"`
	Recommendations  []string    `json:"recommendations,omitempty"`
}

// ProbeHost inspects live Linux kernel isolation capabilities on the current host (D45).
func ProbeHost() HostReport {
	var uts unix.Utsname
	kernel := "unknown"
	if err := unix.Uname(&uts); err == nil {
		kernel = unix.ByteSliceToString(uts.Release[:])
	}

	rep := HostReport{
		KernelVersion: kernel,
		Arch:          runtime.GOARCH,
		ProcessIsolation: LayerStatus{
			Name:      "进程隔离",
			Available: true,
			Mode:      "no_new_privs+Pdeathsig+clean_env",
			Detail:    "支持独立进程、PR_SET_NO_NEW_PRIVS、Pdeathsig 与清理环境变量",
		},
	}

	// 1. Resource limit: cgroup v2 subtree writable vs prlimit fallback.
	cgWritable := probeCgroupV2Writable()
	rep.CgroupV2Writable = cgWritable
	if cgWritable {
		rep.ResourceLimit = LayerStatus{
			Name:      "资源限额",
			Available: true,
			Mode:      "cgroupv2+prlimit",
			Detail:    "cgroup v2 子树可写，支持 CPU/内存/pids 硬限额并叠加 prlimit",
		}
	} else {
		rep.ResourceLimit = LayerStatus{
			Name:      "资源限额",
			Available: true,
			Mode:      "prlimit_fallback",
			Detail:    "cgroup v2 未委派不可写，自动退回 prlimit（NOFILE/DATA/AS）与环境变量限额",
		}
	}

	// 2. Landlock ABI probe.
	abi, llErr := probeLandlockABI()
	rep.LandlockABI = abi
	if llErr == nil && abi >= 1 {
		rep.Landlock = LayerStatus{
			Name:      "文件系统隔离 (Landlock)",
			Available: true,
			Mode:      fmt.Sprintf("abi_v%d", abi),
			Detail:    fmt.Sprintf("Linux Landlock LSM 可用（ABI v%d），可强制限定只读与可写目录", abi),
		}
	} else {
		msg := "内核未启用 Landlock LSM（需 Linux ≥ 5.13）"
		if llErr != nil {
			msg = fmt.Sprintf("%s: %v", msg, llErr)
		}
		rep.Landlock = LayerStatus{Name: "文件系统隔离 (Landlock)", Available: false, Detail: msg}
		rep.MissingLayers = append(rep.MissingLayers, "Landlock 文件系统隔离")
		rep.Recommendations = append(rep.Recommendations, "升级至 Linux ≥ 5.13 内核并在 lsm 中启用 landlock")
	}

	// 3. Seccomp-bpf probe.
	if _, err := unix.PrctlRetInt(unix.PR_GET_SECCOMP, 0, 0, 0, 0); err == nil {
		rep.Seccomp = LayerStatus{
			Name:      "系统调用白名单 (seccomp-bpf)",
			Available: true,
			Mode:      "seccomp_bpf",
			Detail:    "内核支持 PR_SET_SECCOMP 过滤器，可拦截 ptrace/mount/bpf/kexec 等高危调用",
		}
	} else {
		rep.Seccomp = LayerStatus{
			Name:      "系统调用白名单 (seccomp-bpf)",
			Available: false,
			Detail:    fmt.Sprintf("seccomp 不可用: %v", err),
		}
		rep.MissingLayers = append(rep.MissingLayers, "seccomp-bpf 系统调用拦截")
		rep.Recommendations = append(rep.Recommendations, "启用 CONFIG_SECCOMP_FILTER 内核选项")
	}

	// 4. User + Network namespace live probe.
	if err := probeUserNetNS(); err == nil {
		rep.NetworkNS = LayerStatus{
			Name:      "网络隔离 (user/netns + 出站代理)",
			Available: true,
			Mode:      "userns+netns+uds_proxy",
			Detail:    "支持 CLONE_NEWUSER|CLONE_NEWNET，插件仅可见独立 loopback 且外网必须经核心 UDS 代理校验",
		}
	} else {
		rep.NetworkNS = LayerStatus{
			Name:      "网络隔离 (user/netns + 出站代理)",
			Available: false,
			Detail:    fmt.Sprintf("无法创建 user/net namespace（%v），插件可直连宿主网络", err),
		}
		rep.MissingLayers = append(rep.MissingLayers, "user/net namespace 网络隔离")
		rep.Recommendations = append(rep.Recommendations, "检查内核 unprivileged_userns 或容器 seccomp/AppArmor 策略，允许 CLONE_NEWUSER|CLONE_NEWNET")
	}

	switch {
	case rep.ProcessIsolation.Available && rep.ResourceLimit.Available && rep.Landlock.Available && rep.Seccomp.Available && rep.NetworkNS.Available:
		rep.Level = LevelStrict
	case rep.Landlock.Available || rep.Seccomp.Available || rep.NetworkNS.Available:
		rep.Level = LevelPartial
	default:
		rep.Level = LevelNone
	}
	return rep
}

func probeCgroupV2Writable() bool {
	var st unix.Statfs_t
	if err := unix.Statfs("/sys/fs/cgroup", &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		return false
	}
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false
	}
	rel := ""
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && parts[0] == "0" {
			rel = strings.TrimPrefix(parts[2], "/")
			break
		}
	}
	cgPath := "/sys/fs/cgroup"
	if rel != "" {
		cgPath = filepath.Join(cgPath, rel)
	}
	testDir := filepath.Join(cgPath, fmt.Sprintf("yijie-probe-%d", os.Getpid()))
	if err := os.Mkdir(testDir, 0o755); err != nil {
		return false
	}
	defer os.Remove(testDir)
	_, pErr := os.Stat(filepath.Join(testDir, "pids.max"))
	_, mErr := os.Stat(filepath.Join(testDir, "memory.max"))
	return pErr == nil && mErr == nil
}

func probeLandlockABI() (int, error) {
	lsmRaw, err := os.ReadFile("/sys/kernel/security/lsm")
	if err == nil && !strings.Contains(string(lsmRaw), "landlock") {
		return 0, fmt.Errorf("LSM 列表(%s)未启用 landlock", strings.TrimSpace(string(lsmRaw)))
	}
	r1, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, uintptr(unix.LANDLOCK_CREATE_RULESET_VERSION))
	if errno != 0 {
		return 0, errno
	}
	return int(r1), nil
}

func probeUserNetNS() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	bin := "/bin/true"
	if p, err := exec.LookPath("true"); err == nil {
		bin = p
	}
	cmd := exec.CommandContext(ctx, bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1},
		},
	}
	return cmd.Run()
}

var _ = unsafe.Sizeof(0)
