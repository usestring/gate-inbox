package ui

// The active review batch: the few pull requests the operator works through
// now. The review queue can hold hundreds of asks, many of them long merged,
// so only a small batch (reviews.batch, default 5) is active. Everything else
// is a backlog the board shows only as a count. Prefetching and briefings
// cover the batch alone.
//
// Nothing enters the batch on the queue's word. A live look at GitHub comes
// first, one batched query per top-up: a merged or closed pull request leaves
// the queue, and a draft, a conflicting one, or one whose mergeability GitHub
// has not worked out yet stays in the backlog (the last is asked again on the
// next look, never assumed clean). The batch tops up once one is left, and
// the operator can ask for a refresh. A look that fails or hits the rate
// limit keeps the batch as it is and says so: it never empties the batch and
// never admits a pull request it could not check. Between top-ups, a slice of
// the backlog is looked at on each poll, so dead asks leave the queue a few at
// a time rather than all at once.

import (
	"cmp"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
)

const (
	// reviewBatchLook is the most pull requests one live look asks GitHub
	// about. Each is an alias in one GraphQL query.
	reviewBatchLook = 20
	// reviewBatchTopUpAt is how few pull requests left in the batch start a
	// top-up.
	reviewBatchTopUpAt = 1
	// reviewBatchSweepEvery is how often a slice of the backlog is looked at.
	reviewBatchSweepEvery = 2 * time.Minute
	// reviewBatchRetry is how long a failed look waits when GitHub gave no
	// time to come back.
	reviewBatchRetry = 2 * time.Minute
	// reviewBatchTopUpEvery is how long a top-up that cleared nothing waits
	// before the next, so a backlog with nothing fit is not asked about on
	// every pass. One that cleared dead asks looks again at once.
	reviewBatchTopUpEvery = 30 * time.Second
	// reviewHeldFor is how long a pull request kept out waits before it is
	// asked about again; one whose mergeability was unknown waits less.
	reviewHeldFor        = 5 * time.Minute
	reviewHeldUnknownFor = time.Minute
)

// Why a pull request stays out of the batch.
const (
	reviewHeldDraft    = "a draft"
	reviewHeldConflict = "conflicts with its base branch"
	reviewHeldUnknown  = "GitHub is still working out whether it merges cleanly"
)

// reviewBatchState is the batch on the board.
type reviewBatchState struct {
	// members is each pull request in the batch, as repo#number.
	members map[string]bool
	// held is why each pull request the last look kept out stays out.
	held     map[string]reviewHold
	checking bool
	// toppedAt is when the last top-up landed, and cleared whether it took
	// dead asks out of the queue.
	toppedAt time.Time
	cleared  bool
	// toppedLen is the batch's size once the last top-up landed; a batch
	// smaller than that has moved, and tops up at once.
	toppedLen int
	// failure is why the last look did not land, kept until one does.
	failure    string
	retryAfter time.Time
	sweptAt    time.Time
	sweep      int
}

type reviewHold struct {
	why string
	at  time.Time
}

// reviewBatchCheckedMsg is what a live look asked, found and wrote.
type reviewBatchCheckedMsg struct {
	kind   batchLookKind
	asked  []store.ReviewRequest
	prs    map[string]forge.PR
	health forge.Health
	// dismissed is how many asks the look took out of the queue, merged or
	// closed; load is the queue read after those writes.
	dismissed int
	load      reviewsLoad
	err       error
}

type batchLookKind int

const (
	batchTopUp batchLookKind = iota
	batchRefresh
	batchSweep
)

func prKey(r store.ReviewRequest) string { return r.Repo + "#" + strconv.Itoa(r.Number) }

// chooseReviews orders pull requests for entry to the batch, first first:
//
//  1. the priority assigned to it (its session's tier), highest first;
//  2. a review someone asked the operator for, ahead of other asks;
//  3. checks not failing, ahead of failing;
//  4. newest ask first.
//
// It decides only what enters the batch. The order inside the batch is the
// queue's own.
func (m *Model) chooseReviews(a, b store.ReviewRequest) int {
	if rank := m.reviewPriority(a).Rank() - m.reviewPriority(b).Rank(); rank != 0 {
		return rank
	}
	asked := func(r store.ReviewRequest) bool { return r.Trigger == string(forge.TriggerRequested) }
	if aa, ba := asked(a), asked(b); aa != ba {
		if aa {
			return -1
		}
		return 1
	}
	failing := func(r store.ReviewRequest) bool { return r.Checks == string(forge.ChecksFailing) }
	if af, bf := failing(a), failing(b); af != bf {
		if bf {
			return -1
		}
		return 1
	}
	return cmp.Compare(b.TriggeredAt.UnixNano(), a.TriggeredAt.UnixNano())
}

// reviewBatch is the active batch, one ask per pull request, in the order the
// queue hands them over.
func (m *Model) reviewBatch() []store.ReviewRequest {
	var out []store.ReviewRequest
	seen := map[string]bool{}
	for _, r := range m.reviews {
		key := prKey(r)
		if seen[key] || !r.Open() || !m.batch.members[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

// inReviewBatch reports whether r's pull request is in the active batch.
func (m *Model) inReviewBatch(r store.ReviewRequest) bool {
	return r.Open() && m.batch.members[prKey(r)]
}

// reviewBacklog is every pull request waiting outside the batch, one ask
// each, in the queue's order.
func (m *Model) reviewBacklog() []store.ReviewRequest {
	var out []store.ReviewRequest
	seen := map[string]bool{}
	for _, r := range m.reviews {
		key := prKey(r)
		if seen[key] || !r.Open() || m.batch.members[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

// reviewBatchCounts is how many pull requests are in the batch and how many
// wait in the backlog.
func (m *Model) reviewBatchCounts() (batch, backlog int) {
	return len(m.reviewBatch()), len(m.reviewBacklog())
}

// reviewHeldReason is why r's pull request stayed out of the batch at the
// last look, or "".
func (m *Model) reviewHeldReason(r store.ReviewRequest) string {
	return m.batch.held[prKey(r)].why
}

// heldNow reports whether r's pull request was kept out recently enough not
// to be asked about again yet.
func (m *Model) heldNow(r store.ReviewRequest) bool {
	hold, ok := m.batch.held[prKey(r)]
	if !ok {
		return false
	}
	wait := reviewHeldFor
	if hold.why == reviewHeldUnknown {
		wait = reviewHeldUnknownFor
	}
	return time.Since(hold.at) < wait
}

// pruneReviewBatch drops the members that have left the queue.
func (m *Model) pruneReviewBatch() {
	if len(m.batch.members) == 0 {
		return
	}
	open := map[string]bool{}
	for _, r := range m.reviews {
		if r.Open() {
			open[prKey(r)] = true
		}
	}
	for key := range m.batch.members {
		if !open[key] {
			delete(m.batch.members, key)
		}
	}
}

// keepReviewBatch tops the batch up once one pull request is left, and
// otherwise looks at the next slice of the backlog when one is due. It is
// cheap when neither is: every work pass calls it.
func (m *Model) keepReviewBatch() tea.Cmd {
	if !m.reviewQueue || m.store == nil || !m.cfg.Integrations.Reviews.On() {
		return nil
	}
	m.pruneReviewBatch()
	if m.batch.checking || time.Now().Before(m.batch.retryAfter) {
		return nil
	}
	batch := m.reviewBatch()
	topUpDue := m.batch.cleared || len(batch) < m.batch.toppedLen || time.Since(m.batch.toppedAt) >= reviewBatchTopUpEvery
	if len(batch) <= reviewBatchTopUpAt && topUpDue {
		if asked := m.batchCandidates(m.cfg.Integrations.Reviews.BatchSize() - len(batch)); len(asked) > 0 {
			return m.lookLive(batchTopUp, asked)
		}
	}
	if time.Since(m.batch.sweptAt) >= reviewBatchSweepEvery {
		if asked := m.nextSweep(); len(asked) > 0 {
			return m.lookLive(batchSweep, asked)
		}
	}
	return nil
}

// refillReviewBatch is the operator's refresh: it looks again at the pull
// requests in the batch and tops it up to full. It ends by replacing the
// queue, so whatever reads m.reviews sees the result.
func (m *Model) refillReviewBatch() tea.Cmd {
	if !m.reviewQueue || m.store == nil || m.batch.checking {
		return nil
	}
	m.pruneReviewBatch()
	batch := m.reviewBatch()
	asked := append(batch, m.batchCandidates(m.cfg.Integrations.Reviews.BatchSize()-len(batch))...)
	if len(asked) == 0 {
		return nil
	}
	m.batch.retryAfter = time.Time{}
	return m.lookLive(batchRefresh, asked)
}

// batchCandidates is the backlog's pull requests to look at for need places,
// in the order chooseReviews admits them. A few more are asked than there is
// room for, since some will be held. Drafts the queue already knows of are
// left for the sweep, and so is a pull request triage has handed over until
// it is asked for again: it left the batch done, and taking it back would
// fill the next batch with work the operator has seen.
func (m *Model) batchCandidates(need int) []store.ReviewRequest {
	if need <= 0 {
		return nil
	}
	var out []store.ReviewRequest
	for _, r := range m.reviewBacklog() {
		if !r.Draft && !m.heldNow(r) && !m.reviewHandled(r) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, m.chooseReviews)
	return out[:min(len(out), max(3*need, 10), reviewBatchLook)]
}

// nextSweep is the next slice of the backlog, from where the last ended.
func (m *Model) nextSweep() []store.ReviewRequest {
	backlog := m.reviewBacklog()
	if len(backlog) == 0 {
		return nil
	}
	start := m.batch.sweep % len(backlog)
	n := min(reviewBatchLook, len(backlog))
	out := make([]store.ReviewRequest, 0, n)
	for i := range n {
		out = append(out, backlog[(start+i)%len(backlog)])
	}
	m.batch.sweep = start + n
	return out
}

// lookLive asks GitHub about asked off the loop, takes every one it finds
// merged or closed out of the queue, and reads the queue again.
func (m *Model) lookLive(kind batchLookKind, asked []store.ReviewRequest) tea.Cmd {
	m.batch.checking = true
	if kind == batchSweep {
		m.batch.sweptAt = time.Now()
	}
	look := m.livePRs
	if look == nil {
		look = forge.NewGitHub().PRs
	}
	st, clock := m.store, m.reviewsClockOf()
	return func() tea.Msg {
		return lookLiveOffLoop(st, clock, look, kind, asked)
	}
}

func lookLiveOffLoop(st *store.Store, clock *atomic.Uint64, look func([]workspec.Ref) (map[string]forge.PR, forge.Health),
	kind batchLookKind, asked []store.ReviewRequest) reviewBatchCheckedMsg {
	refs := make([]workspec.Ref, 0, len(asked))
	for _, r := range asked {
		refs = append(refs, workspec.Ref{Kind: workspec.KindPR, Repo: r.Repo, Number: r.Number})
	}
	prs, health := look(refs)
	msg := reviewBatchCheckedMsg{kind: kind, asked: asked, prs: prs, health: health}
	now := time.Now()
	for _, r := range asked {
		pr, ok := prs[liveKey(r)]
		if !ok || !pr.Done() {
			continue
		}
		if err := st.SetPullRequestReviewState(r.Repo, r.Number, store.ReviewDismissed, "", r.HeadSHA, now); err != nil {
			msg.err = err
			break
		}
		msg.dismissed++
	}
	msg.load = readReviews(st, clock, msg.dismissed > 0)
	return msg
}

func liveKey(r store.ReviewRequest) string {
	return workspec.Ref{Kind: workspec.KindPR, Repo: r.Repo, Number: r.Number}.Key()
}

// liveHeld is why a pull request GitHub reads as open stays out of the batch,
// or "".
func liveHeld(pr forge.PR) string {
	switch {
	case pr.State == forge.PRDraft:
		return reviewHeldDraft
	case !pr.MergeKnown:
		return reviewHeldUnknown
	case !pr.Mergeable:
		return reviewHeldConflict
	}
	return ""
}

// finishLiveLook takes in a live look: the batch keeps what is still fit to
// review, drops what is not, and admits what was checked and fits, up to its
// size. A look that failed admits nothing and leaves the batch as it was.
func (m *Model) finishLiveLook(msg reviewBatchCheckedMsg) tea.Cmd {
	m.batch.checking = false
	var reread tea.Cmd
	if msg.load.gen != 0 {
		var err error
		if reread, err = m.takeReviews(msg.load); err != nil {
			m.errBar.text = "review queue: " + err.Error()
		}
	}
	if msg.err != nil {
		m.errBar.text = "review queue: " + msg.err.Error()
	}
	if m.batch.members == nil {
		m.batch.members = map[string]bool{}
	}
	if m.batch.held == nil {
		m.batch.held = map[string]reviewHold{}
	}
	if msg.kind == batchTopUp {
		m.batch.toppedAt, m.batch.cleared = time.Now(), false
	}
	m.pruneReviewBatch()
	if !msg.health.OK {
		reason := msg.health.Reason
		if reason == "" {
			reason = "GitHub did not answer"
		}
		m.batch.failure = reason
		m.batch.retryAfter = msg.health.RetryAfter
		if m.batch.retryAfter.IsZero() {
			m.batch.retryAfter = time.Now().Add(reviewBatchRetry)
		}
		batch := len(m.reviewBatch())
		logging.Warn("review batch not checked", "reason", reason, "batch", batch)
		m.errBar.text = "review batch not checked with GitHub: " + reason + "; keeping the current " + countOf(batch, "pull request")
		m.rebuildRows()
		return tea.Batch(reread, m.keepReviewsAhead())
	}
	m.batch.failure, m.batch.retryAfter = "", time.Time{}
	m.batch.cleared = msg.kind == batchTopUp && msg.dismissed > 0
	size := m.cfg.Integrations.Reviews.BatchSize()
	room := size - len(m.reviewBatch())
	admitted := 0
	for _, r := range msg.asked {
		key := prKey(r)
		pr, ok := msg.prs[liveKey(r)]
		if !ok {
			// Not answered for this one: it stays where it was.
			continue
		}
		if pr.Done() {
			delete(m.batch.members, key)
			delete(m.batch.held, key)
			continue
		}
		if why := liveHeld(pr); why != "" {
			m.batch.held[key] = reviewHold{why: why, at: time.Now()}
			if m.batch.members[key] {
				delete(m.batch.members, key)
				room++
			}
			continue
		}
		delete(m.batch.held, key)
		if m.batch.members[key] || msg.kind == batchSweep || room <= 0 {
			continue
		}
		if !slices.ContainsFunc(m.reviews, func(ask store.ReviewRequest) bool { return prKey(ask) == key && ask.Open() }) {
			continue
		}
		m.batch.members[key] = true
		room--
		admitted++
	}
	if msg.kind == batchRefresh || admitted > 0 || msg.dismissed > 0 {
		batch, backlog := m.reviewBatchCounts()
		note := countOf(batch, "pull request") + " in the review batch · " + strconv.Itoa(backlog) + " in the backlog"
		if msg.dismissed > 0 {
			note += " · " + countOf(msg.dismissed, "merged or closed ask") + " cleared"
		}
		if msg.kind == batchRefresh {
			m.reportDone(note)
		} else {
			logging.Debug("review batch", "note", note)
		}
	}
	if msg.kind != batchSweep {
		m.batch.toppedLen = len(m.reviewBatch())
	}
	m.rebuildRows()
	return tea.Batch(reread, m.keepReviewsAhead())
}

// openReview opens a review for the operator: its page, looked at again on
// GitHub so a pull request merged or closed since leaves the queue, with its
// briefing session kept warm in the background, never focused.
func (m *Model) openReview(r store.ReviewRequest) tea.Cmd {
	return tea.Batch(m.openPullRequest(r), m.fetchPullRequest(r, true), m.keepReviewsAhead())
}
