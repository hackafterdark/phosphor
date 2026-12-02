package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGitPushPolicyTrustedVsWorkspaceMerge pins the two-sided
// behavior of tools.git.push_policy across the config merge:
// the trusted global value is preserved through workspace merging,
// while a workspace-only feature_branches is clamped back to the
// strict default by the security floor.
func TestGitPushPolicyTrustedVsWorkspaceMerge(t *testing.T) {
	globalDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", dataDir)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("PHOSPHOR_DISABLE_PROVIDER_AUTO_UPDATE", "1")

	wd := t.TempDir()

	// Trusted global file with feature_branches: the value reaches the
	// effective config even when workspace files also touch the tools
	// section.
	require.NoError(t, os.WriteFile(
		filepath.Join(globalDir, "phosphor.json"),
		[]byte(`{"tools":{"git":{"push_policy":"feature_branches"}}}`), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(wd, "phosphor.json"),
		[]byte(`{"tools":{"ls":{"limit":100}}}`), 0o644))
	store, err := Load(wd, wd, false)
	require.NoError(t, err)
	require.Equal(t, GitPushPolicyFeatureBranches, store.Config().Tools.Git.GitPushPolicy())

	// Workspace-only feature_branches (empty trusted floor): the hardening
	// floor clamps it back to the strict default.
	require.NoError(t, os.WriteFile(
		filepath.Join(globalDir, "phosphor.json"), []byte(`{}`), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(wd, "phosphor.json"),
		[]byte(`{"tools":{"git":{"push_policy":"feature_branches"}}}`), 0o644))
	store2, err := Load(wd, wd, false)
	require.NoError(t, err)
	require.Equal(t, GitPushPolicyPrompt, store2.Config().Tools.Git.GitPushPolicy())
}

// TestSetupAgents_DisabledGitKeepsGh pins the allowlist filtering that
// the coordinator's per-tool git/gh gating reads: disabling git leaves
// gh (and everything else) allowed, and the read-only agent receives
// neither git nor gh.
func TestSetupAgents_DisabledGitKeepsGh(t *testing.T) {
	c := &Config{}
	c.setDefaults(t.TempDir(), t.TempDir())
	c.Options.DisabledTools = []string{"git"}
	c.SetupAgents()

	system := c.Agents[AgentSystem]
	require.False(t, slices.Contains(system.AllowedTools, "git"))
	require.True(t, slices.Contains(system.AllowedTools, "gh"))

	readOnly := c.Agents[AgentTask]
	require.False(t, slices.Contains(readOnly.AllowedTools, "git"))
	// gh reaches sub-agents (clamped read-only tool-side); git does not
	// because it was disabled.
	require.True(t, slices.Contains(readOnly.AllowedTools, "gh"))
}
