package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func needsYouPhone(t *testing.T) *Model {
	t.Helper()
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.reviewQueue = false // its tab row would lead the frame
	m.sessions = []store.Session{
		{ID: "a", Name: "alpha", Tool: "claude", Group: "g", Status: status.Working},
		{ID: "b", Name: "bravo", Tool: "claude", Group: "g", Status: status.Waiting},
		{ID: "c", Name: "charlie", Tool: "claude", Group: "h", Status: status.Errored},
		{ID: "d", Name: "delta", Tool: "claude", Group: "h", Status: status.Idle},
	}
	m.rebuildRows()
	m.selectSessionRow(t, "alpha")
	m.lastFrame = m.frame()
	return m
}

// The phone list opens on a count of what needs the operator.
func TestAPhoneListLeadsWithWhatNeedsYou(t *testing.T) {
	m := needsYouPhone(t)
	first := strings.Split(ansi.Strip(m.lastFrame), "\n")[0]
	if !strings.Contains(first, "◆ 1") || !strings.Contains(first, "✕ 1") || !strings.Contains(first, "next →") {
		t.Fatalf("the first row is not the needs-you strip: %q", first)
	}
}

// A tap on the strip walks the cursor to the next session that needs you,
// and opens the fold over one that is hidden.
func TestTappingTheStripWalksToTheNextThatNeedsYou(t *testing.T) {
	m := needsYouPhone(t)
	m.collapsed["h"] = true
	m.rebuildRows()
	m.selectSessionRow(t, "alpha")
	m.lastFrame = m.frame()
	tapText(t, m, "next →")
	if got := focusedName(t, m); got != "bravo" {
		t.Fatalf("the first tap went to %q, want bravo", got)
	}
	if m.mode != modeList {
		t.Fatalf("the strip entered a session: mode %v", m.mode)
	}
	tapText(t, m, "next →")
	if got := focusedName(t, m); got != "charlie" {
		t.Fatalf("the second tap went to %q, want charlie behind its fold", got)
	}
}

// Nothing to say, no strip; and the desk has none.
func TestTheNeedsYouStripOnlyWhenItHasSomethingToSay(t *testing.T) {
	m := needsYouPhone(t)
	for i := range m.sessions {
		m.sessions[i].Status = status.Working
	}
	m.rebuildRows()
	if strings.Contains(ansi.Strip(m.frame()), "next →") {
		t.Fatal("a strip with nothing to count")
	}
	m = needsYouPhone(t)
	m.width, m.height = 200, 50
	if strings.Contains(ansi.Strip(m.frame()), "next →") {
		t.Fatal("the desk drew the phone's strip")
	}
}
