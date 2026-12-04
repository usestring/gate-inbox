package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/store"
)

func modelSessionTier(m *Model, id string) priority.Tier {
	for _, sess := range m.sessions {
		if sess.ID == id {
			return sess.Priority
		}
	}
	return priority.Unset
}

// A poll pass listed the board before p was pressed and delivers after it.
// Before the hold, that stale listing put the old tier back for one pass and
// the next pass restored the new one: the marker flickered off and on.
func TestPriorityPressSurvivesAStalePollListing(t *testing.T) {
	m := buildModel(t)
	if err := m.store.CreateSession(store.Session{ID: "a", Name: "name-a", Tool: "claude", Cwd: "/tmp", Status: "idle"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "name-a")

	stale := m.refreshCmd()()
	m.cyclePrioritySelected()
	want := modelSessionTier(m, "a")
	if want == priority.Unset {
		t.Fatalf("p set no tier")
	}
	updated, _ := m.Update(stale)
	m = updated.(*Model)
	if got := modelSessionTier(m, "a"); got != want {
		t.Fatalf("tier after a stale poll = %q want %q", got, want)
	}
	if got := m.tierOf(m.sessions[0]); got != want {
		t.Fatalf("marker tier after a stale poll = %q want %q", got, want)
	}

	m.applyCmd(t, m.refreshCmd())
	if got := modelSessionTier(m, "a"); got != want {
		t.Fatalf("tier after a fresh poll = %q want %q", got, want)
	}
	if len(m.priorityHolds) != 0 {
		t.Fatalf("a fresh poll should retire the hold, have %v", m.priorityHolds)
	}
}

func TestGroupPriorityPressSurvivesAStalePollListing(t *testing.T) {
	m := buildModel(t)
	if err := m.store.CreateGroup("alpha", ""); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := m.store.CreateSession(store.Session{ID: "a", Name: "name-a", Tool: "claude", Cwd: "/tmp", Group: "alpha", Status: "idle"}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectGroupRow(t, "alpha")

	stale := m.refreshCmd()()
	m.cyclePrioritySelected()
	want := m.priorityGroups["alpha"]
	if want == priority.Unset {
		t.Fatalf("p set no group tier")
	}
	updated, _ := m.Update(stale)
	m = updated.(*Model)
	if got := m.priorityGroups["alpha"]; got != want {
		t.Fatalf("group tier after a stale poll = %q want %q", got, want)
	}
	m.applyCmd(t, m.refreshCmd())
	if got := m.priorityGroups["alpha"]; got != want {
		t.Fatalf("group tier after a fresh poll = %q want %q", got, want)
	}
}
