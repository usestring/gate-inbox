package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/status"
)

func chipsBoard(t *testing.T, sessions []store.Session) *Model {
	t.Helper()
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.sessions = sessions
	m.rebuildRows()
	return m
}

// On a phone a header counts only what needs the operator, first, with one
// ✕ for errored and dead together, and the rest as one quiet count.
func TestAPhoneGroupHeaderCountsWhatNeedsYou(t *testing.T) {
	m := chipsBoard(t, []store.Session{
		{ID: "a", Name: "a", Tool: "claude", Group: "g", Status: status.Waiting},
		{ID: "b", Name: "b", Tool: "claude", Group: "g", Status: status.Errored},
		{ID: "c", Name: "c", Tool: "claude", Group: "g", Status: status.Dead},
		{ID: "d", Name: "d", Tool: "claude", Group: "g", Status: status.Working},
		{ID: "e", Name: "e", Tool: "claude", Group: "g", Status: status.Idle},
	})
	got := ansi.Strip(m.phoneGroupChips("g"))
	if got != "◆ 1  ✕ 2  +2" {
		t.Fatalf("phone chips = %q, want %q", got, "◆ 1  ✕ 2  +2")
	}
	if strings.Count(got, "✕") != 1 {
		t.Fatalf("two ✕ chips on one header: %q", got)
	}
}

// A group with nothing that needs anyone says how many it holds, quietly.
func TestAQuietPhoneGroupHeaderSaysItsSize(t *testing.T) {
	m := chipsBoard(t, []store.Session{
		{ID: "d", Name: "d", Tool: "claude", Group: "g", Status: status.Working},
		{ID: "e", Name: "e", Tool: "claude", Group: "g", Status: status.Idle},
	})
	if got := ansi.Strip(m.phoneGroupChips("g")); got != "2 agents" {
		t.Fatalf("quiet chips = %q, want 2 agents", got)
	}
	if got := ansi.Strip(m.phoneGroupChips("none")); got != "" {
		t.Fatalf("an empty subtree has chips %q", got)
	}
}

// The desk keeps a chip per state.
func TestADeskGroupHeaderKeepsEveryState(t *testing.T) {
	m := chipsBoard(t, []store.Session{
		{ID: "d", Name: "d", Tool: "claude", Group: "g", Status: status.Working},
		{ID: "e", Name: "e", Tool: "claude", Group: "g", Status: status.Idle},
	})
	m.width, m.height = 200, 50
	rail := ansi.Strip(railLinesText(m.railLines(m.railWidth(), m.listBodyHeight())))
	line := railRowLine(t, rail, "1 g")
	if strings.Contains(line, "agents") || !strings.Contains(line, "◐ 1") || !strings.Contains(line, "○ 1") {
		t.Fatalf("the desk header lost its per-state chips: %q", line)
	}
}
