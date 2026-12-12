package store

import (
	"testing"
	"time"
)

// Prep runs from the briefing's start to its session's first brief, and a later rewrite does not
// stretch it. Operator visits to one pull request sum, keeping the latest features.
func TestPRTimingsMeasurePrepAndSumVisits(t *testing.T) {
	s := newTestStore(t)
	start := time.Unix(1700000000, 0)
	pr := ReviewRequest{Repo: "o/r", Number: 1, Additions: 30, Deletions: 10, ChangedFiles: 3, Conflicting: true}
	if err := s.StartPRPrep(pr, "briefer", start); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PRTimings(); err != nil || len(got) != 0 {
		t.Fatalf("timings = %+v, err = %v; want none while the briefing runs", got, err)
	}
	brief := PRBrief{Repo: "o/r", Number: 1, SessionID: "briefer", Summary: "s", Relevance: RelevanceLive, NextStep: "n"}
	for _, at := range []time.Duration{90 * time.Second, time.Hour} {
		if err := s.SetPRBrief(brief, start.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordPROperatorTime(pr, start, 40*time.Second, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	pr.Additions, pr.Draft = 50, true
	if err := s.RecordPROperatorTime(pr, start, 20*time.Second, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.PRTimings()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]PRTiming{
		TimingPrep:     {Kind: TimingPrep, Repo: "o/r", Number: 1, Lines: 40, Files: 3, Conflicting: true, Seconds: 90},
		TimingOperator: {Kind: TimingOperator, Repo: "o/r", Number: 1, Lines: 60, Files: 3, Draft: true, Conflicting: true, Seconds: 60},
	}
	if len(got) != len(want) {
		t.Fatalf("timings = %+v; want one prep and one operator", got)
	}
	for _, g := range got {
		if g != want[g.Kind] {
			t.Errorf("%s timing = %+v, want %+v", g.Kind, g, want[g.Kind])
		}
	}
}
