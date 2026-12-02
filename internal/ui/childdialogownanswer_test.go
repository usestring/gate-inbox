package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A parent that answered its child's relayed dialog with answer_session
// already holds the outcome; telling it the dialog cleared costs it a turn.
// An answer from anyone else still gets the notice.
func TestAParentsOwnAnswerIsNotFollowedByAClearedNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		by     string
		notice bool
	}{
		{name: "the parent answered", by: "parent01"},
		{name: "another session answered", by: "other001", notice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, st, _, parent, child := clearedFixture(t, status.Working)
			start := time.Now()
			if err := p.watchChildDialog(child, status.Waiting, askPane, start); err != nil {
				t.Fatal(err)
			}
			head, found, err := st.HeadMessage(parent.ID)
			if err != nil || !found {
				t.Fatalf("relay not queued: %v %v", found, err)
			}
			if err := st.MarkDelivered(head.ID, start.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			id, err := st.RecordAnswer(store.DialogAnswer{TargetSession: child.ID, QuestionHash: "q", Answer: "Yes",
				BySession: tc.by, Mode: store.AnswerRelayedUser, CreatedAt: start.Add(2 * time.Second)})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.MarkAnswer(id, store.AnswerKeyed); err != nil {
				t.Fatal(err)
			}
			if err := p.watchChildDialog(child, status.Working, "", start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if _, found, _ := st.HeadMessage(parent.ID); found != tc.notice {
				t.Fatalf("cleared notice queued = %v, want %v", found, tc.notice)
			}
		})
	}
}
