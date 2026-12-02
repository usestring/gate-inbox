package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
)

// What a Claude Code transcript records for a prompt that was a collapsed
// paste: the composer's labels, then the pasted text it stood for.
const acceptedPasteRecord = `{"type":"user","message":{"role":"user","content":"[Pasted text #48 +7 lines]\n\n<pasted_content id=\"a0fd\">\nsynthetic report body\n</pasted_content>"}}`

func TestPasteLabelsOnlyTakesADraftOfNothingButLabels(t *testing.T) {
	for _, tc := range []struct {
		draft string
		want  []string
	}{
		{"[Pasted text #48 +7 lines][Pasted text #52 +19 lines]", []string{"[Pasted text #48 +7 lines]", "[Pasted text #52 +19 lines]"}},
		{"[Pasted text #3]", []string{"[Pasted text #3]"}},
		{"mine [Pasted text #1 +3 lines] tail", nil},
		{"rebase on main", nil},
		{"", nil},
	} {
		got, ok := pasteLabelsOnly(tc.draft)
		if ok != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Errorf("pasteLabelsOnly(%q) = %q, %v; want %q", tc.draft, got, ok, tc.want)
		}
	}
}

// Only the prompt's own text counts: a label quoted inside the pasted
// contents was never in the composer.
func TestPromptPasteLabelsReadsOnlyThePromptsOwnText(t *testing.T) {
	for _, tc := range []struct {
		name, record string
		want         []string
	}{
		{"string prompt", acceptedPasteRecord, []string{"[Pasted text #48 +7 lines]"}},
		{"text parts", `{"type":"user","message":{"content":[{"type":"text","text":"[Pasted text #9 +2 lines] go"}]}}`, []string{"[Pasted text #9 +2 lines]"}},
		{"label inside the paste", `{"type":"user","message":{"content":"look\n\n<pasted_content id=\"1\">[Pasted text #5 +1 lines]</pasted_content>"}}`, nil},
		{"tool result", `{"type":"user","message":{"content":[{"type":"tool_result","content":"[Pasted text #5 +1 lines]"}]}}`, nil},
		{"meta", `{"type":"user","isMeta":true,"message":{"content":"[Pasted text #5 +1 lines]"}}`, nil},
		{"assistant", `{"type":"assistant","message":{"content":"[Pasted text #5 +1 lines]"}}`, nil},
	} {
		if got := promptPasteLabels([]byte(tc.record)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: promptPasteLabels = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A label the conversation already took is a copy of an accepted prompt.
// Stashed, the tool would hand it back after the message, where the next
// Enter submits it again, so it is cleared instead and not typed back. The
// stand-in's line kill plays the clear; its stash keys would leave the
// label standing and hold the message.
func TestInboxClearsACopyOfAnAcceptedPasteRatherThanStashingIt(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	sess, _ = claudeConversation(t, m, sess, acceptedPasteRecord)
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-u"}
	queueMessage(t, m, sess.ID, "rebase on main")
	const label = "[Pasted text #48 +7 lines]"
	pane := leaveDraft(t, m, sess, label)

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 0 {
		after, _ := m.tmux.CapturePane(sess.ID)
		t.Fatalf("a copy of an accepted paste still held the queue:\n%s", after)
	}
	after := settledPane(t, m, sess.ID, "rebase on main")
	if strings.Contains(after, label) {
		t.Fatalf("the stale label was left or typed back:\n%s", after)
	}
}

// A label the transcript does not hold may be a paste someone is about to
// send. With the stash taken it could only be cleared and typed back as its
// label, its text gone, so it stays exactly as it is and the message waits.
func TestInboxLeavesAPasteItCannotStash(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "stashed-tool")
	sess, _ = claudeConversation(t, m, sess, acceptedPasteRecord)
	m.poller.stashInputKeys["stashed-tool"] = []string{"C-u"}
	m.poller.clearInputKeys["stashed-tool"] = []string{"C-u"}
	queueMessage(t, m, sess.ID, "rebase on main")
	const label = "[Pasted text #49 +3 lines]"
	pane := leaveDraft(t, m, sess, label)

	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued != 1 {
		t.Fatal("a message went in over a paste that could not be set aside whole")
	}
	after, err := m.tmux.CapturePane(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after, "❯ "+label) || strings.Contains(after, "rebase on main") {
		t.Fatalf("the operator's paste was touched:\n%s", after)
	}
	if !m.poller.draftBackingOff(sess.ID) {
		t.Fatal("the held paste was not backed off, so it is retried every pass")
	}
}
