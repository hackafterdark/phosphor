Run git commands on the repository in the current workspace.

The `git` tool is host-mediated: arguments are validated against a strict
subcommand and flag allowlist, hostile repo-local git config is neutralized
on every invocation, and operations are pinned to the repository's `origin`
remote. The agent can never target another repository, force-push, or read
credentials directly.

Multiple repositories: when the workspace is a parent directory containing
several child git repositories (e.g. `backend/` and `frontend/`), pass the
optional `repo` parameter — a workspace-relative path to the child repo you
want to operate on, e.g. `{"subcommand": "status", "repo": "backend"}`.
Omit `repo` to target the workspace root repository. Each targeted repo is
independent: it needs its own `origin` approval before remote operations
(push/pull/fetch), and its own push-policy gates apply. This capability is
controlled by `tools.git.allow_multiple_repos` (default true); set it false
to restrict the tool to the workspace root only. Discovery never grants
trust — a repo is only reachable once you name it, and remote ops still
require the per-repo origin pin.

Allowed subcommands: status, log, diff, show, blame, ls-files, ls-tree,
shortlog, branch, tag, remote, rev-parse, add, rm, commit, restore,
checkout, switch, stash, fetch, pull, push, merge, rebase, reset, clean,
and init.

Branch and tag operations follow strict sub-action rules: `branch` listing
is read-only; `branch <name>` / `branch -c` / `branch -d` and `tag -d` are
local; `branch -m` (rename) is gated because renaming the checked-out
branch invalidates session context. Force variants (`-D`, `-M`, `-C`) and
signed/force tag flags are rejected — destructive operations must escalate.
`switch <branch>` is gated (a worktree change); `switch -c <branch>`
creates locally.

Greenfield workspaces: if the workspace is not yet a git repository, only
`git init` is allowed (scoped strictly to the workspace root; `--bare`,
`--separate-git-dir`, `--template`, and path arguments are rejected).
Initializing unlocks local operations; `push`, `pull`, and `fetch` stay
disabled until the user configures an `origin` remote, and the first use of
a new or changed `origin` URL always requires explicit user approval (the
repository pin). `git clone` is not supported.

Argument contract:
- `subcommand` is the git subcommand to run; `args` carries its flags and
  positional arguments as a JSON array (no shell syntax — no chaining,
  substitution, or redirection is possible). `args` must contain only
  flags/arguments and must never repeat the subcommand: run status with
  short output as `{"subcommand": "status", "args": ["--short"]}`, never
  `{"subcommand": "status", "args": ["status"]}`.
- For `diff` and `log`, positional arguments are revisions; to restrict the
  command to file paths, pass `--` and then the paths.
- Value flags also accept the `--flag=value` and attached short forms
  (`-n10` for `-n 10`), and `log`/`shortlog` accept the `-<number>` count
  shorthand (`-5` for the last five commits). Pickaxe searches (`-S`, `-G`)
  are allowed on `log` and `diff`.
- Read-only display flags are allowed and never change what a command
  operates on, only how output is shaped: `log` accepts commit filtering
  (`--no-merges`, `--merges`), output formatting (`--format=<f>`,
  `--pretty=<f>`, `--date=<mode>`), and display toggles (`--abbrev-commit`,
  `--no-color`, `--reverse`, `--first-parent`); `tag` listing accepts
  `--list`/`-l` and `--sort=<key>`.
- `add` and `rm` take file paths only (`rm` accepts `--cached`, `-r`,
  `-q`, and `-f`); `checkout` without `-b` takes file paths only
  after `--`. `checkout -b <branch>` creates and switches to a new branch.
- `push`, `pull`, and `fetch` accept at most the remote name `origin` plus
  refspecs; remote URLs and arbitrary remote names are rejected. `push`
  accepts at most one refspec and no `--tags`, so the push policy always
  classifies the single destination Git will update. Refspecs must be
  plain refs: `@{u}`, `HEAD@{0}`, ancestry paths (`^`, `..`), and
  wildcards are rejected so the secret and workflow gates always scan
  exactly what the push transmits.

Approval tiers:
- Read-only commands (status, log, diff, show, blame, ls-files, ls-tree,
  shortlog, branch listing, remote, tag listing, rev-parse, fetch dry-run)
  run without a prompt.
- Local commands (add, commit, branch creation, checkout -b, stash, tag,
  fetch, init) follow the normal permission policy and auto-approve in yolo
  mode.
- High-impact commands (push to the default branch, pushes touching
  .github/workflows/, merge, rebase, pull, reset, clean, restore,
  destructive checkout) always require explicit approval, even in yolo
  mode, and are denied in headless runs.

Push approval policy (`tools.git.push_policy`, default `prompt`):
- `prompt`: every `push` requires interactive approval; headless runs
  are denied.
- `feature_branches`: a clean push to a known non-default branch is
  eligible for the normal permission shortcuts (YOLO mode and allowlists
  can approve it; headless runs then proceed without a prompt). It is
  not auto-approved in general: the normal permission service is still
  consulted and may prompt. The origin pin need not have been
  established at startup — an origin approved later is also eligible.
  Pushes to the default branch, pushes to an unresolvable default
  branch, and pushes touching `.github/workflows/` stay gated in both
  modes, and force pushes and secret-gate hits stay blocked.

Force pushes (`--force`, `-f`, `--force-with-lease`) are not supported.
