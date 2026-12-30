package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// unrelayedPoller is a poller whose child rests are turned off, as
// [delivery] child_rests = false leaves it.
func unrelayedPoller(t *testing.T) (*poller, *store.Store) {
	t.Helper()
	p, st := pollerWithStore(t)
	p.delivery.ChildRests = new(false)
	return p, st
}

// wakesFor runs the pass's wake over rows, with child moving from its row's
// status to to, and returns the ids of the parents it returned to the queue.
func wakesFor(t *testing.T, p *poller, rows []store.Session, child store.Session, to string) []string {
	t.Helper()
	var rested []store.Session
	if p.restWakesParent(child, to) {
		rested = append(rested, child)
	}
	for i := range rows {
		if rows[i].ID == child.ID {
			rows[i].Status = to
		}
	}
	states, moved, err := p.unrelayedParentWakes(rows, rested)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != len(moved) {
		t.Fatalf("%d writes but %d transitions", len(states), len(moved))
	}
	var ids []string
	for _, state := range states {
		if state.Status != status.Finished || state.Acked == nil || *state.Acked {
			t.Fatalf("wake for %s = %+v, want finished and unacknowledged", state.ID, state)
		}
		ids = append(ids, state.ID)
	}
	return ids
}

// The case this exists for: a parent the operator looked at while its child
// ran, with child rests off, comes back as news when the child stops.
func TestAnUnrelayedChildRestReturnsItsAcknowledgedParent(t *testing.T) {
	for _, to := range []string{status.Finished, status.Idle, status.Errored, status.Dead} {
		t.Run(to, func(t *testing.T) {
			p, _ := unrelayedPoller(t)
			parent := store.Session{ID: "parent01", Status: status.Idle, Acked: true}
			child := store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working}
			rows := []store.Session{parent, child}
			if got := wakesFor(t, p, rows, child, to); len(got) != 1 || got[0] != parent.ID {
				t.Fatalf("woke %v, want the parent", got)
			}
			if rows[0].Status != status.Finished || rows[0].Acked {
				t.Fatalf("the pass's row for the parent = %+v, want finished and unacknowledged", rows[0])
			}
		})
	}
}

// With rests relayed, the notice is what reaches the parent, and the queue
// is left as it was.
func TestARelayedChildRestLeavesItsParentAlone(t *testing.T) {
	p, _ := pollerWithStore(t)
	p.delivery.ChildRests = new(true)
	parent := store.Session{ID: "parent01", Status: status.Idle, Acked: true}
	child := store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working}
	if got := wakesFor(t, p, []store.Session{parent, child}, child, status.Finished); len(got) != 0 {
		t.Fatalf("woke %v with rests relayed", got)
	}
}

func TestOnlyAChildsOwnRestReturnsItsParent(t *testing.T) {
	cases := []struct {
		name  string
		child store.Session
		to    string
		setup func(t *testing.T, p *poller)
	}{
		{name: "a turn that leaves background work", child: store.Session{Status: status.Working}, to: status.Background},
		{name: "a rest moving to another rest", child: store.Session{Status: status.Finished}, to: status.Idle},
		{name: "a stop on a question", child: store.Session{Status: status.Working}, to: status.Waiting},
		{name: "an archived child", child: store.Session{Status: status.Working, Archived: true}, to: status.Finished},
		{name: "a detached child", child: store.Session{Status: status.Working, SpawnedBy: "parent01"}, to: status.Finished},
		{
			name: "a shell", child: store.Session{Status: status.Working, Tool: "zsh"}, to: status.Finished,
			setup: func(_ *testing.T, p *poller) { p.shellTools = map[string]bool{"zsh": true} },
		},
		{
			name: "a silent role", child: store.Session{Status: status.Working, Role: "board/reviewer"}, to: status.Finished,
			setup: func(t *testing.T, _ *poller) { useRoleSpecs(t, extension.RoleSpec{Name: "reviewer", Silent: true}) },
		},
		{
			name: "a pinned keep-warm turn", child: store.Session{Status: status.Working}, to: status.Finished,
			setup: func(_ *testing.T, p *poller) { p.pins = fixedPins{"child001": status.Finished} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := unrelayedPoller(t)
			if tc.setup != nil {
				tc.setup(t, p)
			}
			child := tc.child
			child.ID = "child001"
			if child.SpawnedBy == "" {
				child.ParentID = "parent01"
			}
			parent := store.Session{ID: "parent01", Status: status.Idle, Acked: true}
			if got := wakesFor(t, p, []store.Session{parent, child}, child, tc.to); len(got) != 0 {
				t.Fatalf("woke %v", got)
			}
		})
	}
}

// A close the operator, a parent or the board chose is known to whoever made
// it, the same as for the rest notice.
func TestADeliberateCloseDoesNotReturnTheParent(t *testing.T) {
	p, st := unrelayedPoller(t)
	parent := seedSession(t, st, store.Session{ID: "parent01", Status: status.Idle})
	seedSession(t, st, store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working})
	child, err := st.Get("child001")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordEnd(child, store.EndArchived); err != nil {
		t.Fatal(err)
	}
	parent.Acked = true
	if got := wakesFor(t, p, []store.Session{parent, child}, child, status.Dead); len(got) != 0 {
		t.Fatalf("woke %v for a deliberate close", got)
	}
}

func TestAParentThatIsNotAnAcknowledgedRestStaysAsItIs(t *testing.T) {
	cases := []struct {
		name   string
		parent store.Session
	}{
		{name: "working", parent: store.Session{Status: status.Working}},
		{name: "waiting", parent: store.Session{Status: status.Waiting}},
		{name: "errored", parent: store.Session{Status: status.Errored}},
		{name: "dead", parent: store.Session{Status: status.Dead}},
		{name: "already unacknowledged", parent: store.Session{Status: status.Finished}},
		{name: "idle and never acknowledged", parent: store.Session{Status: status.Idle}},
		{name: "muted", parent: store.Session{Status: status.Idle, Acked: true, Muted: true}},
		{name: "snoozed", parent: store.Session{Status: status.Idle, Acked: true, Muted: true, MutedUntil: time.Now().Add(time.Hour)}},
		{name: "archived", parent: store.Session{Status: status.Idle, Acked: true, Archived: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := unrelayedPoller(t)
			parent := tc.parent
			parent.ID = "parent01"
			child := store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working}
			rows := []store.Session{parent, child}
			if got := wakesFor(t, p, rows, child, status.Finished); len(got) != 0 {
				t.Fatalf("woke %v", got)
			}
			if rows[0].Muted != parent.Muted || rows[0].Acked != parent.Acked || rows[0].Status != parent.Status {
				t.Fatalf("parent row changed: %+v", rows[0])
			}
		})
	}
}

// A parent still owed a result by another child stays delegating, and comes
// back when the last one stops.
func TestAParentReturnsWhenItsLastChildStops(t *testing.T) {
	p, _ := unrelayedPoller(t)
	parent := store.Session{ID: "parent01", Status: status.Idle, Acked: true}
	first := store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working}
	for _, other := range []string{status.Working, status.Waiting, status.Background, status.Starting} {
		second := store.Session{ID: "child002", ParentID: parent.ID, Status: other}
		if got := wakesFor(t, p, []store.Session{parent, first, second}, first, status.Finished); len(got) != 0 {
			t.Fatalf("woke %v while a child was %s", got, other)
		}
	}
	first.Status = status.Finished
	second := store.Session{ID: "child002", ParentID: parent.ID, Status: status.Working}
	if got := wakesFor(t, p, []store.Session{parent, first, second}, second, status.Finished); len(got) != 1 {
		t.Fatalf("woke %v when the last child stopped, want the parent", got)
	}
}

// Two children stopping in the same pass return their parent once.
func TestChildrenStoppingTogetherReturnTheirParentOnce(t *testing.T) {
	p, _ := unrelayedPoller(t)
	parent := store.Session{ID: "parent01", Status: status.Idle, Acked: true}
	first := store.Session{ID: "child001", ParentID: parent.ID, Status: status.Working}
	second := store.Session{ID: "child002", ParentID: parent.ID, Status: status.Working}
	rows := []store.Session{parent, {ID: first.ID, ParentID: parent.ID, Status: status.Finished}, {ID: second.ID, ParentID: parent.ID, Status: status.Dead}}
	states, _, err := p.unrelayedParentWakes(rows, []store.Session{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].ID != parent.ID {
		t.Fatalf("wakes = %+v, want the parent once", states)
	}
}

// A nested parent works up the tree: the middle session's fan-out has ended,
// so it has stopped owing its own parent too, whether or not the operator had
// looked at it.
func TestANestedRestReturnsEachAcknowledgedAncestor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		middle store.Session
		want   []string
	}{
		{name: "acknowledged middle", middle: store.Session{Status: status.Idle, Acked: true}, want: []string{"middle01", "top00001"}},
		{name: "unseen middle", middle: store.Session{Status: status.Finished}, want: []string{"top00001"}},
		{name: "muted middle", middle: store.Session{Status: status.Idle, Acked: true, Muted: true}, want: []string{"top00001"}},
		{name: "working middle", middle: store.Session{Status: status.Working}, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := unrelayedPoller(t)
			top := store.Session{ID: "top00001", Status: status.Idle, Acked: true}
			middle := tc.middle
			middle.ID, middle.ParentID = "middle01", top.ID
			leaf := store.Session{ID: "leaf0001", ParentID: middle.ID, Status: status.Working}
			got := wakesFor(t, p, []store.Session{top, middle, leaf}, leaf, status.Finished)
			if len(got) != len(tc.want) {
				t.Fatalf("woke %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("woke %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// End to end through the poll pass: the child's pane ends its turn, and the
// same pass stores its acknowledged parent finished with a new LastStatusAt.
// The next pass derives the parent finished again rather than idle, and an
// acknowledgement after that holds: one return per child rest.
func TestAnUnrelayedChildRestReturnsItsParentThroughThePollPass(t *testing.T) {
	m, _ := buildModelWithStorePath(t)
	m.cfg.Tools["finished-fixture"] = config.Tool{
		DefaultStatus: status.Idle,
		Rules:         []config.Rule{{State: status.Finished, Pattern: "turn complete"}},
	}
	engine, err := status.NewEngine(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.poller.engine = engine
	m.poller.delivery.ChildRests = new(false)
	parent := seedSession(t, m.store, store.Session{
		ID: "parent01", Name: "parent", Tool: "finished-fixture", Cwd: t.TempDir(), Status: status.Finished,
	})
	child := seedSession(t, m.store, store.Session{
		ID: "child001", Name: "child", Tool: "finished-fixture", Cwd: t.TempDir(), ParentID: parent.ID, Status: status.Working,
	})
	if err := m.store.AcknowledgeFinished(parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, sess := range []store.Session{parent, child} {
		if err := m.tmux.Create(sess.ID, sess.Cwd, "printf 'turn complete\n'; cat", nil, 80, 24); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.tmux.Kill(sess.ID) })
		settledPane(t, m, sess.ID, "turn complete")
	}
	refresh := func() {
		t.Helper()
		if msg, failed := m.poller.refreshOnce().(errMsg); failed {
			t.Fatalf("refresh: %v", msg.err)
		}
	}
	get := func(id string) store.Session {
		t.Helper()
		row, err := m.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := get(parent.ID)
	if before.Status != status.Idle || !before.Acked {
		t.Fatalf("seeded parent = %s acked=%v, want idle and acknowledged", before.Status, before.Acked)
	}
	time.Sleep(10 * time.Millisecond)

	refresh()
	if row := get(child.ID); row.Status != status.Finished {
		t.Fatalf("child = %s, want finished", row.Status)
	}
	woken := get(parent.ID)
	if woken.Status != status.Finished || woken.Acked {
		t.Fatalf("parent = %s acked=%v after its child stopped, want finished and unacknowledged", woken.Status, woken.Acked)
	}
	if !woken.LastStatusAt.After(before.LastStatusAt) {
		t.Fatalf("parent LastStatusAt = %v, want after %v", woken.LastStatusAt, before.LastStatusAt)
	}

	refresh()
	if row := get(parent.ID); row.Status != status.Finished || row.Acked || !row.LastStatusAt.Equal(woken.LastStatusAt) {
		t.Fatalf("parent on the next pass = %s acked=%v at %v, want finished and unacknowledged at %v",
			row.Status, row.Acked, row.LastStatusAt, woken.LastStatusAt)
	}

	if err := m.store.AcknowledgeFinished(parent.ID); err != nil {
		t.Fatal(err)
	}
	refresh()
	if row := get(parent.ID); row.Status != status.Idle || !row.Acked {
		t.Fatalf("parent after a second look = %s acked=%v, want it to stay seen", row.Status, row.Acked)
	}
}
