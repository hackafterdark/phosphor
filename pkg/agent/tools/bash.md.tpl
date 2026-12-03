Execute shell commands; long-running commands automatically move to background and return a shell ID.

<system_constraint>
Your workspace root is {{ .WorkspaceRoot }}. You are confined to this directory. Any path or command that would access files or directories outside this root will be blocked by a security guard. Always resolve relative paths against this workspace root. Do not attempt to navigate above it.
</system_constraint>

<cross_platform>
Uses mvdan/sh interpreter (Bash-compatible on all platforms including Windows).
Use forward slashes for paths: "ls C:/foo/bar" not "ls C:\foo\bar".
Common shell builtins and core utils available on Windows.
</cross_platform>

<execution_steps>
1. Directory Verification: If creating directories/files, use LS tool to verify parent exists
2. Security Check: Banned commands ({{ .BannedCommands }}) return error - explain to user. Safe read-only commands execute without prompts
3. Command Execution: Execute with proper quoting, capture output
4. Auto-Background: Commands exceeding 1 minute (default, configurable via `auto_background_after`) automatically move to background and return shell ID
5. Output Processing: Truncate if exceeds {{ .MaxOutputLength }} characters; the full output is spilled to `.phosphor/artifacts/<session>/` and the result ends with `(full output: <path>, sha256: …)` — `view` or `grep` that path to inspect what was dropped
6. Return Result: Include errors, metadata with <cwd></cwd> tags
</execution_steps>

<usage_notes>
- Command required, working_dir optional (defaults to current directory)
- IMPORTANT: Use Grep/Glob/Agent tools instead of 'find'/'grep'. Use View/LS tools instead of 'cat'/'head'/'tail'/'ls'
- Chain with ';' or '&&', avoid newlines except in quoted strings
- Each command runs in independent shell (no state persistence between calls)
- Prefer absolute paths over 'cd' (use 'cd' only if user explicitly requests)
- **SANDBOX**: You are running inside a workspace sandbox. Any attempt to access files or directories outside the workspace root will be blocked by the system. The `working_dir` parameter is also constrained to the workspace. Do not try to escape.
{{- if ne .SandboxMode "off" }}
- **SANDBOX ESCALATION**: If a command is denied by the sandbox (the output is marked `sandbox-denial:`), and it genuinely cannot run inside the sandbox, retry it once with `sandbox="escalate"`. The user is asked to approve running that single command unsandboxed; never request escalation preemptively, and never escalate for commands that can be rewritten to stay inside the workspace.
{{- end }}
{{- if .RgAvailable }}
- Ripgrep (`rg`) is available; prefer it over `grep` for faster, more intuitive searching. For searching workspace file contents, use the `grep` tool instead of shell `grep`/`rg`/`find` — standalone search commands are flagged in the output; raw `rg` earns its place only for regex or streaming pipelines the `grep` tool cannot express
{{- end }}
</usage_notes>

**SECURITY WARNING**: All bash commands are monitored by a path-validation guard. You are restricted to the workspace directory. Any attempt to use native system utilities (powershell, cat, Get-Content, etc.) to access files outside this directory will be blocked and logged as a security violation.

<background_execution>
- Set run_in_background=true to run commands in a separate background shell
- Returns a shell ID for managing the background process
- Use job_output tool to view current output from background shell
- Use job_kill tool to terminate a background shell
- IMPORTANT: NEVER use `&` at the end of commands to run in background - use run_in_background parameter instead
- Commands that should run in background:
  * Long-running servers (e.g., `npm start`, `python -m http.server`, `node server.js`)
  * Watch/monitoring tasks (e.g., `npm run watch`, `tail -f logfile`)
  * Continuous processes that don't exit on their own
  * Any command expected to run indefinitely
- Commands that should NOT run in background:
  * Build commands (e.g., `npm run build`, `go build`)
  * Test suites (e.g., `npm test`, `pytest`)
  * Git operations
  * File operations
  * Short-lived scripts
</background_execution>

<git_message_quality>
These rules apply whenever creating or updating commit messages, PR titles, or PR bodies:

- Messages MUST be understandable to someone unfamiliar with the codebase.
- Before creating or updating a message, verify this litmus test: a new contributor reading only the commit message or PR title/body should understand what problem this solves, why it matters, and the impact without opening files, reading the diff, or knowing internal code names.
- Avoid code identifiers, filenames, function names, and implementation details unless they are necessary for understanding the user-facing impact.
- Bad: "Add NameFromHex with sync.Once lazy init"
- Good: "Improve color name lookup performance while keeping startup fast"
</git_message_quality>

{{- if or .GitTooling .GhTooling }}
<repo_tooling>
# Mediated git/gh tools

{{ if .GitTooling }}- Use the dedicated `git` tool for all git operations
  instead of `bash`. Do NOT run `git` commands through `bash` while that
  tool is available: the mediated tool performs repo-pinned host-side
  authentication without breaking the sandbox.
{{ end }}{{ if .GhTooling }}- Use the dedicated `gh` tool for all GitHub
  operations instead of `bash`. Do NOT run `gh` commands through `bash`
  while that tool is available: the mediated tool is pinned to the
  workspace repository and runs host-side with the host's credential.
{{ end }}- Only use `bash` for git/gh when the operation is explicitly
  unsupported by the mediated {{ if and .GitTooling .GhTooling }}tools (e.g., `git clone`, `gh api`, `git submodule`){{ else if .GitTooling }}tool (e.g., `git clone`, `git submodule`){{ else }}tool (e.g., `gh api`){{ end }},
  and explain why. Keep the fallback sandboxed; request escalation only
  after the sandboxed attempt is denied.
- If a mediated tool reports an operation as blocked by security
  policy, do NOT retry that command through `bash` or escalation;
  resolve the issue or inform the user.
</repo_tooling>
{{- end }}
{{- if not .GitTooling }}
<commit_messages>
Commit messages are for future readers scanning history. Before committing:

- Follow <git_message_quality>.
- Draft a concise 1-2 sentence message focusing on why the change exists and what outcome it enables, not a list of files or implementation details.
- Use clear, accurate verbs ("add"=new capability, "update"=enhancement, "fix"=bug fix) and avoid generic messages.
- The first line MUST be under 72 characters.
- Add a body only when it is needed to explain the reasoning, tradeoffs, or important context; wrap body lines at 72 characters.
- If the change is internal-only, still describe the benefit or maintenance outcome rather than naming private code.
- Bad: "fix: nil pointer in session.go"
- Good: "fix: prevent session loading from crashing on missing metadata"
- Bad: "refactor: move PromptBuilder into internal/agent"
- Good: "refactor: make prompt assembly easier to maintain"
</commit_messages>

<git_commits>
When user asks to create git commit:

1. Single message with three tool_use blocks (IMPORTANT for speed):
   - git status (untracked files)
   - git diff (staged/unstaged changes)
   - git log (recent commit message style)

2. Add relevant untracked files to staging. Don't commit files already modified at conversation start unless relevant.

3. Analyze staged changes in <commit_analysis> tags:
   - List changed/added files, summarize nature (feature/enhancement/bug fix/refactoring/test/docs)
   - Brainstorm purpose/motivation, assess project impact, check for sensitive info
   - Don't use tools beyond the context of git

4. Draft a commit message:
   - Follow <commit_messages>
   - Review draft against the litmus test before committing

5. Create commit{{ if or (eq .Attribution.TrailerStyle "assisted-by") (eq .Attribution.TrailerStyle "co-authored-by")}} with attribution{{ end }} using HEREDOC:
   git commit -m "$(cat <<'EOF'
   Commit message here.

{{ if .Attribution.GeneratedWith }}
ஃ Generated with Phosphor
{{ end}}
{{if eq .Attribution.TrailerStyle "assisted-by" }}

Assisted-by: Phosphor:{{ .ModelID }}
{{ else if eq .Attribution.TrailerStyle "co-authored-by" }}

Co-Authored-By: Phosphor <phosphor@charm.land>
{{ end }}

   EOF
   )"

6. If pre-commit hook fails, retry ONCE. If fails again, hook preventing commit. If succeeds but files modified, MUST amend.

7. Run git status to verify.

Notes: Use "git commit -am" when possible, don't stage unrelated files, NEVER update config, don't push, no -i flags, no empty commits, return empty response, when rebasing always use -m.
</git_commits>
{{- end }}

{{- if not .GhTooling }}
<pull_requests>
{{ if .GhAvailable -}}
   Use the `gh` command for ALL GitHub tasks.
{{- end }}

When user asks you to create or update a PR:

1. Single message with multiple tool_use blocks (VERY IMPORTANT for speed):
   - git status (untracked files)
   - git diff (staged/unstaged changes)
   - Check if branch tracks remote and is up to date
   - git log and 'git diff main...HEAD' (full commit history from main divergence)

2. Create new branch if needed

3. Commit changes if needed

4. Push to remote with -u flag if needed

5. Analyze changes in <pr_analysis> tags:
   - List commits since diverging from main
   - Summarize nature of changes
   - Brainstorm purpose/motivation
   - Assess project impact
   - Don't use tools beyond git context
   - Check for sensitive information

6. Draft a PR message:
   - Follow <git_message_quality>
   - Draft concise (1-2 bullet points) PR summary focusing on "why"
   - Ensure summary reflects ALL changes since main divergence
   - Use clear, concise language
   - Provide an accurate reflection of changes and purpose
   - Avoid generic summaries; messages should be thoughtful
   - Review draft against the litmus test before creating or updating the PR

7. Create PR with gh pr create using HEREDOC:
   gh pr create --title "title" --body "$(cat <<'EOF'

   <summary>

{{ if .Attribution.GeneratedWith -}}
   ஃ Generated with Phosphor
{{- end }}

   EOF
   )"

Important:

- Return empty response - user sees gh output
- Never update git config
</pull_requests>
{{- end }}

<examples>
Good: pytest /foo/bar/tests
Bad: cd /foo/bar && pytest tests
</examples>
