package update

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// RebuildOptions configures a rebuild-from-source operation.
type RebuildOptions struct {
	// ExecPath is the absolute path to the currently running executable.
	// When empty, os.Executable() is used.
	ExecPath string
	// SourceDir is the directory containing go.mod for the phosphor source.
	// When empty, it is inferred from the executable's location (the parent
	// directory), which is correct for dev builds where the binary sits at
	// the repo root.
	SourceDir string
	// Logf is an optional progress logger.
	Logf func(format string, args ...any)
}

// RebuildResult describes the outcome of a successful rebuild.
type RebuildResult struct {
	// InstalledPath is the path the new binary was written to.
	InstalledPath string
	// BackupPath is the path the previous binary was moved to (empty if no
	// previous binary existed).
	BackupPath string
}

// Rebuild rebuilds the phosphor binary from source and swaps it in place of
// the current executable. This is the dev-loop path: instead of downloading a
// pre-built release, it compiles the current working tree.
//
// It is intended for development builds (version "devel"). The build output
// goes to a temporary file first, is smoke-tested, and only then replaces the
// running binary via an atomic rename — so a failed build never leaves you
// without a working executable.
func Rebuild(ctx context.Context, opts RebuildOptions) (*RebuildResult, error) {
	log := opts.Logf
	if log == nil {
		log = func(string, ...any) {}
	}

	target := opts.ExecPath
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("failed to resolve executable path: %w", err)
		}
		target = exe
	}
	target = filepath.Clean(target)

	sourceDir := opts.SourceDir
	if sourceDir == "" {
		// Dev assumption: the binary lives at the repo root, so the source
		// is its parent directory.
		sourceDir = filepath.Dir(target)
	}

	// Sanity-check that the source directory actually looks like the phosphor
	// module.
	if err := checkSourceDir(sourceDir); err != nil {
		return nil, err
	}

	dir := filepath.Dir(target)
	if err := checkWritable(dir); err != nil {
		return nil, fmt.Errorf("install directory %s is not writable: %w", dir, err)
	}

	// Build to a temporary file in the same directory (same filesystem, so
	// the final rename is atomic and avoids "text file busy").
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.rebuild-%d", filepath.Base(target), time.Now().UnixNano()))
	defer os.Remove(tmpPath) // no-op once renamed away below

	log("Building from source in %s ...", sourceDir)
	if err := buildTo(ctx, sourceDir, tmpPath); err != nil {
		return nil, fmt.Errorf("build failed: %w", err)
	}

	// Make executable on unix-like systems.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return nil, fmt.Errorf("failed to set executable bit: %w", err)
		}
	}

	log("Smoke-testing candidate ...")
	if err := smokeTest(ctx, tmpPath); err != nil {
		return nil, fmt.Errorf("candidate failed smoke test: %w", err)
	}

	backupPath, err := swapIntoPlace(target, tmpPath, log)
	if err != nil {
		return nil, err
	}

	return &RebuildResult{
		InstalledPath: target,
		BackupPath:    backupPath,
	}, nil
}

// CanRebuild reports whether rebuilding from source is feasible for the given
// executable. It checks for a go.mod in the executable's directory, which
// indicates the binary lives in (or beside) a Go source tree.
//
// This is used by auto mode to avoid attempting a rebuild for users who
// installed via `go install` or downloaded a release binary — those have no
// source tree next to the executable, so a rebuild would fail. In that case
// auto mode falls back to downloading the latest release asset instead.
//
// execPath may be empty, in which case os.Executable() is used.
func CanRebuild(execPath string) bool {
	target := execPath
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return false
		}
		target = exe
	}
	dir := filepath.Dir(target)
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	return hasPhosphorModule(string(data))
}

// checkSourceDir verifies that dir contains a go.mod declaring the phosphor
// module, i.e. it really is the phosphor source tree.
func checkSourceDir(dir string) error {
	modFile := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(modFile)
	if err != nil {
		return fmt.Errorf(
			"%s does not look like a Go source directory (no go.mod). "+
				"Rebuild-from-source only works for dev builds run from the repository; "+
				"use the release-download update instead.",
			dir,
		)
	}
	if !hasPhosphorModule(string(data)) {
		return fmt.Errorf(
			"%s/go.mod does not declare module %s; refusing to build an unrelated module",
			dir, modulePath,
		)
	}
	return nil
}

const modulePath = "github.com/hackafterdark/phosphor"

// hasPhosphorModule reports whether goMod content declares the phosphor
// module path.
func hasPhosphorModule(goMod string) bool {
	for _, line := range strings.Split(goMod, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			mod := strings.TrimSpace(strings.TrimPrefix(line, "module "))
			mod = strings.Trim(mod, "\"")
			return mod == modulePath
		}
	}
	return false
}

// buildTo runs `go build` in dir, writing the output binary to outPath.
// Build output is captured and only surfaced through the returned error, so
// callers running inside a TUI are not corrupted by stray stdout writes.
func buildTo(ctx context.Context, dir, outPath string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "go", "build", "-o", outPath, ".")
	cmd.Dir = dir

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Run(); err != nil {
		// Surface the tail of the build log to help diagnose failures.
		tail := buf.String()
		if len(tail) > 2000 {
			tail = tail[len(tail)-2000:]
		}
		return fmt.Errorf("%w\n%s", err, tail)
	}
	return nil
}
