//go:build !windows

package workspaceindex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIndexerSkipsUnreadableDirs pins that a partial walk (skipped
// unreadable paths) neither fails the build nor reconciles: stale rows
// under skipped paths must survive until a clean walk runs. The
// unreadable directory is simulated with POSIX permissions, so the
// scenario itself does not exist on Windows (see the sibling file).
func TestIndexerSkipsUnreadableDirs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()

	dir := t.TempDir()
	store, err := NewStore(dir)
	require.NoError(t, err)
	defer store.Close()

	good := filepath.Join(dir, "hello.txt")
	require.NoError(t, os.WriteFile(good, []byte("readable content"), 0o644))

	blocked := filepath.Join(dir, "secret")
	require.NoError(t, os.Mkdir(blocked, 0o000))
	defer os.Chmod(blocked, 0o755)

	indexer := NewIndexer(store, 0)
	ctx := context.Background()

	// The unreadable directory must be skipped, not fail the build.
	require.NoError(t, indexer.IndexWorkspace(ctx, dir, nil))

	docs, _ := store.CountDocs(ctx)
	require.Equal(t, 1, docs, "readable file must still be indexed")

	// A partial walk must not reconcile: a row for a file that the
	// walk could not see (and so could not confirm still exists) has
	// to survive until a clean walk runs.
	require.NoError(t, store.UpsertFileHash(ctx, filepath.Join("secret", "notes.txt"), "deadbeef"))
	require.NoError(t, indexer.IndexWorkspace(ctx, dir, nil))
	_, ok, err := store.GetFileHash(ctx, filepath.Join("secret", "notes.txt"))
	require.NoError(t, err)
	require.True(t, ok, "partial walk must not prune rows under skipped paths")
}
