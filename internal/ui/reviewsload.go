package ui

import (
	"sync/atomic"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/store"
)

// Reading the review queue is a store query that took 25 ms at the median and over 300 ms at
// worst on a large board, so it never runs on the event loop. A command reads the asks and
// carries them back; the loop only shows them.
//
// Reads can land out of order, and a read that ran before the loop changed the queue would put
// back what the change took away. So every read, and every change the loop makes, takes the next
// number from one clock, and the board shows a read only when its number is newer than what it
// already shows. A read takes its number just before it runs, so it sees every change numbered
// before it.

// reviewsLoad is one read of the open asks, done by a command.
type reviewsLoad struct {
	// gen is the read's number on the clock; zero means the command read
	// nothing.
	gen  uint64
	open []store.ReviewRequest
	// closedChats is store.ClosedReviewSessions, read with open.
	closedChats []string
	err         error
	// wrote marks a read made by a command that also wrote asks, such as
	// an ingest. If the read is dropped as stale, its writes still need
	// reading.
	wrote bool
}

// reviewsLoadedMsg answers loadReviews.
type reviewsLoadedMsg struct{ reviewsLoad }

// reviewsClockOf is the clock the board's reads and changes of the queue
// are numbered on. Only the loop calls it; commands keep the pointer.
func (m *Model) reviewsClockOf() *atomic.Uint64 {
	if m.reviewsClock == nil {
		m.reviewsClock = new(atomic.Uint64)
	}
	return m.reviewsClock
}

// readReviews is a command's read of the queue.
func readReviews(st *store.Store, clock *atomic.Uint64, wrote bool) reviewsLoad {
	gen := clock.Add(1)
	open, err := st.OpenReviewRequests()
	var closed []string
	if err == nil {
		closed, err = st.ClosedReviewSessions()
	}
	return reviewsLoad{gen: gen, open: open, closedChats: closed, err: err, wrote: wrote}
}

// loadReviews reads the queue in a command that answers with reviewsLoadedMsg.
func (m *Model) loadReviews() tea.Cmd {
	if m.store == nil {
		return nil
	}
	st, clock := m.store, m.reviewsClockOf()
	return func() tea.Msg { return reviewsLoadedMsg{readReviews(st, clock, false)} }
}

// takeReviews shows the asks a command read. It drops a read when the queue
// is off, or when a read numbered later, or a change made since, is already
// showing. A dropped read whose command wrote asks is read again, so what it
// wrote shows now rather than on the next work tick. A read it shows also
// files the briefing sessions whose reviews have closed.
func (m *Model) takeReviews(l reviewsLoad) (then tea.Cmd, err error) {
	switch {
	case l.gen == 0 || !m.reviewQueue:
		return nil, nil
	case l.gen <= m.reviewsShown:
		if l.wrote {
			return m.loadReviews(), nil
		}
		return nil, nil
	case l.err != nil:
		return nil, l.err
	}
	m.reviewsShown = l.gen
	m.clearSettledBriefings(l.gen)
	m.replaceReviews(l.open)
	return m.retireClosedReviewChats(l.closedChats), nil
}

// dropReviewLoads makes every read that has already started stale.
func (m *Model) dropReviewLoads() { m.reviewsShown = m.reviewsClockOf().Add(1) }

// editReviews makes on the shown asks a change the loop has just written to
// the store, so the row and the page follow at once. edit runs on each open
// ask on the pull request and reports whether the ask is still open. A read
// that started before the write may not have seen it, so those are dropped;
// the caller reads the queue again with loadReviews to confirm the change.
func (m *Model) editReviews(repo string, number int, edit func(*store.ReviewRequest) bool) {
	kept := make([]store.ReviewRequest, 0, len(m.reviews))
	for _, r := range m.reviews {
		if r.Repo == repo && r.Number == number && !edit(&r) {
			m.noteClosedReviewChat(r.SessionID)
			continue
		}
		kept = append(kept, r)
	}
	m.replaceReviews(kept)
	m.dropReviewLoads()
}

// patchReviews is editReviews for one write, then the read that confirms it.
func (m *Model) patchReviews(repo string, number int, edit func(*store.ReviewRequest) bool) tea.Cmd {
	m.editReviews(repo, number, edit)
	return m.loadReviews()
}

// The edits below make on one ask what the store write of the same name
// makes on its row.

// attachSessionEdit is store's sessionColumns: a new session takes the head
// it was started on, and an empty or unchanged one leaves both alone.
func attachSessionEdit(sessionID, head string) func(*store.ReviewRequest) bool {
	return func(r *store.ReviewRequest) bool {
		if sessionID != "" && sessionID != r.SessionID {
			r.SessionID, r.SessionHead = sessionID, head
		}
		return true
	}
}

// reviewStateEdit is SetPullRequestReviewState. A dismissed or submitted ask
// leaves the queue.
func reviewStateEdit(state, sessionID, head string) func(*store.ReviewRequest) bool {
	attach := attachSessionEdit(sessionID, head)
	return func(r *store.ReviewRequest) bool {
		attach(r)
		r.State = state
		return r.Open()
	}
}

// reviewDraftEdit is SetPullRequestDraft. OpenReviewRequests leaves out a
// draft an agent's own session asked for.
func reviewDraftEdit(draft bool) func(*store.ReviewRequest) bool {
	return func(r *store.ReviewRequest) bool {
		r.Draft = draft
		return !(r.Trigger == "session" && draft)
	}
}

// reviewDifficultyEdit is SetPullRequestDifficulty.
func reviewDifficultyEdit(tier string) func(*store.ReviewRequest) bool {
	return func(r *store.ReviewRequest) bool {
		r.Difficulty = tier
		return true
	}
}

// reviewHeadEdit is UpdateReviewHead, which writes no empty head.
func reviewHeadEdit(previous, head string) func(*store.ReviewRequest) bool {
	return func(r *store.ReviewRequest) bool {
		if head != "" && r.HeadSHA == previous {
			r.HeadSHA = head
		}
		return true
	}
}
