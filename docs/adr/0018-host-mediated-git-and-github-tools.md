# 18. Host-Mediated Git and GitHub Tools

- **Status:** Accepted
- **Date:** 2026-11-28
- **Authors:** Phosphor Team
- **Superseded By:** —

## Context

`git` and `gh` are credential-bearing commands. A `git push` succeeds with
whatever credentials the process inherits: SSH keys from `~/.ssh`, the
`SSH_AUTH_SOCK` agent, `GITHUB_TOKEN`, or the `gh` auth store. When an agent
runs `git` and `gh` directly through `bash`, two things are true at once:

1. The credentials are reachable from inside the tool boundary. The
   OS-level sandbox (ADR 0016) can deny `~/.ssh` and scrub token
   environment variables, but then legitimate pushes stop working too —
   unless the sandbox is reopened for git, which re-exposes the credentials
   to every shell command.
2. The operation itself is unconstrained. A raw `git push` from bash can
   target any remote URL, any branch, and can carry any content — including
   credentials accidentally added to the diff. A prompt-injected agent does
   not need to defeat the sandbox to exfiltrate; it needs one `git push` to
   a repository it chose.

The alternative designs seen elsewhere each close only part of this gap:
leaving git unsandboxed gives the agent full credential access; sandbox
escape hatches (whitelisting git to bypass the sandbox) re-open the hole
precisely for the most credential-sensitive commands; credential-injecting
proxies hide HTTPS tokens but do nothing for SSH keys and require TLS
termination; and cloud control planes move git entirely out of the
developer's session, which is not available to a local CLI.

## Decision

Add dedicated, host-mediated `git` and `gh` agent tools, and steer `bash`
to them:

- **Host-side execution.** The tools run the git/gh subprocess outside the
  sandbox, with the host's credentials. The sandboxed `bash` environment
  stays credential-less: `~/.ssh`, `SSH_AUTH_SOCK`, and GitHub tokens can
  be denied without breaking legitimate repository workflows. Each
  subprocess also runs under a neutralized environment: repo-repointing and
  exec-injection variables (`GIT_DIR`, `GIT_SSH_COMMAND`, `GIT_CONFIG_*`,
  …) are stripped, and host-side overrides applied via `GIT_CONFIG_*` pin
  `core.hooksPath`, `core.sshCommand`, and `safe.bareRepository`, so a
  repository that edits its own git config or hooks cannot redirect or
  escalate a mediated operation.
- **Strict command allowlists.** Each tool exposes only a pinned set of
  subcommands and flags. Force pushes, history rewrites, and arbitrary
  config changes are unreachable by construction.
- **Repository pinning.** For repositories that already have an `origin`
  remote, the pin is seeded silently at tool construction; explicit
  approval fires only when `origin` is added mid-session (e.g. after
  `git init`) or its URL changes. Once pinned, every remote operation is
  pinned to it, and `gh` calls carry a host-injected `--repo`. The agent
  cannot redirect an operation to a repository it picked.
- **Secret gate.** Staged diffs and outgoing commits are scanned with the
  gitleaks ruleset before `commit` or `push` runs. A detected credential
  blocks the operation with rule and file attribution, never echoing the
  secret itself.
- **Push policy.** `tools.git.push_policy` selects the approval posture:
  `prompt` (default) routes every push through an always-prompt permission
  request; `feature_branches` additionally allows unattended pushes to
  non-default branches. Default-branch pushes and pushes touching
  `.github/workflows/` stay gated under any policy. The workspace cannot
  widen the policy past the trusted global value (enforced by the config
  security floor).
- **Default enabled, per-tool opt-out.** For trusted workspaces the tools
  are registered by default, and `options.disabled_tools` removes either
  tool independently. `bash`'s description redirects git/gh traffic to the
  mediated tools, and the legacy raw-git guidance is preserved exactly
  when the corresponding mediated tool is unavailable.

## Rationale / Why This Approach

The mediated tool is a narrow broker: it runs with host credentials, but
it can only perform operations the allowlist, the pin, and the policy
checks have blessed. Everything that leaves the machine passes the secret
gate first. This puts the credential boundary *outside* the agent's
reachable surface rather than inside it, which is the property the other
patterns approximate only in cloud architectures.

Enabling the tools by default is safe precisely because the mediated tool
is strictly more restrictive than raw git in `bash`:

- raw `git` in `bash` can touch any remote and any branch; the mediated
  tool cannot;
- raw `git commit` can stage credentials; the mediated tool blocks them;
- raw `git push` under YOLO is unconditional; the mediated tool prompts
  by default, and even under `feature_branches` still prompts for default
  branches and workflow changes.

Defaulting the tools *off* would therefore make users less safe: the
fallback for git work is raw git through `bash`, which has none of these
properties. A user who disables the tools accepts that fallback
explicitly — which is the correct way for this tradeoff to be made.

## Consequences

- The bash sandbox can deny `~/.ssh` and credential environment variables
  outright (the `workspace`/`strict` modes), because legitimate git work
  no longer needs them inside the sandbox.
- Operations outside the allowlist (`git clone`, `gh api`, submodules)
  require an explicit bash escalation with a stated reason — visible,
  deliberate, and auditable rather than silent.
- The `git`/`gh` tools themselves become a privilege boundary that must
  stay narrow: new subcommands are security reviews, not convenience
  additions.
- Users on YOLO still see pushes prompt by default; organizations that
  want unattended feature-branch pushes opt in globally via
  `tools.git.push_policy: "feature_branches"`, and untrusted workspaces
  never see the tools at all.
- The default-agent registration is allowlist-driven, so the read-only
  agent and any `disabled_tools` configuration take effect exactly as
  documented.
- `bash` redirection to the mediated tools is prompt-based, not enforced:
  a workspace-local `git add`/`git commit` can still run inside the
  sandboxed `bash` tool and bypass the pre-commit secret gate. Credential-
  and network-requiring operations (`push`, `clone`, `fetch`, `gh`, or a
  commit falling back to `~/.gitconfig`) trip the sandbox denial and must
  escalate; the escalation runs through `BypassShortcuts`, so it is denied
  in unattended runs and prompted per command in interactive sessions —
  never silently granted. Operators can hard-block `git`/`gh` in `bash`
  today via `tools.bash.banned_commands`, which closes the residual
  local-mutation gap but also removes the legitimate raw-git fallback
  (clone, `gh api`, submodules). A tool-aware automatic block — banning
  `git`/`gh` in `bash` only when the mediated tool is reachable — is the
  candidate follow-up that keeps the fallback for unsupported operations.
