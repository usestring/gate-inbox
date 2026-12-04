package ui

import (
	"time"

	"github.com/usestring/gate-inbox/internal/priority"
)

// priorityTarget is what a tier press landed on: a session by id, or a group
// by path.
type priorityTarget struct {
	group bool
	name  string
}

// priorityHold is one tier press as the tier it left behind. at is taken
// after the store committed it.
type priorityHold struct {
	tier priority.Tier
	at   time.Time
}

func (m *Model) holdPriority(target priorityTarget, tier priority.Tier) {
	if m.priorityHolds == nil {
		m.priorityHolds = map[priorityTarget]priorityHold{}
	}
	m.priorityHolds[target] = priorityHold{tier: tier, at: time.Now()}
}

// holdPriorities keeps a poll pass that listed the board before a tier press
// from undoing it. A pass reads the store at listedAt and lands a whole pass
// later, while a press sets the tier on the model at once. Without the hold,
// the late listing put the old tier back and the pass after restored the new
// one, so the marker and the triage order flickered on nearly every press.
// A listing taken after the press already carries it, so the hold retires.
func (m *Model) holdPriorities(listedAt time.Time) {
	for target, hold := range m.priorityHolds {
		if listedAt.After(hold.at) {
			delete(m.priorityHolds, target)
			continue
		}
		if target.group {
			if hold.tier == priority.Unset {
				delete(m.priorityGroups, target.name)
				continue
			}
			if m.priorityGroups == nil {
				m.priorityGroups = map[string]priority.Tier{}
			}
			m.priorityGroups[target.name] = hold.tier
			continue
		}
		for i := range m.sessions {
			if m.sessions[i].ID == target.name {
				m.sessions[i].Priority = hold.tier
			}
		}
	}
}
