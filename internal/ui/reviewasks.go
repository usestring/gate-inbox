package ui

import (
	"strconv"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// reviewAskEntries are the requests about a pull request that the review
// chat's Quick Actions list.
var reviewAskEntries = []quickActionEntry{
	{action: keymap.ReviewExplain, label: "Explain the pull request"},
	{action: keymap.ReviewAddressComments, label: "Address the review comments"},
	{action: keymap.ReviewResolveConflicts, label: "Resolve the conflicts"},
	{action: keymap.ReviewSplit, label: "Propose a split"},
	{action: keymap.ReviewCloseSuperseded, label: "Close as superseded"},
}

// reviewAsk is the request a Quick Action sends about r: quoted names it in
// the status line, text is what the session reads.
func (m *Model) reviewAsk(action keymap.Action, r store.ReviewRequest) (quoted, text string) {
	pr := r.URL
	switch action {
	case keymap.ReviewExplain:
		return "explain it", "Explain " + pr + ": what it changes and why, how it works, and what a reviewer should check before merging. Change nothing."
	case keymap.ReviewAddressComments:
		return "address the comments", "Address the open review comments on " + pr + ": fix each one or reply with why not, run the tests, push, and resolve the threads you fixed."
	case keymap.ReviewResolveConflicts:
		return "resolve the conflicts", "Resolve the merge conflicts on " + pr + " by merging its base branch into it, run the tests, and push. Do not force-push."
	case keymap.ReviewSplit:
		return "propose a split", "Propose how to split " + pr + " into smaller pull requests that each stand on their own, and wait for my go before splitting it."
	case keymap.ReviewCloseSuperseded:
		text = "Close " + pr + " as superseded: comment naming the change that supersedes it, then close it without merging."
		if b := m.reviewBrief(r); b != nil && b.Relevance == store.RelevanceSuperseded && b.Evidence != "" {
			text += " Its brief found: " + b.Evidence
		}
		return "close it as superseded", text
	}
	return "", ""
}

// reviewBrief is the brief the queue holds for r's pull request, which a page
// opened before the brief was written does not carry.
func (m *Model) reviewBrief(r store.ReviewRequest) *store.PRBrief {
	for _, ask := range m.reviews {
		if ask.Repo == r.Repo && ask.Number == r.Number && ask.Brief != nil {
			return ask.Brief
		}
	}
	return r.Brief
}

// reviewAskTarget is the session a request about r goes to: the session that
// opened the pull request while it runs, else the pull request's review chat.
// ok is false when neither is running.
func (m *Model) reviewAskTarget(r store.ReviewRequest) (store.Session, bool) {
	if origin := m.reviewOrigin(r); origin != nil && m.askable(*origin) {
		return *origin, true
	}
	if sess, _ := m.reviewSession(r); sess != nil && m.askable(*sess) {
		return *sess, true
	}
	return store.Session{}, false
}

// askable reports whether sess is on the board with a pane to type into.
func (m *Model) askable(sess store.Session) bool {
	return !sess.Archived && sess.Status != status.Dead && !sessionGone(m.sessions, sess.ID) && m.tmux.Exists(sess.ID)
}

// askAboutReview sends the action's request to r's origin session or review
// chat. With neither running it starts the review chat, which takes the
// request up after its brief.
func (m *Model) askAboutReview(r store.ReviewRequest, action keymap.Action) (tea.Model, tea.Cmd) {
	quoted, text := m.reviewAsk(action, r)
	if sess, ok := m.reviewAskTarget(r); ok {
		cmd := m.sendSentence(sess, text, quoted, true, false)
		if cmd != nil {
			m.reportDone("asked " + m.displayName(sess) + " to " + quoted)
		}
		return m, cmd
	}
	tool, model, err := m.reviewTool()
	if err == nil {
		r.HeadSHA = m.reviewHead(r)
		var id string
		if id, err = m.launchReviewWith(r, tool, model, text); err == nil {
			m.errBar.text = ""
			return m.openReviewChat(r, id)
		}
	}
	logging.Warn("review session not started", "repo", r.Repo, "number", r.Number, logging.Err(err))
	m.reportLaunchError(err)
	return m, nil
}

// confirmCloseSuperseded asks before a session is told to close r unmerged.
func (m *Model) confirmCloseSuperseded(r store.ReviewRequest) (tea.Model, tea.Cmd) {
	label := "Ask a session to close " + r.Repo + "#" + strconv.Itoa(r.Number) + " without merging, as superseded?"
	if b := m.reviewBrief(r); b == nil || b.Relevance != store.RelevanceSuperseded {
		label += " Its brief does not call it superseded."
	}
	m.confirm = confirmTarget{action: actionReviewSuperseded, label: label, review: &r}
	if m.mode == modeFocus {
		// Raised from a review chat: either answer goes back to the chat.
		m.confirm.fromFocus = m.cursorSessionID()
	}
	m.mode = modeConfirmDelete
	return m, nil
}
