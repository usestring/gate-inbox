package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
)

// piRule is the rule pi's editor and its pickers are framed by.
const piRule = "────────────────────────────────────────"

// drainOnPi is a triage drain focused on a pi-shaped pane: no prompt marker,
// the editor between two rules, a cwd and usage footer under them, and the
// picker rule the board's pi block ships, which reads a picker closed by
// pi's cancel legend as waiting. Its status is not waiting: pi's status comes
// from its extension's hooks, and no hook reports a picker of pi's own.
func drainOnPi(t *testing.T, frame []string) (*Model, string) {
	t.Helper()
	m := drainOnComposer(t)
	id := focusedID(t, m)
	m.cfg.Tools["pichat"] = config.Tool{
		Command:           "cat" + soleWriter,
		DefaultStatus:     status.Finished,
		ActivityCutoff:    `(?ms)\A.*^─{8,}[ \t]*$`,
		ChromeLine:        `^[ \t]*─{8,}[ \t]*$`,
		InputBetweenRules: true,
		Rules: []config.Rule{{
			State:   status.Waiting,
			Pattern: `(?mi)^[^\n]*\bescape/ctrl\+c\s+(?:to\s+)?cancel\)?[ \t]*\n(?:[ \t]*\n)*─{8,}[ \t]*(?:\n[^\n]*){0,2}(?:\n[ \t]*)*\z`,
		}},
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.engine = engine
	for i := range m.sessions {
		m.sessions[i].Tool = "pichat"
	}
	m.rebuildRows()
	// The pane is a shell: draw the frame and hold it there, the way pi
	// holds its screen, with no shell prompt drawn under the footer.
	path := filepath.Join(t.TempDir(), "frame")
	if err := os.WriteFile(path, []byte(strings.Join(frame, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	// fixtureguard: runs in a pane of this test's private tmux server, which the next run's tmuxtest.Main reaps if this run is killed.
	if err := m.tmux.SendText(id, "clear; cat "+path+"; sleep 600\n"); err != nil {
		t.Fatal(err)
	}
	pane := waitForPaneText(t, m, id, frame[len(frame)-1])
	// fixtureguard: text this test compares against, never run.
	if strings.Contains(pane, "sleep 600") {
		// fixtureguard: text this test compares against, never run.
		pane = waitForPaneGone(t, m, id, "sleep 600")
	}
	return m, id
}

// waitForPaneGone waits for text to leave the pane, as the clear in front of
// a drawn frame takes the typed command away.
func waitForPaneGone(t *testing.T, m *Model, id, text string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		pane, err := m.tmux.CapturePane(id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(ansi.Strip(pane), text) {
			return pane
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane kept %q:\n%s", text, ansi.Strip(pane))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func piFooter() []string {
	return []string{"~/repo", "0.0%/1.0M (auto)   (opencode-go) deepseek-v4.1-flash"}
}

// Pi's /model picker, as pi 1.5.2 draws it in place of the editor, cut to
// fit the test pane's width.
func piModelPicker() []string {
	return append([]string{
		piRule,
		"Only showing models from configured providers.",
		">",
		"→ ✓ deepseek-v4.1-flash [opencode-go] · default",
		"    amazon.nova-lite-v1:0 [amazon-bedrock]",
		"  (1/242)",
		"  Enter to select · Ctrl+S default · Escape/Ctrl+C to cancel",
		piRule,
	}, piFooter()...)
}

func piEditor(text string) []string {
	return append([]string{piRule, text, piRule}, piFooter()...)
}

// Enter on a model in pi's picker picks it; it is not an answer, so the drain
// keeps the operator on the session instead of moving them to the next one.
func TestPiModelPickerEnterStaysInTheSession(t *testing.T) {
	m, id := drainOnPi(t, piModelPicker())
	m = pressEnter(m)
	if m.mode != modeFocus || focusedID(t, m) != id {
		t.Fatalf("Enter in pi's model picker moved the operator to %q", focusedName(t, m))
	}
	pending := onlyLanding(t, m)
	if pending.early || m.isMuted(pending.sess) {
		t.Fatal("Enter in pi's model picker took the immediate composer handover")
	}
	if !pending.probe.dialog {
		t.Fatal("pi's model picker was not read as a dialog")
	}
}

// /model typed into pi's marker-less editor opens the picker rather than
// prompting the agent, so its Enter stays too.
func TestPiSlashCommandEnterStaysInTheSession(t *testing.T) {
	m, id := drainOnPi(t, piEditor("/model"))
	m = pressEnter(m)
	if m.mode != modeFocus || focusedID(t, m) != id {
		t.Fatalf("Enter on pi's /model moved the operator to %q", focusedName(t, m))
	}
	if onlyLanding(t, m).early {
		t.Fatal("a pi slash command took the immediate composer handover")
	}
}

// A prompt in pi's editor is still an answer, and hands over at once.
func TestPiPromptEnterStillHandsOver(t *testing.T) {
	m, _ := drainOnPi(t, piEditor("fix the build"))
	m = pressEnter(m)
	if got := focusedName(t, m); got != "next" {
		t.Fatalf("a pi prompt's Enter focused %q, want next", got)
	}
}
