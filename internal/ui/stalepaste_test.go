package ui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
)

// pasteRecord is a transcript record of a user's prompt taken at at, as
// Claude Code writes one.
func pasteRecord(at time.Time, content string) string {
	text, _ := json.Marshal(content)
	return `{"type":"user","timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","message":{"role":"user","content":` + string(text) + `}}`
}

// acceptedPaste is how Claude Code records a prompt that was collapsed
// pastes: their labels, then the pasted contents it attached.
func acceptedPaste(at time.Time, labels string) string {
	return pasteRecord(at, labels+"\n\n<pasted_content id=\"a0fd\">\nsynthetic report body\n</pasted_content>")
}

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

// Only a prompt of nothing but labels with Claude Code's pasted contents
// attached counts. Claude Code 2.1.326 records a label typed as characters
// as a prompt like any other, with nothing attached; that proves no paste.
func TestPastePromptTakesOnlyAPromptOfAttachedPastes(t *testing.T) {
	at := time.Date(2026, 12, 2, 12, 41, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, record, want string
	}{
		{"one paste", acceptedPaste(at, "[Pasted text #48 +7 lines]"), "[Pasted text #48 +7 lines]"},
		{"two pastes", acceptedPaste(at, "[Pasted text #48 +7 lines][Pasted text #52 +19 lines]"), "[Pasted text #48 +7 lines][Pasted text #52 +19 lines]"},
		{"typed literally", pasteRecord(at, "[Pasted text #1 +4 lines] literal typed"), ""},
		{"label alone, nothing attached", pasteRecord(at, "[Pasted text #1 +4 lines]"), ""},
		{"words beside the paste", acceptedPaste(at, "see [Pasted text #48 +7 lines]"), ""},
		{"label inside the paste", pasteRecord(at, "look\n\n<pasted_content id=\"1\">[Pasted text #5 +1 lines]</pasted_content>"), ""},
		{"text parts", `{"type":"user","timestamp":"2026-12-02T12:41:00Z","message":{"content":[{"type":"text","text":"[Pasted text #9 +2 lines]\n\n<pasted_content id=\"1\">x</pasted_content>"}]}}`, "[Pasted text #9 +2 lines]"},
		{"tool result", `{"type":"user","timestamp":"2026-12-02T12:41:00Z","message":{"content":[{"type":"tool_result","content":"[Pasted text #5 +1 lines]\n\n<pasted_content"}]}}`, ""},
		{"meta", `{"type":"user","isMeta":true,"timestamp":"2026-12-02T12:41:00Z","message":{"content":"[Pasted text #5 +1 lines]\n\n<pasted_content"}}`, ""},
		{"no timestamp", `{"type":"user","message":{"content":"[Pasted text #5 +1 lines]\n\n<pasted_content"}}`, ""},
	} {
		got, gotAt, ok := pastePrompt([]byte(tc.record))
		if got != tc.want || ok != (tc.want != "") || ok && !gotAt.Equal(at) {
			t.Errorf("%s: pastePrompt = %q, %v, %v; want %q", tc.name, got, gotAt, ok, tc.want)
		}
	}
}

// heldPaste leaves draft in a composer-tool pane whose transcript holds the
// records built from the session's launch, and runs one delivery of a
// queued message past the hold limit. It reports whether the message went
// in, and the pane after. The stand-in's line kill plays the clear; its
// stash keys leave the draft standing, so stashing holds the message.
func heldPaste(t *testing.T, draft string, records func(launched time.Time) []string) (bool, string) {
	t.Helper()
	m := buildModel(t)
	sess := spawnedSession(t, m, "composer-tool")
	sess, _ = claudeConversation(t, m, sess, records(sess.CreatedAt)...)
	m.poller.stashInputKeys["composer-tool"] = []string{"C-g"}
	m.poller.clearInputKeys["composer-tool"] = []string{"C-u"}
	queueMessage(t, m, sess.ID, "rebase on main")
	pane := leaveDraft(t, m, sess, draft)
	if err := deliverInbox(t, m, sess, queuedHeads(t, m), pane, status.Idle, true); err != nil {
		t.Fatalf("maybeDeliverInbox: %v", err)
	}
	if queued, _ := m.store.QueuedCount(sess.ID); queued == 0 {
		return true, settledPane(t, m, sess.ID, "rebase on main")
	}
	after, err := m.tmux.CapturePane(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	return false, after
}

// A copy of a prompt the conversation took since this launch would come
// straight back out of the stash after the message, where the next Enter
// submits it again, so it is cleared instead and not typed back.
func TestInboxClearsACopyOfAnAcceptedPasteRatherThanStashingIt(t *testing.T) {
	const draft = "[Pasted text #48 +7 lines][Pasted text #52 +19 lines]"
	delivered, after := heldPaste(t, draft, func(launched time.Time) []string {
		return []string{acceptedPaste(launched.Add(time.Second), draft)}
	})
	if !delivered {
		t.Fatalf("a copy of an accepted paste still held the queue:\n%s", after)
	}
	if strings.Contains(after, "[Pasted text") {
		t.Fatalf("the stale labels were left or typed back:\n%s", after)
	}
}

// A draft that only might be a copy is left for someone at the pane: the
// message stays queued and the labels untouched.
func TestInboxHoldsAPasteItCannotProveStale(t *testing.T) {
	const label = "[Pasted text #48 +7 lines]"
	for _, tc := range []struct {
		name    string
		draft   string
		records func(launched time.Time) []string
	}{
		// Claude Code 2.1.326 numbers pastes again from where a resumed
		// conversation left off, so this label can be a fresh paste.
		{"taken before this launch", label, func(launched time.Time) []string {
			return []string{acceptedPaste(launched.Add(-time.Hour), label)}
		}},
		{"label typed as characters", label, func(launched time.Time) []string {
			return []string{pasteRecord(launched.Add(time.Second), label)}
		}},
		{"only part of the draft was taken", label + "[Pasted text #52 +19 lines]", func(launched time.Time) []string {
			return []string{acceptedPaste(launched.Add(time.Second), label)}
		}},
		{"never taken", label, func(time.Time) []string { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivered, after := heldPaste(t, tc.draft, tc.records)
			if delivered || !strings.Contains(after, "❯ "+tc.draft) {
				t.Fatalf("delivered = %v over a paste nobody proved stale:\n%s", delivered, after)
			}
		})
	}
}

// With the stash taken, a paste could only be cleared and typed back as its
// label, its text gone, so it stays exactly as it is and the message waits.
func TestInboxLeavesAPasteItCannotStash(t *testing.T) {
	m := buildModel(t)
	sess := spawnedSession(t, m, "stashed-tool")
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
