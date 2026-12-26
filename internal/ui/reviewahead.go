package ui

// The pull requests in the active review batch (reviewbatch.go) are made
// ready before the operator reaches them, so entering one shows what it needs
// at once. Two things are kept ready for each:
//
//   - its page: the description, diff, checks and threads, fetched from GitHub
//     off the loop a few at a time, again when the head moves, and every few
//     minutes while it waits so its checks stay current. No agent is needed.
//   - its briefing: a review session started in the background. That is an
//     agent, so it starts only once the page's fetch has read the pull request
//     as open, and each start takes its turn in the relaunch queue and holds
//     while the host is short of memory, as triage's warm pass does.
//
// Only the batch is made ready, as deep as triage now walks reviews
// (reviewDepth), plus the page the operator has open; never the backlog
// behind it. A shallower depth starts nothing new but keeps what is already
// prepared. It is kept on every work pass and poll, whenever the queue moves,
// whatever brought the asks in (a GitHub fetch, or the poller finding a pull
// request a session opened), and at once when triage starts walking reviews.

import (
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	// reviewPrefetchInFlight is how many page fetches run at once. Each is
	// a GraphQL query and a files listing, so a burst would spend the
	// operator's GitHub budget for nothing they have reached yet.
	reviewPrefetchInFlight = 2
	// reviewPrefetchRefresh is how old a waiting page may get before it is
	// fetched again, for checks and threads that move without the head.
	reviewPrefetchRefresh = 5 * time.Minute
	// reviewPrefetchRetry is how long a failed fetch waits before the
	// board tries it again. The page's own refresh key does not wait.
	reviewPrefetchRetry = 2 * time.Minute
	// reviewPrepRetry is how long a briefing that could not start waits
	// before the board tries it again on the same head.
	reviewPrepRetry = 5 * time.Minute
)

// reviewAhead is the state of making the batch ready.
type reviewAhead struct {
	// asking is held while a look at the relaunch queue runs, as triage's
	// warm pass holds its own (triageWarm.asking).
	asking     *atomic.Bool
	retryArmed bool
	// failed is each briefing that could not start, by pull request and
	// head, with why; the page says so rather than leave it waiting.
	failed map[string]reviewPrepFailure
	// held is why the next briefing in the batch is not starting now, while
	// it is not: the host short of memory, or the queue not yet giving it a
	// turn.
	held string
	// after schedules the next look; nil is tea.Tick. A test answers at once.
	after func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
}

type reviewPrepFailure struct {
	reason string
	at     time.Time
}

// reviewPrepMsg is the relaunch queue's answer for the briefing of the pull
// request at key.
type reviewPrepMsg struct {
	key   string
	slot  launchpace.Slot
	wait  time.Duration
	err   error
	pacer *launchpace.Pacer
	// tool and model are the CLI the briefing runs on, chosen off the loop
	// once the turn was given; toolErr is why none could be.
	tool, model string
	toolErr     error
}

// reviewPrepRetryMsg is the next look at the briefings the batch is missing.
type reviewPrepRetryMsg struct{}

const reviewPrepBusy = "the launch queue is busy"

// keepReviewsAhead keeps the active batch topped up, and fetches the pages
// and starts the briefings it is missing. It is cheap when nothing is: every
// work pass calls it.
func (m *Model) keepReviewsAhead() tea.Cmd {
	if !m.reviewQueue || m.store == nil || !m.cfg.Integrations.Reviews.On() || len(m.reviews) == 0 {
		return nil
	}
	keep := m.keepReviewBatch()
	ahead := m.reviewsToPrepare()
	return tea.Batch(keep, m.prefetchReviews(ahead), m.prepareNext(ahead))
}

// reviewsToPrepare is what gets a page fetched and a briefing started: the
// batch as deep as reviewDepth, and the pull request whose page the operator
// opened by hand unless GitHub keeps it out of the batch or the queue last
// recorded it as conflicting, since a briefing on a conflict merges the base
// and pushes. A batch left deeper than reviewDepth
// by a change of what triage walks keeps the briefings it has, but those past
// the depth start no more and are fetched no more.
func (m *Model) reviewsToPrepare() []store.ReviewRequest {
	batch := m.reviewBatch()
	ahead := batch[:min(len(batch), m.reviewDepth())]
	if page := m.reviewPage(); page != nil {
		r := m.queuedReview(page.review)
		key := prKey(r)
		held := r.Draft || r.Conflicting || m.reviewHeldReason(r) != ""
		if r.Open() && !held && !slices.ContainsFunc(ahead, func(a store.ReviewRequest) bool { return prKey(a) == key }) {
			ahead = append([]store.ReviewRequest{r}, ahead...)
		}
	}
	return ahead
}

// prefetchReviews fetches the page of each pull request in ahead that has
// none for its head, or one gone old, at most reviewPrefetchInFlight at once.
func (m *Model) prefetchReviews(ahead []store.ReviewRequest) tea.Cmd {
	view := m.reviewsPR()
	cache := &view.cache
	inFlight := len(cache.fetching)
	now := time.Now()
	var cmds []tea.Cmd
	for _, r := range ahead {
		if inFlight >= reviewPrefetchInFlight {
			break
		}
		r.HeadSHA = m.reviewHead(r)
		key := prDetailKey(r)
		if cache.fetching[key] {
			continue
		}
		if at, ok := cache.failedAt[key]; ok && now.Sub(at) < reviewPrefetchRetry {
			continue
		}
		detail := cache.details[key]
		if detail != nil && now.Sub(detail.FetchedAt) < reviewPrefetchRefresh {
			continue
		}
		if cmd := m.fetchPullRequest(r, detail != nil); cmd != nil {
			cmds = append(cmds, cmd)
			inFlight++
		}
	}
	view.prune(m.reviews)
	return tea.Batch(cmds...)
}

// prune drops every fetched page whose pull request has left the queue,
// except the one open, so a long-running board does not keep every diff it
// ever read.
func (v *reviewsView) prune(open []store.ReviewRequest) {
	if len(v.cache.details) == 0 {
		return
	}
	keep := map[string]bool{}
	for _, r := range open {
		keep[r.Repo+"#"+strconv.Itoa(r.Number)] = true
	}
	if v.page != nil {
		keep[v.page.review.Repo+"#"+strconv.Itoa(v.page.review.Number)] = true
	}
	for key, detail := range v.cache.details {
		if !keep[detail.Repo+"#"+strconv.Itoa(detail.Number)] {
			delete(v.cache.details, key)
		}
	}
}

// prepCandidate is the next pull request in ahead to brief: waiting with no
// review session ever started on it, its page fetched for this head and read
// as open, and not one whose start just failed. A pull request whose page is
// not fetched yet waits for it, so no agent is spent on one that has merged
// or closed: that fetch takes it out of the queue instead.
func (m *Model) prepCandidate(ahead []store.ReviewRequest) (store.ReviewRequest, bool) {
	cache := &m.reviewsPR().cache
	for _, r := range ahead {
		if r.State != store.ReviewPending || m.briefingStarted(r) {
			continue
		}
		r.HeadSHA = m.reviewHead(r)
		key := prDetailKey(r)
		if f, ok := m.reviewAhead.failed[key]; ok && time.Since(f.at) < reviewPrepRetry {
			continue
		}
		if detail := cache.details[key]; detail == nil || !detail.Open() {
			continue
		}
		return r, true
	}
	return store.ReviewRequest{}, false
}

// briefingStarted reports whether r's pull request has a briefing for its
// head, or a session writing one. A session that ended on this head without a
// brief is the operator's to restart: starting it again on every pass would
// loop an agent that fails the same way each time. One started on an older
// head is not, so a push gets a fresh briefing.
func (m *Model) briefingStarted(r store.ReviewRequest) bool {
	head := m.reviewHead(r)
	if r.Brief != nil && !r.Brief.OutdatedFor(head) {
		return true
	}
	if sess, _ := m.reviewSession(r); sess != nil {
		return true
	}
	for _, ask := range m.reviews {
		if ask.Repo == r.Repo && ask.Number == r.Number && ask.SessionID != "" && !briefingStale(ask.SessionHead, head) {
			return true
		}
	}
	return false
}

// prepareNext starts the next briefing the batch is missing, once the
// relaunch queue gives it a turn. Each start looks for the next, so the
// batch fills at the queue's pace rather than all at once.
func (m *Model) prepareNext(ahead []store.ReviewRequest) tea.Cmd {
	if !m.cfg.Integrations.Reviews.Prepares() {
		return nil
	}
	r, ok := m.prepCandidate(ahead)
	if !ok {
		m.reviewAhead.held = ""
		return nil
	}
	if !sessioncmd.HibernateWarmAllowed(m.triageWarm.sensitivity, m.snap) {
		m.holdPrep(triageWarmCeiling)
		return nil
	}
	pacer := m.relaunchPacer()
	if m.reviewAhead.asking == nil {
		m.reviewAhead.asking = new(atomic.Bool)
	}
	asking, key, choose := m.reviewAhead.asking, prDetailKey(r), m.reviewToolChoice()
	return func() tea.Msg {
		if !asking.CompareAndSwap(false, true) {
			return nil
		}
		defer asking.Store(false)
		msg := reviewPrepMsg{key: key, pacer: pacer}
		if pacer != nil {
			// The session has no id until it is spawned, so the turn is taken
			// for the pull request and handed to the session once it starts.
			msg.slot, msg.wait, msg.err = pacer.TryWarm("review:"+key, triageWarmAhead)
			if msg.err != nil {
				return msg
			}
		}
		// The chooser can take seconds per CLI, which the board must not
		// wait on while the operator types.
		msg.tool, msg.model, msg.toolErr = choose()
		return msg
	}
}

// finishReviewPrep starts the briefing the queue gave a turn, if it is still
// the next one the batch needs.
func (m *Model) finishReviewPrep(msg reviewPrepMsg) tea.Cmd {
	switch {
	case errors.Is(msg.err, launchpace.ErrBusy):
		m.holdPrep(reviewPrepBusy)
		return m.reviewPrepRetry(msg.wait)
	case errors.Is(msg.err, launchpace.ErrMemoryPressure):
		// Memory pressure waits for the next poll, as triage's warm pass does.
		m.holdPrep(triageWarmPressure)
		return nil
	case msg.err != nil:
		m.holdPrep("the launch queue refused it: " + msg.err.Error())
		return nil
	}
	r, ok := m.prepCandidate(m.reviewsToPrepare())
	if !ok || prDetailKey(r) != msg.key {
		if msg.pacer != nil {
			m.writePaceOffLoop(msg.slot.Cancel)
		}
		if !ok {
			return nil
		}
		return m.reviewPrepRetry(0)
	}
	return m.launchBriefing(r, msg)
}

// launchBriefing starts r's review session in the background. A start that
// fails is kept, with why, for the page to show, and the next in the batch is
// looked at.
func (m *Model) launchBriefing(r store.ReviewRequest, turn reviewPrepMsg) tea.Cmd {
	pr := r.Repo + "#" + strconv.Itoa(r.Number)
	// The batch admitted it on GitHub's word that it merges cleanly, so a
	// conflict flag the queue stored earlier is stale.
	r.Conflicting = false
	id, err := "", turn.toolErr
	if err == nil {
		id, err = m.launchReviewWith(r, turn.tool, turn.model, "")
	}
	if err == nil {
		err = m.store.AttachReviewSession(r.Repo, r.Number, id, r.HeadSHA, time.Now())
	}
	if turn.pacer != nil {
		slot, pacer := turn.slot, turn.pacer
		m.writePaceOffLoop(func() {
			slot.Cancel()
			if id != "" {
				// The session now holds the turn, so the next start waits
				// until it has settled, as a relaunch's would.
				pacer.Record(id)
			}
		})
	}
	if err != nil {
		if m.reviewAhead.failed == nil {
			m.reviewAhead.failed = map[string]reviewPrepFailure{}
		}
		m.reviewAhead.failed[prDetailKey(r)] = reviewPrepFailure{reason: err.Error(), at: time.Now()}
		logging.Warn("review briefing not started", "pull_request", pr, logging.Err(err))
		m.errBar.text = "review briefing for " + pr + " not started: " + err.Error()
		return m.reviewPrepRetry(0)
	}
	delete(m.reviewAhead.failed, prDetailKey(r))
	m.reviewAhead.held = ""
	m.editReviews(r.Repo, r.Number, attachSessionEdit(id, r.HeadSHA))
	// The queue shows the new session at once, so the next look finds the
	// next pull request; loadReviews reads the store again to confirm.
	return tea.Batch(m.loadReviews(), m.prepareNext(m.reviewsToPrepare()))
}

// holdPrep records why the next briefing is not starting, logged once per
// change of reason.
func (m *Model) holdPrep(reason string) {
	if reason != m.reviewAhead.held {
		logging.Debug("review briefing held", "reason", reason)
	}
	m.reviewAhead.held = reason
}

// reviewPrepRetry schedules the next look after wait, clamped as triage's
// warm retries are, unless one is already pending.
func (m *Model) reviewPrepRetry(wait time.Duration) tea.Cmd {
	if m.reviewAhead.retryArmed {
		return nil
	}
	m.reviewAhead.retryArmed = true
	wait = min(max(wait, triageWarmRetryMin), triageWarmRetryMax)
	after := m.reviewAhead.after
	if after == nil {
		after = tea.Tick
	}
	return after(wait, func(time.Time) tea.Msg { return reviewPrepRetryMsg{} })
}

// prepFailure is why r's briefing could not start on its current head, if it
// could not.
func (m *Model) prepFailure(r store.ReviewRequest) (string, bool) {
	r.HeadSHA = m.reviewHead(r)
	f, ok := m.reviewAhead.failed[prDetailKey(r)]
	return f.reason, ok
}
