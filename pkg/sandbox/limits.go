package sandbox

import "fmt"

// ResourceLimits are optional kernel resource caps for confined
// children. Zero values mean "no limit" — limits are opt-in so an
// unset config can never break legitimate toolchains.
type ResourceLimits struct {
	// MaxProcs caps the per-user process/thread count while the sandboxed
	// child runs (RLIMIT_NPROC). The kernel enforces it against every process
	// owned by the real UID, not just the confined subtree.
	MaxProcs uint64
	// MaxFileMB caps the size of files the child may create
	// (RLIMIT_FSIZE), in megabytes.
	MaxFileMB uint64
}

// Empty reports whether no limits are requested.
func (l ResourceLimits) Empty() bool {
	return l.MaxProcs == 0 && l.MaxFileMB == 0
}

// Sanity bounds for configured limits. A max_procs below the floor is
// almost certainly a mistake (the Go runtime alone runs many threads),
// and a value above the ceiling defeats the fork-bomb purpose; both
// fail closed at Confine time rather than silently weakening the
// sandbox (invariant 1).
const (
	minMaxProcs  = 64
	maxMaxProcs  = 100_000
	maxMaxFileMB = 1_000_000
)

// Validate rejects out-of-range non-zero limits.
func (l ResourceLimits) Validate() error {
	if l.MaxProcs != 0 && (l.MaxProcs < minMaxProcs || l.MaxProcs > maxMaxProcs) {
		return fmt.Errorf("max_procs %d out of range [%d, %d]", l.MaxProcs, minMaxProcs, maxMaxProcs)
	}
	if l.MaxFileMB != 0 && l.MaxFileMB > maxMaxFileMB {
		return fmt.Errorf("max_file_mb %d exceeds %d", l.MaxFileMB, maxMaxFileMB)
	}
	return nil
}

// procsHeadroomFactor is the multiplier applied to the current per-UID
// thread count when judging a configured max_procs cap. A cap below
// current usage x factor leaves too little headroom for legitimate
// builds, which commonly spawn tens of threads.
const procsHeadroomFactor = 2

// WarnIfProcsCapTight compares a configured max_procs cap against the
// current per-UID thread count and warns when the cap leaves less than
// procsHeadroomFactor of headroom. RLIMIT_NPROC is enforced against the
// real UID's total, so a cap close to the host's normal usage makes
// sandboxed builds fail to spawn threads (EAGAIN) instead of failing
// cleanly. The check is advisory: the operator keeps the cap, but the
// failure mode it would cause is visible in the log before it happens.
// It cannot be evaluated on platforms without procfs; there it is a
// no-op.
func (l ResourceLimits) WarnIfProcsCapTight() string {
	if l.MaxProcs == 0 {
		return ""
	}
	current, ok := currentUIDThreads()
	if !ok {
		return ""
	}
	return procsCapWarning(l.MaxProcs, current)
}

// procsCapWarning is the comparison half of WarnIfProcsCapTight, split
// out so the threshold logic is testable without controlling the host's
// live thread count.
func procsCapWarning(maxProcs, current uint64) string {
	if maxProcs >= current*procsHeadroomFactor {
		return ""
	}
	return fmt.Sprintf(
		"Sandbox max_procs=%d is too close to current per-UID thread usage (%d): "+
			"RLIMIT_NPROC counts every thread of the user, so sandboxed commands may fail "+
			"to spawn threads. Raise the cap well above host usage or omit it.",
		maxProcs, current,
	)
}
