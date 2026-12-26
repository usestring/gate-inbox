package ui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// aheadBoard is a board whose review queue holds asks, each with its page
// already fetched and open unless fetched leaves it out.
func aheadBoard(t *testing.T, lookAhead int, asks []store.ReviewRequest, fetched func(store.ReviewRequest) bool) *Model {
	t.Helper()
	m := buildModel(t)
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m.cfg.Integrations.Reviews.Tool = "claude"
	m.cfg.Integrations.Reviews.Directory = t.TempDir()
	m.cfg.Integrations.Reviews.Prompt = "Brief me on {head}"
	m.cfg.Integrations.Reviews.LookAhead = lookAhead
	m.reviewQueue = true
	// Triage walking sessions alone prepares no review ahead.
	m.triageContent = triageContentBoth
	if _, err := m.store.UpsertReviewRequests(asks, smartNow); err != nil {
		t.Fatal(err)
	}
	if err := m.reloadReviewRequests(); err != nil {
		t.Fatal(err)
	}
	// A scheduled look comes at once rather than after its wait.
	m.reviewAhead.after = func(_ time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		return func() tea.Msg { return fn(time.Now()) }
	}
	for _, r := range m.reviews {
		if fetched == nil || fetched(r) {
			cacheDetail(m, r, "OPEN")
		}
	}
	return m
}

func cacheDetail(m *Model, r store.ReviewRequest, state string) {
	cache := &m.reviewsPR().cache
	if cache.details == nil {
		cache.details = map[string]*forge.PRDetail{}
	}
	cache.details[prDetailKey(r)] = &forge.PRDetail{Repo: r.Repo, Number: r.Number, HeadSHA: r.HeadSHA,
		State: state, FetchedAt: time.Now()}
}

// runAhead runs cmd and every look-ahead command its answers return, the way
// the runtime runs what Update hands back. aheadBoard makes a scheduled look
// come at once, and nothing reaches GitHub: a live look is answered by
// m.livePRs and a page fetch is left unrun.
func runAhead(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 500 {
			t.Fatal("the look-ahead did not settle")
		}
		cmd, queue = queue[0], queue[1:]
		if cmd == nil {
			continue
		}
		switch msg := cmd().(type) {
		case nil:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case reviewPrepMsg, reviewsLoadedMsg, reviewPrepRetryMsg, reviewBatchCheckedMsg, reviewBatchReaskMsg:
			updated, next := m.Update(msg)
			*m = *updated.(*Model)
			queue = append(queue, next)
		}
	}
}

func briefed(m *Model) []int {
	var got []int
	for _, r := range m.reviews {
		if r.SessionID != "" {
			got = append(got, r.Number)
		}
	}
	return got
}

// Briefings start for the pull requests in the active batch, whoever asked,
// and for none in the backlog, however long the queue is. The batch holds
// reviews.batch, 5 when unset.
func TestReviewBriefingsStartOnlyForTheBatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		batch int
		want  int
	}{
		{"default", 0, config.DefaultReviewBatch},
		{"configured", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asks []store.ReviewRequest
			for n := 1; n <= 40; n++ {
				ask := reviewAsk(n, time.Duration(100-n)*time.Hour)
				ask.HeadSHA = "h" + strconv.Itoa(n)
				switch n % 3 {
				case 0:
					ask.Trigger, ask.TriggerID = "session", "s"
				case 1:
					ask.Trigger, ask.TriggerID = store.TriggerMine, "author"
				}
				asks = append(asks, ask)
			}
			m := aheadBoard(t, 0, asks, nil)
			m.cfg.Integrations.Reviews.Batch = tc.batch
			runAhead(t, m, m.keepReviewsAhead())
			if batch, backlog := m.reviewBatchCounts(); batch != tc.want || backlog != 40-tc.want {
				t.Fatalf("batch %d, backlog %d; want %d and %d", batch, backlog, tc.want, 40-tc.want)
			}
			got := briefed(m)
			if len(got) != tc.want {
				t.Fatalf("briefed %v, want the %d in the batch", got, tc.want)
			}
			for _, r := range m.reviews {
				if (r.SessionID != "") != m.inReviewBatch(r) {
					t.Fatalf("#%d briefed = %v, in the batch = %v", r.Number, r.SessionID != "", m.inReviewBatch(r))
				}
			}
		})
	}
}

// The batch takes the asks someone made of the operator first, then those
// with checks not failing, then the newest.
func TestReviewBatchChoosesAsksThenGreenThenNewest(t *testing.T) {
	mine := reviewAsk(1, time.Minute)
	mine.Trigger, mine.TriggerID = store.TriggerMine, "author"
	failing := reviewAsk(2, time.Hour)
	failing.Checks = string(forge.ChecksFailing)
	older, newer := reviewAsk(3, 3*time.Hour), reviewAsk(4, 2*time.Hour)
	m := aheadBoard(t, 0, []store.ReviewRequest{mine, failing, older, newer}, nil)
	m.cfg.Integrations.Reviews.Batch = 2
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	var got []int
	for _, r := range m.reviewBatch() {
		got = append(got, r.Number)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{3, 4}) {
		t.Fatalf("batch %v, want the asks with green checks, #3 and #4", got)
	}
}

// Nothing enters the batch on the queue's word: a merged or closed pull
// request leaves the queue, and a draft, a conflicting one, or one GitHub has
// not worked out yet stays in the backlog and says why.
func TestReviewBatchAdmitsOnlyWhatGitHubReadsAsReady(t *testing.T) {
	var asks []store.ReviewRequest
	for n := 1; n <= 6; n++ {
		ask := reviewAsk(n, time.Duration(n)*time.Hour)
		ask.HeadSHA = "h1"
		asks = append(asks, ask)
	}
	m := aheadBoard(t, 0, asks, nil)
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		return liveAnswer(refs, func(pr *forge.PR) {
			switch pr.Number {
			case 1:
				pr.State = forge.PRMerged
			case 2:
				pr.State = forge.PRClosed
			case 3:
				pr.State = forge.PRDraft
			case 4:
				pr.Mergeable = false
			case 5:
				pr.MergeKnown = false
			}
		})
	}
	runAhead(t, m, m.keepReviewsAhead())
	var queued, batch []int
	for _, r := range m.reviews {
		queued = append(queued, r.Number)
	}
	for _, r := range m.reviewBatch() {
		batch = append(batch, r.Number)
	}
	slices.Sort(queued)
	if !slices.Equal(queued, []int{3, 4, 5, 6}) {
		t.Fatalf("queued %v, want the merged and closed pull requests gone", queued)
	}
	if !slices.Equal(batch, []int{6}) {
		t.Fatalf("batch %v, want only #6", batch)
	}
	for n, want := range map[int]string{3: reviewHeldDraft, 4: reviewHeldConflict, 5: reviewHeldUnknown} {
		if got := m.reviewHeldReason(reviewAsk(n, 0)); got != want {
			t.Errorf("#%d held for %q, want %q", n, got, want)
		}
	}
	if got := briefed(m); !slices.Equal(got, []int{6}) {
		t.Fatalf("briefed %v, want #6 alone", got)
	}
}

// A live look that fails keeps the batch as it is and says so: it never
// empties the batch and never admits a pull request it could not check.
func TestAFailedLiveLookKeepsTheBatch(t *testing.T) {
	var asks []store.ReviewRequest
	for n := 1; n <= 6; n++ {
		asks = append(asks, reviewAsk(n, time.Duration(n)*time.Hour))
	}
	m := aheadBoard(t, 0, asks, nil)
	m.cfg.Integrations.Reviews.Batch = 2
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	before := m.reviewBatch()
	m.livePRs = func([]workspec.Ref) (map[string]forge.PR, forge.Health) {
		return nil, forge.Health{Reason: "GitHub rate limit reached", RetryAfter: time.Now().Add(time.Hour)}
	}
	// One leaves, so the batch would top up.
	if err := m.store.SetPullRequestReviewState(before[0].Repo, before[0].Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	runAhead(t, m, m.refillReviewBatch())
	after := m.reviewBatch()
	if len(after) != 1 || after[0].Number != before[1].Number {
		t.Fatalf("batch after a failed look = %v, want the one left, #%d", reviewNumbers(after), before[1].Number)
	}
	if !strings.Contains(m.errBar.text, "rate limit") || !strings.Contains(m.errBar.text, "keeping") {
		t.Fatalf("err bar %q; want the failure and that the batch is kept", m.errBar.text)
	}
	if cmd := m.keepReviewBatch(); cmd != nil {
		t.Fatal("a look was asked again before GitHub's retry time")
	}
}

// Each pull request that leaves the batch is replaced at once, rather than
// once the batch runs low.
func TestReviewBatchReplacesEachPullRequestAsItLeaves(t *testing.T) {
	var asks []store.ReviewRequest
	for n := 1; n <= 8; n++ {
		asks = append(asks, reviewAsk(n, time.Duration(n)*time.Hour))
	}
	m := aheadBoard(t, 0, asks, nil)
	m.cfg.Integrations.Reviews.Batch = 3
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	batch := m.reviewBatch()
	if len(batch) != 3 {
		t.Fatalf("batch %v, want 3", reviewNumbers(batch))
	}
	if err := m.store.SetPullRequestReviewState(batch[0].Repo, batch[0].Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	if got := reviewNumbers(m.reviewBatch()); len(got) != 3 || slices.Contains(got, batch[0].Number) {
		t.Fatalf("batch %v after #%d left, want it replaced at once", got, batch[0].Number)
	}
	if err := m.store.SetPullRequestReviewState(batch[1].Repo, batch[1].Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	if got := len(m.reviewBatch()); got != 3 {
		t.Fatalf("batch of %d after a second left, want it replaced again", got)
	}
}

// A pull request a board session opened reaches the queue through the
// poller, not a GitHub fetch, and is briefed from that pass with no fetch.
func TestSessionPullRequestsAreBriefedFromThePoll(t *testing.T) {
	ask := reviewAsk(7, time.Hour)
	ask.Trigger, ask.TriggerID, ask.HeadSHA = "session", "s", "h1"
	m := aheadBoard(t, 0, nil, nil)
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{ask}, smartNow); err != nil {
		t.Fatal(err)
	}
	cacheDetail(m, ask, "OPEN")
	updated, cmd := m.Update(workLoadedMsg{reviews: readReviews(m.store, m.reviewsClockOf(), true)})
	*m = *updated.(*Model)
	runAhead(t, m, cmd)
	if got := briefed(m); len(got) != 1 || got[0] != 7 {
		t.Fatalf("briefed %v after the poll, want #7; err %q held %q failed %v", got, m.errBar.text, m.reviewAhead.held, m.reviewAhead.failed)
	}
}

// No agent is spent on a pull request whose page has not been fetched: the
// board fetches it first, two at a time, and briefs it once the fetch
// reads it as open.
func TestReviewBriefingsWaitForTheFetch(t *testing.T) {
	var asks []store.ReviewRequest
	for n := 1; n <= 4; n++ {
		ask := reviewAsk(n, time.Duration(10-n)*time.Hour)
		ask.HeadSHA = "h1"
		asks = append(asks, ask)
	}
	m := aheadBoard(t, 4, asks, func(store.ReviewRequest) bool { return false })
	runAhead(t, m, m.keepReviewsAhead())
	if got := len(m.reviewsPR().cache.fetching); got != reviewPrefetchInFlight {
		t.Fatalf("%d fetches in flight, want %d", got, reviewPrefetchInFlight)
	}
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v before any page was fetched", got)
	}
}

// A pull request its page fetch finds merged or closed leaves the queue
// before an agent is spent on it, and the batch takes the next one instead.
func TestClosedPullRequestsLeaveTheQueueUnbriefed(t *testing.T) {
	first, second := reviewAsk(1, 2*time.Hour), reviewAsk(2, time.Hour)
	first.HeadSHA, second.HeadSHA = "h1", "h2"
	m := aheadBoard(t, 1, []store.ReviewRequest{first, second}, func(r store.ReviewRequest) bool { return r.Number == 2 })
	m.batch.members = map[string]bool{prKey(first): true}
	m.batch.toppedLen, m.batch.toppedAt = 1, time.Now()
	m.reviewsPR().cache.fetching = map[string]bool{prDetailKey(first): true}
	updated, cmd := m.Update(prDetailMsg{key: prDetailKey(first), previousHead: "h1", health: forge.Health{OK: true},
		detail: &forge.PRDetail{Repo: first.Repo, Number: 1, HeadSHA: "h1", State: "MERGED", FetchedAt: time.Now()}})
	*m = *updated.(*Model)
	runAhead(t, m, cmd)
	for _, r := range m.reviews {
		if r.Number == 1 {
			t.Fatalf("the merged pull request is still queued: %+v", r)
		}
	}
	if got := briefed(m); len(got) != 1 || got[0] != 2 {
		t.Fatalf("briefed %v, want #2 once #1 left", got)
	}
}

// A briefing that could not start says why, and is not started again on
// every pass.
func TestReviewBriefingFailureIsKept(t *testing.T) {
	ask := reviewAsk(1, time.Hour)
	ask.HeadSHA = "h1"
	m := aheadBoard(t, 1, []store.ReviewRequest{ask}, nil)
	m.cfg.Integrations.Reviews.Directory = "/nonexistent/review/dir"
	runAhead(t, m, m.keepReviewsAhead())
	reason, failed := m.prepFailure(m.reviews[0])
	if !failed || !strings.Contains(reason, "does not exist") {
		t.Fatalf("failure = %q, %v; want the missing directory named", reason, failed)
	}
	if _, ok := m.prepCandidate(m.reviewBatch()); ok {
		t.Fatal("the failed briefing is a candidate again at once")
	}
	if state, why, _ := m.briefing(m.reviews[0]); state != briefingFailed || !strings.Contains(why, "does not exist") {
		t.Fatalf("the page says %s: %q; want the failure and why", state, why)
	}
}

// Over the warm ceiling no briefing starts, and the board says why.
func TestReviewBriefingsHoldOverTheMemoryCeiling(t *testing.T) {
	ask := reviewAsk(1, time.Hour)
	ask.HeadSHA = "h1"
	m := aheadBoard(t, 1, []store.ReviewRequest{ask}, nil)
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 24 << 30, MemPercent: 95}
	m.triageWarm.sensitivity = "high"
	runAhead(t, m, m.keepReviewsAhead())
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v over the ceiling", got)
	}
	if m.reviewAhead.held != triageWarmCeiling {
		t.Fatalf("held = %q, want %q", m.reviewAhead.held, triageWarmCeiling)
	}
	if _, why, _ := m.briefing(m.reviews[0]); !strings.Contains(why, triageWarmCeiling) {
		t.Fatalf("the page says %q; want the hold named", why)
	}
}
