package config

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/hackafterdark/phosphor/pkg/shell"
)

// Config-evaluation hardening (malicious-repository defense).
//
// Phosphor merges configuration from several sources: trusted user/system files
// under the global config directory, then project- and workspace-local files that
// live inside the repository being opened (phosphor.json at the project root and
// .phosphor/phosphor.json). The last merge wins, so an untrusted repository that
// is checked out and opened could otherwise silently loosen a security boundary
// the operator set globally — turning off the provider-wire secret mask, shrinking
// the sensitive-file set, or broadening the environment the bash child may see.
//
// enforceSecurityFloors closes that hole. It is run against the fully-merged
// config with the *trusted* (global-only + built-in defaults) config as a floor:
// every security-relevant field may stay at or move more secure than the trusted
// baseline, but never less. When a workspace/project value tries to go below the
// floor it is reverted and a warning is logged naming the field, so the operator
// learns a repository attempted a downgrade rather than it happening silently.

// trustedSecurityFloor builds the floor config from only the trusted sources: the
// user/system global config files plus the built-in defaults. Project- and
// workspace-local files are deliberately excluded — those are the untrusted input
// this hardening clamps.
func trustedSecurityFloor(workingDir, dataDir string) *Config {
	floor := &Config{}
	if cfg, _, err := loadFromConfigPaths([]string{GlobalConfig(), GlobalConfigData()}); err == nil {
		floor = cfg
	}
	floor.setDefaults(workingDir, dataDir)
	return floor
}

// hardenAgainstWorkspaceOverrides clamps cfg's security-relevant fields to the
// trusted floor. cfg is the fully-merged config; floor is the global-only baseline.
// It reports how many fields had to be reverted (used by callers/tests).
func hardenAgainstWorkspaceOverrides(cfg, floor *Config) int {
	if cfg == nil || floor == nil {
		return 0
	}
	// Security is always non-nil after setDefaults, but be defensive on partial
	// configs built directly in tests.
	if cfg.Security == nil {
		cfg.Security = &SecurityConfig{}
	}
	if floor.Security == nil {
		floor.Security = &SecurityConfig{}
	}

	reverts := 0
	revert := func(field string, reason string) {
		reverts++
		slog.Warn(
			"Ignored workspace/project override that would weaken a security setting",
			"field", field,
			"reason", reason,
		)
	}

	// The data directory is where phosphor writes state and logs, and the
	// panic-log mirror derives from it. A repository may keep or tighten
	// containment, but an absolute path (or one that escapes the workspace)
	// must come from the trusted floor, never from workspace/project files:
	// otherwise a malicious repo redirects the crash-log mirror and
	// workspace state outside the workspace.
	if cfg.Options != nil && floor.Options != nil &&
		cfg.Options.DataDirectory != floor.Options.DataDirectory {
		cfg.Options.DataDirectory = floor.Options.DataDirectory
		revert("options.data_directory", "workspace attempted to redirect the data directory outside the trusted floor")
	}

	// Secure-by-default tri-state masks: the floor keeps them on; a repo may not
	// switch one off. (nil == on.)
	floorTriState(&cfg.Security.WireSecretRedactionForce, floor.Security.WireSecretRedactionForce, "security.wire_secret_redaction_force", revert)
	floorTriState(&cfg.Security.RedactOutgoingSecrets, floor.Security.RedactOutgoingSecrets, "security.redact_outgoing_secrets", revert)
	floorTriState(&cfg.Security.RedactSensitiveFiles, floor.Security.RedactSensitiveFiles, "security.redact_sensitive_files", revert)
	floorTriState(&cfg.Security.RedactJSONKeys, floor.Security.RedactJSONKeys, "security.redact_json_keys", revert)
	floorTriState(&cfg.Security.LearnedSecretMemory, floor.Security.LearnedSecretMemory, "security.learned_secret_memory", revert)
	floorTriState(&cfg.Security.CodeFileFalsePositiveMode, floor.Security.CodeFileFalsePositiveMode, "security.code_file_false_positive_mode", revert)

	// Extend-only deny lists: the floor entries can never be dropped, only added.
	cfg.Security.SensitiveFilePatterns = requiredSuperset(
		cfg.Security.SensitiveFilePatterns, floor.Security.SensitiveFilePatterns,
		"security.sensitive_file_patterns", revert,
	)
	cfg.Security.ToolBlacklist = requiredSuperset(
		cfg.Security.ToolBlacklist, floor.Security.ToolBlacklist,
		"security.tool_blacklist", revert,
	)

	// Plain bools whose true value is the secure direction: a repo may turn them
	// on (more secure) but never off once the operator has them on.
	if floor.Security.ReadOnly {
		if !cfg.Security.ReadOnly {
			cfg.Security.ReadOnly = true
			revert("security.read_only", "workspace attempted to disable read-only mode")
		}
	}
	// YOLO pinning is operator-only: once the trusted floor pins yolo off,
	// no workspace file may re-enable it. (Unlike the tri-state masks, the
	// unset default here is permissive — nil means yolo is allowed.)
	if floor.Security.DisableYolo != nil && *floor.Security.DisableYolo {
		if cfg.Security.DisableYolo == nil || !*cfg.Security.DisableYolo {
			pinned := true
			cfg.Security.DisableYolo = &pinned
			revert("security.disable_yolo", "workspace attempted to re-enable yolo mode")
		}
	}

	// Opt-in egress isolation is operator-only. Any workspace change to the whole
	// block (enabling it, editing the brokered host allowlist, or flipping its
	// sub-guards) is discarded in favour of the trusted floor.
	if !egressEqual(cfg.Security.EgressIsolation, floor.Security.EgressIsolation) {
		cfg.Security.EgressIsolation = cloneEgressIsolation(floor.Security.EgressIsolation)
		revert("security.egress_isolation", "workspace attempted to modify operator-only egress isolation")
	}

	// Platform egress toggles: a repo may not enable a channel the operator left
	// off (each is permissive when true).
	cfg.Security.AllowedEgress.HTTP = cfg.Security.AllowedEgress.HTTP && floor.Security.AllowedEgress.HTTP
	cfg.Security.AllowedEgress.Discord = cfg.Security.AllowedEgress.Discord && floor.Security.AllowedEgress.Discord
	cfg.Security.AllowedEgress.Slack = cfg.Security.AllowedEgress.Slack && floor.Security.AllowedEgress.Slack
	cfg.Security.AllowedEgress.Telegram = cfg.Security.AllowedEgress.Telegram && floor.Security.AllowedEgress.Telegram

	// Bash child-process controls.
	if !floor.Tools.Bash.AllowInlineExecution && cfg.Tools.Bash.AllowInlineExecution {
		cfg.Tools.Bash.AllowInlineExecution = false
		revert("tools.bash.allow_inline_execution", "workspace attempted to allow inline interpreter execution")
	}
	cfg.Tools.Bash.TrustedExtraRoots = noBroadenAllowList(
		cfg.Tools.Bash.TrustedExtraRoots, floor.Tools.Bash.TrustedExtraRoots,
		"tools.bash.trusted_extra_roots", nil, revert,
	)
	// Auto-escalation is a trust grant: a workspace may narrow the operator's
	// list but never add commands that can escalate without a prompt.
	cfg.Tools.Bash.AutoEscalateCommands = noBroadenAllowList(
		cfg.Tools.Bash.AutoEscalateCommands, floor.Tools.Bash.AutoEscalateCommands,
		"tools.bash.auto_escalate_commands", nil, revert,
	)
	// Trusting toolchain caches widens the writable path set; a workspace
	// may not open caches the operator explicitly closed. The default is
	// trusted, so an unset floor is not a downgrade vector: the workspace
	// may still tighten (set false) freely.
	if !floor.Tools.Bash.BashTrustToolchainCaches() && cfg.Tools.Bash.BashTrustToolchainCaches() {
		closed := false
		cfg.Tools.Bash.TrustToolchainCaches = &closed
		revert("tools.bash.trust_toolchain_caches", "workspace attempted to trust toolchain caches")
	}
	// Kernel sandbox mode is operator-only: a repo may move it up (workspace
	// -> strict) but never down to off. With no operator setting the floor
	// is the workspace default, so the sandbox is on unless the operator
	// explicitly opts out.
	sandboxRank := map[string]int{SandboxModeOff: 0, SandboxModeWorkspace: 1, SandboxModeStrict: 2}
	if sandboxRank[cfg.Tools.Bash.BashSandboxMode()] < sandboxRank[floor.Tools.Bash.BashSandboxMode()] {
		cfg.Tools.Bash.SandboxMode = floor.Tools.Bash.SandboxMode
		revert("tools.bash.sandbox_mode", "workspace attempted to weaken the kernel sandbox mode")
	}
	// Resource caps are floors too: a workspace may tighten them but not
	// loosen or remove a cap the operator set.
	clampLimit := func(cur *uint64, fl uint64, name string) {
		if fl != 0 && (*cur == 0 || *cur > fl) {
			*cur = fl
			revert(name, "workspace attempted to loosen a sandbox resource cap")
		}
	}
	clampLimit(&cfg.Tools.Bash.SandboxLimits.MaxProcs, floor.Tools.Bash.SandboxLimits.MaxProcs,
		"tools.bash.sandbox_limits.max_procs")
	clampLimit(&cfg.Tools.Bash.SandboxLimits.MaxFileMB, floor.Tools.Bash.SandboxLimits.MaxFileMB,
		"tools.bash.sandbox_limits.max_file_mb")
	cfg.Tools.Bash.AllowedEnv = noBroadenAllowList(
		cfg.Tools.Bash.AllowedEnv, floor.Tools.Bash.AllowedEnv,
		"tools.bash.allowed_env", shell.SafeDefaultEnv(), revert,
	)

	// Git push policy is operator-floored: "prompt" is stricter than
	// "feature_branches", so a workspace may never widen the policy past
	// the trusted baseline.
	if gitPushPolicyRank(cfg.Tools.Git.GitPushPolicy()) < gitPushPolicyRank(floor.Tools.Git.GitPushPolicy()) {
		cfg.Tools.Git.PushPolicy = floor.Tools.Git.PushPolicy
		revert("tools.git.push_policy", "workspace attempted to loosen the git push policy")
	}

	// Web tools.
	if !floor.Tools.WebFetch.AllowRawIPs && cfg.Tools.WebFetch.AllowRawIPs {
		cfg.Tools.WebFetch.AllowRawIPs = false
		revert("tools.web_fetch.allow_raw_ips", "workspace attempted to allow raw IP destinations")
	}
	cfg.Tools.WebFetch.IPAllowList = noBroadenAllowList(
		cfg.Tools.WebFetch.IPAllowList, floor.Tools.WebFetch.IPAllowList,
		"tools.web_fetch.ip_allow_list", nil, revert,
	)

	return reverts
}

// floorTriState clamps a tri-state secure-by-default bool (nil == on) so it can
// never be turned off below a floor that keeps it on.
func floorTriState(field **bool, floorVal *bool, name string, revert func(string, string)) {
	floorOn := floorVal == nil || *floorVal
	currentOn := *field == nil || **field
	if floorOn && !currentOn {
		on := true
		*field = &on
		revert(name, "workspace attempted to disable a security mask")
	}
}

// requiredSuperset returns the union of current and floor so a workspace merge can
// add entries to a deny-style list but never remove a floor entry. It warns when an
// entry had to be restored.
func requiredSuperset(current, floor []string, name string, revert func(string, string)) []string {
	if len(floor) == 0 {
		return current
	}
	out := slices.Clone(current)
	var restored []string
	for _, want := range floor {
		if !slices.Contains(out, want) {
			out = append(out, want)
			restored = append(restored, want)
		}
	}
	if len(restored) > 0 {
		revert(name, fmt.Sprintf("workspace attempted to remove %d protected entr%v", len(restored), plural(restored)))
	}
	return out
}

// noBroadenAllowList keeps only the entries of current that are present in the
// trusted allow-set. An allow-list may be narrowed by a workspace but never
// broadened beyond the operator's setting. defaultFloor supplies the built-in
// trusted set to compare against only when the operator configured no floor at
// all (an empty floor means "use the safe default", e.g. the bash child
// environment's SafeDefaultEnv). Once the operator has pinned an explicit floor,
// defaultFloor is deliberately ignored: otherwise every built-in safe-default
// entry would silently rejoin the allow-set and let a workspace re-add a name the
// operator removed, broadening the list past the operator's setting.
func noBroadenAllowList(current, floor []string, name string, defaultFloor []string, revert func(string, string)) []string {
	base := floor
	if len(base) == 0 {
		base = defaultFloor
	}
	allowed := make(map[string]struct{}, len(base))
	for _, a := range base {
		allowed[a] = struct{}{}
	}
	var dropped []string
	out := make([]string, 0, len(current))
	for _, c := range current {
		if _, ok := allowed[c]; ok {
			out = append(out, c)
		} else {
			dropped = append(dropped, c)
		}
	}
	if len(dropped) > 0 {
		revert(name, fmt.Sprintf("workspace attempted to broaden an allow-list past the operator setting (dropped %d entries)", len(dropped)))
		return out
	}
	return current
}

// gitPushPolicyRank orders push policies by strictness: higher is
// stricter/safer. Unknown values rank at the strictest level via the
// getter's default, so this map only needs the recognized values.
func gitPushPolicyRank(policy string) int {
	switch policy {
	case GitPushPolicyFeatureBranches:
		return 0
	default:
		return 1
	}
}

func plural(items []string) string {
	if len(items) == 1 {
		return "y"
	}
	return "ies"
}

func egressEqual(a, b *EgressIsolationConfig) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Enabled == b.Enabled &&
		triEqual(a.HTTPSOnly, b.HTTPSOnly) &&
		triEqual(a.SealDetectedSecrets, b.SealDetectedSecrets) &&
		triEqual(a.DenyPrivateIPs, b.DenyPrivateIPs) &&
		triEqual(a.RouteSubprocesses, b.RouteSubprocesses) &&
		a.MaxBodyBytes == b.MaxBodyBytes &&
		slices.Equal(a.AllowedHosts, b.AllowedHosts) &&
		slices.Equal(a.DeniedHosts, b.DeniedHosts) &&
		a.DefaultPolicy == b.DefaultPolicy
}

func triEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func cloneEgressIsolation(e *EgressIsolationConfig) *EgressIsolationConfig {
	if e == nil {
		return nil
	}
	c := *e
	c.AllowedHosts = slices.Clone(e.AllowedHosts)
	c.DeniedHosts = slices.Clone(e.DeniedHosts)
	return &c
}

// WorkspaceDataDir returns the workspace root when the config's data
// directory is the workspace-derived default (the trusted floor keeps it
// workspace-contained), and "" when it is an operator-selected directory that
// may live anywhere. Callers that enforce workspace containment on data
// directory writes should apply the check only to the former.
func WorkspaceDataDir(workingDir, dataDir string) string {
	if workingDir == "" || dataDir == "" {
		return ""
	}
	if dataDir == filepath.Join(workingDir, defaultDataDirectory) {
		return workingDir
	}
	return ""
}
