# Vibe Coding: A High-Trust Single-Workspace Setup

This recipe wires up Phosphor for one programmer in one workspace they own:
the everyday loop — read code, edit files, `go build`, `go test`, `git
commit`, `gh pr create` — runs **without a single permission prompt**, while
the kernel sandbox, pathguard, and secret redaction keep containing the
blast radius whether you notice it or not.

The example is written for a Go project using `git` and `gh`; the
[same recipe for other toolchains](#other-toolchains) is a one-line swap.

Complete files:
[`examples/vibe-coding.global.json`](../examples/vibe-coding.global.json)
and
[`examples/vibe-coding.project.json`](../examples/vibe-coding.project.json).

## The mental model: consent vs. enforcement

Phosphor has two independent layers, and this setup deliberately moves all
the *deciding* into one of them while leaving the other untouched:

| Layer | Question it answers | Can this setup change it? |
|---|---|---|
| **Consent layer** | "Do I need to ask you?" — prompts, allow-lists, session grants, YOLO | Yes — that's the whole point |
| **Enforcement layer** | "Is this allowed at all?" — kernel sandbox, pathguard, banned commands, secret redaction | No — never, by any permission grant |

Every opt-in below silences prompts. Not one of them relaxes a boundary.

```mermaid
flowchart TD
    A[bash command issued by the agent] --> B{Consent layer}
    B -- allowed_tools / allow_commands / yolo / session grant --> C[Runs without a prompt]
    B -- nothing matches --> P["Interactive User Prompt: approve this tool call?"]
    P -- denied --> X[Command blocked]
    P -- approved --> D
    C --> D{Enforcement layer}
    D --> E[pathguard: workspace confinement]
    D --> F[banned-command checks]
    D --> G[kernel sandbox: confined exec]
    G -- request denied --> H[sandbox-denial marker returned to the agent]

    style P fill:#4c3d00,stroke:#f0b429,stroke-width:2px,color:#ffffff
```

The enforcement layer evaluates the *same* command on its own terms
regardless of where the consent decision landed — a granted prompt is never
a granted boundary.

## The setup: two files, one trust line

Phosphor merges a **global config** (yours, `~/.config/phosphor/phosphor.json`)
with a **project config** (the repo's, `phosphor.json` at the working-tree
root). Some security fields are *operator-floored*: they can only be set or
tightened from the global file, and a workspace may narrow them but never
widen them (a downgrade attempt is reverted with a warning). That draws the
trust line for this setup:

| File | Holds | Why |
|---|---|---|
| Global (`~/.config/phosphor/phosphor.json`) | `tools.bash.*` trust decisions | `sandbox_mode`, `auto_escalate_commands`, `trust_toolchain_caches`, `allowed_env`, `trusted_extra_roots` are operator-only |
| Project (`./phosphor.json`) | `permissions.*` | Prompt-silencing only; safe to commit and share with your team |

### Global config — the trust grants

```json
{
  "$schema": "https://raw.githubusercontent.com/hackafterdark/phosphor/main/schema.json",
  "tools": {
    "bash": {
      "sandbox_mode": "workspace",
      "auto_escalate_commands": ["go", "grep", "tail", "head"],
      "banned_commands": ["git", "gh"],
      "trust_toolchain_caches": true,
      "sandbox_limits": { "max_file_mb": 1024 }
    },
    "git": {
      "push_policy": "feature_branches"
    },
    "gh": {
      "token_env": "PHOSPHOR_GH_TOKEN"
    }
  }
}
```

- **`sandbox_mode: "workspace"`** — the default (unset also means
  `workspace`), stated here so the file is self-documenting. Bash children
  run kernel-confined to the workspace filesystem. `strict` upgrades this to
  "refuse to exec when the sandbox cannot attach"; only `"off"` in this same
  global file disables the sandbox, and a project file can never override
  any of these three choices downward.
- **`auto_escalate_commands: ["go", "grep", "tail", "head"]`** — pre-grants
  the sandbox-escalation prompt for these commands. The mediated `git`/`gh`
  tools (see below) already run host-side with credentials, so they don't
  belong on this list; the entries here are the build toolchain (`go`) and
  the read-only utilities (`grep`, `tail`, `head`) that occasionally touch
  paths outside the sandbox (toolchain caches, system files) and would
  otherwise stop for a per-command escalation prompt. The trust anchor for
  the list is blunt: put on it exactly the commands you would run yourself
  without reading their arguments. Prefix entries for finer control —
  `["go build", "go test"]` pre-approves those but still prompts for
  `go run <anything>`. Compound commands (`grep a f && tail g`) are covered
  only when *every* program matches. Despite the name, this list *removes*
  the escalation prompt rather than raising one — "escalate" refers to
  crossing the sandbox boundary, not to a dialog (see
  [security/CONFIGURATION.md](security/CONFIGURATION.md#how-a-request-is-evaluated)).
  The list is per-language: in a Node repo use `npm`/`node`/`npx`, in
  Python `python`/`pip`/`pytest` — whatever toolchain legitimately touches
  paths outside the workspace.
- **`banned_commands: ["git", "gh"]`** — extends the built-in deny list:
  these program names are *hard-denied* in `bash`, no prompt, no
  escalation, headless or interactive. This is the strictest git/gh
  posture: the mediated `git`/`gh` tools (validated argv, origin pinning,
  secret gates, host-side credentials) are the only path to either
  capability. Operations the mediated tools deliberately don't cover
  (`git clone`, `git submodule`, raw `gh api`) need `git`/`gh` removed
  from this list for the duration — and even then the raw tier-gating
  below still applies.
- **`trust_toolchain_caches: true`** — the default posture, stated here so
  the file is self-documenting. It widens the writable path set to the
  language-runtime cache roots (`~/.npm`, `~/.cache/pip`, `~/.cargo/...`,
  `~/.m2/repository`, `~/.gradle/...`) plus `GOMODCACHE`, so workspace
  builds keep working inside the sandbox. Set it to `false` to route cache
  access back through per-command escalation. Security-relevant home paths
  (`~/.ssh`, `~/.aws`, browser profiles) stay outside the writable set
  either way.
- **`sandbox_limits`** — optional kernel resource caps so a runaway build
  can't fork-bomb or fill your disk. Omit for no caps. Prefer
  `max_file_mb` over `max_procs`: `RLIMIT_NPROC` counts *every* thread of
  your real UID (including the editor, LSP, and browser you already run),
  so a cap near your host's normal thread count makes sandboxed builds
  fail to spawn threads. Phosphor warns at startup when `max_procs` is
  too close to current usage; omit it unless you need the guard.
- **`tools.git.push_policy: "feature_branches"`** — how the mediated `git`
  tool approves pushes. The default `"prompt"` gates every push (and fails
  closed headless); `"feature_branches"` lets YOLO and headless runs push
  any non-default branch unattended. Pushes to the default branch, diffs
  touching `.github/workflows/`, force pushes, and secret-gate hits stay
  gated regardless of the policy. Operator-floored: a project file can
  only tighten it.
- **`tools.gh.token_env: "PHOSPHOR_GH_TOKEN"`** — defense in depth for the
  mediated `gh` tool: host-side `gh` inherits `gh auth login` state, which
  often carries broad scopes; setting this makes `gh` use a repo-scoped
  fine-grained PAT (recommended: `contents: write`, `pull_requests:
  write`, no `workflows`, no admin) from the named environment variable
  instead. The token value lives in the environment, never in the config
  file, and is never logged or returned to the model. The `token_env`
  value itself may use the same variable forms as provider `api_key` —
  `NAME`, `"$VAR"`, `"${VAR}"` — resolved at load time; the resolved
  value is the variable *name*, and the token is read fresh from that
  variable on every `gh` call. The bare name shown above is equivalent
  and recommended; the template forms are for setups that select the
  variable indirectly, e.g. `"token_env": "$PHOSPHOR_GH_TOKEN_NAME"`
  where `PHOSPHOR_GH_TOKEN_NAME` itself holds `PHOSPHOR_GH_TOKEN`.
  Command substitution (`$(cmd)`) is rejected outright: the value is
  resolved while the repository is still untrusted, so a workspace
  config file must never be able to run a shell command at load time.

  Setting `token_env` is not by itself a guarantee. If the selector
  variable is unset, resolves to a name that does not exist, or names a
  variable whose token is empty, `gh` falls back to host authentication
  with a warning. Before relying on the restriction — especially for
  unattended jobs — verify the resolved variable name and confirm its
  token is nonempty.

  This is the one optional-looking line that matters most in a high-trust
  setup: `sandbox_mode`, `banned_commands`, and `trust_toolchain_caches`
  protect your *machine*, while `token_env` is the only control protecting
  your *GitHub account*. Unset, `gh` falls back to your `gh auth login`
  state — usually a token spanning every repo you can access. The
  mediated tool gates *which operations* run; `token_env` gates *what the
  credential can reach*, and it is the guard that still stands if a
  prompt-injected run slips past the tier gates. An interactive session
  would notice a rogue push; a cron job would not — and the credential
  doesn't care which mode it's used in.

### Project config — the consent shortcuts

```json
{
  "$schema": "https://raw.githubusercontent.com/hackafterdark/phosphor/main/schema.json",
  "permissions": {
    "allowed_tools": [
      "view", "ls", "glob", "grep", "workspace_search", "semantic_search",
      "structural_search", "lsp_diagnostics", "lsp_references", "lsp_restart",
      "todos", "scan_secrets", "agent", "fetch", "download", "agentic_fetch",
      "sourcegraph", "web_fetch", "web_search", "tool_search",
      "memory", "memory_search", "memory_read",
      "phosphor_info", "phosphor_logs", "phosphor_docs",
      "job_output", "job_kill",
      "edit", "multiedit", "append", "write",
      "git", "gh",
      "bash"
    ],
    "allow_commands": [
      "go build", "go test", "go vet", "go mod", "go generate",
      "gofumpt", "golangci-lint", "gofmt"
    ]
  }
}
```

- **"allowed_tools"** — everything that carries the everyday loop without
  a prompt, grouped by role:

  | Group | Tools |
  |---|---|
  | Read/inspect | `view`, `ls`, `glob`, `grep`, `workspace_search`, `semantic_search`, `structural_search`, `lsp_diagnostics`, `lsp_references`, `lsp_restart` |
  | Plan & audit | `todos`, `scan_secrets`, `phosphor_info`, `phosphor_logs`, `phosphor_docs` |
  | Subagents & memory | `agent`, `memory`, `memory_search`, `memory_read` |
  | Network & research | `fetch`, `download`, `agentic_fetch`, `sourcegraph`, `web_fetch`, `web_search`, `tool_search` |
  | Background jobs | `job_output`, `job_kill` |
  | File editing | `edit`, `multiedit`, `append`, `write` |
  | Version control | `git`, `gh` (mediated — see below) |
  | Shell | `bash` |

  Edits stay inside the workspace (pathguard), the workspace is git-tracked,
  and `git checkout` undoes any damage — that's the argument for including
  `edit`/`write` here in a high-trust setup. Including `bash` itself is the
  same trust argument one level further: with `banned_commands: ["git",
  "gh"]` in the global file and the sandbox confining the filesystem, the
  blast radius of a prompt-free shell is the workspace plus the toolchain
  caches. Leave anything you're less comfortable with off the list and it
  keeps prompting.
- **"git" and "gh" on "allowed_tools"** — these are the *mediated* git/gh
  tools, not raw shell access. They run host-side with credential access
  while the model stays blind to secrets, and every call is validated
  against a strict tier table: read-only calls (`git status`, `gh pr
  view`, `gh pr checks`) never prompt; local calls (`git add`, `git
  commit`, `gh pr create`) follow this allow-list; gated calls (`git push`
  to the default branch, `git pull`, `git merge`, `git rebase`) always
  prompt regardless of anything set here. This is where the everyday `git
  commit` / `gh pr create` loop is silenced — the tools pre-scan commits,
  pushes, and GitHub writes for secrets and block on a hit.
- **"allow_commands"** — argument-level auto-approval for the toolchain:
  the build/test/vet/mod/generate verbs, and the formatters.
  "git"/"gh" do **not** belong here in this setup: raw "git"/"gh" typed
  into "bash" is tier-gated against the mediated tools' validators
  anyway — read-only subcommands stay unblocked, and repo-mutating or
  credential-touching invocations ("git commit", "git push", "gh pr
  create") route to a prompt that allow-lists and YOLO cannot grant
  (denied headless). With `banned_commands: ["git", "gh"]` in the global
  file, raw git/gh never even reach that gate — they're denied outright.
  A bare name ("go") covers every invocation; a prefix ("go build")
  covers that subcommand only; compound commands prompt unless every
  part matches; anything the parser can't statically verify (command
  substitution, subshells) falls through to the prompt. This silences
  the *prompt* only — the sandbox still runs the command.

With both files in place, launch with `phosphor --yolo` (or press `ctrl+y`)
if you want no permission prompts even for the off-list tools — or skip `--yolo`
and let the allow-lists carry the loop while anything unusual still asks.
Note that `--yolo` and session grants still never grant sandbox
escalation; only `auto_escalate_commands` does that, deliberately. For
the same reason, `--yolo` never unlocks raw repo-mutating `git`/`gh` in
`bash` — use the mediated tools, which run host-side anyway.

## How escalation works

The sandbox is a policy ceiling, never a permission gate. When a confined
command touches something outside its allowance (git reaching `~/.ssh`, `go
build` reaching the build cache), the flow is:

```mermaid
flowchart TD
    A[Confined command denied by the sandbox] --> B["Tool result marked sandbox-denial:"]
    B --> C[Agent retries once with sandbox escalate]
    C --> D{Command on tools.bash.auto_escalate_commands?}
    D -- yes --> E[Runs unsandboxed, logged at warn level]
    D -- no --> F[Explicit per-command prompt: Run command outside the sandbox]
    F -- approved --> E
    F -- denied --> G[Stays denied]

    style F fill:#4c3d00,stroke:#f0b429,stroke-width:2px,color:#ffffff
```

Three properties worth internalizing:

1. **The escalation prompt bypasses every shortcut.** YOLO mode, tool
   allow-lists, hook pre-approvals, auto-approved sessions, and session
   permission caches all *never* grant it — unless the command is on
   `auto_escalate_commands`, where the operator pre-granted it at config
   time.
2. **Escalation is per-command and observable.** The bash tool span carries
   `phosphor.security.sandbox_mode`, `phosphor.security.sandbox_escalated`,
   and `phosphor.security.sandbox_escalation_denied`, and every unsandboxed
   escalation logs at warn level: `Sandbox escalation approved by user;
   running unsandboxed`.
3. **A permission grant is never a de-escalation.** Approving `git push`
   says nothing about whether it runs sandboxed; those are separate
   decisions on separate layers.

## What this setup can never relax

No matter what `permissions`, `--yolo`, or session grants say:

| Boundary | Enforced by |
|---|---|
| File access confined to the workspace | pathguard + kernel sandbox |
| Banned/dangerous commands (`shutdown`, fork bombs, network utilities) | bash command policy |
| Inline interpreter payloads (`sh -c '<payload>'`), `wsl`, host shells | escape-hatch gating |
| Secret material reaching the model or the wire | redaction stack (on by default) |
| Credential paths (`~/.ssh`, `~/.aws`, `.env`) | deny-read + sensitive-file redaction |
| Raw repo-mutating `git`/`gh` in `bash` | `banned_commands` hard-denial (this setup); without it, tier gating via `BypassShortcuts` (interactive prompt; denied headless) |
| Sandbox-escalation decisions | explicit prompt or `auto_escalate_commands` |

## When prompts still appear

Auto-approval of escalations is argv-verified and deny-by-default. Even with
the setup above, a prompt is *correct* behavior in these cases:

| Command | Why it prompts |
|---|---|
| `rm .git/index.lock && rm tmp.log` | Compound command — `rm` isn't allowlisted, and **every** program in a compound must match; separately, `.git/` writes are fenced |
| `go run ./cmd/thing` | `allow_commands` lists verb-prefixed entries (`go build`, `go test`, …); `go run` matches none of them, so it prompts at the consent layer even though bare `go` is on `auto_escalate_commands` |
| `rm somefile` | `rm` isn't on `auto_escalate_commands` |

With `banned_commands: ["git", "gh"]` there is no prompt at all for raw
git/gh — attempts are denied outright ("command is not allowed for security
reasons"), in both interactive and headless runs. Operations the mediated
tools don't cover (`git clone`, `git submodule`, raw `gh api`) simply aren't
available until you edit the global config.

The same strictness applies to `permissions.allow_commands` — the argv
parser can't be tricked by dynamic program names, subshells, or
substitutions. Raw `git`/`gh` typed into `bash` is gated against the
mediated tools' tier table regardless of these lists: read-only
subcommands stay unblocked, everything else prompts interactively and is
denied headless. Day-to-day git/gh work — including heredoc-style commit
messages — should go through the mediated `git`/`gh` tools, where it is
credential-capable *and* secret-scanned without any shell quoting at all.

### Network egress

The workspace sandbox confines the **filesystem**, not the network — `gh
pr create` and `git push` reach GitHub from inside the sandbox without any
extra config. If your loop uses raw network utilities (`curl`, `wget`,
`nc`, `ssh`), those are blocked by default and gated by a separate opt-in
policy:

```json
{
  "tools": {
    "bash": {
      "network": {
        "enabled": true,
        "allowed_commands": ["curl", "wget"],
        "host_allowlist": ["github.com", "api.github.com"]
      }
    }
  }
}
```

Put this in the global config like the other `tools.bash.*` trust grants.
`host_allowlist` supports exact hosts, `.suffix` wildcards, and CIDR
ranges; link-local/metadata ranges stay hard-denied regardless.

## Verifying the setup

- `phosphor_info` shows the `[sandbox]` report — what is actually active,
  including whether a config value was reverted as an illegal downgrade.
- `phosphor_logs` shows revert warnings like
  `Ignored workspace/project override that would weaken a security setting`
  if a checked-out repo ever tried to loosen your floor.
- Escalation decisions appear at warn level, so you can audit exactly which
  commands ran unsandboxed.

## Other toolchains

The recipe is toolchain-neutral — swap the allow-lists. Everything else
(`sandbox_mode`, `banned_commands: ["git", "gh"]`, `trust_toolchain_caches`,
`push_policy`, `token_env`) is toolchain-independent and stays identical:

| Toolchain | `allow_commands` (project) | `auto_escalate_commands` (global) |
|---|---|---|
| Go | `go build`, `go test`, `go vet`, `go mod`, `go generate`, `gofumpt`, `golangci-lint`, `gofmt` | `go` |
| Rust | `cargo build`, `cargo test`, `cargo clippy` | `cargo` |
| Node | `npm run`, `npm test`, `npm install`, `npx` | `npm`, `npx` |
| Python | `pytest`, `ruff`, `mypy` | `python`, `pip` |

For any of them, `git` and `gh` go through the mediated tools
(`allowed_tools`, with `banned_commands` keeping raw git/gh out of `bash`),
and `trust_toolchain_caches: true` covers the
npm/pip/cargo/Maven/Gradle cache roots automatically. Read-only utilities
like `grep`, `tail`, and `head` can go on `auto_escalate_commands` for any
toolchain — they only escalate when the sandbox genuinely can't satisfy
them.

## See also

- [tools/GIT_GH_MEDIATION.md](tools/GIT_GH_MEDIATION.md) — the mediated
  `git`/`gh` tools: tier tables, push policy, secret gates, and the raw
  `git`/`gh` gating in `bash`.
- [security/CONFIGURATION.md](security/CONFIGURATION.md) — every security
  control, the full evaluation-order table, and the kernel sandboxing
  details.
- [security/WORKSPACE_HARDENING.md](security/WORKSPACE_HARDENING.md) — the
  workspace threat model behind pathguard.
- [adr/0016-os-level-sandboxing.md](adr/0016-os-level-sandboxing.md) — why
  the enforcement layer is kernel-side.
