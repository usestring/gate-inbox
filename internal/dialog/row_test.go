package dialog

import (
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TopRow places each harness's dialog on the row its top edge was drawn on,
// so the rows above it can be handed back to the conversation.
func TestTopRowPlacesEachHarnessDialog(t *testing.T) {
	cases := []struct{ tool, file, want string }{
		// Claude rules off the block it asks about on its own line, and the
		// rule over a stepper question list is the second one down.
		{"claude", "testdata/claude-2.1.286-w40-permission-bash.ansi", "Bash command"},
		{"claude", "testdata/claude-2.1.286-w40-multiselect.ansi", "←  ☐ Toppings  ✔ Submit  →"},
		{"claude", "testdata/claude-2.1.284-w40-free-text-typed.ansi", "☐ Rollout"},
		{"claude", "testdata/claude-2.1.286-w40-workspace-trust.ansi", "Accessing workspace:"},
		// pi draws Claude Code's dialog row for row.
		{"pi", "testdata/pi-1.5.1-w100-permission-touch.txt", "Bash command"},
		// Codex rules nothing: its dialog opens on a blank line under the
		// transcript.
		{"codex", "testdata/codex/codex-0.157.0-exec-approval-w40.ansi", "Would you like to run the following"},
	}
	for _, tc := range cases {
		t.Run(tc.tool+"/"+strings.TrimSuffix(tc.want, ":"), func(t *testing.T) {
			raw, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			pane := ansi.Strip(string(raw))
			row, ok := TopRow(tc.tool, pane)
			if !ok {
				t.Fatalf("no dialog placed on the pane:\n%s", pane)
			}
			rows := strings.Split(pane, "\n")
			if row < 0 || row >= len(rows) {
				t.Fatalf("row %d is off a %d row pane", row, len(rows))
			}
			if got := strings.TrimSpace(rows[row]); got != tc.want {
				t.Fatalf("dialog starts on %q, want %q", got, tc.want)
			}
			// Everything the reading holds has to be below the edge, or the
			// caller would draw the conversation over the dialog.
			screen, _ := ReadScreenFor(tc.tool, pane)
			below := strings.Join(rows[row:], "\n")
			for _, line := range screen.Lines {
				if text := strings.TrimSpace(line); text != "" && !strings.Contains(below, text) {
					t.Fatalf("row %d cuts the dialog's own line %q off", row, text)
				}
			}
		})
	}
}

// A pane holding no dialog, and one whose dialog the package cannot read, say
// so, so the caller shows the terminal whole.
func TestTopRowRefusesWhatItCannotPlace(t *testing.T) {
	cases := []struct{ name, tool, file string }{
		{"plain pane", "claude", ""},
		{"codex countdown", "codex", "testdata/codex/codex-0.157.0-ask1-w40.ansi"},
		{"opencode question", "opencode", "testdata/opencode/opencode-2.0.3-multi1-w40.ansi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pane := "❯ a prompt with no dialog\n  some output\n\n  gpt-6\n"
			if tc.file != "" {
				raw, err := os.ReadFile(tc.file)
				if err != nil {
					t.Fatal(err)
				}
				pane = ansi.Strip(string(raw))
			}
			if row, ok := TopRow(tc.tool, pane); ok {
				t.Fatalf("placed a dialog on row %d of a pane it cannot place one on:\n%s", row, pane)
			}
		})
	}
}
