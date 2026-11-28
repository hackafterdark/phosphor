package agent

import (
	"testing"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/pkg/agent/tools"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/stretchr/testify/require"
)

// toolNames collects the registered tool names from a buildTools result.
func toolNames(tools []fantasy.AgentTool) []string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Info().Name)
	}
	return names
}

// TestBuildTools_RepoToolingFollowsDisabledTools pins that the mediated
// git and gh tools are gated independently: disabling git keeps gh
// active (when the gh binary is present), and the read-only agent never
// receives either tool.
func TestBuildTools_RepoToolingFollowsDisabledTools(t *testing.T) {
	env := testEnv(t)
	// Redirect the global config and data file to empty temp dirs so the
	// test is hermetic regardless of the operator's own config.
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", t.TempDir())
	t.Setenv("PHOSPHOR_GLOBAL_DATA", t.TempDir())
	t.Setenv("PHOSPHOR_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	cfg, err := config.Init(env.workingDir, "", false)
	require.NoError(t, err)

	coord := &coordinator{
		cfg:         cfg,
		permissions: env.permissions,
		sessions:    env.sessions,
		messages:    env.messages,
		history:     env.history,
		filetracker: *env.filetracker,
	}

	// With only `gh` allowed, git stays unregistered and gh is
	// registered whenever the gh binary is present.
	ghAgent := config.Agent{AllowedTools: []string{"gh"}}
	ghTools, err := coord.buildTools(t.Context(), ghAgent, false, func(fantasy.AgentTool) {})
	require.NoError(t, err)
	ghNames := toolNames(ghTools)
	require.NotContains(t, ghNames, "git")
	if tools.GhAvailable() {
		require.Contains(t, ghNames, "gh")
	}

	// The read-only agent never receives git or gh.
	readOnlyAgent := config.Agent{AllowedTools: []string{"ls", "view", "grep"}}
	readOnlyTools, err := coord.buildTools(t.Context(), readOnlyAgent, false, func(fantasy.AgentTool) {})
	require.NoError(t, err)
	readOnlyNames := toolNames(readOnlyTools)
	require.NotContains(t, readOnlyNames, "git")
	require.NotContains(t, readOnlyNames, "gh")
}
