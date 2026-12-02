package agent

import (
	"context"
	"testing"

	"github.com/hackafterdark/phosphor/pkg/agent/prompt"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskPromptToolFunnel pins that the sub-agent prompt carries the
// search-tool funnel, so delegated searches are steered to the
// workspace_search/structural_search tools instead of raw grep or
// bash-grep. Without the funnel, sub-agents received the search tools
// but no guidance to prefer them.
func TestTaskPromptToolFunnel(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Options: &config.Options{},
		WorkspaceSearch: &config.WorkspaceSearch{
			FullText: &config.FullTextIndex{Enabled: true},
		},
	}
	store := config.NewTestStore(cfg)

	p, err := taskPrompt(
		prompt.WithWorkingDir(t.TempDir()),
		prompt.WithStructuralSearchAvailable(StructuralSearchAvailable),
		prompt.WithGitTooling(true),
	)
	require.NoError(t, err)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	assert.Contains(t, res, "<tool_funnel>")
	assert.Contains(t, res, "workspace_search")
	assert.Contains(t, res, "grep")
	assert.Contains(t, res, "<repo_tooling>")
	if StructuralSearchAvailable {
		assert.Contains(t, res, "structural_search")
	}
}

// TestTaskPromptFunnelOmitsUnavailableTools pins the availability
// conditionals: a workspace with indexing off must not be told to
// prefer workspace_search, and a nocgo build must not advertise
// structural_search.
func TestTaskPromptFunnelOmitsUnavailableTools(t *testing.T) {
	t.Parallel()

	store := config.NewTestStore(&config.Config{Options: &config.Options{}})

	p, err := taskPrompt(
		prompt.WithWorkingDir(t.TempDir()),
		prompt.WithStructuralSearchAvailable(false),
		prompt.WithGitTooling(false),
		prompt.WithGhTooling(false),
	)
	require.NoError(t, err)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	assert.NotContains(t, res, "workspace_search")
	assert.NotContains(t, res, "structural_search")
	assert.NotContains(t, res, "<repo_tooling>")
	assert.Contains(t, res, "grep")
}

// TestTaskPromptFunnelOmitsDisallowedTools pins the allowlist
// intersection: with full-text indexing on but workspace_search absent
// from the task agent's allowlist, the coordinator's option override
// must keep the tool out of the prompt.
func TestTaskPromptFunnelOmitsDisallowedTools(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Options: &config.Options{},
		WorkspaceSearch: &config.WorkspaceSearch{
			FullText: &config.FullTextIndex{Enabled: true},
		},
	}
	store := config.NewTestStore(cfg)

	p, err := taskPrompt(
		prompt.WithWorkingDir(t.TempDir()),
		prompt.WithStructuralSearchAvailable(false),
		prompt.WithWorkspaceSearchAvailable(false),
		prompt.WithGitTooling(false),
		prompt.WithGhTooling(false),
	)
	require.NoError(t, err)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	assert.NotContains(t, res, "workspace_search")
	assert.Contains(t, res, "grep")
}
