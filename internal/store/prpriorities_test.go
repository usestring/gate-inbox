package store

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/priority"
)

// A pull request's own tier reaches every open ask on it, with no session
// behind the review, and clearing it puts the ask back at no tier.
func TestPullRequestPriorityReachesItsAsks(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	asks := []ReviewRequest{
		{Repo: "o/r", Number: 7, Trigger: "comment", TriggerID: "C_1"},
		{Repo: "o/r", Number: 7, Trigger: "requested", TriggerID: "R_1"},
		{Repo: "o/r", Number: 8, Trigger: "requested", TriggerID: "R_2"},
	}
	if _, err := s.UpsertReviewRequests(asks, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPullRequestPriority("o/r", 7, priority.High); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPullRequestPriority("o/r", 7, priority.Urgent); err != nil {
		t.Fatal(err)
	}
	open, err := s.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range open {
		want := priority.Unset
		if r.Number == 7 {
			want = priority.Urgent
		}
		if r.Priority != want {
			t.Fatalf("%s#%d %s: priority %q, want %q", r.Repo, r.Number, r.TriggerID, r.Priority, want)
		}
	}
	if err := s.SetPullRequestPriority("o/r", 7, priority.Unset); err != nil {
		t.Fatal(err)
	}
	if open, err = s.OpenReviewRequests(); err != nil {
		t.Fatal(err)
	}
	for _, r := range open {
		if r.Priority != priority.Unset {
			t.Fatalf("%s#%d after clearing: priority %q, want none", r.Repo, r.Number, r.Priority)
		}
	}
}
