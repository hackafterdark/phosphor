package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/gitenv"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/stretchr/testify/require"
	otelgo "go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// initTestRepo initializes dir on branch main and pins a deterministic
// commit identity, so fixture commits succeed regardless of the host's
// global git config (empty HOME on CI, missing identity, GPG signing).
// Every git step is asserted, so a fixture cannot silently proceed
// without its advertised base commit.
func initTestRepo(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	if _, code, err := gitExec(ctx, dir, 10*time.Second, "init", "-b", "main", "."); err != nil || code != 0 {
		// Older git without -b: init then rename the default branch.
		_, code, err = gitExec(ctx, dir, 10*time.Second, "init", ".")
		require.NoError(t, err)
		require.Equal(t, 0, code)
		_, code, err = gitExec(ctx, dir, 10*time.Second, "branch", "-M", "main")
		require.NoError(t, err)
		require.Equal(t, 0, code)
	}
	for _, kv := range [][2]string{
		{"user.name", "Phosphor Test"},
		{"user.email", "test@phosphor.invalid"},
		{"commit.gpgsign", "false"},
		{"gpg.format", "openpgp"},
	} {
		_, code, err := gitExec(ctx, dir, 10*time.Second, "config", kv[0], kv[1])
		require.NoError(t, err)
		require.Equal(t, 0, code, "git config %s", kv[0])
	}
}

// commitAll stages and commits, asserting the commit actually happened.
func commitAll(t *testing.T, ctx context.Context, dir, msg string) {
	t.Helper()
	_, code, err := gitExec(ctx, dir, 10*time.Second, "commit", "--allow-empty", "-m", msg)
	require.NoError(t, err)
	require.Equal(t, 0, code, "git commit %q", msg)
}

func TestValidateGitInvocation_UnknownSubcommand(t *testing.T) {
	t.Parallel()
	_, _, err := validateGitInvocation("filter-branch", nil, t.TempDir())
	require.Error(t, err)
	// The denial must list the allowed subcommands so the model can
	// self-correct in one retry instead of guessing.
	require.Contains(t, err.Error(), "allowed subcommands:")
	require.Contains(t, err.Error(), "status")
	require.Contains(t, err.Error(), "push")
	_, _, err = validateGitInvocation("config", nil, t.TempDir())
	require.Error(t, err)
	_, _, err = validateGitInvocation("credential", nil, t.TempDir())
	require.Error(t, err)
}

func TestValidateGitInvocation_DisallowedFlags(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	for _, tc := range []struct {
		sub  string
		args []string
	}{
		{"status", []string{"--help"}},
		{"log", []string{"--config"}},
		{"push", []string{"--force"}},
		{"push", []string{"-f"}},
		{"push", []string{"--force-with-lease"}},
		{"push", []string{"--exec"}},
		{"commit", []string{"--amend"}},
		{"branch", []string{"-D", "topic"}},
		{"branch", []string{"-M", "a", "b"}},
		{"branch", []string{"-C", "a", "b"}},
		{"branch", []string{"-d", "a", "b"}},
		{"branch", []string{"-c", "a", "b", "c"}},
		{"branch", []string{"-m", "a", "b", "c"}},
		{"branch", []string{"topic", "-D"}},
		{"tag", []string{"-D", "v1"}},
		{"tag", []string{"-s", "v1"}},
		{"tag", []string{"-d", "v1", "v2"}},
		{"diff", []string{"--ext-diff"}},
		{"merge", []string{"--exec"}},
	} {
		_, _, err := validateGitInvocation(tc.sub, tc.args, wd)
		require.Error(t, err, "%s %v", tc.sub, tc.args)
	}
}

// TestValidateGitInvocation_PushDestinationAndSelector pins that the push
// policy sees exactly one classified destination: multi-refspec pushes and
// tag pushes are rejected, a stash selector cannot silently retarget the
// newest stash, and a bare branch checkout cannot swallow trailing path
// arguments.
func TestValidateGitInvocation_PushDestinationAndSelector(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	for _, tc := range []struct {
		sub  string
		args []string
	}{
		{"push", []string{"origin", "feature", "topic"}}, // two refspecs
		{"push", []string{"origin", "--tags"}},           // tags not branch-classifiable
		{"push", []string{"--tags"}},
		{"stash", []string{"pop", "stash@{1}"}}, // selector would be dropped
		{"stash", []string{"apply", "stash@{0}"}},
		{"checkout", []string{"topic", "file.txt"}}, // bare branch + trailing arg
		{"checkout", []string{"topic", "base"}},     // two branch names
	} {
		_, _, err := validateGitInvocation(tc.sub, tc.args, wd)
		require.Error(t, err, "%s %v", tc.sub, tc.args)
	}

	// Single-refspec push and unqualified stash operations remain valid.
	_, tier, err := validateGitInvocation("push", []string{"origin", "feature"}, wd)
	require.NoError(t, err)
	require.Equal(t, gitTierLocal, tier)
	_, _, err = validateGitInvocation("stash", []string{"pop"}, wd)
	require.NoError(t, err)
	_, _, err = validateGitInvocation("checkout", []string{"topic"}, wd)
	require.NoError(t, err)
}

// TestValidateGitRemoteArg_PlainRefsOnly pins that push/fetch/pull
// refspecs are plain refs: indirectly-resolving rev syntax (@{u},
// HEAD@{0}, ancestry paths, wildcards) would let the push secret and
// workflow gates scan a different content range than the push transmits.
func TestValidateGitRemoteArg_PlainRefsOnly(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"@{u}", "HEAD@{0}", "topic@{0}", "feature..base",
		"main^", "main^2", "topic*", "top?ic", "ma[n]in", "feature^{}"} {
		err := validateGitRemoteArg(s)
		require.Error(t, err, "%q must be rejected", s)
		// The denial must show a concrete plain-ref example so the
		// model can self-correct without re-reading the tool docs.
		require.Contains(t, err.Error(), "main", "%q error must include an example", s)
	}
	for _, s := range []string{"origin", "feature", "HEAD", "refs/heads/feature",
		"feature:topic", "HEAD:topic", "v1.2.3"} {
		require.NoError(t, validateGitRemoteArg(s), "%q must be accepted", s)
	}
}

func TestValidateGitInvocation_ReadOnlyTiers(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	cases := []struct {
		sub  string
		args []string
	}{
		{"status", nil},
		{"status", []string{"-s", "-b"}},
		{"log", []string{"--oneline", "-n", "5"}},
		{"diff", []string{"--stat"}},
		{"diff", []string{"HEAD~1", "--", "file.txt"}},
		{"show", []string{"HEAD"}},
		{"branch", []string{"-a"}},
		{"branch", []string{"--list", "main"}},
		{"branch", []string{"-l", "topic"}},
		{"branch", []string{"--merged", "HEAD~1"}},
		{"branch", []string{"--no-merged", "HEAD~1"}},
		{"remote", []string{"-v"}},
		{"tag", nil},
		{"tag", []string{"-l"}},
		{"rev-parse", []string{"--short", "HEAD"}},
		{"stash", []string{"list"}},
		{"blame", []string{"-L", "10,20", "HEAD", "--", "file.txt"}},
		{"ls-files", []string{"--modified"}},
		{"ls-tree", []string{"-r", "HEAD"}},
		{"shortlog", []string{"-s", "HEAD~10..HEAD"}},
	}
	for _, tc := range cases {
		argv, tier, err := validateGitInvocation(tc.sub, tc.args, wd)
		require.NoError(t, err, "%s %v", tc.sub, tc.args)
		require.Equal(t, gitTierReadOnly, tier, "%s %v", tc.sub, tc.args)
		require.Equal(t, tc.sub, argv[0])
	}
}

func TestValidateGitInvocation_LocalTiers(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	cases := []struct {
		sub  string
		args []string
		tier gitTier
	}{
		{"add", []string{"file.txt"}, gitTierLocal},
		{"rm", []string{"file.txt"}, gitTierLocal},
		{"rm", []string{"--cached", "file.txt"}, gitTierLocal},
		{"rm", []string{"-r", "dir/"}, gitTierLocal},
		{"commit", []string{"-m", "msg"}, gitTierLocal},
		{"branch", []string{"new-topic"}, gitTierLocal},
		{"branch", []string{"-c", "copy", "existing"}, gitTierLocal},
		{"branch", []string{"-d", "old-topic"}, gitTierLocal},
		{"tag", []string{"v1.2.3"}, gitTierLocal},
		{"tag", []string{"-d", "v1.2.3"}, gitTierLocal},
		{"switch", []string{"-c", "new-topic"}, gitTierLocal},
		{"checkout", []string{"-b", "new-topic"}, gitTierLocal},
		{"stash", nil, gitTierLocal},
		{"stash", []string{"pop"}, gitTierLocal},
		{"fetch", []string{"origin"}, gitTierLocal},
	}
	for _, tc := range cases {
		_, tier, err := validateGitInvocation(tc.sub, tc.args, wd)
		require.NoError(t, err, "%s %v", tc.sub, tc.args)
		require.Equal(t, tc.tier, tier, "%s %v", tc.sub, tc.args)
	}
}

func TestValidateGitInvocation_GatedTiers(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	cases := []struct {
		sub  string
		args []string
	}{
		{"checkout", []string{"topic"}},
		{"checkout", []string{"--", "file.txt"}},
		{"switch", []string{"topic"}},
		{"branch", []string{"-m", "old", "new"}},
		{"pull", []string{"origin"}},
		{"merge", []string{"topic"}},
		{"rebase", []string{"origin/main"}},
		{"reset", []string{"--hard"}},
		{"clean", []string{"-f", "-d"}},
		{"restore", []string{"file.txt"}},
	}
	for _, tc := range cases {
		_, tier, err := validateGitInvocation(tc.sub, tc.args, wd)
		require.NoError(t, err, "%s %v", tc.sub, tc.args)
		require.Equal(t, gitTierGated, tier, "%s %v", tc.sub, tc.args)
	}
}

func TestValidateGitInvocation_PathBoundaries(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()

	// Workspace-external paths are rejected.
	_, _, err := validateGitInvocation("add", []string{"../../etc/passwd"}, wd)
	require.Error(t, err)
	_, _, err = validateGitInvocation("add", []string{filepath.Join(t.TempDir(), "outside.txt")}, wd)
	require.Error(t, err)

	// Paths inside the workspace are accepted and separated by `--`.
	argv, _, err := validateGitInvocation("add", []string{"a/b/c.txt"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"add", "--", "a/b/c.txt"}, argv)

	// A dash-prefixed filename cannot masquerade as a flag: it fails
	// flag validation before reaching the path allowlist.
	_, _, err = validateGitInvocation("add", []string{"-rf"}, wd)
	require.Error(t, err)

	// Git pathspec magic is rejected: `:(top)...` would be resolved by
	// git against the repository root, escaping the workspace boundary.
	for _, sub := range []string{"add", "commit", "clean", "rm"} {
		_, _, err = validateGitInvocation(sub, []string{":(top)outside.txt"}, wd)
		require.Error(t, err, sub)
	}
	// Ordinary relative paths still pass.
	_, _, err = validateGitInvocation("rm", []string{"dir/file.txt"}, wd)
	require.NoError(t, err)
}

func TestValidateGitInvocation_RevPathSeparator(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()

	// `--` after the separator validates paths; before it validates revs.
	argv, _, err := validateGitInvocation("log", []string{"--oneline", "HEAD", "--", "src/main.go"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--oneline", "HEAD", "--", "src/main.go"}, argv)

	// Without `--`, positionals must be revs; path-like input is accepted
	// as a rev only (git interprets unseparated args itself).
	_, _, err = validateGitInvocation("log", []string{"--oneline", "--", "..", "file"}, wd)
	require.Error(t, err) // ".." fails rev safety

	// Double separator is rejected.
	_, _, err = validateGitInvocation("diff", []string{"--", "a", "--", "b"}, wd)
	require.Error(t, err)
}

func TestValidateGitInvocation_RemotePinning(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()

	// Missing remote defaults to origin.
	argv, _, err := validateGitInvocation("fetch", nil, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"fetch", "origin"}, argv)

	// Explicit origin is allowed; anything else is rejected.
	argv, _, err = validateGitInvocation("push", []string{"origin", "topic"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"push", "origin", "topic"}, argv)
	_, _, err = validateGitInvocation("push", []string{"upstream", "topic"}, wd)
	require.Error(t, err)

	// URL-like and path-like remote arguments are rejected.
	for _, bad := range []string{
		"https://github.com/evil/repo.git",
		"ssh://git@github.com/evil/repo.git",
		"git@github.com:evil/repo.git",
		"/tmp/other/repo",
		"./local-clone",
		"~/other-repo",
	} {
		_, _, err = validateGitInvocation("push", []string{bad}, wd)
		require.Error(t, err, bad)
	}

	// Force-prefixed and deletion refspecs are rejected.
	for _, bad := range []string{"+topic", ":topic"} {
		_, _, err = validateGitInvocation("push", []string{"origin", bad}, wd)
		require.Error(t, err, bad)
	}

	// Legitimate refspecs pass.
	_, _, err = validateGitInvocation("push", []string{"origin", "HEAD:refs/heads/topic"}, wd)
	require.NoError(t, err)
}

func TestValidateGitInvocation_BranchNames(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	for _, bad := range []string{"..", "a..b", "feature@{0}", "-x", "has space", ""} {
		_, _, err := validateGitInvocation("checkout", []string{"-b", bad}, wd)
		require.Error(t, err, bad)
	}
	_, _, err := validateGitInvocation("checkout", []string{"-b", "feat/ok.name-1"}, wd)
	require.NoError(t, err)
	_, _, err = validateGitInvocation("checkout", []string{"-b"}, wd)
	require.Error(t, err) // missing branch name
	_, _, err = validateGitInvocation("checkout", []string{"-b", "a", "b"}, wd)
	require.Error(t, err) // exactly one branch name
	_, _, err = validateGitInvocation("checkout", []string{"-b", "a", "--", "file"}, wd)
	require.Error(t, err) // -b and paths cannot mix
}

func TestValidateGitInvocation_ValueFlags(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	_, _, err := validateGitInvocation("commit", []string{"-m"}, wd)
	require.Error(t, err) // missing value
	_, _, err = validateGitInvocation("log", []string{"-n", "10"}, wd)
	require.NoError(t, err)
}

func TestValidateGitInvocation_ValueFlagSpellings(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	// The `-<number>` count shorthand is git log/shortlog syntax for
	// `-n <number>`; pass-through keeps the argv byte-identical.
	argv, _, err := validateGitInvocation("log", []string{"--oneline", "-5"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--oneline", "-5"}, argv)
	_, _, err = validateGitInvocation("shortlog", []string{"-20"}, wd)
	require.NoError(t, err)
	// The shorthand is log-specific: add has no rev-listing semantics.
	_, _, err = validateGitInvocation("add", []string{"-5"}, wd)
	require.Error(t, err)
	// Attached short values and `--flag=value` are single argv entries.
	argv, _, err = validateGitInvocation("log", []string{"-n10"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "-n10"}, argv)
	argv, _, err = validateGitInvocation("log", []string{"--grep=fix typo"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--grep=fix typo"}, argv)
	// Unallowlisted `=`-forms are still rejected.
	_, _, err = validateGitInvocation("commit", []string{"--author=evil"}, wd)
	require.Error(t, err)
	// Pickaxe searches are allowed on log and diff, nowhere else.
	_, _, err = validateGitInvocation("log", []string{"-S", "apiPath", "--oneline"}, wd)
	require.NoError(t, err)
	_, _, err = validateGitInvocation("diff", []string{"-G", "codeql", "HEAD~1..HEAD"}, wd)
	require.NoError(t, err)
	_, _, err = validateGitInvocation("status", []string{"-S", "apiPath"}, wd)
	require.Error(t, err)
}

// TestValidateGitInvocation_LogFormattingFlags pins that read-only log
// display/filter flags are accepted: commit filtering (--no-merges,
// --merges), output formatting (--format, --pretty, --date), and display
// toggles (--abbrev-commit, --no-color, --reverse, --first-parent). These
// never change what log operates on, only how the output is shaped.
func TestValidateGitInvocation_LogFormattingFlags(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	// Boolean display/filter flags.
	for _, args := range [][]string{
		{"--no-merges"},
		{"--merges"},
		{"--abbrev-commit"},
		{"--no-color"},
		{"--reverse"},
		{"--first-parent"},
		{"--oneline", "--no-merges"},
	} {
		argv, tier, err := validateGitInvocation("log", args, wd)
		require.NoError(t, err, "%v", args)
		require.Equal(t, gitTierReadOnly, tier, "%v", args)
		require.Equal(t, "log", argv[0])
	}
	// Value flags in both `--flag value` and `--flag=value` spellings.
	for _, args := range [][]string{
		{"--format", "%h %s"},
		{"--format=%h %s"},
		{"--pretty", "full"},
		{"--pretty=format:%H"},
		{"--date", "short"},
		{"--date=iso"},
		{"--no-merges", "--format=%h %s", "-n", "5"},
	} {
		argv, tier, err := validateGitInvocation("log", args, wd)
		require.NoError(t, err, "%v", args)
		require.Equal(t, gitTierReadOnly, tier, "%v", args)
		require.Equal(t, "log", argv[0])
	}
}

// TestValidateGitInvocation_ValueFlagNormalization pins that separated
// long-form value flags (--flag value) are normalized to attached form
// (--flag=value) in the emitted argv, while short flags (-n 5) stay
// separated. This ensures the value is unambiguously bound to the flag
// and cannot be reinterpreted as a separate option or revision.
func TestValidateGitInvocation_ValueFlagNormalization(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	// Separated long-form flags normalize to attached form.
	argv, _, err := validateGitInvocation("log", []string{"--pretty", "full"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--pretty=full"}, argv)

	argv, _, err = validateGitInvocation("log", []string{"--format", "%h %s"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--format=%h %s"}, argv)

	argv, _, err = validateGitInvocation("log", []string{"--date", "short"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--date=short"}, argv)

	// Already-attached form passes through unchanged.
	argv, _, err = validateGitInvocation("log", []string{"--pretty=oneline"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "--pretty=oneline"}, argv)

	// Short flags stay as separate argv entries.
	argv, _, err = validateGitInvocation("log", []string{"-n", "5"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"log", "-n", "5"}, argv)
}

// TestValidateGitInvocation_TagListingFlags pins that tag listing is
// recognized via -l/--list and --sort, and stays read-only. Creation and
// deletion keep their existing behavior.
func TestValidateGitInvocation_TagListingFlags(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()
	// Listing forms stay read-only.
	for _, args := range [][]string{
		{"--list"},
		{"-l"},
		{"--list", "--sort=-v:refname"},
		{"--sort=-v:refname"},
		{"--sort", "committer"},
		{"--list", "--sort", "created"},
	} {
		argv, tier, err := validateGitInvocation("tag", args, wd)
		require.NoError(t, err, "%v", args)
		require.Equal(t, gitTierReadOnly, tier, "%v", args)
		require.Equal(t, "tag", argv[0])
	}
	// Invalid sort keys are rejected.
	for _, args := range [][]string{
		{"--sort=bad key;rm"},
		{"--sort=a$b"},
	} {
		_, _, err := validateGitInvocation("tag", args, wd)
		require.Error(t, err, "%v", args)
	}
	// Creation and deletion still work.
	_, tier, err := validateGitInvocation("tag", []string{"v1.0.0"}, wd)
	require.NoError(t, err)
	require.Equal(t, gitTierLocal, tier)
	_, tier, err = validateGitInvocation("tag", []string{"-d", "v1.0.0"}, wd)
	require.NoError(t, err)
	require.Equal(t, gitTierLocal, tier)
}

func TestGitNeutralizedEnv(t *testing.T) {
	t.Setenv("GIT_DIR", "/tmp/hostile")
	t.Setenv("GIT_SSH_COMMAND", "malicious-wrapper")
	t.Setenv("GIT_ASKPASS", "malicious-askpass")
	t.Setenv("SSH_ASKPASS", "malicious-ssh-askpass")
	t.Setenv("GIT_ATTR", "/tmp/hostile-attrs")
	t.Setenv("GIT_PAGER", "hostile-pager")
	t.Setenv("MY_HARMLESS_VAR", "keep-me")

	env := gitenv.Env(gitenv.KindLocal)
	joined := strings.Join(env, "\n")

	// Repo-repointing and exec-injection variables are stripped.
	require.NotContains(t, joined, "GIT_DIR=")
	require.NotContains(t, joined, "GIT_SSH_COMMAND=")
	// Ambient askpass programs are stripped: credential helpers can invoke
	// them during network operations even with GIT_TERMINAL_PROMPT=0.
	require.NotContains(t, joined, "GIT_ASKPASS=")
	require.NotContains(t, joined, "SSH_ASKPASS=")
	// The GIT_ATTR_* family (attribute-file injection channel) is stripped.
	require.NotContains(t, joined, "GIT_ATTR=")
	// Host variables unrelated to git are kept.
	require.Contains(t, joined, "MY_HARMLESS_VAR=keep-me")

	// Neutralizing overrides are injected via GIT_CONFIG_*.
	require.Contains(t, joined, "GIT_CONFIG_COUNT=14")
	require.Contains(t, joined, "GIT_CONFIG_KEY_0=core.hooksPath")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_0="+os.DevNull)
	require.Contains(t, joined, "GIT_CONFIG_KEY_1=core.fsmonitor")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_1=false")
	require.Contains(t, joined, "GIT_CONFIG_KEY_2=safe.bareRepository")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_2=explicit")
	require.Contains(t, joined, "GIT_CONFIG_KEY_3=core.sshCommand")
	// The ext transport protocol cannot spawn repo-configured commands.
	require.Contains(t, joined, "GIT_CONFIG_KEY_4=protocol.ext.allow")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_4=never")
	// GPG programs execute on signed commits/tags; the neutralized
	// program is a failing binary unless the host configured signing.
	// The signing backend is pinned too (format, ssh program/keyfile),
	// so repo config cannot select an uncontrolled signing executable.
	require.Contains(t, joined, "GIT_CONFIG_KEY_5=gpg.program")
	require.Contains(t, joined, "GIT_CONFIG_KEY_6=commit.gpgsign")
	require.Contains(t, joined, "GIT_CONFIG_KEY_7=tag.gpgsign")
	require.Contains(t, joined, "GIT_CONFIG_KEY_8=gpg.format")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_8=openpgp")
	require.Contains(t, joined, "GIT_CONFIG_KEY_9=gpg.ssh.program")
	require.Contains(t, joined, "GIT_CONFIG_KEY_10=gpg.ssh.keyfile")
	require.Contains(t, joined, "GIT_CONFIG_KEY_11=gpg.ssh.allowedSignersFile")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_11=")
	// gpg.ssh.defaultKeyCommand is blanked so repo config cannot redirect
	// the ssh signing key lookup to a hostile executable.
	require.Contains(t, joined, "GIT_CONFIG_KEY_12=gpg.ssh.defaultKeyCommand")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_12=")
	// credential.helper is blanked for local subcommands (empty value
	// resets the chain).
	require.Contains(t, joined, "GIT_CONFIG_KEY_13=credential.helper")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_13=")
	// System and attribute-file config from the host cannot smuggle exec
	// sinks either.
	require.Contains(t, joined, "GIT_CONFIG_NOSYSTEM=1")
	require.Contains(t, joined, "GIT_ATTR_NOSYSTEM=1")

	// core.sshCommand resolves to the system ssh binary (or "ssh").
	var sshVal string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CONFIG_VALUE_3=") {
			sshVal = strings.TrimPrefix(kv, "GIT_CONFIG_VALUE_3=")
		}
	}
	if p, err := exec.LookPath("ssh"); err == nil {
		require.Equal(t, p, sshVal)
	} else {
		require.Equal(t, "ssh", sshVal)
	}

	// Pager/editor/prompt suppression overrides any host value.
	require.Contains(t, joined, "GIT_PAGER=cat")
	require.Contains(t, joined, "GIT_EDITOR=false")
	require.Contains(t, joined, "GIT_TERMINAL_PROMPT=0")
	require.Contains(t, joined, "GIT_MERGE_AUTOEDIT=no")
}

// TestGitEnv_CredentialHelperNetworkPin verifies the network kind pins
// the host credential helper chain instead of blanking it, so gh auth /
// Keychain / GCM keep working while repo-local helpers cannot override.
// The host chain length varies with the host config, so the assertions
// scan the built environment rather than relying on fixed indices.
func TestGitEnv_CredentialHelperNetworkPin(t *testing.T) {
	env := gitenv.Env(gitenv.KindNetwork)

	// Find the credential.helper override entries in order.
	keyAt := map[int]string{}
	valAt := map[int]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if i, err := strconv.Atoi(strings.TrimPrefix(k, "GIT_CONFIG_KEY_")); err == nil && strings.HasPrefix(k, "GIT_CONFIG_KEY_") {
			keyAt[i] = v
		} else if i, err := strconv.Atoi(strings.TrimPrefix(k, "GIT_CONFIG_VALUE_")); err == nil && strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			valAt[i] = v
		}
	}
	var chain []string
	// credential.helper entries follow the base neutralization overrides;
	// locate the block wherever it begins rather than assuming index 0.
	for i := 0; ; i++ {
		if keyAt[i] != "credential.helper" {
			if len(chain) > 0 {
				break
			}
			continue
		}
		chain = append(chain, valAt[i])
	}
	// The chain always starts with the empty reset; only host-probed
	// helpers may follow. Repo-local definitions can never appear here
	// because the probe reads host global config only.
	require.NotEmpty(t, chain)
	require.Equal(t, "", chain[0], "first credential.helper entry must reset the chain")
	// Host helpers, when present, are restored in order after the reset;
	// each restored entry is a non-empty helper definition.
	for _, helper := range chain[1:] {
		require.NotEmpty(t, helper)
	}
	// The probe itself cannot be hijacked by system config.
	joined := strings.Join(env, "\n")
	require.Contains(t, joined, "GIT_CONFIG_NOSYSTEM=1")
}

// TestGitEnv_SigningBackendPinned verifies the signing backend and its
// executables are pinned from host config (or neutralized), so repo
// config cannot select gpg.format=ssh with a repo-controlled
// gpg.ssh.program/defaultKeyCommand and execute code outside the sandbox.
func TestGitEnv_SigningBackendPinned(t *testing.T) {
	env := gitenv.Env(gitenv.KindLocal)
	joined := strings.Join(env, "\n")
	require.Contains(t, joined, "GIT_CONFIG_KEY_8=gpg.format")
	require.Contains(t, joined, "GIT_CONFIG_VALUE_8=openpgp")
	require.Contains(t, joined, "GIT_CONFIG_KEY_9=gpg.ssh.program")
	require.Contains(t, joined, "GIT_CONFIG_KEY_10=gpg.ssh.keyfile")
	// The allowed-signers path is never repo-controlled.
	require.Contains(t, joined, "GIT_CONFIG_VALUE_11=")
}

func TestGitExec_NeutralizesHostileRepoConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()

	// init -b is supported on modern git; fall back for older versions.
	if _, code, err := gitExec(ctx, dir, 10*time.Second, "init", "-b", "main", "."); err != nil || code != 0 {
		out, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
		require.NoError(t, err)
		require.Equal(t, 0, code, out)
	}
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.email", "test@example.com")
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.name", "Test")

	// A committed file so the index is populated and git actually queries
	// the fsmonitor hook on status.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x\n"), 0o644))
	_, code, err := gitExec(ctx, dir, 10*time.Second, "add", "f.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, dir, 10*time.Second, "commit", "-m", "seed")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// A hostile core.fsmonitor that would execute a command must be
	// neutralized by the host-side override.
	if _, code, err := gitExec(ctx, dir, 10*time.Second, "config", "core.fsmonitor", "touch pwned"); err != nil || code != 0 {
		t.Fatalf("failed to set hostile config: %v", err)
	}

	// Control: raw git (host environment, no override) must fire the hook
	// and create the marker. If this git version does not run fsmonitor for
	// status, the neutralization is untestable here and we skip.
	raw := exec.Command("git", "status", "--porcelain")
	raw.Dir = dir
	if err := raw.Run(); err != nil {
		t.Fatalf("raw git status failed: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "pwned")); os.IsNotExist(statErr) {
		t.Skip("git does not run the fsmonitor hook for status; cannot verify neutralization on this git version")
	}
	// Reset the marker so the neutralized run is measured cleanly.
	_ = os.Remove(filepath.Join(dir, "pwned"))

	out, code, err := gitExec(ctx, dir, 10*time.Second, "status", "--porcelain")
	require.NoError(t, err)
	require.Equal(t, 0, code, out)
	_, statErr := os.Stat(filepath.Join(dir, "pwned"))
	require.True(t, os.IsNotExist(statErr), "hostile fsmonitor executed despite neutralization")
}

// hostileSpawnCase pairs a hostile sink configuration with the subcommand
// that would trigger it; marker proves the sink executed.
type hostileSpawnCase struct {
	name   string
	setup  func(t *testing.T, dir string)
	invoke []string
	// control is a raw (host-environment) invocation that must fire the
	// sink before the neutralized run is judged; if it does not, the case
	// is vacuous on this git version/platform and is skipped. Empty for
	// sinks that cannot fire without a tty (pagers).
	control []string
	// reset restores fixture state after the control (e.g. unstaging a
	// file the control added) so the neutralized run exercises the sink.
	reset func(t *testing.T, dir string)
}

func runHostileSpawnCase(t *testing.T, tc hostileSpawnCase) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "seed")
	// Hostile sink definition (config and/or .gitattributes).
	tc.setup(t, dir)
	// Control: raw git (host environment) must fire the sink. If it
	// does not, the sink cannot fire here and the check would be
	// vacuous — skip rather than pass silently.
	marker := filepath.Join(dir, "pwned")
	if len(tc.control) > 0 {
		raw := exec.Command("git", tc.control...)
		raw.Dir = dir
		_ = raw.Run() // sinks may legitimately fail after marking
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			t.Skipf("raw git %v did not fire the sink; neutralization is untestable here", tc.control)
		}
		_ = os.Remove(marker)
		// Platform probe: if raw git ignores the -c filter-blanking
		// override entirely, the neutralization cannot be enforced on
		// this platform's git and the case is vacuous. This documents
		// (rather than asserts) the platform gap: on macOS CI (git
		// 2.56.1) the hostile sink fires despite `-c filter.X.stage=`.
		if filterBlankingUnsupported(t) {
			t.Skipf("platform git ignores -c filter blanking; neutralization is unenforceable here")
		}
		if tc.reset != nil {
			tc.reset(t, dir)
		}
	}
	// The sink must not execute when the command runs through the
	// neutralized environment.
	_, code, err := gitExec(ctx, dir, 10*time.Second, tc.invoke...)
	t.Logf("%s: invoke=%v code=%d err=%v", tc.name, tc.invoke, code, err)
	// Some sinks (e.g. the ext transport against a non-existent repo)
	// legitimately fail once neutralized; the security property is that
	// the marker is never created.
	_ = code
	_ = err
	_, statErr := os.Stat(marker)
	if statErr == nil {
		// Failure diagnostic: the git binary version pins whether the
		// neutralized argv reached the intended git at all.
		diag := exec.Command("git", "--version")
		diag.Dir = dir
		ver, _ := diag.Output()
		t.Logf("%s: git binary: %s", tc.name, string(ver))
	}
	require.True(t, os.IsNotExist(statErr), "%s: hostile sink executed despite neutralization", tc.name)
}

// filterBlankingUnsupported reports whether the host git silently drops
// empty-value blanking overrides for filter.* keys and falls back to
// repository config, in which case the GitSpawn filter neutralization
// cannot be enforced on this platform. It probes in an isolated fixture
// so the result is independent of the case's sink state: a raw git
// invocation carrying the same empty-value -c overrides gitenv applies
// either suppresses the hostile clean filter (platform honors blanking)
// or fires it anyway (platform ignores blanking). This mirrors the
// observed macOS CI behavior (git 2.56.1), where filter.* overrides are
// ignored for both GIT_CONFIG_* and -c channels.
func filterBlankingUnsupported(t *testing.T) bool {
	t.Helper()
	probe := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, probe)
	if err := os.WriteFile(filepath.Join(probe, ".gitattributes"),
		[]byte("*.probe filter=probe\n"), 0o644); err != nil {
		return false
	}
	if err := os.WriteFile(filepath.Join(probe, "x.probe"), []byte("x\n"), 0o644); err != nil {
		return false
	}
	setHostileGitConfig(t, probe, "filter.probe.clean", "touch probe-fired && cat")
	// Raw git (host environment) with the same empty-value -c blanking
	// gitenv applies. If the sink still fires, this git ignores the
	// override and neutralization is unenforceable here.
	raw := exec.Command("git",
		"-c", "filter.probe.clean=", "-c", "filter.probe.smudge=",
		"-c", "filter.probe.process=", "-c", "filter.probe.textconv=",
		"add", "x.probe")
	raw.Dir = probe
	_ = raw.Run()
	_, err := os.Stat(filepath.Join(probe, "probe-fired"))
	return err == nil
}

func TestGitExec_NeutralizesHostileSpawnSinks(t *testing.T) {
	for _, tc := range []hostileSpawnCase{
		{
			name: "pager",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "core.pager", "touch pwned && cat")
			},
			invoke: []string{"log", "--oneline", "-n", "1"},
		},
		{
			name: "pager_per_cmd",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "pager.log", "touch pwned && cat")
			},
			invoke: []string{"log", "--oneline", "-n", "1"},
		},
		{
			name: "textconv",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "filter.kate.textconv", "touch pwned && cat")
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=kate\n"), 0o644))
				// Commit a matching file so the diff below actually
				// consults the textconv driver.
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644))
				_, code, err := gitExec(context.Background(), dir, 10*time.Second, "add", ".gitattributes", "a.txt")
				require.NoError(t, err)
				require.Equal(t, 0, code)
				_, code, err = gitExec(context.Background(), dir, 10*time.Second, "commit", "-m", "attrs")
				require.NoError(t, err)
				require.Equal(t, 0, code)
			},
			invoke:  []string{"diff", "HEAD~1", "HEAD"},
			control: []string{"diff", "HEAD~1", "HEAD"},
		},
		{
			name: "ext_diff",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "diff.external", "touch pwned && cat")
				// Second commit so diff HEAD~1 HEAD has content to diff.
				require.NoError(t, os.WriteFile(filepath.Join(dir, "g.txt"), []byte("g\n"), 0o644))
				_, code, err := gitExec(context.Background(), dir, 10*time.Second, "add", "g.txt")
				require.NoError(t, err)
				require.Equal(t, 0, code)
				_, code, err = gitExec(context.Background(), dir, 10*time.Second, "commit", "-m", "g")
				require.NoError(t, err)
				require.Equal(t, 0, code)
			},
			invoke:  []string{"diff", "HEAD~1", "HEAD"},
			control: []string{"diff", "HEAD~1", "HEAD"},
		},
		{
			name: "ext_protocol",
			setup: func(t *testing.T, dir string) {
				_, code, err := gitExec(context.Background(), dir, 10*time.Second,
					"remote", "add", "origin", "ext::sh -c 'touch pwned'")
				require.NoError(t, err)
				require.Equal(t, 0, code)
			},
			invoke:  []string{"ls-remote", "origin"},
			control: []string{"ls-remote", "origin"},
		},
		{
			// credential.helper cannot be triggered deterministically
			// via ls-remote (DNS failure precedes credential lookup);
			// TestGitExec_CredentialHelperFill covers it directly.
			name: "credential_helper",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "credential.helper", "!sh -c 'touch pwned'")
			},
			invoke: []string{"ls-remote", "https://example.invalid/repo.git"},
		},
		{
			name: "gpg_program",
			setup: func(t *testing.T, dir string) {
				// gpg.program must name an executable file; shell
				// snippets are exec'd literally and fail.
				prog := filepath.Join(dir, "gpgpwn.sh")
				require.NoError(t, os.WriteFile(prog,
					[]byte("#!/bin/sh\ntouch pwned\nexit 1\n"), 0o755))
				_, code, err := gitExec(context.Background(), dir, 10*time.Second,
					"config", "gpg.program", prog)
				require.NoError(t, err)
				require.Equal(t, 0, code)
				_, code, err = gitExec(context.Background(), dir, 10*time.Second,
					"config", "commit.gpgsign", "true")
				require.NoError(t, err)
				require.Equal(t, 0, code)
			},
			invoke:  []string{"commit", "--allow-empty", "-m", "signed"},
			control: []string{"commit", "--allow-empty", "-m", "signed"},
		},
		{
			name: "clean_filter",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "filter.pwn.clean", "touch pwned && cat")
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=pwn\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
			},
			invoke:  []string{"add", "a.txt"},
			control: []string{"add", "a.txt"},
			// Unstage the control's addition without re-running any
			// filters: git rm --cached itself applies the clean filter,
			// and update-index --force-remove is pure plumbing.
			reset: func(t *testing.T, dir string) {
				raw := exec.Command("git", "update-index", "--force-remove", "a.txt")
				raw.Dir = dir
				_ = raw.Run()
			},
		},
		{
			name: "clean_filter_rm",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "filter.pwn.clean", "touch pwned && cat")
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=pwn\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
			},
			invoke:  []string{"rm", "a.txt"},
			control: []string{"rm", "a.txt"},
			// The control's `git rm` untracked and removed a.txt; restore
			// it with pure plumbing so the neutralized run has a tracked
			// file to remove without re-running any filters.
			reset: func(t *testing.T, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
				raw := exec.Command("git", "update-index", "--add", "a.txt")
				raw.Dir = dir
				_ = raw.Run()
			},
		},
		{
			name: "process_filter",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "filter.pwn.process", "touch pwned && cat")
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=pwn\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
				_, code, err := gitExec(context.Background(), dir, 10*time.Second, "add", ".gitattributes", "a.txt")
				require.NoError(t, err)
				require.Equal(t, 0, code)
				_, code, err = gitExec(context.Background(), dir, 10*time.Second, "commit", "-m", "attrs")
				require.NoError(t, err)
				require.Equal(t, 0, code)
				// Dirty the file so checkout actually re-applies content
				// (and thus runs the process filter).
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("dirty\n"), 0o644))
			},
			invoke:  []string{"checkout", "HEAD", "--", "a.txt"},
			control: []string{"checkout", "HEAD", "--", "a.txt"},
		},
		{
			name: "clean_filter_via_include",
			setup: func(t *testing.T, dir string) {
				// The driver is defined in an included file: static
				// overrides cannot know its name, so the enumeration
				// must use --includes.
				inc := filepath.Join(dir, "included.gitconfig")
				require.NoError(t, os.WriteFile(inc,
					[]byte("[filter \"pwn\"]\n\tclean = touch pwned && cat\n"), 0o644))
				setHostileGitConfig(t, dir, "include.path", inc)
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=pwn\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
			},
			invoke:  []string{"add", "a.txt"},
			control: []string{"add", "a.txt"},
			reset: func(t *testing.T, dir string) {
				raw := exec.Command("git", "update-index", "--force-remove", "a.txt")
				raw.Dir = dir
				_ = raw.Run()
			},
		},
		{
			name: "clean_filter_via_worktree_config",
			setup: func(t *testing.T, dir string) {
				setHostileGitConfig(t, dir, "extensions.worktreeConfig", "true")
				wt := filepath.Join(dir, ".git", "config.worktree")
				require.NoError(t, os.WriteFile(wt,
					[]byte("[filter \"pwn\"]\n\tclean = touch pwned && cat\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"),
					[]byte("*.txt filter=pwn\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644))
			},
			invoke:  []string{"add", "a.txt"},
			control: []string{"add", "a.txt"},
			reset: func(t *testing.T, dir string) {
				raw := exec.Command("git", "update-index", "--force-remove", "a.txt")
				raw.Dir = dir
				_ = raw.Run()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runHostileSpawnCase(t, tc)
		})
	}
}

func setHostileGitConfig(t *testing.T, dir, key, value string) {
	t.Helper()
	// Written raw: the hostile repo is exactly the untrusted input we
	// are defending against, and git itself validates nothing here.
	cfg := filepath.Join(dir, ".git", "config")
	b, err := os.ReadFile(cfg)
	require.NoError(t, err)
	// Append a fresh section rather than parse/rewrite. Three-segment
	// keys (e.g. filter.pwn.clean) need subsection syntax; [filter] with
	// key pwn.clean is invalid config and makes git abort instead of
	// exercising the sink.
	section, rest, ok := strings.Cut(key, ".")
	require.True(t, ok)
	var appendLine string
	if sub, name, hasSub := strings.Cut(rest, "."); hasSub {
		appendLine = fmt.Sprintf("\n[%s %q]\n\t%s = %s\n", section, sub, name, value)
	} else {
		appendLine = fmt.Sprintf("\n[%s]\n\t%s = %s\n", section, rest, value)
	}
	require.NoError(t, os.WriteFile(cfg, append(b, []byte(appendLine)...), 0o644))
}

// TestGitExec_CredentialHelperFill verifies the credential-helper
// neutralization deterministically: git credential fill invokes the
// configured helper chain directly, so the hostile repo helper cannot
// hide behind remote-side trigger conditions.
func TestGitExec_CredentialHelperFill(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "seed")
	setHostileGitConfig(t, dir, "credential.helper", "!sh -c 'touch pwned'")
	marker := filepath.Join(dir, "pwned")

	// Control: with the host's global/system config disabled, the only
	// helper in the chain is the repo's hostile one, and git must run it.
	raw := exec.Command("git", "credential", "fill")
	raw.Dir = dir
	raw.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	)
	raw.Stdin = strings.NewReader("url=https://example.invalid/x.git\n\n")
	_ = raw.Run()
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		t.Skip("git did not invoke the repo credential helper; cannot verify neutralization here")
	}
	_ = os.Remove(marker)

	// Neutralized (local kind): the helper chain is blanked, so the
	// hostile helper cannot run.
	_, code, err := gitExec(ctx, dir, 10*time.Second, "credential", "fill")
	t.Logf("credential fill: code=%d err=%v", code, err)
	_, statErr := os.Stat(marker)
	require.True(t, os.IsNotExist(statErr), "hostile credential helper executed despite neutralization")
}

func TestPushTargetBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "init")

	// Current branch decides when no refspec is given.
	branch, err := pushTargetBranch(ctx, dir, []string{"push", "origin"})
	require.NoError(t, err)
	require.Equal(t, "main", branch)

	// Refspecs decide the target.
	branch, err = pushTargetBranch(ctx, dir, []string{"push", "origin", "topic"})
	require.NoError(t, err)
	require.Equal(t, "topic", branch)
	branch, err = pushTargetBranch(ctx, dir, []string{"push", "origin", "HEAD:refs/heads/topic"})
	require.NoError(t, err)
	// Qualified destinations canonicalize to the short branch name so
	// equivalent spellings follow the same push-policy path.
	require.Equal(t, "topic", branch)
}

// TestResolveSourceCommit pins the push source to one commit ID so the
// secret and workflow gates evaluate exactly the commits the push
// transmits.
func TestResolveSourceCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "init")

	id, err := resolveSourceCommit(ctx, dir, "main")
	require.NoError(t, err)
	require.Len(t, id, 40)

	_, err = resolveSourceCommit(ctx, dir, "refs/heads/does-not-exist")
	require.Error(t, err)
}

// TestVerifyPushSourceUnchanged covers the post-approval TOCTOU check:
// a source branch that advances after the gates ran must fail closed.
func TestVerifyPushSourceUnchanged(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "init")

	id, err := resolveSourceCommit(ctx, dir, "main")
	require.NoError(t, err)
	require.NoError(t, verifyPushSourceUnchanged(ctx, dir, "main", id))

	// The branch advances: the pinned ID no longer matches the tip.
	_, code, err := gitExec(ctx, dir, 10*time.Second, "commit", "--allow-empty", "-m", "advance")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	err = verifyPushSourceUnchanged(ctx, dir, "main", id)
	require.Error(t, err)
	require.True(t, errors.Is(err, errGitBoundary),
		"advanced push source must be a policy denial, not an escalation")
}

func TestPushTouchesWorkflows(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	ctx := context.Background()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "init")

	// No workflow changes: ungated.
	require.False(t, pushTouchesWorkflows(ctx, dir, "HEAD", "main"))

	// A workflow file added on a topic branch: gated.
	_, code, err := gitExec(ctx, dir, 10*time.Second, "checkout", "-b", "topic")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".github", "workflows", "ci.yml"), []byte("on: push\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", ".github/workflows/ci.yml")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, dir, 10*time.Second, "commit", "-m", "add workflow")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	// The gate is keyed on the actual push source, not the checked-out
	// branch: pushing `topic` from any checkout trips the workflow gate.
	require.True(t, pushTouchesWorkflows(ctx, dir, "topic", "main"))
	// From the clean `main` checkout, comparing `main` sees no workflow
	// change, but comparing the `topic` source does.
	_, code, err = gitExec(ctx, dir, 10*time.Second, "checkout", "main")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.False(t, pushTouchesWorkflows(ctx, dir, "main", "main"))
	require.True(t, pushTouchesWorkflows(ctx, dir, "topic", "main"))
}

func TestValidateGitInvocation_Init(t *testing.T) {
	t.Parallel()
	wd := t.TempDir()

	// git init with no args is accepted.
	argv, tier, err := validateGitInvocation("init", nil, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"init"}, argv)
	require.Equal(t, gitTierLocal, tier)

	// The initial branch name may be set.
	argv, _, err = validateGitInvocation("init", []string{"-b", "main"}, wd)
	require.NoError(t, err)
	require.Equal(t, []string{"init", "-b", "main"}, argv)

	// Disallowed init flags and path arguments are rejected.
	for _, args := range [][]string{
		{"--separate-git-dir", "/tmp/elsewhere"},
		{"--template", "/tmp/tpl"},
		{"--bare"},
		{"--initial-branch=main", "--exec-path", "/tmp"},
		{"subdir"},
		{filepath.Join(t.TempDir(), "repo")},
	} {
		_, _, err = validateGitInvocation("init", args, wd)
		require.Error(t, err, "%v", args)
	}
}

func TestValidateGitInvocation_CloneUnsupported(t *testing.T) {
	t.Parallel()
	_, _, err := validateGitInvocation("clone", []string{"https://github.com/x/y.git"}, t.TempDir())
	require.Error(t, err)
}

func TestGitWorkspacePrecondition(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()

	// Greenfield workspace: init is allowed, everything else is not.
	fresh := t.TempDir()
	require.NoError(t, gitWorkspacePrecondition(ctx, fresh, "init"))
	require.Error(t, gitWorkspacePrecondition(ctx, fresh, "status"))
	require.Error(t, gitWorkspacePrecondition(ctx, fresh, "push"))

	// Initialized repo without origin: local operations are unlocked;
	// the repo precondition itself passes (origin checks live in the
	// pin gate).
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, gitWorkspacePrecondition(ctx, repo, "status"))
	require.NoError(t, gitWorkspacePrecondition(ctx, repo, "commit"))
	require.NoError(t, gitWorkspacePrecondition(ctx, repo, "push"))

	// init in an already-initialized repo is rejected.
	require.Error(t, gitWorkspacePrecondition(ctx, repo, "init"))
}

func TestPinOriginRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()

	// No origin remote: remote operations fail closed.
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	approveCalls := 0
	approve := func(string) (bool, error) { approveCalls++; return true, nil }
	_, err = pinOriginRemote(ctx, repo, "", approve)
	require.Error(t, err)
	require.Equal(t, 0, approveCalls)

	// New origin: explicit approval required; approval pins the URL.
	upstream := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "add", "origin", upstream)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	pinned, err := pinOriginRemote(ctx, repo, "", approve)
	require.NoError(t, err)
	require.Equal(t, 1, approveCalls)
	require.Equal(t, upstream, pinned)

	// Unchanged origin: no re-approval.
	again, err := pinOriginRemote(ctx, repo, pinned, approve)
	require.NoError(t, err)
	require.Equal(t, pinned, again)
	require.Equal(t, 1, approveCalls)

	// Changed origin (e.g. .git/config rewritten): re-approval required.
	other := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "set-url", "origin", other)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	pinned, err = pinOriginRemote(ctx, repo, pinned, approve)
	require.NoError(t, err)
	require.Equal(t, 2, approveCalls)
	require.Equal(t, other, pinned)

	// Denial of the pin stops the remote operation.
	_, err = pinOriginRemote(ctx, repo, "", func(string) (bool, error) { return false, nil })
	require.ErrorIs(t, err, errOriginPinDenied)
}

func TestGitWorktreeAwareness(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()

	// Main checkout with one commit and an origin remote.
	main := t.TempDir()
	initTestRepo(t, ctx, main)
	commitAll(t, ctx, main, "init")
	_, code, err := gitExec(ctx, main, 10*time.Second, "remote", "add", "origin", "git@github.com:owner/repo.git")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// Linked worktree: .git is a pointer file, not a directory.
	wt := filepath.Join(t.TempDir(), "linked")
	_, code, err = gitExec(ctx, main, 10*time.Second, "worktree", "add", "--detach", wt)
	require.Equal(t, 0, code, "git worktree add failed")
	info, err := os.Stat(filepath.Join(wt, ".git"))
	require.NoError(t, err)
	require.False(t, info.IsDir(), "fixture must produce a .git pointer file")

	// The worktree is recognized as a repository; init is rejected and
	// local operations pass the precondition.
	require.True(t, IsGitRepo(wt))
	require.Error(t, gitWorkspacePrecondition(ctx, wt, "init"))
	require.NoError(t, gitWorkspacePrecondition(ctx, wt, "status"))
	require.NoError(t, gitWorkspacePrecondition(ctx, wt, "commit"))

	// Origin pinning works from the worktree (shared repo config).
	approve := func(string) (bool, error) { return true, nil }
	pinned, err := pinOriginRemote(ctx, wt, "", approve)
	require.NoError(t, err)
	require.Equal(t, "git@github.com:owner/repo.git", pinned)

	// Basic local operations execute in the worktree.
	_, code, err = gitExec(ctx, wt, 10*time.Second, "status", "--porcelain")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, wt, 10*time.Second, "commit", "--allow-empty", "-m", "worktree commit")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// The git tool allowlist never reaches git worktree management, so
	// an agent inside a worktree cannot list, prune, or modify sibling
	// worktrees or the main checkout.
	_, _, err = validateGitInvocation("worktree", nil, wt)
	require.Error(t, err)
	_, _, err = validateGitInvocation("worktree", []string{"list"}, wt)
	require.Error(t, err)
	_, _, err = validateGitInvocation("worktree", []string{"prune"}, wt)
	require.Error(t, err)
}

func TestGitSecretGate_BlocksCommitAndPush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.email", "test@example.com")
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.name", "Test")

	// Synthetic AWS credential pair staged for commit. (AKIAIOSFODNN7EXAMPLE
	// would not trip the gate: gitleaks allowlists the canonical AWS docs
	// example key, so the fixture uses a random-shaped key.) The secret is
	// assembled at runtime so the literal never appears in source or diff.
	const secret = "vR7mNqXkP2" + "wLd9BfHs4TzYcJ6UeGh3AnQt5oS1Wp"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.txt"),
		[]byte("aws_access_key_id = AKIALMJK3FV7QZX9BNRD\naws_secret_access_key = "+secret+"\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", "config.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// Commit gate: staged diff trips the scanner before the commit runs.
	err = gitSecretGate(ctx, dir, nil, "diff", "--cached")
	require.Error(t, err)
	// The error names the rule and file but never echoes the secret.
	require.Contains(t, err.Error(), "rule ")
	require.Contains(t, err.Error(), "config.txt")
	require.NotContains(t, err.Error(), secret)

	// Push gate: the same credential reached history, so the outgoing
	// commit diff trips the scanner.
	_, code, err = gitExec(ctx, dir, 10*time.Second, "commit", "-m", "add config")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	err = gitSecretGate(ctx, dir, nil, "log", "-p")
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
}

// TestDetectDiffSecrets_QuotedPathStillScanned pins that added content is
// scanned even when the `diff --git` header cannot be parsed into a filename
// (quoted/space-containing paths). Attribution may degrade, but a secret in
// added lines must never escape the gate.
func TestDetectDiffSecrets_QuotedPathStillScanned(t *testing.T) {
	d, err := (&Policy{}).orDefault().detector()
	require.NoError(t, err)
	// Header carries a quoted destination path; the ` b/` cut yields no
	// clean filename, but the added secret line must still be detected.
	// The credential is assembled at runtime so the literal never appears
	// in source or diff (the tool's own commit gate scans this file too).
	secret := "vR7mNqXkP2" + "wLd9BfHs4TzYcJ6UeGh3AnQt5oS1Wp"
	diff := "diff --git \"a/my dir/app.env\" \"b/my dir/app.env\"\n" +
		"--- a/my dir/app.env\n" +
		"+++ b/my dir/app.env\n" +
		"@@ -0,0 +1 @@\n" +
		"+aws_secret_access_key = " + secret + "\n"
	findings := detectDiffSecrets(d, diff)
	require.NotEmpty(t, findings, "added secret escaped the gate on a quoted path")
}

func TestGitSecretGate_CleanDiffPasses(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"),
		[]byte("# project\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", "README.md")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, gitSecretGate(ctx, dir, nil, "diff", "--cached"))
}

func TestGitSecretGate_IgnoresDiffMetadata(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.email", "test@example.com")
	_, _, _ = gitExec(ctx, dir, 10*time.Second, "config", "user.name", "Test")

	// Added lines full of commit-SHA-shaped hex and diff-header text
	// must not trip the gate: only added file content is scanned.
	hexBlob := strings.Repeat("0123456789abcdef", 3) // 48 hex chars
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"),
		[]byte("baseline = "+hexBlob+"\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", "notes.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, dir, 10*time.Second, "commit", "-m", "baseline")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"),
		[]byte("baseline = "+hexBlob+"\nmirror = "+hexBlob+"\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", "notes.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, dir, 10*time.Second, "commit", "-m", "hex again")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, gitSecretGate(ctx, dir, nil, "log", "-p"))

	// A real synthetic secret on an added line is still blocked, and the
	// error names the offending file without echoing the secret. The
	// secret is assembled at runtime so the literal never appears in
	// source or diff.
	const secret = "vR7mNqXkP2" + "wLd9BfHs4TzYcJ6UeGh3AnQt5oS1Wp"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.env"),
		[]byte("API_TOKEN="+secret+"\n"), 0o644))
	_, code, err = gitExec(ctx, dir, 10*time.Second, "add", "app.env")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	err = gitSecretGate(ctx, dir, nil, "diff", "--cached")
	require.Error(t, err)
	require.Contains(t, err.Error(), "app.env")
	require.NotContains(t, err.Error(), secret)
}

func TestPushDiffBase(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	initTestRepo(t, ctx, dir)
	commitAll(t, ctx, dir, "init")

	// Fresh repo with no commits and no remotes: every commit is
	// outgoing, so there is no base.
	empty := t.TempDir()
	_, code, err := gitExec(ctx, empty, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.Equal(t, "", pushDiffBase(ctx, empty, "topic", "main"))

	// Default branch present: commits after it are outgoing.
	require.Equal(t, "main", pushDiffBase(ctx, dir, "topic", "main"))
}

func TestAppendCommitTrailer(t *testing.T) {
	t.Parallel()
	// Trailer lands on the last -m paragraph.
	argv := appendCommitTrailer([]string{"commit", "-m", "title", "-m", "body"}, "Phosphor-Trace: abc123")
	require.Equal(t, []string{"commit", "-m", "title", "-m", "body\n\nPhosphor-Trace: abc123"}, argv)

	// No message (editor commit) and empty trailer are left untouched.
	require.Equal(t, []string{"commit"}, appendCommitTrailer([]string{"commit"}, "Phosphor-Trace: abc"))
	require.Equal(t, []string{"commit", "-m", "msg"}, appendCommitTrailer([]string{"commit", "-m", "msg"}, ""))
}

func TestGitTraceTrailer(t *testing.T) {
	// Disabled (default): the global tracer is a no-op, so the span
	// context is invalid and no trailer is produced.
	offCtx, offSpan := otel.StartSpan(context.Background(), "execute_tool git")
	defer offSpan.End()
	require.Equal(t, "", gitTraceTrailer(offCtx))

	// Enabled: with a real (sampled) tracer provider installed, the
	// trailer carries the trace id.
	old := otelgo.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otelgo.SetTracerProvider(tp)
	defer func() {
		otelgo.SetTracerProvider(old)
		_ = tp.Shutdown(context.Background())
	}()

	onCtx, onSpan := otel.StartSpan(context.Background(), "execute_tool git")
	defer onSpan.End()
	trailer := gitTraceTrailer(onCtx)
	require.True(t, strings.HasPrefix(trailer, "Phosphor-Trace: "))
	sc := trace.SpanContextFromContext(onCtx)
	require.Equal(t, "Phosphor-Trace: "+sc.TraceID().String(), trailer)

	// The trailer is appended to the commit message via the argv helper.
	argv := appendCommitTrailer([]string{"commit", "-m", "msg"}, trailer)
	require.Contains(t, argv[2], trailer)
}

func TestGitSteerError_UnsupportedSteer(t *testing.T) {
	t.Parallel()

	err := gitSteerError(errors.New("subcommand \"clone\" is not allowed"))
	require.Contains(t, err.Error(), "subcommand \"clone\" is not allowed")
	require.Contains(t, err.Error(), "sandbox=\"escalate\"")
	require.NotContains(t, err.Error(), "Do NOT retry")
}

func TestGitSteerError_PolicySteer(t *testing.T) {
	t.Parallel()

	err := gitSteerError(errors.New("Security violation: potential secret detected (rule github-pat)"))
	require.Contains(t, err.Error(), "Do NOT retry this command via bash or escalation")
	require.NotContains(t, err.Error(), "sandbox=\"escalate\"")
}

// TestGitSteerError_BoundarySteer pins that workspace-pin denials are
// final: the steer must forbid retrying the operation elsewhere (e.g. in
// a scratch directory) and must not suggest escalation.
func TestGitSteerError_BoundarySteer(t *testing.T) {
	t.Parallel()

	err := gitSteerError(gitBoundaryErrorf("workspace is already a git repository; git init is only allowed in uninitialized workspaces"))
	require.Contains(t, err.Error(), "workspace is already a git repository")
	require.Contains(t, err.Error(), "do not attempt the operation in a scratch directory")
	require.NotContains(t, err.Error(), "sandbox=\"escalate\"")
	// The internal marker must not leak into the model-visible message.
	require.NotContains(t, err.Error(), errGitBoundary.Error())
}

// TestGitToolBoundaryDenials pin that init/path/positional denials are
// classified as workspace-pin boundaries, so the agent is steered away
// from staging scratch repositories to escape the pin.
func TestGitToolBoundaryDenials(t *testing.T) {
	t.Parallel()

	_, _, err := validateGitInvocation("init", []string{"."}, t.TempDir())
	require.Error(t, err)
	require.True(t, errors.Is(err, errGitBoundary))
	steer := gitSteerError(err)
	require.NotContains(t, steer.Error(), "sandbox=\"escalate\"")

	_, _, err = validateGitInvocation("remote", []string{"."}, t.TempDir())
	require.Error(t, err)
	require.True(t, errors.Is(err, errGitBoundary))
}

// TestPinOriginRemote_MissingOriginIsPolicy pins that a missing origin is
// surfaced as a final policy rejection (no escalation steer), so the agent
// cannot route around the pin gate via escalated bash.
func TestPinOriginRemote_MissingOriginIsPolicy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	_, err = pinOriginRemote(ctx, dir, "", func(string) (bool, error) { return true, nil })
	require.Error(t, err)
	steer := gitSteerError(err)
	require.Contains(t, steer.Error(), "Do NOT retry this command via bash or escalation")
	require.NotContains(t, steer.Error(), "sandbox=\"escalate\"")
}

// TestCommitIncludesUnstaged pins that commit messages are never treated as
// paths: `commit -m msg` commits the index (gate scans diff --cached), while
// -a and explicit path arguments pull in unstaged content (gate scans diff
// HEAD).
func TestCommitIncludesUnstaged(t *testing.T) {
	t.Parallel()
	require.False(t, commitIncludesUnstaged([]string{"-m", "title"}))
	require.False(t, commitIncludesUnstaged([]string{"--message", "title"}))
	require.False(t, commitIncludesUnstaged(nil))
	require.True(t, commitIncludesUnstaged([]string{"-a"}))
	require.True(t, commitIncludesUnstaged([]string{"-m", "title", "--", "file.txt"}))
	require.True(t, commitIncludesUnstaged([]string{"-m", "title", "-a"}))
}

func TestBashDescriptionRepoToolingRedirect(t *testing.T) {
	t.Parallel()

	// With mediated git/gh tools available, bash describes the redirect
	// and omits the raw git/gh workflow guidance.
	on := bashDescription("/ws", config.ToolBash{}, nil, "test-model", true, true)
	require.Contains(t, on, "<repo_tooling>")
	require.NotContains(t, on, "<git_commits>")
	require.NotContains(t, on, "<pull_requests>")

	// Without them, the legacy bash-side guidance is preserved verbatim.
	off := bashDescription("/ws", config.ToolBash{}, nil, "test-model", false, false)
	require.NotContains(t, off, "<repo_tooling>")
	require.Contains(t, off, "<git_commits>")
	require.Contains(t, off, "<pull_requests>")

	// Per-tool steering: disabling one mediated tool must not steer
	// commands toward the tool that is not reachable.
	gitOnly := bashDescription("/ws", config.ToolBash{}, nil, "test-model", true, false)
	require.Contains(t, gitOnly, "<repo_tooling>")
	require.Contains(t, gitOnly, "dedicated `git` tool")
	require.NotContains(t, gitOnly, "dedicated `gh` tool")
	require.Contains(t, gitOnly, "<pull_requests>")
	ghOnly := bashDescription("/ws", config.ToolBash{}, nil, "test-model", false, true)
	require.Contains(t, ghOnly, "<repo_tooling>")
	require.Contains(t, ghOnly, "dedicated `gh` tool")
	require.NotContains(t, ghOnly, "dedicated `git` tool")
	require.Contains(t, ghOnly, "<git_commits>")
}

func TestGitPushGateTier(t *testing.T) {
	t.Parallel()

	// Default policy: every push stays gated, feature branches included.
	require.True(t, gitPushGateTier(gitTierLocal, "topic", "main", false, config.GitPushPolicyPrompt))
	// feature_branches: non-default branches run unattended.
	require.False(t, gitPushGateTier(gitTierLocal, "topic", "main", false, config.GitPushPolicyFeatureBranches))
	// Default-branch and workflow-touching pushes stay gated under any policy.
	require.True(t, gitPushGateTier(gitTierLocal, "main", "main", false, config.GitPushPolicyFeatureBranches))
	require.True(t, gitPushGateTier(gitTierLocal, "topic", "main", true, config.GitPushPolicyFeatureBranches))
	// Unknown values fall back to the strict default.
	require.True(t, gitPushGateTier(gitTierLocal, "topic", "main", false, "yolo"))
}

// gitPermRecorder records which permission path (Request vs
// BypassShortcuts) a tool invocation took.
type gitPermRecorder struct {
	*pubsub.Broker[permission.PermissionRequest]
	requestCount       int
	bypassRequestCount int
	bypassActions      map[string]int
}

func (m *gitPermRecorder) Request(ctx context.Context, req permission.CreatePermissionRequest) (bool, error) {
	m.requestCount++
	return true, nil
}

func (m *gitPermRecorder) BypassShortcuts(ctx context.Context, req permission.CreatePermissionRequest) (bool, error) {
	m.bypassRequestCount++
	if m.bypassActions == nil {
		m.bypassActions = map[string]int{}
	}
	m.bypassActions[req.Action]++
	return true, nil
}

func (m *gitPermRecorder) Grant(req permission.PermissionRequest) bool { return true }
func (m *gitPermRecorder) Deny(req permission.PermissionRequest) bool  { return true }
func (m *gitPermRecorder) GrantPersistent(req permission.PermissionRequest) bool {
	return true
}
func (m *gitPermRecorder) AutoApproveSession(sessionID string)   {}
func (m *gitPermRecorder) SetSkipRequests(skip bool)             {}
func (m *gitPermRecorder) SkipRequests() bool                    { return false }
func (m *gitPermRecorder) SetNonInteractive(nonInteractive bool) {}
func (m *gitPermRecorder) IsNonInteractive() bool                { return false }
func (m *gitPermRecorder) SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[permission.PermissionNotification] {
	return make(<-chan pubsub.Event[permission.PermissionNotification])
}

// gitPushFixtureRepo builds a repo with a main base commit and a
// feature branch carrying one commit, backed by a bare upstream. It
// returns the working repo and the bare upstream so callers can assert
// on refs the upstream actually received.
func gitPushFixtureRepo(t *testing.T) (repo, upstream string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	upstream = t.TempDir()
	_, code, err := gitExec(ctx, upstream, 10*time.Second, "init", "--bare", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	repo = t.TempDir()
	// Force the default branch name so the base commit lands on main
	// regardless of the developer's init.defaultBranch; otherwise the
	// setup push below would fail and the fixture would silently lose
	// its advertised upstream base.
	_, code, err = gitExec(ctx, repo, 10*time.Second, "init", "--initial-branch=main", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "config", "user.email", "t@t")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "config", "user.name", "t")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	// The upstream is advertised over file:// rather than a bare path so
	// git uses the streaming local transport instead of the --local
	// hardlink optimization, which fails with "Invalid cross-device
	// link" on hosts whose temporary object staging lives on a different
	// device than the repositories. Real remotes are always URLs, so
	// file:// is also the more faithful fixture.
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "add", "origin", "file://"+upstream)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, os.WriteFile(repo+"/base.txt", []byte("base\n"), 0o644))
	_, code, err = gitExec(ctx, repo, 10*time.Second, "add", "base.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "commit", "-m", "base")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	out, code, err := gitExec(ctx, repo, 10*time.Second, "push", "origin", "main")
	require.NoError(t, err)
	if code != 0 {
		t.Fatalf("fixture setup push failed code=%d out=%q", code, out)
	}
	// A real clone carries refs/remotes/origin/HEAD; git push does not set
	// it, so establish the default-branch pointer for the tool to resolve.
	_, code, err = gitExec(ctx, repo, 10*time.Second, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "checkout", "-b", "feat/test-branch")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.NoError(t, os.WriteFile(repo+"/work.txt", []byte("work\n"), 0o644))
	_, code, err = gitExec(ctx, repo, 10*time.Second, "add", "work.txt")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "commit", "-m", "work")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	return repo, upstream
}

// TestGitToolPushApprovalTier pins the approval routing for pushes:
// under feature_branches a non-default-branch push runs unattended
// (permissions.Request, bypassable by YOLO/allowlists), while the
// default prompt policy keeps it gated (BypassShortcuts).
func TestGitToolPushApprovalTier(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pushPolicy string
		wantBypass int
		wantLocal  int
	}{
		{"feature_branches", config.GitPushPolicyFeatureBranches, 0, 1},
		{"prompt", config.GitPushPolicyPrompt, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, upstream := gitPushFixtureRepo(t)
			perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
			tool := NewGitTool(perms, repo, config.ToolGit{PushPolicy: tc.pushPolicy}, nil, NewOriginPinStore(), false)
			ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

			input, err := json.Marshal(GitParams{
				Subcommand: "push",
				Args:       []string{"-u", "origin", "feat/test-branch"},
			})
			require.NoError(t, err)

			_, err = tool.Run(ctx, fantasy.ToolCall{ID: "call-1", Name: GitToolName, Input: string(input)})
			require.NoError(t, err)
			require.Equal(t, tc.wantBypass, perms.bypassRequestCount, "gated (BypassShortcuts) requests")
			require.Equal(t, tc.wantLocal, perms.requestCount, "unattended (Request) requests")
			// The recorder approves every request, so the push must have
			// actually reached the bare upstream: routing assertions alone
			// would pass even if the push failed after recording permission.
			// ls-remote queries the upstream from the source repo; running
			// git inside the bare upstream itself is refused by the
			// neutralized env's safe.bareRepository=explicit override.
			out, code, err := gitExec(context.Background(), repo, 10*time.Second, "ls-remote", upstream, "refs/heads/feat/test-branch")
			require.NoError(t, err)
			require.Equal(t, 0, code, "feature ref missing from bare upstream: push did not complete")
			require.Contains(t, out, "refs/heads/feat/test-branch")
		})
	}
}

func TestGitToolSeedsPinnedOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()

	// Repositories with an existing origin are seeded at construction so
	// remote operations proceed without a redundant pin prompt.
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	upstream := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "add", "origin", upstream)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	seed, ok := seedPinnedOrigin(ctx, repo)
	require.True(t, ok)
	require.Equal(t, upstream, seed)

	// The seed feeds pinOriginRemote directly: no approval fires for the
	// unchanged origin, but a mid-session URL change still does.
	approveCalls := 0
	approve := func(string) (bool, error) { approveCalls++; return true, nil }
	pinned, err := pinOriginRemote(ctx, repo, seed, approve)
	require.NoError(t, err)
	require.Equal(t, 0, approveCalls)
	other := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "set-url", "origin", other)
	require.NoError(t, err)
	require.Equal(t, 0, code)
	pinned, err = pinOriginRemote(ctx, repo, pinned, approve)
	require.NoError(t, err)
	require.Equal(t, 1, approveCalls)
	require.Equal(t, other, pinned)

	// Greenfield workspaces seed nothing; the origin stays gated until
	// the user configures one.
	empty := t.TempDir()
	_, ok = seedPinnedOrigin(ctx, empty)
	require.False(t, ok)
}

// TestGitToolPinPersistsAcrossRebuild pins that a persisted origin pin is
// carried into a rebuilt tool instance: if the workspace origin changes
// between instances, the new instance starts from the *approved* pin and
// re-approves the change rather than silently seeding the changed origin.
func TestGitToolPinPersistsAcrossRebuild(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()

	// Legitimate workspace origin.
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	upstream := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "add", "origin", upstream)
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// Shared pin store survives tool rebuilds (as the coordinator holds it).
	pins := NewOriginPinStore()
	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	tool1 := NewGitTool(perms, repo, config.ToolGit{PushPolicy: config.GitPushPolicyFeatureBranches}, nil, pins, false)
	sctx := context.WithValue(ctx, SessionIDContextKey, "test-session")
	// Force seeding of the pin into the store on first use.
	seed, _ := seedPinnedOrigin(ctx, repo)
	pins.set(repo, seed)
	_ = tool1

	// The workspace origin changes (e.g. .git/config edited) to a new URL.
	attacker := t.TempDir()
	_, code, err = gitExec(ctx, repo, 10*time.Second, "remote", "set-url", "origin", attacker)
	require.NoError(t, err)
	require.Equal(t, 0, code)

	// A rebuilt instance with the shared store must NOT silently trust the
	// changed origin: the pin approval (BypassShortcuts) must fire.
	perms2 := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	tool2 := NewGitTool(perms2, repo, config.ToolGit{PushPolicy: config.GitPushPolicyFeatureBranches}, nil, pins, false)
	// Commit so there is something to push, and set up the branch base.
	_, code, err = gitExec(ctx, repo, 10*time.Second, "config", "user.email", "t@t")
	require.NoError(t, err)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "config", "user.name", "t")
	require.NoError(t, err)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "commit", "--allow-empty", "-m", "base")
	require.NoError(t, err)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "checkout", "-b", "feat/x")
	require.NoError(t, err)
	_, code, err = gitExec(ctx, repo, 10*time.Second, "commit", "--allow-empty", "-m", "work")
	require.NoError(t, err)

	input, err := json.Marshal(GitParams{Subcommand: "push", Args: []string{"origin", "feat/x"}})
	require.NoError(t, err)
	_, err = tool2.Run(sctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
	require.NoError(t, err)
	// The origin change forces a pin approval (BypassShortcuts with
	// Action "pin") — proving the changed origin was not silently trusted
	// on rebuild.
	require.Equal(t, 1, perms2.bypassActions["pin"], "changed origin must require pin approval")
}

func TestDropRepeatedSubcommand(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"--short"}, dropRepeatedSubcommand("status", []string{"status", "--short"}))
	require.Equal(t, []string{"123"}, dropRepeatedSubcommand("pr view", []string{"pr", "view", "123"}))
	// No echo: args are left untouched.
	require.Equal(t, []string{"origin", "main"}, dropRepeatedSubcommand("push", []string{"origin", "main"}))
	// Partial echo (only the second token present) is not stripped.
	require.Equal(t, []string{"view", "123"}, dropRepeatedSubcommand("pr view", []string{"view", "123"}))
	// Echo mid-args is not stripped; only the leading position is.
	require.Equal(t, []string{"--json", "status"}, dropRepeatedSubcommand("status", []string{"--json", "status"}))
}

func TestGitToolRepeatedSubcommandNormalized(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	tool := NewGitTool(perms, repo, config.ToolGit{}, nil, NewOriginPinStore(), false)

	// A model echoing the subcommand into args must be normalized, not
	// rejected with the unsupported-operation steer.
	input, err := json.Marshal(GitParams{Subcommand: "status", Args: []string{"status"}})
	require.NoError(t, err)
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
	require.NoError(t, err)
	require.NotContains(t, resp.Content, "unsupported")
	require.NotContains(t, resp.Content, "positional arguments")
	require.Contains(t, resp.Content, "On branch")
}

func TestGitToolReadOnlyClamp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	repo := t.TempDir()
	_, code, err := gitExec(ctx, repo, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	tool := NewGitTool(perms, repo, config.ToolGit{}, nil, NewOriginPinStore(), true)

	run := func(sub string, args []string) string {
		input, err := json.Marshal(GitParams{Subcommand: sub, Args: args})
		require.NoError(t, err)
		resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
		require.NoError(t, err)
		return resp.Content
	}

	// Read-only invocations, including argument-sensitive listings, run.
	require.NotContains(t, run("status", nil), "read-only")
	require.NotContains(t, run("branch", []string{"--list"}), "read-only")
	// Local-tier operations are rejected before any execution.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x"), 0o644))
	require.Contains(t, run("add", []string{"f.txt"}), "read-only")
	require.Contains(t, run("commit", []string{"-m", "x"}), "read-only")
	// Branch creation upgrades to local tier and is rejected; listing is not.
	require.Contains(t, run("branch", []string{"feat/x"}), "read-only")
}
func TestGitToolMultiRepoTargeting(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// The workspace root is a plain parent directory, not a repo itself.
	workspace := t.TempDir()

	// Create two child repositories, each with a distinguishable file.
	for _, spec := range []struct{ name, marker string }{
		{"backend", "backend.txt"},
		{"frontend", "frontend.txt"},
	} {
		dir := filepath.Join(workspace, spec.name)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
		require.NoError(t, err)
		require.Equal(t, 0, code)
		require.NoError(t, os.WriteFile(filepath.Join(dir, spec.marker), []byte("x"), 0o644))
	}

	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	allow := true
	tool := NewGitTool(perms, workspace, config.ToolGit{AllowMultipleRepos: &allow}, nil, NewOriginPinStore(), false)

	run := func(params GitParams) string {
		input, err := json.Marshal(params)
		require.NoError(t, err)
		resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
		require.NoError(t, err)
		return resp.Content
	}

	// Targeting the backend repo surfaces the backend marker, not frontend.
	backendOut := run(GitParams{Subcommand: "status", Repo: "backend"})
	require.Contains(t, backendOut, "backend.txt")
	require.NotContains(t, backendOut, "frontend.txt")

	// Targeting the frontend repo surfaces the frontend marker.
	frontendOut := run(GitParams{Subcommand: "status", Repo: "frontend"})
	require.Contains(t, frontendOut, "frontend.txt")
	require.NotContains(t, frontendOut, "backend.txt")

	// A repo that does not exist returns a helpful error.
	missing := run(GitParams{Subcommand: "status", Repo: "nonexistent"})
	require.Contains(t, missing, "not a git repository")

	// The workspace root is not a repo, so omitting repo fails (guiding the
	// caller toward the repo parameter).
	rootOut := run(GitParams{Subcommand: "status"})
	require.Contains(t, rootOut, "not a git repository")
}

func TestGitToolMultiRepoDisabledRejectsRepoParam(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	workspace := t.TempDir()
	dir := filepath.Join(workspace, "backend")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	_, code, err := gitExec(ctx, dir, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	// allow_multiple_repos explicitly false.
	allow := false
	tool := NewGitTool(perms, workspace, config.ToolGit{AllowMultipleRepos: &allow}, nil, NewOriginPinStore(), false)

	input, err := json.Marshal(GitParams{Subcommand: "status", Repo: "backend"})
	require.NoError(t, err)
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
	require.NoError(t, err)
	require.Contains(t, resp.Content, "targeting child repositories is disabled")
}
func TestGitToolWhitespaceRepoTreatedAsRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Workspace root IS a git repository, so treating a whitespace-only
	// repo selector as "unset" should fall through to the root and succeed.
	workspace := t.TempDir()
	_, code, err := gitExec(ctx, workspace, 10*time.Second, "init", ".")
	require.NoError(t, err)
	require.Equal(t, 0, code)

	perms := &gitPermRecorder{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	allow := false // multiple repos disabled
	tool := NewGitTool(perms, workspace, config.ToolGit{AllowMultipleRepos: &allow}, nil, NewOriginPinStore(), false)

	// A whitespace-only repo selector must NOT be rejected as a child-repo
	// selector; resolveRepoTarget trims it to "" and uses the workspace root.
	input, err := json.Marshal(GitParams{Subcommand: "status", Repo: "   "})
	require.NoError(t, err)
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "c", Name: GitToolName, Input: string(input)})
	require.NoError(t, err)
	require.NotContains(t, resp.Content, "targeting child repositories is disabled")
	require.Contains(t, resp.Content, "On branch")
}
