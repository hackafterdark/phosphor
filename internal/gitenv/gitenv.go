// Package gitenv provides a single neutralization policy for every git
// invocation in Phosphor — mediated tool calls, ambient probes, and
// background scans. Hostile repository config (GitSpawn-class keys and
// arbitrary filter drivers) can execute arbitrary shell code during
// otherwise-innocent commands; the environment overrides returned here
// take precedence over all config layers, including includes and
// worktree config.
package gitenv

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hackafterdark/phosphor/pkg/egress"
)

// Kind selects how credential-handling keys are neutralized.
type Kind int

const (
	// KindLocal covers subcommands that cannot legitimately contact a
	// remote. Repo-local credential.helper values are blanked so a
	// hostile .git/config cannot register a helper program.
	KindLocal Kind = iota
	// KindNetwork covers subcommands that may reach the network
	// (fetch/pull/push/ls-remote). Blanking credential.helper would
	// break legitimate host authentication (gh auth, Keychain, GCM), so
	// the host's configured helper chain is pinned instead: an
	// empty-value override resets the helper chain from repo config
	// while the pinned value restores the host helper at higher
	// precedence.
	KindNetwork
)

// envDrop strips host environment variables that could repoint git at
// another repository or inject executable commands, so repo pinning and
// neutralization cannot be overridden from the ambient environment.
var envDrop = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true,
	"GIT_SSH_COMMAND": true, "GIT_SSH": true,
	"GIT_CONFIG": true, "GIT_CONFIG_GLOBAL": true,
	"GIT_CONFIG_SYSTEM": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_NAMESPACE": true,
	// Credential helpers may invoke a hostile ambient askpass program
	// during network operations; GIT_TERMINAL_PROMPT=0 alone does not
	// neutralize it.
	"GIT_ASKPASS": true, "SSH_ASKPASS": true,
	// Push options and SSH opts can smuggle additional configuration
	// or exec targets into network operations.
	"GIT_PUSH_OPTION_COUNT": true, "GIT_SSH_OPTS": true,
}

// envDropPrefixes strips whole families of environment variables
// (additional GIT_CONFIG_* injection channels, attribute files). The
// GIT_ATTR prefix covers the bare GIT_ATTR variable and the GIT_ATTR_*
// family; GIT_ATTR_NOSYSTEM is re-added explicitly by the builders.
var envDropPrefixes = []string{
	"GIT_CONFIG_", "GIT_ATTR",
}

// proxyEnvKeys are the ambient proxy variables stripped before the
// broker's proxy entries are appended: libc getenv resolves duplicate
// keys to the first match, so an ambient HTTPS_PROXY would silently win
// over the broker entry appended after it.
var proxyEnvKeys = map[string]bool{
	"HTTP_PROXY":          true,
	"http_proxy":          true,
	"HTTPS_PROXY":         true,
	"https_proxy":         true,
	"NO_PROXY":            true,
	"no_proxy":            true,
	"ALL_PROXY":           true,
	"all_proxy":           true,
	"PHOSPHOR_PROXY_AUTH": true,
}

// falseProgram returns a command that reliably fails, used to
// neutralize gpg.program when the host has not configured one.
func falseProgram() (string, string) {
	if p, err := exec.LookPath("false"); err == nil && p != "" {
		return p, ""
	}
	// Windows Git for Windows ships /usr/bin/false.exe alongside git.
	if runtimeIsWindows() {
		return "/usr/bin/false", ""
	}
	// POSIX fallback: /bin/true invoked with a failing argument.
	return "/bin/true", "0"
}

func runtimeIsWindows() bool {
	return os.PathSeparator == '\\' && os.PathListSeparator == ';'
}

// hostDefaults captures the host user's global git settings that must
// survive neutralization (identity, signing intent, credential helpers).
// It is probed once per process; the probe itself runs with the
// neutralization env applied so repo-local config cannot influence it.
type hostDefaults struct {
	once        sync.Once
	sshCmd      string
	gpgProg     string
	gpgArgs     string
	signCommit  string
	signTag     string
	signFormat  string
	sshSignProg string
	sshKeyFile  string
	credChain   []string
	credURLSect [][2]string
}

var host hostDefaults

func (h *hostDefaults) probe() {
	h.once.Do(func() {
		if p, err := exec.LookPath("ssh"); err == nil && p != "" {
			h.sshCmd = p
		} else {
			h.sshCmd = "ssh"
		}
		h.gpgProg, h.gpgArgs = falseProgram()
		h.signCommit, h.signTag = "false", "false"
		// Pin the backend explicitly: the git default is openpgp, and an
		// empty override would let repo config select gpg.format=ssh.
		h.signFormat = "openpgp"
		h.sshSignProg, _ = falseProgram()
		if v, ok := hostConfigValue("gpg.program"); ok && v != "" {
			h.gpgProg, h.gpgArgs = v, ""
		}
		if v, ok := hostConfigValue("commit.gpgsign"); ok && (v == "true" || v == "1") {
			h.signCommit = "true"
		}
		if v, ok := hostConfigValue("tag.gpgsign"); ok && (v == "true" || v == "1") {
			h.signTag = "true"
		}
		if v, ok := hostConfigValue("gpg.format"); ok && v != "" {
			h.signFormat = v
		}
		// SSH signing executes gpg.ssh.program (default ssh-keygen) and
		// consults gpg.ssh.keyfile; repo config can redirect either to a
		// hostile executable or key, so pin the host values (or a failing
		// program when the host configured none).
		if v, ok := hostConfigValue("gpg.ssh.program"); ok && v != "" {
			h.sshSignProg = v
		}
		if v, ok := hostConfigValue("gpg.ssh.keyfile"); ok && v != "" {
			h.sshKeyFile = v
		}
		// Capture the ordered host helper chain and any URL-scoped helper
		// entries from the host global config only (system config is
		// excluded); repo-local definitions can never appear here.
		h.credChain, h.credURLSect = hostCredentialConfig()
	})
}

// hostConfigValue reads one config value from the host user's global
// config (--global scope; system config excluded via GIT_CONFIG_NOSYSTEM)
// with a minimal sanitized environment, so probing cannot itself be
// hijacked by repo-local config from the current directory. It
// deliberately does not run the hostDefaults probe (buildEnv) — that
// would re-enter the same sync.Once.
func hostConfigValue(key string) (string, bool) {
	cmd := exec.Command("git", "config", "--global", "--get", key)
	cmd.Env = probeEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", false
	}
	v := strings.TrimSpace(out.String())
	if v == "" {
		return "", false
	}
	return v, true
}

// hostCredentialConfig collects the host's credential configuration from
// the host global config only: the ordered credential.helper chain and
// URL-scoped `credential.<url>.helper` entries (returned as pre-formed
// config keys). The probe runs from a neutral directory with repo and
// system config disabled, so repository config can never appear here.
func hostCredentialConfig() ([]string, [][2]string) {
	var chain []string
	var scoped [][2]string
	cmd := exec.Command("git", "config", "--global", "--list")
	cmd.Dir = os.TempDir()
	cmd.Env = probeEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, nil
	}
	for _, line := range strings.Split(out.String(), "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if key == "credential.helper" {
			chain = append(chain, val)
			continue
		}
		// URL-scoped helpers live in `credential.<url>` subsections;
		// git's own key spelling for them is credential.<url>.helper.
		if sect, rest, ok := strings.Cut(key, "."); ok && sect == "credential" {
			if name, _, _ := strings.Cut(rest, "."); name == "helper" {
				scoped = append(scoped, [2]string{key, val})
			}
		}
	}
	return chain, scoped
}

// probeEnv is the environment for host-default probing: sanitized
// variables, no system config, and pager suppression, but no
// hostDefaults-dependent overrides (they are being probed right now).
func probeEnv() []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if envDrop[key] {
			continue
		}
		drop := false
		for _, p := range envDropPrefixes {
			if strings.HasPrefix(key, p) {
				drop = true
				break
			}
		}
		if drop {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_PAGER=cat")
}

// buildEnv assembles the neutralized environment. Overrides applied via
// GIT_CONFIG_* take precedence over every config layer, including
// repository config, includes, and worktree config. extra carries
// per-invocation overrides (e.g. blanked filter drivers).
func buildEnv(kind Kind, extra ...[2]string) []string {
	host.probe()
	// When the egress broker routes subprocesses, network-kind git
	// invocations traverse it: the broker proxy entries are appended
	// below, and the SSH transport is neutralized because the broker
	// only brokers HTTP/HTTPS — an ssh:// remote would otherwise
	// sidestep denied_hosts/allowed_hosts over port 22.
	var proxyEnv []string
	sshCmd := host.sshCmd
	if kind == KindNetwork {
		if proxyEnv = egress.SubprocessProxyEnv(); proxyEnv != nil {
			prog, arg := falseProgram()
			sshCmd = prog
			if arg != "" {
				sshCmd += " " + arg
			}
		}
	}
	overrides := [][2]string{
		{"core.hooksPath", os.DevNull},
		{"core.fsmonitor", "false"},
		{"safe.bareRepository", "explicit"},
		{"core.sshCommand", sshCmd},
		// ext:: remote helpers and the ext transport protocol allow
		// repo config to spawn arbitrary commands.
		{"protocol.ext.allow", "never"},
		// GPG programs execute on commit/tag when signing is on;
		// neutralize unless the host explicitly configured signing.
		{"gpg.program", host.gpgProg},
		{"commit.gpgsign", host.signCommit},
		{"tag.gpgsign", host.signTag},
		// Pin the signing backend too: with gpg.format=ssh, repo config
		// could select gpg.ssh.program/defaultKeyCommand and execute code
		// outside the sandbox. Pin the host format and executables; where
		// the host configured none, a failing program neutralizes the
		// sink and blanked key/signer paths deny repo-controlled files.
		{"gpg.format", host.signFormat},
		{"gpg.ssh.program", host.sshSignProg},
		{"gpg.ssh.keyfile", host.sshKeyFile},
		{"gpg.ssh.allowedSignersFile", ""},
		// gpg.ssh.defaultKeyCommand runs to obtain a signing key when
		// none is specified; repo config could point it at a hostile
		// executable, so blank it (git then falls back to
		// gpg.ssh.keyfile, which is itself pinned to the host value).
		{"gpg.ssh.defaultKeyCommand", ""},
	}
	switch kind {
	case KindLocal:
		// Local subcommands cannot legitimately contact a remote, so
		// blanking the helper chain blocks repo-configured helpers
		// outright.
		overrides = append(overrides, [2]string{"credential.helper", ""})
	case KindNetwork:
		// Blanking credential.helper on network operations would break
		// legitimate host authentication (gh auth, Keychain, GCM), so
		// the host's helper chain is pinned instead: an empty value
		// first resets the chain (dropping repo-local definitions),
		// then the host helpers are restored in order at higher
		// precedence. URL-scoped host helper entries are replayed too,
		// since a host may authenticate only through those.
		overrides = append(overrides, [2]string{"credential.helper", ""})
		for _, helper := range host.credChain {
			overrides = append(overrides, [2]string{"credential.helper", helper})
		}
		for _, u := range host.credURLSect {
			overrides = append(overrides, u)
		}
	}
	overrides = append(overrides, extra...)
	env := make([]string, 0, len(os.Environ())+2*len(overrides)+8+len(proxyEnv))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if envDrop[key] {
			continue
		}
		// Ambient proxy variables must not shadow the broker entries
		// appended below.
		if proxyEnv != nil && proxyEnvKeys[key] {
			continue
		}
		drop := false
		for _, p := range envDropPrefixes {
			if strings.HasPrefix(key, p) {
				drop = true
				break
			}
		}
		if drop {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(overrides)),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
	)
	for i, o := range overrides {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, o[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, o[1]),
		)
	}
	env = append(env,
		"GIT_PAGER=cat",
		"GIT_EDITOR=false",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_MERGE_AUTOEDIT=no",
	)
	env = append(env, proxyEnv...)
	return env
}

// Env returns the neutralized environment for a git invocation of the
// given kind.
func Env(kind Kind) []string {
	return buildEnv(kind)
}

// CredentialNeutralized reports whether credential.helper is neutralized
// for this kind (used by tests and callers that need to reason about it).
func CredentialNeutralized(kind Kind) bool {
	return kind == KindLocal
}

// --- egress transport checks -----------------------------------------

// checkRemoteTransportUnderEgress fails closed when the egress broker
// routes subprocesses and the target of a network git command resolves
// to a transport the broker cannot broker. The broker only brokers
// HTTP/HTTPS; an SSH or git:// remote would sidestep
// denied_hosts/allowed_hosts over a non-brokered port. The
// core.sshCommand override in buildEnv is the hard backstop for the
// same case; this check turns it into a clear, early error.
//
// The target is the first non-flag positional argument (default
// "origin"); it may be a remote name or a literal URL. Remote names are
// resolved via `git remote get-url`, which applies url.*.insteadOf
// rewriting — the same rewriting git applies when it dials. An
// unresolvable target is not an error here: the command's own error
// reporting covers it.
func checkRemoteTransportUnderEgress(ctx context.Context, dir string, args []string) error {
	if egress.SubprocessProxyEnv() == nil {
		return nil
	}
	target := ""
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			target = a
			break
		}
	}
	if target == "" {
		target = "origin"
	}
	rawURL := target
	if !looksLikeURL(target) {
		resolved, err := resolveRemoteURL(ctx, dir, target)
		if err != nil {
			return nil
		}
		rawURL = resolved
	}
	if isUnbrokeredTransport(rawURL) {
		if looksLikeURL(target) {
			return fmt.Errorf("gitenv: refusing %s: the requested remote resolves to a transport that bypasses egress isolation; only http, https, and file remotes are allowed while the egress broker is armed", args[0])
		}
		return fmt.Errorf("gitenv: refusing %s: remote %q resolves to a transport that bypasses egress isolation; only http, https, and file remotes are allowed while the egress broker is armed", args[0], target)
	}
	return nil
}

// resolveRemoteURL returns the effective URL of the named remote,
// including url.*.insteadOf rewriting. It runs with the local-kind
// neutralized environment; the probe is read-only and short-lived.
func resolveRemoteURL(ctx context.Context, dir, name string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// codeql[go/command-injection]
	cmd := exec.CommandContext(cctx, "git", "--no-pager", "remote", "get-url", name)
	cmd.Dir = dir
	cmd.Env = buildEnv(KindLocal)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// looksLikeURL reports whether s is a literal remote URL rather than a
// remote name: an explicit scheme (http://, ssh://, file://) or scp-like
// syntax ([user@]host:path).
func looksLikeURL(s string) bool {
	return strings.Contains(s, "://") || isScpLikeURL(s)
}

// isUnbrokeredTransport reports whether a remote URL uses a transport
// the egress broker cannot broker. Only HTTP/HTTPS are brokered; SSH
// (ssh:// and scp-like forms) and the bare git:// protocol would
// sidestep policy.
func isUnbrokeredTransport(rawURL string) bool {
	lower := strings.ToLower(rawURL)
	if strings.HasPrefix(lower, "ssh://") || strings.HasPrefix(lower, "git://") {
		return true
	}
	return isScpLikeURL(rawURL)
}

// isScpLikeURL reports whether s is a scp-like git URL
// ([user@]host:path). Windows drive-letter paths (C:\...) and URLs with
// an explicit scheme are excluded.
func isScpLikeURL(s string) bool {
	if strings.Contains(s, "://") {
		return false
	}
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return false
	}
	if strings.Contains(s[:i], "/") {
		return false
	}
	if i == 1 && isASCIILetter(s[0]) {
		return false
	}
	return true
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// --- run helpers -----------------------------------------------------

// noPager is prepended to every invocation: it covers core.pager and
// every pager.<cmd> sink in one shot.
const noPager = "--no-pager"

// diffFlagsFor returns the display-filter flags that must be forced on
// diff/log/show. diff and show accept --no-ext-diff and --no-textconv;
// git log gained them in v2.52, so older gits would fail closed on
// unknown options — gate them on the host git version.
func diffFlagsFor(sub string) []string {
	switch sub {
	case "diff", "show":
		return []string{"--no-ext-diff", "--no-textconv"}
	case "log":
		if supportsNoTextconv() {
			return []string{"--no-ext-diff", "--no-textconv"}
		}
		return nil
	}
	return nil
}

var (
	textconvOnce sync.Once
	textconvOK   bool
)

// supportsNoTextconv reports whether the host git accepts
// --no-ext-diff/--no-textconv on log (v2.52+). Textconv drivers are
// additionally neutralized via empty-value overrides, which genuinely
// unset them.
func supportsNoTextconv() bool {
	textconvOnce.Do(func() {
		cmd := exec.Command("git", "version")
		cmd.Env = probeEnv()
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return
		}
		textconvOK = versionAtLeast(out.String(), 2, 52)
	})
	return textconvOK
}

func versionAtLeast(v string, major, minor int) bool {
	i := strings.IndexByte(v, ' ')
	if i >= 0 {
		v = v[i+1:]
	}
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) < 2 {
		return false
	}
	var a, b int
	if _, err := fmt.Sscanf(parts[0], "%d", &a); err != nil {
		return false
	}
	// Patch components can carry suffixes (e.g. "52.1"); Sscanf stops
	// at the dot and parses the leading number.
	if _, err := fmt.Sscanf(parts[1], "%d", &b); err != nil {
		return false
	}
	return a > major || (a == major && b >= minor)
}

// drivers enumerates the repository's effective filter drivers,
// including definitions reached via include.path/includeIf/config.worktree.
// A failed enumeration is reported as an error so callers can fail
// closed: proceeding without the blanking overrides would let a hostile
// filter.<driver>.clean spawn code during the command.
//
// There is deliberately no cache. Driver lists are served only to the
// next git command's blanking overrides, and a cached list is stale the
// moment the repository gains a driver — macOS CI (global git-lfs
// config making enumeration non-empty) caught exactly this: a benign
// seed commit cached ["lfs"], and the hostile add a second later was
// blanked for lfs only. One uncached `git config --includes --list`
// per filter-capable command is the cost of correctness.
func drivers(ctx context.Context, dir string) ([]string, error) {
	// argv is fixed ("git config --includes --list"); only cmd.Dir is
	// parameterized, and callers pass workspace-bounded roots (validated
	// upstream via filepathext.IsInside). Neutralized env excludes
	// user-reachable config channels.
	// codeql[go/command-injection]
	cmd := exec.CommandContext(ctx, "git", "config", "--includes", "--list")
	cmd.Dir = dir
	cmd.Env = buildEnv(KindLocal)
	var out bytes.Buffer
	cmd.Stdout = &out
	var ds []string
	if err := cmd.Run(); err != nil {
		slog.Warn("gitenv: filter driver enumeration failed; filter-capable git invocations will be refused",
			"dir", dir, "error", err)
		return nil, err
	}
	for _, line := range strings.Split(out.String(), "\n") {
		key, _, _ := strings.Cut(line, "=")
		if !strings.HasPrefix(key, "filter.") {
			continue
		}
		segs := strings.Split(key, ".")
		if len(segs) != 3 {
			continue
		}
		switch segs[2] {
		case "clean", "smudge", "process", "textconv":
			if !contains(ds, segs[1]) {
				ds = append(ds, segs[1])
			}
		}
	}
	// Contradiction check: a root .gitattributes that defines a filter
	// cannot coexist with an empty enumeration. Some platform gits have
	// been observed to report an empty config listing where the
	// repository clearly carries filter definitions; fail closed rather
	// than run the command blind.
	if len(ds) == 0 && attributesDefineFilter(dir) {
		err := fmt.Errorf("config listing returned no filter drivers but .gitattributes defines one")
		slog.Warn("gitenv: filter driver enumeration contradicted by .gitattributes; refusing",
			"dir", dir)
		return nil, err
	}
	return ds, nil
}

// attributesDefineFilter reports whether the repository's root
// .gitattributes defines any filter attribute.
func attributesDefineFilter(dir string) bool {
	// The filename is fixed; dir is the workspace root handed down by
	// callers that bound it with filepathext.IsInside.
	// codeql[go/path-injection]
	b, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	if err != nil {
		return false
	}
	return bytes.Contains(b, []byte("filter="))
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Run executes git host-side with the neutralized environment. The
// command must be a validated, argv-style invocation (no shell).
// Display-filter sinks (external diff, textconv) are force-disabled on
// diff/log/show, and repo-defined clean/smudge/process filter drivers
// are blanked via environment overrides so .gitattributes cannot spawn
// code or rewrite content on add/commit/diff/log/show/checkout/status/rm.
// maxOutput caps captured bytes per stream; 0 means unbounded.
func Run(ctx context.Context, dir string, timeout time.Duration, maxOutput int, args ...string) (string, int, error) {
	if len(args) == 0 {
		return "", 0, fmt.Errorf("gitenv: no git subcommand")
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	kind := KindLocal
	switch args[0] {
	case "fetch", "pull", "push", "ls-remote":
		kind = KindNetwork
	}
	if kind == KindNetwork {
		if err := checkRemoteTransportUnderEgress(ctx, dir, args); err != nil {
			return "", 0, err
		}
	}
	// Display-filter flags go directly after the subcommand: anything
	// appended after a `--` pathspec separator would be parsed as a
	// path, not a flag.
	argv := make([]string, 0, len(args)+3)
	argv = append(argv, noPager)
	// Pre-compute filter overrides when the subcommand can execute or
	// apply display/apply filters. textconv is included because an
	// empty-value override genuinely unsets it and older gits lack the
	// --no-textconv flag on log.
	var filterOverrides [][2]string
	switch args[0] {
	case "add", "commit", "diff", "log", "show", "checkout", "status", "rm":
		drivers, derr := drivers(ctx, dir)
		if derr != nil {
			return "", 0, fmt.Errorf("gitenv: refusing %s: filter driver enumeration failed: %w", args[0], derr)
		}
		for _, d := range drivers {
			for _, stage := range []string{"clean", "smudge", "process", "textconv"} {
				filterOverrides = append(filterOverrides,
					[2]string{"filter." + d + "." + stage, ""})
			}
		}
	}
	// Filter overrides are applied as `git -c` command-line options, not
	// GIT_CONFIG_* environment variables: gits exist (observed on macOS
	// CI) that silently ignore empty-value GIT_CONFIG_VALUE overrides for
	// filter.* keys while honoring them for ordinary keys. Command-line
	// -c has universal precedence and version support, so the blanking
	// cannot be platform-defeated.
	if len(filterOverrides) > 0 {
		argv = argv[:1]
		for _, o := range filterOverrides {
			argv = append(argv, "-c", o[0]+"="+o[1])
		}
		argv = append(argv, args[0])
		argv = append(argv, diffFlagsFor(args[0])...)
	} else {
		argv = append(argv, args[0])
		argv = append(argv, diffFlagsFor(args[0])...)
	}
	argv = append(argv, args[1:]...)

	// The diagnostic names the git binary version and the exact argv so
	// a failing hostile-sink test can be attributed to either the argv
	// construction or the platform git. Active only while filter
	// blanking is in effect.
	if len(filterOverrides) > 0 {
		verOut := "unknown"
		vctx, vcancel := context.WithTimeout(ctx, 5*time.Second)
		// codeql[go/command-injection]
		ver, err := exec.CommandContext(vctx, "git", "--version").Output()
		vcancel()
		if err == nil {
			verOut = strings.TrimSpace(string(ver))
		}
		slog.Info("gitenv: filter-blanked invocation", "argv", argv, "dir", dir, "git_version", verOut)
	}

	// codeql[go/command-injection]
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Dir = dir
	cmd.Env = buildEnv(kind, filterOverrides...)
	var stdout, stderr cappedBuffer
	if maxOutput > 0 {
		stdout.Limit = maxOutput
		stderr.Limit = maxOutput
	}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.Overflow || stderr.Overflow {
		return "", 0, fmt.Errorf("git %s produced output exceeding %d bytes; refusing to buffer", args[0], maxOutput)
	}
	out := stdout.Buf.String()
	if stderr.Buf.Len() > 0 {
		if out != "" {
			out += "\n"
		}
		out += stderr.Buf.String()
	}
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return out, code, err
		}
	}
	return out, code, nil
}

// cappedBuffer accumulates writes up to Limit bytes and records whether
// the limit was exceeded. It never retains data past the limit.
type cappedBuffer struct {
	Buf      bytes.Buffer
	Limit    int
	Overflow bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if w.Overflow {
		return len(p), nil
	}
	if w.Limit > 0 && w.Buf.Len()+len(p) > w.Limit {
		room := w.Limit - w.Buf.Len()
		if room > 0 {
			w.Buf.Write(p[:room])
		}
		w.Overflow = true
		return len(p), nil
	}
	return w.Buf.Write(p)
}
