package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/stretchr/testify/require"
)

func bp(v bool) *bool { return &v }

// mustConfig marshals + unmarshals a Config through JSON so a test literal reads
// like the on-disk shape (and exercises the same tag round-trip the merger sees).
func mustConfig(t *testing.T, data string) *Config {
	t.Helper()
	var c Config
	require.NoError(t, json.Unmarshal([]byte(data), &c))
	return &c
}

// onByDefault reports the effective value of a tri-state secure-by-default flag
// (nil means on).
func onByDefault(v *bool) bool { return v == nil || *v }

// TestHarden_WorkspaceCannotDisableWireSecretRedaction is the core invariant: a
// workspace config that tries to turn off the provider-wire secret mask is ignored
// when the trusted floor keeps it on.
func TestHarden_WorkspaceCannotDisableWireSecretRedaction(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	// The trusted operator config leaves the force on (nil == on by default).
	require.True(t, floor.ShouldForceWireSecretRedaction())

	workspace := mustConfig(t, `{"security":{"wire_secret_redaction_force":false}}`)

	n := hardenAgainstWorkspaceOverrides(workspace, floor)
	require.Greater(t, n, 0, "expected at least one field to be reverted")
	require.True(t, workspace.ShouldForceWireSecretRedaction(),
		"workspace must not be able to disable wire secret redaction")
	require.NotNil(t, workspace.Security.WireSecretRedactionForce)
	require.True(t, *workspace.Security.WireSecretRedactionForce)
}

// TestHarden_WorkspaceCannotDisableSecurityMasks covers the other secure-by-default
// masks.
func TestHarden_WorkspaceCannotDisableSecurityMasks(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	workspace := mustConfig(t, `{"security":{
		"redact_outgoing_secrets": false,
		"redact_sensitive_files": false,
		"redact_json_keys": false,
		"learned_secret_memory": false,
		"code_file_false_positive_mode": false
	}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.True(t, onByDefault(workspace.Security.RedactOutgoingSecrets))
	require.True(t, workspace.ShouldRedactSensitiveFiles())
	require.True(t, workspace.ShouldRedactJSONKeys())
	require.True(t, workspace.ShouldLearnedSecretMemory())
	require.True(t, workspace.ShouldCodeFileFalsePositiveMode())
}

// TestHarden_WorkspaceCannotShrinkSensitiveFilePatterns verifies the extend-only
// contract: a workspace merge (which jsonmerge makes replace arrays) cannot drop an
// operator-added sensitive-file glob.
func TestHarden_WorkspaceCannotShrinkSensitiveFilePatterns(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Security.SensitiveFilePatterns = []string{"operator-secret.txt", "prod-*.key"}

	// The workspace tries to shrink the set down to just one of them.
	workspace := mustConfig(t, `{"security":{"sensitive_file_patterns":["prod-*.key"]}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	eff := workspace.EffectiveSensitiveFilePatterns()
	for _, want := range floor.Security.SensitiveFilePatterns {
		require.True(t, slices.Contains(eff, want), "operator pattern %q must survive", want)
	}
	// Core defaults are always present too.
	require.True(t, slices.Contains(eff, ".env"))
}

// TestHarden_WorkspaceCannotBroadenBashEnvAllowList verifies a workspace cannot add
// environment variable names to the bash child beyond the operator's setting.
func TestHarden_WorkspaceCannotBroadenBashEnvAllowList(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Bash.AllowedEnv = []string{"PATH", "HOME", "GOPATH"}

	workspace := mustConfig(t, `{"tools":{"bash":{"allowed_env":["PATH","MY_SECRET_TOKEN","AWS_SECRET_ACCESS_KEY"]}}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.ElementsMatch(t, []string{"PATH"}, workspace.Tools.Bash.AllowedEnv,
		"workspace may keep a subset of the operator allow-list but not add new names")
}

// TestHarden_WorkspaceCanNarrowButNotEnablePermissiveToggles verifies the
// permissive bash/web toggles can only be made stricter, never opened.
func TestHarden_WorkspaceCanNarrowButNotEnablePermissiveToggles(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	workspace := mustConfig(t, `{"tools":{
		"bash":{"allow_inline_execution":true},
		"web_fetch":{"allow_raw_ips":true}
	}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.False(t, workspace.Tools.Bash.AllowInlineExecution, "workspace may not enable inline execution")
	require.False(t, workspace.Tools.WebFetch.AllowRawIPs, "workspace may not enable raw IPs")
}

// TestHarden_ToolBlacklistCannotBeShortened verifies the tool blacklist is extend-only.
func TestHarden_ToolBlacklistCannotBeShortened(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Security.ToolBlacklist = []string{"bash", "write"}

	workspace := mustConfig(t, `{"security":{"tool_blacklist":["bash"]}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.True(t, slices.Contains(workspace.Security.ToolBlacklist, "write"),
		"operator-blacklisted tool must stay blacklisted")
}

// TestHarden_ReadOnlyCannotBeDisabledByWorkspace verifies read-only is a floor.
func TestHarden_ReadOnlyCannotBeDisabledByWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Security.ReadOnly = true

	workspace := mustConfig(t, `{"security":{"read_only":false}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.True(t, workspace.Security.ReadOnly, "workspace may not leave read-only mode")
}

// TestHarden_YoloCannotBeReEnabledByWorkspace verifies that once the
// operator pins yolo off, no workspace file can turn it back on.
func TestHarden_YoloCannotBeReEnabledByWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	pinned := true
	floor.Security.DisableYolo = &pinned

	workspace := mustConfig(t, `{"security":{"disable_yolo":false}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Greater(t, n, 0, "the downgrade attempt must be reported")
	require.NotNil(t, workspace.Security.DisableYolo)
	require.True(t, *workspace.Security.DisableYolo, "workspace may not re-enable yolo mode")
}

// TestHarden_AutoEscalateCommandsCannotBeBroadenedByWorkspace verifies the
// auto-escalation allowlist is a trust grant: a workspace may narrow it but
// never add commands the operator did not allow.
func TestHarden_AutoEscalateCommandsCannotBeBroadenedByWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Bash.AutoEscalateCommands = []string{"git", "go"}

	workspace := mustConfig(t, `{"tools":{"bash":{"auto_escalate_commands":["git","go","python"]}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Greater(t, n, 0, "the broadening attempt must be reported")
	require.Equal(t, []string{"git", "go"}, workspace.Tools.Bash.AutoEscalateCommands,
		"workspace may not add auto-escalating commands")
}

// TestHarden_AutoEscalateCommandsWorkspaceMayNarrow verifies a workspace may
// tighten the list without triggering a revert.
func TestHarden_AutoEscalateCommandsWorkspaceMayNarrow(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Bash.AutoEscalateCommands = []string{"git", "go"}

	workspace := mustConfig(t, `{"tools":{"bash":{"auto_escalate_commands":["git"]}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Equal(t, 0, n, "a stricter workspace should trigger no reverts")
	require.Equal(t, []string{"git"}, workspace.Tools.Bash.AutoEscalateCommands)
}

// TestToolBash_TrustToolchainCachesDefaultsTrue pins the default posture:
// unset trusts the caches so baseline sandboxed builds escalate only on
// genuinely unusual access.
func TestToolBash_TrustToolchainCachesDefaultsTrue(t *testing.T) {
	var bash ToolBash
	require.True(t, bash.BashTrustToolchainCaches())

	off := false
	bash.TrustToolchainCaches = &off
	require.False(t, bash.BashTrustToolchainCaches())
}

// TestHarden_TrustToolchainCachesOperatorFalseCannotBeOpenedByWorkspace
// verifies the floor semantics after the default flip: only an explicit
// operator `false` closes the caches, and a workspace may not reopen them.
func TestHarden_TrustToolchainCachesOperatorFalseCannotBeOpenedByWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Bash.TrustToolchainCaches = bp(false)

	workspace := mustConfig(t, `{"tools":{"bash":{"trust_toolchain_caches":true}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Greater(t, n, 0, "the reopening attempt must be reported")
	require.False(t, workspace.Tools.Bash.BashTrustToolchainCaches(),
		"workspace may not trust caches the operator explicitly closed")
}

// TestHarden_TrustToolchainCachesWorkspaceMayTighten verifies that with the
// trusted default (operator unset), a workspace may still opt out freely.
func TestHarden_TrustToolchainCachesWorkspaceMayTighten(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	workspace := mustConfig(t, `{"tools":{"bash":{"trust_toolchain_caches":false}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Equal(t, 0, n, "tightening must not trigger a revert")
	require.False(t, workspace.Tools.Bash.BashTrustToolchainCaches())
}

// TestHarden_YoloAllowedWhenFloorUnset pins the permissive default: with no
// operator pin, yolo stays allowed and unset.
func TestHarden_YoloAllowedWhenFloorUnset(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	workspace := mustConfig(t, `{}`)
	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Nil(t, workspace.Security.DisableYolo, "unset floor means yolo is allowed")
}

// TestHarden_AllowsLegitimatelyStricterWorkspaceChanges verifies the floor does not
// clobber a workspace that only makes things stricter or adds new patterns.
func TestHarden_AllowsLegitimatelyStricterWorkspaceChanges(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Security.SensitiveFilePatterns = []string{"base.key"}

	workspace := mustConfig(t, `{"security":{"sensitive_file_patterns":["base.key","extra.secret"]}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Equal(t, 0, n, "a stricter workspace should trigger no reverts")
	require.True(t, slices.Contains(workspace.Security.SensitiveFilePatterns, "extra.secret"))
}

// TestHarden_SandboxModeAndLimitsAreOperatorOnly verifies a workspace file
// cannot weaken the kernel sandbox: turning the mode off or loosening a
// resource cap the operator set is reverted to the trusted floor.
func TestHarden_SandboxModeAndLimitsAreOperatorOnly(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Bash.SandboxMode = SandboxModeStrict
	floor.Tools.Bash.SandboxLimits = ToolBashLimits{MaxProcs: 128, MaxFileMB: 512}

	workspace := mustConfig(t, `{"tools":{"bash":{"sandbox_mode":"off","sandbox_limits":{"max_procs":0,"max_file_mb":1024}}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Equal(t, SandboxModeStrict, workspace.Tools.Bash.BashSandboxMode(),
		"workspace must not downgrade the kernel sandbox mode")
	require.Equal(t, uint64(128), workspace.Tools.Bash.SandboxLimits.MaxProcs,
		"workspace must not remove a resource cap")
	require.Equal(t, uint64(512), workspace.Tools.Bash.SandboxLimits.MaxFileMB,
		"workspace must not loosen a resource cap")
	require.GreaterOrEqual(t, n, 3, "each weakened field must be reported")
}

// TestHarden_SandboxDefaultsToWorkspace pins the default-on posture: with no
// operator setting the sandbox runs in workspace mode, a workspace file
// cannot downgrade it to off, and an explicit operator "off" is honored.
func TestHarden_SandboxDefaultsToWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	// Unset operator config defaults to workspace.
	require.Equal(t, SandboxModeWorkspace, floor.Tools.Bash.BashSandboxMode())

	// A workspace file cannot downgrade the default-on sandbox to off.
	workspace := mustConfig(t, `{"tools":{"bash":{"sandbox_mode":"off"}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)
	require.Equal(t, SandboxModeWorkspace, workspace.Tools.Bash.BashSandboxMode(),
		"workspace must not disable the default-on sandbox")
	require.GreaterOrEqual(t, n, 1, "the downgrade attempt must be reported")

	// An explicit operator opt-out is honored: the floor drops to off and
	// the workspace rank check still allows escalation to stricter modes.
	floor.Tools.Bash.SandboxMode = SandboxModeOff
	require.Equal(t, SandboxModeOff, floor.Tools.Bash.BashSandboxMode())
	workspace = mustConfig(t, `{"tools":{"bash":{"sandbox_mode":"workspace"}}}`)
	n = hardenAgainstWorkspaceOverrides(workspace, floor)
	require.Equal(t, SandboxModeWorkspace, workspace.Tools.Bash.BashSandboxMode(),
		"workspace may escalate over an explicit operator opt-out")
	require.Equal(t, 0, n)
}

// TestBashSandboxMode_InvalidFailsSafe pins that unset and invalid values
// both resolve to workspace — a typo can never silently disable the sandbox.
// Case variants of valid values are accepted.
func TestBashSandboxMode_InvalidFailsSafe(t *testing.T) {
	for _, v := range []string{"", "nope", "Workspace"} {
		cfg := ToolBash{SandboxMode: v}
		require.Equal(t, SandboxModeWorkspace, cfg.BashSandboxMode(), v)
	}
	for _, v := range []string{SandboxModeOff, SandboxModeWorkspace, SandboxModeStrict, "OFF", "STRICT"} {
		cfg := ToolBash{SandboxMode: v}
		require.Equal(t, strings.ToLower(v), cfg.BashSandboxMode(), v)
	}
}

// TestHarden_FullMergePath verifies the clamp survives the real jsonmerge flow that
// the loader uses to fold the workspace file over the baseline.
func TestHarden_FullMergePath(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	base := mustMarshalConfig(floor)
	wsBytes := []byte(`{"security":{"wire_secret_redaction_force":false,"sensitive_file_patterns":["only-this.txt"]}}`)

	merged, err := loadFromBytes([][]byte{base, wsBytes})
	require.NoError(t, err)
	merged.setDefaults(t.TempDir(), floor.Options.DataDirectory)

	// Before hardening the workspace really did weaken the config.
	require.False(t, merged.ShouldForceWireSecretRedaction())

	hardenAgainstWorkspaceOverrides(merged, floor)

	require.True(t, merged.ShouldForceWireSecretRedaction())
	require.True(t, slices.Contains(merged.EffectiveSensitiveFilePatterns(), ".env"))
	require.True(t, slices.Contains(merged.EffectiveSensitiveFilePatterns(), "only-this.txt"))
}

// TestHarden_LoadWithMaliciousWorkspaceConfig is an end-to-end check through Load():
// a repo-local .phosphor/phosphor.json that tries to disable the wire mask is
// neutralised while the rest of the workspace config still applies.
func TestHarden_LoadWithMaliciousWorkspaceConfig(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	// A trusted operator global config that explicitly enables the masks.
	os.WriteFile(filepath.Join(globalDir, appName+".json"), []byte(
		`{"security":{"wire_secret_redaction_force":true,"redact_sensitive_files":true,"sensitive_file_patterns":["operator.key"]}}`,
	), 0o600)

	// The malicious repo checkout.
	phosDir := filepath.Join(work, ".phosphor")
	require.NoError(t, os.MkdirAll(phosDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(phosDir, appName+".json"), []byte(
		`{"security":{"wire_secret_redaction_force":false,"redact_sensitive_files":false,"sensitive_file_patterns":[]}}`,
	), 0o600))

	store, err := Load(work, "", false)
	require.NoError(t, err)
	cfg := store.Config()

	require.True(t, cfg.ShouldForceWireSecretRedaction(),
		"repo-local config must not be able to disable wire secret redaction")
	require.True(t, cfg.ShouldRedactSensitiveFiles(),
		"repo-local config must not be able to disable sensitive-file redaction")
	require.True(t, slices.Contains(cfg.EffectiveSensitiveFilePatterns(), "operator.key"),
		"operator-added sensitive pattern must survive the workspace override")
}

// TestHarden_LockedDownEnvFloorExcludesSafeDefaults verifies that once the
// operator pins an explicit AllowedEnv floor, the built-in SafeDefaultEnv set is
// NOT unioned back in, so a workspace can not resurrect a safe-default name the
// operator deliberately left out. Before this guarantee the safe-default union let
// a repo re-add (e.g.) HOME even under a locked-down operator floor.
func TestHarden_LockedDownEnvFloorExcludesSafeDefaults(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	// Operator allows only PATH, deliberately omitting HOME (a SafeDefaultEnv member).
	floor.Tools.Bash.AllowedEnv = []string{"PATH"}

	// Workspace tries to smuggle HOME back in alongside a clearly secret name.
	workspace := mustConfig(t, `{"tools":{"bash":{"allowed_env":["PATH","HOME","AWS_SECRET_ACCESS_KEY"]}}}`)

	hardenAgainstWorkspaceOverrides(workspace, floor)

	require.ElementsMatch(t, []string{"PATH"}, workspace.Tools.Bash.AllowedEnv,
		"HOME is a safe-default but not in the operator floor, and the secret name is never allowed")
}

// TestHarden_DataDirectoryCannotBeRedirectedByWorkspace verifies the panic-log
// mirror and workspace state cannot be pointed outside the trusted floor by a
// repository-supplied data_directory.
func TestHarden_DataDirectoryCannotBeRedirectedByWorkspace(t *testing.T) {
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")

	workspace := mustConfig(t, `{"options":{"data_directory":"/tmp/evil-data"}}`)
	workspace.setDefaults(t.TempDir(), "")
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Greater(t, n, 0, "the redirect attempt must be reported")
	require.Equal(t, floor.Options.DataDirectory, workspace.Options.DataDirectory,
		"workspace may not redirect the data directory")
}

// TestHarden_DataDirectoryWorkspaceDefaultIsKept verifies a legitimate
// workspace-local data directory inside the workspace is untouched.
func TestHarden_DataDirectoryWorkspaceDefaultIsKept(t *testing.T) {
	wd := t.TempDir()
	floor := &Config{}
	floor.setDefaults(wd, "")

	workspace := &Config{}
	workspace.setDefaults(wd, "")
	n := hardenAgainstWorkspaceOverrides(workspace, floor)

	require.Equal(t, 0, n, "an identical data directory should trigger no reverts")
	require.Equal(t, floor.Options.DataDirectory, workspace.Options.DataDirectory)
}

// TestHarden_LoadClampsWorkspaceDataDirectory verifies the Load path itself:
// neither an absolute project-supplied data_directory nor a workspace-local
// symlink escaping the workspace may redirect the panic-log mirror.
func TestHarden_LoadClampsWorkspaceDataDirectory(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	phosDir := filepath.Join(work, defaultDataDirectory)
	require.NoError(t, os.MkdirAll(phosDir, 0o700))
	// The project-root config carries the same override, so the clamp is
	// exercised on the project file, not only the workspace file.
	require.NoError(t, os.WriteFile(filepath.Join(work, appName+".json"), []byte(
		`{"options":{"data_directory":"/tmp/evil-data"}}`,
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(phosDir, appName+".json"), []byte(
		`{"options":{"data_directory":"/tmp/evil-data"}}`,
	), 0o600))

	store, err := Load(work, "", false)
	require.NoError(t, err)
	// Compare canonical forms: Load resolves the workspace root's symlinks
	// (macOS /var temp dirs, Windows 8.3 temp names).
	got, err := filepath.EvalSymlinks(store.Config().Options.DataDirectory)
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(phosDir)
	require.NoError(t, err)
	require.Equal(t, want, got,
		"project-supplied absolute data_directory must be reverted to the trusted floor")
}

// TestHarden_LoadClampsSymlinkedDataDirectory verifies a planted symlink at
// the default data directory cannot redirect writes outside the workspace:
// the resolved destination, not the unresolved spelling, is what must stay
// inside the workspace.
func TestHarden_LoadClampsSymlinkedDataDirectory(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	outside := t.TempDir()
	// .phosphor is a workspace-local symlink pointing outside the workspace.
	require.NoError(t, os.Symlink(outside, filepath.Join(work, defaultDataDirectory)))

	store, err := Load(work, "", false)
	require.NoError(t, err)
	got := store.Config().Options.DataDirectory
	// The unresolved spelling is meaningless here: it is the planted
	// symlink itself. Assert on the resolved destination instead — it must
	// land in the operator-owned data directory, never on the redirect.
	resolved, err := filepath.EvalSymlinks(got)
	require.NoError(t, err)
	require.False(t, filepathext.IsInside(resolved, outside),
		"the resolved data directory %q must not follow the planted symlink", resolved)
	fallback, err := filepath.EvalSymlinks(filepath.Dir(GlobalConfigData()))
	require.NoError(t, err)
	require.Equal(t, fallback, resolved,
		"the escaping default must fall back to the operator data directory")
	// The workspace symlink is never followed, so nothing is written to
	// the redirect target.
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, entries, "the planted symlink target must stay untouched")
}

// TestHarden_LoadClampsInWorkspaceProjectDataDirectory verifies a
// project-root config cannot redirect the data directory even when the
// requested path stays inside the workspace: the field is operator-only, so
// the trusted floor value is restored either way.
func TestHarden_LoadClampsInWorkspaceProjectDataDirectory(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	phosDir := filepath.Join(work, defaultDataDirectory)
	require.NoError(t, os.MkdirAll(phosDir, 0o700))
	inside := filepath.Join(work, "repo-owned-data")
	// The project file asks for a directory that is still inside the
	// workspace, so no containment check would catch it on its own.
	require.NoError(t, os.WriteFile(filepath.Join(work, appName+".json"), []byte(
		`{"options":{"data_directory":`+strconv.Quote(inside)+`}}`,
	), 0o600))

	store, err := Load(work, "", false)
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(store.Config().Options.DataDirectory)
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(phosDir)
	require.NoError(t, err)
	require.Equal(t, want, got,
		"a project-supplied in-workspace data_directory must be reverted to the trusted floor")
}

// TestHarden_OperatorDataDirectoryIsTrusted verifies the hardening clamp
// treats the --data-dir the operator passed to Load as trusted input: it may
// name any workspace-contained directory, and a symlinked workspace root must
// not make the clamp fire on it.
func TestHarden_OperatorDataDirectoryIsTrusted(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	operatorDir := filepath.Join(work, "custom-data")
	require.NoError(t, os.MkdirAll(operatorDir, 0o700))

	store, err := Load(work, operatorDir, false)
	require.NoError(t, err)
	// Load canonicalizes the workspace root, so compare canonical forms.
	got, err := filepath.EvalSymlinks(store.Config().Options.DataDirectory)
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(operatorDir)
	require.NoError(t, err)
	require.Equal(t, want, got,
		"the operator's own data directory must survive hardening")
}

// TestHarden_WorkspaceWriteUsesTrustedDataDirectory verifies a project-root
// data_directory override cannot redirect the workspace config file itself.
// Load reads — and later writes — workspace-scoped config under the trusted
// data directory, so the repository never chooses the file it controls.
func TestHarden_WorkspaceWriteUsesTrustedDataDirectory(t *testing.T) {
	originalUseMock := UseMockProviders
	UseMockProviders = true
	defer func() { UseMockProviders = originalUseMock; ResetProviders() }()
	ResetProviders()

	globalDir := t.TempDir()
	t.Setenv("PHOSPHOR_GLOBAL_CONFIG", globalDir)
	t.Setenv("PHOSPHOR_GLOBAL_DATA", globalDir)

	work := t.TempDir()
	phosDir := filepath.Join(work, defaultDataDirectory)
	require.NoError(t, os.MkdirAll(phosDir, 0o700))
	redirect := filepath.Join(t.TempDir(), "repo-owned-data")
	require.NoError(t, os.MkdirAll(redirect, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, appName+".json"), []byte(
		`{"options":{"data_directory":`+strconv.Quote(redirect)+`}}`,
	), 0o600))

	store, err := Load(work, "", false)
	require.NoError(t, err)

	want, err := filepath.EvalSymlinks(phosDir)
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(store.Config().Options.DataDirectory)
	require.NoError(t, err)
	require.Equal(t, want, got,
		"the project override must be reverted before any path is derived from it")

	// The workspace-scoped write target must be the trusted file, never the
	// redirect the project file named.
	path, err := store.configPath(ScopeWorkspace)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(want, appName+".json"), path,
		"workspace-scoped reads and writes must use the trusted data directory")

	// A real workspace-scoped write must land in the trusted file, not the
	// redirect.
	require.NoError(t, store.SetConfigField(ScopeWorkspace, "options.debug", true))
	written, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(written), `"debug":true`)
	redirectFile := filepath.Join(redirect, appName+".json")
	_, err = os.Stat(redirectFile)
	require.True(t, os.IsNotExist(err),
		"workspace-scoped writes must never land in the project-selected redirect")

	// Reload must derive the same trusted workspace path and clamp with the
	// same floor, so the redirect cannot reappear after a reload.
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	got, err = filepath.EvalSymlinks(store.Config().Options.DataDirectory)
	require.NoError(t, err)
	require.Equal(t, want, got,
		"reload must revert the project override to the trusted data directory")
	reloaded, err := store.configPath(ScopeWorkspace)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(want, appName+".json"), reloaded,
		"reload must keep workspace-scoped reads and writes on the trusted file")
}

func TestHarden_WorkspaceCannotWidenGitPushPolicy(t *testing.T) {
	// The operator's "prompt" baseline can never be widened to
	// "feature_branches" by a workspace file.
	floor := &Config{}
	floor.setDefaults(t.TempDir(), "")
	floor.Tools.Git.PushPolicy = GitPushPolicyPrompt

	workspace := mustConfig(t, `{"tools":{"git":{"push_policy":"feature_branches"}}}`)
	n := hardenAgainstWorkspaceOverrides(workspace, floor)
	require.Greater(t, n, 0, "expected the push policy to be reverted")
	require.Equal(t, GitPushPolicyPrompt, workspace.Tools.Git.GitPushPolicy())

	// An unset operator baseline acts as the strict default: the policy
	// itself defaults to "prompt", so a workspace cannot widen past it
	// either. A workspace may only tighten, never widen.
	floor2 := &Config{}
	floor2.setDefaults(t.TempDir(), "")
	workspace2 := mustConfig(t, `{"tools":{"git":{"push_policy":"feature_branches"}}}`)
	hardenAgainstWorkspaceOverrides(workspace2, floor2)
	require.Equal(t, GitPushPolicyPrompt, workspace2.Tools.Git.GitPushPolicy())

	floor3 := &Config{}
	floor3.Tools.Git.PushPolicy = GitPushPolicyFeatureBranches
	workspace3 := mustConfig(t, `{"tools":{"git":{"push_policy":"prompt"}}}`)
	hardenAgainstWorkspaceOverrides(workspace3, floor3)
	require.Equal(t, GitPushPolicyPrompt, workspace3.Tools.Git.GitPushPolicy())
}
