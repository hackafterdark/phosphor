package sandbox

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcsCapWarning(t *testing.T) {
	t.Parallel()

	// A cap at or above twice the live usage has adequate headroom.
	require.Empty(t, procsCapWarning(1000, 400))
	require.Empty(t, procsCapWarning(800, 400))

	// A cap below twice the live usage warns — this is the real-world
	// shape that turned sandboxed builds into thread-spawn failures:
	// host usage 445 threads against a 512 cap.
	require.NotEmpty(t, procsCapWarning(512, 445))
	// A cap with adequate headroom over a busy host does not warn.
	require.Empty(t, procsCapWarning(64, 1))
}

func TestWarnIfProcsCapTight(t *testing.T) {
	// The no-limit case is platform-independent.
	require.Empty(t, ResourceLimits{MaxFileMB: 1024}.WarnIfProcsCapTight())

	if runtime.GOOS != "linux" {
		// Non-procfs platforms cannot measure usage and stay silent.
		require.Empty(t, ResourceLimits{MaxProcs: 64}.WarnIfProcsCapTight())
		return
	}

	// A cap equal to the live usage must warn (usage itself is below
	// the 2x headroom threshold). The measured usage includes this
	// test binary's own threads, so current > 0 always holds.
	current, ok := currentUIDThreads()
	require.True(t, ok)
	if current >= minMaxProcs {
		require.NotEmpty(t, ResourceLimits{MaxProcs: current}.WarnIfProcsCapTight(),
			"cap %d equal to live usage must warn", current)
	}

	// A cap far above any host usage never warns.
	require.Empty(t, ResourceLimits{MaxProcs: maxMaxProcs}.WarnIfProcsCapTight())
}
