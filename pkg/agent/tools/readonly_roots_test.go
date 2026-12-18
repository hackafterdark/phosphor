package tools

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsReadPathAllowed(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()

	t.Run("path inside the workspace is allowed", func(t *testing.T) {
		t.Parallel()
		require.True(t, isReadPathAllowed(filepath.Join(workspace, "src", "main.go"), workspace))
	})

	t.Run("path outside the workspace and caches is rejected", func(t *testing.T) {
		t.Parallel()
		other := t.TempDir()
		require.False(t, isReadPathAllowed(filepath.Join(other, "file.go"), workspace))
	})
}
