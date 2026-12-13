package update

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanRebuild(t *testing.T) {
	t.Run("source tree with correct go.mod", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/hackafterdark/phosphor\n\ngo 1.23\n"), 0o644))
		// Pretend the executable lives inside the source tree.
		fakeExe := filepath.Join(dir, "phosphor")
		require.True(t, CanRebuild(fakeExe))
	})

	t.Run("source tree with wrong go.mod", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/other\n\ngo 1.23\n"), 0o644))
		fakeExe := filepath.Join(dir, "phosphor")
		require.False(t, CanRebuild(fakeExe))
	})

	t.Run("no go.mod next to executable", func(t *testing.T) {
		dir := t.TempDir()
		fakeExe := filepath.Join(dir, "phosphor")
		require.False(t, CanRebuild(fakeExe))
	})

	t.Run("empty path falls back to os.Executable", func(t *testing.T) {
		// The test binary itself is not in a source tree at its dir root in a
		// predictable way, so we just assert it doesn't panic and returns a
		// bool.
		_ = CanRebuild("")
	})
}
