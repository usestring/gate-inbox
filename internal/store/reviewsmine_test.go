package store

import (
	"fmt"
	"testing"
	"time"
)

func mineAsk(number int, draft bool) ReviewRequest {
	return ReviewRequest{Repo: "o/r", Number: number, Trigger: TriggerMine, TriggerID: "author",
		Title: "mine", URL: fmt.Sprintf("https://github.com/o/r/pull/%d", number), Draft: draft}
}

// A pull request queued both because a session opened it and because the operator authored it is
// one row, the session's; a draft the session row hides is still listed through authorship.
func TestMineDefersToAnotherOpenAskOnThePullRequest(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	session := ReviewRequest{Repo: "o/r", Number: 1, Trigger: "session", TriggerID: "pr:o/r#1"}
	draftSession := ReviewRequest{Repo: "o/r", Number: 2, Trigger: "session", TriggerID: "pr:o/r#2", Draft: true}
	asks := []ReviewRequest{session, draftSession, mineAsk(1, false), mineAsk(2, true), mineAsk(3, false)}
	if _, err := s.UpsertReviewRequests(asks, now); err != nil {
		t.Fatal(err)
	}
	open, err := s.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for _, r := range open {
		if prev, dup := got[r.Number]; dup {
			t.Fatalf("#%d listed twice (%s and %s)", r.Number, prev, r.Trigger)
		}
		got[r.Number] = r.Trigger
	}
	want := map[int]string{1: "session", 2: TriggerMine, 3: TriggerMine}
	for n, trigger := range want {
		if got[n] != trigger {
			t.Errorf("#%d listed as %q, want %q (all %v)", n, got[n], trigger, got)
		}
	}
}

// A pull request the operator dismissed when a session opened it stays dismissed when authorship
// finds it.
func TestMineKeepsAnEarlierDismissal(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	session := ReviewRequest{Repo: "o/r", Number: 4, Trigger: "session", TriggerID: "pr:o/r#4"}
	if _, err := s.UpsertReviewRequests([]ReviewRequest{session}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPullRequestReviewState("o/r", 4, ReviewDismissed, "", "", now); err != nil {
		t.Fatal(err)
	}
	added, err := s.UpsertReviewRequests([]ReviewRequest{mineAsk(4, false)}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 0 {
		t.Fatalf("added %+v, want nothing new", added)
	}
	open, err := s.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 {
		t.Fatalf("open = %+v, want none", open)
	}
}

// A complete fetch retires the authored asks whose pull requests are no longer open, and only those.
func TestRetireMineReviewsDropsClosedPullRequests(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	other := ReviewRequest{Repo: "o/r", Number: 9, Trigger: "requested", TriggerID: "RR_1"}
	if _, err := s.UpsertReviewRequests([]ReviewRequest{mineAsk(1, false), mineAsk(2, false), other}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireMineReviews([]ReviewRequest{mineAsk(2, false)}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	open, err := s.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]bool{}
	for _, r := range open {
		got[r.Number] = true
	}
	if got[1] || !got[2] || !got[9] {
		t.Fatalf("open = %v, want #2 and #9 only", got)
	}
}
