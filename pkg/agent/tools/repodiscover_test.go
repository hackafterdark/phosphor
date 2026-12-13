package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsRepoRoot(t *testing.T) {
	t.Parallel()

	t.Run("directory with .git dir is a repo root", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
		require.True(t, isRepoRoot(dir))
	})

	t.Run("directory with .git file (worktree) is a repo root", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
		require.True(t, isRepoRoot(dir))
	})

	t.Run("directory without .git is not a repo root", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.False(t, isRepoRoot(dir))
	})

	t.Run("nonexistent directory is not a repo root", func(t *testing.T) {
		t.Parallel()
		require.False(t, isRepoRoot(filepath.Join(t.TempDir(), "missing")))
	})
}

func TestDiscoverChildRepos(t *testing.T) {
	t.Parallel()

	t.Run("finds immediate child repos", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		for _, name := range []string{"backend", "frontend"} {
			require.NoError(t, os.MkdirAll(filepath.Join(root, name, ".git"), 0o755))
		}
		require.Equal(t, []string{"backend", "frontend"}, discoverChildRepos(root))
	})

	t.Run("finds nested repos up to max depth", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// services/api is a repo two levels down — within max depth.
		require.NoError(t, os.MkdirAll(filepath.Join(root, "services", "api", ".git"), 0o755))
		// services/web/inner is three levels down — beyond max depth.
		require.NoError(t, os.MkdirAll(filepath.Join(root, "services", "web", "inner", ".git"), 0o755))
		got := discoverChildRepos(root)
		require.Contains(t, got, filepath.Join("services", "api"))
		require.NotContains(t, got, filepath.Join("services", "web", "inner"))
	})

	t.Run("does not descend into a directory that is itself a repo", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// backend is a repo; anything nested under it belongs to it and
		// must not be surfaced as a separate repo.
		require.NoError(t, os.MkdirAll(filepath.Join(root, "backend", ".git"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "backend", "subdir", ".git"), 0o755))
		require.Equal(t, []string{"backend"}, discoverChildRepos(root))
	})

	t.Run("skips excluded directories", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// A repo inside node_modules must not be discovered.
		require.NoError(t, os.MkdirAll(filepath.Join(root, "node_modules", "some-pkg", ".git"), 0o755))
		// A real repo alongside it.
		require.NoError(t, os.MkdirAll(filepath.Join(root, "app", ".git"), 0o755))
		require.Equal(t, []string{"app"}, discoverChildRepos(root))
	})

	t.Run("skips hidden directories", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".config", "thing", ".git"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "visible", ".git"), 0o755))
		require.Equal(t, []string{"visible"}, discoverChildRepos(root))
	})

	t.Run("respects max depth", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// Deeper than repoDiscoveryMaxDepth: should not be found.
		deep := root
		for i := 0; i <= repoDiscoveryMaxDepth+1; i++ {
			deep = filepath.Join(deep, "lvl"+string(rune('a'+i)))
		}
		require.NoError(t, os.MkdirAll(filepath.Join(deep, ".git"), 0o755))
		require.Empty(t, discoverChildRepos(root))
	})

	t.Run("empty workspace returns nothing", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, discoverChildRepos(t.TempDir()))
	})
}

func TestResolveRepoTarget(t *testing.T) {
	t.Parallel()

	newWorkspace := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "backend", ".git"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "plain"), 0o755))
		return root
	}

	t.Run("empty repo resolves to workspace root", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		got, err := resolveRepoTarget(root, "")
		require.NoError(t, err)
		require.Equal(t, root, got)
	})

	t.Run("whitespace-only repo resolves to workspace root", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		got, err := resolveRepoTarget(root, "   ")
		require.NoError(t, err)
		require.Equal(t, root, got)
	})

	t.Run("valid child repo resolves to absolute path", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		got, err := resolveRepoTarget(root, "backend")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(root, "backend"), got)
	})

	t.Run("missing repo returns error listing discovered repos", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		_, err := resolveRepoTarget(root, "nonexistent")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not a git repository")
		require.Contains(t, err.Error(), "backend")
	})

	t.Run("existing dir that is not a repo returns error", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		_, err := resolveRepoTarget(root, "plain")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not a git repository")
	})

	t.Run("absolute path is rejected", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		_, err := resolveRepoTarget(root, "/etc/passwd")
		require.Error(t, err)
		require.Contains(t, err.Error(), "relative path")
	})

	t.Run("path escaping workspace is rejected", func(t *testing.T) {
		t.Parallel()
		root := newWorkspace(t)
		_, err := resolveRepoTarget(root, "../outside")
		require.Error(t, err)
		require.Contains(t, err.Error(), "outside the workspace")
	})
}
