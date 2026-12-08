//go:build !linux

package sandbox

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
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

// HostReport describes the host sandbox capability probe result on non-Linux platforms.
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

// Policy mirrors the Linux per-plugin OS sandbox policy schema for cross-platform compilation.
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

// ProbeHost reports degraded ("none") kernel sandbox status on non-Linux dev hosts so callers fail closed unless explicitly confirmed.
func ProbeHost() HostReport {
	osName := runtime.GOOS
	unsupported := fmt.Sprintf("仅 Linux 内核支持 5 层 OS 沙箱（当前平台：%s/%s）", osName, runtime.GOARCH)
	return HostReport{
		KernelVersion: osName,
		Arch:          runtime.GOARCH,
		Level:         LevelNone,
		ProcessIsolation: LayerStatus{
			Name:      "进程隔离",
			Available: true,
			Mode:      "process_group+clean_env",
			Detail:    "独立进程组与清理环境变量（非 Linux 平台无内核隔离）",
		},
		ResourceLimit: LayerStatus{
			Name:      "资源限额",
			Available: false,
			Detail:    unsupported,
		},
		Landlock: LayerStatus{
			Name:      "文件系统隔离 (Landlock)",
			Available: false,
			Detail:    unsupported,
		},
		Seccomp: LayerStatus{
			Name:      "系统调用白名单 (seccomp-bpf)",
			Available: false,
			Detail:    unsupported,
		},
		NetworkNS: LayerStatus{
			Name:      "网络隔离 (user/net namespace)",
			Available: false,
			Detail:    unsupported,
		},
		MissingLayers: []string{
			"cgroup v2 资源限额",
			"Landlock 文件系统隔离",
			"seccomp-bpf 系统调用白名单",
			"user/net namespace 网络隔离",
		},
		Recommendations: []string{
			"生产环境请部署于 Linux ≥ 5.13 容器/宿主机以启用完整 5 层 OS 沙箱；本地开发需显式确认降级运行",
		},
	}
}

// BuildSandboxedCmd fails closed on non-Linux hosts where Linux 5-layer OS sandboxing is unavailable.
func BuildSandboxedCmd(yijieBin, policyPath, targetBin string, targetArgs []string, pol Policy) (*exec.Cmd, error) {
	return nil, errors.New("sandbox: Linux 5-layer OS sandbox is only supported on Linux")
}

// ApplyAndExec fails closed on non-Linux hosts.
func ApplyAndExec(policyPath string, targetArgs []string) error {
	return errors.New("sandbox: sandbox-exec is only supported on Linux")
}
