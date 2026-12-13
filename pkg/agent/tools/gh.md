# GitHub operations on the repository pinned to the current workspace.

The `gh` tool is host-mediated: `gh` runs outside the sandbox with the
host's GitHub credential, but the model never sees the credential and can
only address the repository pinned to the workspace's `origin` remote. The
tool injects `--repo <owner/repo>` (derived from the approved origin pin)
into every call; `--repo`/`-R` cannot be supplied as arguments.
API-backed subcommands (`code-scanning`) pin the workspace repository via
`GH_REPO` endpoint templating instead, since `gh api` does not accept
`--repo`.

Multiple repositories: when the workspace is a parent directory containing
several child git repositories, pass the optional `repo` parameter — a
workspace-relative path to the child repo whose GitHub repository you want
to operate on, e.g. `{"subcommand": "pr view", "repo": "backend"}`. Omit
`repo` to target the workspace root repository. Each targeted repo resolves
its own `--repo`/`GH_REPO` from its own approved origin pin, so switching
repos is just changing the `repo` value. This is controlled by
`tools.git.allow_multiple_repos` (default true); set it false to restrict
the tool to the workspace root only.

Allowed subcommands:

- `pr view` (read-only; `--comments`, `--json`; the PR number is
  optional — when omitted, gh resolves the current branch's PR because
  the tool executes inside the workspace repository)
- `pr checks` (read-only; `--json`; optional PR number)
- `run list` (read-only; `--workflow`, `--branch`, `--status`, `--event`, `--limit`, `--json`)
- `run view` (read-only; run ID positional; `--log`, `--log-failed`, `--job`, `--attempt`, `--json`)
- `workflow list` (read-only; `--limit`, `--json`)
- `workflow view` (read-only; workflow ID positional; `--yaml`, `--json`)
- `pr create` (`--title`, `--body`, `--base`, `--label`, `--draft`, `--fill`)
- `pr comment` (`--body`, optional PR number)
- `pr checkout` (no flags; always requires explicit approval)
- `issue view` (read-only; `--comments`, `--json`; optional issue number)
- `issue comment` (`--body`, optional issue number)
- `release view` (read-only; `--json`; optional tag, or omit to target the latest release)
- `release create` (optional release tag positional, e.g. `v1.2.3`;
  `--title`, `--notes`, `--tag`, `--target`, `--draft`, `--prerelease`,
  `--latest`, `--generate-notes`; follows the normal permission policy)
- `release edit` (optional release tag positional; `--title`, `--notes`,
  `--tag`, `--draft`, `--prerelease`, `--latest`; follows the normal
  permission policy)
- `release delete` (release tag positional; `--cleanup-tag`, `--yes`;
  always requires explicit approval and is denied in unattended/headless
  runs unless the user has explicitly configured otherwise)
- `code-scanning list` (read-only; `--state`, `--per-page`; internally pinned to the workspace repository's code-scanning alerts)
- `code-scanning dismiss` (alert ID positional; `--reason` false-positive/won't-fix/used-in-tests/mitigated and `--comment` of at least 20 characters both required; follows the normal permission policy)
- `pr review-comments` (read-only; PR number positional; `--json`, `--jq`; lists inline review comments on a PR via the API)
- `pr review-reply` (PR number positional; `--comment-id` required numeric review comment ID, `--body` required reply text; replies to a specific inline review comment via the API; follows the normal permission policy)

Everything else — `gh api`, `gh auth`, `gh config`, `gh alias`,
`gh ssh-key`, `gh gpg-key`, `gh extension`, `gh codespace`, `gh repo`,
`gh secret`, `gh variable` — is unreachable. In particular raw `gh api`
can target any endpoint, including writes, so it is not part of the
allowlist; the `code-scanning` and `pr review-*` subcommands reach
their endpoints internally, pinned to the workspace repository, and no
other API endpoint is reachable. Use the read-only `run`/`workflow`/`pr checks`
subcommands for CI diagnostics.

Guarantees:

- Fail closed: the workspace must be an initialized git repository with an
  approved `origin` pin; uninitialized or unpinned workspaces cannot use
  this tool.
- `--repo`/`-R` cannot be supplied as arguments; API-backed subcommands
  receive the pinned repository through `GH_REPO`, and any host `GH_REPO`
  value is stripped before injection.
- `--body-file` and `--template` are rejected (host-file exfiltration);
  content must be inline via `--title`/`--body`.
- `--recurse-submodules` and `--force` are rejected on `pr checkout`.
- `gh` runs with `GH_PAGER=cat`, `GH_PROMPT_DISABLED=1`, `GH_EDITOR=false`,
  `GH_BROWSER=false`, `NO_COLOR=1`, `GH_SPINNER_DISABLED=1`, and the same
  git config neutralization the git tool applies (gh invokes git
  internally).
- All output is treated as untrusted external content: it is wrapped in a
  security boundary, defanged for control tokens, and passed through secret
  redaction before reaching the model.
