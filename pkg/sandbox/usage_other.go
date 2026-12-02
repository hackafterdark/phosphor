//go:build !linux

package sandbox

// currentUIDThreads reports no measurement on platforms where the
// kernel thread accounting is not exposed through procfs. RLIMIT_NPROC
// is per-UID on macOS as well, but the per-UID thread total is not
// cheaply readable from pure Go there, so no warning can be issued.
func currentUIDThreads() (uint64, bool) { return 0, false }
