package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func TestMiddleCutNameKeepsBothEnds(t *testing.T) {
	name := "abc-100312-sample-branch-names-for-a-large-sample-board-12"
	cut, ok := middleCutName(name, 20)
	if !ok || textfmt.Width(cut) != 20 {
		t.Fatalf("cut = %q (%d cells, ok %v), want 20 cells", cut, textfmt.Width(cut), ok)
	}
	if !strings.HasPrefix(cut, "abc-100312") || !strings.HasSuffix(cut, "board-12") {
		t.Fatalf("cut %q lost an end", cut)
	}
	if _, ok := middleCutName(name, minCompactName-1); ok {
		t.Fatal("a name was cut below the floor")
	}
	if got, ok := middleCutName("short", 20); ok || got != "short" {
		t.Fatalf("a name that fits was cut: %q", got)
	}
}

// On a phone a long name gives up its middle so the row keeps its state
// word, and the end that tells it from its neighbours.
func TestAPhoneRowKeepsItsStateBesideALongName(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.sessions = []store.Session{
		{ID: "a", Name: "abc-100312-sample-branch-names-for-a-large-sample-board-12", Tool: "claude", Status: status.Waiting},
		{ID: "b", Name: "two", Tool: "claude", Status: status.Idle},
	}
	m.rebuildRows()
	rail := ansi.Strip(railLinesText(m.railLines(m.railWidth(), m.listBodyHeight())))
	line := railRowLine(t, rail, "abc-")
	if !strings.Contains(line, "waiting") || !strings.Contains(line, "board-12") || !strings.Contains(line, "…") {
		t.Fatalf("the long row lost its state or its tail: %q", line)
	}
}
