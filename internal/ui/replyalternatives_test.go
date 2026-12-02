package ui

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestReplyContextStartsFromTheLatestAssistantTurn(t *testing.T) {
	messages := []search.Message{
		{Role: "user", Text: "Add keyboard shortcuts"},
		{Role: "tool", Text: "tool output"},
		{Role: "assistant", Text: "Shortcuts work in the main view."},
	}
	context := replyContext(messages)
	if len(context) != 2 || context[0].Role != "user" || context[1].Text != messages[2].Text {
		t.Fatalf("model context = %+v", context)
	}
	messages = append(messages, search.Message{Role: "user", Text: "Check the side panel"})
	if got := replyContext(messages); len(got) != 0 {
		t.Fatalf("offered replies while the latest user message was unanswered: %+v", got)
	}
}

func finishedReplyPane(t *testing.T, m *Model) store.Session {
	t.Helper()
	sess := store.Session{ID: "finished", Name: "finished", Tool: "claude", Cwd: t.TempDir(),
		Status: status.Finished, CreatedAt: m.now(), LastStatusAt: m.now()}
	if err := m.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	if err := m.tmux.Create(sess.ID, sess.Cwd, "cat", nil, 80, 24); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	return sess
}

func TestReplyAlternativesUseSeparateUnsentShortcuts(t *testing.T) {
	m := buildModel(t)
	finishedReplyPane(t, m)
	m.selectSessionRow(t, "finished")
	sess, _ := m.selected()
	m.openQuickMode()
	if cmd := m.scheduleReplies(); cmd != nil {
		t.Fatal("default-off feature scheduled generation")
	}
	m.replyAlternatives = true
	turn, ok := m.replyTurn(sess)
	if !ok {
		t.Fatal("finished session is ineligible")
	}
	options := [2]string{"Check the tests.", "Show the diff."}
	m.replies.entries = map[string]*replyEntry{sess.ID: {turn: turn, options: options}}
	width := textfmt.Width(keymap.Display("alt+1") + " " + options[0] + "   " + keymap.Display("alt+2") + " " + options[1])
	if bar := ansi.Strip(m.viewQuickBar(width, 1)); !strings.Contains(bar, options[0]) || !strings.Contains(bar, options[1]) {
		t.Fatalf("narrow menu omitted a reply: %q", bar)
	}
	pasted := recordPastes(t)
	m.handleQuickKey(tea.KeyPressMsg{Code: '1', Mod: tea.ModAlt})
	m.enterFocusOn(t, "finished")
	loadStoredRows(t, m)
	m.openQuickMode()
	m.handleQuickKey(tea.KeyPressMsg{Code: '2', Mod: tea.ModAlt})
	if !reflect.DeepEqual(*pasted, options[:]) || len(m.landings) != 0 {
		t.Fatalf("pasted %q with %d submissions", *pasted, len(m.landings))
	}

	m.openQuickMode()
	m.rows[m.cursor].sess.LastStatusAt = turn.finished.Add(time.Second)
	if entry := m.replyMenuEntry(); entry != nil {
		t.Fatalf("old options survived a new turn: %q", entry.options)
	}
	m.snips.Snippets = append(m.snips.Snippets, snippets.Snippet{Key: "u", Chord: "alt+1"})
	if got := m.replyKeys(); got != ([2]string{"alt+2", "alt+3"}) {
		t.Fatalf("shortcuts overrode a configured snippet: %q", got)
	}
}

func TestReplyTriageHoldsPendingFinishAndHandsOverAtDeadline(t *testing.T) {
	m := buildModel(t)
	finishedReplyPane(t, m)
	m.triage = true
	m.replyAlternatives = true
	m.waitForReplies = true
	now := time.Now()
	m.clock = func() time.Time { return now }
	m.rebuildRows()
	sess := m.sessions[0]
	turn, ok := m.replyTurn(sess)
	if !ok {
		t.Fatal("finished turn is not eligible")
	}
	cancel := context.CancelFunc(func() {})
	started := now.Add(-m.replyEstimate())
	entry := &replyEntry{turn: turn, cancel: cancel, started: started, deadline: now.Add(time.Second)}
	m.replies.entries = map[string]*replyEntry{sess.ID: entry}

	if cmd := m.advanceTriage(""); cmd == nil || m.mode != modeList || m.replies.hold == nil {
		t.Fatalf("pending reply was presented immediately: mode %v", m.mode)
	}
	if entry.hold.After(now.Add(replyHoldLimit)) {
		t.Fatal("hold exceeds the handoff budget")
	}
	now = entry.hold
	if cmd := m.resumeReplyTriage(); cmd == nil || m.mode != modeFocus || focusedName(t, m) != sess.Name {
		t.Fatalf("held session never reached the operator: mode %v", m.mode)
	}
	if got := m.replyHoldUntil(store.Session{ID: sess.ID, Status: status.Waiting}, now); !got.IsZero() {
		t.Fatal("structured dialog waited for a generated reply")
	}
}
