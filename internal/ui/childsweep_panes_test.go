package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// What the sweep reads off tmux for each candidate: whether its pane is up.
// Each of these is a row whose store facts make it a candidate and whose pane
// says otherwise, so the sweep must leave it. The terminals nested under a
// child are TestTheChildSweepFilesAnExitedChildWithItsTerminal's.

// sweptNothing runs one sweep and fails if it chose or filed id.
func sweptNothing(t *testing.T, m *Model, id, why string) {
	t.Helper()
	answer := armChildSweep(t, m)()
	msg, ok := answer.(childSweptMsg)
	if !ok {
		t.Fatalf("the sweep answered with %T, want childSweptMsg", answer)
	}
	for _, child := range msg.retire {
		if child.ID == id {
			t.Fatalf("the sweep chose %s: %s", id, why)
		}
	}
	landChildSweep(t, m, msg)
	if row, err := m.store.Get(id); err != nil || row.Archived {
		t.Fatalf("the sweep filed %s: %s (%+v, %v)", id, why, row, err)
	}
}

// A hibernated child whose pane is up again is a wake its row has not caught
// up with, and it is not chosen at all.
func TestTheChildSweepLeavesAHibernatedChildWhosePaneIsUp(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	relayRest(t, m, parent, kid, true)
	hibernateKid(t, m, kid)
	if err := m.tmux.Create(kid.ID, kid.Cwd, "cat", nil, 80, 24); err != nil {
		t.Fatalf("create pane: %v", err)
	}
	t.Cleanup(func() { _ = m.tmux.Kill(kid.ID) })
	sweptNothing(t, m, kid.ID, "a hibernated child whose pane is up")
	if !m.tmux.Exists(kid.ID) {
		t.Fatal("the sweep ended a woken child's pane")
	}
}

// A finished child whose pane has gone is the exited case, which the sweep
// files once the poller writes the row dead, not one it ends.
func TestTheChildSweepLeavesAFinishedChildWhosePaneHasGone(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	relayRest(t, m, parent, kid, true)
	if err := m.tmux.Kill(kid.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	sweptNothing(t, m, kid.ID, "a finished row over a gone pane")
}

// exitedChild is finishedFanOut's child after its report was delivered and
// the row written dead, with the window down to nothing so it is due.
func exitedChild(t *testing.T) (*Model, store.Session) {
	t.Helper()
	m, parent, kid := finishedFanOut(t)
	m.cfg.Children.AutoArchiveAfter.Duration = time.Nanosecond
	relayRest(t, m, parent, kid, true)
	if err := m.store.UpdateStatus(kid.ID, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	loadStoredRows(t, m)
	return m, kid
}

// A row reading dead over a pane that is up is a status the poller has not
// caught up with; the row waits for the pane.
func TestTheChildSweepLeavesADeadRowWhosePaneIsUp(t *testing.T) {
	m, kid := exitedChild(t)
	sweptNothing(t, m, kid.ID, "a dead row whose pane is up")
	if err := m.tmux.Kill(kid.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	runChildSweep(t, m)
	if row, err := m.store.Get(kid.ID); err != nil || !row.Archived {
		t.Fatalf("the sweep left the child once its pane had gone: %+v, %v", row, err)
	}
}
