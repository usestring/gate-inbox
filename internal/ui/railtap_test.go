package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// On a phone the archived badge says tap, and a tap on it goes back to the
// active list.
func TestTappingTheArchivedBadgeGoesBack(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.sessions = []store.Session{{ID: "a", Name: "old", Tool: "claude", Status: status.Idle, Archived: true}}
	m.showArchived = true
	m.rebuildRows()
	m.lastFrame = m.frame()
	if frame := ansi.Strip(m.lastFrame); !strings.Contains(frame, "ARCHIVED") || !strings.Contains(frame, "tap: back to active") {
		t.Fatalf("the phone's archived badge does not say tap:\n%s", ansi.Strip(m.lastFrame))
	}
	tapText(t, m, "tap: back to active")
	if m.showArchived {
		t.Fatal("a tap on the archived badge left the archive up")
	}
}

// A tap on the empty list's hint opens the new-session picker.
func TestTappingTheEmptyListStartsASession(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = phoneCols, phoneRows
	m.rebuildRows()
	m.lastFrame = m.frame()
	before := m.mode
	tapText(t, m, "tap: start one")
	if m.mode == before {
		t.Fatalf("a tap on the empty list's hint did nothing: mode %v, %q", m.mode, m.errBar.text)
	}
}

// The desk keeps naming the key, and a click on the badge still lifts it.
func TestADeskBadgeNamesItsKey(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 200, 50
	m.sessions = []store.Session{{ID: "a", Name: "old", Tool: "claude", Status: status.Idle, Archived: true}}
	m.showArchived = true
	m.rebuildRows()
	m.lastFrame = m.frame()
	frame := ansi.Strip(m.lastFrame)
	if strings.Contains(frame, "tap:") || !strings.Contains(frame, "back to active") {
		t.Fatalf("the desk badge changed:\n%s", frame)
	}
	tapText(t, m, "back to active")
	if m.showArchived {
		t.Fatal("a click on the desk's archived badge did nothing")
	}
}
