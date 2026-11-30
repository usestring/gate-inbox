package ui

// The review queue in triage: the Reviews tab queues beside the sessions as
// one slot of its own. A drain reaching it starts the selected review's
// chat.
//
// The slot stands for every pending ask at once, not one per pull request:
// the tab is where the asks are worked, and a drain that handed the same tab
// over once per ask would walk the operator back into it after each one. An
// ask that has a review session is off the count, because that session queues
// on its own.

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
)

const triageReview = "review"

const reviewsByRankSetting = "reviews_by_priority"

func storedReviewsByRank(st *store.Store) bool {
	value, err := st.Setting(reviewsByRankSetting)
	return err == nil && value == "on"
}

func (m *Model) reviewsAfterSessions() bool {
	return !m.reviewsByRank && normalizeTriageContent(m.triageContent) == triageContentBoth
}

// reviewsTriedKey is the Reviews tab's place in a walk's tried set, which is
// keyed by session id.
const reviewsTriedKey = "\x00reviews"

// reviewsWaiting is whether a pending ask came in after the operator last
// left the tab a drain handed them. Leaving it is how a drain moves past it,
// the way leaving a session mutes that session, and a new ask is what brings
// it back.
func (m *Model) reviewsWaiting() bool {
	for _, r := range m.reviews {
		if m.reviewQueued(r) {
			return true
		}
	}
	return false
}

// markReviewsSeen is the operator leaving the tab a drain handed over. It
// covers asks past the difficulty filter too: the watermark is one time, so
// skipping them would leave an older one marked seen and a newer one queued.
func (m *Model) markReviewsSeen() {
	for _, r := range m.reviews {
		if r.State == store.ReviewPending && r.CreatedAt.After(m.reviewsSeen) {
			m.reviewsSeen = r.CreatedAt
		}
	}
}

// reviewsTriageKey queues the tab at the strongest pending ask's priority.
// The tab holds one slot even when several asks share that priority.
func (m *Model) reviewsTriageKey() triageKey {
	key := triageKey{band: triageBandRest, priority: priority.Unset.Rank(), tier: triageRank(triageReview)}
	oldest := m.triageOrder == triageOrderOldest
	for _, r := range m.reviews {
		if !m.reviewQueued(r) {
			continue
		}
		rank := m.reviewPriority(r).Rank()
		at := r.TriggeredAt
		if at.IsZero() {
			at = r.CreatedAt
		}
		score := triageRecency(at)
		if oldest {
			score = -triageRecency(r.CreatedAt)
		}
		if key.band == triageBandRest || rank < key.priority || (rank == key.priority && score > key.score) {
			key.band, key.priority, key.score = triageBandWalkable, rank, score
		}
	}
	if key.band == triageBandRest {
		return key
	}
	switch {
	case oldest:
		key.band, key.tier = triageBandScored, 0
	case m.smartTriage:
		key.band, key.tier = triageBandScored, slices.Index(triageScoredTiers, triageReview)
	default:
		key.score = 0
	}
	return key
}

// reviewsTriageAt is where the Reviews tab's slot falls in a triage queue:
// before the first session whose key it sorts ahead of. It is only ever placed
// at the head of a session's lineage -- above the header rows drawn over it --
// so it never splits a session from its children or its work.
func (m *Model) reviewsTriageAt(rows []treeRow, from int) int {
	now := m.now()
	key := m.reviewsTriageKey()
	for i := from; i < len(rows); i++ {
		row := rows[i]
		if row.depth != 0 || !(row.isHead() || row.isSession()) {
			continue
		}
		if i > 0 && rows[i-1].isHead() && rows[i-1].sess.ID == row.sess.ID {
			continue
		}
		k, ok := m.triageLineage[row.sess.ID]
		if !ok {
			k = m.triageKeyOf(row.sess, now)
		}
		if key.before(k) {
			return i
		}
	}
	return len(rows)
}

// handOverReviews switches the rail to the Reviews tab with its cursor on the
// oldest ask at its priority that the drain has yet to hand over. The
// details page is available even if the chat fails to start.
func (m *Model) handOverReviews() (bool, tea.Cmd) {
	next := -1
	for i, r := range m.reviews {
		if m.reviewQueued(r) {
			if next < 0 || m.reviewPriority(r).Rank() < m.reviewPriority(m.reviews[next]).Rank() {
				next = i
			}
		}
	}
	m.reviewsTab = true
	m.triageResume = false
	if next < 0 {
		return true, nil
	}
	if m.mode == modeCleared {
		m.dismissCleared()
	}
	m.reviewsCursor = next
	r := m.reviews[next]
	_, chat := m.startReview(r)
	if m.mode == modeFocus {
		return true, chat
	}
	return true, tea.Batch(chat, m.openPullRequest(r))
}

// reviewsSlot is where a drain reaches the Reviews tab among m.rows, and
// whether it can at all: the experiment on, an ask come in since the tab was
// last handed over, no search narrowing the list, and not already tried in
// this advance.
func (m *Model) reviewsSlot(tried map[string]bool) (int, bool) {
	// A review is a person waiting, but not a question, so questions only
	// leaves the tab to be opened by hand.
	if !m.reviewQueue || normalizeTriageContent(m.triageContent) == triageContentSessions || m.search != "" || tried[reviewsTriedKey] || !m.reviewsWaiting() ||
		normalizeTriageOrder(m.triageOrder) == triageOrderQuestionsOnly {
		return 0, false
	}
	if m.reviewsAfterSessions() {
		return len(m.rows), true
	}
	from := 0
	if len(m.rows) > 0 && m.rows[0].isRoot() {
		from = 1
	}
	return m.reviewsTriageAt(m.rows, from), true
}
