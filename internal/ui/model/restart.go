package model

import (
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
)

// restartCheckInterval is how often we poll for a rebuilt-on-disk binary.
const restartCheckInterval = 30 * time.Second

// restartCheckTickMsg wakes Update so it can schedule the next staleness
// probe. It carries no data.
type restartCheckTickMsg struct{}

// restartStaleMsg carries the result of a staleness probe back to Update.
// stale is true when the executable on disk has an mtime newer than this
// process started, meaning it was rebuilt underneath us and the user should
// relaunch to pick up the new code.
type restartStaleMsg struct {
	stale bool
}

// restartTickCmd schedules the next restartCheckTickMsg. Self-rescheduling:
// the restartCheckTickMsg handler in Update appends another to keep the
// cadence going.
func (m *UI) restartTickCmd() tea.Cmd {
	return tea.Tick(restartCheckInterval, func(time.Time) tea.Msg {
		return restartCheckTickMsg{}
	})
}

// checkRestartStaleCmd probes whether the executable on disk was rebuilt
// after this process started. The stat happens off the UI goroutine and the
// verdict comes back as restartStaleMsg; Update is the only place that writes
// model state.
func (m *UI) checkRestartStaleCmd() tea.Cmd {
	start := m.processStartTime
	return func() tea.Msg {
		exe, err := os.Executable()
		if err != nil {
			return restartStaleMsg{stale: false}
		}
		return restartStaleMsg{stale: isExecutableStale(exe, start)}
	}
}

// isExecutableStale reports whether the file at exePath has a modification
// time after startTime. When true, the running process was started from an
// older build and should be relaunched to pick up the new code. Stat errors
// (missing file, permissions) are treated as "not stale" so a transient
// filesystem hiccup never nags the user.
func isExecutableStale(exePath string, startTime time.Time) bool {
	fi, err := os.Stat(exePath)
	if err != nil {
		return false
	}
	return fi.ModTime().After(startTime)
}