package store

import (
	"testing"
	"time"
)

// A later brief replaces the earlier one, and a pull request no longer asked about drops out of
// the queue with its brief.
func TestPRBriefReplacesAndLeavesWithItsAsk(t *testing.T) {
	s := newTestStore(t)
	now := time.Unix(1700000000, 0)
	ask := ReviewRequest{Repo: "o/r", Number: 1, Trigger: "requested", TriggerID: "R_1", HeadSHA: "h1"}
	if _, err := s.UpsertReviewRequests([]ReviewRequest{ask}, now); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"answer the thread", "merge it"} {
		if err := s.SetPRBrief(PRBrief{Repo: "o/r", Number: 1, HeadSHA: "h1", Summary: "s", Relevance: RelevanceLive, NextStep: next}, now); err != nil {
			t.Fatal(err)
		}
	}
	open, err := s.OpenReviewRequests()
	if err != nil || len(open) != 1 || open[0].Brief == nil || open[0].Brief.NextStep != "merge it" {
		t.Fatalf("open = %+v, err = %v; want the later brief", open, err)
	}
	if open[0].Brief.OutdatedFor("h1") || open[0].Brief.OutdatedFor("") {
		t.Fatal("a brief on the current or an unknown head reads as outdated")
	}
	if err := s.SetPullRequestReviewState("o/r", 1, ReviewDismissed, "", "", now); err != nil {
		t.Fatal(err)
	}
	briefs, err := s.openPRBriefs()
	if err != nil || len(briefs) != 0 {
		t.Fatalf("briefs = %v, err = %v; want none once the ask is dismissed", briefs, err)
	}
}
