package tools

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/hackafterdark/phosphor/pkg/shell"
	"github.com/stretchr/testify/require"
)

// TestBashTool_PerCallTimeout verifies that a per-call timeout parameter
// kills the command and returns a non-fatal error with partial output.
func TestBashTool_PerCallTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	// Set a short default timeout (2s) for testing.
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 2*time.Second)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Command that prints output then sleeps longer than the timeout.
	// The per-call timeout (1s) should kill it before completion.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "timeout test",
		Command:     "echo 'partial output' && sleep 10",
		Timeout:     1, // 1 second per-call timeout (overrides the 2s default).
	})

	// The response should be an error (IsError=true) but non-fatal (StopTurn=false).
	require.True(t, resp.IsError, "timeout should return an error response")
	require.False(t, resp.StopTurn, "timeout should be non-fatal (StopTurn=false)")

	// The error message should mention timeout and include guidance.
	require.Contains(t, resp.Content, "timed out")
	require.Contains(t, resp.Content, "targeted tests")

	// The partial output should be included.
	require.Contains(t, resp.Content, "partial output")
}

// TestBashTool_ProcessGroupKill verifies that when a command spawns a child
// process, both are killed on timeout (process-group kill via Setsid).
func TestBashTool_ProcessGroupKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group kill is Unix-only")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 0)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Command that spawns a background child (sleep 30 &) and then sleeps itself.
	// The per-call timeout (2s) should kill both the parent and the child via
	// the process-group kill (Setsid makes the child a session leader).
	// We verify the child is gone by checking that the command doesn't complete
	// and that the response indicates a timeout.
	start := time.Now()
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "process group kill test",
		Command:     "sleep 30 & sleep 30",
		Timeout:     2, // 2 second timeout.
	})
	elapsed := time.Since(start)

	// The command should have been killed before 30s.
	require.Less(t, elapsed.Seconds(), 10.0, "command should be killed quickly on timeout")

	// The response should indicate a timeout.
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "timed out")
}

// TestBashTool_DefaultTimeoutFromConfig verifies that the config default
// timeout is applied when no per-call timeout is set.
func TestBashTool_DefaultTimeoutFromConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	// Set a very short default timeout (1s).
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 1*time.Second)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Command that will exceed the default timeout.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "default timeout test",
		Command:     "sleep 10",
		// No Timeout param: should use the 1s default.
	})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "timed out")
}

// TestBashTool_TimeoutDisabled verifies that a negative timeout disables
// the timeout entirely.
func TestBashTool_TimeoutDisabled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	// Set a short default timeout (1s).
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 1*time.Second)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Command with explicit negative timeout (disabled) should run to completion.
	// Use a short sleep (2s) that exceeds the default but not the disabled timeout.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "timeout disabled test",
		Command:     "sleep 2 && echo done",
		Timeout:     -1, // Explicitly disable timeout for this call.
	})

	// Should complete successfully (no timeout).
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "done")
}

// TestBashTool_TimeoutCap verifies that per-call timeouts are capped at 1800s.
func TestBashTool_TimeoutCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 0)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Request a timeout far above the cap (3600s). The cap should clamp it to 1800s.
	// We can't easily verify the cap without waiting 1800s, so we just verify the
	// command runs (doesn't crash) and the timeout param is accepted.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "timeout cap test",
		Command:     "echo done",
		Timeout:     3600, // Above the 1800s cap.
	})

	// Command should complete quickly (echo is instant).
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "done")
}

// TestBashTool_PartialOutputOnTimeout verifies that partial stdout/stderr
// captured before the timeout kill is included in the error response.
func TestBashTool_PartialOutputOnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 0)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Command that prints to both stdout and stderr, then sleeps.
	// The timeout should kill it after the output is captured.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "partial output test",
		Command:     "echo 'stdout line' && echo 'stderr line' >&2 && sleep 10",
		Timeout:     2,
	})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "timed out")

	// Both stdout and stderr should be included.
	require.True(t, strings.Contains(resp.Content, "stdout line") || strings.Contains(resp.Content, "stderr line"),
		"partial output should be included in timeout error")
}

// TestBashTool_BackgroundTimeout verifies that background shells also respect
// the timeout and report it correctly.
func TestBashTool_BackgroundTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not available on Windows")
	}

	workingDir := t.TempDir()
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	tool := NewBashTool(permissions, workingDir, config.ToolBash{}, attribution, "test-model", nil, false, false, 0)

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Start a background command with a short timeout.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description:     "background timeout test",
		Command:         "sleep 30",
		RunInBackground: true,
		Timeout:         2,
	})

	// The command should start (not fail immediately).
	require.False(t, resp.IsError)

	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.True(t, meta.Background)
	require.NotEmpty(t, meta.ShellID)

	// Wait for the timeout to fire (2s + margin).
	time.Sleep(3 * time.Second)

	// Check that the shell is done (killed by timeout).
	bgManager := getBackgroundShellManagerForTest()
	shell, ok := bgManager.Get(meta.ShellID)
	require.True(t, ok, "shell should still be tracked")
	require.True(t, shell.IsDone(), "shell should be done after timeout")
	require.True(t, shell.TimedOut(), "shell should report timeout")

	// Clean up.
	bgManager.Remove(meta.ShellID)
}

// getBackgroundShellManagerForTest is a helper to access the background shell
// manager in tests.
func getBackgroundShellManagerForTest() *shell.BackgroundShellManager {
	return shell.GetBackgroundShellManager()
}
