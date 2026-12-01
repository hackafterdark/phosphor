package shell

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRunGitMetadataWriteProtection pins that repository metadata (.git) is
// read-only for confined children: shell redirects may not plant hooks or
// rewrite git config, while reads and git commands themselves keep working.
func TestRunGitMetadataWriteProtection(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".git", "hooks"), 0o755))

	for _, cmd := range []string{
		"echo x > .git/hooks/pre-commit",
		"echo x > .git/config",
		"echo x >> .git/COMMIT_EDITMSG",
		"echo x > \"$WS/.git/config\"",
		// File-mutating programs reach .git through side effects, not
		// redirects; the argv gate must catch them too.
		"rm .git/index.lock",
		"rm -f .git/HEAD",
		"mv .git/config .git/config.bak",
		"cp .git/config .git/config.bak",
		"touch .git/FETCH_HEAD",
		"mkdir .git/hooks.tmp",
		// In-place interpreters rewrite their file operands; the argv
		// gate must treat the in-place flag as a write.
		"sed -i s/x/y/ .git/config",
		"sed -i.bak s/x/y/ .git/config",
		"sed --in-place s/x/y/ .git/config",
		"perl -pi -e s/x/y/ .git/config",
		"perl -i.bak -pe s/x/y/ .git/config",
	} {
		err := Run(t.Context(), RunOptions{
			Command:   cmd,
			Cwd:       workspace,
			Workspace: workspace,
			Env:       []string{"WS=" + filepath.ToSlash(workspace)},
		})
		require.Error(t, err, cmd)
		require.Contains(t, err.Error(), "repository metadata", cmd)
	}

	// Ordinary in-workspace writes are unaffected.
	err := Run(t.Context(), RunOptions{
		Command:   "echo x > notes.txt",
		Cwd:       workspace,
		Workspace: workspace,
	})
	if err != nil {
		require.NotContains(t, err.Error(), "repository metadata", err.Error())
	}

	// Reads of .git stay available: cd into it and cat-ing refs are not
	// writes, and the guard must not refuse them.
	for _, cmd := range []string{
		"cd .git && ls",
		"cat .git/HEAD",
		// sed without an in-place flag is a reader: its transformed
		// text goes to stdout, so the fence must not refuse it.
		"sed s/x/y/ .git/config",
	} {
		err := Run(t.Context(), RunOptions{
			Command:   cmd,
			Cwd:       workspace,
			Workspace: workspace,
		})
		if err != nil {
			require.NotContains(t, err.Error(), "repository metadata", cmd+": "+err.Error())
		}
	}
}

func TestRunConfigFileWriteProtection(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".phosphor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "phosphor.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".phosphor", "phosphor.json"), []byte("{}\n"), 0o644))

	for _, cmd := range []string{
		"echo x > phosphor.json",
		"echo x > .phosphor/phosphor.json",
		"echo x >> phosphor.json",
		"echo x > \"$WS/phosphor.json\"",
		"echo x > \"$WS/.phosphor/phosphor.json\"",
	} {
		err := Run(t.Context(), RunOptions{
			Command:   cmd,
			Cwd:       workspace,
			Workspace: workspace,
			Env:       []string{"WS=" + filepath.ToSlash(workspace)},
		})
		require.Error(t, err, cmd)
		require.Contains(t, err.Error(), "configuration file", cmd)
	}

	// Reads of the config file stay unrestricted.
	for _, cmd := range []string{
		"cat phosphor.json",
		"cat < .phosphor/phosphor.json",
	} {
		err := Run(t.Context(), RunOptions{
			Command:   cmd,
			Cwd:       workspace,
			Workspace: workspace,
		})
		if err != nil {
			require.NotContains(t, err.Error(), "configuration file", cmd)
		}
	}

	// Ordinary in-workspace writes are unaffected.
	err := Run(t.Context(), RunOptions{
		Command:   "echo x > notes.txt",
		Cwd:       workspace,
		Workspace: workspace,
	})
	if err != nil {
		require.NotContains(t, err.Error(), "configuration file", err.Error())
	}
}
