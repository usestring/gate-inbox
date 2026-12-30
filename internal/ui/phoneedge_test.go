package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A phone's single panel opens each row on a painted space, never a block
// glyph: a terminal that adjusts foreground colours drew the block as a bar
// down the whole left edge.
func TestAPhonesSinglePanelHasNoEdgeBar(t *testing.T) {
	m := undecidedFleet(t, 10, phoneCols, phoneRows)
	for i, line := range strings.Split(ansi.Strip(m.frame()), "\n") {
		if strings.HasPrefix(line, "█") {
			t.Fatalf("row %d opens on a block glyph:\n%s", i, ansi.Strip(m.frame()))
		}
	}
}

// A long launch prompt keeps two rows on a phone, ending on an ellipsis, and
// its whole length on a desk.
func TestAPhoneKeepsTheLaunchPromptToTwoRows(t *testing.T) {
	m := undecidedFleet(t, 3, phoneCols, 50)
	long := strings.Repeat("investigate the flaky upload test and fix it ", 8)
	for i := range m.sessions {
		m.sessions[i].LaunchPrompt = long
	}
	m.rebuildRows()
	m.selectSessionRow(t, m.sessions[0].Name)
	lines := m.promptLines(m.railWidth())
	if len(lines) != 1+phonePromptRows {
		t.Fatalf("got %d prompt rows on a phone, want %d:\n%s", len(lines)-1, phonePromptRows, ansi.Strip(strings.Join(lines, "\n")))
	}
	if last := ansi.Strip(lines[len(lines)-1]); !strings.HasSuffix(strings.TrimRight(last, " "), "…") {
		t.Errorf("the cut prompt does not end on an ellipsis: %q", last)
	}
	m.width = 200
	if got := m.promptLines(m.railWidth()); len(got) <= 1+phonePromptRows {
		t.Errorf("a desk cut the prompt to %d rows", len(got)-1)
	}
}
