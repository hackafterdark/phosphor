package update

import (
	"context"
	"fmt"
	"runtime"
)

// UpdateMode specifies how a new binary should be obtained.
type UpdateMode int

const (
	// ModeAuto picks the strategy based on the current version: development
	// builds rebuild from source, release builds download the latest
	// pre-built asset.
	ModeAuto UpdateMode = iota
	// ModeDownload always downloads the latest pre-built release asset.
	ModeDownload
	// ModeRebuild always rebuilds from the local source tree.
	ModeRebuild
)

// RunResult is the outcome of a Run call.
type RunResult struct {
	// Info is the result of the version check.
	Info Info
	// Updated is true when the binary was actually swapped.
	Updated bool
	// Detail is a human-readable description of what happened (e.g.
	// "already up to date", "installed v0.12.0", "rebuilt from source").
	Detail string
	// InstallResult is set when the update used the download path.
	InstallResult *InstallResult
	// RebuildResult is set when the update used the rebuild path.
	RebuildResult *RebuildResult
}

// RunOptions configures Run.
type RunOptions struct {
	// Mode selects download vs rebuild vs auto. Defaults to ModeAuto.
	Mode UpdateMode
	// ExecPath is the path to the running executable (optional).
	ExecPath string
	// SourceDir is the source tree for rebuild mode (optional).
	SourceDir string
	// Logf is an optional progress logger.
	Logf func(format string, args ...any)
}

// Run performs a full update cycle: check for the latest release, then (unless
// the caller only wanted a check) install or rebuild depending on the mode.
//
// currentVersion is the version string of the running binary (e.g.
// version.Version).
func Run(ctx context.Context, currentVersion string, opts RunOptions) (*RunResult, error) {
	log := opts.Logf
	if log == nil {
		log = func(string, ...any) {}
	}

	// Explicit rebuild does not need release metadata; skip the network
	// check entirely so a forced local rebuild works offline.
	if opts.Mode == ModeRebuild {
		log("Rebuilding from source ...")
		rr, err := Rebuild(ctx, RebuildOptions{
			ExecPath:  opts.ExecPath,
			SourceDir: opts.SourceDir,
			Logf:      log,
		})
		if err != nil {
			return nil, err
		}
		return &RunResult{
			Info:          Info{Current: currentVersion},
			Updated:       true,
			RebuildResult: rr,
			Detail:        "Rebuilt from source. Restart phosphor to activate.",
		}, nil
	}

	// Step 1: check for the latest release.
	log("Checking for updates ...")
	info, err := Check(ctx, currentVersion, Default)
	if err != nil {
		return nil, fmt.Errorf("update check failed: %w", err)
	}

	result := &RunResult{Info: info}

	// Step 2: in auto mode, skip install when already current. Explicit
	// modes always proceed to their strategy regardless of version state.
	isDev := info.IsDevelopment()
	if opts.Mode == ModeAuto && !isDev && !info.Available() {
		result.Detail = fmt.Sprintf("Already up to date (v%s).", info.Current)
		result.Updated = false
		return result, nil
	}

	// Step 3: decide strategy (auto only; explicit download falls through).
	mode := opts.Mode
	if mode == ModeAuto {
		// Only rebuild when this actually looks like a source checkout: a
		// dev-style version AND a source tree next to the executable. Users
		// who installed via `go install` or downloaded a release binary have
		// dev-looking versions but no source, so they fall through to the
		// download path.
		if isDev && CanRebuild(opts.ExecPath) {
			mode = ModeRebuild
		} else {
			mode = ModeDownload
		}
	}

	// Step 4: execute the chosen strategy.
	switch mode {
	case ModeRebuild:
		log("Rebuilding from source ...")
		rr, err := Rebuild(ctx, RebuildOptions{
			ExecPath:  opts.ExecPath,
			SourceDir: opts.SourceDir,
			Logf:      log,
		})
		if err != nil {
			return nil, err
		}
		result.Updated = true
		result.RebuildResult = rr
		result.Detail = "Rebuilt from source. Restart phosphor to activate."

	case ModeDownload:
		if info.Asset == nil {
			return nil, fmt.Errorf(
				"no release asset for %s/%s; use --source to rebuild from the repo instead",
				runtime.GOOS, runtime.GOARCH,
			)
		}
		log("Installing %s ...", info.Asset.Name)
		ir, err := Install(ctx, info, InstallOptions{
			ExecPath: opts.ExecPath,
			Logf:     log,
		})
		if err != nil {
			return nil, err
		}
		result.Updated = true
		result.InstallResult = ir
		result.Detail = fmt.Sprintf("Installed v%s. Restart phosphor to activate.", info.Latest)

	default:
		return nil, fmt.Errorf("unknown update mode %d", mode)
	}

	return result, nil
}
