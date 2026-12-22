package status

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// Delivery ends in Enter, so anything written in the composer has to hold
// it: not only text on the caret's row, which is all the gate used to read.
// A draft that wrapped or took a newline leaves the caret on a row with no
// marker, and that is how a child's report was submitted with the
// operator's half-written line in front of it.
func TestDraftInComposerSeesTheWholeComposer(t *testing.T) {
	engine, err := NewEngine(config.Config{Tools: map[string]config.Tool{
		"claude": {ActivityCutoff: `(?m)^❯`},
		"boxed":  {ActivityCutoff: `(?m)^\s*╹`, InputLine: `^[ \x{A0}]*┃`},
	}})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	cases := []struct {
		name           string
		tool           string
		caretX, caretY int
		rows           []string
		want           bool
	}{
		{"empty prompt", "claude", 2, 1, []string{"output", "❯"}, false},
		{"nbsp padded empty prompt", "claude", 2, 0, []string{"❯ "}, false},
		{"typed on the marker row", "claude", 4, 0, []string{"❯ hi"}, true},
		// A tool draws its hint after the caret; only what is before it was typed.
		{"placeholder after the caret", "claude", 2, 0, []string{"❯ Try \"fix the test\""}, false},
		// The caret sits at the start of the continuation row, so that row
		// alone is blank before it; the draft is on the marker row above.
		{"wrapped draft, caret at the wrap", "claude", 2, 1, []string{"❯ a long line that", "  wrapped"}, true},
		{"wrapped draft, caret mid-continuation", "claude", 5, 1, []string{"❯ a long line that", "  wrapped"}, true},
		// Shift-Enter: the caret on an empty new row under a written one.
		{"newline under a written line", "claude", 0, 1, []string{"❯ first line", ""}, true},
		{"boxed empty composer", "boxed", 5, 1, []string{"  ┃", "  ┃", "  ╹▀▀▀"}, false},
		{"boxed blank line under text", "boxed", 5, 2, []string{"  ┃", "  ┃  first line", "  ┃", "  ╹▀▀▀"}, true},
		{"boxed blank line under blanks", "boxed", 5, 2, []string{"  ┃", "  ┃", "  ┃", "  ╹▀▀▀"}, false},
		{"no marker above the caret", "claude", 3, 0, []string{"some output"}, false},
		// A selection dialog is indented, so its option rows read as marker
		// rows now. The option text is the tool's, not the operator's, and
		// the caret parks short of the marker: nothing before it was typed.
		{"caret parked on an indented dialog row", "claude", 1, 0, []string{" ❯ No, exit", "   Yes, I trust this folder"}, false},
		{"typed on an indented marker row", "claude", 5, 0, []string{" ❯ hi"}, true},
		// A line terminal: its prompt is history by the time the caret rests
		// on an empty row under the output, with blank rows between.
		{"caret resting under scrolled output", "claude", 0, 4, []string{"❯ the last command", "its output", "", "", ""}, false},
		{"caret resting right under wrapped output", "claude", 0, 2, []string{"❯ the last command", "its output", ""}, false},
		{"caret row past the capture", "claude", 2, 9, []string{"❯"}, false},
		{"unknown tool", "nosuch", 4, 0, []string{"❯ hi"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clean := strings.Join(c.rows, "\n")
			if got := engine.DraftInComposer(c.tool, clean, c.caretX, c.caretY); got != c.want {
				t.Fatalf("DraftInComposer = %v, want %v", got, c.want)
			}
		})
	}
}

// A marker quoted in the transcript, further up than any composer is tall,
// must not make the blank rows under it read as a draft.
func TestDraftInComposerStopsShortOfTheTranscript(t *testing.T) {
	engine, err := NewEngine(config.Config{Tools: map[string]config.Tool{
		"claude": {ActivityCutoff: `(?m)^❯`},
	}})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	rows := append([]string{"❯ the earlier prompt", "answer text"}, make([]string, composerReach+2)...)
	if engine.DraftInComposer("claude", strings.Join(rows, "\n"), 0, len(rows)-1) {
		t.Fatal("a prompt in the transcript was read as the composer")
	}
}

// DraftText is what a draft set aside for a message is typed back as, so
// it has to be the person's words and nothing of the tool's: not the
// marker, not the indent a continuation row is drawn with, not a box's bar.
func TestDraftTextReadsBackWhatWasWritten(t *testing.T) {
	engine, err := NewEngine(config.Config{Tools: map[string]config.Tool{
		"claude": {ActivityCutoff: `(?m)^❯`},
		"boxed":  {ActivityCutoff: `(?m)^\s*╹`, InputLine: `^[ \x{A0}]*┃`},
		"barred": {InputLine: `^│ > `},
		// A box drawn from the first cell, whose bar its chrome_line matches.
		"boxed0": {InputLine: `^┃`, ChromeLine: `^\s*(┃.*)?$`},
	}})
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	cases := []struct {
		name           string
		tool           string
		caretX, caretY int
		rows           []string
		want           string
	}{
		{"one key", "claude", 3, 1, []string{"output", "❯ 1"}, "1"},
		{"empty prompt", "claude", 2, 1, []string{"output", "❯"}, ""},
		{"placeholder only", "claude", 2, 0, []string{"❯ Try \"fix the test\""}, ""},
		{"caret mid-line keeps the rest", "claude", 4, 0, []string{"❯ hello there"}, "hello there"},
		{"continuation under the marker", "claude", 9, 1, []string{"❯ a long line that", "  wrapped"}, "a long line that\nwrapped"},
		{"indented past the marker", "claude", 6, 1, []string{"❯ list:", "    - one"}, "list:\n  - one"},
		{"newline under a written line", "claude", 0, 1, []string{"❯ first line", ""}, "first line"},
		{"boxed", "boxed", 13, 1, []string{"  ┃", "  ┃  first line", "  ┃", "  ╹▀▀▀"}, "first line"},
		{"closing bar", "barred", 8, 0, []string{"│ > draft      │"}, "draft"},
		{"boxed from the first cell", "boxed0", 8, 1, []string{"┃ first", "┃ second", "┃ third", "╹▀▀▀"}, "first\nsecond"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := engine.DraftText(c.tool, strings.Join(c.rows, "\n"), c.caretX, c.caretY); got != c.want {
				t.Fatalf("DraftText = %q, want %q", got, c.want)
			}
		})
	}
}

// The stray key from the incident, in the composer Claude Code draws, read
// with the rules Gate Inbox ships for it.
func TestDraftTextReadsClaudesComposerWithShippedDefaults(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	rule := strings.Repeat("─", 80)
	rows := []string{
		"✻ Crunched for 28s · done Friday 23:16",
		"",
		rule,
		"❯ 1",
		rule,
		"  dsrc | main (!11) | Opus 5 (1M context) | 33%",
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}
	if got := engine.DraftText("claude", strings.Join(rows, "\n"), 3, 3); got != "1" {
		t.Fatalf("DraftText = %q, want %q", got, "1")
	}
	rows[3] = "❯ "
	if got := engine.DraftText("claude", strings.Join(rows, "\n"), 2, 3); got != "" {
		t.Fatalf("an empty composer read as %q", got)
	}
}

func TestFaintAfterCell(t *testing.T) {
	cases := []struct {
		name string
		row  string
		from int
		want bool
	}{
		{"faint hint", "❯ \x1b[2mrun the tests\x1b[0m", 2, true},
		{"plain text", "❯ run the tests", 2, false},
		{"nothing after the caret", "❯ \x1b[2m\x1b[0m", 2, false},
		{"faint reset part way", "❯ \x1b[2mrun\x1b[22m tests", 2, false},
		{"faint before the caret only", "\x1b[2m❯\x1b[0m run", 2, false},
		{"truecolour is not faint", "❯ \x1b[38;2;10;10;10mrun", 2, false},
		{"faint after a truecolour", "❯ \x1b[38;2;10;10;10;2mrun", 2, true},
		{"a hyperlink is not cells", "❯ \x1b]8;;x\x1b\\\x1b[2mrun", 2, true},
	}
	for _, c := range cases {
		if got := FaintAfterCell(c.row, c.from); got != c.want {
			t.Errorf("%s: FaintAfterCell(%q, %d) = %v, want %v", c.name, c.row, c.from, got, c.want)
		}
	}
}
