package status

import (
	"strings"
	"testing"
)

// The fixtures are "tmux capture-pane -p" output from agy 1.5.24 on a private
// tmux socket, with only the account's address replaced: at 150 columns run
// by hand, and at 117 in a pane a board launched (allow-creation,
// background-task, queued-message).
// agy draws its composer between two full-width rules over a footer that
// reads "esc to cancel" mid-turn and on a dialog and "? for shortcuts" at
// rest, and echoes each prompt after a 60-column rule. It draws nothing under
// a finished turn, so a turn at rest carries no signal of its own: the poller
// settles it once its region goes quiet.
func TestAntigravityFixturesMatch(t *testing.T) {
	engine := defaultEngine(t)
	cases := []struct {
		name, want string
		signal     bool
	}{
		{"antigravity-1.5.24-trust-prompt.txt", Waiting, true},
		{"antigravity-1.5.24-permission.txt", Waiting, true},
		{"antigravity-1.5.24-allow-creation.txt", Waiting, true},
		{"antigravity-1.5.24-interrupted.txt", Waiting, true},
		{"antigravity-1.5.24-generating.txt", Working, true},
		{"antigravity-1.5.24-editing-files.txt", Working, true},
		{"antigravity-1.5.24-running-command.txt", Working, true},
		// a message typed mid-turn, held in agy's queue
		{"antigravity-1.5.24-queued-message.txt", Working, true},
		// a turn at rest over a command agy backgrounded, which wakes it
		{"antigravity-1.5.24-background-task.txt", Working, true},
		{"antigravity-1.5.24-resting-fresh.txt", Idle, false},
		{"antigravity-1.5.24-submitted.txt", Idle, false},
		{"antigravity-1.5.24-turn-finished.txt", Idle, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, signal := engine.Match("antigravity", loadPane(t, c.name))
			if got != c.want || signal != c.signal {
				t.Fatalf("Match(antigravity, %s) = %q, %v; want %q, %v", c.name, got, signal, c.want, c.signal)
			}
		})
	}
}

// A finished turn whose reply quotes a dialog, the footer or the spinner is
// not that dialog or a running turn: the rules read only the newest turn,
// and the quoted rows are the reply's, not agy's own.
func TestAntigravityQuotedSignalsInAReplyAreNotLive(t *testing.T) {
	engine := defaultEngine(t)
	pane := loadPane(t, "antigravity-1.5.24-turn-finished.txt")
	quote := strings.Join([]string{
		"  The dialog read:",
		"  Requesting permission for:",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command",
		"  esc to cancel",
		"  ⣟  Generating...",
	}, "\n")
	pane = strings.Replace(pane, "  calibration finished", quote, 1)
	if !strings.Contains(pane, "Requesting permission") {
		t.Fatal("fixture changed: the reply row to replace is gone")
	}
	if got, signal := engine.Match("antigravity", pane); signal {
		t.Fatalf("a reply quoting agy's chrome read as %q", got)
	}
}

// The composer and an echoed prompt both read as agy's input line.
func TestAntigravityInputPrefix(t *testing.T) {
	engine := defaultEngine(t)
	for _, row := range []string{">", "> Reply with exactly: calibration finished"} {
		if prefix, ok := engine.InputPrefix("antigravity", row); !ok || prefix != ">" {
			t.Errorf("InputPrefix(%q) = %q, %v; want \">\"", row, prefix, ok)
		}
	}
	if _, ok := engine.InputPrefix("antigravity", "● Ran (ls -la)"); ok {
		t.Error("a transcript row read as the input line")
	}
}

// The quota wording is agy 1.5.24's own ("You have exhausted your quota on
// this model."), taken from its binary; the screen it lands on has not been
// captured, so the banner is placed where agy puts a reply.
func TestAntigravityQuotaIsALimit(t *testing.T) {
	engine := defaultEngine(t)
	pane := strings.Replace(loadPane(t, "antigravity-1.5.24-turn-finished.txt"),
		"  calibration finished", "  You have exhausted your quota on this model.", 1)
	if got, _ := engine.Match("antigravity", pane); got != Errored {
		t.Fatalf("quota banner read as %q, want errored", got)
	}
	if banner := engine.LimitBanner("antigravity", pane); !strings.Contains(banner, "exhausted your quota") {
		t.Fatalf("LimitBanner = %q", banner)
	}
	quoted := strings.Replace(loadPane(t, "antigravity-1.5.24-turn-finished.txt"),
		"  calibration finished", "  It said You have exhausted your quota on this model. earlier", 1)
	if got, _ := engine.Match("antigravity", quoted); got == Errored {
		t.Fatal("a reply quoting the quota wording mid-sentence read as a limit")
	}
}
