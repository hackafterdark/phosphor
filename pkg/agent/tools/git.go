package tools

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/hackafterdark/phosphor/internal/gitenv"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/egress"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	gl "github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// GitToolName is the stable tool name used for permission requests and
// allowlists.
const GitToolName = "git"

// The git tool mediates git host-side, pinned to the repository that
// contains the workspace, with hostile repo-local git config neutralized on
// every invocation (GitSpawn class: core.fsmonitor/core.hooksPath/
// core.editor/core.pager and friends can execute arbitrary shell code
// during otherwise-innocent commands). The model supplies structured argv
// only; no shell is involved, so the attack surface is bounded by the
// subcommand and flag allowlists below.

type GitParams struct {
	Subcommand string   `json:"subcommand" description:"The git subcommand to run (e.g. status, add, commit, push)"`
	Args       []string `json:"args,omitempty" description:"Flags and positional arguments for the subcommand, each as a separate array entry. No shell syntax is accepted. Never repeat the subcommand in args: for status with short output pass args [--short] only."`
	Repo       string   `json:"repo,omitempty" description:"Optional. Workspace-relative path to a child git repository to operate on (e.g. 'backend' or 'services/api'). Omit to use the workspace root repository. Only valid when multiple repos are allowed; each repo still requires its own origin approval for remote operations."`
}

//go:embed git.md
var gitDescriptionRaw []byte

// gitTier classifies how a validated invocation must be approved.
type gitTier int

const (
	// gitTierReadOnly runs without a permission prompt.
	gitTierReadOnly gitTier = iota
	// gitTierLocal follows the normal permission policy (auto-approved by
	// yolo mode, allowlists, and session caches).
	gitTierLocal
	// gitTierGated always prompts via BypassShortcuts: yolo mode,
	// allowlists, and hook pre-approvals cannot grant it, and headless
	// runs are denied rather than prompted.
	gitTierGated
)

// gitArgKind describes how positional arguments are validated for a
// subcommand.
type gitArgKind int

const (
	gitArgNone      gitArgKind = iota
	gitArgRev                  // revisions only
	gitArgRevPath              // revisions; file paths only after a literal "--"
	gitArgPath                 // file paths only (tool inserts "--")
	gitArgRemoteRef            // pinned literal "origin" then refspecs
	gitArgStash                // custom: stash list/pop/apply sub-actions
	gitArgBranchOps            // custom: listing/create/copy/delete/rename sub-actions
	gitArgTagOps               // custom: listing or one delete sub-action
	gitArgCheckout             // custom: -b <branch>, <branch>, or -- <paths>
	gitArgSwitch               // custom: <branch> (gated) or -c <branch> (local)
	gitArgInit                 // custom: greenfield workspace initialization
)

type gitSpec struct {
	boolFlags  []string
	valueFlags []string
	kind       gitArgKind
	tier       gitTier
}

var gitSpecs = map[string]gitSpec{
	"status": {
		boolFlags: []string{"-s", "-u", "-b", "--short", "--porcelain", "--branch", "--ignored"},
		kind:      gitArgNone,
		tier:      gitTierReadOnly,
	},
	"log": {
		boolFlags: []string{"--oneline", "--graph", "--stat", "--name-status", "--name-only", "-p", "-u", "--decorate",
			"--no-patch", "--no-decorate", "--no-merges", "--merges", "--abbrev-commit", "--no-color", "--reverse", "--first-parent"},
		valueFlags: []string{"-n", "--max-count", "--since", "--until", "--author", "--grep", "-S", "-G", "--format", "--pretty", "--date"},
		kind:       gitArgRevPath,
		tier:       gitTierReadOnly,
	},
	"diff": {
		boolFlags: []string{"--stat", "--name-status", "--name-only", "-p", "-u", "--cached", "--staged", "--word-diff", "--no-color",
			"--summary", "--shortstat", "--dirstat", "--find-renames", "--patch"},
		valueFlags: []string{"-S", "-G"},
		kind:       gitArgRevPath,
		tier:       gitTierReadOnly,
	},
	"blame": {
		boolFlags:  []string{"-l", "--porcelain"},
		valueFlags: []string{"-L"},
		kind:       gitArgRevPath,
		tier:       gitTierReadOnly,
	},
	"ls-files": {
		boolFlags: []string{"--cached", "--modified", "--others", "--deleted", "--unmerged", "--stage", "--error-unmatch", "--directory", "--deduplicate"},
		kind:      gitArgRevPath,
		tier:      gitTierReadOnly,
	},
	"ls-tree": {
		boolFlags: []string{"-r", "-t", "--name-only", "--full-tree", "-l"},
		kind:      gitArgRevPath,
		tier:      gitTierReadOnly,
	},
	"shortlog": {
		boolFlags:  []string{"-s", "-n", "-e", "--numbered", "--no-merges"},
		valueFlags: []string{"-w"},
		kind:       gitArgRevPath,
		tier:       gitTierReadOnly,
	},
	"show": {
		boolFlags: []string{"--stat", "--name-status", "--name-only", "--no-color"},
		kind:      gitArgRev,
		tier:      gitTierReadOnly,
	},
	"branch": {
		kind: gitArgBranchOps,
		tier: gitTierReadOnly,
	},
	"remote": {
		boolFlags: []string{"-v"},
		kind:      gitArgNone,
		tier:      gitTierReadOnly,
	},
	"tag": {
		kind: gitArgTagOps,
		tier: gitTierReadOnly,
	},
	"rev-parse": {
		boolFlags: []string{"--short", "--is-inside-work-tree", "--verify", "--quiet", "--show-toplevel"},
		kind:      gitArgRev,
		tier:      gitTierReadOnly,
	},
	"add": {
		boolFlags: []string{"-u", "-A", "-f", "-n"},
		kind:      gitArgPath,
		tier:      gitTierLocal,
	},
	"rm": {
		boolFlags: []string{"--cached", "-r", "--recursive", "-q", "--quiet", "-f", "--force"},
		kind:      gitArgPath,
		tier:      gitTierLocal,
	},
	"commit": {
		boolFlags:  []string{"-a"},
		valueFlags: []string{"-m", "--message"},
		kind:       gitArgPath,
		tier:       gitTierLocal,
	},
	"restore": {
		boolFlags:  []string{"--staged", "-W", "--worktree", "--progress"},
		valueFlags: []string{"-s", "-w", "--source"},
		kind:       gitArgPath,
		tier:       gitTierGated,
	},
	"stash": {
		kind: gitArgStash,
		tier: gitTierLocal,
	},
	"checkout": {
		kind: gitArgCheckout,
		tier: gitTierLocal,
	},
	"switch": {
		kind: gitArgSwitch,
		tier: gitTierLocal,
	},
	"init": {
		valueFlags: []string{"-b", "--initial-branch"},
		kind:       gitArgInit,
		tier:       gitTierLocal,
	},
	"fetch": {
		boolFlags: []string{"--prune", "--tags", "--dry-run"},
		kind:      gitArgRemoteRef,
		tier:      gitTierLocal,
	},
	"push": {
		boolFlags: []string{"--dry-run", "-u", "--set-upstream"},
		kind:      gitArgRemoteRef,
		tier:      gitTierLocal,
	},
	"pull": {
		boolFlags: []string{"--rebase", "--ff-only", "--no-rebase"},
		kind:      gitArgRemoteRef,
		tier:      gitTierGated,
	},
	"merge": {
		boolFlags:  []string{"--no-ff", "--no-edit", "--ff", "--abort", "--continue", "--skip"},
		valueFlags: []string{"-m", "--message"},
		kind:       gitArgRev,
		tier:       gitTierGated,
	},
	"rebase": {
		boolFlags: []string{"--abort", "--continue", "--skip"},
		kind:      gitArgRev,
		tier:      gitTierGated,
	},
	"reset": {
		boolFlags: []string{"--hard", "--soft", "--mixed", "--keep"},
		kind:      gitArgRev,
		tier:      gitTierGated,
	},
	"clean": {
		boolFlags: []string{"-n", "-f", "-d", "-q"},
		kind:      gitArgPath,
		tier:      gitTierGated,
	},
}

var gitBranchNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)

// gitCountShorthandRe matches the `-<number>` count shorthand accepted by
// `git log` (e.g. `-5` for the last five commits), a model-frequent form
// that must not be mistaken for an unallowlisted flag.
var gitCountShorthandRe = regexp.MustCompile(`^-[0-9]{1,6}$`)

// gitMaxOutputBytes bounds the bytes captured from a single git subprocess
// for both stdout and stderr. Git commands run host-side and can emit
// arbitrarily large patches (e.g. `git log -p` across a large push range);
// capture is capped so no invocation can consume unbounded memory. Overflow
// fails closed rather than buffering past the cap.
const gitMaxOutputBytes = 8 << 20 // 8 MiB

// gitExec runs git host-side with the shared neutralized environment
// (internal/gitenv), pinned to dir. It returns combined output and the
// process exit code.
func gitExec(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, int, error) {
	out, code, err := gitenv.Run(ctx, dir, timeout, gitMaxOutputBytes, args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return out, exitErr.ExitCode(), nil
		}
	}
	return out, code, err
}

// IsGitRepo reports whether dir is inside a git work tree. Used at
// coordinator construction to decide whether to register the git tool.
func IsGitRepo(dir string) bool {
	out, code, err := gitExec(context.Background(), dir, 5*time.Second, "rev-parse", "--is-inside-work-tree")
	return err == nil && code == 0 && strings.TrimSpace(out) == "true"
}

// validateGitInvocation turns model-supplied subcommand+args into a
// validated argv (including the leading subcommand) and the required
// approval tier. Anything outside the strict allowlists is denied.
// dropRepeatedSubcommand strips a leading subcommand echo from args
// (e.g. subcommand "status" with args ["status", "--short"]). The schema
// forbids repeating the subcommand, but models occasionally echo it; the
// echoed tokens can never be valid arguments where they appear, so
// stripping them cannot change the intended invocation. The mediated
// tool normalizes instead of rejecting, while the raw git/gh bash
// classifier keeps the strict validator behavior.
func dropRepeatedSubcommand(sub string, args []string) []string {
	for _, tok := range strings.Fields(sub) {
		if len(args) == 0 || args[0] != tok {
			return args
		}
		args = args[1:]
	}
	return args
}

func validateGitInvocation(sub string, args []string, workingDir string) (argv []string, tier gitTier, err error) {
	spec, ok := gitSpecs[sub]
	if !ok {
		allowed := make([]string, 0, len(gitSpecs))
		for name := range gitSpecs {
			allowed = append(allowed, name)
		}
		slices.Sort(allowed)
		return nil, 0, fmt.Errorf("subcommand %q is not allowed; allowed subcommands: %s", sub, strings.Join(allowed, ", "))
	}

	switch spec.kind {
	case gitArgStash:
		return validateStashArgs(sub, args)
	case gitArgBranchOps:
		return validateBranchArgs(sub, args)
	case gitArgTagOps:
		return validateTagArgs(sub, args)
	case gitArgCheckout:
		return validateCheckoutArgs(sub, args, workingDir)
	case gitArgSwitch:
		return validateSwitchArgs(sub, args)
	}

	boolFlags := make(map[string]bool, len(spec.boolFlags))
	for _, f := range spec.boolFlags {
		boolFlags[f] = true
	}
	valueFlags := make(map[string]bool, len(spec.valueFlags))
	for _, f := range spec.valueFlags {
		valueFlags[f] = true
	}

	argv = []string{sub}
	var pathArgs []string
	seenDashDash := false
	pastDashDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" && spec.kind == gitArgRevPath {
			if seenDashDash {
				return nil, 0, errors.New("only one `--` separator is allowed")
			}
			seenDashDash = true
			pastDashDash = true
			argv = append(argv, a)
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			// `--flag=value` is the same value flag in a different
			// spelling; validate and pass it through as a single argv
			// entry so the model's frequent form is not rejected.
			if name, _, ok := strings.Cut(a, "="); ok && valueFlags[name] {
				argv = append(argv, a)
				continue
			}
			// `-n10` is the attached-value spelling of a short value
			// flag; same pass-through logic, single argv entry.
			if len(a) > 2 && valueFlags[a[:2]] {
				argv = append(argv, a)
				continue
			}
			// `git log -5` is shorthand for `-n 5`; only rev-listing
			// commands accept it.
			if gitCountShorthandRe.MatchString(a) && (sub == "log" || sub == "shortlog") {
				argv = append(argv, a)
				continue
			}
			switch {
			case boolFlags[a]:
				argv = append(argv, a)
			case valueFlags[a]:
				if i+1 >= len(args) {
					return nil, 0, fmt.Errorf("flag %q requires a value", a)
				}
				if strings.HasPrefix(a, "--") {
					// Normalize separated long-form value flags to
					// attached form (--flag=value) so the value is
					// unambiguously bound to the flag.
					argv = append(argv, a+"="+args[i+1])
				} else {
					argv = append(argv, a, args[i+1])
				}
				i++
			default:
				return nil, 0, fmt.Errorf("flag %q is not allowed for %s", a, sub)
			}
			continue
		}
		// Positional argument.
		switch spec.kind {
		case gitArgNone, gitArgInit:
			return nil, 0, gitBoundaryErrorf("%s does not accept positional arguments (the tool is pinned to the workspace root)", sub)
		case gitArgRev:
			if err := validateGitRev(a); err != nil {
				return nil, 0, err
			}
			argv = append(argv, a)
		case gitArgRevPath:
			if pastDashDash {
				if err := validateGitPath(workingDir, a); err != nil {
					return nil, 0, err
				}
			} else {
				if err := validateGitRev(a); err != nil {
					return nil, 0, err
				}
			}
			argv = append(argv, a)
		case gitArgPath:
			if err := validateGitPath(workingDir, a); err != nil {
				return nil, 0, err
			}
			pathArgs = append(pathArgs, a)
		case gitArgRemoteRef:
			if err := validateGitRemoteArg(a); err != nil {
				return nil, 0, err
			}
			argv = append(argv, a)
		}
	}

	// Repo pinning: network subcommands operate on the workspace
	// repository's origin remote; the remote name defaults to origin when
	// omitted and is rejected when it is anything else.
	if spec.kind == gitArgRemoteRef {
		hasPositional := false
		refspecs := 0
		for _, a := range argv[1:] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if !hasPositional {
				if a != "origin" {
					return nil, 0, fmt.Errorf("remote %q is not allowed; only `origin` is pinned", a)
				}
				hasPositional = true
				continue
			}
			// Positional after the remote is a refspec (push) or remote
			// branch/ref (fetch, pull).
			if sub == "push" {
				refspecs++
			}
		}
		if !hasPositional {
			argv = append(argv, "origin")
		}
		// The push policy classifies a single destination; multiple
		// refspecs would let Git push additional refs the policy did not
		// classify (e.g. the default branch alongside a feature branch).
		// Reject them instead of under-classifying.
		if sub == "push" && refspecs > 1 {
			return nil, 0, errors.New("push accepts at most one refspec; the policy classifies a single destination")
		}
	}

	// Insert `--` before file paths so dash-prefixed filenames cannot be
	// parsed as flags.
	if len(pathArgs) > 0 {
		argv = append(argv, "--")
		argv = append(argv, pathArgs...)
	}

	tier = spec.tier
	return argv, tier, nil
}

func validateGitRev(s string) error {
	if s == "" {
		return errors.New("empty argument")
	}
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("argument %q looks like a flag", s)
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "git@") {
		return fmt.Errorf("remote URLs are not allowed (repo is pinned to origin): %q", s)
	}
	return nil
}

// validateGitRemoteArg validates remote names and refspecs: repository
// pinning rejects force prefixes, remote-branch deletions, and anything
// that resolves to a URL or local filesystem path in remote position.
func validateGitRemoteArg(s string) error {
	if err := validateGitRev(s); err != nil {
		return err
	}
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, ":") ||
		strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") {
		return fmt.Errorf("force prefixes, deletions, and local paths are not allowed in remote position: %q", s)
	}
	// The push secret and workflow gates compose the resolved source ref
	// into rev ranges (`base..source`). Rev syntax that resolves indirectly
	// (@{u}, HEAD@{0}, ancestry paths, wildcards) could point the gate at
	// different content than the push transmits, so refspecs must be
	// plain refs. `git push` never uses these forms legitimately.
	for _, tok := range []string{"@{", "..", "^", "*", "?", "["} {
		if strings.Contains(s, tok) {
			return fmt.Errorf("rev expression %q is not allowed in remote position; use a plain branch name (e.g. \"main\") or a src:dst refspec (e.g. \"feature:topic\")", s)
		}
	}
	return nil
}

func validateGitPath(workingDir, p string) error {
	if p == "" {
		return errors.New("empty path")
	}
	if strings.HasPrefix(p, "-") {
		return fmt.Errorf("path %q looks like a flag", p)
	}
	// Git pathspec magic (`:(top)...`, `:(glob)...`, `:!exclude`) is
	// resolved by git against the repository root, which can escape the
	// workspace boundary the lexical check below enforces. Reject the
	// magic prefix so mediated add/commit/clean/rm stay inside it.
	if strings.HasPrefix(p, ":") {
		return fmt.Errorf("path %q uses git pathspec magic; leading ':' is not allowed (use plain relative paths like \"file.txt\" or \"dir/\")", p)
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workingDir, p)
	}
	abs = filepath.Clean(abs)
	if !filepathext.IsInside(abs, workingDir) {
		return fmt.Errorf("Security violation: path %s is outside workspace", p)
	}
	return nil
}

func validateGitBranch(s string) error {
	if !gitBranchNameRe.MatchString(s) || strings.Contains(s, "..") || strings.Contains(s, "@{") {
		return fmt.Errorf("invalid branch or tag name: %q", s)
	}
	return nil
}

// validateBranchArgs classifies `git branch` invocations by sub-action:
// listing is read-only; deletion (-d) and creation/copy (bare name,
// -c) are local; rename/move (-m) is gated because renaming the branch
// the session is built on invalidates prior context. Force variants
// (-D, -M, -C) can discard unmerged commits and are rejected outright.
func validateBranchArgs(sub string, args []string) (argv []string, tier gitTier, err error) {
	argv = []string{sub}
	if len(args) == 0 {
		return argv, gitTierReadOnly, nil
	}
	switch args[0] {
	case "-d":
		if len(args) != 2 {
			return nil, 0, errors.New("branch -d requires exactly one branch name")
		}
		if err := validateGitBranch(args[1]); err != nil {
			return nil, 0, err
		}
		return append(argv, args[0], args[1]), gitTierLocal, nil
	case "-c", "-m":
		if len(args) != 3 {
			return nil, 0, fmt.Errorf("branch %s requires exactly old and new branch names", args[0])
		}
		for _, a := range args[1:3] {
			if err := validateGitBranch(a); err != nil {
				return nil, 0, err
			}
		}
		tier = gitTierLocal
		if args[0] == "-m" {
			tier = gitTierGated
		}
		return append(argv, args[0], args[1], args[2]), tier, nil
	case "-D", "-M", "-C":
		return nil, 0, fmt.Errorf("branch %s can discard unmerged commits; it is not allowed (use %s)", args[0], map[string]string{"-D": "-d", "-M": "-m", "-C": "-c"}[args[0]])
	}
	// Listing flags stay read-only; the moment a branch name appears
	// the invocation is creation and upgrades to local. After an
	// explicit list flag (`-l`/`--list`), trailing names are patterns
	// to filter the listing, so they stay read-only too.
	listingFlags := map[string]bool{"-a": true, "-r": true, "-v": true, "-l": true, "--list": true, "--show-current": true}
	explicitList := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case listingFlags[a]:
			if a == "-l" || a == "--list" {
				explicitList = true
			}
		case a == "--merged" || a == "--no-merged":
			if i+1 >= len(args) {
				return nil, 0, fmt.Errorf("flag %q requires a value", a)
			}
			// The merged filter takes any commit expression
			// (HEAD~1, base..head), not only a branch name, so it
			// validates as a revision; the mutation paths keep the
			// stricter branch-name check.
			if err := validateGitRev(args[i+1]); err != nil {
				return nil, 0, err
			}
			if strings.Contains(args[i+1], "@{") {
				return nil, 0, fmt.Errorf("rev expression %q is not allowed here; use a plain branch name or a simple ancestor expression", args[i+1])
			}
			i++
		case strings.HasPrefix(a, "-"):
			return nil, 0, fmt.Errorf("flag %q is not allowed for %s", a, sub)
		default:
			if err := validateGitBranch(a); err != nil {
				return nil, 0, err
			}
			if explicitList {
				// `branch --list <pattern>`: a listing filter, not a
				// branch to create.
				continue
			}
			// Git accepts options after a positional name, so a
			// trailing flag (e.g. `branch topic -D`) would smuggle
			// a force variant past the leading-arg classifier.
			// Reject any flag that follows the branch name.
			for _, extra := range args[i+1:] {
				if strings.HasPrefix(extra, `-`) {
					return nil, 0, fmt.Errorf(`flag %q is not allowed for %s`, extra, sub)
				}
			}
			argv = append(argv, args...)
			return argv, gitTierLocal, nil
		}
	}
	argv = append(argv, args...)
	return argv, gitTierReadOnly, nil
}

// validateTagArgs classifies `git tag` invocations: listing stays
// read-only; -d deletion is local (tags are lightweight references);
// signed/tag creation (-s, -a, -m, -u) and tag deletion -D are rejected
// so signing semantics cannot be smuggled through the flag path.
func validateTagArgs(sub string, args []string) (argv []string, tier gitTier, err error) {
	argv = []string{sub}
	if len(args) == 0 {
		return argv, gitTierReadOnly, nil
	}
	switch args[0] {
	case "-d":
		if len(args) != 2 {
			return nil, 0, errors.New("tag -d requires exactly one tag name")
		}
		if err := validateGitBranch(args[1]); err != nil {
			return nil, 0, err
		}
		return append(argv, args[0], args[1]), gitTierLocal, nil
	case "-D", "-s", "-a", "-m", "-u", "-F", "-f":
		return nil, 0, fmt.Errorf("tag %s is not allowed (signed/force tag operations are rejected)", args[0])
	}
	// Listing mode: -l/--list, optionally with --sort and patterns.
	if isTagListArgs(args) {
		return validateTagListArgs(sub, args)
	}
	if len(args) > 1 {
		return nil, 0, errors.New("tag creation accepts exactly one tag name")
	}
	if err := validateGitBranch(args[0]); err != nil {
		return nil, 0, err
	}
	argv = append(argv, args...)
	return argv, gitTierLocal, nil
}

// isTagListArgs reports whether the args request listing mode (-l,
// --list, or a --sort option) rather than creation. Listing is
// display-only and never mutates.
func isTagListArgs(args []string) bool {
	for _, a := range args {
		if a == "-l" || a == "--list" || a == "--sort" || strings.HasPrefix(a, "--sort=") {
			return true
		}
	}
	return false
}

// validateTagListArgs validates listing-mode args: -l/--list pass
// through, --sort takes a sort key (separate or =-attached), and any
// other token is a listing pattern validated as a tag name.
func validateTagListArgs(sub string, args []string) (argv []string, tier gitTier, err error) {
	argv = []string{sub}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-l" || a == "--list":
			argv = append(argv, a)
		case a == "--sort":
			if i+1 >= len(args) {
				return nil, 0, errors.New(`flag "--sort" requires a value`)
			}
			if err := validateTagSortKey(args[i+1]); err != nil {
				return nil, 0, err
			}
			argv = append(argv, a, args[i+1])
			i++
		case strings.HasPrefix(a, "--sort="):
			if err := validateTagSortKey(strings.TrimPrefix(a, "--sort=")); err != nil {
				return nil, 0, err
			}
			argv = append(argv, a)
		default:
			if err := validateGitBranch(a); err != nil {
				return nil, 0, err
			}
			argv = append(argv, a)
		}
	}
	return argv, gitTierReadOnly, nil
}

// gitTagSortKeyRe bounds the tag --sort key: letters, digits, and the
// punctuation git's sort syntax uses (':' for options, '-' for descending,
// '.' in key names). Display-only; bounded to reject runaway values.
var gitTagSortKeyRe = regexp.MustCompile(`^[A-Za-z0-9:.-]{1,64}$`)

func validateTagSortKey(s string) error {
	if !gitTagSortKeyRe.MatchString(s) {
		return fmt.Errorf("invalid tag sort key %q (allowed: letters, digits, ':', '-', '.')", s)
	}
	return nil
}

// validateSwitchArgs mirrors checkout's tiering for the modern switch
// surface: `switch <branch>` is a gated worktree change, while
// `switch -c <branch>` creates locally. Detached/positional extras and
// all other flags are rejected.
func validateSwitchArgs(sub string, args []string) (argv []string, tier gitTier, err error) {
	argv = []string{sub}
	if len(args) == 0 {
		return nil, 0, errors.New("switch requires a branch name")
	}
	if args[0] == "-c" {
		if len(args) != 2 {
			return nil, 0, errors.New("switch -c accepts exactly one branch name")
		}
		if err := validateGitBranch(args[1]); err != nil {
			return nil, 0, err
		}
		return append(argv, args[0], args[1]), gitTierLocal, nil
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return nil, 0, fmt.Errorf("switch accepts exactly one branch name (or -c <branch>)")
	}
	if err := validateGitBranch(args[0]); err != nil {
		return nil, 0, err
	}
	return append(argv, args[0]), gitTierGated, nil
}

func validateStashArgs(sub string, args []string) (argv []string, tier gitTier, err error) {
	// git stash defaults to push (local tier). list is read-only;
	// pop/apply are local. drop/clear are not allowed.
	argv = []string{sub}
	if len(args) == 0 {
		return argv, gitTierLocal, nil
	}
	if strings.HasPrefix(args[0], "-") {
		return nil, 0, fmt.Errorf("flags are not allowed for %s", sub)
	}
	switch args[0] {
	case "list":
		return append(argv, args[0]), gitTierReadOnly, nil
	case "pop", "apply":
		// Selector support (stash@{N}) is outside the allowlist; dropping a
		// trailing selector would silently operate on the newest stash.
		if len(args) > 1 {
			return nil, 0, fmt.Errorf("%s %s accepts no additional arguments (stash selectors are not supported)", sub, args[0])
		}
		return append(argv, args[0]), gitTierLocal, nil
	default:
		return nil, 0, fmt.Errorf("%s %q is not allowed (only list, pop, apply)", sub, args[0])
	}
}

func validateCheckoutArgs(sub string, args []string, workingDir string) (argv []string, tier gitTier, err error) {
	// checkout -b <branch> creates and switches (local tier).
	// checkout <branch> switches (gated: can clobber the working tree).
	// checkout -- <paths> restores paths (gated: destructive).
	argv = []string{sub}
	var sawB bool
	var branch string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-b":
			sawB = true
			argv = append(argv, a)
		case a == "--":
			if sawB {
				return nil, 0, errors.New("checkout -b does not accept file paths")
			}
			var paths []string
			for _, p := range args[i+1:] {
				if err := validateGitPath(workingDir, p); err != nil {
					return nil, 0, err
				}
				paths = append(paths, p)
			}
			argv = append(argv, "--")
			argv = append(argv, paths...)
			return argv, gitTierGated, nil
		case strings.HasPrefix(a, "-"):
			return nil, 0, fmt.Errorf("flag %q is not allowed for %s", a, sub)
		default:
			if sawB {
				if branch != "" {
					return nil, 0, errors.New("checkout -b accepts exactly one branch name")
				}
				if err := validateGitBranch(a); err != nil {
					return nil, 0, err
				}
				branch = a
				argv = append(argv, a)
				continue
			}
			// Bare checkout <branch>: branch switch, gated. Only a single
			// branch argument is allowed; trailing arguments (e.g. a path
			// form) must go through the explicit "-- <paths>" form.
			if branch != "" {
				return nil, 0, errors.New("bare checkout accepts exactly one branch name")
			}
			if err := validateGitBranch(a); err != nil {
				return nil, 0, err
			}
			branch = a
			argv = append(argv, a)
		}
	}
	if sawB {
		if branch == "" {
			return nil, 0, errors.New("checkout -b requires a branch name")
		}
		return argv, gitTierLocal, nil
	}
	return argv, gitTierGated, nil
}

// defaultBranch resolves the repository's default branch from
// refs/remotes/origin/HEAD; "" when it cannot be determined.
func defaultBranch(ctx context.Context, dir string) string {
	out, code, err := gitExec(ctx, dir, 10*time.Second, "symbolic-ref", "refs/remotes/origin/HEAD")
	if err != nil || code != 0 {
		return ""
	}
	ref := strings.TrimSpace(out)
	// Strip the remote-tracking prefix, preserving slash-separated branch
	// names (e.g. refs/remotes/origin/feature/x -> feature/x).
	const prefix = "refs/remotes/origin/"
	if strings.HasPrefix(ref, prefix) {
		return ref[len(prefix):]
	}
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ""
}

// gitPushGateTier decides whether a validated push stays on its
// validated tier or must escalate to the always-prompt gated tier.
// Default-branch pushes and workflow-touching pushes are always gated;
// feature-branch pushes stay unattended (YOLO/headless) only under the
// "feature_branches" push policy.
func gitPushGateTier(validated gitTier, branch, def string, touchesWorkflows bool, pushPolicy string) bool {
	// Unknown default branch: cannot certify the target is non-default, so
	// gate rather than risk an unattended push to the remote default.
	if def == "" || branch == def || touchesWorkflows {
		return true
	}
	return pushPolicy != config.GitPushPolicyFeatureBranches
}

// canonicalBranchRef normalizes a push destination to its short branch
// name so fully qualified and short spellings of the same destination
// follow the same policy path (refs/heads/feat/x == feat/x).
func canonicalBranchRef(name string) string {
	return strings.TrimPrefix(name, "refs/heads/")
}

// pushTargetBranch derives the branch a push operation would update.
func pushTargetBranch(ctx context.Context, dir string, argv []string) (string, error) {
	// argv: <subcommand> [origin] [refspec...]; positional tail after the
	// remote decides the target.
	var pos []string
	for _, a := range argv[1:] {
		if strings.HasPrefix(a, "-") || a == "origin" {
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) > 0 {
		target := pos[len(pos)-1]
		if _, remote, ok := strings.Cut(target, ":"); ok {
			return canonicalBranchRef(remote), nil
		}
		return canonicalBranchRef(target), nil
	}
	// No refspec: the current branch decides.
	out, code, err := gitExec(ctx, dir, 10*time.Second, "symbolic-ref", "--short", "HEAD")
	if err != nil || code != 0 {
		return "", errors.New("detached HEAD: push requires an explicit branch or refspec")
	}
	return strings.TrimSpace(out), nil
}

// pushSourceRef returns the ref whose commits a push would transmit. For a
// `src:dst` refspec it is `src`; for `HEAD:...` or a bare branch it is the
// local branch (HEAD) being pushed. The secret and workflow gates scan this
// ref so the content that actually leaves the repository is always checked,
// even when the source differs from the checked-out branch.
func pushSourceRef(ctx context.Context, dir string, argv []string) (string, error) {
	var pos []string
	for _, a := range argv[1:] {
		if strings.HasPrefix(a, "-") || a == "origin" {
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) > 0 {
		spec := pos[len(pos)-1]
		if src, _, ok := strings.Cut(spec, ":"); ok {
			if src == "" || src == "HEAD" {
				return "HEAD", nil
			}
			return src, nil
		}
		// Bare `git push origin <branch>` transmits the local <branch>.
		return spec, nil
	}
	// No refspec: the current branch decides.
	out, code, err := gitExec(ctx, dir, 10*time.Second, "symbolic-ref", "--short", "HEAD")
	if err != nil || code != 0 {
		return "", errors.New("detached HEAD: push requires an explicit branch or refspec")
	}
	return strings.TrimSpace(out), nil
}

// pushTouchesWorkflows reports whether commits destined for the remote
// include changes under .github/workflows/ (CI-secrets lateral movement).
// It compares the actual push source ref against the base so a divergent
// source branch cannot slip a workflow change past the gate.
func pushTouchesWorkflows(ctx context.Context, dir, source, def string) bool {
	if def == "" {
		return false
	}
	base := "origin/" + def
	if _, code, err := gitExec(ctx, dir, 10*time.Second, "rev-parse", "--verify", "--quiet", base); err != nil || code != 0 {
		base = def
		if _, code, err := gitExec(ctx, dir, 10*time.Second, "rev-parse", "--verify", "--quiet", base); err != nil || code != 0 {
			// Fail closed: the base ref cannot be resolved, so the diff
			// cannot attest the push is workflow-free. Treat it as
			// workflow-touching and require explicit approval.
			slog.Warn("Default branch base ref not resolvable; treating push as workflow-touching", "def", def)
			return true
		}
	}
	out, code, err := gitExec(ctx, dir, 10*time.Second, "diff", "--name-only", base+"..."+source, "--", ".github/workflows")
	if err != nil || code != 0 {
		slog.Warn("Unable to verify workflow changes for push; requiring explicit approval", "error", err)
		return true
	}
	return strings.TrimSpace(out) != ""
}

// gitSecretGate scans outgoing content (staged diff for commits, outgoing
// commit diffs for pushes) with the gitleaks ruleset and blocks the
// operation when a credential is detected. The error names the rule and
// file but never echoes the secret itself, so a blocked commit cannot
// leak the credential into the transcript.
func gitSecretGate(ctx context.Context, dir string, policy *Policy, args ...string) error {
	diff, code, err := gitExec(ctx, dir, 30*time.Second, args...)
	if err != nil || code != 0 {
		// Fail closed: an incomplete scan cannot attest that the diff is
		// clean, so the commit/push is blocked until the scan can run.
		slog.Warn("Unable to scan outgoing diff for secrets; blocking operation", "error", err)
		return fmt.Errorf("secret scan failed (%v); blocking the operation to keep credentials out of git history", err)
	}
	if diff == "" {
		return nil
	}
	d, err := policy.orDefault().detector()
	if err != nil {
		// Fail closed: without a detector the gate cannot attest clean.
		slog.Warn("Secret detector unavailable; blocking commit/push", "error", err)
		return fmt.Errorf("secret detector unavailable (%v); blocking the operation to keep credentials out of git history", err)
	}
	// Scan only added lines, attributed per file. Feeding the raw diff
	// to gitleaks false-positives on commit metadata (40-char hex SHAs,
	// diff/index headers), so commit and diff headers are stripped and
	// only '+' lines are scanned. The per-file scan also makes every
	// finding attributable to the file that introduced it.
	findings := detectDiffSecrets(d, diff)
	if len(findings) == 0 {
		return nil
	}
	f := findings[0]
	msg := fmt.Sprintf("Security violation: potential secret detected (rule %s", f.RuleID)
	if f.file != "" {
		msg += fmt.Sprintf(", file %s", f.file)
	}
	if len(findings) > 1 {
		msg += fmt.Sprintf(", %d findings total", len(findings))
	}
	msg += "). The operation was blocked to keep the credential out of git history."
	return errors.New(msg)
}

// diffSecret bundles a gitleaks finding with the file whose diff it
// came from.
type diffSecret struct {
	report.Finding
	file string
}

// detectDiffSecrets scans added lines of a unified diff, file by file.
// Commit headers (`commit <sha>`), index/diff headers, hunk headers, and
// deletion/context lines are skipped; '+' lines are scanned with the
// leading '+' removed so the detector sees the content as it would exist
// in the file. The secret values themselves are never surfaced.
func detectDiffSecrets(d *gl.Detector, diff string) []diffSecret {
	var out []diffSecret
	file := ""
	var added []string
	flush := func() {
		if len(added) == 0 {
			return
		}
		// Scan regardless of whether the file header parsed: added content
		// must never escape the secret gate. A mis-parsed header (quoted or
		// space-containing path) only degrades attribution, not detection.
		for _, f := range d.DetectString(egress.StripTokens(stripTokens(strings.Join(added, "\n")))) {
			out = append(out, diffSecret{Finding: f, file: file})
		}
		added = nil
	}
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			flush()
			_, b, ok := strings.Cut(l, " b/")
			if ok {
				file = b
			} else {
				file = ""
			}
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++"):
			added = append(added, strings.TrimPrefix(l, "+"))
		case strings.HasPrefix(l, "commit "),
			strings.HasPrefix(l, "index "),
			strings.HasPrefix(l, "--- "),
			strings.HasPrefix(l, "+++ "),
			strings.HasPrefix(l, "@@"),
			strings.HasPrefix(l, " "),
			strings.HasPrefix(l, "-"):
			// Commit/diff metadata and non-added lines: never scanned.
		}
	}
	flush()
	return out
}

// gitTraceTrailer returns the Phosphor-Trace trailer for the current
// context. It is empty unless OTel is actively configured (a no-op tracer
// yields an invalid, unsampled span context) and the trace is sampled.
func gitTraceTrailer(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() || !sc.IsSampled() {
		return ""
	}
	return "Phosphor-Trace: " + sc.TraceID().String()
}

// appendCommitTrailer appends the trailer to the last -m/--message value
// of a commit argv. Co-authored-by attribution is handled elsewhere and
// must not be duplicated here.
func appendCommitTrailer(argv []string, trailer string) []string {
	if trailer == "" {
		return argv
	}
	for i := len(argv) - 1; i >= 0; i-- {
		if argv[i] == "-m" || argv[i] == "--message" {
			if i+1 < len(argv) {
				argv[i+1] = argv[i+1] + "\n\n" + trailer
			}
			return argv
		}
	}
	return argv
}

// gitUnsupportedSteer explains, in the tool error itself, that the
// operation is outside the mediated tool's allowlist. Without this
// steering the model's default reaction is to retry the same command
// through bash; the steer turns that into an explicit, explained
// escalation request instead.
const gitUnsupportedSteer = " This operation is unsupported by the mediated tool; if the user needs it, explain why and request escalated bash (sandbox=\"escalate\") rather than retrying silently."

// gitPolicySteer makes clear that a security-policy rejection is final:
// escalating the same command through bash would bypass the guardrail
// that just fired, so it must not be attempted.
const gitPolicySteer = " Blocked by security policy. Do NOT retry this command via bash or escalation; resolve the issue or inform the user."

// gitBoundarySteer makes clear that a workspace-pin rejection is final:
// the mediated tool runs pinned to the workspace repository, so the
// agent must not try to reproduce the operation elsewhere (e.g. by
// staging a scratch repository in a temp directory).
const gitBoundarySteer = " The mediated tool is pinned to the workspace repository and cannot run this elsewhere; do not attempt the operation in a scratch directory or via escalated bash. Explain the limitation to the user instead."

// errGitBoundary marks a denial caused by the mediated tool's workspace
// pin; gitSteerError steers those denials away from escalation retries.
var errGitBoundary = errors.New("workspace pin boundary")

// gitBoundaryErrorf builds a workspace-pin denial carrying the boundary
// marker.
func gitBoundaryErrorf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errGitBoundary, fmt.Sprintf(format, a...))
}

// gitSteerError annotates a mediated-tool rejection with the steering
// text matching its kind: unsupported operations get the escalation
// steer, security violations and workspace-pin denials get the
// no-retry steer.
func gitSteerError(err error) error {
	msg := err.Error()
	if strings.HasPrefix(msg, "Security violation:") {
		return errors.New(msg + gitPolicySteer)
	}
	if errors.Is(err, errGitBoundary) {
		// The marker itself never reaches the model; only the denial text
		// and the boundary steer do.
		return errors.New(strings.TrimPrefix(msg, errGitBoundary.Error()+": ") + gitBoundarySteer)
	}
	return errors.New(msg + gitUnsupportedSteer)
}

// hasHead reports whether the repository has any commits.
func hasHead(ctx context.Context, dir string) bool {
	_, code, err := gitExec(ctx, dir, 10*time.Second, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil && code == 0
}

// refExists reports whether a git revision reference resolves.
func refExists(ctx context.Context, dir, ref string) bool {
	_, code, err := gitExec(ctx, dir, 10*time.Second, "rev-parse", "--verify", "--quiet", ref)
	return err == nil && code == 0
}

// OriginPinStore persists the approved repository origin pin across tool
// instances for a workspace. The git/gh tools are rebuilt on model/config
// updates; without persistence, a rebuild would re-seed the pin from the
// (possibly changed) current origin and silently trust it. The store holds
// the value the tool last approved or seeded, so a later instance starts
// from the approved pin and re-approves any change to it.
type OriginPinStore struct {
	mu    sync.Mutex
	byDir map[string]string
}

// NewOriginPinStore returns an empty pin store for use across git/gh tool
// instances of the same workspace set.
func NewOriginPinStore() *OriginPinStore {
	return &OriginPinStore{byDir: make(map[string]string)}
}

// get returns the persisted pin for dir, if any.
func (s *OriginPinStore) get(dir string) (string, bool) {
	if s == nil {
		return ``, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.byDir[dir]
	return v, ok
}

// set records the approved/seeded pin for dir.
func (s *OriginPinStore) set(dir, url string) {
	if s == nil || url == `` {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byDir[dir] = url
}

func NewGitTool(permissions permission.Service, workingDir string, gitCfg config.ToolGit, policy *Policy, pins *OriginPinStore, readOnly bool) fantasy.AgentTool {
	// Sub-agent instances are clamped to the read-only tier: code
	// archaeology (log/diff/blame/show) is exactly what delegated search
	// and bug-hunting tasks need, while the sub-agent read-only invariant
	// keeps unattended sessions free to mutate repository state. The
	// clamp rejects any invocation whose validated tier exceeds
	// gitTierReadOnly, so argument-sensitive subcommands are judged on
	// their computed tier (e.g. `branch --list` is allowed,
	// `branch <name>` is not).
	gitDescription := string(gitDescriptionRaw)
	if readOnly {
		gitDescription += "\n\nWhen running as a sub-agent, only read-only subcommands are available (status, log, diff, blame, show, shortlog, ls-files, ls-tree, branch listing, remote, tag listing, rev-parse); local and gated operations (add, commit, checkout, stash, fetch, pull, push, merge, rebase, reset, clean, init) are rejected."
	}
	absWorkingDir, err := filepath.Abs(workingDir)
	if err != nil {
		absWorkingDir = workingDir
	}
	// Origin pins are stored per repository directory in the shared
	// OriginPinStore (pins), keyed by absolute path. The workspace root is
	// seeded here for backward compatibility; child repos targeted via the
	// repo parameter are seeded lazily on first use. A repository's existing
	// origin is seeded so routine operations never see a redundant pin
	// prompt, but any later origin transition (new URL after `git init`, or
	// a changed URL, e.g. after the agent edited .git/config) requires
	// explicit user approval before remote operations run — and that
	// approval survives a tool rebuild rather than being re-seeded from the
	// changed origin.
	allowMultiple := gitCfg.MultipleReposAllowed()
	if _, ok := pins.get(absWorkingDir); !ok {
		if url, ok := seedPinnedOrigin(context.Background(), absWorkingDir); ok {
			pins.set(absWorkingDir, url)
		}
	}
	pushPolicy := gitCfg.GitPushPolicy()
	return fantasy.NewAgentTool(
		GitToolName,
		gitDescription,
		func(ctx context.Context, params GitParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			ctx, span := otel.StartSpan(ctx, "execute_tool "+GitToolName)
			defer span.End()
			span.SetAttributes(
				attribute.String("gen_ai.tool.name", GitToolName),
				attribute.String("gen_ai.tool.call.id", call.ID),
				attribute.String("gen_ai.tool.call.arguments", RedactTraceArg(call.Input)),
			)

			// Resolve the target repository. Normalize the selector once
			// (whitespace-only counts as unset) so these guards agree with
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
			if params.Subcommand == "init" && repoSelector != "" {
				return fantasy.NewTextErrorResponse(gitSteerError(fmt.Errorf(
					"git init is only supported for the workspace root, not child repositories",
				)).Error()), nil
			}

			argv, tier, err := validateGitInvocation(params.Subcommand, dropRepeatedSubcommand(params.Subcommand, params.Args), repoDir)
			if err != nil {
				return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
			}
			if readOnly && tier > gitTierReadOnly {
				return fantasy.NewTextErrorResponse(gitSteerError(fmt.Errorf(
					"sub-agent git access is read-only: %q mutates repository state. Read-only subcommands available to sub-agents: status, log, diff, blame, show, shortlog, ls-files, ls-tree, branch listing, remote, tag listing, rev-parse",
					params.Subcommand,
				)).Error()), nil
			}

			// Greenfield workspaces may init; everything else requires
			// an existing repository, and remote operations require the
			// user-configured origin pin. Child repos targeted via the
			// repo parameter are already validated as repo roots by
			// resolveRepoTarget, so the workspace precondition only
			// applies when operating on the workspace root itself.
			if params.Repo == "" {
				if err := gitWorkspacePrecondition(ctx, absWorkingDir, params.Subcommand); err != nil {
					// In multi-repo mode, when the workspace root is not
					// itself a repository, surface any discovered child
					// repos so the caller can target one via repo.
					if allowMultiple && !IsGitRepo(absWorkingDir) {
						if repos := discoverChildRepos(absWorkingDir); len(repos) > 0 {
							err = fmt.Errorf("%w; or target a child repo via the repo parameter (discovered: %s)", err, strings.Join(repos, ", "))
						}
					}
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
			}

			// Origin pin gate: remote operations fail closed without an
			// origin remote, and any new or changed origin URL (the agent
			// can edit .git/config with its file tools) requires explicit
			// user approval before the command runs.
			if params.Subcommand == "push" || params.Subcommand == "pull" || params.Subcommand == "fetch" {
				currentPin, hasPin := pins.get(repoDir)
				if !hasPin {
					if url, ok := seedPinnedOrigin(ctx, repoDir); ok {
						pins.set(repoDir, url)
						currentPin = url
					}
				}
				newPin, err := pinOriginRemote(ctx, repoDir, currentPin, func(url string) (bool, error) {
					sessionID := GetSessionFromContext(ctx)
					if sessionID == "" {
						return false, fmt.Errorf("session ID is required for pinning the repository remote")
					}
					return permissions.BypassShortcuts(ctx, permission.CreatePermissionRequest{
						SessionID:   sessionID,
						Path:        repoDir,
						ToolCallID:  call.ID,
						ToolName:    GitToolName,
						Action:      "pin",
						Description: fmt.Sprintf("Pin repository remote origin to %s", url),
						Params:      GitParams(params),
					})
				})
				if err != nil {
					if errors.Is(err, errOriginPinDenied) {
						return NewPermissionDeniedResponse(), nil
					}
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
				if newPin != currentPin {
					pins.set(repoDir, newPin)
					span.SetAttributes(attribute.String("phosphor.git.origin_pin", newPin))
				}
			}

			// Commit secret gate: scan the content that would enter
			// history before the commit runs. Staged changes are always
			// scanned; -a and path commits additionally scan unstaged
			// tracked changes via the HEAD diff.
			if params.Subcommand == "commit" {
				gateArgs := []string{"diff", "--cached"}
				if commitIncludesUnstaged(params.Args) && hasHead(ctx, repoDir) {
					gateArgs = []string{"diff", "HEAD"}
				}
				if err := gitSecretGate(ctx, repoDir, policy, gateArgs...); err != nil {
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
			}

			// Push policy: force flags are unreachable (allowlist);
			// default-branch pushes and workflow-touching pushes are
			// gated even in yolo mode.
			var pushSource, pushSourceID string
			if params.Subcommand == "push" {
				branch, err := pushTargetBranch(ctx, repoDir, argv)
				if err != nil {
					return fantasy.NewTextErrorResponse(err.Error()), nil
				}
				source, err := pushSourceRef(ctx, repoDir, argv)
				if err != nil {
					return fantasy.NewTextErrorResponse(err.Error()), nil
				}
				// Pin the source to one commit ID. The gates scan exactly
				// these commits and the post-approval check below re-verifies
				// the same ID, so a branch that advances while approval is
				// pending cannot transmit commits the gates never scanned.
				sourceID, err := resolveSourceCommit(ctx, repoDir, source)
				if err != nil {
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
				pushSource, pushSourceID = source, sourceID
				def := defaultBranch(ctx, repoDir)
				if gitPushGateTier(tier, branch, def, pushTouchesWorkflows(ctx, repoDir, sourceID, def), pushPolicy) {
					tier = gitTierGated
				}
				span.SetAttributes(attribute.String("phosphor.git.push_target", branch))

				// Push secret gate: scan the outgoing commits (per-commit
				// diffs, so secrets added and later removed still trip).
				// The scan range ends at the actual push source so a
				// divergent source branch cannot carry a credential past
				// the gate.
				gateArgs := []string{"log", "-p"}
				if base := pushDiffBase(ctx, repoDir, branch, def); base != "" {
					gateArgs = append(gateArgs, base+".."+sourceID)
				}
				if err := gitSecretGate(ctx, repoDir, policy, gateArgs...); err != nil {
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
			}
			span.SetAttributes(
				attribute.String("phosphor.git.subcommand", params.Subcommand),
				attribute.Int("phosphor.git.tier", int(tier)),
			)

			// Audit record for every mediated operation.
			slog.Info("Git tool invocation",
				"subcommand", params.Subcommand,
				"tier", tier,
				"repo", repoDir,
			)

			if tier != gitTierReadOnly {
				sessionID := GetSessionFromContext(ctx)
				if sessionID == "" {
					return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for executing git commands")
				}
				req := permission.CreatePermissionRequest{
					SessionID:   sessionID,
					Path:        repoDir,
					ToolCallID:  call.ID,
					ToolName:    GitToolName,
					Action:      "execute",
					Description: fmt.Sprintf("Run git %s", strings.Join(argv, " ")),
					Params:      GitParams(params),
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

			// TOCTOU check: if the push source advanced while approval was
			// pending, the gates evaluated commits this push would no longer
			// transmit. Fail closed instead of pushing unscanned commits.
			if pushSourceID != "" {
				if err := verifyPushSourceUnchanged(ctx, repoDir, pushSource, pushSourceID); err != nil {
					return fantasy.NewTextErrorResponse(gitSteerError(err).Error()), nil
				}
			}

			timeout := 60 * time.Second
			switch params.Subcommand {
			case "push", "pull", "fetch":
				timeout = 5 * time.Minute
			}

			// Conditional OTel trace trailer: appended only when tracing
			// is actively configured and the trace is sampled.
			if params.Subcommand == "commit" {
				argv = appendCommitTrailer(argv, gitTraceTrailer(ctx))
			}
			out, code, err := gitExec(ctx, repoDir, timeout, argv...)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("failed to run git: %w", err)
			}
			out = redactSensitiveOutputForCommand(out, "git "+strings.Join(argv, " "), policy)
			out = redactSecretsForTool(out, "", GitToolName, policy)
			if len(out) > MaxOutputLength {
				out = out[:MaxOutputLength] + "\n... output truncated ..."
			}
			if code != 0 {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("git %s exited with code %d:\n%s", params.Subcommand, code, out)), nil
			}
			if strings.TrimSpace(out) == "" {
				return fantasy.NewTextResponse("no output"), nil
			}
			return fantasy.NewTextResponse(out), nil
		},
	)
}

// gitWorkspacePrecondition enforces the greenfield workspace rules:
// git init is only allowed in uninitialized workspaces (and strictly at
// the workspace root, since the tool's cwd is pinned); every other
// subcommand requires an existing repository. Remote operations have a
// separate pin gate (pinOriginRemote) because the agent can edit
// .git/config directly with its file tools.
func gitWorkspacePrecondition(ctx context.Context, dir, sub string) error {
	inRepo := IsGitRepo(dir)
	if sub == "init" {
		if inRepo {
			return gitBoundaryErrorf("workspace is already a git repository; git init is only allowed in uninitialized workspaces")
		}
		return nil
	}
	if !inRepo {
		return errors.New("workspace is not a git repository; run git init first")
	}
	return nil
}

// errOriginPinDenied marks an explicit user denial of the repository pin.
var errOriginPinDenied = errors.New("origin pin denied")

// originURL returns the workspace repository's origin remote URL.
func originURL(ctx context.Context, dir string) (string, bool) {
	out, code, err := gitExec(ctx, dir, 10*time.Second, "remote", "get-url", "origin")
	if err != nil || code != 0 {
		return "", false
	}
	url := strings.TrimSpace(out)
	return url, url != ""
}

// seedPinnedOrigin returns the workspace's existing origin URL so the
// pin can be seeded at tool construction. No seed exists for
// non-repositories or repositories without an origin remote; those stay
// gated until the user configures one.
func seedPinnedOrigin(ctx context.Context, dir string) (string, bool) {
	if !IsGitRepo(dir) {
		return "", false
	}
	return originURL(ctx, dir)
}

// pinOriginRemote enforces the explicit repository pin: remote operations
// fail closed without an origin remote, and any transition of origin
// (unpinned -> populated, or a changed URL, e.g. after the agent edited
// .git/config) requires explicit user approval via approve. The approved
// URL becomes the pin for subsequent calls.
func pinOriginRemote(ctx context.Context, dir, pinned string, approve func(url string) (bool, error)) (string, error) {
	url, ok := originURL(ctx, dir)
	if !ok {
		// Policy rejection (final): the agent cannot configure remotes, so
		// escalating to bash would only bypass the pin gate. The user must
		// configure origin.
		return "", errors.New("Security violation: remote operations require an origin remote; the user must configure one (the agent cannot modify remotes)")
	}
	if url == pinned {
		return pinned, nil
	}
	granted, err := approve(url)
	if err != nil {
		return "", err
	}
	if !granted {
		return "", errOriginPinDenied
	}
	return url, nil
}

// commitIncludesUnstaged reports whether a commit invocation would stage
// additional tracked changes (-a, or explicit path arguments). Commit
// messages (-m/--message and their values) are not paths and must not be
// treated as one: `git commit -m msg` commits the index, so the gate must
// scan `diff --cached`, not `diff HEAD`.
func commitIncludesUnstaged(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-m" || a == "--message":
			i++ // skip the message value
		case a == "-a":
			return true
		case a == "--":
			// Everything after `--` is a path argument.
			return true
		case strings.HasPrefix(a, "-"):
			// Allowed bool/value flag (validation already passed).
		default:
			// Bare token: a path argument for a partial commit.
			return true
		}
	}
	return false
}

// resolveSourceCommit resolves a push source ref to its commit ID.
// Pinning the gates to the resolved ID (instead of the branch name) means
// the secret and workflow checks cover exactly the commits the push will
// transmit, even if the branch later advances.
func resolveSourceCommit(ctx context.Context, dir, source string) (string, error) {
	out, code, err := gitExec(ctx, dir, 10*time.Second, "rev-parse", "--verify", "--quiet", source)
	if err != nil || code != 0 {
		return "", fmt.Errorf("push source %q does not resolve to a commit", source)
	}
	id := strings.TrimSpace(out)
	if id == "" {
		return "", fmt.Errorf("push source %q does not resolve to a commit", source)
	}
	return id, nil
}

// verifyPushSourceUnchanged fails closed when the push source ref no
// longer resolves to the pinned commit: the branch advanced after the
// gates ran (e.g. while approval was pending), so the pending push would
// transmit commits the secret and workflow gates never scanned. Retry
// after the approval prompt: the second pass re-runs the gates against
// the new state.
func verifyPushSourceUnchanged(ctx context.Context, dir, source, pinnedID string) error {
	id, err := resolveSourceCommit(ctx, dir, source)
	if err != nil {
		return gitBoundaryErrorf("push source %q no longer resolves: %v", source, err)
	}
	if id != pinnedID {
		return gitBoundaryErrorf(
			"push source %q advanced while the push was pending (gates evaluated %s, current tip %s); re-issued, the gates will be re-run against the new commits",
			source, pinnedID, id)
	}
	return nil
}

// pushDiffBase resolves the base reference for scanning outgoing commits:
// the target branch's upstream when known, else the default branch's
// upstream, else the default branch itself. "" means every commit is
// outgoing.
func pushDiffBase(ctx context.Context, dir, branch, def string) string {
	if refExists(ctx, dir, "origin/"+branch) {
		return "origin/" + branch
	}
	if refExists(ctx, dir, "origin/"+def) {
		return "origin/" + def
	}
	if refExists(ctx, dir, def) {
		return def
	}
	return ""
}
