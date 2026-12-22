package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
)

// drainOnCapture is drainOnDialog with the focused pane showing a captured
// dialog from the dialog package's testdata.
func drainOnCapture(t *testing.T, capture string) *Model {
	t.Helper()
	pane, err := os.ReadFile(filepath.Join("..", "dialog", "testdata", capture))
	if err != nil {
		t.Fatal(err)
	}
	m := drainOnDialog(t, true)
	m.preview = string(pane)
	return m
}

var dialogCaptures = []string{
	"claude-2.1.284-w50-stepper4-first.ansi",
	"claude-2.1.283-tabs-w80-second.ansi",
	"claude-2.1.284-w50-stepper4-multiselect-ticked.ansi",
	"claude-2.1.283-tabs-w44-multiselect.ansi",
	"claude-2.1.286-w50-multiselect.ansi",
	"claude-2.1.286-w40-multiselect.ansi",
	"claude-2.1.283-tabs-w80-revisit-answered.ansi",
	"claude-2.1.283-tabs-reported-narrow.txt",
	"claude-2.1.283-tabs-w80-review-complete.ansi",
	"claude-2.1.283-tabs-w80-submit-unanswered.ansi",
	"claude-2.1.284-w50-tabs-review-complete.ansi",
	"claude-2.1.284-w50-approval-asked.txt",
	"claude-2.1.284-w50-permission-touch.txt",
	"opencode/opencode-2.0.3-multi1-w100.txt",
	"opencode/opencode-2.0.3-multi1-ticked-w40.txt",
	"opencode/opencode-2.0.3-q3-t1-w100.txt",
	"opencode/opencode-2.0.3-q3-t2-w100.txt",
	"opencode/opencode-2.0.3-q3-t2-custom-typed-w100.txt",
	"opencode/opencode-2.0.3-q2-t2-after-first-w100.txt",
	"opencode/opencode-2.0.3-q1-w100.txt",
	"opencode/opencode-2.0.3-multi1-review-w100.txt",
	"opencode/opencode-2.0.3-q3-review-w100.txt",
	"codex/codex-0.157.0-ask2-q1-w100.txt",
	"codex/codex-0.157.0-ask2-q2-w100.txt",
	"codex/codex-0.157.0-ask1-w100.txt",
	"codex/codex-0.157.0-exec-approval-w100.txt",
}

func TestDialogEnterWaitsForObservedCompletion(t *testing.T) {
	for _, capture := range dialogCaptures {
		t.Run(capture, func(t *testing.T) {
			m := drainOnCapture(t, capture)
			askID := focusedID(t, m)
			m = pressEnter(m)
			if got := focusedName(t, m); got != "ask" {
				t.Fatalf("Enter focused %q before the dialog completed", got)
			}
			pending := onlyLanding(t, m)
			if !pending.probe.dialog || !pending.handOver || pending.early {
				t.Fatal("the dialog answer is not waiting for completion")
			}
			m.applyLandingCheck(landingCheckMsg{id: askID, gen: pending.gen, verdict: landingPending})
			if got := focusedName(t, m); got != "ask" {
				t.Fatalf("an open dialog moved focus to %q", got)
			}
			landAnswer(t, m, askID)
			if got := focusedName(t, m); got != "next" {
				t.Fatalf("a completed dialog left focus on %q", got)
			}
		})
	}
}

func TestADigitOnAnOpenMultiSelectDoesNotHandOver(t *testing.T) {
	for _, capture := range []string{
		"claude-2.1.286-w50-multiselect.ansi",
		"opencode/opencode-2.0.3-multi1-w100.txt",
	} {
		t.Run(capture, func(t *testing.T) {
			m := drainOnCapture(t, capture)
			updated, _ := m.handleFocusKey(tea.KeyPressMsg{Code: '1', Text: "1"})
			m = updated.(*Model)
			if len(m.landings) > 0 {
				lookForLanding(t, m)
			}
			if got := focusedName(t, m); got != "ask" {
				t.Fatalf("a tick on a multi-select moved the drain to %q", got)
			}
		})
	}
}

// A Claude dialog answered, the pane shows the agent at work: the spinner,
// the composer, and under it the footer whose last segment is "esc to
// interrupt". That is the answer having landed. A dialog still up is not.
func TestAWorkingClaudePaneReadsAsTheDialogsAnswer(t *testing.T) {
	engine := liveEngine(t)
	working := strings.Join([]string{
		"⏺ Bash(go test ./...)",
		"✳ Drizzling… (6s · esc to interrupt)",
		"────────────────────",
		"❯ ",
		"────────────────────",
		"  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt",
	}, "\n")
	if !paneAnswered(engine, "claude", working, true) {
		t.Fatal("a Claude pane at work after an answer did not read as the answer")
	}
	raw, err := os.ReadFile(filepath.Join("..", "dialog", "testdata", "claude-2.1.284-w50-permission-bash.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	if paneAnswered(engine, "claude", string(raw), true) {
		t.Fatal("a permission prompt still up read as its answer")
	}
}

// An opencode answer can start and finish its turn before the next look at
// the pane. The dialog is gone and the finished-turn row is already drawn,
// which is the answer having landed -- a key that did nothing would have
// left the dialog up. Reading only "working" timed the answer out and left
// the drain on a session that had plainly taken it.
func TestOpencodeAnswerThatFinishesAtOnceHandsOver(t *testing.T) {
	m := drainOnCapture(t, "opencode/opencode-2.0.3-q1-w100.txt")
	for i := range m.sessions {
		m.sessions[i].Tool = "opencode"
		m.sessions[i].Status = status.Waiting
	}
	m.rebuildRows()
	engine := liveEngine(t)
	finished := strings.Join([]string{
		"     HELLO",
		"     Build · DeepSeek V4.1 Flash · 21m 5s · 137.7 tok/s · 5.1s ttft",
		"  ┃",
		"  ┃  Build auto · DeepSeek V4 Pro (New) OpenCode Go",
		"  ╹▀▀▀▀",
	}, "\n")
	if !paneAnswered(engine, "opencode", finished, true) {
		t.Fatal("a finished opencode turn did not read as the dialog's answer")
	}
	if paneAnswered(engine, "opencode", finished, false) {
		t.Fatal("a composer key read an old finished turn as its answer")
	}

	m = pressEnter(m)
	pending := onlyLanding(t, m)
	pending.probe.paneWorking = func() bool { return paneAnswered(engine, "opencode", finished, true) }
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("an opencode answer that finished at once left focus on %q", got)
	}
}

func TestOpencodeCustomAnswerKeepsFocusUntilWorkResumes(t *testing.T) {
	m := drainOnCapture(t, "opencode/opencode-2.0.3-q1-w100.txt")
	for i := range m.sessions {
		m.sessions[i].Tool = "opencode"
		m.sessions[i].Status = status.Idle
	}
	m.rebuildRows()
	engine, err := status.NewEngine(config.Config{Tools: map[string]config.Tool{
		"opencode": {Rules: []config.Rule{{State: status.Working, Pattern: "."}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	current := strings.ReplaceAll(m.preview, "esc dismiss", "esc close")
	m = pressEnter(m)
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("opening custom input moved focus to %q", got)
	}
	pending := onlyLanding(t, m)
	pending.probe.paneWorking = func() bool { return paneAnswered(engine, "opencode", current, true) }
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "ask" || m.latestSubmission.sessionID != "" {
		t.Fatal("custom input was treated as an answered question")
	}
	current = "Working on the supplied answer"
	lookForLanding(t, m)
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("resuming work left focus on %q", got)
	}
}
