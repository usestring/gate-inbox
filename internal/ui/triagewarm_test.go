package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// triageWarmFleet is a drain focused on "current" with the named sleepers
// hibernated behind it, in that order.
func triageWarmFleet(t *testing.T, m *Model, names ...string) []store.Session {
	t.Helper()
	sleepers := make([]store.Session, 0, len(names))
	for _, name := range names {
		sleepers = append(sleepers, hibernatedRow(t, m, name))
	}
	createSession(t, m, "current", t.TempDir(), "")
	loadStoredRows(t, m)
	m.triage = true
	m.smartTriage = false
	m.rebuildRows()
	m.enterFocusOn(t, "current")
	return sleepers
}

// heldQueue is a relaunch queue in dir where nothing settles on its own: a
// launch holds it until its turn is given back or Settle passes.
func heldQueue(dir string) *launchpace.Pacer {
	return launchpace.New(dir, launchpace.Limits{MinGap: time.Nanosecond}, nil)
}

// queuedLaunches is the ids the relaunch queue in dir holds in flight, once
// the board's writes to it have landed.
func queuedLaunches(t *testing.T, m *Model) []string {
	t.Helper()
	if m.paceRecords != nil {
		m.paceRecords.Wait()
	}
	raw, err := os.ReadFile(filepath.Join(m.configDir(), launchpace.FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	var state struct {
		InFlight []struct {
			ID string `json:"id"`
		} `json:"in_flight"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parse queue: %v", err)
	}
	ids := make([]string, 0, len(state.InFlight))
	for _, l := range state.InFlight {
		ids = append(ids, l.ID)
	}
	return ids
}

func liveCount(m *Model, sessions []store.Session) int {
	n := 0
	for _, sess := range sessions {
		if m.tmux.Exists(sess.ID) {
			n++
		}
	}
	return n
}

// A warm is a launch the board starts on its own, so it takes its turn in
// the queue every relaunch on the machine shares: it starts nothing while
// another launch is unsettled, and once admitted it holds the queue, so the
// sleeper behind it waits in turn. Its turn is its one entry in the queue.
func TestTriageWarmTakesItsTurnInTheRelaunchQueue(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first-sleeper", "second-sleeper")
	first, second := sleepers[0], sleepers[1]
	queue := heldQueue(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return queue }
	elsewhere, _, err := queue.Try("elsewhere")
	if err != nil {
		t.Fatalf("Try: %v", err)
	}

	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("no warm was asked for with two sleepers queued")
	}
	m.applyCmd(t, cmd)
	if liveCount(m, sleepers) != 0 {
		t.Fatal("warming started a sleeper while another relaunch held the queue")
	}

	elsewhere.Cancel()
	cmd = m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("a busy queue stopped the warm pass asking again")
	}
	m.applyCmd(t, cmd)
	if !m.tmux.Exists(first.ID) {
		t.Fatalf("the first sleeper was not warmed once the queue was free; err bar %q", m.errBar.text)
	}
	if got := queuedLaunches(t, m); !slices.Equal(got, []string{first.ID}) {
		t.Fatalf("queue holds %v, want the warmed sleeper once", got)
	}

	if cmd := m.triageWarmCmd(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.tmux.Exists(second.ID) {
		t.Fatal("the next sleeper started beside the unsettled first")
	}
}

// rehibernate puts a live session back to sleep, the way the hibernate
// sweep does.
func rehibernate(t *testing.T, m *Model, sess store.Session) {
	t.Helper()
	if err := m.tmux.Kill(sess.ID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if err := m.store.UpdateStatus(sess.ID, status.Dead); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if err := m.store.AddHibernated([]string{sess.ID}); err != nil {
		t.Fatalf("AddHibernated: %v", err)
	}
	for i := range m.sessions {
		if m.sessions[i].ID == sess.ID {
			m.sessions[i].Status = status.Dead
		}
	}
	m.hibernated = append(m.hibernated, sess.ID)
	m.rebuildRows()
}

// Triage warms only what it is about to show: the next triageWarmAhead
// handoffs. Sitting on one session for any number of poll passes wakes no
// more than those, each step forward brings at most one more into reach,
// and a warmed session the hibernate sweep put back to sleep is not woken
// again before the operator gets to it.
func TestTriageWarmsOnlyTheNextHandoffs(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	names := make([]string, triageWarmAhead+3)
	for i := range names {
		names[i] = fmt.Sprintf("sleeper-%d", i)
	}
	sleepers := triageWarmFleet(t, m, names...)
	// One poll pass: a warm if one is due, then every warmed agent drawn at
	// its prompt, as the poll would report it.
	pass := func() {
		if cmd := m.triageWarmCmd(); cmd != nil {
			m.applyCmd(t, cmd)
		}
		for i := range m.sessions {
			if _, warmed := m.triageWarm.launched[m.sessions[i].ID]; warmed && m.tmux.Exists(m.sessions[i].ID) {
				m.sessions[i].Status = status.Idle
			}
		}
		m.reconcileTriageWarm(time.Now().Add(time.Millisecond), true)
		m.rebuildRows()
	}

	for range 4 * len(sleepers) {
		pass()
	}
	if got := liveCount(m, sleepers); got != triageWarmAhead {
		t.Fatalf("sitting in triage warmed %d sleepers, want the next %d handoffs", got, triageWarmAhead)
	}

	// The operator answers the session in front of them, which goes to work
	// and leaves the queue, and moves on to the next.
	current, _ := m.selected()
	for i := range m.sessions {
		if m.sessions[i].ID == current.ID {
			m.sessions[i].Status = status.Working
		}
	}
	m.leaveFocus()
	m.advanceTriageInScope(current.ID)
	reached, ok := m.selected()
	if !ok || m.mode != modeFocus || !m.tmux.Exists(reached.ID) {
		t.Fatalf("triage handed over %q in mode %v, want a warmed sleeper focused", reached.Name, m.mode)
	}
	for range 2 * len(sleepers) {
		pass()
	}
	if got := liveCount(m, sleepers); got != triageWarmAhead+1 {
		t.Fatalf("one step forward left %d sleepers warmed, want %d", got, triageWarmAhead+1)
	}

	for _, sess := range sleepers {
		if sess.ID != reached.ID && m.tmux.Exists(sess.ID) {
			rehibernate(t, m, sess)
		}
	}
	for range 2 * len(sleepers) {
		pass()
	}
	if got := liveCount(m, sleepers); got != 1 {
		t.Fatalf("%d sleepers awake after the sweep put the warmed ones back, want only the focused one", got)
	}
}

// Asking for a warm takes nothing from the event loop: the queue is read in
// the command, which may wait on another process holding its lock.
func TestTriageWarmAsksTheQueueOffTheEventLoop(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleeper := triageWarmFleet(t, m, "sleeper")[0]
	release := holdQueueLock(t, m.configDir())

	asked := make(chan tea.Cmd, 1)
	go func() { asked <- m.triageWarmCmd() }()
	var cmd tea.Cmd
	select {
	case cmd = <-asked:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("asking for a warm waited on the queue's lock")
	}
	if cmd == nil {
		release()
		t.Fatal("no warm was asked for")
	}
	answered := make(chan tea.Msg, 1)
	go func() { answered <- cmd() }()
	select {
	case <-answered:
		release()
		t.Fatal("the queue answered while another process held its lock")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	select {
	case msg := <-answered:
		updated, _ := m.Update(msg)
		*m = *updated.(*Model)
	case <-time.After(10 * time.Second):
		t.Fatal("the queue never answered once its lock was free")
	}
	if !m.tmux.Exists(sleeper.ID) {
		t.Fatalf("the sleeper was not warmed once the queue answered; err bar %q", m.errBar.text)
	}
}
