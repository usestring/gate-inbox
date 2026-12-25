package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// batchBoard is a review board of asks #1..#n, newest first, with a batch of
// size and briefings off, filled once.
func batchBoard(t *testing.T, n, size int) *Model {
	t.Helper()
	var asks []store.ReviewRequest
	for i := 1; i <= n; i++ {
		asks = append(asks, reviewAsk(i, time.Duration(i)*time.Hour))
	}
	m := aheadBoard(t, 0, asks, nil)
	m.cfg.Integrations.Reviews.Batch = size
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	return m
}

func batchNumbers(m *Model) []int {
	got := reviewNumbers(m.reviewBatch())
	slices.Sort(got)
	return got
}

// A pull request whose priority is raised while it waits in the backlog
// enters the batch on the next pass, over the batch size, and nothing already
// in the batch leaves for it.
func TestARaisedPriorityEntersTheBatchAtOnce(t *testing.T) {
	m := batchBoard(t, 6, 2)
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("batch %v, want the newest two", got)
	}
	author := store.Session{ID: "author", Name: "author", Tool: "claude", Cwd: "/tmp", CreatedAt: smartNow}
	if err := m.store.CreateSession(author); err != nil {
		t.Fatal(err)
	}
	m.sessions = append(m.sessions, author)
	late := reviewAsk(9, 9*time.Hour)
	late.OriginHints = []string{author.ID}
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{late}, smartNow); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	if slices.Contains(batchNumbers(m), 9) {
		t.Fatal("#9 entered before its priority was raised")
	}
	m.sessions[len(m.sessions)-1].Priority = priority.High
	runAhead(t, m, m.keepReviewsAhead())
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2, 9}) {
		t.Fatalf("batch %v after raising #9, want #1 and #2 kept and #9 added", got)
	}
}

// A pull request that reaches the backlog already prioritised, from the
// session it inherits a tier from, enters the batch on that pass rather than
// waiting for a top-up behind a full batch.
func TestAPrioritisedArrivalEntersTheBatchAtOnce(t *testing.T) {
	m := batchBoard(t, 6, 2)
	author := store.Session{ID: "author", Name: "author", Tool: "claude", Cwd: "/tmp", CreatedAt: smartNow, Priority: priority.High}
	if err := m.store.CreateSession(author); err != nil {
		t.Fatal(err)
	}
	m.sessions = append(m.sessions, author)
	late := reviewAsk(9, 9*time.Hour)
	late.OriginHints = []string{author.ID}
	if _, err := m.store.UpsertReviewRequests([]store.ReviewRequest{late}, smartNow); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	runAhead(t, m, m.keepReviewsAhead())
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2, 9}) {
		t.Fatalf("batch %v after a prioritised #9 arrived, want #1 and #2 kept and #9 added", got)
	}
}

// GitHub answers UNKNOWN after any push to the base branch. That keeps a
// pull request out of the batch but never drops one already in it. A
// confirmed conflict drops a member, except the one whose page is open, which
// is marked on its page and leaves when the page closes.
func TestUnknownMergeabilityKeepsTheBatch(t *testing.T) {
	m := batchBoard(t, 6, 3)
	before := batchNumbers(m)
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		return liveAnswer(refs, func(pr *forge.PR) { pr.MergeKnown, pr.Mergeable = false, false })
	}
	runAhead(t, m, m.refillReviewBatch())
	if got := batchNumbers(m); !slices.Equal(got, before) {
		t.Fatalf("batch %v after an unknown answer, want %v kept", got, before)
	}

	open := m.reviewBatch()[0]
	runAhead(t, m, m.openPullRequest(open))
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		return liveAnswer(refs, func(pr *forge.PR) { pr.Mergeable = false })
	}
	runAhead(t, m, m.refillReviewBatch())
	if got := batchNumbers(m); !slices.Equal(got, []int{open.Number}) {
		t.Fatalf("batch %v after conflicts, want only the open page's #%d", got, open.Number)
	}
	if page := landingText(m, open, 200); !strings.Contains(page, reviewHeldConflict) {
		t.Fatalf("open page does not say it now conflicts:\n%s", page)
	}
	m.closePullRequest()
	if got := batchNumbers(m); len(got) != 0 {
		t.Fatalf("batch %v once the page closed, want the conflicting one gone", got)
	}
	if got := m.reviewHeldReason(open); got != reviewHeldConflict {
		t.Fatalf("closed page's pull request held for %q, want %q", got, reviewHeldConflict)
	}
}

// The operator's refresh always reports: while a look runs it says so and
// runs once the look lands, and it asks about pull requests a recent look kept
// out instead of returning silently.
func TestRefreshingTheBatchAlwaysReports(t *testing.T) {
	m := batchBoard(t, 4, 2)
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		return liveAnswer(refs, func(pr *forge.PR) { pr.State = forge.PRDraft })
	}
	// The batch's two are dismissed, so everything left was just held.
	for _, r := range m.reviewBatch() {
		if err := m.store.SetPullRequestReviewState(r.Repo, r.Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	runAhead(t, m, m.loadReviews())
	if len(m.reviewBatch()) != 0 || m.reviewHeldReason(m.reviews[0]) != reviewHeldDraft {
		t.Fatalf("setup: batch %v, held %q", batchNumbers(m), m.reviewHeldReason(m.reviews[0]))
	}
	asked := 0
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		asked += len(refs)
		return liveAnswer(refs, func(pr *forge.PR) { pr.State = forge.PRDraft })
	}
	m.errBar.text = ""
	runAhead(t, m, m.refillReviewBatch())
	if asked == 0 {
		t.Fatal("the refresh did not ask GitHub about the held pull requests")
	}
	if !strings.Contains(m.errBar.text, "nothing more fit") || !strings.Contains(m.errBar.text, reviewHeldDraft) {
		t.Fatalf("refresh said %q, want why nothing fit", m.errBar.text)
	}

	m.batch.checking = true
	m.errBar.text = ""
	if cmd := m.refillReviewBatch(); cmd != nil || !strings.Contains(m.errBar.text, "checking") {
		t.Fatalf("refresh during a look said %q", m.errBar.text)
	}
	m.batch.checking = false
	asked = 0
	runAhead(t, m, m.keepReviewsAhead())
	if asked == 0 {
		t.Fatal("the refresh asked for during a look never ran")
	}
}

// An UNKNOWN answer is asked about once more a few seconds later, so the first
// fill takes the best-ranked pull requests rather than passing them over.
func TestUnknownMergeabilityIsAskedAgainSoon(t *testing.T) {
	var asks []store.ReviewRequest
	for i := 1; i <= 4; i++ {
		asks = append(asks, reviewAsk(i, time.Duration(i)*time.Hour))
	}
	m := aheadBoard(t, 0, asks, nil)
	m.cfg.Integrations.Reviews.Batch = 2
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	answers := map[int]int{}
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		return liveAnswer(refs, func(pr *forge.PR) {
			answers[pr.Number]++
			// #1 and #2 resolve on the second ask; #3 and #4 are ready.
			if pr.Number <= 2 && answers[pr.Number] == 1 {
				pr.MergeKnown, pr.Mergeable = false, false
			}
		})
	}
	runAhead(t, m, m.keepReviewsAhead())
	if answers[1] < 2 || answers[2] < 2 {
		t.Fatalf("asked %v times; want #1 and #2 asked again", answers)
	}
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("batch %v, want the newest two once GitHub worked them out", got)
	}
}

// A pull request with two asks, one of them someone asking the operator for
// review, ranks as asked whichever ask the queue lists first.
func TestAnyRequestedAskRanksThePullRequest(t *testing.T) {
	session := reviewAsk(1, 3*time.Hour)
	session.Trigger, session.TriggerID = "session", "s"
	requestedAsk := reviewAsk(1, time.Hour)
	requestedAsk.TriggerID = "reviewer"
	other := reviewAsk(2, time.Minute)
	other.Trigger, other.TriggerID = "session", "t"
	m := aheadBoard(t, 0, []store.ReviewRequest{session, requestedAsk, other}, nil)
	m.cfg.Integrations.Reviews.Batch = 1
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	if got := batchNumbers(m); !slices.Equal(got, []int{1}) {
		t.Fatalf("batch %v, want #1, which someone asked for", got)
	}
}

// The account chooser can take seconds to answer, so a briefing the board
// starts on its own asks it off the loop: neither the pass that picks the next
// briefing nor the launch that follows asks it on the loop.
func TestBriefingsAskTheToolChooserOffTheLoop(t *testing.T) {
	ask := reviewAsk(1, time.Hour)
	ask.HeadSHA = "h1"
	m := aheadBoard(t, 0, []store.ReviewRequest{ask}, nil)
	m.cfg.Integrations.Reviews.Tool = ""
	m.cfg.Integrations.Reviews.Tools = []string{"claude", "quietchat"}
	if err := m.store.SetSetting(store.AccountRoutingSetting, accounts.Extension); err != nil {
		t.Fatal(err)
	}
	asked := 0
	useToolChooser(t, func(req extension.ToolRequest) (string, error) {
		asked++
		return req.Candidates[0].Name, nil
	})
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	runAhead(t, m, m.keepReviewsAhead())
	m.cfg.Integrations.Reviews.Prepare = nil
	cmd := m.prepareNext(m.reviewBatch())
	if asked != 0 || cmd == nil {
		t.Fatalf("picking the briefing asked the chooser %d times on the loop", asked)
	}
	msg, ok := cmd().(reviewPrepMsg)
	if !ok || msg.tool != "claude" || asked != 1 {
		t.Fatalf("off-loop step gave %+v after %d asks, want claude chosen there", msg, asked)
	}
	updated, _ := m.Update(msg)
	*m = *updated.(*Model)
	if asked != 1 {
		t.Fatalf("the launch asked the chooser again on the loop (%d asks)", asked)
	}
	if got := briefed(m); !slices.Equal(got, []int{1}) {
		t.Fatalf("briefed %v, want #1", got)
	}
}
