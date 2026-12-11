package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPartitionCanceledQueue_InternalContinuationSurvivesStaleMark is the
// regression test for the summarize-continuation bug: a Run-created
// continuation (e.g. the post-summary resume) is re-queued with acceptSeq
// 0. The drain filter used to treat acceptSeq 0 as "covered by any present
// mark", so a stale cancel mark recorded for earlier user prompts would
// silently drop the continuation and emit a bogus canceled RunComplete.
// Internal continuations must always survive regardless of the mark.
func TestPartitionCanceledQueue_InternalContinuationSurvivesStaleMark(t *testing.T) {
	t.Parallel()

	mark := uint64(5)
	queued := []SessionAgentCall{
		// A stale, untracked continuation: acceptSeq 0 but marked internal.
		{SessionID: "s", Prompt: "resume", RunID: "run-1", internalContinuation: true},
	}

	kept, drops := partitionCanceledQueue(queued, mark)

	require.Len(t, kept, 1, "internal continuation must survive even with acceptSeq 0 and a present mark")
	require.Equal(t, "resume", kept[0].Prompt)
	require.Empty(t, drops, "a kept continuation is not a cancel drop")
}

// TestPartitionCanceledQueue_TrackedSequencesRespectMark verifies the
// pre-existing behavior is preserved for non-internal calls: tracked calls
// at or below the mark are dropped, untracked (acceptSeq 0) calls are
// dropped whenever a mark is present, and calls above the mark survive.
func TestPartitionCanceledQueue_TrackedSequencesRespectMark(t *testing.T) {
	t.Parallel()

	mark := uint64(2)
	queued := []SessionAgentCall{
		{SessionID: "s", Prompt: "below", acceptSeq: 1},
		{SessionID: "s", Prompt: "at-mark", acceptSeq: 2},
		{SessionID: "s", Prompt: "after", acceptSeq: 3},
		{SessionID: "s", Prompt: "untracked", acceptSeq: 0},
	}

	kept, drops := partitionCanceledQueue(queued, mark)

	require.Empty(t, drops, "no dropped call carried a RunID")
	require.Len(t, kept, 1, "only the call queued after the cancel survives")
	require.Equal(t, "after", kept[0].Prompt)
}

// TestPartitionCanceledQueue_ReportsRunIDDrops verifies that dropped calls
// carrying a RunID are reported in canceledRunIDDrops so the caller can
// publish their terminal cancelled RunComplete. Calls without a RunID are
// dropped silently.
func TestPartitionCanceledQueue_ReportsRunIDDrops(t *testing.T) {
	t.Parallel()

	mark := uint64(2)
	queued := []SessionAgentCall{
		{SessionID: "s", RunID: "run-canceled", Prompt: "canceled", acceptSeq: 1},
		{SessionID: "s", Prompt: "canceled-no-runid", acceptSeq: 1},
		{SessionID: "s", RunID: "run-survives", Prompt: "survives", acceptSeq: 5},
	}

	kept, drops := partitionCanceledQueue(queued, mark)

	// run-survives is above the mark so it is kept; the two at/below the
	// mark are dropped, and only the one carrying a RunID is reported.
	require.Len(t, kept, 1, "only the above-mark call survives")
	require.Equal(t, "run-survives", kept[0].RunID)
	require.Len(t, drops, 1, "only the dropped RunID-bearing prompt needs a terminal RunComplete")
	require.Equal(t, "run-canceled", drops[0].RunID)
}
