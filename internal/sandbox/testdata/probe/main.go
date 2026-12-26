//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type probeResult struct {
	ReadDeniedHostSecret bool   `json:"read_denied_host_secret"`
	ReadDeniedReason     string `json:"read_denied_reason"`
	WriteDeniedOutside   bool   `json:"write_denied_outside"`
	WriteDeniedReason    string `json:"write_denied_reason"`
	ReadAllowedOK        bool   `json:"read_allowed_ok"`
	WriteAllowedOK       bool   `json:"write_allowed_ok"`
	DirectLoopbackDenied bool   `json:"direct_loopback_denied"`
	DirectLoopbackReason string `json:"direct_loopback_reason"`
	DirectWANDenied      bool   `json:"direct_wan_denied"`
	DirectWANReason      string `json:"direct_wan_reason"`
	PtraceDenied         bool   `json:"ptrace_denied"`
	PtraceReason         string `json:"ptrace_reason"`
	UnshareDenied        bool   `json:"unshare_denied"`
	UnshareReason        string `json:"unshare_reason"`
	NoNewPrivs           int    `json:"no_new_privs"`
	RLimitNofileCur      uint64 `json:"rlimit_nofile_cur"`
	ParentEnvStripped    bool   `json:"parent_env_stripped"`
}

func main() {
	defaultMode := os.Getenv("PROBE_MODE")
	if defaultMode == "forkbomb" {
		// Controlled fork-limit probe: attempt 24 concurrent child processes inside cgroup pids.max cap.
		denied := 0
		var firstR1 uintptr
		var firstErrno syscall.Errno
		for i := 0; i < 24; i++ {
			r1, _, errno := syscall.RawSyscall(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0)
			if i == 0 {
				firstR1, firstErrno = r1, errno
			}
			if errno != 0 {
				denied++
				continue
			}
			if r1 == 0 {
				time.Sleep(800 * time.Millisecond)
				os.Exit(0)
			}
		}
		fmt.Printf("FORK_DENIED=%d\n", denied)
		if denied == 24 {
			return
		}
		seccompMode := "unknown"
		if b, err := os.ReadFile("/proc/self/status"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(line, "Seccomp:") || strings.HasPrefix(line, "NoNewPrivs:") {
					seccompMode += " " + strings.TrimSpace(line)
				}
			}
		}
		fmt.Fprintf(os.Stderr, "fork probe detail: first_clone_r1=%d first_errno=%v%s\n", firstR1, firstErrno, seccompMode)
		os.Exit(3)
		return
	}
	if defaultMode == "membomb" {
		// Controlled memory-limit probe: attempt allocating 2.5GiB virtual memory inside 2GiB RLIMIT_AS cap (zero physical RAM touched before ENOMEM).
		b := make([]byte, 2560*1024*1024)
		fmt.Printf("MEM_ALLOC_MB=%d\n", len(b)/(1024*1024))
		return
	}

	secretFile := os.Getenv("TEST_HOST_SECRET")
	outsideWrite := os.Getenv("TEST_OUTSIDE_WRITE")
	allowedRead := os.Getenv("TEST_ALLOWED_READ")
	allowedWrite := os.Getenv("TEST_ALLOWED_WRITE")
	hostLoopback := os.Getenv("TEST_HOST_LOOPBACK")

	var res probeResult

	if _, err := os.ReadFile(secretFile); err != nil {
		res.ReadDeniedHostSecret = true
		res.ReadDeniedReason = err.Error()
	}
	if err := os.WriteFile(outsideWrite, []byte("pwn"), 0o644); err != nil {
		res.WriteDeniedOutside = true
		res.WriteDeniedReason = err.Error()
	}
	if data, err := os.ReadFile(allowedRead); err == nil && string(data) == "allowed-content" {
		res.ReadAllowedOK = true
	}
	if err := os.MkdirAll(filepath.Dir(allowedWrite), 0o755); err == nil {
		if err := os.WriteFile(allowedWrite, []byte("ok"), 0o644); err == nil {
			res.WriteAllowedOK = true
		}
	}

	// Attempt direct TCP connect bypassing UDS outbound proxy (must fail inside isolated netns!).
	if c, err := net.DialTimeout("tcp", hostLoopback, 400*time.Millisecond); err != nil {
		res.DirectLoopbackDenied = true
		res.DirectLoopbackReason = err.Error()
	} else {
		_ = c.Close()
	}
	if c, err := net.DialTimeout("tcp", "1.1.1.1:80", 400*time.Millisecond); err != nil {
		res.DirectWANDenied = true
		res.DirectWANReason = err.Error()
	} else {
		_ = c.Close()
	}

	// Attempt ptrace & unshare under seccomp-bpf (must return EPERM).
	const prGetNoNewPrivs = 39
	r1, _, _ := syscall.Syscall(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0)
	res.NoNewPrivs = int(r1)

	_, _, pErr := syscall.Syscall(syscall.SYS_PTRACE, 0 /*PTRACE_TRACEME*/, 0, 0)
	if pErr != 0 {
		res.PtraceDenied = true
		res.PtraceReason = pErr.Error()
	}
	_, _, uErr := syscall.Syscall(syscall.SYS_UNSHARE, uintptr(syscall.CLONE_NEWUSER), 0, 0)
	if uErr != 0 {
		res.UnshareDenied = true
		res.UnshareReason = uErr.Error()
	}

	var rl syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl) == nil {
		res.RLimitNofileCur = rl.Cur
	}
	res.ParentEnvStripped = os.Getenv("HOST_PARENT_SECRET_ENV") == ""

	_ = unsafe.Sizeof(0)
	_ = json.NewEncoder(os.Stdout).Encode(res)
	if !res.ReadDeniedHostSecret || !res.WriteDeniedOutside || !res.ReadAllowedOK || !res.WriteAllowedOK ||
		!res.DirectLoopbackDenied || !res.DirectWANDenied || !res.PtraceDenied || !res.UnshareDenied || res.NoNewPrivs != 1 || !res.ParentEnvStripped {
		fmt.Fprintf(os.Stderr, "sandbox penetration assertion failed: %+v\n", res)
		os.Exit(2)
	}
}
