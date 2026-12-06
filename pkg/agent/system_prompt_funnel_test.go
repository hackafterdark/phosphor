package agent

import (
	"context"
	"testing"

	"github.com/hackafterdark/phosphor/pkg/agent/prompt"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSystemPromptFunnelOmitsUnavailableTools pins the availability
// conditionals in the system prompt's tool funnel: the funnel summary
// must only mention workspace_search when the tool is actually
// available, so a structural-search-enabled build without full-text
// indexing is not told to prefer a tool it does not have.
func TestSystemPromptFunnelOmitsUnavailableTools(t *testing.T) {
	t.Parallel()

	store := config.NewTestStore(&config.Config{
		Options: &config.Options{},
		WorkspaceSearch: &config.WorkspaceSearch{
			FullText: &config.FullTextIndex{Enabled: true},
		},
	})

	p, err := systemPrompt(
		prompt.WithWorkingDir(t.TempDir()),
		prompt.WithStructuralSearchAvailable(StructuralSearchAvailable),
		prompt.WithWorkspaceSearchAvailable(false),
	)
	require.NoError(t, err)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	assert.NotContains(t, res, "workspace_search")
	assert.Contains(t, res, "grep")
	if StructuralSearchAvailable {
		assert.Contains(t, res, "structural_search")
	}
}

// TestSystemPromptFunnelIncludesAvailableTools pins the positive case:
// with both search tools available, the funnel summary must steer the
// agent to workspace_search first, then structural_search.
func TestSystemPromptFunnelIncludesAvailableTools(t *testing.T) {
	t.Parallel()

	if !StructuralSearchAvailable {
		t.Skip("structural search unavailable in this build")
	}

	store := config.NewTestStore(&config.Config{
		Options: &config.Options{},
		WorkspaceSearch: &config.WorkspaceSearch{
			FullText: &config.FullTextIndex{Enabled: true},
		},
	})

	p, err := systemPrompt(
		prompt.WithWorkingDir(t.TempDir()),
		prompt.WithWorkspaceSearchAvailable(true),
	)
	require.NoError(t, err)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	assert.Contains(t, res, "MUST prefer `workspace_search` for fast full-text lookup, then `structural_search`")
}
