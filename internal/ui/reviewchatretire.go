package ui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A briefing session exists for its review. Once the review closes (decided,
// removed, merged), nothing is left for it to do, and a finished session would
// otherwise come up in triage as one more thing to look at. So it leaves
// triage at once and is filed to the archive, where u restores it.

// reviewChatRetireReason is what the archived view says about such a session.
const reviewChatRetireReason = "its review closed"

// reviewChatRetiredMsg carries the teardown retireClosedReviewChats ran.
type reviewChatRetiredMsg struct {
	run *archiveRun
	res archiveResult
}

// noteClosedReviewChat records that an ask prepared in session id has closed.
func (m *Model) noteClosedReviewChat(id string) {
	if id == "" {
		return
	}
	if m.closedReviewChats == nil {
		m.closedReviewChats = map[string]bool{}
	}
	m.closedReviewChats[id] = true
}

// closedReviewChat reports a session that briefed only reviews that have
// closed and that the operator has not taken over, so triage passes it by.
func (m *Model) closedReviewChat(sess store.Session) bool {
	if !m.closedReviewChats[sess.ID] || m.reviewChatKept(sess) {
		return false
	}
	return !slices.ContainsFunc(m.reviews, func(r store.ReviewRequest) bool { return r.SessionID == sess.ID })
}

// reviewChatKept is a briefing session that is the operator's now: they typed
// in its chat, it is asking them something, or it was started to carry out
// their request rather than only to brief.
func (m *Model) reviewChatKept(sess store.Session) bool {
	return !sess.OperatorAt.IsZero() || sess.Status == status.Waiting ||
		strings.Contains(sess.LaunchPrompt, reviewThenMarker)
}

// retireClosedReviewChats takes closed, the store's closed briefing sessions,
// as the set triage passes by, and files the ones that have stopped. One still
// running is filed by a later read, once it has stopped.
func (m *Model) retireClosedReviewChats(closed []string) tea.Cmd {
	m.closedReviewChats = nil
	for _, id := range closed {
		m.noteClosedReviewChat(id)
	}
	var retire []store.Session
	for _, id := range closed {
		sess, ok := m.sessionByID(id)
		if !ok || sess.Archived || m.retiringReviewChats[id] || !m.closedReviewChat(sess) ||
			briefingUnderway(sess) || m.hasChildren(id) {
			continue
		}
		retire = append(retire, sess)
	}
	if len(retire) == 0 || m.store == nil {
		return nil
	}
	if m.retiringReviewChats == nil {
		m.retiringReviewChats = map[string]bool{}
	}
	for _, sess := range retire {
		m.retiringReviewChats[sess.ID] = true
	}
	run := m.newArchiveRun(retire, false, "", nil)
	run.reason = reviewChatRetireReason
	return func() tea.Msg { return reviewChatRetiredMsg{run: run, res: run.execute()} }
}

// landReviewChatRetire puts the teardown on the board.
func (m *Model) landReviewChatRetire(msg reviewChatRetiredMsg) {
	for _, sess := range msg.run.sessions {
		delete(m.retiringReviewChats, sess.ID)
	}
	if text := m.landArchive(msg.run, msg.res); text != "" {
		m.errBar.text = "filing finished review sessions: " + text
	}
	if len(msg.res.filed) > 0 {
		logging.Info("filed briefing sessions whose reviews closed", "count", len(msg.res.filed))
		m.rebuildRows()
	}
}
