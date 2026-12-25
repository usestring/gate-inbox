package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func setReviewSession(t *testing.T, m *Model, id string, edit func(*store.Session)) store.Session {
	t.Helper()
	for i := range m.sessions {
		if m.sessions[i].ID == id {
			edit(&m.sessions[i])
			return m.sessions[i]
		}
	}
	t.Fatalf("no session %s", id)
	return store.Session{}
}

// A briefing session that has just started has not run its briefing turn
// yet, so its row and page say the brief is being prepared, not that it
// failed. Only a turn that ended without a brief is a failure.
func TestABriefingSessionThatHasNotRunItsTurnReadsAsPreparing(t *testing.T) {
	m := buildModel(t)
	r := prepareTestBriefing(t, m)
	setReviewSession(t, m, r.SessionID, func(s *store.Session) {
		s.Status, s.Acked, s.AgentLaunchedAt = status.Idle, false, time.Now()
	})
	if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, "preparing briefing") {
		t.Fatalf("row for a just-started briefing session = %q; want preparing briefing", got)
	}
	if state, _, _ := m.briefing(r); state != briefingPreparing {
		t.Fatalf("briefing state for a just-started session = %q; want %q", state, briefingPreparing)
	}

	setReviewSession(t, m, r.SessionID, func(s *store.Session) { s.Status = status.Finished })
	if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, "briefing failed") {
		t.Fatalf("row for a finished turn with no brief = %q; want briefing failed", got)
	}
	if state, _, _ := m.briefing(r); state == briefingPreparing {
		t.Fatal("a finished turn with no brief still reads as preparing")
	}
}

// closeTestReview dismisses r's ask and shows the read that follows, as the
// board does after a decision or a removal.
func closeTestReview(t *testing.T, m *Model, r store.ReviewRequest) (then func() bool) {
	t.Helper()
	if err := m.store.SetPullRequestReviewState(r.Repo, r.Number, store.ReviewDismissed, "", r.HeadSHA, time.Now()); err != nil {
		t.Fatal(err)
	}
	cmd, err := m.takeReviews(readReviews(m.store, m.reviewsClockOf(), false))
	if err != nil {
		t.Fatal(err)
	}
	return func() bool { return cmd != nil }
}

// Once its review closes, a finished briefing session has nothing left to do:
// it leaves triage at once and is filed to the archive.
func TestAClosedReviewsBriefingSessionLeavesTriageAndIsFiled(t *testing.T) {
	m := buildModel(t)
	r := prepareTestBriefing(t, m)
	sess := setReviewSession(t, m, r.SessionID, func(*store.Session) {})
	filing := closeTestReview(t, m, r)
	if m.inTriageRotation(sess) {
		t.Fatal("triage still hands over the briefing session of a closed review")
	}
	if !filing() {
		t.Fatal("the briefing session of a closed review was not filed")
	}
	if !m.retiringReviewChats[sess.ID] {
		t.Fatal("the filing does not cover the briefing session")
	}
	m.landReviewChatRetire(reviewChatRetiredMsg{
		run: &archiveRun{sessions: []store.Session{sess}},
		res: archiveResult{filed: []string{sess.ID}, committed: true},
	})
	if got, _ := m.sessionByID(sess.ID); !got.Archived {
		t.Fatal("the filed briefing session is still on the board")
	}
	if m.retiringReviewChats[sess.ID] {
		t.Fatal("the landed filing is still marked in flight")
	}
}

// A briefing session the operator has taken over stays: they typed in its
// chat, or it is asking them something.
func TestAClosedReviewsBriefingSessionStaysWhenTheOperatorHasIt(t *testing.T) {
	for name, edit := range map[string]func(*store.Session){
		"typed in":      func(s *store.Session) { s.OperatorAt = time.Now() },
		"asking":        func(s *store.Session) { s.Status = status.Waiting },
		"still working": func(s *store.Session) { s.Status = status.Working },
	} {
		t.Run(name, func(t *testing.T) {
			m := buildModel(t)
			r := prepareTestBriefing(t, m)
			setReviewSession(t, m, r.SessionID, edit)
			if filing := closeTestReview(t, m, r); filing() {
				t.Fatal("a briefing session the operator has, or one still at work, was filed")
			}
			if name != "still working" {
				sess, _ := m.sessionByID(r.SessionID)
				if m.closedReviewChat(sess) {
					t.Fatal("triage passes by a briefing session the operator has")
				}
			}
		})
	}
}

// Inbox zero offers to look for new reviews even when nothing waits in the
// backlog, so the pane never leaves the operator without the key.
func TestInboxZeroOffersToCheckGitHubWithAnEmptyBacklog(t *testing.T) {
	m := drainedBoard(t)
	m.reviewQueue, m.triageContent = true, triageContentBoth
	frame := ansi.Strip(m.frame())
	if !strings.Contains(frame, "checks GitHub for new ones") {
		t.Fatalf("inbox zero with an empty review backlog offers no GitHub check:\n%s", frame)
	}
}

// A briefing session stopped on a dialog has not failed: it waits on the
// operator, so its row and page say so in a warning tone. An errored one has
// failed, and a brief for the current head reads as ready whatever the
// session's status.
func TestABriefingSessionOnADialogReadsAsWaiting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		brief  bool
		row    string
		state  briefingState
		tone   Tone
	}{
		{"waiting", status.Waiting, false, "briefing waiting", briefingWaiting, ToneWarn},
		{"errored", status.Errored, false, "briefing failed", briefingFailed, ToneBad},
		{"ready", status.Waiting, true, "briefing ready", briefingReady, ToneGood},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			r := prepareTestBriefing(t, m)
			if tc.brief {
				if err := m.store.SetPRBrief(store.PRBrief{
					Repo: r.Repo, Number: r.Number, HeadSHA: r.HeadSHA, SessionID: r.SessionID,
					Summary: "Retries reuse the write's key.", Relevance: store.RelevanceLive,
				}, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := m.reloadReviewRequests(); err != nil {
					t.Fatal(err)
				}
				r = m.reviews[0]
			}
			setReviewSession(t, m, r.SessionID, func(s *store.Session) { s.Status = tc.status })
			if got := m.reviewTabLines(120, 2)[1].text; !strings.Contains(got, tc.row) {
				t.Fatalf("row = %q; want %q", got, tc.row)
			}
			if label, tone := m.reviewSessionLabel(r); label != tc.row || tone != tc.tone {
				t.Fatalf("row label = %q (%v); want %q (%v)", label, tone, tc.row, tc.tone)
			}
			if state, _, tone := m.briefing(r); state != tc.state || tone != tc.tone {
				t.Fatalf("page briefing = %q (%v); want %q (%v)", state, tone, tc.state, tc.tone)
			}
		})
	}
}
