package tools

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/stretchr/testify/require"
)

func TestRawGitGhBypass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		command    string
		gitTooling bool
		ghTooling  bool
		wantGate   bool
	}{
		// Read-only tiers stay unblocked when the mediated tool exists.
		{command: "git status", gitTooling: true, wantGate: false},
		{command: "git log --oneline -n 3", gitTooling: true, wantGate: false},
		{command: "git diff HEAD~1 HEAD", gitTooling: true, wantGate: false},
		{command: "git rev-parse --show-toplevel", gitTooling: true, wantGate: false},
		{command: "gh pr view 123 --comments", ghTooling: true, wantGate: false},
		{command: "gh issue list", ghTooling: true, wantGate: false},
		// Repo-mutating and credential-touching subcommands gate.
		{command: "git commit -m msg", gitTooling: true, wantGate: true},
		{command: "git push origin main", gitTooling: true, wantGate: true},
		{command: "git pull", gitTooling: true, wantGate: true},
		{command: "git fetch", gitTooling: true, wantGate: true},
		{command: "git merge other", gitTooling: true, wantGate: true},
		{command: "git rebase main", gitTooling: true, wantGate: true},
		{command: "git config user.name x", gitTooling: true, wantGate: true},
		{command: "git remote add origin url", gitTooling: true, wantGate: true},
		{command: "git credential fill", gitTooling: true, wantGate: true},
		{command: "git worktree add ../wt", gitTooling: true, wantGate: true},
		{command: "git add -A", gitTooling: true, wantGate: true},
		{command: "gh pr create --title t", ghTooling: true, wantGate: true},
		{command: "gh pr comment 1 --body b", ghTooling: true, wantGate: true},
		// Unsupported operations gate too: escalation (the prompt) is
		// the only way through.
		{command: "git clone https://example.invalid/r.git", gitTooling: true, wantGate: true},
		{command: "git submodule update --init", gitTooling: true, wantGate: true},
		{command: "gh api /repos", ghTooling: true, wantGate: true},
		// Chained and nested invocations gate on the mutating part.
		{command: "git status && git commit -m msg", gitTooling: true, wantGate: true},
		{command: "echo $(git push)", gitTooling: true, wantGate: true},
		// The non-mediated tool stays out of the classification.
		{command: "git commit -m msg", ghTooling: true, wantGate: false},
		{command: "gh pr create", gitTooling: true, wantGate: false},
		// Neither mediated tool registered: bash keeps its own policy.
		{command: "git commit -m msg", wantGate: false},
		// Unrelated commands are untouched.
		{command: "ls && echo done", gitTooling: true, ghTooling: true, wantGate: false},
		{command: "digit git commit", gitTooling: true, wantGate: false},
		// A computed program name is not provably git/gh.
		{command: "$TOOL commit -m msg", gitTooling: true, wantGate: false},
		// Wrapped and path-qualified programs resolve before classifying.
		{command: "command git status", gitTooling: true, wantGate: false},
		{command: "command git commit -m msg", gitTooling: true, wantGate: true},
		{command: "env git push", gitTooling: true, wantGate: true},
		{command: "env FOO=bar git status", gitTooling: true, wantGate: false},
		{command: "/usr/bin/git commit -m msg", gitTooling: true, wantGate: true},
		{command: "/usr/bin/gh pr view 1", ghTooling: true, wantGate: false},
		{command: "timeout 5 git push", gitTooling: true, wantGate: true},
		// Shell wrappers can execute git/gh hidden in quoted arguments;
		// the classifier cannot inspect the script, so it gates.
		{command: `bash -c "git push origin main"`, gitTooling: true, wantGate: true},
		{command: `bash -c "git status"`, gitTooling: true, wantGate: true},
		{command: `bash -c "echo hello"`, gitTooling: true, wantGate: false},
		{command: `eval "git push"`, gitTooling: true, wantGate: true},
	} {
		gate, reason := rawGitGhBypass(tc.command, t.TempDir(), tc.gitTooling, tc.ghTooling)
		require.Equal(t, tc.wantGate, gate, tc.command)
		if tc.wantGate {
			require.NotEmpty(t, reason, tc.command)
		}
	}
}

// newBashToolWithToolingPerms builds a bash tool with the mediated
// git/gh tooling flags set, backed by a recording permission service.
func newBashToolWithToolingPerms(workingDir string, allow bool, gitTooling, ghTooling bool) (fantasy.AgentTool, *recordingPermissionService) {
	perms := &recordingPermissionService{
		Broker: pubsub.NewBroker[permission.PermissionRequest](),
		allow:  allow,
	}
	// Mark as non-interactive (headless) so steering guidance is returned
	// instead of a turn-halting permission denial.
	perms.SetNonInteractive(true)
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	return NewBashTool(perms, workingDir, config.ToolBash{}, attribution, "test-model", nil, gitTooling, ghTooling, 0), perms
}

// TestBashTool_RawGitGhTiering pins the tool-aware tiering: raw
// repo-mutating git/gh invocations hit BypassShortcuts and, when the grant
// is refused (headless/YOLO), are steered back to the mediated tool with a
// non-fatal response (StopTurn=false) so the turn can recover; read-only
// subcommands stay unblocked.
func TestBashTool_RawGitGhTiering(t *testing.T) {
	workingDir := t.TempDir()
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	t.Run("raw git commit is steered to the mediated tool without halting", func(t *testing.T) {
		tool, perms := newBashToolWithToolingPerms(workingDir, false, true, false)
		resp := runBashTool(t, tool, ctx, BashParams{
			Description: "commit",
			Command:     "git commit -m msg",
		})
		require.Equal(t, 1, perms.bypassCount, "raw git commit must route through BypassShortcuts")
		require.Equal(t, 0, perms.requestCount, "gated commands skip the ordinary Request")
		require.True(t, resp.IsError)
		require.False(t, resp.StopTurn, "tool-routing guidance must not halt the turn")
		require.Contains(t, resp.Content, "`git` tool")
	})

	t.Run("raw git checkout -b is steered to the mediated git tool", func(t *testing.T) {
		tool, perms := newBashToolWithToolingPerms(workingDir, false, true, false)
		resp := runBashTool(t, tool, ctx, BashParams{
			Description: "checkout",
			Command:     "git checkout -b feature/stepped-slices",
		})
		require.Equal(t, 1, perms.bypassCount)
		require.False(t, resp.StopTurn, "tool-routing guidance must not halt the turn")
		require.True(t, resp.IsError)
		require.Contains(t, resp.Content, "`git` tool")
		require.Contains(t, resp.Content, "checkout")
	})

	t.Run("raw git push is steered to the mediated tool", func(t *testing.T) {
		tool, perms := newBashToolWithToolingPerms(workingDir, false, true, false)
		resp := runBashTool(t, tool, ctx, BashParams{
			Description: "push",
			Command:     "git push origin main",
		})
		require.Equal(t, 1, perms.bypassCount)
		require.False(t, resp.StopTurn)
		require.True(t, resp.IsError)
		require.Contains(t, resp.Content, "`git` tool")
	})

	t.Run("raw gh write is steered to the mediated tool", func(t *testing.T) {
		tool, perms := newBashToolWithToolingPerms(workingDir, false, false, true)
		resp := runBashTool(t, tool, ctx, BashParams{
			Description: "gh write",
			Command:     "gh pr create --title t",
		})
		require.Equal(t, 1, perms.bypassCount)
		require.False(t, resp.StopTurn)
		require.True(t, resp.IsError)
		require.Contains(t, resp.Content, "`gh` tool")
	})

	t.Run("git status stays unblocked", func(t *testing.T) {
		tool, perms := newBashToolWithToolingPerms(workingDir, true, true, true)
		resp := runBashTool(t, tool, ctx, BashParams{
			Description: "status",
			Command:     "git status",
		})
		require.Equal(t, 0, perms.bypassCount, "read-only git stays off the bypass path")
		require.Equal(t, 0, perms.requestCount, "read-only git stays off the request path")
		// Assert against the permission-denial sentinel, not the bare
		// word "denied": sandboxed raw git can fail with its own
		// platform errors (e.g. Windows cannot open /dev/null inside
		// the AppContainer), whose text contains "denied" without
		// involving the permission layer at all.
		require.NotContains(t, resp.Content, "User denied permission")
	})
}
