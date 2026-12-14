package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestToolGit_MultipleReposAllowed pins the default-true posture of
// tools.git.allow_multiple_repos: an unset field (nil pointer) enables
// multi-repo targeting, an explicit true keeps it enabled, and an explicit
// false disables it.
func TestToolGit_MultipleReposAllowed(t *testing.T) {
	t.Run("unset defaults to allowed", func(t *testing.T) {
		var cfg ToolGit
		require.True(t, cfg.MultipleReposAllowed())
	})

	t.Run("explicit true is allowed", func(t *testing.T) {
		yes := true
		require.True(t, ToolGit{AllowMultipleRepos: &yes}.MultipleReposAllowed())
	})

	t.Run("explicit false is disabled", func(t *testing.T) {
		no := false
		require.False(t, ToolGit{AllowMultipleRepos: &no}.MultipleReposAllowed())
	})
}
