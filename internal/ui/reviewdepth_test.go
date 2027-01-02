package ui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/workspec"
)

// depthBoard is a board with n asks, #1 the newest, each on its own head,
// whose triage walks content.
func depthBoard(t *testing.T, n int, content string) *Model {
	t.Helper()
	var asks []store.ReviewRequest
	for i := 1; i <= n; i++ {
		ask := reviewAsk(i, time.Duration(i)*time.Hour)
		ask.HeadSHA = "h" + strconv.Itoa(i)
		asks = append(asks, ask)
	}
	m := aheadBoard(t, 0, asks, nil)
	m.triageContent = content
	return m
}

// recordLooks answers the batch's live looks through edit and keeps the
// numbers each look asked about.
func recordLooks(m *Model, edit func(*forge.PR)) *[][]int {
	looks := &[][]int{}
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		var asked []int
		for _, ref := range refs {
			asked = append(asked, ref.Number)
		}
		*looks = append(*looks, asked)
		return liveAnswer(refs, edit)
	}
	// The backlog's slow sweep is its own cadence, not what these test.
	m.batch.sweptAt = time.Now()
	return looks
}

// askedTwice is a pull request two looks both asked about, or 0.
func askedTwice(looks [][]int) int {
	seen := map[int]bool{}
	for _, look := range looks {
		for _, n := range look {
			if seen[n] {
				return n
			}
			seen[n] = true
		}
	}
	return 0
}

// How many reviews are prepared ahead depends on what triage walks: none
// for sessions alone, 2 for both, 10 for reviews alone. reviews.batch
// replaces the 2 and the 10, never the 0.
func TestReviewDepthFollowsWhatTriageWalks(t *testing.T) {
	for _, tc := range []struct {
		content string
		batch   int
		want    int
	}{
		{triageContentSessions, 0, 0},
		{triageContentSessions, 7, 0},
		{triageContentBoth, 0, 2},
		{triageContentBoth, 7, 7},
		{triageContentReviews, 0, 10},
		{triageContentReviews, 7, 7},
	} {
		t.Run(tc.content+"/"+strconv.Itoa(tc.batch), func(t *testing.T) {
			m := depthBoard(t, 30, tc.content)
			m.cfg.Integrations.Reviews.Batch = tc.batch
			runAhead(t, m, m.keepReviewsAhead())
			if got := m.reviewDepth(); got != tc.want {
				t.Fatalf("depth %d, want %d", got, tc.want)
			}
			if batch, _ := m.reviewBatchCounts(); batch != tc.want {
				t.Fatalf("batch of %d, want %d", batch, tc.want)
			}
			if got := briefed(m); len(got) != tc.want {
				t.Fatalf("briefed %v, want %d", got, tc.want)
			}
		})
	}
}

// With triage walking sessions alone, nothing is fetched or briefed ahead,
// even for pull requests already in the batch, and the briefing says why.
func TestSessionsOnlyTriagePreparesNoReview(t *testing.T) {
	for _, content := range []string{triageContentSessions, triageContentBoth} {
		t.Run(content, func(t *testing.T) {
			m := depthBoard(t, 3, content)
			m.reviewsPR().cache.details = nil
			batchEveryReview(m)
			m.batch.checking = true // hold the batch as it stands
			m.keepReviewsAhead()
			fetching := len(m.reviewsPR().cache.fetching)
			if content == triageContentSessions && fetching != 0 {
				t.Fatalf("fetched %d pages ahead while triage walks sessions alone", fetching)
			}
			if content == triageContentBoth && fetching == 0 {
				t.Fatal("fetched no page ahead while triage walks both")
			}
		})
	}
	m := depthBoard(t, 3, triageContentSessions)
	runAhead(t, m, m.keepReviewsAhead())
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v while triage walks sessions alone", got)
	}
	if _, why, _ := m.briefing(m.reviews[0]); !strings.Contains(why, "triage walks sessions alone") {
		t.Fatalf("briefing reads %q, want it to say triage walks sessions alone", why)
	}
}

// A refresh while triage walks sessions alone pulls nothing in, and says why
// rather than calling a full backlog empty.
func TestARefreshWhileTriageWalksSessionsSaysWhyNoneIsPulledIn(t *testing.T) {
	m := depthBoard(t, 3, triageContentSessions)
	runAhead(t, m, m.refillReviewBatch())
	if len(m.reviewBatch()) != 0 {
		t.Fatalf("batch %v, want none while triage walks sessions alone", m.reviewBatch())
	}
	if !strings.Contains(m.errBar.done, "triage walks sessions alone") {
		t.Fatalf("refresh reported %q, want it to say triage walks sessions alone", m.errBar.done)
	}
}

// Switching triage to include reviews starts preparing them at once, all
// the depth's briefings together, without waiting for the next pass.
func TestSwitchingTriageToReviewsPreparesAtOnce(t *testing.T) {
	m := depthBoard(t, 30, triageContentSessions)
	runAhead(t, m, m.keepReviewsAhead())
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v before the switch", got)
	}
	runAhead(t, m, m.applyTriageContent(triageContentReviews))
	if got := briefed(m); len(got) != 10 {
		t.Fatalf("briefed %v on switching to reviews, want 10", got)
	}
}

// Switching triage back to sessions alone starts nothing new and keeps what
// is prepared, whatever reviews.batch says.
func TestSwitchingTriageToSessionsKeepsWhatIsPrepared(t *testing.T) {
	m := depthBoard(t, 30, triageContentReviews)
	m.cfg.Integrations.Reviews.Batch = 3
	runAhead(t, m, m.keepReviewsAhead())
	prepared := briefed(m)
	if len(prepared) != 3 {
		t.Fatalf("briefed %v, want 3", prepared)
	}
	runAhead(t, m, m.applyTriageContent(triageContentSessions))
	m.cfg.Integrations.Reviews.Batch = 6
	gone := m.reviewBatch()[0]
	if err := m.store.SetPullRequestReviewState(gone.Repo, gone.Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	for _, n := range briefed(m) {
		if !slices.Contains(prepared, n) {
			t.Fatalf("briefed #%d after switching to sessions alone", n)
		}
	}
	if got := len(briefed(m)); got != 2 {
		t.Fatalf("%d briefed after one of 3 left, want the other 2 kept", got)
	}
}

// Shrinking the depth stops new briefings but keeps the ones prepared: a
// batch over the new depth is not topped up as it drains.
func TestShrinkingTheDepthKeepsWhatIsPrepared(t *testing.T) {
	m := depthBoard(t, 30, triageContentReviews)
	runAhead(t, m, m.keepReviewsAhead())
	prepared := briefed(m)
	if len(prepared) != 10 {
		t.Fatalf("briefed %v, want 10", prepared)
	}
	runAhead(t, m, m.applyTriageContent(triageContentBoth))
	gone := m.reviewBatch()[0]
	if err := m.store.SetPullRequestReviewState(gone.Repo, gone.Number, store.ReviewDismissed, "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	runAhead(t, m, m.loadReviews())
	if batch, _ := m.reviewBatchCounts(); batch != 9 {
		t.Fatalf("batch of %d, want the 9 left and none added over the depth of 5", batch)
	}
	for _, n := range briefed(m) {
		if !slices.Contains(prepared, n) {
			t.Fatalf("briefed #%d after the depth shrank", n)
		}
	}
}

// Opening a review by hand prepares that one, even with triage walking
// sessions alone.
func TestOpeningAReviewByHandPreparesItWhileTriageWalksSessions(t *testing.T) {
	m := depthBoard(t, 5, triageContentSessions)
	runAhead(t, m, m.keepReviewsAhead())
	m.openReview(m.reviews[2])
	runAhead(t, m, m.keepReviewsAhead())
	if got, want := briefed(m), []int{m.reviews[2].Number}; !slices.Equal(got, want) {
		t.Fatalf("briefed %v, want only the review opened, %v", got, want)
	}
}

// Opening a pull request GitHub keeps out of the batch starts no briefing:
// for a conflict that session would merge the base and push.
func TestOpeningAHeldReviewByHandPreparesNothing(t *testing.T) {
	m := depthBoard(t, 5, triageContentSessions)
	runAhead(t, m, m.keepReviewsAhead())
	m.batch.held = map[string]reviewHold{prKey(m.reviews[2]): {why: reviewHeldConflict, at: time.Now()}}
	m.openReview(m.reviews[2])
	runAhead(t, m, m.keepReviewsAhead())
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v, want none for a pull request held for a conflict", got)
	}
}

// A top-up that GitHub answers with too few ready looks again past the
// ones it held, at once, until the batch is full; none is asked twice.
func TestTheBatchLooksPastHeldPullRequestsUntilFull(t *testing.T) {
	m := depthBoard(t, 30, triageContentBoth)
	m.cfg.Integrations.Reviews.Batch = 5 // room to look past held ones
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	looks := recordLooks(m, func(pr *forge.PR) {
		if pr.Number > 2 && pr.Number <= 15 {
			pr.Mergeable = false
		}
	})
	sizes := []int{}
	look := m.livePRs
	m.livePRs = func(refs []workspec.Ref) (map[string]forge.PR, forge.Health) {
		sizes = append(sizes, len(m.reviewBatch()))
		return look(refs)
	}
	runAhead(t, m, m.keepReviewsAhead())
	if len(*looks) < 2 || sizes[1] != 2 {
		t.Fatalf("looks %v with batch sizes %v, want a second look once the first admitted 2", *looks, sizes)
	}
	if n := askedTwice(*looks); n != 0 {
		t.Fatalf("#%d asked twice across %v", n, *looks)
	}
	if got := batchNumbers(m); len(got) != 5 {
		t.Fatalf("batch %v, want it filled to 5", got)
	}
}

// When GitHub holds every candidate, the top-up stops rather than asking
// again at once, and its next turn asks only pull requests not yet asked.
func TestABatchWithEveryCandidateHeldStopsCleanly(t *testing.T) {
	m := depthBoard(t, 30, triageContentBoth)
	m.cfg.Integrations.Reviews.Batch = 5 // room to look past held ones
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	looks := recordLooks(m, func(pr *forge.PR) { pr.Mergeable = false })
	runAhead(t, m, m.keepReviewsAhead())
	if len(*looks) != 1 {
		t.Fatalf("looks %v, want one before the top-up's wait", *looks)
	}
	if cmd := m.keepReviewBatch(); cmd != nil {
		t.Fatal("asked again at once after a look that admitted nothing")
	}
	for range 2 {
		m.batch.toppedAt = time.Now().Add(-reviewBatchTopUpEvery)
		runAhead(t, m, m.keepReviewsAhead())
	}
	if n := askedTwice(*looks); n != 0 {
		t.Fatalf("#%d asked twice across %v", n, *looks)
	}
	if len(*looks) != 2 {
		t.Fatalf("looks %v, want a second for the rest and none once every one was held", *looks)
	}
	if got := batchNumbers(m); len(got) != 0 {
		t.Fatalf("batch %v, want it empty", got)
	}
}

// Triage passes over a review whose briefing is not written for its head
// while other work is ready, unless the review has a priority assigned.
func TestTriagePassesOverAReviewStillBeingBriefed(t *testing.T) {
	m := smartFleet(t,
		smartSess("fresh", status.Finished, time.Minute),
		smartSess("stale", status.Finished, 3*time.Hour),
	)
	showBoth(m)
	ask := reviewAsk(1, time.Hour)
	ask.HeadSHA = "h1"
	m.reviews = []store.ReviewRequest{ask}
	batchEveryReview(m)
	m.rebuildRows()
	for _, tc := range []struct {
		name string
		edit func(*store.ReviewRequest)
		want []string
	}{
		{"unbriefed", func(*store.ReviewRequest) {}, []string{"fresh", "stale", "#1"}},
		{"briefed", func(r *store.ReviewRequest) { r.Brief = &store.PRBrief{HeadSHA: "h1"} }, []string{"fresh", "#1", "stale"}},
		{"briefed for an older head", func(r *store.ReviewRequest) { r.Brief = &store.PRBrief{HeadSHA: "h0"} }, []string{"fresh", "stale", "#1"}},
		{"prioritized", func(r *store.ReviewRequest) { r.OriginSession = &store.Session{Priority: priority.High} }, []string{"#1", "fresh", "stale"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ask
			tc.edit(&r)
			m.reviews = []store.ReviewRequest{r}
			if got := reviewDrain(m); !slices.Equal(got, tc.want) {
				t.Fatalf("drain = %v, want %v", got, tc.want)
			}
		})
	}
}

// A top-up that admits some and gets an unknown answer for a better-ranked
// one keeps that one's place through the next top-up, which fills only the
// places still open.
func TestAnUnknownAnswerKeepsItsPlaceThroughTheNextTopUp(t *testing.T) {
	m := depthBoard(t, 30, triageContentBoth)
	m.cfg.Integrations.Reviews.Batch = 5 // room to look past held ones
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	firstAsk := true
	looks := recordLooks(m, func(pr *forge.PR) {
		if pr.Number == 1 && firstAsk {
			firstAsk = false
			pr.MergeKnown, pr.Mergeable = false, false
		}
	})
	runAhead(t, m, m.keepReviewsAhead())
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("batch %v after looks %v, want #1 to #5 with #1 kept its place", got, *looks)
	}
}

// A second top-up that gets an unknown answer while an earlier one's second
// ask is pending adds to it: both keep their places and are asked again.
func TestUnknownAnswersFromTwoTopUpsBothKeepTheirPlaces(t *testing.T) {
	m := depthBoard(t, 30, triageContentBoth)
	m.cfg.Integrations.Reviews.Batch = 5 // room to look past held ones
	m.cfg.Integrations.Reviews.Prepare = new(bool)
	asked := map[int]int{}
	looks := recordLooks(m, func(pr *forge.PR) {
		asked[pr.Number]++
		switch {
		case (pr.Number == 1 || pr.Number == 16) && asked[pr.Number] == 1:
			pr.MergeKnown, pr.Mergeable = false, false
		case pr.Number > 2 && pr.Number < 16:
			pr.Mergeable = false
		}
	})
	runAhead(t, m, m.keepReviewsAhead())
	if got := batchNumbers(m); !slices.Equal(got, []int{1, 2, 16, 17, 18}) {
		t.Fatalf("batch %v after looks %v, want #1 and #16 kept their places beside #2, #17 and #18", got, *looks)
	}
}

// Opening a pull request the queue last recorded as conflicting starts no
// briefing before a look has checked it, and its page says why.
func TestOpeningAReviewRecordedAsConflictingPreparesNothing(t *testing.T) {
	m := depthBoard(t, 5, triageContentSessions)
	runAhead(t, m, m.keepReviewsAhead())
	m.reviews[2].Conflicting = true
	m.openReview(m.reviews[2])
	runAhead(t, m, m.keepReviewsAhead())
	if got := briefed(m); len(got) != 0 {
		t.Fatalf("briefed %v, want none for a pull request recorded as conflicting", got)
	}
	if page := landingText(m, m.reviews[2], 200); !strings.Contains(page, "conflict") {
		t.Fatalf("page does not say why there is no briefing:\n%s", page)
	}
}
