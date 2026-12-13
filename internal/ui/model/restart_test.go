package model

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIsExecutableStale(t *testing.T) {
	t.Parallel()

	now := time.Now()

	// A file whose mtime is in the past relative to the reference start time
	// is not stale.
	t.Run("older_than_start_is_not_stale", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "bin")
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o755))
		// Force mtime well before "now".
		old := now.Add(-time.Hour)
		require.NoError(t, os.Chtimes(p, old, old))

		require.False(t, isExecutableStale(p, now))
	})

	// A file whose mtime is after the reference start time is stale.
	t.Run("newer_than_start_is_stale", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "bin")
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o755))
		// Force mtime just after "now".
		newer := now.Add(time.Second)
		require.NoError(t, os.Chtimes(p, newer, newer))

		require.True(t, isExecutableStale(p, now))
	})

	// A missing file must not be reported stale (transient errors stay quiet).
	t.Run("missing_file_is_not_stale", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "does-not-exist")
		require.False(t, isExecutableStale(p, now))
	})
}