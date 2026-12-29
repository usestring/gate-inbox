package ui

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// stepperPane is Claude Code's two-question dialog on its first tab, drawn
// narrow enough for a test pane, and stepperAsked the call behind it.
const stepperPane = "←  ☐ Tooling  ☐ Checks  ✔ Submit  →\n\nWhich package manager?\n\n" +
	"❯ 1. pnpm\n  2. npm\n  3. Type something.\n──────────────\n  4. Chat about this\n\n" +
	"Enter to select · Tab/Arrow keys to navigate · Esc to cancel"

var stepperAsked = []convo.AskQuestion{
	{Header: "Tooling", Question: "Which package manager?", Options: []convo.AskOption{{Label: "pnpm"}, {Label: "npm"}}},
	{Header: "Checks", Question: "Which checks block a merge?", MultiSelect: true,
		Options: []convo.AskOption{{Label: "Lint"}, {Label: "Unit tests"}, {Label: "Licence scan"}}},
}

// multiPane is a lone multi-select, which Claude Code draws with a Submit
// tab of its own.
const multiPane = "←  ☐ Toppings  ✔ Submit  →\n\nWhich toppings?\n\n" +
	"❯ 1. [ ] Cheese\n  2. [ ] Olives\n  3. [ ] Type something\n     Submit\n──────────────\n  4. Chat about this\n\n" +
	"Enter to select · ↑/↓ to navigate · Esc to cancel"

var multiAsked = []convo.AskQuestion{{Header: "Toppings", Question: "Which toppings?", MultiSelect: true,
	Options: []convo.AskOption{{Label: "Cheese"}, {Label: "Olives"}}}}

// formPhone is a phone board whose cursor is on a session holding pane,
// with asked as its pending call, painted once.
func formPhone(t *testing.T, pane string, asked []convo.AskQuestion) (*Model, string) {
	t.Helper()
	return formPhoneLive(t, pane, pane, asked)
}

// formPhoneLive draws the card from preview while the session's live pane
// holds live: a card drawn before the dialog moved on.
func formPhoneLive(t *testing.T, preview, live string, asked []convo.AskQuestion) (*Model, string) {
	t.Helper()
	pane := live
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting, "other": status.Idle})
	for i := range m.sessions {
		m.sessions[i].Tool = "claude-hooked"
	}
	m.rebuildRows()
	sess := sessionNamed(t, m, "ask")
	paintPane(t, m, sess.ID, pane)
	waitForHeldDialog(t, m, sess.ID)
	m.selectSessionRow(t, "ask")
	m.width, m.height = phoneCols, phoneRows
	m.preview = preview
	m.askQuestions = map[string][]convo.AskQuestion{sess.ID: asked}
	m.lastFrame = m.frame()
	return m, sess.ID
}

type askFill struct {
	id      string
	answers []sessioncmd.QuestionAnswer
}

// recordAskFills stands in for the keyed fill, which needs a pane that
// redraws as a dialog does.
func recordAskFills(t *testing.T) *[]askFill {
	t.Helper()
	var fills []askFill
	was := askCardFill
	askCardFill = func(_ *tmux.Driver, id string, _ []convo.AskQuestion, answers []sessioncmd.QuestionAnswer) (sessioncmd.AnsweredQuestion, error) {
		fills = append(fills, askFill{id, answers})
		return sessioncmd.AnsweredQuestion{Submitted: true}, nil
	}
	t.Cleanup(func() { askCardFill = was })
	return &fills
}

// tapRun taps text and runs what the tap returns, the way the event loop
// would deliver a finished fill.
func tapRun(t *testing.T, m *Model, text string) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.lastFrame), "\n") {
		if i := strings.Index(line, text); i >= 0 {
			cmd, _ := m.clickBoard(tea.MouseClickMsg{X: len([]rune(line[:i])), Y: y, Button: tea.MouseLeft})
			deliverAskFill(m, cmd)
			m.lastFrame = m.frame()
			return
		}
	}
	t.Fatalf("%q is not on the frame:\n%s", text, ansi.Strip(m.lastFrame))
}

// deliverAskFill hands a finished fill back to the model. The tick an arm
// returns sleeps out its whole window, which a test must not wait on, so a
// cmd that has not answered within a moment is left to itself.
func deliverAskFill(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if filled, ok := msg.(askFilledMsg); ok {
			m.askFilled(filled)
		}
	case <-time.After(time.Second):
	}
}

func frameHas(t *testing.T, m *Model, want ...string) {
	t.Helper()
	frame := ansi.Strip(m.lastFrame)
	for _, w := range want {
		if !strings.Contains(frame, w) {
			t.Errorf("the frame is missing %q:\n%s", w, frame)
		}
	}
}

// A dialog of several questions shows one at a time, with its progress and
// the child's own choices, not the dialog's free-text and chat rows.
func TestAPhoneShowsAStepperOneQuestionAtATime(t *testing.T) {
	m, _ := formPhone(t, stepperPane, stepperAsked)
	frameHas(t, m, "ask asks · 1/2 Tooling", "Which package manager?", "a  pnpm", "b  npm")
	frame := ansi.Strip(m.lastFrame)
	if strings.Contains(frame, "Type something") || strings.Contains(frame, "Which checks") {
		t.Errorf("the card drew a harness row or a later question:\n%s", frame)
	}
	if !strings.Contains(frame, "○ other") {
		t.Errorf("the card pushed the sessions off the list:\n%s", frame)
	}
}

// An answer moves the card on at once and keys nothing; a box toggles.
func TestAnAnswerAdvancesAndABoxToggles(t *testing.T) {
	fills := recordAskFills(t)
	m, _ := formPhone(t, stepperPane, stepperAsked)
	tapRun(t, m, "a  pnpm")
	frameHas(t, m, "2/2 Checks", "Which checks block a merge?", "a  [ ] Lint", "review →")
	tapRun(t, m, "a  [ ] Lint")
	tapRun(t, m, "c  [ ] Licence scan")
	tapRun(t, m, "a  [x] Lint")
	frameHas(t, m, "a  [ ] Lint", "c  [x] Licence scan")
	tapRun(t, m, "review →")
	frameHas(t, m, "ask asks · review", "a  Tooling: pnpm", "b  Checks: Licence scan", "submit 2 answers")
	if len(*fills) != 0 {
		t.Fatalf("a pick or a tick reached the pane: %+v", *fills)
	}
}

// Submit takes two taps, and sends every answer at once.
func TestSubmitTakesTwoTapsAndSendsEveryAnswer(t *testing.T) {
	fills := recordAskFills(t)
	m, id := formPhone(t, stepperPane, stepperAsked)
	tapRun(t, m, "b  npm")
	tapRun(t, m, "b  [ ] Unit tests")
	tapRun(t, m, "a  [ ] Lint")
	tapRun(t, m, "review →")
	tapRun(t, m, "submit 2 answers")
	if len(*fills) != 0 {
		t.Fatalf("one tap on submit sent: %+v", *fills)
	}
	frameHas(t, m, "tap again: submit")
	tapRun(t, m, "tap again: submit")
	want := []sessioncmd.QuestionAnswer{{Question: "1", Answer: "npm"}, {Question: "2", Ticks: []string{"Unit tests", "Lint"}}}
	if len(*fills) != 1 || (*fills)[0].id != id || !reflect.DeepEqual((*fills)[0].answers, want) {
		t.Fatalf("fills = %+v, want one with %+v", *fills, want)
	}
	if m.errBar.text != "answered ask" {
		t.Errorf("err = %q", m.errBar.text)
	}
}

// A multi-select moves on only with a box ticked.
func TestAMultiSelectNeedsATick(t *testing.T) {
	m, _ := formPhone(t, stepperPane, stepperAsked)
	tapRun(t, m, "a  pnpm")
	tapRun(t, m, "review →")
	if m.errBar.text != "tick at least one" {
		t.Errorf("err = %q", m.errBar.text)
	}
	frameHas(t, m, "2/2 Checks")
}

// The review page goes back to a question, showing the answer it has.
func TestTheReviewGoesBackToAQuestion(t *testing.T) {
	m, _ := formPhone(t, stepperPane, stepperAsked)
	tapRun(t, m, "a  pnpm")
	tapRun(t, m, "a  [ ] Lint")
	tapRun(t, m, "review →")
	tapRun(t, m, "a  Tooling: pnpm")
	frameHas(t, m, "1/2 Tooling", "a  ✓ pnpm")
	tapRun(t, m, "b  npm")
	tapRun(t, m, "← back")
	frameHas(t, m, "1/2 Tooling", "b  ✓ npm")
}

// The hotkey menu answers the card from a keyboard: letters for rows, enter
// for the row that moves on.
func TestTheMenuAnswersAForm(t *testing.T) {
	fills := recordAskFills(t)
	m, _ := formPhone(t, stepperPane, stepperAsked)
	m.openQuickMode()
	press := func(msg tea.KeyPressMsg) {
		_, cmd := m.handleQuickKey(msg)
		deliverAskFill(m, cmd)
		m.lastFrame = m.frame()
	}
	press(letter('a'))
	press(letter('c'))
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	frameHas(t, m, "review", "Checks: Licence scan")
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(*fills) != 0 {
		t.Fatal("one enter on the review page submitted")
	}
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(*fills) != 1 {
		t.Fatalf("two enters did not submit: %+v (err %q)", *fills, m.errBar.text)
	}
}

// A card drawn for one dialog never answers the one the pane holds now.
func TestAStaleFormDoesNotSubmit(t *testing.T) {
	fills := recordAskFills(t)
	m, _ := formPhoneLive(t, stepperPane, askCardPane, stepperAsked)
	tapRun(t, m, "a  pnpm")
	tapRun(t, m, "a  [ ] Lint")
	tapRun(t, m, "review →")
	tapRun(t, m, "submit 2 answers")
	tapRun(t, m, "tap again: submit")
	if len(*fills) != 0 {
		t.Fatalf("a stale card answered: %+v", *fills)
	}
	if !strings.Contains(m.errBar.text, "asking something else") {
		t.Errorf("err = %q", m.errBar.text)
	}
}

// A lone multi-select has its Submit under its boxes.
func TestALoneMultiSelectSubmitsUnderItsBoxes(t *testing.T) {
	fills := recordAskFills(t)
	m, _ := formPhone(t, multiPane, multiAsked)
	frameHas(t, m, "ask asks", "Which toppings?", "a  [ ] Cheese", "b  [ ] Olives", "↵  submit")
	if strings.Contains(ansi.Strip(m.lastFrame), "1/1") {
		t.Error("a single question shows progress")
	}
	tapRun(t, m, "b  [ ] Olives")
	tapRun(t, m, "↵  submit")
	tapRun(t, m, "tap again: submit")
	want := []sessioncmd.QuestionAnswer{{Question: "1", Ticks: []string{"Olives"}}}
	if len(*fills) != 1 || !reflect.DeepEqual((*fills)[0].answers, want) {
		t.Fatalf("fills = %+v, want %+v", *fills, want)
	}
}

// A lone multi-select reads whole off the pane's colours, with no call from
// the transcript, which the poller only reads for a dialog of several.
func TestALoneMultiSelectReadsWithoutATranscript(t *testing.T) {
	raw, err := os.ReadFile("../dialog/testdata/claude-2.1.286-w50-multiselect.ansi")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := askingPhone(t)
	m.preview = string(raw)
	m.lastFrame = m.frame()
	frameHas(t, m, "Which toppings do you want?", "a  [ ] Cheese", "d  [ ] Onions", "↵  submit")
}

// A short phone keeps Submit on the review page, giving up the how-to and
// back rows first.
func TestAShortPhoneKeepsSubmit(t *testing.T) {
	m, _ := formPhone(t, stepperPane, stepperAsked)
	tapRun(t, m, "a  pnpm")
	tapRun(t, m, "a  [ ] Lint")
	tapRun(t, m, "review →")
	m.height = 14
	m.lastFrame = m.frame()
	frameHas(t, m, "submit 2 answers")
}
