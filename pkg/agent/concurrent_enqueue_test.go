package agent

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/stretchr/testify/require"
)

// TestRun_ConcurrentBusyFollowUpsAllEnqueue pins the fix for the queue
// read-modify-write race: follow-up prompts sent while the session is busy
// take the non-accepted dispatch path, where the busy check and enqueueCall
// now run under the per-session dispatch mutex. Before the fix, concurrent
// enqueues could each Get the same queue slice, append, and Set, with the
// second Set overwriting the first — silently losing a prompt. The UI can
// reach this path with rapid successive sends once the send gate no longer
// latches while the agent is busy.
func TestRun_ConcurrentBusyFollowUpsAllEnqueue(t *testing.T) {
	t.Parallel()

	env := testEnv(t)

	large := &gatedStreamModel{
		text:    "done",
		gate:    make(chan struct{}),
		entered: make(chan struct{}),
	}
	small := &finishStreamModel{text: "title"}

	sa := NewSessionAgent(SessionAgentOptions{
		LargeModel: Model{Model: large, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}},
		SmallModel: Model{Model: small, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}},
		IsYolo:     true,
		Sessions:   env.sessions,
		Messages:   env.messages,
	}).(*sessionAgent)

	sess, err := env.sessions.Create(t.Context(), "session")
	require.NoError(t, err)

	// Start the main turn; it blocks inside Stream once active.
	mainDone := make(chan error, 1)
	go func() {
		_, runErr := sa.Run(t.Context(), SessionAgentCall{
			SessionID: sess.ID,
			Prompt:    "main",
		})
		mainDone <- runErr
	}()

	select {
	case <-large.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("main run never entered Stream")
	}
	require.True(t, sa.IsSessionBusy(sess.ID), "main run must be active before the follow-ups")

	// Fire concurrent follow-up prompts behind the busy session. Each
	// must return a nil result once enqueued.
	const n = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := sa.Run(t.Context(), SessionAgentCall{
				SessionID: sess.ID,
				Prompt:    fmt.Sprintf("follow-%d", i),
			})
			if res != nil {
				err = fmt.Errorf("follow-up %d must enqueue and return a nil result", i)
			}
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}

	require.Equal(t, n, sa.QueuedPrompts(sess.ID),
		"every concurrent follow-up must be enqueued; none may overwrite another")

	// Release the main turn so it completes and the queue drains cleanly.
	close(large.gate)
	require.NoError(t, <-mainDone)
}
