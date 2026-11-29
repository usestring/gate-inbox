package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/status"
)

// A prompt a turn gate blocks goes back into Claude Code's composer, and
// the gate queues the same words for the board. That draft is the queued
// message's own copy, not a line someone is writing, so it does not get
// draftHoldLimit: it is replaced by the message on the first pass, and not
// typed back afterwards.
func TestInboxReplacesADraftThatIsTheQueuedMessage(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	queueMessage(t, m, sess.ID, "USERTEXT run the tests again")
	if err := m.tmux.Paste(sess.ID, "USERTEXT run the tests again"); err != nil {
		t.Fatalf("paste: %v", err)
	}
	pane := settledPane(t, m, sess.ID, "USERTEXT run the tests again")

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the queued message waited behind a draft of its own words")
	}
	after := settledPane(t, m, sess.ID, "USERTEXT run the tests again")
	if n := strings.Count(after, "USERTEXT run the tests again"); n != 1 {
		t.Fatalf("the words appear %d times, want once: the draft was typed back or submitted with the message:\n%s", n, after)
	}
}

// Only a draft that reads as the message is replaced; any other draft keeps
// its hold.
func TestSameDraftComparesTheWordsNotTheWrapping(t *testing.T) {
	for _, tc := range []struct {
		draft, body string
		want        bool
	}{
		{"run the tests again", "run the tests again", true},
		{"run the tests\n  again", "run the tests again", true},
		{"run the tests", "run the tests again", false},
		{"  ", "", false},
	} {
		if got := sameDraft(tc.draft, tc.body); got != tc.want {
			t.Errorf("sameDraft(%q, %q) = %v, want %v", tc.draft, tc.body, got, tc.want)
		}
	}
}

// A blocked prompt's working line followed by the hook's held line is no
// turn: the row rests without the one-pass working flash missedTurn gives a
// turn that ran between two polls.
func TestMissedTurnIgnoresAPromptATurnGateHeld(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "ready-tool")
	sess.Status = status.Idle
	path := m.poller.hooks.StatusFile(sess.ID)
	if err := m.poller.hooks.Write(sess.ID, status.Idle); err != nil {
		t.Fatal(err)
	}
	m.poller.missedTurn(sess, status.Idle)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("working UserPromptSubmit\n")
	f.Close()
	if err := hooks.AppendHeldPrompt(path); err != nil {
		t.Fatal(err)
	}
	if state, _ := m.poller.hooks.Read(sess.ID); state != status.Idle {
		t.Fatalf("hook status %q after a held prompt, want idle", state)
	}
	if m.poller.missedTurn(sess, status.Idle) {
		t.Fatal("a prompt the turn gate blocked was read as a turn that ran")
	}
	if !inboxDeliverable(status.Idle, false) {
		t.Fatal("the resting row does not take the requeued message")
	}
}
