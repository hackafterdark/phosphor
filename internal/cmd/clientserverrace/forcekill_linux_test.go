//go:build linux

package clientserverrace_test

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// forceKillServer SIGKILLs any surviving process whose command line
// references socketPath. The race-test daemon is spawned detached
// (detachProcess / Process.Release in internal/cmd/root.go), so the
// test does not hold its PID; the socket path is unique per test run,
// which makes the cmdline match a precise target. It scans /proc
// directly so cleanup has no dependency on pkill being installed.
func forceKillServer(socketPath string) {
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		if pid == os.Getpid() {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + p.Name() + "/cmdline")
		if err != nil {
			continue
		}
		// cmdline is NUL-separated; normalise to spaces for matching.
		if strings.Contains(string(cmdline), socketPath) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
