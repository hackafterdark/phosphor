package tools

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/hackafterdark/phosphor/internal/pathguard"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/egress"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/sandbox"
	"github.com/hackafterdark/phosphor/pkg/shell"
	"go.opentelemetry.io/otel/attribute"
)

type BashParams struct {
	Description         string `json:"description" description:"A brief description of what the command does, try to keep it under 30 characters or so"`
	Command             string `json:"command" description:"The command to execute"`
	WorkingDir          string `json:"working_dir,omitempty" description:"The working directory to execute the command in (defaults to current directory)"`
	RunInBackground     bool   `json:"run_in_background,omitempty" description:"Set to true (boolean) to run this command in the background. Use job_output to read the output later."`
	AutoBackgroundAfter int    `json:"auto_background_after,omitempty" description:"Seconds to wait before automatically moving the command to a background job (default: 60)"`
	Timeout             int    `json:"timeout,omitempty" description:"Per-command wall-clock timeout in seconds (overrides the default; capped at 1800). The command is killed on expiry."`
	Sandbox             string `json:"sandbox,omitempty" description:"Set to \"escalate\" to request running the command outside the sandbox after a sandbox denial was observed. The user must approve this escalation explicitly; do not request it preemptively."`
}

type BashPermissionsParams struct {
	Description         string `json:"description"`
	Command             string `json:"command"`
	WorkingDir          string `json:"working_dir"`
	RunInBackground     bool   `json:"run_in_background"`
	AutoBackgroundAfter int    `json:"auto_background_after"`
	Timeout             int    `json:"timeout"`
	Sandbox             string `json:"sandbox"`
}

// CommandText implements permission.CommandCarrier so the permission
// service can consult permissions.allow_commands without importing this
// package.
func (p BashPermissionsParams) CommandText() string { return p.Command }

type BashResponseMetadata struct {
	StartTime        int64  `json:"start_time"`
	EndTime          int64  `json:"end_time"`
	Output           string `json:"output"`
	Description      string `json:"description"`
	WorkingDirectory string `json:"working_directory"`
	Background       bool   `json:"background,omitempty"`
	ShellID          string `json:"shell_id,omitempty"`
}

const (
	BashToolName = "bash"

	DefaultAutoBackgroundAfter = 60 // Commands taking longer automatically become background jobs
	MaxOutputLength            = 30000
	BashNoOutput               = "no output"
	MaxBashTimeoutSec          = 1800 // Per-call timeout cap in seconds
)

//go:embed bash.md.tpl
var bashDescriptionTmpl []byte

var bashDescriptionTpl = template.Must(
	template.New("bashDescription").
		Parse(string(bashDescriptionTmpl)),
)

type bashDescriptionData struct {
	BannedCommands  string
	MaxOutputLength int
	Attribution     config.Attribution
	ModelID         string
	RgAvailable     bool
	GhAvailable     bool
	GitTooling      bool
	GhTooling       bool
	WorkspaceRoot   string
	SandboxMode     string
}

var bannedCommands = []string{
	// Network/Download tools
	"alias",
	"aria2c",
	"axel",
	"chrome",
	"curl",
	"curlie",
	"firefox",
	"http-prompt",
	"httpie",
	"links",
	"lynx",
	"nc",
	"safari",
	"scp",
	"ssh",
	"telnet",
	"w3m",
	"wget",
	"xh",

	// System administration
	"doas",
	"su",
	"sudo",

	// Package managers
	"apk",
	"apt",
	"apt-cache",
	"apt-get",
	"dnf",
	"dpkg",
	"emerge",
	"home-manager",
	"makepkg",
	"opkg",
	"pacman",
	"paru",
	"pkg",
	"pkg_add",
	"pkg_delete",
	"portage",
	"rpm",
	"yay",
	"yum",
	"zypper",

	// System modification
	"at",
	"batch",
	"chkconfig",
	"crontab",
	"fdisk",
	"mkfs",
	"mount",
	"parted",
	"service",
	"systemctl",
	"umount",

	// Network configuration
	"firewall-cmd",
	"ifconfig",
	"ip",
	"iptables",
	"netstat",
	"pfctl",
	"route",
	"ufw",
}

var bannedNetworkCommands = []string{
	"aria2c",
	"axel",
	"chrome",
	"curl",
	"curlie",
	"firefox",
	"http-prompt",
	"httpie",
	"links",
	"lynx",
	"nc",
	"safari",
	"scp",
	"ssh",
	"telnet",
	"w3m",
	"wget",
	"xh",
}

var bannedNonNetworkCommands = filterBannedNetworkCommands(bannedCommands, bannedNetworkCommands)

func filterBannedNetworkCommands(cmds []string, networkCmds []string) []string {
	out := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		if !slices.Contains(networkCmds, cmd) {
			out = append(out, cmd)
		}
	}
	return out
}

func networkPolicyFromConfig(cfg config.ToolBash) shell.NetworkPolicy {
	if cfg.Network == nil {
		return shell.NetworkPolicy{}
	}
	return shell.NetworkPolicy{
		Enabled:         cfg.Network.Enabled,
		AllowedCommands: cfg.Network.AllowedCommands,
		HostAllowlist:   cfg.Network.HostAllowlist,
	}
}

func effectiveBannedCommands(cfg config.ToolBash) []string {
	var cmds []string

	for _, cmd := range bannedNonNetworkCommands {
		cmds = appendBannedCommand(cmds, cmd)
	}
	for _, cmd := range cfg.BannedCommands {
		cmds = appendBannedCommand(cmds, cmd)
	}

	if cfg.Network == nil || !cfg.Network.Enabled {
		for _, cmd := range bannedNetworkCommands {
			cmds = appendBannedCommand(cmds, cmd)
		}
		return cmds
	}

	if len(cfg.Network.AllowedCommands) == 0 {
		return cmds
	}

	allowed := make(map[string]struct{}, len(cfg.Network.AllowedCommands))
	for _, cmd := range cfg.Network.AllowedCommands {
		if c := normalizeBashCommand(cmd); c != "" {
			allowed[c] = struct{}{}
		}
	}
	for _, cmd := range bannedNetworkCommands {
		c := normalizeBashCommand(cmd)
		if c == "" {
			continue
		}
		if _, ok := allowed[c]; !ok {
			cmds = appendBannedCommand(cmds, cmd)
		}
	}
	return cmds
}

func appendBannedCommand(cmds []string, cmd string) []string {
	if cmd == "" || slices.Contains(cmds, cmd) {
		return cmds
	}
	return append(cmds, cmd)
}

func normalizeBashCommand(cmd string) string {
	cmd = strings.ToLower(strings.TrimSpace(cmd))
	cmd = strings.Replace(cmd, "\\", "/", -1)
	if idx := strings.LastIndexByte(cmd, '/'); idx >= 0 {
		cmd = cmd[idx+1:]
	}
	return strings.TrimSuffix(cmd, ".exe")
}

// Sandbox escalation (plan §4): when a sandboxed command is denied, the
// agent may retry with sandbox="escalate", which routes through the
// permission system for a one-time user approval and then runs the
// command unsandboxed. The sandbox stays a policy ceiling, never a
// permission gate: approval of the command itself never implies
// de-escalation.
const (
	BashSandboxEscalate = "escalate"

	// sandboxDenialSentinel marks the escalation guidance already present
	// in output, so repeated calls cannot stack it.
	sandboxDenialSentinel = "sandbox-denial:"

	sandboxDenialGuidance = "<system>" + sandboxDenialSentinel +
		" this command was denied by the sandbox. If it legitimately needs to run " +
		"outside the sandbox, retry once with sandbox=\"escalate\"; the user will " +
		"be asked to approve the escalation. Do not escalate for commands that can " +
		"be rewritten to stay inside the workspace.</system>"
)

// sandboxDenialRequested reports whether the model asked for an
// unsandboxed rerun of this command.
func sandboxDenialRequested(params BashParams) bool {
	return strings.EqualFold(params.Sandbox, BashSandboxEscalate)
}

// isSandboxDenial reports whether a failed command's output looks like a
// sandbox refusal: the kernel tier marks its refusal explicitly (exit
// 126), the in-process path guard reports out-of-workspace operands.
// Genuine in-command errors are deliberately not matched — a `gcc`
// EACCES on a stray path is not the sandbox talking.
func isSandboxDenial(output string, exitCode int, sandboxActive bool) bool {
	if !sandboxActive {
		return false
	}
	if strings.Contains(output, shell.SandboxRefusalMarker) {
		return true
	}
	if strings.Contains(output, "outside workspace") {
		return true
	}
	return sandboxActive && exitCode == 126
}

// appendSandboxGuidance adds the escalation guidance to failed output
// when the sandbox is active and the run was not itself an escalation.
func appendSandboxGuidance(stdout string, exitCode int, sandboxActive, escalated bool) string {
	if escalated || !isSandboxDenial(stdout, exitCode, sandboxActive) {
		return stdout
	}
	if strings.Contains(stdout, sandboxDenialSentinel) {
		return stdout
	}
	return stdout + "\n\n" + sandboxDenialGuidance
}

func bashDescription(workspaceRoot string, cfg config.ToolBash, attribution *config.Attribution, modelID string, gitTooling, ghTooling bool) string {
	bannedCommandsStr := strings.Join(effectiveBannedCommands(cfg), ", ")
	var attr config.Attribution
	if attribution != nil {
		attr = *attribution
	}
	var out bytes.Buffer
	if err := bashDescriptionTpl.Execute(&out, bashDescriptionData{
		BannedCommands:  bannedCommandsStr,
		MaxOutputLength: MaxOutputLength,
		Attribution:     attr,
		ModelID:         modelID,
		RgAvailable:     getRg() != "",
		GhAvailable:     ghAvailable,
		GitTooling:      gitTooling,
		GhTooling:       ghTooling,
		WorkspaceRoot:   workspaceRoot,
		SandboxMode:     cfg.BashSandboxMode(),
	}); err != nil {
		// this should never happen.
		panic("failed to execute bash description template: " + err.Error())
	}
	return out.String()
}

var redundantSearchTools = map[string]string{
	"grep":  "grep",
	"egrep": "grep",
	"fgrep": "grep",
	"rg":    "grep",
	"find":  "glob",
}

// redundantSearchRedirect returns a steering message when the command's
// leading program duplicates a first-class search tool. Detection is
// deliberately leading-position only: pipelines, substitutions, and quoted
// arguments where grep appears as plumbing are legitimate and left alone.
func redundantSearchRedirect(command string) (string, bool) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return "", false
	}
	program := fields[0]
	if i := strings.LastIndexByte(program, '/'); i >= 0 {
		program = program[i+1:]
	}
	tool, ok := redundantSearchTools[program]
	if !ok {
		return "", false
	}
	return fmt.Sprintf(
		"FYI: standalone %s is duplicated by the %s tool, which respects .gitignore, caps output, and returns structured results — prefer it next time. Grep inside a pipeline is fine.",
		program, tool,
	), true
}

func blockFuncs(ctx context.Context, cfg config.ToolBash) []shell.BlockFunc {
	cmds := append(bannedNonNetworkCommands, cfg.BannedCommands...)
	funcs := []shell.BlockFunc{
		shell.CommandsBlocker(cmds),
		shell.NetworkBlocker(bannedNetworkCommands, networkPolicyFromConfig(cfg)),

		// System package managers
		shell.ArgumentsBlocker("apk", []string{"add"}, nil),
		shell.ArgumentsBlocker("apt", []string{"install"}, nil),
		shell.ArgumentsBlocker("apt-get", []string{"install"}, nil),
		shell.ArgumentsBlocker("dnf", []string{"install"}, nil),
		shell.ArgumentsBlocker("pacman", nil, []string{"-S"}),
		shell.ArgumentsBlocker("pkg", []string{"install"}, nil),
		shell.ArgumentsBlocker("yum", []string{"install"}, nil),
		shell.ArgumentsBlocker("zypper", []string{"install"}, nil),

		// Language-specific package managers
		shell.ArgumentsBlocker("brew", []string{"install"}, nil),
		shell.ArgumentsBlocker("cargo", []string{"install"}, nil),
		shell.ArgumentsBlocker("gem", []string{"install"}, nil),
		shell.ArgumentsBlocker("go", []string{"install"}, nil),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"--global"}),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"-g"}),
		shell.ArgumentsBlocker("pip", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pip3", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"--global"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"-g"}),
		shell.ArgumentsBlocker("yarn", []string{"global", "add"}, nil),

		// Prevent Phosphor from spawning itself (hijacks TUI)
		shell.SelfExecBlocker(),

		// `go test -exec` can run arbitrary commands
		shell.ArgumentsBlocker("go", []string{"test"}, []string{"-exec"}),
	}

	// Interpreters and shells with inline code execution flags bypass every
	// shell-level defense (env filtering, command blocking, workspace bounds)
	// by executing arbitrary code in another runtime. These are only added
	// when AllowInlineExecution is false (the default). Normal script
	// invocation (python script.py, node build.js) is unaffected either way.
	if !cfg.AllowInlineExecution {
		funcs = append(funcs,
			shell.ArgumentsBlocker("python", nil, []string{"-c"}),
			shell.ArgumentsBlocker("python3", nil, []string{"-c"}),
			shell.ArgumentsBlocker("python2", nil, []string{"-c"}),
			shell.ArgumentsBlocker("node", nil, []string{"-e"}),
			shell.ArgumentsBlocker("perl", nil, []string{"-e"}),
			shell.ArgumentsBlocker("ruby", nil, []string{"-e"}),
			shell.ArgumentsBlocker("php", nil, []string{"-r"}),
			shell.ArgumentsBlocker("lua", nil, []string{"-e"}),

			// Shell sub-command execution. `bash -c '...'` spins up a new
			// shell that inherits our filtered env but could be used to
			// chain commands past the block list if the inner shell
			// resolves binaries differently. Blocking the -c flag forces
			// the agent to use our shell interpreter instead.
			shell.ArgumentsBlocker("bash", nil, []string{"-c"}),
			shell.ArgumentsBlocker("sh", nil, []string{"-c"}),
			shell.ArgumentsBlocker("zsh", nil, []string{"-c"}),
			shell.ArgumentsBlocker("ksh", nil, []string{"-c"}),
			shell.ArgumentsBlocker("dash", nil, []string{"-c"}),
		)
	} else {
		// When inline execution is permitted, attach a warn-level logging
		// BlockFunc so every interpreter/shell invocation emits a visible
		// audit record. The otel span for the bash tool call already
		// captures the full command; this adds a dedicated slog.Warn log
		// entry for alerting and log-based search.
		funcs = append(funcs, shell.InlineExecutionWarnFunc(ctx))
	}

	return funcs
}

func NewBashTool(permissions permission.Service, workingDir string, bashCfg config.ToolBash, attribution *config.Attribution, modelID string, policy *Policy, gitTooling, ghTooling bool, defaultTimeout time.Duration) fantasy.AgentTool {
	return fantasy.NewAgentTool(
		BashToolName,
		string(bashDescription(workingDir, bashCfg, attribution, modelID, gitTooling, ghTooling)),
		func(ctx context.Context, params BashParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ctx, span := otel.StartSpan(ctx, "execute_tool bash")
			defer span.End()
			span.SetAttributes(
				attribute.String("gen_ai.tool.name", BashToolName),
				attribute.String("gen_ai.tool.call.id", call.ID),
				attribute.String("gen_ai.tool.call.arguments", RedactTraceArg(call.Input)),
			)
			if bashCfg.AllowInlineExecution {
				span.SetAttributes(attribute.Bool("phosphor.security.inline_execution_allowed", true))
			}
			if params.Command == "" {
				return fantasy.NewTextErrorResponse("missing command"), nil
			}

			// Compute effective timeout: per-call override (capped) > config default > disabled.
			effectiveTimeout := defaultTimeout
			if params.Timeout > 0 {
				cappedTimeout := min(params.Timeout, MaxBashTimeoutSec)
				effectiveTimeout = time.Duration(cappedTimeout) * time.Second
			} else if params.Timeout < 0 {
				effectiveTimeout = 0 // Explicitly disabled for this call.
			}

			// Advisory steering for redundant search commands: grep/rg/find
			// as the leading program are duplicated by first-class tools.
			// The command still executes and returns its real output —
			// blocking it produced a red error banner and no steer in the
			// answer itself. The guidance rides along as a normal result
			// note. Grep *inside* a pipeline (e.g. "cat x | grep y") is
			// legitimate toolchain plumbing and is not flagged.
			redirect, isRedundantSearch := "", false
			if r, ok := redundantSearchRedirect(params.Command); ok {
				redirect, isRedundantSearch = r, true
			}
			if isRedundantSearch {
				slog.Warn("Flagged redundant search command for built-in tool",
					"command", params.Command,
				)
			}

			// Determine working directory
			execWorkingDir := cmp.Or(params.WorkingDir, workingDir)

			// Enforce workspace bounds on working directory
			absWorkingDir, err := filepath.Abs(workingDir)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error resolving working directory: %w", err)
			}
			absExecDir, err := filepath.Abs(execWorkingDir)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error resolving target working directory: %w", err)
			}
			if !filepathext.IsInside(absExecDir, absWorkingDir) {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("Security violation: working directory %s is outside workspace", absExecDir)), nil
			}

			// Correct paths using heuristics in command before validating or executing
			params.Command = pathguard.CorrectCommandPaths(params.Command, absWorkingDir)

			// The trusted extra roots join the workspace for both the static
			// and dynamic path checks; when toolchain caches are trusted they
			// are appended here so the pathguard and the kernel sandbox spec
			// enforce one list.
			trustedRoots := bashCfg.TrustedExtraRoots
			if bashCfg.BashTrustToolchainCaches() {
				trustedRoots = append(append([]string{}, trustedRoots...), sandbox.TrustedToolchainCaches()...)
				span.SetAttributes(attribute.Bool("phosphor.security.trusted_toolchain_caches", true))
			}

			// Command Parser Guard: Validate file paths in I/O commands
			if err := pathguard.ValidateCommandPaths(params.Command, absWorkingDir, trustedRoots...); err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}

			isSafeReadOnly := false
			cmdLower := strings.ToLower(params.Command)

			if !containsCommandChaining(params.Command) {
				for _, safe := range safeCommands {
					if strings.HasPrefix(cmdLower, safe) {
						if len(cmdLower) == len(safe) || cmdLower[len(safe)] == ' ' || cmdLower[len(safe)] == '-' {
							isSafeReadOnly = true
							break
						}
					}
				}
			}

			sessionID := GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for executing shell command")
			}
			// Tool-aware git/gh tiering: with the mediated git/gh tools
			// registered, raw repo-mutating or credential-touching
			// invocations in bash route through BypassShortcuts so YOLO
			// mode, allowlists, and hook pre-approvals cannot grant them
			// headless. Read-only subcommands stay on the ordinary path.
			gated, gateReason := rawGitGhBypass(params.Command, execWorkingDir, gitTooling, ghTooling)
			if gated {
				span.SetAttributes(attribute.Bool("phosphor.security.raw_git_gh_gated", true))
				p, err := permissions.BypassShortcuts(
					ctx,
					permission.CreatePermissionRequest{
						SessionID:   sessionID,
						Path:        execWorkingDir,
						ToolCallID:  call.ID,
						ToolName:    BashToolName,
						Action:      "execute",
						Description: fmt.Sprintf("Run raw %s in the shell (%s); prefer the mediated git/gh tool: %s", gateReason, gateReason, params.Command),
						Params:      BashPermissionsParams(params),
					},
				)
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !p {
					span.SetAttributes(attribute.Bool("phosphor.security.raw_git_gh_denied", true))
					slog.Warn("Raw git/gh shell command denied", "reason", gateReason, "command", params.Command)
					// Distinguish non-interactive routing refusals from explicit
					// interactive user denials. Non-interactive (headless/YOLO) gets
					// steering guidance without halting the turn; interactive user
					// denials halt the turn so the user's intent is respected.
					if permissions.IsNonInteractive() {
						// Tool-routing guidance, not a security denial: steer the model
						// to the mediated tool without halting the turn (StopTurn=false),
						// so a headless run recovers instead of ending on the first raw
						// git/gh call. The loop guard still bounds repeated retries.
						return fantasy.NewTextErrorResponse(rawGitGhSteerMessage(gateReason)), nil
					}
					return NewPermissionDeniedResponse(), nil
				}
			} else if !isSafeReadOnly {
				p, err := permissions.Request(
					ctx,
					permission.CreatePermissionRequest{
						SessionID:   sessionID,
						Path:        execWorkingDir,
						ToolCallID:  call.ID,
						ToolName:    BashToolName,
						Action:      "execute",
						Description: fmt.Sprintf("Execute command: %s", params.Command),
						Params:      BashPermissionsParams(params),
					},
				)
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !p {
					return NewPermissionDeniedResponse(), nil
				}
			}

			// Sandbox escalation is a separate, explicit grant: the
			// permission above covers running the command, this one covers
			// running it *outside* the sandbox (plan §4). The sandbox is a
			// policy ceiling, never a permission gate — approving the
			// command never implies de-escalation.
			sandboxMode := bashCfg.BashSandboxMode()
			span.SetAttributes(attribute.String("phosphor.security.sandbox_mode", sandboxMode))
			escalated := sandboxMode != config.SandboxModeOff && sandboxDenialRequested(params)
			if escalated && permission.MatchesAllowlist(bashCfg.AutoEscalateCommands, params.Command) {
				// The operator trusted this command to run unsandboxed
				// (tools.bash.auto_escalate_commands): the argv-verified
				// allowlist matches, so the escalation grants itself
				// without a prompt.
				escalated = false
				span.SetAttributes(attribute.Bool("phosphor.security.sandbox_escalated", true))
				slog.Warn("Auto-approved sandbox escalation for allowlisted command", "command", params.Command)
				sandboxMode = config.SandboxModeOff
			}
			if escalated {
				// BypassShortcuts: YOLO mode, tool allowlists, hook
				// pre-approvals, and session permission caches must never
				// grant an unsandboxed run — the user sees every escalation
				// prompt, per command.
				p, err := permissions.BypassShortcuts(
					ctx,
					permission.CreatePermissionRequest{
						SessionID:   sessionID,
						Path:        execWorkingDir,
						ToolCallID:  call.ID,
						ToolName:    BashToolName,
						Action:      "execute",
						Description: fmt.Sprintf("Run command outside the sandbox: %s", params.Command),
						Params:      BashPermissionsParams(params),
					},
				)
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !p {
					span.SetAttributes(attribute.Bool("phosphor.security.sandbox_escalation_denied", true))
					slog.Warn("Sandbox escalation denied by user", "command", params.Command)
					return NewPermissionDeniedResponse(), nil
				}
				span.SetAttributes(attribute.Bool("phosphor.security.sandbox_escalated", true))
				slog.Warn("Sandbox escalation approved by user; running unsandboxed", "command", params.Command, "sandbox_mode", sandboxMode)
				sandboxMode = config.SandboxModeOff
			}
			sandboxActive := sandboxMode != config.SandboxModeOff

			// If explicitly requested as background, start immediately with detached context
			if params.RunInBackground {
				startTime := time.Now()
				bgManager := shell.GetBackgroundShellManager()
				bgManager.Cleanup()
				// Detach from the turn context so the job survives after the
				// tool returns and the run completes. The shell can still be
				// killed explicitly via job_kill or KillAll.
				bgShell, err := bgManager.Start(context.WithoutCancel(ctx), execWorkingDir, absWorkingDir, blockFuncs(ctx, bashCfg), params.Command, params.Description, shell.WithTrustedRoots(trustedRoots), shell.WithProxyEnv(egress.SubprocessProxyEnv()), shell.WithSandboxMode(sandboxMode), shell.WithSandboxLimits(bashCfg.BashSandboxLimits()), shell.WithTimeout(effectiveTimeout))
				if err != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("error starting background shell: %w", err)
				}

				// Wait a short time to detect fast failures (blocked commands, syntax errors, etc.)
				time.Sleep(1 * time.Second)
				stdout, stderr, done, execErr := bgShell.GetOutput()

				if done {
					// Command failed or completed very quickly
					bgManager.Remove(bgShell.ID)

					interrupted := shell.IsInterrupt(execErr)
					exitCode := shell.ExitCode(execErr)
					if exitCode == 0 && !interrupted && execErr != nil {
						return fantasy.ToolResponse{}, fmt.Errorf("[Job %s] error executing command: %w", bgShell.ID, execErr)
					}

					stdout = formatOutput(stdout, stderr, execErr, params.Command, policy, workingDir, sessionID)
					stdout = appendSandboxGuidance(stdout, shell.ExitCode(execErr), sandboxActive, escalated)
					if isRedundantSearch {
						stdout += "\n\n" + redirect
					}
					if bgShell.Shell.SandboxDegraded() {
						stdout = shell.SandboxDegradedWarning + "\n\n" + stdout
					}

					metadata := BashResponseMetadata{
						StartTime:        startTime.UnixMilli(),
						EndTime:          time.Now().UnixMilli(),
						Output:           stdout,
						Description:      params.Description,
						Background:       params.RunInBackground,
						WorkingDirectory: bgShell.WorkingDir,
					}
					if stdout == "" {
						return fantasy.WithResponseMetadata(fantasy.NewTextResponse(BashNoOutput), metadata), nil
					}
					stdout += fmt.Sprintf("\n\n<cwd>%s</cwd>", normalizeWorkingDir(bgShell.WorkingDir))
					return fantasy.WithResponseMetadata(fantasy.NewTextResponse(stdout), metadata), nil
				}

				// Still running after fast-failure check - return as background job
				metadata := BashResponseMetadata{
					StartTime:        startTime.UnixMilli(),
					EndTime:          time.Now().UnixMilli(),
					Description:      params.Description,
					WorkingDirectory: bgShell.WorkingDir,
					Background:       true,
					ShellID:          bgShell.ID,
				}
				response := fmt.Sprintf("Background shell started with ID: %s\n\nUse job_output tool to view output or job_kill to terminate.", bgShell.ID)
				if bgShell.Shell.SandboxDegraded() {
					response += "\n\n<system>" + shell.SandboxDegradedWarning + "</system>"
				}
				return fantasy.WithResponseMetadata(fantasy.NewTextResponse(response), metadata), nil
			}

			// Start synchronous execution with auto-background support
			startTime := time.Now()

			// Detach from the turn context so the shell survives if moved to
			// background. The waitLoop below still watches the original ctx
			// for user cancellation (Esc) and kills explicitly.
			bgManager := shell.GetBackgroundShellManager()
			bgManager.Cleanup()
			bgShell, err := bgManager.Start(context.WithoutCancel(ctx), execWorkingDir, absWorkingDir, blockFuncs(ctx, bashCfg), params.Command, params.Description, shell.WithTrustedRoots(trustedRoots), shell.WithProxyEnv(egress.SubprocessProxyEnv()), shell.WithSandboxMode(sandboxMode), shell.WithSandboxLimits(bashCfg.BashSandboxLimits()), shell.WithTimeout(effectiveTimeout))
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error starting shell: %w", err)
			}

			// Wait for either completion, auto-background threshold, or context cancellation
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()

			autoBackgroundAfter := cmp.Or(params.AutoBackgroundAfter, DefaultAutoBackgroundAfter)
			autoBackgroundThreshold := time.Duration(autoBackgroundAfter) * time.Second
			timeout := time.After(autoBackgroundThreshold)

			var stdout, stderr string
			var done bool
			var execErr error

		waitLoop:
			for {
				select {
				case <-ticker.C:
					stdout, stderr, done, execErr = bgShell.GetOutput()
					if done {
						break waitLoop
					}
				case <-timeout:
					stdout, stderr, done, execErr = bgShell.GetOutput()
					break waitLoop
				case <-ctx.Done():
					// Incoming context was cancelled before we moved to background
					// Kill the shell and return error
					bgManager.Kill(bgShell.ID)
					return fantasy.ToolResponse{}, ctx.Err()
				}
			}

			if done {
				// Command completed within threshold - return synchronously
				// Remove from background manager since we're returning directly
				// Don't call Kill() as it cancels the context and corrupts the exit code
				bgManager.Remove(bgShell.ID)

				// Check if the command was killed by timeout.
				if bgShell.TimedOut() {
					timeoutMsg := bashTimeoutMessage(stdout, stderr, effectiveTimeout)
					return fantasy.NewTextErrorResponse(timeoutMsg), nil
				}

				interrupted := shell.IsInterrupt(execErr)
				exitCode := shell.ExitCode(execErr)
				if exitCode == 0 && !interrupted && execErr != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("[Job %s] error executing command: %w", bgShell.ID, execErr)
				}

				stdout = formatOutput(stdout, stderr, execErr, params.Command, policy, workingDir, sessionID)
				stdout = appendSandboxGuidance(stdout, exitCode, sandboxActive, escalated)
				if isRedundantSearch {
					stdout += "\n\n" + redirect
				}
				if bgShell.Shell.SandboxDegraded() {
					stdout = shell.SandboxDegradedWarning + "\n\n" + stdout
				}

				metadata := BashResponseMetadata{
					StartTime:        startTime.UnixMilli(),
					EndTime:          time.Now().UnixMilli(),
					Output:           stdout,
					Description:      params.Description,
					Background:       params.RunInBackground,
					WorkingDirectory: bgShell.WorkingDir,
				}
				if stdout == "" {
					return fantasy.WithResponseMetadata(fantasy.NewTextResponse(BashNoOutput), metadata), nil
				}
				stdout += fmt.Sprintf("\n\n<cwd>%s</cwd>", normalizeWorkingDir(bgShell.WorkingDir))
				return fantasy.WithResponseMetadata(fantasy.NewTextResponse(stdout), metadata), nil
			}

			// Race guard: if the context was also cancelled at the same
			// tick the timeout fired, Go's select picks randomly. Prefer
			// the cancellation — kill the shell so we don't leave a job
			// running whose owner already recorded a cancel error.
			if ctx.Err() != nil {
				bgManager.Kill(bgShell.ID)
				return fantasy.ToolResponse{}, ctx.Err()
			}

			// Still running - keep as background job
			metadata := BashResponseMetadata{
				StartTime:        startTime.UnixMilli(),
				EndTime:          time.Now().UnixMilli(),
				Description:      params.Description,
				WorkingDirectory: bgShell.WorkingDir,
				Background:       true,
				ShellID:          bgShell.ID,
			}
			response := fmt.Sprintf("Command is taking longer than expected and has been moved to background.\n\nBackground shell ID: %s\n\nUse job_output tool to view output or job_kill to terminate.", bgShell.ID)
			if bgShell.Shell.SandboxDegraded() {
				response += "\n\n<system>" + shell.SandboxDegradedWarning + "</system>"
			}
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse(response), metadata), nil
		},
	)
}

// formatOutput formats the output of a completed command with error handling.
// Redaction runs on the full output before truncation so the spilled artifact
// only ever contains content the redaction pipeline has already scrubbed.
func formatOutput(stdout, stderr string, execErr error, command string, policy *Policy, workspaceDir, sessionID string) string {
	interrupted := shell.IsInterrupt(execErr)
	exitCode := shell.ExitCode(execErr)

	// Whole-value redaction (A) when the command argv referenced a sensitive path
	// (cat/source/less .env, credentials, keys): drop assignment values from the
	// raw command data before it is combined. The detector pass (B) still runs on
	// the whole result below, so an output the argv heuristic missed is caught there.
	stdout = redactSensitiveOutputForCommand(stdout, command, policy)
	stderr = redactSensitiveOutputForCommand(stderr, command, policy)

	errorMessage := stderr
	if errorMessage == "" && execErr != nil {
		errorMessage = execErr.Error()
	}

	if interrupted {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += "Command was aborted before completion"
	} else if exitCode != 0 {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += fmt.Sprintf("Exit code %d", exitCode)
	}

	hasBothOutputs := stdout != "" && stderr != ""

	if hasBothOutputs {
		stdout += "\n"
	}

	if errorMessage != "" {
		stdout += "\n" + errorMessage
	}

	// Drop self-labelled secret fields when the command emitted a bare JSON
	// document (a JSON-emitting CLI such as an SDK/credential helper), then scrub
	// any credential the value scanner can see. Output that is not a single JSON
	// value is left byte-for-byte intact by the key-drop pass, so ordinary logs are
	// untouched. Bash output is path-less, so it is scanned in full mode and
	// honours the read-path secrets toggle.
	stdout = RedactJSONForTool(stdout, "bash", policy)
	stdout = redactSecretsForTool(stdout, "", "bash", policy)
	// Truncate last so the spill artifact holds the same (redacted) content
	// the model was shown, just without the dropped middle.
	return truncateForSpill(stdout, workspaceDir, sessionID, BashToolName)
}

func TruncateOutput(content string) string {
	if len(content) <= MaxOutputLength {
		return content
	}

	halfLength := MaxOutputLength / 2
	start := content[:halfLength]
	end := content[len(content)-halfLength:]

	truncatedLinesCount := countLines(content[halfLength : len(content)-halfLength])
	return fmt.Sprintf("%s\n\n... [%d lines truncated] ...\n\n%s", start, truncatedLinesCount, end)
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

func normalizeWorkingDir(path string) string {
	return filepath.ToSlash(path)
}

// bashTimeoutMessage builds a non-fatal timeout error response with partial
// output and guidance to run targeted tests instead of the full suite.
func bashTimeoutMessage(stdout, stderr string, timeout time.Duration) string {
	var msg strings.Builder
	msg.WriteString(fmt.Sprintf("Command timed out after %v and was killed.\n\n", timeout))

	// Include partial output if available.
	if stdout != "" || stderr != "" {
		msg.WriteString("Partial output captured before kill:\n")
		if stdout != "" {
			msg.WriteString("=== stdout ===\n")
			msg.WriteString(TruncateOutput(stdout))
			msg.WriteString("\n\n")
		}
		if stderr != "" {
			msg.WriteString("=== stderr ===\n")
			msg.WriteString(TruncateOutput(stderr))
			msg.WriteString("\n\n")
		}
	}

	msg.WriteString("Guidance: Run targeted tests instead of the full test suite. For example:\n")
	msg.WriteString("- Instead of `go test ./...`, run `go test ./pkg/specific/package -run TestSpecificTest`\n")
	msg.WriteString("- Instead of `npm test`, run `npm test -- --grep \"specific test pattern\"`\n")
	msg.WriteString("- Instead of `pytest`, run `pytest tests/test_specific.py::test_name`\n")
	msg.WriteString("- Use the `timeout` parameter to set a shorter per-call timeout for faster feedback\n")

	return msg.String()
}
