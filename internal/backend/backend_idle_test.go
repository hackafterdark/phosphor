package backend_test

import (
	"testing"
	"time"

	"github.com/hackafterdark/phosphor/internal/app"
	"github.com/hackafterdark/phosphor/internal/backend"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/stretchr/testify/require"
)

// TestBackend_IdleShutdownFiresWithNoWorkspaces asserts the leak guard:
// a daemon spawned but never given a workspace shuts itself down after
// the idle window.
func TestBackend_IdleShutdownFiresWithNoWorkspaces(t *testing.T) {
	isolateConfigEnv(t)

	wd := t.TempDir()
	srvCfg, err := config.Init(wd, "", false)
	require.NoError(t, err)

	fired := make(chan struct{})
	b := backend.New(t.Context(), srvCfg, func() { close(fired) })
	b.SetIdleShutdown(20 * time.Millisecond)

	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("idle shutdown did not fire with no active workspaces")
	}
}

// TestBackend_IdleShutdownSkippedWithActiveWorkspace asserts the safety
// guard: once the daemon hosts a workspace, the idle timer must not
// reap it even after the window elapses. This protects any daemon that
// has begun serving a client.
func TestBackend_IdleShutdownSkippedWithActiveWorkspace(t *testing.T) {
	isolateConfigEnv(t)

	wd := t.TempDir()
	srvCfg, err := config.Init(wd, "", false)
	require.NoError(t, err)

	var fired bool
	b := backend.New(t.Context(), srvCfg, func() { fired = true })

	// Registering an adopted workspace makes workspaces.Len() > 0, so
	// the idle timer's fire-time check must abort.
	_, _, err = b.AdoptWorkspace(&app.App{}, srvCfg, wd)
	require.NoError(t, err)

	b.SetIdleShutdown(20 * time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	require.False(t, fired, "idle shutdown fired while a workspace was active")
}
