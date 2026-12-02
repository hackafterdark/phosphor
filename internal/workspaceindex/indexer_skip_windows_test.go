//go:build windows

package workspaceindex

import (
	"testing"
)

// TestIndexerSkipsUnreadableDirs has no Windows equivalent: directory
// permissions are enforced by NTFS ACLs, so a mode-0000 directory is
// still readable to the test user and the skipped-walk scenario cannot
// be reproduced. The reconciliation-skip behavior itself is shared
// code and is pinned by the Unix variant of this test.
func TestIndexerSkipsUnreadableDirs(t *testing.T) {
	t.Skip("POSIX directory permissions do not exist on Windows")
}
