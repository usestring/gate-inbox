package status

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// Before a message is pasted over a cleared draft, the composer has to be
// seen empty. A screen with no composer under the caret -- what a capture
// shows while the tool is redrawing -- reads as no draft, but it is not an
// empty composer, and pasting on it sent a message in with the draft still
// standing.
func TestComposerEmptyNeedsTheComposerOnScreen(t *testing.T) {
	engine, err := NewEngine(config.Config{Tools: map[string]config.Tool{
		"claude": {ActivityCutoff: `(?m)^❯`},
	}})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	for _, tc := range []struct {
		name           string
		caretX, caretY int
		rows           []string
		want           bool
	}{
		{"empty prompt", 2, 1, []string{"output", "❯ "}, true},
		{"placeholder after the caret", 2, 0, []string{"❯ Try \"fix the test\""}, true},
		{"draft on the prompt", 27, 0, []string{"❯ [Pasted text #2 +9 lines]"}, false},
		{"draft above a newline", 2, 1, []string{"❯ first line", "  "}, false},
		{"caret on a blank row mid-redraw", 27, 5, []string{"", "", "", "", "", ""}, false},
		{"caret below the screen it read", 27, 9, []string{"output", "❯ [Pasted text #2 +9 lines]"}, false},
		{"caret on transcript far from the prompt", 0, 1, []string{"❯ earlier prompt", "  its reply", "", "❯ "}, false},
	} {
		clean := strings.Join(tc.rows, "\n")
		if got := engine.ComposerEmpty("claude", clean, tc.caretX, tc.caretY); got != tc.want {
			t.Errorf("%s: ComposerEmpty = %v, want %v", tc.name, got, tc.want)
		}
		if tc.want && engine.DraftText("claude", clean, tc.caretX, tc.caretY) != "" {
			t.Errorf("%s: an empty composer read as a draft", tc.name)
		}
	}
}
