package ui

import (
	"github.com/usestring/gate-inbox/internal/placement"
	"github.com/usestring/gate-inbox/internal/status"
)

// localLoad is this board's own load, as placement weighs it.
func (m *Model) localLoad() placement.Load {
	live := 0
	for _, session := range m.sessions {
		if !session.Archived && !m.isShell(session.Tool) && session.Status != status.Dead && session.Status != status.Hibernating {
			live++
		}
	}
	return placement.Local(live, m.snap.CPUPercent, m.snap.CPUOK)
}

// autoLaunchHost is the worker a new session should run on, or "" for this
// machine — always "" while the Auto placement experiment is off, so no
// automatic launch leaves this machine. A worker whose launch grant was
// removed since its load was read is passed over.
func (m *Model) autoLaunchHost(hosts []placement.Load) string {
	if !m.autoPlacement {
		return ""
	}
	return placement.Choose(m.localLoad(), hosts, func(name string) bool {
		return m.cfg.Hosts[name].LaunchTokenFile != ""
	})
}
