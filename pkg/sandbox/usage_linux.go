//go:build linux

package sandbox

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// currentUIDThreads counts the live threads owned by the real UID of
// the calling process, the same accounting basis RLIMIT_NPROC uses.
// Returns (0, false) when the count cannot be determined (procfs
// unavailable or unreadable).
func currentUIDThreads() (uint64, bool) {
	uid := uint64(os.Getuid())
	var total uint64
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		f, err := os.Open(filepath.Join("/proc", e.Name(), "status"))
		if err != nil {
			continue
		}
		var threads uint64
		var procUID uint64 = ^uint64(0)
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "Uid:") {
				fields := strings.Fields(line)
				if len(fields) > 1 {
					// Uid: real effective saved fs
					if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
						procUID = v
					}
				}
			} else if strings.HasPrefix(line, "Threads:") {
				fields := strings.Fields(line)
				if len(fields) > 1 {
					if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
						threads = v
					}
				}
			}
		}
		f.Close()
		if procUID == uid {
			total += threads
		}
	}
	return total, true
}
