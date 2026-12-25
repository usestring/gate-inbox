package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// pollWith shows a poll in which the review session id has status st.
func pollWith(t *testing.T, m *Model, id, st string) {
	t.Helper()
	sessions := slices.Clone(m.sessions)
	for i := range sessions {
		if sessions[i].ID == id {
			sessions[i].Status = st
		}
	}
	m.Update(refreshMsg{sessions: sessions, listedAt: m.now()})
}

func reviewRow(m *Model) string { return m.reviewTabLines(120, 2)[1].text }

// The poll can see a briefing session finish before the queue's next read
// brings the brief it recorded. In between, the row and the page say the
// brief is being prepared, never that it failed; a read that began before
// the session finished does not end that, and the poll starts one that will.
func TestABriefingThatJustFinishedReadsAsPreparingUntilItsBriefIsRead(t *testing.T) {
	m := buildModel(t)
	r := prepareTestBriefing(t, m)
	pollWith(t, m, r.SessionID, status.Working)
	if got := reviewRow(m); !strings.Contains(got, "preparing briefing") {
		t.Fatalf("row while the briefing runs = %q; want preparing briefing", got)
	}
	early := readReviews(m.store, m.reviewsClockOf(), false)

	if err := m.store.SetPRBrief(store.PRBrief{
		Repo: r.Repo, Number: r.Number, HeadSHA: r.HeadSHA, SessionID: r.SessionID,
		Summary: "Retries reuse the write's key.", Relevance: store.RelevanceLive,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	pollWith(t, m, r.SessionID, status.Finished)
	if got := reviewRow(m); !strings.Contains(got, "preparing briefing") {
		t.Fatalf("row once the poll saw the session finish = %q; want preparing briefing", got)
	}
	if state, _, _ := m.briefing(m.reviews[0]); state != briefingPreparing {
		t.Fatalf("page once the poll saw the session finish = %q; want %q", state, briefingPreparing)
	}

	m.Update(reviewsLoadedMsg{early})
	if got := reviewRow(m); !strings.Contains(got, "preparing briefing") {
		t.Fatalf("row after a read that began before the session finished = %q; want preparing briefing", got)
	}

	m.Update(reviewsLoadedMsg{readReviews(m.store, m.reviewsClockOf(), false)})
	if got := reviewRow(m); !strings.Contains(got, "briefing ready") {
		t.Fatalf("row after a read that began after the session finished = %q; want briefing ready", got)
	}
}

// The poll that sees an open review's session leave its turn reads the
// queue again, so the brief shows without waiting for the next work tick.
// A poll in which no such session changed reads nothing.
func TestSeeingABriefingSessionFinishReadsTheQueueAgain(t *testing.T) {
	m := buildModel(t)
	r := prepareTestBriefing(t, m)
	pollWith(t, m, r.SessionID, status.Working)
	working := slices.Clone(m.sessions)
	if read := m.noteBriefingsSettled(working); read != nil {
		t.Fatal("a poll that saw no session leave its turn read the queue again")
	}
	pollWith(t, m, r.SessionID, status.Finished)
	read := m.noteBriefingsSettled(working)
	if read == nil {
		t.Fatal("seeing the session finish did not read the queue again")
	}
	if msg := read(); !isReviewsLoaded(msg) {
		t.Fatalf("the re-read answered %T; want reviewsLoadedMsg", msg)
	}
}

// A session that really ended without a brief still reads as failed, once a
// read that began after it ended has landed.
func TestABriefingThatEndedWithoutABriefFailsAfterTheNextRead(t *testing.T) {
	m := buildModel(t)
	r := prepareTestBriefing(t, m)
	pollWith(t, m, r.SessionID, status.Working)
	pollWith(t, m, r.SessionID, status.Finished)
	if got := reviewRow(m); !strings.Contains(got, "preparing briefing") {
		t.Fatalf("row before the re-read = %q; want preparing briefing", got)
	}
	m.Update(reviewsLoadedMsg{readReviews(m.store, m.reviewsClockOf(), false)})
	if got := reviewRow(m); !strings.Contains(got, "briefing failed") {
		t.Fatalf("row after the re-read found no brief = %q; want briefing failed", got)
	}
	if state, _, _ := m.briefing(m.reviews[0]); state != briefingFailed {
		t.Fatalf("page after the re-read found no brief = %q; want %q", state, briefingFailed)
	}
}

func isReviewsLoaded(msg any) bool {
	_, ok := msg.(reviewsLoadedMsg)
	return ok
}
