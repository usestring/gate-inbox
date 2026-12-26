package ui

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/store"
)

// What triage walks and what the rail shows are one choice: showing both
// queues walks both, and showing one walks the one shown, so the operator
// never drains a queue they cannot see. triage_content keeps the choice for
// older builds; triage_view marks a board that has made it since the two were
// joined. See storedTriageContent.
const (
	triageContentSetting = "triage_content"
	triageViewSetting    = "triage_view"
)

const (
	triageContentBoth     = "both"
	triageContentSessions = "sessions"
	triageContentReviews  = "reviews"
)

var triageContents = []string{triageContentBoth, triageContentSessions, triageContentReviews}

func normalizeTriageContent(content string) string {
	if slices.Contains(triageContents, content) {
		return content
	}
	return triageContentBoth
}

// storedTriageContent is the saved view, which is also what triage walks. A
// board saved before the two were joined showed both only for the run that
// asked, while its drain could walk both: what it showed wins, which is
// Reviews when that was its saved content and Sessions otherwise.
func storedTriageContent(st *store.Store) string {
	if view, err := st.Setting(triageViewSetting); err == nil && slices.Contains(triageContents, view) {
		return view
	}
	if content, err := st.Setting(triageContentSetting); err == nil && content == triageContentReviews {
		return triageContentReviews
	}
	return triageContentSessions
}

// showsBoth is whether the rail shows sessions and reviews together, which
// is also whether triage walks both.
func (m *Model) showsBoth() bool {
	return m.reviewQueue && normalizeTriageContent(m.triageContent) == triageContentBoth
}

// saveTriageContent persists the view under both keys, so an older build
// reading triage_content walks what this one shows.
func (m *Model) saveTriageContent(content string) error {
	if err := m.queueSetting(triageViewSetting, content); err != nil {
		return err
	}
	return m.queueSetting(triageContentSetting, content)
}

// inTriageContent is whether the chosen queues cover sess. A review chat is
// Reviews work only. A session whose own pull request waits under Reviews is
// both: Reviews takes it so a review can reach its author's question, and
// Sessions keeps it because its question is still a session's and must come
// up at that session's priority.
func (m *Model) inTriageContent(sess store.Session) bool {
	content := normalizeTriageContent(m.triageContent)
	if !m.reviewQueue || content == triageContentBoth {
		return true
	}
	chat := slices.ContainsFunc(m.reviews, func(r store.ReviewRequest) bool {
		return r.SessionID == sess.ID
	})
	if content == triageContentSessions {
		return !chat
	}
	return chat || slices.ContainsFunc(m.reviews, func(r store.ReviewRequest) bool {
		return r.OriginSessionID == sess.ID
	})
}

func (m *Model) cycleTriageContent() tea.Cmd {
	if !m.reviewQueue {
		m.errBar.text = "turn on the review queue in Settings → Experimental features to choose reviews"
		return nil
	}
	content := cycleMode(triageContents, normalizeTriageContent(m.triageContent), 1)
	if err := m.saveTriageContent(content); err != nil {
		m.errBar.text = "saving triage content: " + err.Error()
		return nil
	}
	cmd := m.applyTriageContent(content)
	m.reportDone("triage includes " + content)
	return tea.Batch(cmd, m.resizeSessions())
}

func (m *Model) applyTriageContent(content string) tea.Cmd {
	previous := normalizeTriageContent(m.triageContent)
	m.triageContent = normalizeTriageContent(content)
	if !m.reviewQueue || previous == m.triageContent {
		return nil
	}
	m.triageStartupEnter = false
	var cmd tea.Cmd
	if m.mode == modeFocus {
		if sess, ok := m.selected(); ok && (!m.inTriageContent(sess) || m.triageContent == triageContentReviews) {
			cmd = m.leaveFocus()
		}
	}
	switch m.triageContent {
	case triageContentSessions:
		m.reviewsTab = false
	case triageContentReviews:
		m.reviewsTab = true
		m.triageResume = false
	}
	// A triage that now walks reviews starts preparing them at once.
	return tea.Batch(cmd, m.keepReviewsAhead())
}
