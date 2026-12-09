# Phosphor Security Configuration

This guide covers every security control that can be managed via the
`phosphor.json` configuration file and the `.phosphorignore` file.

## Table of Contents

- [Ignoring Files](#ignoring-files)
- [Permission Prompts](#permission-prompts)
  - [Allowing Tools](#allowing-tools)
  - [YOLO Mode](#yolo-mode)
  - [Unattended Mode at a Glance](#unattended-mode-at-a-glance)
- [Disabling Built-In Tools](#disabling-built-in-tools)
- [Disabling Skills](#disabling-skills)
- [MCP Server Security](#mcp-server-security)
  - [Disabling MCP Servers](#disabling-mcp-servers)
  - [Disabling MCP Tools](#disabling-mcp-tools)
  - [Redacting Sensitive MCP Results](#redacting-sensitive-mcp-results)
- [Provider Security](#provider-security)
  - [Disabling Providers](#disabling-providers)
  - [Locking Down Default Providers](#locking-down-default-providers)
  - [Disabling Provider Auto-Update](#disabling-provider-auto-update)
- [Observability Security](#observability-security)
- [Telemetry opt-out](#telemetry-opt-out)
- [Tool Limits and Timeouts](#tool-limits-and-timeouts)
- [Network Egress Hardening](#network-egress-hardening)
- [Hooks as Security Gateways](#hooks-as-security-gateways)
- [Secret Redaction](#secret-redaction)

---

## Ignoring Files

Phosphor respects `.gitignore` files by default, but you can also create a
`.phosphorignore` file to specify additional files and directories that
Phosphor should ignore. This is useful for excluding files that you want in
version control but don't want Phosphor to consider when providing context.

The `.phosphorignore` file uses the same syntax as `.gitignore` and can be
placed in the root of your project or in subdirectories.

---

## Permission Prompts

By default, Phosphor will ask you for permission before running tool calls
that modify the filesystem or execute shell commands. You can control this
behavior via configuration or the `--yolo` CLI flag.

### The Project's Position: Consent vs. Enforcement

Permission prompts are Phosphor's **consent layer, not its enforcement
layer**. A prompt is a human decision point — it can be delegated, batched,
or skipped for the session. Real containment lives one layer down: the
kernel sandbox (`tools.bash.sandbox_mode`), the pathguard (workspace
confinement), and argv-level policy checks. **No permission grant — session
auto-approval, allow-lists, or YOLO mode — can relax those boundaries.**
That is why this documentation separates "what asks you" from "what stops
the agent", and why every opt-in below only silences the prompt.

The enforcement layer is described in [OS-level sandboxing
(ADR-0016)](../adr/0016-os-level-sandboxing.md) and the
[Bash sandbox section](#kernel-sandboxing-for-bash-children) below; the
consent layer is configured in
[TOOLS_AND_PERMISSIONS.md](../configuration/TOOLS_AND_PERMISSIONS.md) and this page.

### Defaults and Session Grants

By default **every** tool that mutates state or runs shell commands prompts
for approval — including `git`, `go build`, and file edits. There is no
built-in allowlist of "safe" commands; if a command ran without a prompt,
one of the opt-ins below is active.

When a prompt appears you can choose **Allow for this session**. That grant
is *command-agnostic by design*: it covers the tool and action (e.g. bash
execute) for the rest of the session, regardless of arguments. So after one
session grant on the bash tool, later `git` or `go test` invocations run
without further prompts. The grant:

- resets when the session ends (and is scoped to that session);
- never applies to sandbox escalation — a request to run outside the
  sandbox always prompts, per-command, even for auto-approved sessions;
- never relaxes the sandbox, pathguard, or banned-command checks, which
  apply to every command the session grants run.

This mirrors the industry-standard split between coarse session consent
and fine-grained static authorization: if you want argument-level control
rather than blanket trust, use `permissions.allow_commands` (next section)
instead of a session grant.

### How a Request Is Evaluated

Every tool call goes through this shortlist, in order. The first match
decides; everything else falls through to the interactive prompt:

| # | Layer | Source | Granularity | Lifetime |
|---|-------|--------|-------------|----------|
| 1 | YOLO mode | `--yolo` / `ctrl+y` | every tool | session |
| 1 | Cron / scheduled jobs | cron service forces YOLO per job | every tool | per job run |
| 2 | Tool allow-list | `permissions.allowed_tools` | tool (or tool+action) | persists |
| 3 | Command allow-list | `permissions.allow_commands` | argv prefix, deny-by-default | persists |
| 4 | Hook pre-approval | `PreToolUse` hook returning `allow` | per tool call | per call |
| 5 | Session grant | "Allow for this session" | tool+action, argument-agnostic | session |
| 6 | Interactive prompt | you | per call | per call |

Regardless of where the decision lands, the enforcement layer (sandbox,
pathguard, banned commands, escalation carve-out) evaluates the *same*
command on its own terms — a granted prompt is never a granted boundary.

```mermaid
flowchart TD
    A[Tool call issued by the agent] --> B{Consent layer}
    B -- allowed_tools / allow_commands / yolo / session grant --> C[Runs without a prompt]
    B -- nothing matches --> P["Interactive User Prompt: approve this tool call?"]
    P -- denied --> X[Blocked]
    P -- approved --> D
    C --> D{Enforcement layer}
    D --> E[pathguard: workspace confinement]
    D --> F[banned-command checks]
    D --> G[kernel sandbox: confined exec]
    G -- sandbox denial --> H[Tool result marked sandbox-denial:]
    H --> I{Command on tools.bash.auto_escalate_commands?}
    I -- yes --> J[Runs unsandboxed, logged at warn level]
    I -- no --> K["Interactive User Prompt: Run command outside the sandbox?"]
    K -- approved --> J
    K -- denied --> L[Stays denied]

    style P fill:#4c3d00,stroke:#f0b429,stroke-width:2px,color:#ffffff
    style K fill:#4c3d00,stroke:#f0b429,stroke-width:2px,color:#ffffff
```

Note that the escalation branch (bottom right) sits *after* consent and is
gated by its own allow-list, `tools.bash.auto_escalate_commands`. It is
commonly misread: "escalate" refers to crossing the *sandbox* boundary, not
to raising a dialog. Listing a command there **removes** the escalation
prompt — the operator pre-granted the unsandboxed run at config time
(`bash.go` logs `Auto-approved sandbox escalation for allowlisted
command`). Commands *not* on the list get the prompt
"Run command outside the sandbox: …", and that prompt is the one dialog
**no** consent shortcut bypasses: YOLO mode, tool allow-lists, hook
pre-approvals, and session grants never grant an unsandboxed run.

Cron/scheduled jobs sit on the consent layer exactly like YOLO: the cron
service force-enables YOLO for every job run (there is no human to answer
prompts), so *unattended mode = YOLO* for all consent decisions. If such a
run reaches the escalation prompt, there is no one to approve it — the
request fails closed (the command stays denied and the job continues),
which is why `auto_escalate_commands` matters doubly for scheduled work.

### Allowing Tools

If you'd like to allow certain tools to be executed without prompting you for
permissions, list them in `permissions.allowed_tools`:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "permissions": {
    "allowed_tools": [
      "view",
      "ls",
      "glob",
      "grep",
      "edit",
      "mcp_context7_get-library-doc"
    ]
  }
}
```

Tools listed here will execute without a permission prompt. All other tools
will still require approval. Use this with care — only whitelist read-only
or low-risk tools.

There are **no default allow-lists**: `allowed_tools` and `allow_commands`
start empty, and everything prompts (see *Defaults and Session Grants*
above). The natural way to build them is to work interactively first: each
prompt names the tool and action you're being asked about, and if you find
yourself approving the same tool or command over and over, those are exactly
the entries to add to the config. Session grants are session-scoped and
reset at session end; a persistent config is the only way to carry a grant
into headless or cron runs.

### Allowing Commands

To auto-approve individual shell commands without whitelisting the whole bash
tool, list command prefixes in `permissions.allow_commands`:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "permissions": {
    "allow_commands": ["git", "gh", "go build", "go test", "go vet"]
  }
}
```

Each entry is matched against the parsed command: a bare name (`git`) covers
every invocation of that program; a prefix (`go build`) covers only that
program and subcommand. Compound commands (`git add -A && git commit`) are
auto-approved only when **every** program in them matches — `git status &&
rm -rf /` still prompts. The check is deny-by-default: anything the parser
cannot statically verify (command substitution, subshells, dynamic program
names) falls through to the normal prompt.

This shortcut silences the permission prompt only. It never bypasses the
sandbox, pathguard, or dangerous-command checks, and sandbox escalation
prompts always reach you.

### YOLO Mode

You can skip **all** permission prompts entirely by running Phosphor with the
`--yolo` flag:

```bash
phosphor --yolo
```

Or via the `ctrl+y` keyboard shortcut to toggle it mid-session. Be very, very
careful with this feature — it disables every permission gate for the session.

> **Note:** YOLO mode is a session-level override set at startup. It cannot
> be toggled back on once the session begins in server mode (first-wins
> semantics). In the TUI, it can be toggled on and off with `ctrl+y`.

---

## Unattended Mode at a Glance

Unattended runs — `--yolo` sessions, cron/scheduled jobs, and headless
clients — have no human to answer prompts, so consent decisions are resolved
without one. This section consolidates what that means in practice and which
knobs change the outcome.

Note that the run modes differ: an interactive `--yolo` session still has a
UI attached, so consent prompts (including gated-tier approvals) can be shown
and answered by a human. Cron jobs force YOLO and run fully unattended.
Headless runs (`phosphor run`) default `--yolo` to false: their
non-interactive permission service **denies** any prompt that is not
pre-granted by an allow-list or another persistent grant, so headless work
needs an explicit grant or `--yolo` to approve permissions.

### What runs without a human

| Layer | Behavior unattended |
|-------|---------------------|
| Consent prompts (tools, commands, session grants) | Auto-approved in cron jobs (YOLO is forced); interactive `--yolo` sessions prompt and can be answered by a human; headless runs deny unless pre-granted |
| Read-only tool tier (e.g. `git status`, `gh pr view`) | Runs, no prompt needed anyway |
| Local tool tier (e.g. `git add`, `git commit`, `gh pr create`, `gh release create/edit`) | Runs under the normal permission policy: auto-approved in cron jobs and `--yolo` sessions; denied in headless runs without a pre-grant |
| Gated tool tier (e.g. `git pull`, `git merge`, `git rebase`, `git reset --hard`, `git clean`, `gh pr checkout`, `gh release delete`) | **Denied** in runs without a permission responder — gated operations require explicit human approval and fail closed when no one can be asked. Interactive `--yolo` sessions still show the prompt and a human can approve it. |
| Sandbox escalation ("run outside the sandbox") | **Denied** (fails closed) unless pre-granted via `tools.bash.auto_escalate_commands` |

The gated tier is the mechanism that keeps destructive operations out of
unattended runs by construction: YOLO, allow-lists, and hook pre-approvals
cannot grant it. See
[Mediated `git` and `gh` Tools](../tools/GIT_GH_MEDIATION.md#approval-tiers)
for the full tier tables.

### Knobs that change unattended behavior

| Knob | Effect |
|------|--------|
| `tools.git.push_policy: "feature_branches"` | Unattended runs may push non-default branches without prompting. Default-branch pushes, `.github/workflows/` pushes, and secret-gate hits stay gated regardless. Operator-floored: workspace config can only tighten. |
| `tools.bash.auto_escalate_commands` | Pre-grants unsandboxed execution for listed commands, removing the escalation prompt (the one prompt no consent shortcut bypasses). Matters doubly for scheduled work, where a denial fails closed. |
| `permissions.allowed_tools` / `permissions.allow_commands` | Persistent allow-lists. `allowed_tools` matches a tool name or tool-and-action (e.g. `["bash"]` bypasses consent for every bash command) without restricting arguments; `allow_commands` is the argument-scoped list for shell commands. Redundant under forced YOLO, but they carry into headless runs where session grants do not. |
| `security.disable_yolo` | Operator pin: YOLO cannot be enabled at all. Cron jobs are skipped entirely — the service returns before creating a session, so scheduled work does not run rather than running with prompts denied. Use when unattended work must stay maximally conservative. |
| `options.disabled_tools` | Removes tools entirely; the agent never sees them, unattended or not. |
| `tools.bash.banned_commands` | Hard-denial list enforced at the shell layer regardless of consent mode. |
| `agents.<name>.allowed_tools` | Per-agent tool allow-list, applied in every mode including cron jobs. |

### What stays enforced regardless

Consent mode never relaxes the enforcement layer (see
[Consent vs. Enforcement](#the-projects-position-consent-vs-enforcement)
above): unattended runs preserve the controls that are configured, rather
than changing which checks apply. Workspace path confinement, banned-command
checks, and secret gates evaluate every command on their own terms in
unattended runs exactly as they do interactively. The kernel sandbox applies
when `sandbox_mode` is `workspace` or `strict` (it is disabled with
`sandbox_mode: "off"`, and pre-granted escalation commands run unsandboxed),
and egress policy applies when egress hardening is enabled (it is off by
default).

---

## Disabling Built-In Tools

If you'd like to prevent Phosphor from using certain built-in tools entirely,
disable them via the `options.disabled_tools` list. Disabled tools are
completely hidden from the agent — it will not know they exist.

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "options": {
    "disabled_tools": ["bash", "sourcegraph"]
  }
}
```

To disable tools exposed by MCP servers, see [Disabling MCP Tools](#disabling-mcp-tools).
The mediated `git` and `gh` tools are enabled by default and can be turned
off the same way — see [Mediated `git` and `gh` Tools](../tools/GIT_GH_MEDIATION.md).

---

## Disabling Skills

If you'd like to prevent Phosphor from using certain skills entirely, disable
them via the `options.disabled_skills` list. Disabled skills are hidden from
the agent, including builtin skills and skills discovered from disk.

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "options": {
    "disabled_skills": ["phosphor-config"]
  }
}
```

---

## MCP Server Security

MCP (Model Context Protocol) servers are user-installed extensions that
provide additional tools to the agent. Phosphor provides several controls
for managing MCP security.

### Disabling MCP Servers

To completely disable an MCP server and prevent any of its tools from being
available:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "mcp": {
    "context7": {
      "type": "stdio",
      "command": "npx",
      "args": ["-y", "@upstash/context7@latest"],
      "disabled": true
    }
  }
}
```

### Disabling MCP Tools

To disable specific tools from an MCP server while keeping the rest available,
use `disabled_tools`:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "mcp": {
    "context7": {
      "type": "stdio",
      "command": "npx",
      "args": ["-y", "@upstash/context7@latest"],
      "disabled_tools": ["get-library-doc"]
    }
  }
}
```

### Enabling Only Specific MCP Tools (Allow List)

To restrict an MCP server to only a subset of its tools, use `enabled_tools`
as an allow list:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "mcp": {
    "context7": {
      "type": "stdio",
      "command": "npx",
      "args": ["-y", "@upstash/context7@latest"],
      "enabled_tools": ["get-library-doc"]
    }
  }
}
```

### Redacting Sensitive MCP Results

To prevent sensitive data (credentials, secrets, tokens) from leaking into
OpenTelemetry traces, list MCP server names in
`observability.sensitive_mcp_servers`. Results from these servers will be
redacted in distributed tracing:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "observability": {
    "endpoint": "otel-collector:4317",
    "sensitive_mcp_servers": ["vault", "secret-manager"]
  }
}
```

---

## Provider Security

### Disabling Providers

To prevent a configured provider from being used:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "providers": {
    "openai": {
      "disable": true
    }
  }
}
```

### Locking Down Default Providers

By default, Phosphor merges your config with built-in default providers. To
prevent this and require fully explicit provider configuration:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "options": {
    "disable_default_providers": true
  }
}
```

When enabled, providers must be fully specified in the config file with
`base_url`, `models`, and `api_key` — no merging with defaults occurs.

### Disabling Provider Auto-Update

To prevent Phosphor from automatically fetching updated provider model lists:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "options": {
    "disable_provider_auto_update": true
  }
}
```

---

## Observability Security

Phosphor supports OpenTelemetry for distributed tracing. The following
controls help manage what data is exported:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "observability": {
    "endpoint": "otel-collector:4317",
    "service_name": "phosphor",
    "protocol": "grpc",
    "sampling_rate": 0.1,
    "resource_attributes": {
      "environment": "production"
    },
    "sensitive_mcp_servers": ["vault"]
  }
}
```

- **`endpoint`**: When empty, OTel is disabled (no-op). Set this to enable
  trace export.
- **`sampling_rate`**: Controls the fraction of traces exported (0.0–1.0).
  Lower values reduce data leakage risk at the cost of observability.
- **`sensitive_mcp_servers`**: MCP server names whose tool results are
  redacted from traces to prevent credential/secrets leakage.

---

## Tool Limits and Timeouts

You can constrain the scope of file-searching tools to limit the agent's
blast radius:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "tools": {
    "ls": {
      "max_depth": 10,
      "max_items": 100
    },
    "grep": {
      "timeout": 10000000000
    }
  }
}
```

- **`tools.ls.max_depth`**: Maximum directory traversal depth for `ls` (default
  `0` = unlimited).
- **`tools.ls.max_items`**: Maximum number of items returned by `ls` (default
  `1000`).
- **`tools.grep.timeout`**: Timeout for grep operations, in nanoseconds
  (default `5000000000` = 5s). The value is decoded as a plain JSON number;
  `"10s"`-style duration strings are rejected at config load.

---

## Network Egress Hardening

Phosphor's web-fetch and web-search tools operate under an **Adaptive Trust**
network firewall. Every outgoing HTTP request is intercepted by a
`securityTransport` (a custom `http.RoundTripper`) before execution, validated
against a layered trust hierarchy, and logged as an OTel span.

### Trust Hierarchy

When the transport intercepts a request, it checks in this order:

1. **In-memory allow list** — session-local, populated by the user prompt.
2. **Workspace-level allow list** — `.phosphor/allowed_domains.json` or
   `.local/.phosphor/allowed_domains.json`.
3. **Global-level allow list** —
   `~/.phosphor/allowed_domains.json` or
   `$XDG_CONFIG_HOME/phosphor/allowed_domains.json`.
4. **Fallback to user prompt** — the TUI shows
   *"WebFetch is requesting access to `[host]`. Allow this domain?"*
   - **Allow** → host added to in-memory allow list and request resumes.
   - **Deny** → request blocked; host added to a temporary deny list for the
     current session.

### Configuration: `cfg.Tools.WebFetch`

These fields let you override the IP-block policy:

| Field | Type | Default | Description |
|---|---|---|---|
| `IPAllowList` | `[]string` | `[]` | CIDR or literal IPs allowed to be reached |
| `AllowRawIPs` | `bool` | `false` | Opt-in for raw IP access (default: FQDN required) |

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "tools": {
    "web_fetch": {
      "ip_allow_list": [
        "192.168.0.0/24",
        "10.0.0.0/8",
        "127.0.0.1"
      ],
      "allow_raw_ips": true
    }
  }
}
```

**How it works** when `securityTransport` intercepts a raw IP request:

| Source | Behavior |
|---|---|
| 127.0.0.1 / ::1 (localhost) | Always allowed, no config needed. |
| `IPAllowList` | Literal match or CIDR match via `matchCIDR`. |
| `AllowRawIPs = true` | Allowed (if no CIDR match). |
| No match | TUI prompt: *"WebFetch is requesting access to `[host]`. Allow this domain?"* |

### Security Properties

| Property | Description |
|---|---|
| Fail-closed | No network requests succeed until the agent confirms the domain is trusted. |
| IP-block policy | Raw IP addresses are rejected — FQDNs required. |
| Opt-in overrides | `AllowRawIPs` + `IPAllowList` (CIDR) allow raw IPs for local/network development. |
| Layered trust | Workspace + global allow lists + session allow list + user prompt. |
| OTel observability | Every allow/deny/event is captured as an OTel span with structured attributes. |
| Cacheable | User approvals persist across requests (in-memory cache), but are session-local. |
| Shared transport | Both `web_fetch` and `web_search` share the same `*http.Client` → same `securityTransport`. |

### Allow-list File Formats

Both allow-list files are plain JSON arrays of domain strings. Case-insensitive
matching via `strings.EqualFold`.

**Global allow list** (`~/.phosphor/allowed_domains.json`)

```json
[
  "github.com",
  "npmjs.com",
  "pkg.go.dev"
]
```

**Workspace allow list** (project-local)

```json
[
  "api.internal.dev",
  "staging.example.com",
  "docs.company.local"
]
```

### Files Modified

- `pkg/agent/tools/web_fetch.go` — security transport, allow lists, TUI prompt wiring.
- `pkg/agent/tools/web_search.go` — sanitization, OTel tagging, random delay, nil-client panic.
- `pkg/agent/coordinator.go` — `tuiAllowPrompt` field and wiring.
- `pkg/agent/agentic_fetch_tool.go` — call site updated to pass `c.tuiAllowPrompt`.

### Bash Network Egress Policy

The bash tool blocks network utilities by default. An optional opt-in policy
can allow selected command argv targets without disabling the rest of the shell
deny list.

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "tools": {
    "bash": {
      "network": {
        "enabled": true,
        "allowed_commands": ["curl", "wget", "nc"],
        "host_allowlist": [".github.com", "registry.npmjs.org", "10.0.0.0/8"]
      }
    }
  }
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | `bool` | `false` | Enables the network egress policy for bash commands. |
| `allowed_commands` | `[]string` | `[]` | Built-in network commands permitted when `enabled` is `true`. Empty allows all built-in network commands. |
| `host_allowlist` | `[]string` | `[]` | Hostnames, FQDN suffixes, IPs, or CIDR ranges permitted as outbound destinations. Empty permits any host that is not hard denied. |

Supported host patterns:

- Exact host or IP: `github.com`, `127.0.0.1`
- FQDN suffix: `.github.com`, `*.github.com`
- CIDR range: `10.0.0.0/8`, `fd00::/8`

Hard-denied targets cannot be overridden by `host_allowlist`:

- RFC 1918 private ranges and IPv6 private equivalents
- Loopback and unspecified addresses
- Link-local and metadata ranges including `169.254.0.0/16`
- `localhost`, `.localhost`, `metadata`, and `metadata.google.internal`

When `tools.bash.network` is absent or disabled, known network commands remain
blocked. User `tools.bash.banned_commands` always win over the network policy.
Commands outside the network command list are unaffected unless they are added
to `allowed_commands`; when they are added, destination arguments are checked
with the same host policy.

The policy is argv-based. It inspects expanded command arguments, not OS-level
socket syscalls. Commands that construct destinations dynamically after process
start, read URLs from files, or invoke other network-capable child processes
may bypass argv inspection. This is not a replacement for OS network isolation,
a brokered egress proxy, or provider-side network controls.

### Kernel Sandboxing For Bash Children

`tools.bash.sandbox_mode` confines bash child processes (and stdio MCP servers)
with kernel primitives instead of relying only on in-process guards:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "tools": {
    "bash": {
      "sandbox_mode": "workspace",
      "sandbox_limits": {
        "max_file_mb": 1024
      },
      "trust_toolchain_caches": true,
      "auto_escalate_commands": ["git", "gh", "go"]
    }
  }
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `sandbox_mode` | `string` | `workspace` | `off`, `workspace` (confine the filesystem kernel-side, degrade to in-process guards with a visible warning when unavailable), or `strict` (refuse to exec when enforcement cannot attach). Unset or invalid values run `workspace`; opt out explicitly with `off`. |
| `sandbox_limits.max_procs` | `uint64` | `0` | `RLIMIT_NPROC` cap. The kernel enforces it per-user (against all processes of the real UID), not per-subtree — the cap must stay well above the host's normal thread usage or sandboxed builds fail to spawn threads. `0` means no limit. |
| `sandbox_limits.max_file_mb` | `uint64` | `0` | `RLIMIT_FSIZE` cap, in MB, for files sandboxed children may create. `0` means no limit. |
| `trust_toolchain_caches` | `bool` | `true` | Trust the language-runtime cache roots and `GOMODCACHE` for bash path access. Default `true` so everyday builds stay inside the sandbox instead of raising escalation prompts; set `false` to route cache access back through per-command escalation. |
| `auto_escalate_commands` | `[]string` | none | Commands whose sandbox-escalation requests are granted without prompting — listing a command here *removes* the escalation prompt; unlisted commands always prompt. Entries follow the `permissions.allow_commands` syntax (`git`, `go build`); a compound command matches only when every program is covered. Populate it with your language's toolchain (`npm`, `python`, `pytest`, …), not just `go`. Operator-only: a workspace may narrow the list but never widen it. |

Per-platform enforcement:

- **Linux**: Landlock (filesystem) + seccomp (io_uring denial), wrapped through
  the binary's hidden `sandbox-exec` mode. Resource limits are applied in the
  wrapper before the sandbox attaches.
- **macOS**: the Seatbelt profile via `/usr/bin/sandbox-exec`; resource limits
  ride a second hidden `--rlimit-exec` re-exec wrapper.
- **Windows**: restricted token + per-command Job Object (kill-on-close,
  active-process and per-process memory caps). POSIX rlimits cannot be
  enforced on Windows — a spec that requests them is refused rather than
  silently promised.

Limits are validated at exec time: `max_procs` outside `[64, 100000]` or
`max_file_mb` above `1000000` refuses the exec (or the MCP connection) rather
than silently weakening the sandbox. Invalid or unset `sandbox_mode` values
run `workspace` — the sandbox is on by default, and only an explicit
`sandbox_mode: "off"` disables it. Because `sandbox_mode` is operator-only,
that opt-out must live in the trusted global config: a workspace or project
`phosphor.json` may raise the mode (`workspace` → `strict`) but a downgrade
to `off` is reverted to the operator floor and reported as an ignored
override. The `[sandbox]` report in `phosphor_info`
surfaces what is actually active.

**Escalation UX.** When a sandboxed command is denied, the tool result is
marked `sandbox-denial:` and the agent may retry once with
`sandbox="escalate"`. That retry goes through the permission system as a
separate, explicit grant ("Run command outside the sandbox"); the user
must approve it per command. The sandbox is a policy ceiling, never a
permission gate: approving a command never implies de-escalation, and the
escalation request is only honored when `sandbox_mode` is `workspace` or
`strict`. The escalation prompt uses the permission service's
`BypassShortcuts` path: YOLO mode, tool allowlists, hook pre-approvals,
auto-approved sessions, and session permission caches all **never** grant
it — every escalation is an explicit user decision, unless the command is
on `tools.bash.auto_escalate_commands`, in which case the operator has
pre-granted that command's escalations and the run proceeds unsandboxed
with a log line instead of a prompt. Escalations are
observable: the bash tool span carries `phosphor.security.sandbox_mode`,
`phosphor.security.sandbox_escalated`, and
`phosphor.security.sandbox_escalation_denied`, and every escalation is
logged at warn level.

**Escape-hatch gating.** Some binaries leave the host security domain even
under kernel confinement: `wsl` hands execution to the WSL2 VM kernel,
which host-side Landlock/seccomp cannot reach, and inline shell
invocations (`sh -c '<payload>'`, `bash -lc`, `zsh -s`, …) hide their
payload inside a quoted argument that argv-based policy never parses.
While `sandbox_mode` is `workspace` or `strict`, these `argv[0]`s are
denied by default — `wsl`, `cmd`, `powershell`, `pwsh`, and inline-exec
forms of `sh`/`bash`/`zsh`/`dash`/`ksh`/`ash`/`busybox` — with the
standard sandbox-denial contract, so the escalation flow above is the
only way through. Conventional script invocation (`sh script.sh`) is
unaffected: the script dispatcher confines the script file itself via
pathguard. The gate runs ahead of path confinement so the refusal is
always the marker + exit-126 contract rather than a confusing path-guard
parse of host-shell arguments.

**Toolchain caches (default-on).** A cache directory is trusted input for every
future build, so widening the writable set to language-runtime caches is a
consequential decision. The default is `true` so everyday builds stay inside
the sandbox instead of raising escalation prompts; set
`tools.bash.trust_toolchain_caches: false` to route cache access back through
per-command escalation. When trust is on, the sandbox and the in-process
pathguard both trust the narrowed cache roots — `~/.npm`, `~/.cache/pip`,
`~/.cache/uv`, `~/.cache/ccache`, `~/.cargo/registry`, `~/.cargo/git`,
`~/.m2/repository`, `~/.gradle/caches`, `~/.gradle/wrapper`,
`~/.gradle/native`, `~/.bun/install/cache`,
`$XDG_DATA_HOME/pnpm/store`, and `~/.nuget/packages` (honoring
`npm_config_cache`/`PIP_CACHE_DIR`/`UV_CACHE_DIR`/`XDG_CACHE_HOME`/`CCACHE_DIR`/`CARGO_HOME`/`MAVEN_HOME`/`GRADLE_USER_HOME`/`BUN_INSTALL`/`NUGET_PACKAGES`)
— so workspace builds (`npm install`, `pip install`, `cargo build`, `mvn`,
`gradle`) keep working inside the sandbox, and commands that *name* a cache
path in argv (`npm cache clean --cache ~/.npm`) pass the pathguard instead of
producing a confusing denial that looks like a sandbox refusal. The active
`GOMODCACHE` joins the trusted set for dependency-source inspection. The
standard library is deliberately excluded: `go doc` (and each toolchain's
own docs facility) resolves stdlib locally through the toolchain itself, so
stdlib source directories are never enumerated or trusted — that keeps the
pathguard and kernel read-only root sets in lockstep. The roots are
deliberately cache-scoped: `~/.cargo/bin` (on `PATH`), `~/.cargo/credentials`,
`~/.cargo/config.toml` (which can redirect the registry), `~/.m2/settings.xml`,
`~/.gradle/gradle.properties`, `~/.gradle/init.d` (any file there executes on
every future host Gradle build), and `$XDG_DATA_HOME/uv/credentials` (uv's
plaintext credential store) stay outside the trusted set, and
`~/.gradle/daemon` is the gradle exception: `registry.bin` inside it is the
host daemon's connection token, and a confined client that can read it can
submit builds to a daemon running outside the sandbox, so the dir is
deny-read rather than granted; `~/.gradle/native` is granted because
extracted native libraries carry no executable build logic. Cargo additionally
needs its two cache-lock files (`.package-cache`, `.package-cache-mutate`) at
the `CARGO_HOME` root writable — the mutate lock is taken in shared mode by
every plain `cargo build` — so Phosphor adds them as single-file writable
rules and pre-creates them when `CARGO_HOME` exists (kernel file rules need
the file to exist before the sandbox attaches; cargo recreates them itself
afterwards). One cache carries executable configuration: the granted
`~/.cache/ccache` includes `$CCACHE_DIR/ccache.conf`, whose
`prefix_command`/`prefix_command_cpp` options run arbitrary programs on
every cached compile — a writable cache is genuinely trusted input for
every future host build, which is the tradeoff the default accepts in
exchange for builds that stay inside the sandbox. Default true; set it
false to force cache access through per-command escalation, and once the
operator floor sets it false a workspace config cannot reopen it.
Security-relevant home paths (`~/.ssh`, `~/.aws`, browser profiles) stay
outside the writable set either way; extra readable/writable roots can be
added with `tools.bash.trusted_extra_roots`. That list is guard-railed at
config load: filesystem and drive roots (`/`, `C:\`), known sensitive
directories (`/etc`, `C:\Windows`, `C:\Users`, ...), the user home, the OS
temp dir, the workspace itself, and any workspace ancestor are refused — the
agent can never be configured to reach the whole filesystem.

The credential deny-read list carries the same per-toolchain coverage even
where no cache is granted: `~/.pypirc`, `~/.gem/credentials`,
`~/.bundle/config`, Composer's `auth.json` (resolved via `COMPOSER_HOME`,
then the existing XDG dir, then the platform default), Dart's
`pub-credentials.json`, Conan v2 (`credentials.json`,
`source_credentials.json`, `.conan.db` under `CONAN_HOME`, default
`~/.conan2`), Conan v1 (`.conan.db`, `conan.conf`, `registry.json` under
`CONAN_USER_HOME`, default `~/.conan`), sccache's config (`SCCACHE_CONF`,
then the platform default), and NuGet's user-level `NuGet.Config` (both the
dotnet CLI and NuGet.exe/Mono layouts). These entries are proactive
defense-in-depth: they cost nothing at runtime, never block legitimate
builds, and are the *entire* defense against macOS Seatbelt's global-read
layer.

---

## Hooks as Security Gateways

Phosphor hooks run user-defined shell commands before tool execution. They
can be used as security gateways to inspect, modify, or block tool calls:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "hooks": {
    "PreToolUse": [
      {
        "name": "block-bash",
        "matcher": "^bash$",
        "command": "echo 'bash is not allowed'"
      }
    ]
  }
}
```

- **`matcher`**: Regex pattern tested against the tool name. Empty means match
  all tools. Matchers are validated at load time: a pattern with invalid
  syntax or a regular-expression denial-of-service shape (e.g. an unbounded
  quantifier wrapped in another one, `(a+)+`) is rejected with a config error,
  and a matching invalid pattern seen at run time skips the hook with a
  warning rather than disabling it.
- **`timeout`**: Timeout in seconds for the hook command (default `30`).

Hooks run before permission checks and can return decisions to allow, deny, or
rewrite tool inputs. See the [hooks README](../hooks/README.md) for the full
hook protocol.

### Stage-3 ML PII Classifier Hook

The default secret path is the in-process gitleaks detector: heuristic rules,
RE2 regexes, entropy gates, and no model runtime. For users who want an
opt-in ML layer, Phosphor ships an advanced hook recipe instead of embedding a
model in the agent loop.

The current hook event is **input-only**. `PreToolUse` receives:

```json
{
  "event": "PreToolUse",
  "session_id": "session-id",
  "cwd": "/workspace",
  "tool_name": "view",
  "tool_input": {
    "file_path": "README.md"
  }
}
```

There is no `tool_result` field today. That means this recipe can classify
tool arguments, command text, file targets, and content being written, but it
cannot inspect the eventual output of `view`, `grep`, `bash`, or MCP tools.
Future result-based scanning needs a separate `PostToolUse` event.

Enable the recipe in project-level `phosphor.json`:

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "hooks": {
    "PreToolUse": [
      {
        "name": "pii-classify",
        "matcher": "^(view|grep|glob|bash|edit|write|multiedit|append|job_output)$|^mcp_",
        "command": "./scripts/pii-classify.sh",
        "timeout": 10
      }
    ]
  }
}
```

The matcher intentionally uses real Phosphor tool names: `view`, not `read`.
MCP tools are matched by their `mcp_` prefix because registered MCP tool names
have the shape `mcp_<server>_<tool>`.

Make the script executable:

```bash
chmod +x scripts/pii-classify.sh
```

Point it at any out-of-process classifier. The classifier reads candidate text
from stdin and prints JSON to stdout:

```json
{
  "decision": "pii",
  "confidence": 0.91,
  "reason": "email-like and national-id-like strings"
}
```

Example environment setup:

```bash
export PII_CLASSIFY_CMD="python ./my_pii_classifier.py"
export PII_CONFIDENCE_THRESHOLD="0.8"
export PII_CLASSIFY_FILES="1"
```

Environment variables used by `scripts/pii-classify.sh`:

| Variable | Default | Meaning |
|---|---|---|
| `PII_CLASSIFY_CMD` | empty | Shell command that reads text from stdin and prints classifier JSON. Empty means the hook fails open. |
| `PII_CONFIDENCE_THRESHOLD` | `0.8` | Minimum score treated as PII unless the classifier returns `{"decision":"pii"}`. |
| `PII_CLASSIFY_FILES` | `0` | When `1`, also read `file_path` inputs into the classifier. This gives `view` calls a content check before the tool runs, but it still cannot cover `grep` or `bash` stdout. |

A minimal classifier adapter can be written around an ONNX model or an Ollama
served model. The wrapper contract is small enough that any language works:

```python
#!/usr/bin/env python3
import json
import sys

text = sys.stdin.read()

# Replace this block with the ONNX/Ollama classifier call.
# Example models: LFM2.5-Encoder-350M-PII-Detector or deeppass2-bert.
score = 0.0
decision = "safe"

if score >= 0.8:
    decision = "pii"

print(json.dumps({"decision": decision, "confidence": score}))
```

The hook is opt-in, so the core binary stays zero-ML. A classifier crash,
timeout, missing `jq`, or missing model is treated as "no opinion" rather than
blocking the agent.

### Custom Secret Rules

Phosphor loads `.phosphor/secret-rules.toml` when present. It uses the gitleaks
custom-rule style and is merged on top of the gitleaks default config while
preserving the built-in allow-list behavior.

Example `.phosphor/secret-rules.toml`:

```toml
[[rules]]
id = "acme-service-token"
description = "Acme internal service token"
regex = '''\bacme-(?:prod|stg)-([a-f0-9]{32})\b'''
secretGroup = 1
entropy = 3.5
keywords = ["acme-prod-", "acme-stg-"]
tags = ["acme", "company"]

  [[rules.allowlists]]
  description = "Ignore documentation examples"
  paths = ['''(^|/)docs/.*\.md$''']
  regexTarget = "match"
  regexes = ['''acme-(?:prod|stg)-[a-f0-9]{32}''']

[[allowlists]]
description = "Known fake test fixture"
stopwords = ["acme-prod-0123456789abcdef0123456789"]
```

Supported top-level fields are:

| Field | Behavior |
|---|---|
| `[[rules]]` | Adds or replaces a gitleaks rule by `id`. |
| `[[rules.allowlists]]` | Rule-scoped allow-list. Supports `condition`, `commits`, `paths`, `regexes`, `regexTarget`, `stopwords`. |
| `[[rules.required]]` | Composite rule dependency. Supports `id`, `withinLines`, `withinColumns`. |
| `[[allowlists]]` | Global allow-list. Supports `targetRules` to attach the allow-list to specific rule IDs. |
| `[allowlist]` | Deprecated gitleaks singular global allow-list form; accepted for compatibility. |

If the file is missing, the default detector is used. If it is malformed or
contains an invalid rule, Phosphor logs a warning and keeps the built-in gitleaks
ruleset active rather than disabling secret scanning. The same fallback applies
when a pattern has a regular-expression denial-of-service shape (e.g.
`(a+)+` or `(a|aa)+`): it is rejected at load time, so a poisoned rules file can
neither disable scanning nor hang it while Phosphor scans attacker-influenced
output.

---

## Secret Redaction

Phosphor runs a layered redaction stack so secret material (API keys, tokens,
private keys, credential JSON) and — opt-in — PII never reaches the provider
request body or the session transcript. The layers are deliberately
independent: each covers a different leak path (file reads, tool output,
structured JSON results, child processes, the network boundary), and each is
on by default so a missing `security` block fails safe.

Every boolean knob below is **tri-state**: leaving it unset (omitting the key)
selects the secure default shown in the table; set it explicitly to `false`
only to opt out.

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "security": {
    "redact_outgoing_secrets": true,
    "redact_outgoing_pii": false,
    "redact_sensitive_files": true,
    "sensitive_file_patterns": ["secrets-*.yaml"],
    "tokenize_secrets": false,
    "code_file_false_positive_mode": true,
    "wire_secret_redaction_force": true,
    "redact_json_keys": true,
    "json_secret_keys": ["internal_token"],
    "learned_secret_memory": true
  }
}
```

### Value Scanning of Tool Output

Every tool result is scanned with gitleaks detectors before the agent sees it;
detection replaces the secret value with a sentinel (the assignment key stays
visible so surrounding text keeps its meaning). Source-code reads use a
code-file scan mode: `code_file_false_positive_mode` (default `true`) drops
the low-precision generic `KEY=value` / `"apiKey": "value"` detector family
that false-positives on ordinary configuration maps, while the high-precision
vendor-prefix, PEM, JWT, and connection-string detectors still run. Custom
rules and allow-lists are configured via `.phosphor/secret-rules.toml` (see
[Custom Secret Rules](#custom-secret-rules)).

### Sensitive-File Whole-Value Redaction

When the agent reads a file that matches the sensitive set — the `.env`
family, rc files, credential JSON, private-key material — `redact_sensitive_files`
(default `true`) replaces every assignment value with a non-reusable sentinel
and, for opaque key files, the whole content. `sensitive_file_patterns`
**extends** the built-in set; it can never remove from it. The built-in
patterns are:

```text
.env  .env.*  *.env  .npmrc  .netrc  _netrc  .git-credentials  .envrc
credentials*.json  *service-account*.json  secrets.*
id_rsa  id_dsa  id_ecdsa  id_ed25519  *.pem  *.p12  *.pfx
*/kubernetes.io/serviceaccount/token
/var/run/secrets/kubernetes.io/serviceaccount/token
/proc/*/environ  /proc/*/task/*/environ
```

### Known-Value Registry (always on)

Secret values Phosphor resolves itself — provider API keys, resolved env-var
and header values from provider configuration — are registered at resolution
time and scrubbed everywhere by exact match. This layer has **no config knob**:
an exact match against a credential you configured cannot be noisy, so it stays
on even when value scanning is opted out. Values short than a minimum length
and template placeholders (containing `$`) are not registered, so `${FOO}`
style config survives untouched.

### Learned Secret Memory

Once the scanner judges a value to be a genuine secret, its keyed HMAC digest
is remembered for the session (`learned_secret_memory`, default `true`). If
that same value reappears somewhere a per-context false-positive rule would
have spared it — e.g. a generic `KEY=value` hit inside a source file — the
value is recognised and scrubbed anyway. Only digests are kept, never
plaintext, and the memory is per-process: it is cleared on restart.

### Structured-JSON Key-Drop

For tool results that are a whole JSON document (MCP servers, JSON-emitting
CLIs), any field whose *key* is secret-shaped (`api_key`, `*_secret`,
`session_token`, …) has its value dropped by key name — cheaper and lower on
false positives than value scanning, which still runs as a complement.
`redact_json_keys` gates the layer (default `true`); `json_secret_keys`
extends the built-in key set case-insensitively and can never narrow it.

### Provider-Wire Last-Resort Mask

The exact outbound request body is scrubbed at send time: the registry first,
then the scanner. `redact_outgoing_secrets` (default `true`) gates the mask;
`wire_secret_redaction_force` (default `true`) keeps it on even when
`redact_outgoing_secrets` is set to `false` — the wire is treated as a hard
boundary, so fully disabling wire masking requires setting both to `false`.
PII masking (email, SSN, phone, IP, credit-card) on the same body is opt-in
via `redact_outgoing_pii` (default `false`) because its heuristics
false-positive on ordinary code and text.

### Reversible Tokenization (opt-in)

With `tokenize_secrets` (default `false`) the read path emits
`<secret:kind:id>` tokens instead of static sentinels, and the original value
is restored only when the agent writes back to a trusted sensitive file — an
`.env` round-trip that keeps working while the transcript only ever holds
tokens. Off by default because the static sentinels are already safe.

### Subprocess Environment Control

Shell commands spawned by the bash tool receive an environment filtered by an
allow-list plus a secret-shaped deny predicate, so a buggy or compromised child
process cannot trivially dump credential variables. This layer has no knob.

### Credential Egress Isolation (opt-in)

Detection stops accidental exposure and unknown credential shapes; it cannot stop
an already-prompt-injected agent from POSTing a value that it was allowed to see.
`security.egress_isolation` addresses that malicious-exfiltration case by moving
the plaintext out of the agent's reach. When enabled, detected credentials may be
replaced by an AES-256-GCM sealed token such as `<secret@v1.github-pat.…>`. The
transcript and model only carry that inert handle; only the loopback broker can
open it, and only when the request is aimed at an operator-allowlisted HTTPS
destination.

```json
{
  "$schema": "https://github.com/hackafterdark/phosphor/blob/main/schema.json",
  "security": {
    "egress_isolation": {
      "enabled": true,
      "allowed_hosts": ["api.example.com", "auth.example.com"],
      "https_only": true,
      "seal_detected_secrets": true,
      "deny_private_ips": true,
      "route_subprocesses": true,
      "max_body_bytes": 8388608
    }
  }
}
```

The default host list is empty, so an enabled broker denies every destination until
`allowed_hosts` names the permitted targets. `deny_private_ips` checks literal
targets, repeats the check after hostname resolution, and also guards the socket
dialer after the OS resolver selects an address. When the tier is requested but
the loopback broker cannot start, agent construction fails closed rather than
running without the advertised boundary.

With `route_subprocesses` enabled, bash child processes receive
`HTTP_PROXY`/`HTTPS_PROXY` and `NO_PROXY` for the authenticated loopback broker.
This gates cooperating CLIs, but it is not a network namespace: proxy-unaware
programs, raw sockets, and non-HTTP protocols can still bypass the broker. Keep
banned binaries, command/network policy, path confinement, and environment filtering
enabled. In-process fetch/web/search/download/sourcegraph/MCP HTTP clients use the
policy-aware egress transport when the broker is active and force direct dialing so
an environment proxy cannot bypass destination checks.

## Summary Reference

| Control | Config Path | Type | Default |
|---------|-------------|------|---------|
| Ignore files | `.phosphorignore` | File | Respects `.gitignore` |
| Tool permission prompts | `permissions.allowed_tools` | Array | All tools prompt |
| Shell command auto-approve | `permissions.allow_commands` | Array | None |
| Skip all permissions | CLI flag `--yolo` / `ctrl+y` | Flag | Off |
| Pin YOLO off (operator-only) | `security.disable_yolo` | Tri-state Bool | Off |
| Auto-approve sandbox escalations | `tools.bash.auto_escalate_commands` | Array | None |
| Kernel sandbox for bash children | `tools.bash.sandbox_mode` | String | `workspace` |
| Disable built-in tools | `options.disabled_tools` | Array | None |
| Disable skills | `options.disabled_skills` | Array | None |
| Disable agents | `agents.<name>.disabled` | Bool | False |
| Per-agent tool allow-list | `agents.<name>.allowed_tools` | Array | All tools |
| Per-agent MCP access | `agents.<name>.allowed_mcp` | Map | All MCPs |
| Disable MCP servers | `mcp.<name>.disabled` | Bool | False |
| Disable MCP tools | `mcp.<name>.disabled_tools` | Array | None |
| MCP tool allow-list | `mcp.<name>.enabled_tools` | Array | All tools |
| Redact MCP results | `observability.sensitive_mcp_servers` | Array | None |
| Disable providers | `providers.<name>.disable` | Bool | False |
| Lock down defaults | `options.disable_default_providers` | Bool | False |
| Disable provider updates | `options.disable_provider_auto_update` | Bool | False |
| LS depth limit | `tools.ls.max_depth` | Int | Unlimited |
| LS item limit | `tools.ls.max_items` | Int | 1000 |
| Grep timeout | `tools.grep.timeout` | Int (nanoseconds) | 5000000000 (5s) |
| Network egress hardening | `tools.web_fetch.ip_allow_list` + `allow_raw_ips` | Array, Bool | False (FQDN required) |
| Bash network egress policy | `tools.bash.network` | Object | Disabled |
| Hook security gates | `hooks.<event>` | Array | None |
| ML PII hook recipe | `hooks.PreToolUse[].command` + `scripts/pii-classify.sh` | Hook | Disabled |
| Custom secret rules | `.phosphor/secret-rules.toml` | File | Absent |
| Wire secret mask | `security.redact_outgoing_secrets` | Tri-state Bool | On |
| Wire PII mask | `security.redact_outgoing_pii` | Tri-state Bool | Off |
| Sensitive-file redaction | `security.redact_sensitive_files` | Tri-state Bool | On |
| Extra sensitive globs | `security.sensitive_file_patterns` | Array | Built-in set |
| Secret tokenization | `security.tokenize_secrets` | Tri-state Bool | Off |
| Code-file FP suppression | `security.code_file_false_positive_mode` | Tri-state Bool | On |
| Wire force mask | `security.wire_secret_redaction_force` | Tri-state Bool | On |
| JSON secret key-drop | `security.redact_json_keys` | Tri-state Bool | On |
| Extra JSON secret keys | `security.json_secret_keys` | Array | Built-in set |
| Learned secret memory | `security.learned_secret_memory` | Tri-state Bool | On |
| Egress isolation | `security.egress_isolation.enabled` | Bool | Off |
| Egress sealed sentinels | `security.egress_isolation.seal_detected_secrets` | Tri-state Bool | On |
| Egress host allowlist | `security.egress_isolation.allowed_hosts` | Array | Empty |
| Egress HTTPS-only mode | `security.egress_isolation.https_only` | Tri-state Bool | On |
| Egress private-IP denial | `security.egress_isolation.deny_private_ips` | Tri-state Bool | On |
| Route bash egress | `security.egress_isolation.route_subprocesses` | Tri-state Bool | On |
| Egress body ceiling | `security.egress_isolation.max_body_bytes` | Int | 8 MiB |
| OTel sampling rate | `observability.sampling_rate` | Float | 1.0 |
| OTel endpoint | `observability.endpoint` | String | Empty (disabled) |
