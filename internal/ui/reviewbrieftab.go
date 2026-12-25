package ui

// The Brief tab of a pull request's page: where its briefing stands, then the
// brief the review session recorded with pr_brief. It is the page's first
// tab, so opening a pull request shows what the board already knows about it
// before GitHub's own tabs.

import (
	"time"

	"github.com/usestring/gate-inbox/extension/textfmt"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// briefingState is where a pull request's briefing stands.
type briefingState string

const (
	briefingPreparing briefingState = "preparing" // a session is writing it
	briefingReady     briefingState = "ready"     // a brief describes the current head
	briefingWaiting   briefingState = "waiting"   // no session has been started
	briefingFailed    briefingState = "failed"    // the session stopped without a brief
	briefingStaleHead briefingState = "stale"     // the pull request moved past what was read
)

// queuedReview is r as the queue holds it now: a page keeps the ask it was
// opened from, and the brief or session may have arrived since.
func (m *Model) queuedReview(r store.ReviewRequest) store.ReviewRequest {
	found := false
	for _, ask := range m.reviews {
		if ask.Repo != r.Repo || ask.Number != r.Number {
			continue
		}
		if !found || ask.SessionID != "" && r.SessionID == "" {
			r, found = ask, true
		}
	}
	return r
}

// briefing reports where r's briefing stands, and a line saying why.
func (m *Model) briefing(r store.ReviewRequest) (briefingState, string, Tone) {
	head := m.reviewHead(r)
	sess, sessionHead := m.reviewSession(r)
	working := false
	if sess != nil {
		switch sess.Status {
		case status.Starting, status.Working, status.Background, status.Delegating:
			working = true
		}
	}
	refresh := m.pressTo(keymap.ContextReviewPage, keymap.ReviewStart, "refresh the briefing")
	start := m.pressTo(keymap.ContextReviewPage, keymap.ReviewStart, "start one now")
	switch {
	case r.Brief != nil && !r.Brief.OutdatedFor(head):
		return briefingReady, "written " + reviewAge(time.Since(r.Brief.WrittenAt)) + " for the current head", ToneGood
	case sess != nil && briefingStale(sessionHead, head):
		return briefingStaleHead, "the pull request has moved past the commit the session read · " + refresh, ToneWarn
	case working:
		return briefingPreparing, "the review session is reading the pull request", ToneMuted
	case r.Brief != nil:
		return briefingStaleHead, "the pull request has moved past the commit the brief read · " + refresh, ToneWarn
	case sess != nil:
		return briefingFailed, "the review session stopped without recording a brief; its chat says why · " + refresh, ToneBad
	case r.SessionID != "":
		return briefingFailed, "the review session ended without recording a brief · " + start, ToneBad
	case !m.cfg.Integrations.Reviews.Prepares():
		return briefingWaiting, "briefings are not prepared ahead (prepare is off) · " + start, ToneMuted
	}
	if reason, failed := m.prepFailure(r); failed {
		return briefingFailed, "the review session could not start: " + reason + " · " + start, ToneBad
	}
	if why := m.reviewHeldReason(r); why != "" {
		return briefingWaiting, "kept out of the review batch: " + why + " · " + start, ToneWarn
	}
	if !m.inReviewBatch(r) {
		return briefingWaiting, "briefed once it enters the review batch · " + start, ToneMuted
	}
	if held := m.reviewAhead.held; held != "" {
		return briefingWaiting, "next to be briefed; held while " + held + " · " + start, ToneWarn
	}
	return briefingWaiting, "next to be briefed, once its page is fetched and the launch queue gives it a turn · " + start, ToneMuted
}

// briefTabLines is the Brief tab's body.
func (m *Model) briefTabLines(r store.ReviewRequest, width int) [][]Span {
	r = m.queuedReview(r)
	state, why, tone := m.briefing(r)
	out := [][]Span{{
		{Text: "Briefing " + string(state), Tone: tone, Bold: true},
	}}
	for _, part := range textfmt.Wrap(why, max(width, 1)) {
		out = append(out, []Span{{Text: part, Tone: ToneMuted}})
	}
	if flagged := m.reviewFlagged(r); flagged != "" {
		for _, part := range textfmt.Wrap("GitHub now reads this pull request as "+flagged+"; it leaves the review batch when this page closes", max(width, 1)) {
			out = append(out, []Span{{Text: part, Tone: ToneWarn}})
		}
	}
	if r.Brief == nil {
		return out
	}
	for _, e := range briefEntries(r.Brief) {
		out = append(out, nil)
		for _, part := range textfmt.Wrap(e.text, max(width, 1)) {
			out = append(out, []Span{{Text: part, Tone: e.tone, Bold: e.bold}})
		}
	}
	return out
}
