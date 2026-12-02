package workspaceindex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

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
}
