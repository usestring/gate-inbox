package status

import (
	"os"
	"strings"
	"testing"
)

// Claude Code 2.1.358 lowercases the legend under its selection dialogs:
// "enter to confirm · esc to exit" on the add-directory trust prompt, whose
// choices carry no number. Read as idle, the question never reached the
// queue, and a queued message's Enter would have picked "No, exit". The
// frame follows a live 2.1.358 pane with its words replaced.
func TestClaude358LowercaseConfirmLegendIsWaiting(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-2.1.358-add-directory.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := string(raw)
	engine := defaultEngine(t)
	if got, matched := engine.Match("claude", pane); got != Waiting || !matched {
		t.Fatalf("Match() = (%q, %t), want (%q, true)", got, matched, Waiting)
	}
	if got := engine.TypingHold("claude", pane); got != Waiting {
		t.Fatalf("TypingHold() = %q, want %q", got, Waiting)
	}
	if got := engine.DeliveryHold("claude", pane); got != Waiting {
		t.Fatalf("DeliveryHold() = %q, want %q", got, Waiting)
	}
}

// The lowercase legend is read only where the capitalised one is: as a legend
// segment of its own line, never inside prose or quoted source.
func TestLowercaseDialogLegendsReadLikeCapitalisedOnes(t *testing.T) {
	engine := defaultEngine(t)
	cases := []struct {
		name string
		pane string
		want string
	}{
		{"legend with a cancel segment",
			" ❯ 1. Yes, I trust this folder\n   2. No, exit\n enter to confirm · esc to cancel", Waiting},
		{"legend alone on its line",
			"Do you want to proceed?\n  Yes\n  No\n enter to confirm\n", Waiting},
		{"legend after a select segment",
			"Run rm build.tmp?\n  Allow once\n  Deny\n  ↑/↓ to select, enter to confirm\n", Waiting},
		{"legend inside a box rule",
			"│ Run rm build.tmp?              │\n│ enter to confirm · esc to cancel │\n", Waiting},
		{"prose naming the legend mid-sentence",
			"● I will press enter to confirm the dialog once you answer it.\n" +
				"✻ Herding… (4s · ↓ 1.2k tokens)\n", Working},
		{"prose opening its line with the phrase",
			"● Next I press the key.\n  enter to confirm the choice, then carry on.\n" +
				"✻ Herding… (4s · ↓ 1.2k tokens)\n", Working},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := engine.Match("claude", tc.pane); got != tc.want {
				t.Fatalf("status %q, want %q", got, tc.want)
			}
		})
	}
}

// The quoted-legend fixture with its quote lowercased stays a running turn.
func TestALowercaseQuotedLegendInsideATurnIsNotWaiting(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-turn-quoting-a-dialog-legend.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := strings.ReplaceAll(string(raw), `"Enter to confirm"`, `"enter to confirm"`)
	if !strings.Contains(pane, `"enter to confirm"`) {
		t.Fatal("fixture no longer quotes the legend it exists for")
	}
	if got, _ := defaultEngine(t).Match("claude", pane); got != Working {
		t.Fatalf("a turn quoting a lowercase legend read as %q, want %q", got, Working)
	}
}

// The usage-limit menu under the lowercase legend is still the limit menu.
func TestClaudeLimitMenuUnderLowercaseLegendIsErrored(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-2.1.326-limit-menu-after-move.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := strings.Replace(string(raw), "Enter to confirm · Esc to cancel", "enter to confirm · esc to cancel", 1)
	if pane == string(raw) {
		t.Fatal("fixture no longer draws the legend it exists for")
	}
	engine := defaultEngine(t)
	if got, matched := engine.Match("claude", pane); got != Errored || !matched {
		t.Fatalf("Match() = (%q, %t), want (%q, true)", got, matched, Errored)
	}
	if got, want := engine.LimitBanner("claude", pane), "2. Wait here, then continue automatically at Nov 28, 12pm"; got != want {
		t.Fatalf("LimitBanner() = %q, want %q", got, want)
	}
	if got := engine.TypingHold("claude", pane); got != Waiting {
		t.Fatalf("TypingHold() = %q, want %q", got, Waiting)
	}
}

// Claude Code 2.1.341 lowercases the question legend too. A question whose
// selected row sits below the cutoff is read by its legend alone.
func TestLowercaseQuestionLegendsAreWaiting(t *testing.T) {
	engine := defaultEngine(t)
	for name, legend := range map[string]string{
		"full width":  "↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		"narrow":      "enter to select · esc to cancel",
		"multiselect": "↑/↓ to navigate · space to toggle · esc to cancel",
		"free text":   "↑/↓ to navigate · enter to submit · ctrl+g to edit in nano · esc to cancel",
		"wrapped":     "enter to select · ↑/↓ to navigate · esc\nto cancel",
	} {
		t.Run(name, func(t *testing.T) {
			pane := "● Which one?\n\n❯ 1. A\n  2. B\n\n" + legend + "\n"
			if got, matched := engine.Match("claude", pane); got != Waiting || !matched {
				t.Fatalf("Match() = (%q, %t), want (%q, true)", got, matched, Waiting)
			}
		})
	}
}
