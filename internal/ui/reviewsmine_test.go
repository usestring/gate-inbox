package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/prtime"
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

// Only the operator's own pull requests near the head of the queue are
// briefed; the rest wait until the queue moves up to them. With no timings
// recorded the window holds at prtime.Pinned, and look_ahead overrides it.
func TestMinePullRequestsAreBriefedJustInTime(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lookAhead int
		want      int
	}{
		{"sized", 0, prtime.Pinned},
		{"configured", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
			m.cfg.Integrations.Reviews.Tool = "claude"
			m.cfg.Integrations.Reviews.Directory = t.TempDir()
			m.cfg.Integrations.Reviews.Prompt = "Brief me on {head}"
			m.cfg.Integrations.Reviews.LookAhead = tc.lookAhead
			m.reviewQueue = true
			var mine []store.ReviewRequest
			for n := 1; n <= 8; n++ {
				mine = append(mine, mineReview(n, time.Duration(n)*time.Hour, false))
			}
			if _, err := m.store.UpsertReviewRequests(mine, smartNow); err != nil {
				t.Fatal(err)
			}
			if err := m.reloadReviewRequests(); err != nil {
				t.Fatal(err)
			}
			prepared, left, _, err := m.prepareReviews(false)
			if err != nil {
				t.Fatal(err)
			}
			if prepared != tc.want || left != 0 {
				t.Fatalf("prepared %d, left %d; want %d prepared and none left over", prepared, left, tc.want)
			}
			for _, r := range m.reviews {
				if briefed := r.SessionID != ""; briefed != (r.Number <= tc.want) {
					t.Errorf("#%d briefed = %v", r.Number, briefed)
				}
			}
		})
	}
}
