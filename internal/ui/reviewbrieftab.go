package ui

// The Brief tab of a pull request's page: where its briefing stands, then the
// brief the review session recorded with pr_brief. It is the page's first
// tab, so opening a pull request shows what the board already knows about it
// before GitHub's own tabs.

import (
	"slices"
	"time"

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

// briefingTurnGrace is how long a review session may sit idle after launch
// before its briefing turn has run. Past it, a session that never took up
// its prompt reads as failed rather than preparing forever.
const briefingTurnGrace = 2 * time.Minute

// briefingUnderway reports a review session whose briefing turn has not
// ended: still running or not yet begun. One asking a question is neither:
// it reads as waiting on the operator. Some CLIs read
// idle for a few seconds after launch before they take up the prompt, and
// that gap is not a session that stopped without a brief. A finished turn
// reads idle only once the operator has seen it, so an unseen idle is one
// that has not run yet.
func briefingUnderway(sess store.Session) bool {
	switch sess.Status {
	case status.Starting, status.Working, status.Background, status.Delegating:
		return true
	case status.Idle:
		return !sess.Acked && time.Since(sess.LaunchTime()) < briefingTurnGrace
	}
	return false
}

// briefing reports where r's briefing stands, and a line saying why.
func (m *Model) briefing(r store.ReviewRequest) (briefingState, string, Tone) {
	head := m.reviewHead(r)
	sess, sessionHead := m.reviewSession(r)
	working := sess != nil && m.briefingPending(*sess)
	refresh := m.pressTo(keymap.ContextReviewPage, keymap.ReviewStart, "refresh the briefing")
	start := m.pressTo(keymap.ContextReviewPage, keymap.ReviewStart, "start one now")
	switch {
	case r.Brief != nil && !r.Brief.OutdatedFor(head):
		return briefingReady, "written " + reviewAge(time.Since(r.Brief.WrittenAt)) + " for the current head", ToneGood
	case sess != nil && briefingStale(sessionHead, head):
		return briefingStaleHead, "the pull request has moved past the commit the session read · " + refresh, ToneWarn
	case working:
		return briefingPreparing, "the review session is reading the pull request", ToneMuted
	case sess != nil && sess.Status == status.Waiting:
		return briefingWaiting, "the review session stopped on a question before writing the brief · " +
			m.pressTo(keymap.ContextReviewPage, keymap.ReviewStart, "answer it in its chat"), ToneWarn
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
	if key := prKey(r); !slices.ContainsFunc(m.reviewsToPrepare(), func(a store.ReviewRequest) bool { return prKey(a) == key }) {
		switch {
		case r.Conflicting && !m.inReviewBatch(r):
			return briefingWaiting, "last seen conflicting with its base, so it is briefed once GitHub says it merges cleanly · " + start, ToneWarn
		case m.reviewDepth() == 0:
			return briefingWaiting, "triage walks sessions alone, so none is prepared ahead · " + start, ToneMuted
		case !m.inReviewBatch(r):
			return briefingWaiting, "briefed once it enters the review batch · " + start, ToneMuted
		}
		return briefingWaiting, "deeper in the batch than triage now prepares · " + start, ToneMuted
	}
	if held := m.reviewAhead.held; held != "" {
		return briefingWaiting, "next to be briefed; held while " + held + " · " + start, ToneWarn
	}
	return briefingWaiting, "next to be briefed, once its page is fetched and the launch queue gives it a turn · " + start, ToneMuted
}
