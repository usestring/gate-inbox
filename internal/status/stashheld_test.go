package status

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// Claude Code 2.1.322 marks a held stash on the status row above its
// composer, at any pane width. Stashing again would overwrite that draft, so
// the shipped config has to recognise the row, and must not mistake the same
// row without a stash for one.
func TestStashHeldReadsClaudesStashedRow(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	rule := "────────────────────────────────────────"
	for _, tc := range []struct {
		name string
		row  string
		want bool
	}{
		{"wide pane", "                    ◐ medium · /effort · › stashed", true},
		{"narrow pane, beside a hint", "          Ctrl+Y to paste deleted text · › stashed", true},
		{"nothing stashed", "                    ◐ medium · /effort", false},
	} {
		pane := tc.row + "\n" + rule + "\n❯ draft\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
		if got := engine.StashHeld("claude", pane); got != tc.want {
			t.Errorf("%s: StashHeld = %v, want %v", tc.name, got, tc.want)
		}
	}
}
