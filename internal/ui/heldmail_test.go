package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestDescribeHeldWordsWhatTheDialogHolds(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		questions, reports, others int
		full                       bool
		badge, note                string
	}{
		{
			name: "questions and reports", questions: 1, reports: 2,
			badge: "holds 1 ask, 2 reports",
			note:  "This dialog is holding 1 child question and 2 child reports. Answer or dismiss it to let them in.",
		},
		{
			name: "questions only", questions: 3,
			badge: "holds 3 child asks",
			note:  "This dialog is holding 3 child questions. Answer or dismiss it to let them in.",
		},
		{
			name: "a report and other mail", reports: 1, others: 2,
			badge: "holds 1 child report",
			note:  "This dialog is holding 1 child report and 2 other messages. Answer or dismiss it to let them in.",
		},
		{
			name: "full queue", questions: 1, reports: 18, others: 1, full: true,
			badge: "holds 1 ask, 18 reports",
			note: "This dialog is holding 1 child question, 18 child reports and 1 other message. " +
				"Answer or dismiss it to let them in. The queue is full, so new mail to this session is refused until it reads.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := describeHeld(tc.questions, tc.reports, tc.others, tc.full)
			if !ok || got.badge != tc.badge || got.note != tc.note {
				t.Fatalf("describeHeld = %+v, %v\nwant badge %q\nwant note %q", got, ok, tc.badge, tc.note)
			}
		})
	}
	// Mail from anyone else already has the row's inbox badge; the badge is
	// for a child stuck behind the question.
	if got, ok := describeHeld(0, 0, 4, true); ok {
		t.Fatalf("no child mail still drew a badge: %+v", got)
	}
}

// A child's dialog stands behind its parent's own question whether the relay
// is in the parent's queue or the inbox refused it, and it is one child
// either way.
func TestHeldMailCountsEachStuckChildOnce(t *testing.T) {
	p, st, _, parent, child := clearedFixture(t, status.Waiting)
	other := seedSession(t, st, store.Session{ID: "child002", Name: "census-crawl", ParentID: parent.ID, SpawnedBy: parent.ID, Status: status.Waiting})
	now := time.Now()
	if err := p.watchChildDialog(child, status.Waiting, askPane, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Enqueue(store.InboxMessage{
		SessionID: parent.ID, SenderID: child.ID, SenderName: child.Name,
		Body: "census done", Fingerprint: "census done", SentAt: now,
	}, store.DefaultInboxLimits); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]heldMail {
		t.Helper()
		queues, err := st.QueuedCounts()
		if err != nil {
			t.Fatal(err)
		}
		return p.heldMail([]store.Session{parent, child, other}, queues)
	}

	if got := read()[parent.ID].badge; got != "holds 1 ask, 1 report" {
		t.Fatalf("queued relay: badge = %q", got)
	}
	// The child's dialog changed and the new relay was refused, which
	// leaves the old one in the queue: still one child.
	p.childDialogs[child.ID].msgID = 0
	if got := read()[parent.ID].badge; got != "holds 1 ask, 1 report" {
		t.Fatalf("refused relay over a queued one: badge = %q", got)
	}
	// A second child whose only relay the inbox refused.
	p.childDialogs[other.ID] = &childDialogRelay{key: "q:other", parentID: parent.ID}
	if got := read()[parent.ID].badge; got != "holds 2 asks, 1 report" {
		t.Fatalf("a refused relay is not counted: badge = %q", got)
	}

	// Only a dialog of the parent's own holds its mail.
	parent.Status = status.Working
	if held, ok := read()[parent.ID]; ok {
		t.Fatalf("a working parent's queue was read as held: %+v", held)
	}
}

// The badge rides the waiting row's status, and the sentence sits over the
// dialog in the pane beside it, where the user deciding whether to answer
// it is looking.
func TestHeldMailShowsOnTheRowAndOverTheDialog(t *testing.T) {
	m := shotModel()
	m.cursor = 0
	held, _ := describeHeld(1, 2, 0, false)
	m.heldMail = map[string]heldMail{"db-migrations": held}

	rows := railText(t, m)
	at := lineWith(t, rows, "db-migrations")
	if row := strings.Join(rows[at:min(at+2, len(rows))], "\n"); !strings.Contains(row, held.badge) {
		t.Fatalf("the waiting row does not say what it holds:\n%s", row)
	}
	for i, row := range rows {
		if (i < at || i > at+1) && strings.Contains(row, "holds ") {
			t.Errorf("line %d carries a hold it does not have: %q", i, row)
		}
	}

	var content []string
	for _, line := range m.contentLines(80, 20) {
		content = append(content, ansi.Strip(line.text))
	}
	joined := strings.Join(strings.Fields(strings.Join(content, " ")), " ")
	if !strings.Contains(joined, held.note) {
		t.Fatalf("the pane header does not carry the note:\n%s", strings.Join(content, "\n"))
	}
}
