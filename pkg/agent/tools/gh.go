package tools

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/gitenv"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/egress"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/security/externalcontent"
	"go.opentelemetry.io/otel/attribute"
)

// GhToolName is the stable tool name used for permission requests and
// allowlists.
const GhToolName = "gh"

// The gh tool mediates GitHub operations host-side with the host's real
// credential, but the model is blind to secrets: the credential never
// appears in tool input or (redacted) output, and every call is pinned to
// the workspace repository via a host-injected --repo. Everything outside
// the strict subcommand/flag allowlists below is unreachable.

type GhParams struct {
	Subcommand string   `json:"subcommand" description:"The gh subcommand to run, e.g. 'pr view', 'pr create', 'issue comment' (subcommand and sub-subcommand as one string)"`
	Args       []string `json:"args,omitempty" description:"Flags and positional arguments for the subcommand, each as a separate array entry. --repo is injected by the tool and cannot be supplied. Never repeat the subcommand in args: for pr view with comments pass args [\"123\", \"--comments\"] (or omit the number to target the current branch's PR)."`
	Repo       string   `json:"repo,omitempty" description:"Optional. Workspace-relative path to a child git repository whose GitHub repo to operate on (e.g. 'backend' or 'services/api'). Omit to use the workspace root repository. Only valid when multiple repos are allowed; each repo still requires its own origin approval."`
}

//go:embed gh.md
var ghDescriptionRaw []byte

type ghSpec struct {
	boolFlags  []string
	valueFlags []string
	// positional is true when the command may take a single numeric
	// identifier (PR/issue number or run/workflow/job ID).
	positional bool
	// tagPositional is true when the command may take a single release
	// tag as its positional argument (e.g. v1.2.3). Mutually exclusive
	// with positional.
	tagPositional bool
	tier          gitTier
	// apiPath, when set, marks the command as an API-backed operation:
	// it runs through `gh api` with the endpoint pinned to the
	// workspace repository via GH_REPO templating ({owner}/{repo}).
	// apiPath may contain {id}, substituted with the numeric
	// positional argument, and {comment_id} substituted from --comment-id.
	apiPath string
	// method is the HTTP method for API-backed commands. Defaults to GET.
	method string
}

var ghSpecs = map[string]ghSpec{
	"pr view": {
		boolFlags:  []string{"--comments"},
		valueFlags: []string{"--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
	},
	"pr list": {
		valueFlags: []string{"--state", "--limit", "--json", "--jq"},
		tier:       gitTierReadOnly,
	},
	"pr create": {
		boolFlags:  []string{"--draft", "--fill"},
		valueFlags: []string{"--title", "--body", "--base", "--label"},
		tier:       gitTierLocal,
	},
	"pr comment": {
		valueFlags: []string{"--body"},
		positional: true,
		tier:       gitTierLocal,
	},
	"pr checkout": {
		positional: true,
		tier:       gitTierGated,
	},
	"issue view": {
		boolFlags:  []string{"--comments"},
		valueFlags: []string{"--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
	},
	"issue list": {
		valueFlags: []string{"--state", "--limit", "--json", "--jq"},
		tier:       gitTierReadOnly,
	},
	"issue comment": {
		valueFlags: []string{"--body"},
		positional: true,
		tier:       gitTierLocal,
	},
	"release view": {
		valueFlags:    []string{"--json", "--jq"},
		tagPositional: true,
		tier:          gitTierReadOnly,
	},
	"release create": {
		boolFlags:     []string{"--draft", "--prerelease", "--latest", "--generate-notes"},
		valueFlags:    []string{"--title", "--notes", "--tag", "--target"},
		tagPositional: true,
		tier:          gitTierLocal,
	},
	"release edit": {
		boolFlags:     []string{"--draft", "--prerelease", "--latest"},
		valueFlags:    []string{"--title", "--notes", "--tag"},
		tagPositional: true,
		tier:          gitTierLocal,
	},
	"release delete": {
		boolFlags:     []string{"--cleanup-tag", "--yes"},
		tagPositional: true,
		tier:          gitTierGated,
	},
	"pr checks": {
		valueFlags: []string{"--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
	},
	"run list": {
		valueFlags: []string{"--workflow", "--branch", "--status", "--event", "--limit", "--json", "--jq"},
		tier:       gitTierReadOnly,
	},
	"run view": {
		boolFlags:  []string{"--log", "--log-failed"},
		valueFlags: []string{"--job", "--attempt", "--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
	},
	"workflow list": {
		valueFlags: []string{"--limit", "--json", "--jq"},
		tier:       gitTierReadOnly,
	},
	"workflow view": {
		boolFlags:  []string{"--yaml"},
		valueFlags: []string{"--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
	},
	"code-scanning list": {
		valueFlags: []string{"--state", "--per-page"},
		tier:       gitTierReadOnly,
		apiPath:    "repos/{owner}/{repo}/code-scanning/alerts",
	},
	"code-scanning dismiss": {
		valueFlags: []string{"--reason", "--comment"},
		positional: true,
		tier:       gitTierLocal,
		apiPath:    "repos/{owner}/{repo}/code-scanning/alerts/{id}",
	},
	"pr review-comments": {
		valueFlags: []string{"--json", "--jq"},
		positional: true,
		tier:       gitTierReadOnly,
		apiPath:    "repos/{owner}/{repo}/pulls/{id}/comments",
		method:     "GET",
	},
	"pr review-reply": {
		valueFlags: []string{"--comment-id", "--body"},
		positional: true,
		tier:       gitTierLocal,
		apiPath:    "repos/{owner}/{repo}/pulls/{id}/comments/{comment_id}/replies",
		method:     "POST",
	},
}

// ghNumberRe matches numeric identifiers: PR/issue numbers and the
// longer run/workflow/job IDs (which reach 11+ digits and grow).
var ghNumberRe = regexp.MustCompile(`^[0-9]{1,19}$`)

// ghReleaseTagRe matches release tags: alphanumerics plus the tag-safe
// punctuation git allows, bounded so a runaway value cannot flood argv.
// Slashes are permitted (v/1.2 style tags); whitespace and shell
// metacharacters are not, since argv is passed without a shell.
var ghReleaseTagRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// ghNeutralizedEnv returns the environment for every gh invocation: the
// fully neutralized git environment (gh invokes git internally, e.g. for
// pr checkout) plus non-interactive hardening so gh never spawns a pager,
// editor, or browser and never blocks on a prompt. Host values for the
// interactive-behavior variables are stripped first so ours always win.
// When a token override is configured (tools.gh.token_env names an
// environment variable), its value is injected as GH_TOKEN and both
// GH_TOKEN and GITHUB_TOKEN are stripped from the host environment, so
// the override unambiguously selects the credential. The token value is
// never logged.
func ghNeutralizedEnv(ghCfg config.ToolGh) []string {
	// KindNetwork pins the host credential helper chain rather than
	// blanking it: gh shells out to git for operations like
	// `gh pr checkout`, which contact remotes and rely on host
	// authentication (gh auth, Keychain, GCM). Repo-local helper
	// definitions still cannot override the pinned host chain.
	gitEnv := gitenv.Env(gitenv.KindNetwork)
	hostile := map[string]bool{
		"GH_PAGER": true, "GH_PROMPT_DISABLED": true, "GH_EDITOR": true,
		"GH_BROWSER": true, "GH_SPINNER_DISABLED": true, "NO_COLOR": true,
		// GH_REPO selects the repository for `gh api` endpoint
		// templating; the tool injects the pinned repo itself, so a
		// host value must never leak into (or redirect) an invocation.
		"GH_REPO": true,
	}
	override := ""
	if ghCfg.TokenEnv != "" {
		override = os.Getenv(ghCfg.TokenEnv)
		if override == "" {
			// The resolved value may itself be sensitive (token_env
			// supports $VAR templates), so log the config key, never
			// the value or the resolved variable name.
			slog.Warn("gh token env override configured but empty; falling back to host authentication",
				"config_key", "tools.gh.token_env")
		}
	}
	if override != "" {
		hostile["GH_TOKEN"] = true
		hostile["GITHUB_TOKEN"] = true
	}
	env := make([]string, 0, len(gitEnv)+8)
	for _, kv := range gitEnv {
		key, _, _ := strings.Cut(kv, "=")
		if hostile[key] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GH_PAGER=cat",
		"GH_PROMPT_DISABLED=1",
		"GH_EDITOR=false",
		"GH_BROWSER=false",
		"NO_COLOR=1",
		"GH_SPINNER_DISABLED=1",
	)
	if override != "" {
		env = append(env, "GH_TOKEN="+override)
	}
	return env
}

// ghWriteSecretGate scans the content arguments (--title/--body/--notes,
// and the API-backed dismissed_comment field) of gh write operations with
// the gitleaks ruleset and blocks the operation when a credential is
// detected. The error names the rule and finding count but never echoes
// the secret itself.
func ghWriteSecretGate(args []string, policy *Policy) error {
	d, err := policy.orDefault().detector()
	if err != nil {
		slog.Warn("Secret detector unavailable; skipping gh write gate", "error", err)
		return nil
	}
	contentFlag := map[string]bool{"--title": true, "--body": true, "--comment": true, "--notes": true}
	for i := 0; i+1 < len(args); i++ {
		// --comment carries dismissal text toward GitHub on API-backed
		// subcommands (converted to dismissed_comment before the call).
		if !contentFlag[args[i]] {
			continue
		}
		content := args[i+1]
		if content == "" {
			continue
		}
		findings := d.DetectString(egress.StripTokens(stripTokens(content)))
		if len(findings) == 0 {
			continue
		}
		f := findings[0]
		msg := fmt.Sprintf("Security violation: potential secret detected in %s content (rule %s", args[i], f.RuleID)
		if len(findings) > 1 {
			msg += fmt.Sprintf(", %d findings total", len(findings))
		}
		msg += "). The GitHub operation was blocked to keep the credential out of the transcript and GitHub."
		return errors.New(msg)
	}
	return nil
}

// ghExec runs gh host-side with the neutralized environment, pinned to
// dir. It returns combined output and the process exit code. extraEnv
// entries (e.g. the GH_REPO pin for API-backed operations) are appended
// after neutralization, so the tool's values always win.
func ghExec(ctx context.Context, dir string, timeout time.Duration, ghCfg config.ToolGh, extraEnv []string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	cmd.Env = ghNeutralizedEnv(ghCfg)
	cmd.Env = append(cmd.Env, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := stdout.String()
	if stderr.Len() > 0 {
		if out != "" {
			out += "\n"
		}
		out += stderr.String()
	}
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			err = nil
		}
	}
	return out, code, err
}

// githubRepoFromRemoteURL derives the owner/repo a GitHub credential may
// act on from the pinned origin remote URL. Non-github.com hosts (GHES)
// are rejected until GH_HOST handling exists; the tool fails closed.
func githubRepoFromRemoteURL(url string) (string, error) {
	url = strings.TrimSpace(url)
	// git@github.com:owner/repo.git
	if i := strings.Index(url, ":"); i >= 0 && strings.HasPrefix(url, "git@github.com:") {
		path := strings.TrimPrefix(url, "git@github.com:")
		return normalizeRepoPath(path)
	}
	// https://github.com/owner/repo.git or ssh://git@github.com/owner/repo.git
	for _, prefix := range []string{"https://github.com/", "ssh://git@github.com/"} {
		if strings.HasPrefix(url, prefix) {
			return normalizeRepoPath(strings.TrimPrefix(url, prefix))
		}
	}
	return "", fmt.Errorf("origin remote %q is not a github.com repository; the gh tool fails closed", url)
}

func normalizeRepoPath(path string) (string, error) {
	path = strings.TrimSuffix(path, ".git")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("cannot derive owner/repo from remote path %q", path)
	}
	if !ownerRepoSegmentRe.MatchString(parts[0]) || !ownerRepoSegmentRe.MatchString(parts[1]) {
		return "", fmt.Errorf("invalid owner/repo derived from remote: %q", path)
	}
	return parts[0] + "/" + parts[1], nil
}

var ownerRepoSegmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// ghAPIMethodFor maps an API-backed subcommand to its HTTP method.
// Uses the spec's method field when set; falls back to PATCH for
// dismissals and GET otherwise.
func ghAPIMethodFor(sub string) string {
	if spec, ok := ghSpecs[sub]; ok && spec.method != "" {
		return spec.method
	}
	if sub == "code-scanning dismiss" {
		return "PATCH"
	}
	return "GET"
}

// ghDismissalReasons maps the tool's slug-style --reason values to the
// API's display-string reason values.
var ghDismissalReasons = map[string]string{
	"false-positive": "false positive",
	"won't-fix":      "won't fix",
	"used-in-tests":  "used in tests",
	"mitigated":      "mitigated",
}

// ghAPIEndpoint renders the pinned endpoint for an API-backed
// subcommand, substituting the numeric positional for {id} and
// --comment-id value for {comment_id}.
func ghAPIEndpoint(sub, apiPath, positional string, argvTail []string) (string, error) {
	if !strings.Contains(apiPath, "{id}") && !strings.Contains(apiPath, "{comment_id}") {
		return apiPath, nil
	}
	if strings.Contains(apiPath, "{id}") && positional == "" {
		return "", gitBoundaryErrorf("%s requires the numeric PR ID as its positional argument", sub)
	}
	result := apiPath
	if strings.Contains(result, "{id}") {
		result = strings.ReplaceAll(result, "{id}", positional)
	}
	if strings.Contains(result, "{comment_id}") {
		commentID := ""
		for i := 0; i+1 < len(argvTail); i++ {
			if argvTail[i] == "--comment-id" {
				commentID = argvTail[i+1]
				break
			}
		}
		if commentID == "" {
			return "", gitBoundaryErrorf("%s requires --comment-id (the numeric review comment ID to reply to)", sub)
		}
		if !ghNumberRe.MatchString(commentID) {
			return "", gitBoundaryErrorf("--comment-id must be a numeric identifier")
		}
		result = strings.ReplaceAll(result, "{comment_id}", commentID)
	}
	return result, nil
}

// ghAPIFields converts validated flag arguments of an API-backed
// subcommand into `gh api` fields. Dismissals carry the GitHub-defined
// dismissal fields; lists pass their filters as query parameters;
// review-replies carry the body as a form field.
func ghAPIFields(sub string, argvTail []string) []string {
	fieldFor := map[string]map[string]string{
		"code-scanning dismiss": {
			// The API reason values are display strings, not slugs.
			"--reason":  "dismissed_reason",
			"--comment": "dismissed_comment",
		},
		"code-scanning list": {
			"--state":    "state",
			"--per-page": "per_page",
		},
		"pr review-reply": {
			"--body": "body",
		},
	}[sub]
	var fields []string
	if sub == "code-scanning dismiss" {
		// The update-alert endpoint requires `state` alongside the
		// dismissal metadata; the tool only ever dismisses.
		fields = append(fields, "-f", "state=dismissed")
	}
	for i := 0; i+1 < len(argvTail); i++ {
		name, ok := fieldFor[argvTail[i]]
		if !ok {
			continue
		}
		value := argvTail[i+1]
		if name == "dismissed_reason" {
			value = ghDismissalReasons[value]
		}
		fields = append(fields, "-f", name+"="+value)
		i++
	}
	return fields
}

// validateGhInvocation validates subcommand and args against the strict
// allowlist and returns the argv tail (without the injected --repo).
func validateGhInvocation(sub string, args []string) (argv []string, tier gitTier, err error) {
	spec, ok := ghSpecs[sub]
	if !ok {
		allowed := make([]string, 0, len(ghSpecs))
		for name := range ghSpecs {
			allowed = append(allowed, name)
		}
		slices.Sort(allowed)
		return nil, 0, fmt.Errorf("subcommand %q is not allowed; allowed subcommands: %s", sub, strings.Join(allowed, ", "))
	}
	boolFlags := make(map[string]bool, len(spec.boolFlags))
	for _, f := range spec.boolFlags {
		boolFlags[f] = true
	}
	valueFlags := make(map[string]bool, len(spec.valueFlags))
	for _, f := range spec.valueFlags {
		valueFlags[f] = true
	}

	argv = nil
	seenPositional := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			switch {
			case boolFlags[a]:
				argv = append(argv, a)
			case valueFlags[a]:
				if i+1 >= len(args) {
					return nil, 0, fmt.Errorf("flag %q requires a value", a)
				}
				if a == "--jq" {
					if err := validateGhJqExpr(args[i+1]); err != nil {
						return nil, 0, err
					}
				}
				argv = append(argv, a, args[i+1])
				i++
			default:
				return nil, 0, fmt.Errorf("flag %q is not allowed for %s", a, sub)
			}
			continue
		}
		// Positional argument: at most one numeric identifier or,
		// for release commands, one release tag.
		if (!spec.positional && !spec.tagPositional) || seenPositional {
			return nil, 0, gitBoundaryErrorf("%s does not accept positional arguments", sub)
		}
		if spec.tagPositional {
			if !ghReleaseTagRe.MatchString(a) {
				return nil, 0, fmt.Errorf("positional argument %q must be a release tag (e.g. v1.2.3)", a)
			}
		} else if !ghNumberRe.MatchString(a) {
			return nil, 0, fmt.Errorf("positional argument %q must be a numeric identifier (PR/issue/run/workflow ID)", a)
		}
		argv = append(argv, a)
		seenPositional = true
	}
	// API-backed commands carry extra semantic rules: dismissal state
	// changes must name a valid reason and carry a substantive comment,
	// so a dismissed alert always has an audit trail.
	if spec.apiPath != "" {
		var reason, comment string
		for i := 0; i+1 < len(argv); i++ {
			switch argv[i] {
			case "--reason":
				reason = argv[i+1]
				if _, ok := ghDismissalReasons[reason]; !ok {
					return nil, 0, fmt.Errorf("--reason must be false-positive, won't-fix, used-in-tests, or mitigated")
				}
			case "--comment":
				comment = argv[i+1]
				if len(comment) < 20 {
					return nil, 0, fmt.Errorf("--comment must carry a substantive dismissal reason (at least 20 characters)")
				}
			case "--state":
				if argv[i+1] != "open" && argv[i+1] != "closed" && argv[i+1] != "all" {
					return nil, 0, fmt.Errorf("--state must be open, closed, or all")
				}
			case "--per-page":
				if !ghNumberRe.MatchString(argv[i+1]) {
					return nil, 0, fmt.Errorf("--per-page must be a number")
				}
			}
		}
		if sub == "code-scanning dismiss" {
			if reason == "" || comment == "" {
				return nil, 0, fmt.Errorf("code-scanning dismiss requires both --reason and --comment (dismissals must carry an audit trail)")
			}
			if !seenPositional {
				return nil, 0, fmt.Errorf("code-scanning dismiss requires the numeric alert ID as its positional argument")
			}
		}
		if sub == "pr review-reply" {
			var commentID, body string
			for i := 0; i+1 < len(argv); i++ {
				switch argv[i] {
				case "--comment-id":
					commentID = argv[i+1]
				case "--body":
					body = argv[i+1]
				}
			}
			if commentID == "" {
				return nil, 0, fmt.Errorf("pr review-reply requires --comment-id (the numeric review comment ID to reply to)")
			}
			if !ghNumberRe.MatchString(commentID) {
				return nil, 0, fmt.Errorf("--comment-id must be a numeric identifier")
			}
			if body == "" {
				return nil, 0, fmt.Errorf("pr review-reply requires --body (the reply text)")
			}
			if !seenPositional {
				return nil, 0, fmt.Errorf("pr review-reply requires the numeric PR number as its positional argument")
			}
		}
	}
	return argv, spec.tier, nil
}

// validateGhJqExpr bounds a --jq expression to what gh itself evaluates:
// a pure data filter. It rejects any attempt to reach host files or the
// shell (file loading, literal file contents, and shell metacharacters),
// so the mediated tool never becomes a path to host data or execution.
func validateGhJqExpr(expr string) error {
	for _, unsafe := range []string{"$", ";", "`"} {
		if strings.Contains(expr, unsafe) {
			return fmt.Errorf("--jq expression must be a pure gh filter (no %q: file loading and shell metacharacters are rejected)", unsafe)
		}
	}
	// The gh process holds the GitHub credential in its environment;
	// the jq `env` builtin would surface it to the model. Rejecting
	// env as a word also rejects `.env` field references, an accepted
	// cost for keeping the credential unreachable.
	if ghJqEnvRe.MatchString(expr) {
		return fmt.Errorf("--jq expression must not reference env: the gh process holds the GitHub credential in its environment")
	}
	return nil
}

var ghJqEnvRe = regexp.MustCompile(`\benv\b`)

// ghChecksTable reports whether out is a `gh pr checks` results table.
// gh exits 1 when any check on the PR fails or is pending; that is a
// diagnostic result, not a tool failure. Rendering it as an error
// response makes a valid check report look like the tool itself
// failed, which confuses both the user and the model. Genuine gh
// failures (unknown PR, auth, API errors) print a message instead of a
// table and keep the error framing.
func ghChecksTable(sub, out string) bool {
	if sub != "pr checks" {
		return false
	}
	for _, status := range []string{"\tpass\t", "\tfail\t", "\tpending\t", "\tskipping\t", "\tneutral\t"} {
		if strings.Contains(out, status) {
			return true
		}
	}
	return false
}

// ghOutputForModel renders gh output for the model: secret redaction,
// control-token defanging, and an untrusted-content boundary. gh output
// carries arbitrary user-authored text (PR bodies, issue comments), so it
// is always wrapped.
func ghOutputForModel(out, source string, policy *Policy) string {
	out = redactSensitiveOutputForCommand(out, source, policy)
	out = redactSecretsForTool(out, "", GhToolName, policy)
	out = DefangSpecialTokens(out)
	// Truncate the payload before wrapping so the closing boundary marker
	// is always preserved; the wrap (open + close markers) is added after.
	if len(out) > MaxOutputLength {
		out = out[:MaxOutputLength] + "\n... output truncated ..."
	}
	return externalcontent.Wrap(out, source)
}

// ghWorkspaceRepo resolves the pinned github.com owner/repo for the
// workspace and the origin URL it was derived from, failing closed on
// uninitialized workspaces, missing origin remotes, unapproved pins, and
// non-github.com remotes.
func ghWorkspaceRepo(ctx context.Context, dir, pinned string, approve func(url string) (bool, error)) (repo, origin string, err error) {
	if !IsGitRepo(dir) {
		return "", "", gitBoundaryErrorf("workspace is not a git repository; the gh tool is unavailable until one is initialized")
	}
	newPin, err := pinOriginRemote(ctx, dir, pinned, approve)
	if err != nil {
		return "", "", err
	}
	repo, err = githubRepoFromRemoteURL(newPin)
	if err != nil {
		return "", "", err
	}
	return repo, newPin, nil
}

func NewGhTool(permissions permission.Service, workingDir string, ghCfg config.ToolGh, policy *Policy, pins *OriginPinStore, readOnly bool, allowMultiple bool) fantasy.AgentTool {
	// Sub-agent instances are clamped to the read-only tier, mirroring
	// NewGitTool: views and CI inspection are useful for delegated
	// research, while comments, PR creation, and dismissals are writes
	// that must stay with the primary agent.
	ghDescription := string(ghDescriptionRaw)
	if readOnly {
		ghDescription += "\n\nWhen running as a sub-agent, only read-only subcommands are available (pr view, pr list, pr checks, issue view, issue list, release view, run list, run view, workflow list, workflow view, code-scanning list, pr review-comments); writes (pr create, pr comment, pr checkout, issue comment, code-scanning dismiss, pr review-reply) are rejected."
	}
	absWorkingDir, err := filepath.Abs(workingDir)
	if err != nil {
		absWorkingDir = workingDir
	}
	// Origin pins are stored per repository directory in the shared
	// OriginPinStore (pins), keyed by absolute path. The workspace root is
	// seeded here for backward compatibility; child repos targeted via the
	// repo parameter are seeded lazily on first use. Every gh call resolves
	// its --repo from the pin of the targeted repo; any later origin
	// transition still requires explicit user approval.
	if _, ok := pins.get(absWorkingDir); !ok {
		if url, ok := seedPinnedOrigin(context.Background(), absWorkingDir); ok {
			pins.set(absWorkingDir, url)
		}
	}
	return fantasy.NewAgentTool(
		GhToolName,
		string(ghDescription),
		func(ctx context.Context, params GhParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ctx, span := otel.StartSpan(ctx, "execute_tool "+GhToolName)
			defer span.End()
			span.SetAttributes(
				attribute.String("gen_ai.tool.name", GhToolName),
				attribute.String("gen_ai.tool.call.id", call.ID),
				attribute.String("gen_ai.tool.call.arguments", RedactTraceArg(call.Input)),
			)

			argvTail, tier, err := validateGhInvocation(params.Subcommand, dropRepeatedSubcommand(params.Subcommand, params.Args))
			if err != nil {
				return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
			}
			if readOnly && tier > gitTierReadOnly {
				return fantasy.NewTextErrorResponse(gitSteerError(fmt.Errorf(
					"sub-agent gh access is read-only: %q performs a write or checkout. Read-only subcommands available to sub-agents: pr view, pr list, pr checks, issue view, issue list, release view, run list, run view, workflow list, workflow view, code-scanning list",
					params.Subcommand,
				)).Error()), nil
			}

			// Resolve the target repository. Normalize the selector once
			// (whitespace-only counts as unset) so this guard agrees with
			// resolveRepoTarget's own trimming. An empty repo uses the
			// workspace root; a non-empty repo must be a child git
			// repository and requires multiple-repo support enabled.
			repoSelector := strings.TrimSpace(params.Repo)
			if repoSelector != "" && !allowMultiple {
				return fantasy.NewTextErrorResponse(gitSteerError(fmt.Errorf(
					"targeting child repositories is disabled; set tools.git.allow_multiple_repos to true to use the repo parameter",
				)).Error()), nil
			}
			repoDir, resolveErr := resolveRepoTarget(absWorkingDir, repoSelector)
			if resolveErr != nil {
				return fantasy.NewTextErrorResponse(gitSteerError(resolveErr).Error()), nil
			}

			// Symmetric secret gate: block writes whose title or body
			// carries a credential before anything reaches GitHub.
			if err := ghWriteSecretGate(argvTail, policy); err != nil {
				return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
			}

			// Fail closed: the target repo must be an initialized
			// repository with an approved origin pin.
			currentPin, hasPin := pins.get(repoDir)
			if !hasPin {
				if url, ok := seedPinnedOrigin(ctx, repoDir); ok {
					pins.set(repoDir, url)
					currentPin = url
				}
			}
			repo, newPin, err := ghWorkspaceRepo(ctx, repoDir, currentPin, func(url string) (bool, error) {
				sessionID := GetSessionFromContext(ctx)
				if sessionID == "" {
					return false, fmt.Errorf("session ID is required for pinning the repository remote")
				}
				return permissions.BypassShortcuts(ctx, permission.CreatePermissionRequest{
					SessionID:   sessionID,
					Path:        repoDir,
					ToolCallID:  call.ID,
					ToolName:    GhToolName,
					Action:      "pin",
					Description: fmt.Sprintf("Pin repository remote origin to %s", url),
					Params:      GhParams(params),
				})
			})
			if err != nil {
				if errors.Is(err, errOriginPinDenied) {
					return NewPermissionDeniedResponse(), nil
				}
				// In multi-repo mode, when the workspace root is not
				// itself a repository, surface any discovered child
				// repos so the caller can target one via repo.
				if allowMultiple && params.Repo == "" && !IsGitRepo(absWorkingDir) {
					if repos := discoverChildRepos(absWorkingDir); len(repos) > 0 {
						err = fmt.Errorf("%w; or target a child repo via the repo parameter (discovered: %s)", err, strings.Join(repos, ", "))
					}
				}
				return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
			}
			if newPin != currentPin {
				pins.set(repoDir, newPin)
				span.SetAttributes(attribute.String("phosphor.gh.origin_pin", newPin))
			}

			// API-backed subcommands run through `gh api` with the
			// endpoint templated against the pinned repository via
			// GH_REPO (gh api does not accept --repo). Flag values
			// become API fields: dismissal metadata for dismissals,
			// query parameters for lists.
			var extraEnv []string
			argv := append([]string{}, strings.Fields(params.Subcommand)...)
			if spec := ghSpecs[params.Subcommand]; spec.apiPath != "" {
				positional := ""
				for _, a := range argvTail {
					if !strings.HasPrefix(a, "-") {
						positional = a
						break
					}
				}
				endpoint, err := ghAPIEndpoint(params.Subcommand, spec.apiPath, positional, argvTail)
				if err != nil {
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
				argv = []string{"api", "-X", ghAPIMethodFor(params.Subcommand), endpoint}
				argv = append(argv, ghAPIFields(params.Subcommand, argvTail)...)
				extraEnv = []string{"GH_REPO=" + repo}
			} else {
				argv = append(argv, "--repo", repo)
				argv = append(argv, argvTail...)
			}
			span.SetAttributes(
				attribute.String("phosphor.gh.subcommand", params.Subcommand),
				attribute.String("phosphor.gh.repo", repo),
				attribute.Int("phosphor.gh.tier", int(tier)),
			)

			slog.Info("GitHub tool invocation",
				"subcommand", params.Subcommand,
				"repo", repo,
				"tier", tier,
			)

			if tier != gitTierReadOnly {
				sessionID := GetSessionFromContext(ctx)
				if sessionID == "" {
					return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for executing gh commands")
				}
				req := permission.CreatePermissionRequest{
					SessionID:   sessionID,
					Path:        repoDir,
					ToolCallID:  call.ID,
					ToolName:    GhToolName,
					Action:      "execute",
					Description: fmt.Sprintf("Run gh %s (repo %s)", strings.Join(argv, " "), repo),
					Params:      GhParams(params),
				}
				var granted bool
				if tier == gitTierGated {
					granted, err = permissions.BypassShortcuts(ctx, req)
				} else {
					granted, err = permissions.Request(ctx, req)
				}
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !granted {
					return NewPermissionDeniedResponse(), nil
				}
			}

			timeout := 60 * time.Second
			if params.Subcommand == "pr checkout" {
				timeout = 5 * time.Minute
			}
			out, code, err := ghExec(ctx, repoDir, timeout, ghCfg, extraEnv, argv...)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("failed to run gh: %w", err)
			}
			source := fmt.Sprintf("gh %s (repo %s)", params.Subcommand, repo)
			out = ghOutputForModel(out, source, policy)
			if code != 0 && !ghChecksTable(params.Subcommand, out) {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("gh %s exited with code %d:\n%s", params.Subcommand, code, out)), nil
			}
			if strings.TrimSpace(out) == "" {
				return fantasy.NewTextResponse("no output"), nil
			}
			return fantasy.NewTextResponse(out), nil
		},
	)
}
