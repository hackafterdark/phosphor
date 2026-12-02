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
//
// daemonOnly is accepted for signature parity with the linux
// implementation; pkill has no argv-token filtering here, so the
// sweep call site remains the only daemonOnly=true user and only ever
// runs on linux (the race suite is linux-gated in practice for the
// sweep path, and the socket cleanup never uses daemonOnly).
func forceKillServer(socketPath string, daemonOnly bool) {
	// pkill matches the full command line; the socket path is unique
	// per test run, so only the test's daemon matches.
	_ = exec.Command("pkill", "-9", "-f", socketPath).Run()
}
