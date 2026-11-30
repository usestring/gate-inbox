package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
)

// After the clear keys, the draft counts as gone only once the composer is
// seen empty. A read that finds no composer under the caret at all is what
// a capture taken mid-redraw looks like, and treating it as cleared pasted a
// message onto a draft that never left, submitting both as one prompt. The
// stand-in types its marker, so a word erase leaves it standing with nothing
// written after it, while a line kill takes it off the screen with the
// draft. The draft is one word, since the word erase stops at punctuation.
func TestInboxSetsADraftAsideOnlyOnceTheComposerIsSeenEmpty(t *testing.T) {
	for _, tc := range []struct {
		name      string
		key       string
		delivered bool
	}{
		{"the composer is seen empty", "C-w", true},
		{"no composer is left on screen", "C-u", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "claude-hooked")
			m.poller.clearInputKeys["claude-hooked"] = []string{tc.key}
			queueMessage(t, m, sess.ID, "rebase on main")
			if err := m.tmux.SendKeys(sess.ID, "❯ "); err != nil {
				t.Fatal(err)
			}
			settledPane(t, m, sess.ID, "❯")
			if err := m.tmux.Paste(sess.ID, "STRAYDRAFT"); err != nil {
				t.Fatalf("paste: %v", err)
			}
			pane := settledPane(t, m, sess.ID, "STRAYDRAFT")
			m.poller.mu.Lock()
			m.poller.draftHeldSince[sess.ID] = time.Now().Add(-draftHoldLimit)
			m.poller.mu.Unlock()

			if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
				t.Fatalf("maybeDeliverInbox: %v", err)
			}
			queued, _ := m.store.QueuedCount(sess.ID)
			if delivered := queued == 0; delivered != tc.delivered {
				t.Fatalf("delivered = %v, want %v", delivered, tc.delivered)
			}
			if !tc.delivered {
				after, err := m.tmux.CapturePane(sess.ID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(after, "rebase on main") {
					t.Fatalf("the message was pasted into a composer nobody saw empty:\n%s", after)
				}
			}
		})
	}
}
