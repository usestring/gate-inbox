package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// hibernateKid ends kid the way hibernation does: into the hibernated set,
// the end recorded while the row still reads its rest, the pane killed, and
// the row written dead.
func hibernateKid(t *testing.T, m *Model, kid store.Session) {
	t.Helper()
	row, err := m.store.Get(kid.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := m.store.AddHibernated([]string{kid.ID}); err != nil {
		t.Fatalf("AddHibernated: %v", err)
	}
	if err := m.store.RecordEnd(row, store.EndHibernated); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	if err := m.tmux.Kill(kid.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if err := m.store.UpdateStatus(kid.ID, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	loadStoredRows(t, m)
}

// Hibernation's grace is shorter than the sweep's, so a finished child is
// usually asleep by the time its parent takes the finish in. Asleep it reads
// dead and the exited-child sweep leaves it alone on purpose, so the
// finished-child path has to file it: once the parent has taken it in, and
// not before.
func TestTheChildSweepFilesAHibernatedChildOnceItsParentTookItIn(t *testing.T) {
	m, parent, kid := finishedFanOut(t)
	notice := relayRest(t, m, parent, kid, false)
	hibernateKid(t, m, kid)

	runChildSweep(t, m)
	if row, err := m.store.Get(kid.ID); err != nil || row.Archived {
		t.Fatalf("the sweep filed a hibernated child whose notice was never delivered: %+v, %v", row, err)
	}

	if err := m.store.MarkDelivered(notice, time.Now()); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	loadStoredRows(t, m)
	runChildSweep(t, m)
	row, err := m.store.Get(kid.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !row.Archived || row.ArchivedAt.IsZero() {
		t.Fatalf("the sweep left a hibernated child its parent took in: %+v", row)
	}
	if row.Status != status.Dead {
		t.Fatalf("status = %q, want dead as hibernation left it", row.Status)
	}
	if m.tmux.Exists(kid.ID) {
		t.Fatal("filing the child brought a pane up")
	}
	if local, _ := m.sessionByID(kid.ID); !local.Archived {
		t.Fatal("the row stayed on the active list after the sweep filed it")
	}
	if parentRow, err := m.store.Get(parent.ID); err != nil || parentRow.Archived || !m.tmux.Exists(parent.ID) {
		t.Fatalf("the sweep touched the parent: %+v, %v", parentRow, err)
	}
}

// A hibernated child woken between the sweep choosing it and the teardown
// running is the parent's again, and the teardown must not file it. A wake
// does not bring the pane up at once: a send queues its message first and
// waits its turn to relaunch, and entering the row takes it out of the set
// before the relaunch lands. Each of those stops the teardown, not only the
// pane being up.
func TestTheChildSweepRechecksAHibernatedChildForAWake(t *testing.T) {
	for _, tc := range []struct {
		name string
		wake func(t *testing.T, m *Model, parent, kid store.Session)
	}{
		{"pane up", func(t *testing.T, m *Model, _, kid store.Session) {
			if err := m.tmux.Create(kid.ID, kid.Cwd, "cat", nil, 80, 24); err != nil {
				t.Fatalf("create pane: %v", err)
			}
			t.Cleanup(func() { _ = m.tmux.Kill(kid.ID) })
		}},
		{"mail queued", func(t *testing.T, m *Model, parent, kid store.Session) {
			if _, _, err := m.store.Enqueue(store.InboxMessage{
				SessionID: kid.ID, SenderID: parent.ID, SenderName: parent.Name,
				Body: "one more thing", SentAt: time.Now(),
			}, store.DefaultInboxLimits); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
		}},
		{"left the set", func(t *testing.T, m *Model, _, kid store.Session) {
			if err := m.store.RemoveHibernated([]string{kid.ID}); err != nil {
				t.Fatalf("RemoveHibernated: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, parent, kid := finishedFanOut(t)
			relayRest(t, m, parent, kid, true)
			hibernateKid(t, m, kid)
			answer := armChildSweep(t, m)()
			msg, ok := answer.(childSweptMsg)
			if !ok || len(msg.retire) != 1 || !msg.retire[0].Hibernated {
				t.Fatalf("the sweep answered %#v, want the hibernated child to retire", answer)
			}
			tc.wake(t, m, parent, kid)
			landChildSweep(t, m, msg)
			if row, err := m.store.Get(kid.ID); err != nil || row.Archived {
				t.Fatalf("the teardown filed a hibernated child that was waking: %+v, %v", row, err)
			}
		})
	}
}
