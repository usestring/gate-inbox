package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/status"
)

const askCardPane = "Run the migration against staging?\n❯ 1. Yes\n  2. Yes, and don't ask again\n  3. No\nEnter to select · Esc to cancel"

// askingPhone is a phone-sized board whose cursor is on a session holding a
// three-choice dialog, painted once.
func askingPhone(t *testing.T) (*Model, string) {
	t.Helper()
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "other": status.Idle})
	for i := range m.sessions {
		m.sessions[i].Tool = "claude-hooked"
	}
	m.rebuildRows()
	sess := sessionNamed(t, m, "ask")
	paintPane(t, m, sess.ID, askCardPane)
	waitForHeldDialog(t, m, sess.ID)
	m.selectSessionRow(t, "ask")
	m.width, m.height = phoneCols, phoneRows
	m.preview = askCardPane
	m.lastFrame = m.frame()
	return m, sess.ID
}

// tapText clicks the first cell of text wherever it is on the frame.
func tapText(t *testing.T, m *Model, text string) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.lastFrame), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			m.handleMouse(tea.MouseClickMsg{X: textfmt.Width(line[:i]), Y: y, Button: tea.MouseLeft})
			m.lastFrame = m.frame()
			return
		}
	}
	t.Fatalf("%q is not on the frame:\n%s", text, ansi.Strip(m.lastFrame))
}

// On a phone the list says what the selected session is asking, with its
// choices lettered, where a desk would show the preview.
func TestAPhoneShowsTheWaitingQuestion(t *testing.T) {
	m, _ := askingPhone(t)
	frame := ansi.Strip(m.lastFrame)
	for _, want := range []string{"ask asks", "Run the migration against staging?", "a  Yes", "b  Yes, and don't ask again", "c  No", "tap twice"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the phone frame is missing %q:\n%s", want, frame)
		}
	}
	if !strings.Contains(frame, "◆ ask ") || !strings.Contains(frame, "○ other") {
		t.Errorf("the card pushed the sessions off the list:\n%s", frame)
	}

	wide := *m
	wide.width, wide.height = 200, 50
	if strings.Contains(ansi.Strip(wide.frame()), "tap twice") {
		t.Error("a desk drew the ask card; its preview already shows the question")
	}
}

// One tap arms a choice and says so; it answers nothing.
func TestOneTapArmsAChoice(t *testing.T) {
	m, _ := askingPhone(t)
	tapText(t, m, "b  Yes, and")
	if strings.HasPrefix(m.errBar.text, "picked") {
		t.Fatalf("one tap answered the dialog: %q", m.errBar.text)
	}
	if !strings.Contains(ansi.Strip(m.lastFrame), "tap again: Yes, and don't ask again") {
		t.Fatalf("the armed choice does not say so:\n%s", ansi.Strip(m.lastFrame))
	}
}

// A second tap on the armed choice answers it.
func TestASecondTapAnswers(t *testing.T) {
	m, _ := askingPhone(t)
	tapText(t, m, "c  No")
	passTapBounce(m)
	tapText(t, m, "c  tap again")
	if !strings.HasPrefix(m.errBar.text, "picked C. No") {
		t.Fatalf("err = %q, want the third choice picked", m.errBar.text)
	}
}

// A tap that lands on another choice re-arms rather than answering either.
func TestATapOnAnotherChoiceReArms(t *testing.T) {
	m, _ := askingPhone(t)
	tapText(t, m, "a  Yes")
	tapText(t, m, "c  No")
	if strings.HasPrefix(m.errBar.text, "picked") {
		t.Fatalf("two taps on different choices answered: %q", m.errBar.text)
	}
	if !strings.Contains(ansi.Strip(m.lastFrame), "c  tap again: No") {
		t.Fatalf("the second choice is not the armed one:\n%s", ansi.Strip(m.lastFrame))
	}
}

// The arm lapses: a second tap after the window is a first tap again.
func TestAnArmLapses(t *testing.T) {
	m, _ := askingPhone(t)
	tapText(t, m, "c  No")
	m.askArm.until = m.now().Add(-1)
	m.lastFrame = m.frame()
	tapText(t, m, "c  No")
	if strings.HasPrefix(m.errBar.text, "picked") {
		t.Fatalf("a tap after the window answered: %q", m.errBar.text)
	}
}

// A card too tall for a short phone gives up the question's rows before the
// choices, and keeps the list its floor.
func TestAShortPhoneKeepsTheChoices(t *testing.T) {
	m, _ := askingPhone(t)
	m.height = 14
	frame := ansi.Strip(m.frame())
	if !strings.Contains(frame, "a  Yes") {
		t.Fatalf("a short phone lost the choices:\n%s", frame)
	}
}

// A long prompt keeps its tail: the question comes after the diff or the
// command it is about.
func TestALongPromptKeepsTheQuestion(t *testing.T) {
	m, _ := askingPhone(t)
	long := strings.Repeat("+ a line of the diff being proposed\n", 6) + askCardPane
	m.preview = long
	frame := ansi.Strip(m.frame())
	if !strings.Contains(frame, "staging?") {
		t.Fatalf("the question was cut for the diff above it:\n%s", frame)
	}
}
