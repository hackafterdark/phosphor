# Mediated `git` and `gh` Tools

Phosphor exposes two dedicated agent tools, `git` and `gh`, that perform
Git and GitHub operations **host-side with full credential access while
the model stays blind to secrets**. They exist so unattended (YOLO) and
headless sessions can do real Git/GitHub work without ever exposing the
host's GitHub OAuth token, SSH keys, or credential files to the sandbox or
to the model.

The `bash` tool's `sandbox="escalate"` path remains the fallback for
everything else, but it unsandboxes the whole command; the mediated tools
are bounded by construction and preferred wherever they cover the
operation.

## Enabling and disabling

Both tools are **enabled by default** whenever the workspace is trusted
for repo tooling; `gh` additionally requires the `gh` binary on `PATH`.
Their descriptions appear in the system prompt only while enabled. To
turn either one off, list it in `options.disabled_tools` in
`phosphor.json`:

```json
{
  "options": {
    "disabled_tools": ["git", "gh"]
  }
}
```

Disabling a tool removes it from the agent's tool list and its
description from the system prompt entirely; the model cannot invoke or
even reference it.

## Steering: unsupported vs. blocked

Because terminal-trained models have a reflexive pull toward 'bash', the
preference for the mediated tools is stated in three places: the system
prompt (conditionally, only while the tools are enabled), the 'bash'
tool description (which also drops its own raw 'git'/'gh' workflow
guidance when the mediated tools are present), and the tool errors
themselves:

- **Unsupported** operations (outside the allowlist, e.g. 'git clone',
  'gh api') return an error that explicitly steers to a *explained*
  escalated-'bash' request instead of a silent retry.
- **Policy-blocked** operations (secret gate, unpinned origin, path
  outside the workspace) return an error that explicitly forbids
  retrying through 'bash' or escalation — escalation would bypass the
  guardrail that just fired.

The redirection is backed by enforcement: while the mediated tools are
registered, 'bash' classifies raw 'git'/'gh' invocations against the same
tier tables. Read-only subcommands ('git status', 'git log', 'git diff',
'gh pr view') stay unblocked; repo-mutating, credential-touching, and
unsupported invocations ('git commit', 'git push', 'git remote add',
'gh api') route to a prompt that YOLO mode, tool allow-lists, and hook
pre-approvals cannot grant — denied outright in headless runs. The
pre-commit secret gate therefore cannot be bypassed by typing the commit
into 'bash'. Operators who want raw 'git'/'gh' unreachable from 'bash'
entirely can still add them to 'tools.bash.banned_commands', but the
tiering already covers the mutating cases; banning additionally removes
the escalated fallback for 'git clone' and 'gh api'.

## Why mediated tools

- `~/.config/gh/hosts.yml` and `~/.ssh` hold live credentials with
  account-persistence-capable scopes. Sandboxed `gh`/`git push` cannot
  reach them, and unsandboxed execution exposes them.
- The mediated tools run host-side (like hooks) and mediate every
  invocation through strict validation, so arbitrary commands, remote
  URLs, and credential access are unreachable by construction.

## Repo pinning

- Both tools operate on the repository detected in the current workspace,
  pinned to its `origin` remote. When the workspace is a parent directory
  holding several child repositories, the optional `repo` parameter targets
  one of them (see "Multiple repositories" below); each targeted repo is
  pinned independently.
- An existing `origin` remote is seeded on first use, so already-pinned
  repositories never see a redundant pin prompt. The approved pin is
  persisted for the workspace and carried into rebuilt tool instances, so
  a rebuild cannot silently trust a changed origin.
- The pin is explicit for changes: the first use of a new or changed
  `origin` URL (e.g. after `git init`, or because `.git/config` is
  writable by the file tools) requires an approval prompt (even in YOLO
  mode), and any later change to `origin` re-triggers the pin approval.
- `gh` injects `--repo <owner/repo>` (derived from the pinned origin)
  into every call; `--repo`/`-R` cannot be supplied as arguments.
- Uninitialized or unpinned workspaces fail closed for all remote
  operations and all `gh` commands.
- Linked worktrees (`.git` pointer files, e.g. under orchestrators like
  Orca) are supported out of the box; `git worktree` management itself is
  unreachable, so an agent inside a worktree cannot touch sibling
  worktrees or the main checkout.

## Multiple repositories

When the workspace root is a plain parent directory (not itself a repo)
that contains several child git repositories — e.g. `backend/` and
`frontend/` — the git and gh tools can target any of them via the optional
`repo` parameter, a workspace-relative path:

```json
{"subcommand": "status", "repo": "backend"}
```

Omit `repo` to operate on the workspace root repository. This capability is
governed by a single flag, `tools.git.allow_multiple_repos`, which defaults
to `true`; set it to `false` to restrict both tools to the workspace root
only.

Security properties are unchanged — discovery never grants trust:

- A child repo is only reachable once the caller names it; there is no
  implicit "operate on all repos" mode.
- Every targeted repo keeps its own `origin` pin. Remote operations
  (`push`/`pull`/`fetch`, and `gh` calls) require that repo's pin to be
  approved, exactly as the root repo does. A repo cloned just to read still
  cannot be pushed to without an explicit pin approval.
- Path validation still confines `repo` to the workspace: absolute paths and
  `..` escapes are rejected, and the target must be a real repository root
  (a `.git` directory or worktree pointer file).
- Discovery skips common noise (`node_modules`, `vendor`, `dist`, hidden
  directories) and caps recursion depth, so it stays fast and predictable.

## Approval tiers

| Tier | Behavior | Examples |
|------|----------|----------|
| Read-only | No prompt | `git status`, `git log`, `git branch --list`, `gh pr view`, `gh issue view`, `gh run list`, `gh run view --log-failed`, `gh workflow view`, `gh pr checks`, `gh release view` |
| Local | Normal permission policy; auto-approved in YOLO | `git add`, `git rm`, `git commit`, `git branch <name>`, `git branch -c <old> <new>`, `git branch -d <name>`, `git tag -d <name>`, `git switch -c <name>`, `gh pr create`, `gh pr comment`, `gh release create`, `gh release edit` |
| Gated | Explicit approval always (YOLO, allowlists, and hook pre-approvals cannot grant); denied in headless runs | `git push` to the default branch, pushes touching `.github/workflows/`, `git pull`, `git merge`, `git rebase`, `git reset --hard`, `git clean`, `git switch <branch>`, `git branch -m <old> <new>`, `gh pr checkout`, `gh release delete` |

Branch and tag sub-actions are validated explicitly: the force variants
(`-D`, `-M`, `-C`) and signed/force tag flags are rejected outright — an
operation that can discard unmerged commits or forge signed tags must go
through escalated review, never through the mediated tool.

## Push policy

The `tools.git.push_policy` option selects how `git push` is approved:

```json
{
  "tools": {
    "git": {
      "push_policy": "feature_branches"
    }
  }
}
```

- `"prompt"` (default): every push requires interactive approval and
  fails closed in headless/scheduled runs.
- `"feature_branches"`: YOLO and headless/scheduled runs may push any
  non-default branch without prompting, provided `origin` was pinned at
  startup. (`git fetch` and `gh pr create` remain local-tier operations
  that the normal permission policy handles.)

The push policy classifies exactly one destination: `git push` accepts at
most one refspec and `--tags` is not allowed, so Git can never push
additional refs the policy did not classify. Refspecs must be plain refs
(`@{u}`, `HEAD@{0}`, ancestry paths, and wildcards are rejected), so the
commit-scan and workflow gates always inspect exactly the content the push
transmits. When the remote's default branch cannot be established (no
`refs/remotes/origin/HEAD`), the push is gated rather than guessed.

Pushes to the default branch, diffs touching `.github/workflows/`, force
pushes, and secret-gate hits stay gated or blocked regardless of the
policy — there is no policy that allows unattended default-branch
pushes. The setting is operator-floored: a workspace `phosphor.json`
can never widen `push_policy` past the value configured globally, only
tighten it.

Force pushes (`--force`, `-f`, `--force-with-lease`) are unreachable.
`git clone` is not supported; greenfield workspaces may `git init`
(workspace-root scoped) to unlock local operations.

## Secret hygiene

- **Commit gate:** the staged diff is scanned with gitleaks before
  `git commit`; a finding blocks the commit with a redacted error naming
  the rule and file. `git commit -m …` scans the index; `-a` and path
  commits additionally scan the tracked working-tree changes.
- **Push gate:** outgoing commits (`git log -p` against the push base)
  are scanned before `git push`.
- **Fail closed:** if a scan cannot run (subprocess error, timeout, or
  detector unavailable), the commit or push is blocked rather than
  allowed to proceed — an incomplete scan never attests "clean".
- **GitHub write gate:** `--title`/`--body` content of `gh pr create`,
  `gh pr comment`, and `gh issue comment` is scanned before execution.
- `gh` output (PR bodies, issue comments) is arbitrary user-authored
  text: it is redacted, defanged for control tokens, and wrapped as
  untrusted external content before reaching the model. Output is
  truncated before wrapping so the closing boundary marker is preserved.

## OTel trace trailer

When tracing is actively configured and the trace is sampled, `git
commit` messages carry a `Phosphor-Trace: <trace-id>` trailer for
correlation with agent telemetry. No trailer is added when tracing is
disabled.

## Fine-grained PAT override

Host-side `gh` inherits `gh auth login` state, which often carries broad
scopes. For defense in depth, configure a repo-scoped fine-grained
personal access token instead:

```json
{
  "tools": {
    "gh": {
      "token_env": "PHOSPHOR_GH_TOKEN"
    }
  }
}
```

When `tools.gh.token_env` is set and the environment variable is
populated, its value is injected as `GH_TOKEN` into the host-side `gh`
subprocess and `GITHUB_TOKEN` is stripped from that subprocess, so the
override unambiguously selects the credential. The token value lives in
the environment, never in the config file, and is never logged or
returned to the model.

Setting `token_env` is not by itself a guarantee: if the named variable
is empty (or the template resolves to a name that does not exist), `gh`
falls back to host authentication with a warning. Verify the resolved
variable name and confirm its token is nonempty before relying on the
restriction, especially for unattended jobs. `$(cmd)` values are
rejected — `token_env` is resolved while the workspace is still
untrusted, so workspace config can never run a shell command at load
time.

The bash tool's environment is allowlisted, so the token variable is
automatically invisible to sandboxed and escalated shell commands —
unless you deliberately list it in `tools.bash.allowed_env`, which you
should not do for a credential variable.

Recommended PAT permissions for the target repository: `contents: write`
and `pull_requests: write` — explicitly **no** `workflows` and **no**
admin permissions.

## Configuration

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `tools.git.push_policy` | string | `"prompt"` | Approval posture for `git push`: `"prompt"` (always interactive, fails closed headless) or `"feature_branches"` (unattended pushes to non-default branches allowed). |
| `tools.gh.token_env` | string | `""` | Environment variable holding a repo-scoped fine-grained PAT injected as `GH_TOKEN` into host-side `gh` calls. |
| `tools.git.allow_multiple_repos` | bool | `true` | Allow the `git`/`gh` tools to target git repositories in child directories via the `repo` parameter. Each repo still needs its own per-repo origin approval for remote ops; set `false` to restrict both tools to the workspace root only. |

Both tools are registered only for trusted workspaces (repo tooling
allowed); the `gh` tool additionally requires the `gh` CLI on `PATH`.
