package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Claude Code 2.1.339's AskUserQuestion, captured live at 40, 50, 80 and 160
// columns: every frame holding the dialog reads waiting, so a queued
// message's Enter never picks an option, and the frames after it is
// submitted do not.
func TestClaude339QuestionDialogWaits(t *testing.T) {
	engine := defaultEngine(t)
	files, err := filepath.Glob("../dialog/testdata/claude-2.1.339-*.ansi")
	if err != nil || len(files) == 0 {
		t.Fatalf("no frames: %v", err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "claude-2.1.339-"), ".ansi")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			state, matched := engine.RuleMatch("claude", ansi.Strip(string(raw)))
			if strings.HasSuffix(name, "-after-submit") {
				if matched && state == Waiting {
					t.Fatal("an answered dialog still reads waiting")
				}
				return
			}
			if !matched || state != Waiting {
				t.Fatalf("RuleMatch = (%v, %v), want waiting", state, matched)
			}
		})
	}
}

// The legend alone reads waiting, whatever the marker row does: on a
// "text" or "number" question (host-gated, not captured) there may be no
// numbered row at all.
func TestClaude339LegendsAloneWait(t *testing.T) {
	engine := defaultEngine(t)
	for _, legend := range []string{
		"  ↑/↓ to navigate · ←/→ to switch · Enter to select · Esc to cancel",
		"  ↑/↓ to navigate · Enter to select · Esc to cancel",
		"  ↑/↓ to navigate · Enter to submit · ctrl+g to edit in nano · Esc to cancel",
		"  Enter to submit · ctrl+g to edit in \n  nano · Esc to cancel",
		"  Enter to submit · ctrl+g to edit in nano · Esc\n  to cancel",
		"  ↑/↓ to navigate · Space to toggle · Esc to cancel",
		"  ↑/↓ to navigate · ←/→ to switch · Space to toggle · Esc to cancel",
		"  ←/→ to adjust · Enter to submit · Esc to cancel",
	} {
		pane := "  How many replicas should the service run?\n\n" + legend + "\n"
		if state, matched := engine.RuleMatch("claude", pane); !matched || state != Waiting {
			t.Errorf("%q: RuleMatch = (%v, %v), want waiting", legend, state, matched)
		}
	}
}

// Left on the first question tab and Right on the Submit tab do nothing
// (measured: the pane is byte for byte unchanged), so those two free the key
// for the board; between them the arrows step tabs. The legend cannot say
// this below 60 columns, where it drops "←/→ to switch".
func TestClaude339TabsDecideTheArrows(t *testing.T) {
	engine := defaultEngine(t)
	for _, tc := range []struct {
		frame       string
		first, last bool
	}{
		{"w80-q3-first", true, false},
		{"w80-q3-second", false, false},
		{"w40-q3-third", false, false},
		{"w50-q3-submit-unanswered", false, true},
		{"w160-q3-submit-complete", false, true},
		{"w40-q3-first", true, false},
	} {
		raw, err := os.ReadFile("../dialog/testdata/claude-2.1.339-" + tc.frame + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		first, okFirst := engine.DialogStepIsFirst("claude", string(raw))
		last, okLast := engine.DialogStepIsLast("claude", string(raw))
		if !okFirst || !okLast || first != tc.first || last != tc.last {
			t.Errorf("%s: first %v/%v last %v/%v, want %v %v", tc.frame, first, okFirst, last, okLast, tc.first, tc.last)
		}
	}
	// A single question draws no tabs and its legend claims nothing, so the
	// arrows (which do nothing there, measured) stay free.
	raw, err := os.ReadFile("../dialog/testdata/claude-2.1.339-w80-single.ansi")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := engine.DialogStepIsFirst("claude", string(raw)); ok {
		t.Error("a single question read as tabs")
	}
	if engine.DialogOwnsArrows("claude", ansi.Strip(string(raw))) {
		t.Error("a single question claims the arrows")
	}
	multi, err := os.ReadFile("../dialog/testdata/claude-2.1.339-w80-q3-second.ansi")
	if err != nil {
		t.Fatal(err)
	}
	if !engine.DialogOwnsArrows("claude", ansi.Strip(string(multi))) {
		t.Error(`"←/→ to switch" does not claim the arrows`)
	}
}
