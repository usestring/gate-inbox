package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
)

// restingPhone is a phone-sized board whose cursor is on a finished session,
// with two snippets on file, painted once.
func restingPhone(t *testing.T) (*Model, string) {
	t.Helper()
	m := buildModel(t)
	writeSnippets(t, m, []snippets.Snippet{
		{Key: "y", Label: "yes", Text: "yes please"},
		{Key: "t", Label: "continue", Text: "carry on"},
	})
	liveTriageFleet(t, m, map[string]string{"done": status.Finished, "other": status.Working})
	m.rebuildRows()
	sess := sessionNamed(t, m, "done")
	m.selectSessionRow(t, "done")
	m.width, m.height = phoneCols, phoneRows
	m.lastFrame = m.frame()
	return m, sess.ID
}

// tapTextCmd is tapText that keeps the command the tap returned.
func tapTextCmd(t *testing.T, m *Model, text string) tea.Cmd {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.lastFrame), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			_, cmd := m.handleMouse(tea.MouseClickMsg{X: textfmt.Width(line[:i]), Y: y, Button: tea.MouseLeft})
			m.lastFrame = m.frame()
			return cmd
		}
	}
	t.Fatalf("%q is not on the frame:\n%s", text, ansi.Strip(m.lastFrame))
	return nil
}

// On a phone a session at rest offers its replies as taps; a desk does not,
// its footer names their chords.
func TestAPhoneOffersRepliesToASessionAtRest(t *testing.T) {
	m, _ := restingPhone(t)
	frame := ansi.Strip(m.lastFrame)
	if !strings.Contains(frame, "reply continue · yes") {
		t.Fatalf("the phone frame has no reply bar:\n%s", frame)
	}
	wide := *m
	wide.width, wide.height = 200, 50
	if strings.Contains(ansi.Strip(wide.frame()), "reply continue · yes") {
		t.Error("a desk drew the reply bar")
	}
	m.selectSessionRow(t, "other")
	if strings.Contains(ansi.Strip(m.frame()), "reply yes") {
		t.Error("a working session was offered replies")
	}
}

// One tap arms a reply, and only the second on it sends.
func TestTheReplyBarSendsOnTheSecondTap(t *testing.T) {
	m, id := restingPhone(t)
	if cmd := tapTextCmd(t, m, "continue"); m.replyArm.key != "t" {
		t.Fatalf("one tap did not arm the reply (cmd %v)", cmd != nil)
	}
	if !strings.Contains(ansi.Strip(m.lastFrame), "tap again: continue") {
		t.Fatalf("the armed reply does not say so:\n%s", ansi.Strip(m.lastFrame))
	}
	passTapBounce(m)
	cmd := tapTextCmd(t, m, "tap again: continue")
	if m.replyArm.key != "" {
		t.Fatal("the send left the reply armed")
	}
	m.finishSends(t, cmd)
	waitForPaneText(t, m, id, "carry on")
}

// A tap on another reply re-arms rather than sending either.
func TestATapOnAnotherReplyReArms(t *testing.T) {
	m, _ := restingPhone(t)
	tapTextCmd(t, m, "yes")
	tapTextCmd(t, m, "continue")
	if m.replyArm.key != "t" {
		t.Fatalf("armed %q, want the second reply", m.replyArm.key)
	}
}

// A session holding a dialog is answered on the dialog, never with a sentence
// typed over its choices.
func TestADialogTakesTheReplyBarsPlace(t *testing.T) {
	m, _ := askingPhone(t)
	writeSnippets(t, m, []snippets.Snippet{{Key: "y", Label: "yes", Text: "yes please"}})
	if frame := ansi.Strip(m.frame()); strings.Contains(frame, "reply yes") {
		t.Fatalf("a session on a dialog was offered replies:\n%s", frame)
	}
}
