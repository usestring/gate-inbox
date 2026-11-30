package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// leaveDraft types text into a composer-tool pane's prompt and backdates
// the draft hold, so the next delivery treats the line as abandoned.
func leaveDraft(t *testing.T, m *Model, sess store.Session, text string) string {
	t.Helper()
	settledPane(t, m, sess.ID, "❯")
	if err := m.tmux.Paste(sess.ID, text); err != nil {
		t.Fatalf("paste: %v", err)
	}
	pane := settledPane(t, m, sess.ID, text)
	m.poller.mu.Lock()
	m.poller.draftHeldSince[sess.ID] = time.Now().Add(-draftHoldLimit)
	m.poller.mu.Unlock()
	return pane
}

// A draft someone left goes into the tool's own stash, which hands it back
// after the message with any pasted text intact. Typing it back off the
// screen would leave a pasted block as its placeholder's text, so the board
// types nothing back. The stand-in's line kill plays the stash; its clear
// keys would leave the draft standing and hold the message.
func TestInboxStashesAnAbandonedDraftInsteadOfTypingItBack(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	m.poller.stashInputKeys["composer-tool"] = []string{"C-u"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-g"}
	queueMessage(t, m, sess.ID, "rebase on main")
	pane := leaveDraft(t, m, sess, "USERTEXT-stray")

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the draft was not stashed out of the message's way")
	}
	after := settledPane(t, m, sess.ID, "rebase on main")
	if strings.Contains(after, "USERTEXT-stray") {
		t.Fatalf("the board typed back a draft the tool's stash holds:\n%s", after)
	}
}

// The stash has one slot. While the tool shows it holding a draft,
// stashing again would destroy that draft, so this one is cleared and typed
// back the way a tool without a stash gets it. Here the stash keys would
// leave the draft standing, so using them holds the message.
func TestInboxClearsADraftWhenTheToolsStashIsTaken(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "stashed-tool")
	m.poller.stashInputKeys["stashed-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["stashed-tool"] = []string{"C-u"}
	queueMessage(t, m, sess.ID, "rebase on main")
	settledPane(t, m, sess.ID, "› stashed")
	pane := leaveDraft(t, m, sess, "USERTEXT-stray")

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("a draft with the stash taken was not cleared out of the message's way")
	}
	after := settledPane(t, m, sess.ID, "rebase on main", "USERTEXT-stray")
	rows := strings.Split(strings.TrimRight(after, "\n"), "\n")
	if strings.Count(after, "USERTEXT-stray") != 1 || !strings.Contains(rows[len(rows)-1], "USERTEXT-stray") {
		t.Fatalf("the cleared draft was not typed back, once, after the message:\n%s", after)
	}
}

// The queued message's own copy in the composer is cleared, not stashed:
// the tool would hand a stashed copy back after the message, leaving the
// words at the prompt a second time.
func TestInboxClearsTheMessagesOwnCopyRatherThanStashingIt(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-u"}
	queueMessage(t, m, sess.ID, "rebase on main")
	settledPane(t, m, sess.ID, "❯")
	if err := m.tmux.Paste(sess.ID, "rebase on main"); err != nil {
		t.Fatalf("paste: %v", err)
	}
	pane := settledPane(t, m, sess.ID, "rebase on main")

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		t.Fatal("the message's own copy was stashed instead of cleared")
	}
}
