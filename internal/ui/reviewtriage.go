package ui

// Reviews and sessions are one triage queue. Each pull request waiting on the
// operator is its own entry, ordered against the sessions by the same key:
// the operator's tier first, then the state (a live question leads, and a
// review ranks with a finished session), then recency. "Next" from a review
// goes to the best remaining item of either kind, and so does "next" from a
// session.
//
// A review is no row on the Sessions rail, so the walk offers it at the head
// of the first session lineage it sorts ahead of, which never splits a
// session from its children.

import (
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// triageStep is one handover a drain can make: a session row, or a review.
type triageStep struct {
	// row indexes m.rows for a session, and is reviewsTurn for a review.
	row    int
	review store.ReviewRequest
}

func (s triageStep) isReview() bool { return s.row == reviewsTurn }

// triedKey is the step's place in a walk's tried set, which is keyed by
// session id. A review's key cannot collide with one.
func (s triageStep) triedKey(m *Model) string {
	if s.isReview() {
		return reviewTriedKey(s.review)
	}
	return m.rows[s.row].sess.ID
}

func reviewTriedKey(r store.ReviewRequest) string { return "\x00review:" + reviewPRKey(r) }

// reviewPRKey names a pull request rather than one ask on it. Several asks
// can wait on one pull request, and they share its review chat, so the drain
// hands the pull request over once.
func reviewPRKey(r store.ReviewRequest) string { return fmt.Sprintf("%s#%d", r.Repo, r.Number) }

// reviewsWaiting includes new asks and started chats ready for attention.
func (m *Model) reviewsWaiting() bool {
	for _, r := range m.reviews {
		if m.reviewQueued(r) {
			return true
		}
	}
	return false
}

// reviewHandled is whether a drain has already handed this ask over. It is
// kept per pull request, as the newest ask handed over: a later ask on the
// same pull request -- re-requested after a push, say -- queues again.
func (m *Model) reviewHandled(r store.ReviewRequest) bool {
	at, ok := m.reviewsHandled[reviewPRKey(r)]
	return ok && !r.CreatedAt.After(at)
}

// markReviewHandled takes every ask on r's pull request made so far out of
// the drain. A started ask is left to its chat, which the drain mutes the way
// it mutes any session it handed over.
func (m *Model) markReviewHandled(r store.ReviewRequest) {
	if m.reviewsHandled == nil {
		m.reviewsHandled = map[string]time.Time{}
	}
	key := reviewPRKey(r)
	newest := m.reviewsHandled[key]
	for _, ask := range m.reviews {
		if reviewPRKey(ask) == key && ask.CreatedAt.After(newest) {
			newest = ask.CreatedAt
		}
	}
	if r.CreatedAt.After(newest) {
		newest = r.CreatedAt
	}
	m.reviewsHandled[key] = newest
}

// reviewOwnDraft is a draft of the operator's own: not ready for anybody's
// review, so it waits behind the work that is, inside its tier.
func reviewOwnDraft(r store.ReviewRequest) bool { return ownDraft(r) }

// reviewTriageKey is one review's place in the queue, in the terms a
// session's key uses (see triageKeyOf). A review ranks with a finished
// session: both are work done and waiting to be read. Recency is when it was
// asked for, which under oldest-first is its age instead.
func (m *Model) reviewTriageKey(r store.ReviewRequest) triageKey {
	key := triageKey{band: triageBandWalkable, priority: m.reviewPriority(r).Rank(), tier: triageRank(status.Finished)}
	if reviewOwnDraft(r) {
		key.tier = triageRank(status.Idle)
	}
	at := r.TriggeredAt
	if at.IsZero() {
		at = r.CreatedAt
	}
	switch {
	case m.triageOrder == triageOrderOldest:
		key.band, key.tier, key.score = triageBandScored, 0, -triageRecency(r.CreatedAt)
	case m.smartTriage:
		key.band, key.score = triageBandScored, triageRecency(at)
		key.tier = slices.Index(triageScoredTiers, status.Finished)
		if reviewOwnDraft(r) {
			key.tier = slices.Index(triageScoredTiers, triageFinishedSeen)
		}
	}
	return key
}

// reviewAt is when an ask was made, which breaks a tie between equal keys
// the way a session's LastStatusAt does: oldest first.
func reviewAt(r store.ReviewRequest) time.Time {
	if r.TriggeredAt.IsZero() {
		return r.CreatedAt
	}
	return r.TriggeredAt
}

// compareReviews is the Reviews list's order and the drain's order among
// reviews, so the list reads as the queue walks: tier, then the asks the
// difficulty filter lets through, then the queue key (an own draft last,
// then recency), then the order they were asked in.
func (m *Model) compareReviews(a, b store.ReviewRequest) int {
	if rank := m.reviewPriority(a).Rank() - m.reviewPriority(b).Rank(); rank != 0 {
		return rank
	}
	if in := m.reviewInCeiling(b); m.reviewInCeiling(a) != in {
		if in {
			return 1
		}
		return -1
	}
	ka, kb := m.reviewTriageKey(a), m.reviewTriageKey(b)
	if ka != kb {
		if ka.before(kb) {
			return -1
		}
		return 1
	}
	return reviewAt(a).Compare(reviewAt(b))
}

// reviewsInDrain is whether a drain hands reviews over at all: the queue on,
// reviews among what triage walks, no search narrowing the list, and not the
// questions-only order -- a review is a person waiting, but not a question.
// Review chats live at the root, so a scoped drain has to widen first.
func (m *Model) reviewsInDrain() bool {
	return m.reviewQueue && normalizeTriageContent(m.triageContent) != triageContentSessions && m.search == "" &&
		normalizeTriageOrder(m.triageOrder) != triageOrderQuestionsOnly &&
		(!m.triage || m.inTriageScope(rootGroup))
}

// queuedReviews is the reviews a drain can still hand over, best first, one
// per pull request.
func (m *Model) queuedReviews(tried map[string]bool) []store.ReviewRequest {
	if !m.reviewsInDrain() {
		return nil
	}
	var queued []store.ReviewRequest
	for _, r := range m.reviews {
		if !tried[reviewTriedKey(r)] && m.reviewQueued(r) {
			queued = append(queued, r)
		}
	}
	slices.SortStableFunc(queued, m.compareReviews)
	seen := map[string]bool{}
	return slices.DeleteFunc(queued, func(r store.ReviewRequest) bool {
		key := reviewPRKey(r)
		if seen[key] {
			return true
		}
		seen[key] = true
		return false
	})
}

// reviewTriageReady is whether a review is waiting for the drain.
func (m *Model) reviewTriageReady() bool {
	if !m.reviewsInDrain() {
		return false
	}
	for _, r := range m.reviews {
		if m.reviewQueued(r) {
			return true
		}
	}
	return false
}

// lineageHead is whether rows[i] starts a top-level lineage: the only place a
// review may be offered, above the header rows drawn over a session, so it
// never splits a session from its children or its work.
func lineageHead(rows []treeRow, i int) bool {
	row := rows[i]
	if row.depth != 0 || !(row.isHead() || row.isSession()) {
		return false
	}
	return i == 0 || !rows[i-1].isHead() || rows[i-1].sess.ID != row.sess.ID
}

// reviewAhead is whether review r, with key rk, goes before the lineage
// headed by row: by key, and between equal keys oldest first.
func (m *Model) reviewAhead(r store.ReviewRequest, rk triageKey, row treeRow, now time.Time) bool {
	k, ok := m.triageLineage[row.sess.ID]
	if !ok {
		k = m.triageKeyOf(row.sess, now)
	}
	if rk != k {
		return rk.before(k)
	}
	return reviewAt(r).Before(m.triageStatusAt(row.sess))
}

// nextTriageStep is the next handover: the first item in queue order the
// drain can still hand over, a session row or a review, so the drain walks
// exactly the queue the rail paints.
//
// The session just left is skipped even while it still requires input:
// answering its question is what unfocused it, and the status it is left
// showing lags a poll behind, so honouring it would drop the user straight
// back into the session they just dealt with. Explicit skips (see
// deferTriageSession) sort after the rest of their tier; answered sessions
// stay muted until their next turn. tried holds the candidates this advance
// already failed to enter, so a dead pane cannot be offered twice.
//
// The walk once ran a ring from leftID, with a pass of its own per raised
// tier so an urgent session that came to need somebody above the drain's
// place did not wait for the ring to wrap. The mutes are what keep a drain
// from walking back over work already done, so the ring bought nothing the
// head of the queue does not, and the head is where an urgent arrival
// already sorts.
func (m *Model) nextTriageStep(leftID string, tried map[string]bool) (triageStep, bool) {
	reviews := m.queuedReviews(tried)
	var keys []triageKey
	if len(reviews) > 0 {
		keys = make([]triageKey, len(reviews))
		for i, r := range reviews {
			keys[i] = m.reviewTriageKey(r)
		}
	}
	now := m.now()
	// A scoped drain gives nearby work a turn before coming back to the
	// sessions it skipped: it widens first. See advanceTriage.
	scoped := m.triage && m.triageScope != ""
	for i, row := range m.rows {
		if len(reviews) > 0 && lineageHead(m.rows, i) && m.reviewAhead(reviews[0], keys[0], row, now) {
			return triageStep{row: reviewsTurn, review: reviews[0]}, true
		}
		if m.triageHandable(row, leftID, tried) && m.triageWalkable(row.sess) && m.inTriageRotation(row.sess) {
			if scoped && slices.Contains(m.triageDeferred, row.sess.ID) {
				continue
			}
			return triageStep{row: i}, true
		}
	}
	if len(reviews) > 0 {
		return triageStep{row: reviewsTurn, review: reviews[0]}, true
	}
	return triageStep{}, false
}

// nextTriageInput is nextTriageStep as a row index, reviewsTurn naming a
// review.
func (m *Model) nextTriageInput(leftID string, tried map[string]bool) (int, bool) {
	step, ok := m.nextTriageStep(leftID, tried)
	return step.row, ok
}

// triageUpcoming is the drain's next n handovers after leftID, sessions and
// reviews together, in the order it will make them. It is the one reading of
// what comes next: the rail's next mark, the warm pass and the review
// briefings ahead of the operator all read it.
func (m *Model) triageUpcoming(leftID string, n int) []triageStep {
	tried := make(map[string]bool, n)
	ahead := make([]triageStep, 0, n)
	for range n {
		step, ok := m.nextTriageStep(leftID, tried)
		if !ok {
			break
		}
		tried[step.triedKey(m)] = true
		ahead = append(ahead, step)
	}
	return ahead
}

// triageNextMark is the item the rail marks as next while both queues are
// shown: what handing over from where the operator is would reach.
type triageNextMark struct {
	session string // a session id, or empty
	review  string // a pull request's reviewPRKey, or empty
}

// triageNextLabel is the mark itself.
const triageNextLabel = "next"

func (m *Model) computeTriageNext() triageNextMark {
	if !m.showsBoth() {
		return triageNextMark{}
	}
	step, ok := m.nextTriageStep(m.triageDrainFrom(), map[string]bool{})
	switch {
	case !ok:
		return triageNextMark{}
	case step.isReview():
		return triageNextMark{review: reviewPRKey(step.review)}
	}
	return triageNextMark{session: m.rows[step.row].sess.ID}
}

// handOverReviews switches the rail to the Reviews tab with its cursor on r,
// the review the drain chose. The details page is available even if the chat
// fails to start.
func (m *Model) handOverReviews(r store.ReviewRequest) (bool, tea.Cmd) {
	next := slices.IndexFunc(m.reviews, func(ask store.ReviewRequest) bool { return reviewKey(ask) == reviewKey(r) })
	if next < 0 {
		return false, nil
	}
	m.markReviewHandled(r)
	m.reviewsTab = true
	if m.mode == modeCleared {
		m.dismissCleared()
	}
	m.reviewsCursor = next
	r = m.reviews[next]
	_, chat := m.startReview(r)
	if m.mode == modeFocus {
		return true, chat
	}
	return true, tea.Batch(chat, m.openPullRequest(r))
}
