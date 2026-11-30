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

// The same holds before any keys go: once a draft has held the queue, a read
// that finds no composer at the caret is not the draft gone while the draft
// is still on screen. A message went in behind a typed-back draft that way,
// both submitted as one prompt. Here the draft's line stays on screen, while
// two newlines leave the caret below the composer's reach, which is what a
// read that caught the caret mid-redraw shows. The message waits until the
// composer is seen empty again.
func TestInboxKeepsAHeldDraftsHoldWhileTheComposerIsOutOfSight(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "claude-hooked")
	// Keys that leave the stand-in's line alone: the draft is never set
	// aside here, only held.
	m.poller.clearInputKeys["claude-hooked"] = []string{"C-g"}
	queueMessage(t, m, sess.ID, "rebase on main")
	if err := m.tmux.SendKeys(sess.ID, "❯ "); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, sess.ID, "❯")
	if err := m.tmux.Paste(sess.ID, "STRAYDRAFT"); err != nil {
		t.Fatalf("paste: %v", err)
	}
	pane := settledPane(t, m, sess.ID, "STRAYDRAFT")
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
		t.Fatal("fixture no longer holds the message behind the draft")
	}

	if err := m.tmux.SendKeys(sess.ID, "Enter", "Enter"); err != nil {
		t.Fatal(err)
	}
	away := settledPane(t, m, sess.ID, "STRAYDRAFT")
	x, y, err := m.tmux.Cursor(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.poller.engine.ComposerEmpty(sess.Tool, away, x, y) || m.poller.engine.DraftText(sess.Tool, away, x, y) != "" {
		t.Fatalf("fixture no longer leaves the caret outside the composer:\n%s", away)
	}
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), away, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
		t.Fatal("a read with no composer in it released a message a draft was holding")
	}

	if err := m.tmux.SendKeys(sess.ID, "❯ "); err != nil {
		t.Fatal(err)
	}
	empty := settledPane(t, m, sess.ID, "❯")
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), empty, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the message stayed held once the composer was seen empty")
	}
}

// A held draft counts as still there only while its text is on screen,
// however the composer wrapped it. One gone from the screen is gone, even
// when no composer can be seen to prove it, so a tool that never redraws its
// prompt does not hold its queue forever.
func TestHeldDraftShownReadsTheDraftOffTheScreen(t *testing.T) {
	p := &poller{heldDraft: map[string]string{
		"chip":    "[Pasted text #2 +9 lines]",
		"wrapped": "a long line that wrapped",
	}}
	for _, tc := range []struct {
		name, id, screen string
		want             bool
	}{
		{"label still in the composer", "chip", "output\n❯ [Pasted text #2 +9 lines]\n", true},
		{"draft wrapped across two rows", "wrapped", "❯ a long line that\n  wrapped\n", true},
		{"draft gone from the screen", "chip", "output\n❯ \n", false},
		{"no draft held", "other", "❯ [Pasted text #2 +9 lines]\n", false},
	} {
		if got := p.heldDraftShown(tc.id, tc.screen); got != tc.want {
			t.Errorf("%s: heldDraftShown = %v, want %v", tc.name, got, tc.want)
		}
	}
}
