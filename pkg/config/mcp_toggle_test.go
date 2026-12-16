package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSetMCPDisabled_GlobalScope(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", dir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	configPath := filepath.Join(dir, "phosphor.json")

	// Create initial config with an MCP server.
	initialConfig := `{
		"mcp": {
			"test-server": {
				"type": "stdio",
				"command": "python3",
				"args": ["server.py"]
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	store, err := Load(dir, dir, false)
	require.NoError(t, err)
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Disable the server.
	err = store.SetMCPDisabled("test-server", true)
	require.NoError(t, err)

	// Verify the file was updated.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)

	// Check that disabled field exists and is true.
	require.Contains(t, string(data), `"disabled":true`)

	// Now enable it back.
	err = store.SetMCPDisabled("test-server", false)
	require.NoError(t, err)

	data, err = os.ReadFile(configPath)
	require.NoError(t, err)

	// Check that disabled field is now false.
	require.Contains(t, string(data), `"disabled":false`)
}

func TestSetMCPDisabled_ServerNotFound(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", dir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	configPath := filepath.Join(dir, "phosphor.json")

	// Create config with no MCP servers.
	initialConfig := `{"options": {"debug": false}}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	store, err := Load(dir, dir, false)
	require.NoError(t, err)
	store.globalDataPath = configPath

	// Try to disable a non-existent server.
	err = store.SetMCPDisabled("nonexistent", true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}
