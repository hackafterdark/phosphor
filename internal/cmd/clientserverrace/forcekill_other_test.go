//go:build !linux

package clientserverrace_test

import (
	"os/exec"
)

// forceKillServer SIGKILLs any surviving process whose command line
// references socketPath. The race-test daemon is spawned detached
// (detachProcess / Process.Release in internal/cmd/root.go), so the
// test does not hold its PID; the socket path is unique per test run,
// which makes the cmdline match a precise target.
func forceKillServer(socketPath string) {
	// pkill matches the full command line; the socket path is unique
	// per test run, so only the test's daemon matches.
	_ = exec.Command("pkill", "-9", "-f", socketPath).Run()
}
