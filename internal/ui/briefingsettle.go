package ui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/store"
)

// briefingPending reports a review session whose brief may still be on its
// way: its briefing turn is underway, or it ended after the shown read of the
// queue began, so a brief it recorded has not been read yet.
func (m *Model) briefingPending(sess store.Session) bool {
	if briefingUnderway(sess) {
		return true
	}
	_, settling := m.briefingSettling[sess.ID]
	return settling
}

// noteBriefingsSettled finds the open reviews' sessions this poll saw leave
// their underway states and reads the queue again for the briefs they may
// have recorded. Until a read numbered after that lands, they read as
// preparing rather than failed. prior is the session list before the poll.
func (m *Model) noteBriefingsSettled(prior []store.Session) tea.Cmd {
	if !m.reviewQueue || len(m.reviews) == 0 {
		return nil
	}
	underway := make(map[string]bool, len(prior))
	for _, s := range prior {
		if briefingUnderway(s) {
			underway[s.ID] = true
		}
	}
	open := make(map[string]bool, len(m.reviews))
	for _, r := range m.reviews {
		if r.SessionID != "" {
			open[r.SessionID] = true
		}
	}
	settled := false
	for _, s := range m.sessions {
		if !underway[s.ID] || !open[s.ID] || briefingUnderway(s) {
			continue
		}
		if m.briefingSettling == nil {
			m.briefingSettling = make(map[string]uint64)
		}
		m.briefingSettling[s.ID] = m.reviewsClockOf().Load()
		settled = true
	}
	if !settled {
		return nil
	}
	return m.loadReviews()
}

// clearSettledBriefings drops the sessions whose turn ended before the read
// numbered gen began: that read saw any brief they recorded.
func (m *Model) clearSettledBriefings(gen uint64) {
	for id, at := range m.briefingSettling {
		if gen > at {
			delete(m.briefingSettling, id)
		}
	}
}
