package dialog

import (
	"strings"
	"testing"
)

// foldedPane is a permission dialog on a 40-column pane whose question the
// terminal folded mid-word ("th" / "e PR"), and whose next row ends a word
// short of the margin.
func foldedPane(t *testing.T) string {
	t.Helper()
	rule := strings.Repeat("─", 40)
	folded := "  Attach the capture GIF and still to th"
	if len([]rune(folded)) != 40 {
		t.Fatalf("the folded row is %d wide, want the pane's 40", len([]rune(folded)))
	}
	return rule + "\n" +
		" Edit file\n" +
		folded + "\n" +
		"  e PR description.\n" +
		"  Do you want to make this edit?\n" +
		"  ❯ 1. Yes\n" +
		"    2. No\n" +
		"\n" +
		"  Enter to confirm · Esc to cancel\n"
}

func TestAFoldedPromptRowJoinsTheWordItCut(t *testing.T) {
	d, ok := Inspect(foldedPane(t))
	if !ok {
		t.Fatal("the folded pane did not read as a dialog")
	}
	joined := strings.Join(strings.Fields(d.Prompt), " ")
	if !strings.Contains(joined, "still to the PR description.") {
		t.Fatalf("the folded word was not joined: %q", d.Prompt)
	}
	if !strings.Contains(joined, "description. Do you want") {
		t.Fatalf("a row that ended short of the margin was glued on: %q", d.Prompt)
	}
}

// A row that fills the margin but ends on punctuation is a row the agent
// ended, and keeps its break; so does a short row, and any row on a pane too
// narrow to tell.
func TestAFullRowEndingAWordKeepsItsBreak(t *testing.T) {
	if foldedRow("  the PR description is long enough.", 37) {
		t.Fatal("a row ending on a full stop read as folded")
	}
	if foldedRow("short", 40) {
		t.Fatal("a short row read as folded")
	}
	if foldedRow("  to th", 7) {
		t.Fatal("the fold rule trusted a pane too narrow to tell")
	}
}
