package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// drawPrompt leaves the stand-in pane showing an empty composer, so a fresh
// read before interrupt keys finds a turn it could stop.
func drawPrompt(t *testing.T, m *Model, sess store.Session) {
	t.Helper()
	// The stand-in is cat behind the tty: C-u kills whatever line is being
	// typed, the way a tool clears a prompt it has just submitted.
	if err := m.tmux.SendKeys(sess.ID, "C-u", "❯ "); err != nil {
		t.Fatal(err)
	}
	settledPane(t, m, sess.ID, "❯")
}

// expectDeliveredWithoutInterrupt fails unless the message went in by
// type-ahead and its interrupt keys never went.
func expectDeliveredWithoutInterrupt(t *testing.T, m *Model, sess store.Session, id int64, body string) {
	t.Helper()
	if interrupted(m, id) {
		t.Fatal("the interrupt stopped a turn that started after its message was sent")
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the message stayed queued after its interrupt was dropped")
	}
	settledPane(t, m, sess.ID, body)
}

// An interrupt queued behind a notice goes ahead of it: its keys stop the
// running turn at once, and the notice is not typed ahead into the turn they
// are about to end. Taken in order, the notice went in by type-ahead and the
// Escape a second later handed it back to the composer as a draft, which
// then held the queue for two hours on 2026-12-01.
func TestInboxInterruptGoesAheadOfANoticeQueuedBeforeIt(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "claude-typeahead")
	notice := queueMessage(t, m, sess.ID, "NOTICE-memory-use-is-high")
	id := queueInterrupt(t, m, sess.ID, "stop querying GCP, use Axiom")
	drawPrompt(t, m, sess)
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), workingPane, status.Working, true); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if !interrupted(m, id) {
		t.Fatal("the interrupt waited behind the notice queued before it")
	}
	if state, err := m.store.Message(notice, "sender01"); err != nil || !state.DeliveredAt.IsZero() {
		t.Fatalf("the notice was typed ahead into the turn being interrupted: %+v, %v", state, err)
	}
}

// A notice typed in ahead of an interrupt sent before it went in by
// type-ahead. The turn the interrupt was sent to stop then ended, the
// notice's own turn began, and the next pass sent Escape into that turn:
// Claude Code put the notice back in the composer, where it held the queue
// for a quarter of an hour. An interrupt is aimed at the turn running when
// its message was sent, so once another message has been typed in after the
// send, or a pass has seen the session at rest, it is spent and the message
// goes in the ordinary way.
func TestInboxInterruptSparesTheTurnAQueuedNoticeStarted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		restSeen bool
	}{
		{"a pass saw the rest between the turns", true},
		{"no pass landed on the rest", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "claude-typeahead")
			// The interrupt is sent first but reaches the queue only after
			// the notice went in: an interrupt queued sooner goes ahead.
			sentAt := time.Now()
			notice := queueMessage(t, m, sess.ID, "NOTICE-memory-use-is-high")
			drawPrompt(t, m, sess)

			// The notice is the head, and goes in mid-turn.
			if err := deliverInbox(t, m, sess, queuedHeads(t, m), workingPane, status.Working, true); err != nil {
				t.Fatalf("deliver the notice: %v", err)
			}
			if state, err := m.store.Message(notice, "sender01"); err != nil || state.DeliveredAt.IsZero() {
				t.Fatalf("the notice was not typed ahead: %+v, %v", state, err)
			}
			id, _, err := m.store.Enqueue(store.InboxMessage{
				SessionID: sess.ID, SenderID: "sender01", SenderName: "payments-fix",
				Body: "stop querying GCP, use Axiom", Fingerprint: "stop querying GCP, use Axiom",
				Interrupt: true, SentAt: sentAt,
			}, store.DefaultInboxLimits)
			if err != nil {
				t.Fatal(err)
			}

			if tc.restSeen {
				// The turn ends with the notice showing in the composer, which
				// holds the message for a pass.
				drawPrompt(t, m, sess)
				if err := m.tmux.Paste(sess.ID, "NOTICE-memory-use-is-high"); err != nil {
					t.Fatal(err)
				}
				pane := settledPane(t, m, sess.ID, "NOTICE-memory-use-is-high")
				if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Finished, true); err != nil {
					t.Fatalf("deliver at rest: %v", err)
				}
				if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
					t.Fatal("fixture no longer holds the message behind the notice in the composer")
				}
			}

			// The notice is submitted and its own turn is running.
			drawPrompt(t, m, sess)
			if err := deliverInbox(t, m, sess, queuedHeads(t, m), workingPane, status.Working, true); err != nil {
				t.Fatalf("deliver into the notice's turn: %v", err)
			}
			expectDeliveredWithoutInterrupt(t, m, sess, id, "stop querying GCP, use Axiom")
		})
	}
}

// A pass that sees the recipient at rest after the send is enough on its
// own: the turn the message was sent to stop is over, so whatever turn the
// next pass finds running was started by something else.
func TestInboxInterruptIsDroppedOnceItsRecipientRests(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "claude-typeahead")
	id := queueInterrupt(t, m, sess.ID, "stop querying GCP, use Axiom")
	drawPrompt(t, m, sess)
	// Someone's line holds the message at the rest.
	if err := m.tmux.Paste(sess.ID, "USERTEXT-left-standing"); err != nil {
		t.Fatal(err)
	}
	pane := settledPane(t, m, sess.ID, "USERTEXT-left-standing")
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("deliver at rest: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
		t.Fatal("fixture no longer holds the message behind the line in the composer")
	}

	drawPrompt(t, m, sess)
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), workingPane, status.Working, true); err != nil {
		t.Fatalf("deliver into the next turn: %v", err)
	}
	expectDeliveredWithoutInterrupt(t, m, sess, id, "stop querying GCP, use Axiom")
}

// Claude Code starts a prompt it queued the moment the turn ends, so the
// rest between two turns can fall between two passes. The hook lines read in
// between still show it, and they are what keep the interrupt off the second
// turn. Lines from the same turn leave the interrupt standing.
func TestInboxInterruptReadsATurnEndFromTheHooks(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lines     string
		interrupt bool
	}{
		{"the turn ended and the next began", "working PostToolUse\nfinished Stop\nworking UserPromptSubmit\n", false},
		{"the same turn is still running", "working PostToolUse\nworking PreToolUse\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			sess := spawnedSession(t, m, "claude-typeahead")
			appendHookLog(t, m, sess.ID, "working UserPromptSubmit\n")
			// The first look only records where the log ends.
			if got := deriveStatus(t, m, sess, workingPane, true); got != status.Working {
				t.Fatalf("first look = %q, want working", got)
			}
			id := queueInterrupt(t, m, sess.ID, "stop querying GCP, use Axiom")
			drawPrompt(t, m, sess)

			appendHookLog(t, m, sess.ID, tc.lines)
			derived := deriveStatus(t, m, sess, workingPane, true)
			if derived != status.Working {
				t.Fatalf("derived %q, want working", derived)
			}
			if err := deliverInbox(t, m, sess, queuedHeads(t, m), workingPane, derived, true); err != nil {
				t.Fatalf("maybeDeliverInbox: %v", err)
			}
			if got := interrupted(m, id); got != tc.interrupt {
				t.Fatalf("interrupt keys sent = %v, want %v", got, tc.interrupt)
			}
			if !tc.interrupt {
				expectDeliveredWithoutInterrupt(t, m, sess, id, "stop querying GCP, use Axiom")
			}
		})
	}
}
