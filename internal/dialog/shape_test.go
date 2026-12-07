package dialog

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The Codex panes below are the fixtures internal/status already reads these
// three dialogs from, carried over rather than rewritten: the status rules and
// this parser are two readings of one screen, and a shape that drifts between
// them is a session the board calls waiting and this calls nothing at all.

// codexApprovalPane is Codex asking whether it may run a command.
const codexApprovalPane = `  $ echo hello world

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`echo hello world`" + ` (p)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`

// codexTrustPane is Codex's first run in a directory.
const codexTrustPane = `Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.

› 1. Yes, continue
  2. No, quit

  Press enter to continue
`

// codexAskPane is request_user_input, which is Codex's AskUserQuestion: the
// worker asking its caller about the work, and the one Codex dialog that is
// not a question about this program's own authority.
const codexAskPane = `  Choose an option.

  › 1. Option 1  First choice.
    2. Option 2  Second choice.

  tab to add notes | enter to submit answer | esc to interrupt
`

// The shape that stalled the fleet: numbered options with no "Enter to select"
// legend over them, which read as no dialog at all.
func TestCodexQuestionDialogIsAnswerable(t *testing.T) {
	dialog, ok := Parse(codexAskPane)
	if !ok {
		t.Fatal("a captured request_user_input pane did not parse")
	}
	if dialog.Kind != KindCodexAsk {
		t.Fatalf("kind = %q, want %q", dialog.Kind, KindCodexAsk)
	}
	want := []string{"Option 1  First choice.", "Option 2  Second choice."}
	if !reflect.DeepEqual(dialog.Options, want) {
		t.Fatalf("options = %q, want %q", dialog.Options, want)
	}
	// Codex marks its selection with a light angle where Claude Code uses a
	// heavy one; reading only the heavy one left the cursor at 0, which is
	// refused even once the legend is recognised.
	if dialog.Cursor != 1 {
		t.Fatalf("cursor = %d, want the marked option", dialog.Cursor)
	}
	if why := dialog.Refusal(); why != "" {
		t.Fatalf("a plain question dialog is refused: %s", why)
	}
	keys, err := AnswerKeys(dialog, "Option 2")
	if err != nil {
		t.Fatalf("AnswerKeys: %v", err)
	}
	if want := []string{"Down", "Enter"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
}

// Read, and still the human's. Both halves matter: the first is what lets a
// refusal name the shape, and the second is the boundary the refusal is about.
func TestTheGuardedDialogsAreReadAndStillRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		pane string
		kind Kind
		says string
	}{
		{"a Claude permission prompt", capturedPermissionPane, KindApproval, "permission prompt"},
		{"a Codex command approval", codexApprovalPane, KindApproval, "permission prompt"},
		{"Codex's first-run trust dialog", codexTrustPane, KindCodexTrust, "directory-trust"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialog, ok := Inspect(tc.pane)
			if !ok {
				t.Fatal("Inspect read nothing; a refusal cannot name what it did not see")
			}
			if dialog.Kind != tc.kind {
				t.Fatalf("kind = %q, want %q", dialog.Kind, tc.kind)
			}
			if !dialog.Guarded() {
				t.Fatal("a dialog the human owns did not read as guarded")
			}
			if why := dialog.Refusal(); !strings.Contains(why, tc.says) {
				t.Fatalf("refusal = %q, want it to name the shape (%q)", why, tc.says)
			}
			// And the callers that act on a dialog still see nothing here, so
			// widening the parser did not widen what gets answered.
			if _, ok := Parse(tc.pane); ok {
				t.Fatal("Parse offered a guarded dialog to be answered")
			}
		})
	}
}

// Numbered lines with no legend over them are a worker's prose or an
// operator's half-typed draft, and Codex's input line wears the same marker as
// its dialogs. The legend is the whole guard against reading one as the other.
func TestNumberedLinesWithNoLegendAreNotADialog(t *testing.T) {
	for name, pane := range map[string]string{
		"a numbered draft in Codex's input box": "• Working (0s • esc to interrupt)\n\n" +
			"› 1. keep this as ordinary input\n  gpt-5.6-terra medium · /home/dev\n",
		"a numbered list in a worker's answer": "• Two things to do next:\n\n" +
			"  1. Rebuild the corpus\n  2. Re-run the oracle\n\n" +
			"─ Worked for 2m 05s ───────\n\n› Ask Codex to do anything\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := Inspect(pane); ok {
				t.Fatal("read as a dialog; keys would go to a pane that takes them as text")
			}
		})
	}
}

// Four refusals, four different things to do about them, and for four days
// they were one sentence. Two take the user's answer relayed and two mean look
// again in a moment; a caller told only "cannot be answered" does neither.
func TestEveryRefusalNamesItsOwnShape(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range []struct {
		name   string
		dialog Dialog
		says   string
	}{
		{"a permission prompt", Dialog{Kind: KindApproval, Cursor: 1}, "permission prompt"},
		{"a trust prompt", Dialog{Kind: KindCodexTrust, Cursor: 1}, "directory-trust"},
		{"a multi-select", Dialog{Kind: KindAsk, MultiSelect: true, Cursor: 1}, "multi-select"},
		{"an unknown cursor", Dialog{Kind: KindAsk}, "selection this cannot locate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := tc.dialog.Refusal()
			if !strings.Contains(why, tc.says) {
				t.Fatalf("refusal = %q, want it to say %q", why, tc.says)
			}
			if seen[why] {
				t.Fatalf("refusal %q is shared with another shape", why)
			}
			seen[why] = true
			if _, err := AnswerKeys(tc.dialog, "Yes"); err != ErrNotKeyAnswerable {
				t.Fatalf("AnswerKeys = %v, want ErrNotKeyAnswerable", err)
			}
		})
	}
}

// The legend a pane's options belong to is the one nearest them, and a pane
// carries its own scrollback: a settled permission prompt above a live
// question would otherwise decide the reading and guard a dialog that is
// answerable.
func TestTheLiveLegendDecidesRatherThanTheOldestOne(t *testing.T) {
	pane := capturedPermissionPane + "\n" + capturedAskPane
	dialog, ok := Inspect(pane)
	if !ok {
		t.Fatal("no dialog")
	}
	if dialog.Kind != KindApproval {
		t.Fatalf("kind = %q, want the topmost legend on the pane", dialog.Kind)
	}
	flipped := capturedAskPane + "\n" + capturedPermissionPane
	dialog, ok = Inspect(flipped)
	if !ok {
		t.Fatal("no dialog")
	}
	if dialog.Kind != KindAsk {
		t.Fatalf("kind = %q, want the topmost legend on the pane", dialog.Kind)
	}
}

// Claude Code 2.1.284 closes its permission prompt with "Esc to cancel · Tab
// to amend" and no Enter, which read as no dialog at all: answer_session told
// its caller to send words to a child standing on a permission prompt.
// Captured by the end-to-end rig at 40, 50 and 60 columns.
func TestA2284PermissionPromptIsReadAndGuarded(t *testing.T) {
	for _, width := range []int{40, 50, 60} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			pane := fixture(t, fmt.Sprintf("claude-2.1.284-w%d-permission-touch.txt", width))
			held, ok := Inspect(pane)
			if !ok {
				t.Fatal("no dialog read")
			}
			if held.Kind != KindApproval || !held.Guarded() {
				t.Fatalf("kind = %q guarded = %v", held.Kind, held.Guarded())
			}
			if len(held.Options) != 4 || held.Options[0] != "Yes" || held.Cursor != 1 {
				t.Errorf("options = %q cursor = %d", held.Options, held.Cursor)
			}
			if _, err := AnswerKeys(held, "Yes"); err != ErrNotKeyAnswerable {
				t.Errorf("AnswerKeys = %v", err)
			}
			if _, ok := Parse(pane); ok {
				t.Error("Parse offered a permission prompt as answerable")
			}
			why := held.Refusal()
			for _, want := range []string{"permission prompt", "your user's", "word for word", "relay: true", "held while a dialog stands"} {
				if !strings.Contains(why, want) {
					t.Errorf("refusal %q does not say %q", why, want)
				}
			}
			if !Standing(pane) {
				t.Error("Standing = false on a pane holding a dialog")
			}
		})
	}
}

func TestStandingIsFalseAtTheInputLine(t *testing.T) {
	for _, width := range []int{40, 50, 60} {
		if Standing(fixture(t, fmt.Sprintf("claude-2.1.284-w%d-approval-answered.txt", width))) {
			t.Errorf("%d: Standing = true on a pane resting at its input line", width)
		}
	}
	if !Standing("  Trust this folder?\n ❯ No, exit\n   Yes, I trust this folder\n\n Enter to confirm · Esc to cancel\n\n") {
		t.Error("Standing = false under an unnumbered dialog's legend")
	}
}

// Claude Code draws "esc to interrupt" on the mode line under its input box
// for as long as a turn runs. That is the turn's hint, not a dialog's legend.
func TestStandingIsFalseUnderARunningTurnsModeLine(t *testing.T) {
	const turn = "⏺ Running the tests.\n" +
		"  ⎿  $ go test ./...\n" +
		"     (ctrl+b ctrl+b (twice) to run in background)\n" +
		"✶ Drizzling… (40s · ↓ 1.2k tokens)\n" +
		"────────────────────────────────────────\n" +
		"❯ \n" +
		"────────────────────────────────────────\n"
	for name, footer := range map[string]string{
		"auto mode":    "  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt\n",
		"accept edits": "  ⏵⏵ accept edits on (shift+tab to cycle) · esc to interrupt\n",
		"plan mode":    "  ⏸ plan mode on (shift+tab to cycle) · esc to interrupt\n",
		"default mode": "  esc to interrupt\n",
		"status line":  "  repo | main | ctx 80k/200k\n  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt\n",
	} {
		if Standing(turn + footer) {
			t.Errorf("%s: Standing = true on a working pane", name)
		}
	}
	if !Standing("Do you want to proceed?\n❯ 1. Yes\n  2. No\nEnter to confirm · esc to interrupt\n") {
		t.Error("Standing = false under a legend that offers Enter beside the interrupt")
	}
}

// Words have somewhere to go only on a single-choice question that draws a
// free-text row; anything else would take them as a pick or a tick.
func TestTakesWordsOnlyWithAFreeTextRow(t *testing.T) {
	for _, that := range []struct {
		name   string
		dialog Dialog
		want   bool
	}{
		{"free-text row", Dialog{Kind: KindAsk, Cursor: 1, FreeText: 3}, true},
		{"no free-text row", Dialog{Kind: KindAsk, Cursor: 1}, false},
		{"multi-select", Dialog{Kind: KindAsk, Cursor: 1, FreeText: 3, MultiSelect: true}, false},
		{"no cursor", Dialog{Kind: KindAsk, FreeText: 3}, false},
		{"permission prompt", Dialog{Kind: KindApproval, Cursor: 1, FreeText: 3}, false},
	} {
		if got := that.dialog.TakesWords(); got != that.want {
			t.Errorf("%s: TakesWords() = %v, want %v", that.name, got, that.want)
		}
	}
}

// Claude Code ends its footer in "esc to interrupt" for as long as a turn
// runs. That key stops the turn and closes no dialog, and a pane that reads as
// standing on one holds every message typed ahead into it.
func TestAWorkingFooterIsNotAStandingDialog(t *testing.T) {
	const above = "⏺ Bash(go test ./...)\n  ⎿  ok\n\n✻ Thinking… (12s · ↓ 1.2k tokens)\n\n" +
		"────────────────────────────────────────\n❯ \n────────────────────────────────────────\n"
	for name, footer := range map[string]string{
		"auto mode":              "  work | main | Opus 5.5 | ctx 120k\n  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt\n",
		"auto mode with a shell": "  ⏵⏵ auto mode on · 1 shell · esc to interrupt\n",
		"accept edits":           "  ⏵⏵ accept edits on (shift+tab to cycle) · esc to interrupt\n",
		"no mode shown":          "  esc to interrupt\n",
	} {
		t.Run(name, func(t *testing.T) {
			if Standing(above + footer) {
				t.Fatal("Standing = true on a working pane at its input line")
			}
		})
	}
}

// Codex's request_user_input closes with "esc to interrupt" too, wrapped onto
// a line of its own at narrow widths. Not reading that key as a legend must
// not lose the dialog: "enter to submit answer" above it still marks it.
func TestACodexQuestionStillStandsAtEveryWidth(t *testing.T) {
	for _, name := range []string{
		"codex-0.157.0-ask1-w40.txt",
		"codex-0.157.0-ask1-w50.txt",
		"codex-0.157.0-ask1-w60.txt",
		"codex-0.157.0-ask1-w100.txt",
		"codex-0.157.0-ask1-countdown-w40.txt",
		"codex-0.157.0-ask2-q1-w40.txt",
		"codex-0.157.0-ask2-q1-w50.txt",
		"codex-0.157.0-ask2-q1-w60.txt",
		"codex-0.157.0-ask2-q1-w100.txt",
	} {
		t.Run(name, func(t *testing.T) {
			pane := fixture(t, filepath.Join("codex", name))
			if !strings.HasSuffix(strings.TrimSpace(pane), "esc to interrupt") {
				t.Fatal("fixture no longer closes with esc to interrupt, so it proves nothing here")
			}
			if !Standing(pane) {
				t.Fatal("Standing = false on a Codex question dialog")
			}
		})
	}
	for name, pane := range map[string]string{
		"a Claude permission prompt": capturedPermissionPane,
		"a Codex command approval":   codexApprovalPane,
		"Codex's first-run trust":    codexTrustPane,
	} {
		t.Run(name, func(t *testing.T) {
			if !Standing(pane) {
				t.Fatal("Standing = false on a dialog")
			}
		})
	}
}
