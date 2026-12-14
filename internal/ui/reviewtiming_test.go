package ui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/store"
)

// A visit to a pull request's chat counts the operator's input, a long idle gap only up to
// reviewIdleGrace, and is recorded once they leave; a glance on the way past is not.
func TestReviewVisitCountsActiveTimeUntilTheOperatorLeaves(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue, m.reviewsTab = true, true
	m.reviews = []store.ReviewRequest{
		{Repo: "o/r", Number: 1, SessionID: "chat1", Additions: 10, State: store.ReviewStarted},
		{Repo: "o/r", Number: 2, SessionID: "chat2", State: store.ReviewStarted},
	}
	at := time.Unix(1700000000, 0)
	key := tea.KeyPressMsg{Code: 'j'}
	step := func(chat string, after time.Duration) {
		at = at.Add(after)
		m.reviewChatID = chat
		m.trackReviewVisit(key, at)
	}
	step("chat1", 0)
	step("chat1", 30*time.Second)
	step("chat1", time.Hour) // idle, counted as reviewIdleGrace
	step("chat2", 10*time.Second)
	step("chat1", time.Second) // a glance at #2
	step("", time.Second)      // and one back at #1, too short to record
	got, err := m.store.PRTimings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("timings = %+v; want #1's visits only", got)
	}
	want := (30*time.Second + reviewIdleGrace + 10*time.Second).Seconds()
	if g := got[0]; g.Number != 1 || g.Kind != store.TimingOperator || g.Lines != 10 || g.Seconds != want {
		t.Fatalf("timing = %+v, want #1 with %v seconds", g, want)
	}
}

// Quitting with a pull request's chat still open records the visit rather
// than dropping it.
func TestReviewVisitIsRecordedOnQuit(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue, m.reviewsTab = true, true
	m.reviews = []store.ReviewRequest{{Repo: "o/r", Number: 1, SessionID: "chat1", State: store.ReviewStarted}}
	m.reviewChatID = "chat1"
	at := time.Unix(1700000000, 0)
	m.trackReviewVisit(tea.KeyPressMsg{Code: 'j'}, at)
	m.trackReviewVisit(tea.KeyPressMsg{Code: 'j'}, at.Add(20*time.Second))
	m.FinishReviewVisit(at.Add(25 * time.Second))
	got, err := m.store.PRTimings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Seconds != 25 {
		t.Fatalf("timings = %+v; want one 25-second visit to #1", got)
	}
	m.FinishReviewVisit(at.Add(time.Minute)) // nothing open: a no-op
}

// Opening Help over a pull request's chat ends the visit: the screen that
// replaces the board does not count as reviewing the pull request.
func TestReviewVisitEndsWhenAnotherScreenTakesOver(t *testing.T) {
	m := buildModel(t)
	m.reviewQueue, m.reviewsTab = true, true
	m.reviews = []store.ReviewRequest{{Repo: "o/r", Number: 1, SessionID: "chat1", State: store.ReviewStarted}}
	m.reviewChatID = "chat1"
	at := time.Unix(1700000000, 0)
	key := tea.KeyPressMsg{Code: 'j'}
	m.trackReviewVisit(key, at)
	m.trackReviewVisit(key, at.Add(20*time.Second))
	m.mode = modeHelp
	m.trackReviewVisit(key, at.Add(25*time.Second))
	m.trackReviewVisit(key, at.Add(time.Minute))
	if m.reviewVisit != nil {
		t.Fatal("visit still open behind Help")
	}
	got, err := m.store.PRTimings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Seconds != 25 {
		t.Fatalf("timings = %+v; want one 25-second visit to #1", got)
	}
}
