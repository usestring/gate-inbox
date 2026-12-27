package ui

import (
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// heldThroughCompaction keeps a row at rest where it is while its hooks say
// the newest thing that happened was a compaction run between turns (see
// hooks.IdleCompaction). Through the compaction itself the pane draws a
// spinner, and is not believed: nothing in it is a turn. Once the compaction
// is done the pane is believed again, so a turn the session wakes into reads
// working before any hook of that turn fires.
//
// Only a row at rest is held. One the pane already read as working or
// background through the compaction is left to the rules that settle it.
func (p *poller) heldThroughCompaction(sess store.Session, ev hooks.Event, pane string, displaced bool) (string, bool) {
	if !hooks.IsCompaction(ev) {
		return "", false
	}
	switch sess.Status {
	case status.Finished, status.Idle, status.Errored:
	default:
		return "", false
	}
	if _, ok := hooks.IdleCompaction(p.hooks.RecentEvents(sess.ID)); !ok {
		return "", false
	}
	if ev.Name == hooks.PostCompactEvent && !displaced {
		if shown, matched := p.engine.Match(sess.Tool, pane); matched && (shown == status.Working || shown == status.Waiting) {
			return "", false
		}
	}
	if sess.Status == status.Finished && sess.Acked {
		return status.Idle, true
	}
	return sess.Status, true
}
