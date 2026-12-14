package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hackafterdark/phosphor/internal/filepathext"
)

// repoDiscoveryMaxDepth caps how deep child-repo discovery walks below the
// workspace root. Two levels covers the common "backend/" and
// "services/api/" layouts without wandering into build artifacts.
const repoDiscoveryMaxDepth = 2

// repoDiscoveryExcludes names directories skipped during discovery. These
// commonly contain vendored or generated trees that happen to carry a .git
// marker but are not repositories the user wants to operate on.
var repoDiscoveryExcludes = map[string]bool{
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".cache":       true,
	".next":        true,
	"target":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
	".turbo":       true,
}

// isRepoRoot reports whether dir is the root of its own git repository,
// detected by the presence of a .git entry. A .git may be a directory
// (normal repo) or a regular file (worktree / submodule pointer); both mark
// a repository root. This is deliberately a cheap filesystem check rather
// than spawning git, so it can scan many candidate directories.
func isRepoRoot(dir string) bool {
	// codeql[go/path-injection] -- dir is always a path under the workspace
	// root: either enumerated from it during discovery or validated by
	// resolveRepoTarget's IsInside check. This only probes for a .git marker
	// and reads no file content.
	info, err := os.Stat(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	return info.IsDir() || info.Mode().IsRegular()
}

// discoverChildRepos returns the workspace-relative paths of git repositories
// found in child directories of workspaceRoot, up to repoDiscoveryMaxDepth
// levels deep. Excluded directories are skipped, and a directory that is
// itself a repo is not descended into (its children belong to it). The
// returned slice is sorted for deterministic output.
func discoverChildRepos(workspaceRoot string) []string {
	var found []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > repoDiscoveryMaxDepth {
			return
		}
		// codeql[go/path-injection] -- dir is the workspace root or a
		// subdirectory enumerated from it; no external input reaches it.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if repoDiscoveryExcludes[name] || strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir, name)
			if isRepoRoot(full) {
				rel, err := filepath.Rel(workspaceRoot, full)
				if err == nil {
					found = append(found, rel)
				}
				continue
			}
			walk(full, depth+1)
		}
	}
	walk(workspaceRoot, 1)
	slices.Sort(found)
	return found
}

// resolveRepoTarget maps a user-supplied repo path (relative to the
// workspace, e.g. "backend" or "services/api") to an absolute directory and
// verifies it is a git repository root inside the workspace. An empty repo
// string resolves to the workspace root itself. On failure it returns a
// descriptive error; when the target is not found, discovered repositories
// are listed to help the caller recover.
func resolveRepoTarget(workspaceRoot, repo string) (string, error) {
	trimmed := strings.TrimSpace(repo)
	if trimmed == "" {
		return workspaceRoot, nil
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("repo %q must be a relative path inside the workspace, not an absolute path", repo)
	}
	abs := filepath.Join(workspaceRoot, trimmed)
	abs = filepath.Clean(abs)
	if !filepathext.IsInside(abs, workspaceRoot) {
		return "", fmt.Errorf("Security violation: repo %q is outside the workspace", repo)
	}
	// codeql[go/path-injection] -- abs is constrained to the workspace by
	// the IsInside check above; the repo selector is a workspace-relative
	// path, not a free-form filesystem path.
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", repoNotFoundErr(workspaceRoot, repo)
	}
	if !isRepoRoot(abs) {
		return "", repoNotFoundErr(workspaceRoot, repo)
	}
	return abs, nil
}

// repoNotFoundErr builds the not-found error, appending the list of
// discovered repositories when any exist so the caller can pick a valid one.
func repoNotFoundErr(workspaceRoot, repo string) error {
	base := fmt.Errorf("repo %q is not a git repository inside the workspace", repo)
	if discovered := discoverChildRepos(workspaceRoot); len(discovered) > 0 {
		return fmt.Errorf("%w; discovered repositories: %s", base, strings.Join(discovered, ", "))
	}
	return base
}
