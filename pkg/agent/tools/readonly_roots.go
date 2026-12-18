package tools

import (
	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/hackafterdark/phosphor/pkg/sandbox"
)

// isReadPathAllowed reports whether absPath lies within the workspace or one
// of the trusted read-only roots (toolchain caches such as the Go module
// cache). Read-only tools use this to let the agent inspect dependency
// sources outside the workspace while still rejecting arbitrary paths.
func isReadPathAllowed(absPath string, workspaceRoot string) bool {
	roots := append([]string{workspaceRoot}, sandbox.TrustedToolchainCaches()...)
	return filepathext.IsInsideAny(absPath, roots)
}
