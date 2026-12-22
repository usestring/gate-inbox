package status

import (
	"strings"
	"testing"
)

// Claude Code draws its composer between two rules, and every row between
// them is the draft's: a blank one where a line was left empty, and as many
// as the draft has, up to the most the composer shows. The caret scan
// stopped at the first blank row and twelve rows up, so a draft like these
// read as none, and the next message or /compact was typed onto it. Each
// pane is a real Claude Code 2.1.322 capture, with the caret where tmux
// reported it.
func TestDraftTextReadsClaudesComposerBetweenItsRules(t *testing.T) {
	engine := defaultEngine(t)
	paragraphs := "Two things before you open the pull request:\n\n" +
		"First, run the suite for the package you changed and keep the output short.\n\n" +
		"Second, read the diff once more and say in the description which checks you ran.\n\n" +
		"Then report back with the link."
	checks := "Checks to name:\n- check 1\n- check 2\n- check 3\n- check 4\n- check 5\n" +
		"- check 6\n- check 7\n- check 8\n- check 9\n- check 10"
	handedBack := readFixture(t, "claude-2.1.322-draft-paragraphs-h34.txt")
	rule := strings.Repeat("─", 80)
	cases := []struct {
		name           string
		clean          string
		caretX, caretY int
		want           string
		retypable      bool
	}{
		// A prompt handed back unsent, Escape having stopped the turn it
		// started.
		{"paragraphs handed back", handedBack, 33, 31, paragraphs, true},
		// The same pane with the caret moved up to the second paragraph,
		// which redraws none of the composer's rows. Clear keys work back
		// from the caret's line, so the rows under it would stay.
		{"rows under the caret", handedBack, 77, 27, paragraphs, false},
		// Nineteen lines in a 34-row pane: the composer shows the last
		// twelve, its marker on the first of them, and nothing says there
		// is more above.
		{"taller than the composer shows", readFixture(t, "claude-2.1.322-draft-windowed-h34.txt"), 12, 31, checks, false},
		// The same nineteen lines whole in a 60-row pane, more rows than
		// clear keys are sized for.
		{"taller than clear keys reach", readFixture(t, "claude-2.1.322-draft-tall-h60.txt"), 12, 57, paragraphs + "\n\n" + checks, false},
		// A line the person began with the marker's glyph is theirs, not a
		// second composer.
		{"a line opening with the marker", strings.Join([]string{rule, "❯ see this:", "  ❯ npm test", rule}, "\n"), 12, 2, "see this:\n❯ npm test", true},
		// Nor is a line of rule glyphs: the tool draws its rules from the
		// row's first cell, and a line of the draft at its indent.
		{"a line of rule glyphs", strings.Join(append(make([]string, 30), rule, "❯ above", "", "  ──────────", "", "  below", rule), "\n"), 7, 35, "above\n\n──────────\n\nbelow", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := engine.DraftText("claude", c.clean, c.caretX, c.caretY); got != c.want {
				t.Fatalf("DraftText =\n%s\nwant\n%s", got, c.want)
			}
			if got := engine.DraftRetypable("claude", c.clean, c.caretY); got != c.retypable {
				t.Fatalf("DraftRetypable = %v, want %v", got, c.retypable)
			}
		})
	}
}

// With the caret parked at the very start of a draft, nothing is before
// it, and what follows could be the placeholder an empty composer shows,
// so no draft is read. The composer is not empty either: a message pasted
// there would go in ahead of the draft, both as one prompt.
func TestComposerEmptyNeedsNothingUnderTheMarkerRow(t *testing.T) {
	engine := defaultEngine(t)
	rule := strings.Repeat("─", 80)
	cases := []struct {
		name           string
		clean          string
		caretX, caretY int
		want           bool
	}{
		{"caret at the start of a draft", readFixture(t, "claude-2.1.322-draft-tall-h60.txt"), 2, 39, false},
		{"placeholder", strings.Join([]string{rule, `❯ Try "fix the test"`, rule, "  ⏵⏵ auto mode on"}, "\n"), 2, 1, true},
	}
	for _, c := range cases {
		if got := engine.ComposerEmpty("claude", c.clean, c.caretX, c.caretY); got != c.want {
			t.Errorf("%s: ComposerEmpty = %v, want %v", c.name, got, c.want)
		}
		if got := engine.DraftText("claude", c.clean, c.caretX, c.caretY); got != "" {
			t.Errorf("%s: DraftText = %q, want none", c.name, got)
		}
	}
}
