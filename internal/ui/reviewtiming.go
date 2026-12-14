package ui

// Operator time on a pull request, for the look-ahead's estimate (see
// internal/prtime). A visit runs while the pull request's page or its review
// chat is in front of the operator, and counts only time they were active:
// the gap between two inputs counts up to reviewIdleGrace, so a board left
// open overnight does not read as a long review.

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	// reviewIdleGrace is the most one gap between inputs adds to a visit.
	reviewIdleGrace = 2 * time.Minute
	// minReviewVisit is the shortest visit recorded, so passing over a pull
	// request on the way to another is not taken as reviewing it.
	minReviewVisit = 3 * time.Second
)

type reviewVisit struct {
	review   store.ReviewRequest
	started  time.Time
	lastSeen time.Time
	active   time.Duration
}

// visitedReview is the pull request in front of the operator: its page, its
// chat on the Reviews tab, or its review session focused.
func (m *Model) visitedReview() (store.ReviewRequest, bool) {
	if !m.reviewQueue || !m.boardOnScreen() {
		return store.ReviewRequest{}, false
	}
	if m.reviewPageOpen() {
		return m.reviewPage().review, true
	}
	if m.onReviewsTab() && m.reviewChatID != "" {
		for _, r := range m.reviews {
			if r.SessionID == m.reviewChatID {
				return r, true
			}
		}
	}
	if m.mode == modeFocus {
		return m.focusedReview()
	}
	return store.ReviewRequest{}, false
}

// boardOnScreen is whether View draws the board rather than a screen that
// replaces it, such as Help or Settings: the modes View's switch leaves to
// its default branch.
func (m *Model) boardOnScreen() bool {
	switch m.mode {
	case modeList, modeRename, modeFocus, modeHeadPane, modeCleared:
		return true
	}
	return false
}

// trackReviewVisit runs after every message: it starts a visit when the
// operator reaches a pull request, counts their input while it lasts, and
// records it once they leave.
func (m *Model) trackReviewVisit(msg tea.Msg, now time.Time) {
	r, on := m.visitedReview()
	if v := m.reviewVisit; v != nil && (!on || r.Repo != v.review.Repo || r.Number != v.review.Number) {
		m.endReviewVisit(now)
	}
	if !on {
		return
	}
	if m.reviewVisit == nil {
		m.reviewVisit = &reviewVisit{review: r, started: now, lastSeen: now}
		return
	}
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseMsg, tea.PasteMsg:
		m.reviewVisit.count(now)
	}
}

// FinishReviewVisit records the visit still open when the program quits.
// Quitting leaves the pull request on screen, so no later message would end
// the visit and the whole of it would be lost.
func (m *Model) FinishReviewVisit(now time.Time) {
	if m.reviewVisit != nil {
		m.endReviewVisit(now)
	}
}

func (v *reviewVisit) count(now time.Time) {
	v.active += min(max(0, now.Sub(v.lastSeen)), reviewIdleGrace)
	v.lastSeen = now
}

// endReviewVisit records the visit in progress, if it was long enough to be
// a review.
func (m *Model) endReviewVisit(now time.Time) {
	v := m.reviewVisit
	m.reviewVisit = nil
	v.count(now)
	if v.active < minReviewVisit {
		return
	}
	if err := m.store.RecordPROperatorTime(v.review, v.started, v.active, now); err != nil {
		logging.Warn("review operator time not recorded", logging.Err(err))
	}
}
