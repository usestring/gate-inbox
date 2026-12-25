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

// reviewTriedKey is keyed by pull request rather than by ask: several asks
// can wait on one pull request, and they share its page and its chat, so the
// drain hands the pull request over once.
func reviewTriedKey(r store.ReviewRequest) string { return "\x00review:" + prKey(r) }

// reviewsWaiting includes new asks and started chats ready for attention.
func (m *Model) reviewsWaiting() bool {
	for _, r := range m.reviews {
		if m.reviewQueued(r) {
			return true
		}
	}
	return false
}

// reviewHandled is whether the operator has dealt with this ask by answering
// its review chat. It is kept per pull request, as the newest ask at the
// time: a later ask on the same pull request -- re-requested after a push,
// say -- queues again. Acting on the pull request itself (a review sent, a
// merge, a removal) needs no record here, since that closes the ask.
// Passing over a review does not handle it either: that defers it to the
// back of the pass (see passOverReview).
func (m *Model) reviewHandled(r store.ReviewRequest) bool {
	at, ok := m.reviewsHandled[prKey(r)]
	return ok && !r.CreatedAt.After(at)
}

// retireAnsweredReview takes the pull request whose review chat sess is out
// of the drain once the operator's answer to that chat has landed: talking
// the review through with its chat is dealing with it, as sending the review
// is.
func (m *Model) retireAnsweredReview(sess store.Session) {
	for _, r := range m.reviews {
		if r.SessionID != "" && r.SessionID == sess.ID && r.Open() {
			m.markReviewHandled(r)
			return
		}
	}
}

// deferTriageReview passes over r for the rest of this pass: it goes behind
// every item not passed over, in the order things were passed over, as a
// skipped session does. Reviews share the sessions' deferral list under keys
// no session id can take, so skipping a review and then a session brings the
// review back first.
func (m *Model) deferTriageReview(r store.ReviewRequest) {
	m.deferTriageSession(reviewTriedKey(r))
}

// reviewDeferred is r's place in the pass's deferrals, 0 when not passed over.
func (m *Model) reviewDeferred(r store.ReviewRequest) int {
	return slices.Index(m.triageDeferred, reviewTriedKey(r)) + 1
}

// reviewInFront is the review the operator is on in the Reviews tab: the one
// whose page is open, else the one the drain last handed over while it is
// still waiting. Never just the row under the cursor -- after a review is sent
// its row goes, and the cursor lands on one nobody has looked at.
func (m *Model) reviewInFront() (store.ReviewRequest, bool) {
	if page := m.reviewPage(); page != nil {
		return page.review, true
	}
	for _, r := range m.reviews {
		if m.reviewHandedKey != "" && prKey(r) == m.reviewHandedKey && m.reviewQueued(r) {
			return r, true
		}
	}
	return store.ReviewRequest{}, false
}

// passOverReview is the operator moving on from the review in front without
// acting on it: it waits behind the rest of the pass and then comes back, and
// the walk goes to the next item now. With no review in front it walks from
// the head of the queue.
func (m *Model) passOverReview() tea.Cmd {
	leftID := ""
	if r, ok := m.reviewInFront(); ok && m.reviewQueued(r) {
		m.deferTriageReview(r)
		leftID = reviewTriedKey(r)
	}
	m.closePullRequest()
	m.reviewsTab = false
	m.reviewHandedKey = ""
	cmd := m.advanceTriage(leftID)
	m.triageResume = m.triage && cmd == nil
	return cmd
}

// markReviewHandled takes every ask on r's pull request made so far out of
// the drain.
func (m *Model) markReviewHandled(r store.ReviewRequest) {
	if m.reviewsHandled == nil {
		m.reviewsHandled = map[string]time.Time{}
	}
	key := prKey(r)
	newest := m.reviewsHandled[key]
	for _, ask := range m.reviews {
		if prKey(ask) == key && ask.CreatedAt.After(newest) {
			newest = ask.CreatedAt
		}
	}
	if r.CreatedAt.After(newest) {
		newest = r.CreatedAt
	}
	m.reviewsHandled[key] = newest
}

// resumeForAdmittedReviews hands over what a live look has just let into the
// review batch when triage is waiting for it: at inbox zero, which already
// waits for the next item, or after an explicit fetch whose new asks were
// still with GitHub. A look that admits nothing hands nothing over, and a
// fetch's wait ends with the look either way, so a later look never pulls
// the operator away from what they turned to since.
func (m *Model) resumeForAdmittedReviews() tea.Cmd {
	if m.reviewsResumeOnLook {
		m.reviewsResumeOnLook = false
		if m.triage && !m.triageStartupEnter && m.clearedYields() && !m.reviewPageOpen() && m.reviewTriageReady() {
			m.triageResume = true
		}
	}
	return m.triagePickupCmd()
}

// pullNextReviewBatch is the operator asking for the next batch. The pull
// requests whose review chat the operator answered leave it first: they
// still wait on GitHub until the review lands, so they would otherwise keep
// their places and the refresh would have no room to bring anything in. One
// only passed over keeps its place, since it is still to be dealt with. The
// refresh says what it found.
func (m *Model) pullNextReviewBatch() tea.Cmd {
	unhandled := map[string]bool{}
	for _, r := range m.reviews {
		if r.Open() && !m.reviewHandled(r) {
			unhandled[prKey(r)] = true
		}
	}
	for key := range m.batch.members {
		if _, handed := m.reviewsHandled[key]; handed && !unhandled[key] {
			delete(m.batch.members, key)
		}
	}
	return m.refillReviewBatch()
}

// reviewTriageKey is one review's place in the queue, in the terms a
// session's key uses (see triageKeyOf). A review ranks with a finished
// session: both are work done and waiting to be read. Recency is when it was
// asked for, which under oldest-first is its age instead.
func (m *Model) reviewTriageKey(r store.ReviewRequest) triageKey {
	key := triageKey{
		band: triageBandWalkable, priority: m.reviewPriority(r).Rank(), tier: triageRank(status.Finished),
		deferred: m.reviewDeferred(r),
	}
	// The operator's own draft is not ready for anybody's review, so it waits
	// behind the work that is, inside its tier.
	if ownDraft(r) {
		key.tier = triageRank(status.Idle)
	}
	at := r.TriggeredAt
	if at.IsZero() {
		at = r.CreatedAt
	}
	switch {
	case m.triageOrder == triageOrderOldest:
		key.band, key.tier, key.score = triageBandScored, 0, -triageRecency(at)
	case m.smartTriage:
		key.band, key.score = triageBandScored, triageRecency(at)
		key.tier = slices.Index(triageScoredTiers, status.Finished)
		if ownDraft(r) {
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

// reviewRank is what orders one review against another, read once per ask:
// its tier comes from walking the sessions behind it, which is too costly to
// repeat inside every comparison of a sort that runs on each frame.
type reviewRank struct {
	key       triageKey
	inCeiling bool
	at        time.Time
}

func (m *Model) reviewRankOf(r store.ReviewRequest) reviewRank {
	return reviewRank{key: m.reviewTriageKey(r), inCeiling: m.reviewInCeiling(r), at: reviewAt(r)}
}

// compare is the Reviews list's order and the drain's order among reviews,
// so the list reads as the queue walks: one passed over this pass after the
// rest, then tier, then the asks the difficulty filter lets through, then the
// queue key (an own draft last, then recency), then the order they were
// asked in.
func (a reviewRank) compare(b reviewRank) int {
	if ad, bd := a.key.deferred > 0, b.key.deferred > 0; ad != bd {
		if ad {
			return 1
		}
		return -1
	}
	if a.key.priority != b.key.priority {
		return a.key.priority - b.key.priority
	}
	if a.inCeiling != b.inCeiling {
		if b.inCeiling {
			return 1
		}
		return -1
	}
	if a.key != b.key {
		if a.key.before(b.key) {
			return -1
		}
		return 1
	}
	return a.at.Compare(b.at)
}

// sortReviews puts asks in queue order, ranking each once.
func (m *Model) sortReviews(asks []store.ReviewRequest) {
	ranks := make(map[string]reviewRank, len(asks))
	for _, r := range asks {
		ranks[reviewKey(r)] = m.reviewRankOf(r)
	}
	slices.SortStableFunc(asks, func(a, b store.ReviewRequest) int {
		return ranks[reviewKey(a)].compare(ranks[reviewKey(b)])
	})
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

// headReview is the best review a drain can still hand over, with its rank.
// It is one pass rather than a sort because the rail asks on every frame.
// Asks on one pull request share a tried key, so once that pull request is
// handed over none of its asks comes up again; nor does the one just left,
// whose tried key is leftID.
func (m *Model) headReview(leftID string, tried map[string]bool) (store.ReviewRequest, reviewRank, bool) {
	var (
		best     store.ReviewRequest
		bestRank reviewRank
		found    bool
	)
	if !m.reviewsInDrain() {
		return best, bestRank, false
	}
	for _, r := range m.reviews {
		if key := reviewTriedKey(r); tried[key] || key == leftID || !m.reviewQueued(r) {
			continue
		}
		if rank := m.reviewRankOf(r); !found || rank.compare(bestRank) < 0 {
			best, bestRank, found = r, rank, true
		}
	}
	return best, bestRank, found
}

// reviewTriageReady is whether a review is waiting for the drain that is
// news to this pass. One the operator passed over is still in the queue, but
// is no reason to pull them back in from inbox zero: it was the last thing
// they left.
func (m *Model) reviewTriageReady() bool {
	if !m.reviewsInDrain() {
		return false
	}
	for _, r := range m.reviews {
		if m.reviewQueued(r) && m.reviewDeferred(r) == 0 {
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

// reviewBeforeLineage is whether the review ranked rank goes before the lineage
// headed by row: by key, and between equal keys oldest first.
func (m *Model) reviewBeforeLineage(rank reviewRank, row treeRow, now time.Time) bool {
	k, ok := m.triageLineage[row.sess.ID]
	if !ok {
		k = m.triageKeyOf(row.sess, now)
	}
	if rank.key != k {
		return rank.key.before(k)
	}
	return rank.at.Before(m.triageStatusAt(row.sess))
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
	review, rank, haveReview := m.headReview(leftID, tried)
	now := m.now()
	// A scoped drain gives nearby work a turn before coming back to the
	// sessions it skipped: it widens first. See advanceTriage.
	scoped := m.triage && m.triageScope != ""
	for i, row := range m.rows {
		if haveReview && lineageHead(m.rows, i) && m.reviewBeforeLineage(rank, row, now) {
			return triageStep{row: reviewsTurn, review: review}, true
		}
		if m.triageHandable(row, leftID, tried) && m.triageWalkable(row.sess) && m.inTriageRotation(row.sess) {
			if scoped && slices.Contains(m.triageDeferred, row.sess.ID) {
				continue
			}
			return triageStep{row: i}, true
		}
	}
	if haveReview {
		return triageStep{row: reviewsTurn, review: review}, true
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
// what comes next: the rail's next marker, the warm pass and the review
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
	review  string // a pull request's prKey, or empty
}

// triageNextLabel is the marker itself.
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
		return triageNextMark{review: prKey(step.review)}
	}
	return triageNextMark{session: m.rows[step.row].sess.ID}
}

// handOverReviews switches the rail to the Reviews tab with its cursor on r,
// the review the drain chose, and opens its page. Triage hands over the page,
// never the review's chat: the chat keeps warming in the background, and the
// page is there even if it never starts. Handing it over does not handle it:
// it stays in the queue until the operator acts on it or answers its chat,
// and moving on without either passes it over (see passOverReview).
func (m *Model) handOverReviews(r store.ReviewRequest) (bool, tea.Cmd) {
	next := slices.IndexFunc(m.reviews, func(ask store.ReviewRequest) bool { return reviewKey(ask) == reviewKey(r) })
	if next < 0 {
		return false, nil
	}
	var leave tea.Cmd
	if m.mode == modeFocus {
		leave = m.leaveFocus()
	}
	m.reviewsTab = true
	if m.mode == modeCleared {
		m.dismissCleared()
	}
	m.reviewsCursor = next
	m.reviewHandedKey = prKey(r)
	return true, tea.Batch(m.openReview(m.reviews[next]), leave)
}
