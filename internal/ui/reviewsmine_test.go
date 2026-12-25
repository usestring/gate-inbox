package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

func mineReview(number int, age time.Duration, draft bool) store.ReviewRequest {
	return store.ReviewRequest{Repo: "example/api", Number: number, Trigger: store.TriggerMine,
		TriggerID: "author", State: store.ReviewPending, Draft: draft,
		TriggeredAt: smartNow.Add(-age), CreatedAt: smartNow}
}

func reviewNumbers(rs []store.ReviewRequest) []int {
	var got []int
	for _, r := range rs {
		got = append(got, r.Number)
	}
	return got
}

// The operator's own ready pull requests rank with everyone else's asks,
// newest first like a finished session, and their drafts come last, newest
// first.
func TestMinePullRequestsOrderReadyThenDraftsNewestFirst(t *testing.T) {
	m := smartFleet(t)
	m.replaceReviews([]store.ReviewRequest{
		mineReview(1, 5*time.Hour, false),
		mineReview(2, time.Minute, true),
		reviewAsk(3, 2*time.Hour),
		mineReview(4, 90*time.Minute, false),
		mineReview(5, 9*time.Hour, true),
		reviewAsk(6, time.Hour),
	})
	if got, want := reviewNumbers(m.reviews), []int{6, 4, 3, 1, 2, 5}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}
