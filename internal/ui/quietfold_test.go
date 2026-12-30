package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func quietPhone(t *testing.T) *Model {
	t.Helper()
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.sessions = []store.Session{
		{ID: "a", Name: "asker", Tool: "claude", Group: "loud", Status: status.Waiting},
		{ID: "b", Name: "busy", Tool: "claude", Group: "quiet", Status: status.Working},
		{ID: "c", Name: "calm", Tool: "claude", Group: "quiet", Status: status.Idle},
	}
	m.groups = []string{"loud", "quiet", "empty"}
	m.rebuildRows()
	m.selectSessionRow(t, "asker")
	return m
}

func quietRail(m *Model) string {
	return ansi.Strip(railLinesText(m.railLines(m.railWidth(), m.listBodyHeight())))
}

// On a phone a group with nothing that needs you, or nothing at all, is
// drawn as its header; one that needs you stays open.
func TestAPhoneFoldsItsQuietGroups(t *testing.T) {
	m := quietPhone(t)
	rail := quietRail(m)
	if strings.Contains(rail, "busy") || strings.Contains(rail, "calm") {
		t.Fatalf("a quiet group's sessions are on the phone list:\n%s", rail)
	}
	if !strings.Contains(rail, "asker") {
		t.Fatalf("the group that needs you was folded:\n%s", rail)
	}
	if !strings.Contains(railRowLine(t, rail, "quiet"), "▸") || !strings.Contains(railRowLine(t, rail, "empty"), "▸") {
		t.Fatalf("quiet and empty headers do not read folded:\n%s", rail)
	}
	if m.collapsed["quiet"] {
		t.Fatal("the phone's fold was stored")
	}
}

// Opening a quiet group by hand keeps it open across rebuilds, and folding
// it again stores the fold.
func TestAnOpenedQuietGroupStaysOpen(t *testing.T) {
	m := quietPhone(t)
	m.selectGroupRow(t, "quiet")
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.rebuildRows()
	if rail := quietRail(m); !strings.Contains(rail, "busy") {
		t.Fatalf("an opened quiet group closed again:\n%s", rail)
	}
	m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.collapsed["quiet"] {
		t.Fatal("folding by hand did not store the fold")
	}
}

// A quiet group that starts to need someone opens by itself.
func TestAQuietGroupOpensWhenItNeedsYou(t *testing.T) {
	m := quietPhone(t)
	for i := range m.sessions {
		if m.sessions[i].ID == "b" {
			m.sessions[i].Status = status.Waiting
		}
	}
	m.rebuildRows()
	if rail := quietRail(m); !strings.Contains(rail, "busy") {
		t.Fatalf("a group that needs you stayed folded:\n%s", rail)
	}
}

// The desk draws the tree as stored.
func TestADeskDoesNotFoldQuietGroups(t *testing.T) {
	m := quietPhone(t)
	m.width, m.height = 200, 50
	m.rebuildRows()
	if rail := quietRail(m); !strings.Contains(rail, "busy") {
		t.Fatalf("the desk folded a quiet group:\n%s", rail)
	}
}
