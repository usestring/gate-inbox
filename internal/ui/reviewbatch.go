package ui

// The active review batch: the few pull requests the operator works through
// now. The review queue can hold hundreds of asks, many of them long merged,
// so only a small batch is active, as deep as what triage walks needs
// (reviewDepth): none for sessions alone, 5 for both, 10 for reviews alone, or
// reviews.batch when set. Everything else is a backlog the board shows only
// as a count. Prefetching and briefings cover the batch alone.
//
// Nothing enters the batch on the queue's word. A live look at GitHub comes
// first, one batched query per top-up: a merged or closed pull request leaves
// the queue, and a draft, a conflicting one, or one whose mergeability GitHub
// has not worked out yet stays in the backlog (the last is asked again a few
// seconds later, never assumed clean). Each pull request that leaves is
// replaced: a top-up runs whenever the batch is short, and runs again at once
// after one that admitted or cleared something, so a fill that found only two
// fit keeps going down the backlog until the batch is full. A pull request
// kept out waits out its hold rather than being asked again, so the looks
// move on to the next candidates. A pull request whose priority is raised
// enters at once, over the batch size
// if need be, and the operator can ask for a refresh. A member is never
// dropped for GitHub not knowing yet whether it merges, nor while its page
// is open. A look that fails or hits the rate
// limit keeps the batch as it is and says so: it never empties the batch and
// never admits a pull request it could not check. Between top-ups, a slice of
// the backlog is looked at on each poll, so dead asks leave the queue a few at
// a time rather than all at once.

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
)

const (
	// reviewBatchLook is the most pull requests one live look asks GitHub
	// about. Each is an alias in one GraphQL query.
	reviewBatchLook = 20
	// reviewBatchSweepEvery is how often a slice of the backlog is looked at.
	reviewBatchSweepEvery = 2 * time.Minute
	// reviewBatchRetry is how long a failed look waits when GitHub gave no
	// time to come back.
	reviewBatchRetry = 2 * time.Minute
	// reviewBatchTopUpEvery is how long a top-up that admitted and cleared
	// nothing waits before the next, so a backlog with nothing fit is not
	// asked about on every pass. One that did either looks again at once.
	reviewBatchTopUpEvery = 30 * time.Second
	// reviewHeldFor is how long a pull request kept out waits before it is
	// asked about again; one whose mergeability was unknown waits less.
	reviewHeldFor        = 5 * time.Minute
	reviewHeldUnknownFor = time.Minute
	// reviewUnknownReask is how long after an unknown answer the pull
	// requests that got it are asked about once more. GitHub usually works
	// mergeability out within seconds of the first ask, and waiting the full
	// hold would pass them over for worse-ranked ones.
	reviewUnknownReask = 5 * time.Second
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
	// toppedAt is when the last top-up landed, and moved whether it admitted
	// a pull request or took dead asks out of the queue: either way the next
	// candidates are worth a look at once.
	toppedAt time.Time
	moved    bool
	// depth is reviewDepth at the last pass; a deeper one fills at once.
	depth int
	// toppedLen is the batch's size once the last top-up landed; a batch
	// smaller than that has moved, and tops up at once.
	toppedLen int
	// failure is why the last look did not land, kept until one does.
	failure    string
	retryAfter time.Time
	sweptAt    time.Time
	sweep      int
	// ranks is each backlog pull request's priority rank at the last pass,
	// and promote those whose rank has risen since, waiting to be looked at
	// and admitted over the batch size.
	ranks   map[string]int
	promote map[string]bool
	// flagged is why GitHub now reads a member as unfit while its page is
	// open; it leaves the batch when the page closes.
	flagged map[string]string
	// reask is the pull requests GitHub answered unknown for, asked again as
	// the look they came from once reaskDue.
	reask     []store.ReviewRequest
	reaskKind batchLookKind
	reaskDue  bool
	// refreshQueued is an operator refresh asked for while a look ran.
	refreshQueued bool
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
	// reask marks the second ask after an unknown answer, which is not
	// asked again.
	reask bool
}

// reviewBatchReaskMsg is the moment to ask again about unknown answers.
type reviewBatchReaskMsg struct{}

type batchLookKind int

const (
	batchTopUp batchLookKind = iota
	batchRefresh
	batchSweep
	// batchPriority admits pull requests whose priority was raised, over
	// the batch size if need be.
	batchPriority
)

func prKey(r store.ReviewRequest) string { return r.Repo + "#" + strconv.Itoa(r.Number) }

// chooseReviews orders pull requests for entry to the batch, first first:
//
//  1. the priority assigned to it (its session's tier), highest first;
//  2. a review someone asked the operator for, on any of its asks, ahead of
//     other asks (the queue's one ask per pull request is the asked one;
//     see onePerPR);
//  3. checks not failing, ahead of failing;
//  4. newest ask first.
//
// It decides only what enters the batch. The order inside the batch is the
// queue's own.
func (m *Model) chooseReviews(a, b store.ReviewRequest) int {
	if rank := m.reviewPriority(a).Rank() - m.reviewPriority(b).Rank(); rank != 0 {
		return rank
	}
	if aa, ba := requested(a), requested(b); aa != ba {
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

// onePerPR is the open asks keep lets through, one per pull request, at its
// first ask's place in the queue. That one stands for the pull request, and
// is a review someone asked the operator for when any of its asks is, so the
// chooser ranks it as asked.
func (m *Model) onePerPR(keep func(key string) bool) []store.ReviewRequest {
	var out []store.ReviewRequest
	at := map[string]int{}
	for _, r := range m.reviews {
		key := prKey(r)
		if !r.Open() || !keep(key) {
			continue
		}
		i, seen := at[key]
		if !seen {
			at[key] = len(out)
			out = append(out, r)
			continue
		}
		if requested(r) && !requested(out[i]) {
			out[i] = r
		}
	}
	return out
}

func requested(r store.ReviewRequest) bool { return r.Trigger == string(forge.TriggerRequested) }

// reviewBatch is the active batch, one ask per pull request, in the order the
// queue hands them over.
func (m *Model) reviewBatch() []store.ReviewRequest {
	return m.onePerPR(func(key string) bool { return m.batch.members[key] })
}

// inReviewBatch reports whether r's pull request is in the active batch.
func (m *Model) inReviewBatch(r store.ReviewRequest) bool {
	return r.Open() && m.batch.members[prKey(r)]
}

// reviewBacklog is every pull request waiting outside the batch, one ask
// each, in the queue's order.
func (m *Model) reviewBacklog() []store.ReviewRequest {
	return m.onePerPR(func(key string) bool { return !m.batch.members[key] })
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

// reviewDepth is how many pull requests the batch holds for what triage
// walks. Sessions alone need no review prepared, so it is 0 there even with
// reviews.batch set; reviews.batch replaces the other two.
func (m *Model) reviewDepth() int {
	switch normalizeTriageContent(m.triageContent) {
	case triageContentSessions:
		return 0
	case triageContentReviews:
		return m.cfg.Integrations.Reviews.BatchSize(true)
	}
	return m.cfg.Integrations.Reviews.BatchSize(false)
}

// keepReviewBatch keeps the batch moving: a refresh the operator asked for
// during a look, a second ask after unknown answers, pull requests whose
// priority rose, a top-up while the batch is short, and otherwise the next
// slice of the backlog when one is due. It is cheap when none is: every work
// pass calls it.
func (m *Model) keepReviewBatch() tea.Cmd {
	if !m.reviewQueue || m.store == nil || !m.cfg.Integrations.Reviews.On() {
		return nil
	}
	m.pruneReviewBatch()
	m.notePromotions()
	if m.batch.checking {
		return nil
	}
	depth := m.reviewDepth()
	if depth > m.batch.depth {
		m.batch.moved = true
	}
	m.batch.depth = depth
	if m.batch.refreshQueued {
		return m.refillReviewBatch()
	}
	if time.Now().Before(m.batch.retryAfter) {
		return nil
	}
	if len(m.batch.reask) > 0 && m.batch.reaskDue {
		asked, kind := m.batch.reask, m.batch.reaskKind
		m.batch.reask, m.batch.reaskDue = nil, false
		if kind == batchTopUp {
			// The places held for them go to the next in line if GitHub still
			// does not know.
			for _, r := range m.batchCandidates(depth-len(m.reviewBatch()), false) {
				if !slices.ContainsFunc(asked, func(a store.ReviewRequest) bool { return prKey(a) == prKey(r) }) {
					asked = append(asked, r)
				}
			}
			slices.SortStableFunc(asked, m.chooseReviews)
		}
		return m.lookLiveWith(kind, asked, true)
	}
	if asked := m.promotedCandidates(); len(asked) > 0 && depth > 0 {
		return m.lookLive(batchPriority, asked)
	}
	batch := m.reviewBatch()
	topUpDue := m.batch.moved || len(batch) < m.batch.toppedLen || time.Since(m.batch.toppedAt) >= reviewBatchTopUpEvery
	if open := depth - len(batch) - len(m.batch.reask); open > 0 && topUpDue {
		if asked := m.batchCandidates(open, false); len(asked) > 0 {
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

// notePromotions records each backlog pull request's priority rank and marks
// the ones whose rank rose since the last pass, so the next look admits them.
// A pull request that arrives already prioritised counts as raised, so a full
// batch does not keep it waiting. The first pass only records ranks: the
// first fill already chooses by priority.
func (m *Model) notePromotions() {
	ranks := map[string]int{}
	first := m.batch.ranks == nil
	for _, r := range m.reviewBacklog() {
		key, rank := prKey(r), m.reviewPriority(r).Rank()
		ranks[key] = rank
		was, seen := m.batch.ranks[key]
		if !seen {
			was = priority.Unset.Rank()
		}
		if !first && rank < was {
			if m.batch.promote == nil {
				m.batch.promote = map[string]bool{}
			}
			m.batch.promote[key] = true
			// A raised priority is asked about now, whatever kept it out.
			delete(m.batch.held, key)
		}
	}
	m.batch.ranks = ranks
	for key := range m.batch.promote {
		if _, ok := ranks[key]; !ok {
			delete(m.batch.promote, key)
		}
	}
}

// promotedCandidates is the promoted pull requests due a look.
func (m *Model) promotedCandidates() []store.ReviewRequest {
	if len(m.batch.promote) == 0 {
		return nil
	}
	var out []store.ReviewRequest
	for _, r := range m.reviewBacklog() {
		if m.batch.promote[prKey(r)] && !m.heldNow(r) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, m.chooseReviews)
	return out[:min(len(out), reviewBatchLook)]
}

// refillReviewBatch is the operator's refresh: it looks again at the pull
// requests in the batch and tops it up to full, holds or no holds. It always
// says what it did, and ends by replacing the queue, so whatever reads
// m.reviews sees the result. A refresh asked for during a look runs once
// that look lands.
func (m *Model) refillReviewBatch() tea.Cmd {
	if !m.reviewQueue || m.store == nil {
		m.reportDone("review batch: the review queue is off")
		return nil
	}
	if m.batch.checking {
		m.batch.refreshQueued = true
		m.reportDone("review batch: checking with GitHub…")
		return nil
	}
	m.batch.refreshQueued = false
	m.pruneReviewBatch()
	batch := m.reviewBatch()
	asked := append(batch, m.batchCandidates(m.reviewDepth()-len(batch), true)...)
	if len(asked) == 0 {
		note := "review batch: nothing in the review queue to check"
		if m.reviewDepth() == 0 {
			note = "review batch: triage walks sessions alone, so no review is pulled in"
		}
		m.reportDone(note)
		return nil
	}
	m.batch.retryAfter = time.Time{}
	m.reportDone("review batch: checking " + countOf(len(asked), "pull request") + " with GitHub…")
	return m.lookLive(batchRefresh, asked)
}

// batchCandidates is the backlog's pull requests to look at for need places,
// in the order chooseReviews admits them. A few more are asked than there is
// room for, since some will be held. Unless anyHold, those kept out recently
// wait out their hold, and drafts the queue already knows of are left for the
// sweep.
func (m *Model) batchCandidates(need int, anyHold bool) []store.ReviewRequest {
	if need <= 0 {
		return nil
	}
	var out []store.ReviewRequest
	for _, r := range m.reviewBacklog() {
		if anyHold || (!r.Draft && !m.heldNow(r)) {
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
	return m.lookLiveWith(kind, asked, false)
}

func (m *Model) lookLiveWith(kind batchLookKind, asked []store.ReviewRequest, reask bool) tea.Cmd {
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
		msg := lookLiveOffLoop(st, clock, look, kind, asked)
		msg.reask = reask
		return msg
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
		m.batch.toppedAt, m.batch.moved = time.Now(), false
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
	if m.batch.flagged == nil {
		m.batch.flagged = map[string]string{}
	}
	size := m.reviewDepth()
	// Places held for a pending second ask stay held, or a top-up landing
	// first would give them away.
	room := size - len(m.reviewBatch()) - len(m.batch.reask)
	admitted := 0
	var unknown []store.ReviewRequest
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
			delete(m.batch.flagged, key)
			delete(m.batch.promote, key)
			continue
		}
		if why := liveHeld(pr); why != "" {
			if m.batch.members[key] {
				switch {
				case why == reviewHeldUnknown:
					// GitHub answers unknown after any push to the base
					// branch; that keeps a pull request out, never drops one
					// the operator is working through.
				case m.reviewPageOf(key):
					m.batch.flagged[key] = why
				default:
					delete(m.batch.members, key)
					delete(m.batch.flagged, key)
					m.batch.held[key] = reviewHold{why: why, at: time.Now()}
					room++
				}
				continue
			}
			m.batch.held[key] = reviewHold{why: why, at: time.Now()}
			if why == reviewHeldUnknown && !msg.reask && msg.kind != batchSweep {
				unknown = append(unknown, r)
				// Its place is kept for the second ask, so one ranked below
				// it does not take it.
				room--
			}
			continue
		}
		delete(m.batch.held, key)
		delete(m.batch.flagged, key)
		over := m.batch.promote[key] && msg.kind != batchSweep
		if m.batch.members[key] || msg.kind == batchSweep || (room <= 0 && !over) {
			continue
		}
		if !slices.ContainsFunc(m.reviews, func(ask store.ReviewRequest) bool { return prKey(ask) == key && ask.Open() }) {
			continue
		}
		m.batch.members[key] = true
		delete(m.batch.promote, key)
		room--
		admitted++
	}
	m.batch.moved = msg.kind == batchTopUp && (admitted > 0 || msg.dismissed > 0)
	var reask tea.Cmd
	if len(unknown) > 0 && len(m.batch.reask) > 0 {
		// A second ask is already pending: these join it at its time.
		for _, r := range unknown {
			if !slices.ContainsFunc(m.batch.reask, func(a store.ReviewRequest) bool { return prKey(a) == prKey(r) }) {
				m.batch.reask = append(m.batch.reask, r)
			}
		}
	} else if len(unknown) > 0 {
		kind := msg.kind
		if kind == batchRefresh {
			// The second ask fills places; the refresh has already reported.
			kind = batchTopUp
		}
		m.batch.reask, m.batch.reaskKind, m.batch.reaskDue = unknown, kind, false
		after := m.reviewAhead.after
		if after == nil {
			after = tea.Tick
		}
		reask = after(reviewUnknownReask, func(time.Time) tea.Msg { return reviewBatchReaskMsg{} })
	}
	if msg.kind == batchRefresh || admitted > 0 || msg.dismissed > 0 {
		batch, backlog := m.reviewBatchCounts()
		note := countOf(batch, "pull request") + " in the review batch · " + strconv.Itoa(backlog) + " in the backlog"
		if msg.dismissed > 0 {
			note += " · " + countOf(msg.dismissed, "merged or closed ask") + " cleared"
		}
		if msg.kind == batchRefresh {
			if admitted == 0 && batch < size {
				note += " · " + m.nothingFit(msg.asked, len(unknown) > 0)
			}
			m.reportDone(note)
		} else {
			logging.Debug("review batch", "note", note)
		}
	}
	if msg.kind != batchSweep {
		m.batch.toppedLen = len(m.reviewBatch())
	}
	m.rebuildRows()
	return tea.Batch(reread, reask, m.keepReviewsAhead())
}

// nothingFit is why a refresh admitted nothing: what kept the pull requests
// it asked about out, counted by reason.
func (m *Model) nothingFit(asked []store.ReviewRequest, reasking bool) string {
	counts := map[string]int{}
	var reasons []string
	for _, r := range asked {
		key := prKey(r)
		if m.batch.members[key] {
			continue
		}
		why := m.batch.held[key].why
		if why == "" {
			continue
		}
		if counts[why] == 0 {
			reasons = append(reasons, why)
		}
		counts[why]++
	}
	if len(reasons) == 0 {
		return "nothing else in the backlog is open on GitHub"
	}
	parts := make([]string, 0, len(reasons))
	for _, why := range reasons {
		parts = append(parts, strconv.Itoa(counts[why])+" "+why)
	}
	note := "nothing more fit: " + strings.Join(parts, ", ")
	if reasking {
		note += "; asking GitHub again shortly"
	}
	return note
}

// reviewPageOf reports whether the pull request page open is key's, even
// while its chat is in front.
func (m *Model) reviewPageOf(key string) bool {
	page := m.reviewPage()
	return page != nil && prKey(page.review) == key
}

// reviewFlagged is why GitHub now reads r's pull request, a member whose page
// is open, as unfit to review, or "".
func (m *Model) reviewFlagged(r store.ReviewRequest) string {
	return m.batch.flagged[prKey(r)]
}

// leaveFlaggedReview drops a member flagged while its page was open, once the
// page closes.
func (m *Model) leaveFlaggedReview(r store.ReviewRequest) {
	key := prKey(r)
	why, ok := m.batch.flagged[key]
	if !ok {
		return
	}
	delete(m.batch.flagged, key)
	delete(m.batch.members, key)
	if m.batch.held == nil {
		m.batch.held = map[string]reviewHold{}
	}
	m.batch.held[key] = reviewHold{why: why, at: time.Now()}
}

// openReview opens a review for the operator: its page, looked at again on
// GitHub so a pull request merged or closed since leaves the queue, with its
// briefing session kept warm in the background, never focused. With the
// setting on, each entry also opens the diff on GitHub; prefetching never
// does.
func (m *Model) openReview(r store.ReviewRequest) tea.Cmd {
	return tea.Batch(m.openPullRequest(r), m.fetchPullRequest(r, true), m.keepReviewsAhead(), m.autoOpenDiff(r))
}

// autoOpenDiff opens r's diff on GitHub when the operator turned that on.
func (m *Model) autoOpenDiff(r store.ReviewRequest) tea.Cmd {
	if url := reviewFilesURL(r); m.reviewAutoOpen && url != "" {
		return openLink(url)
	}
	return nil
}
