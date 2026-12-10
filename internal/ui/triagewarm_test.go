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
	"github.com/usestring/gate-inbox/internal/sysstat"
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
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 24 << 30, MemPercent: 60}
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

func TestTriageWarmTakesItsTurnInTheRelaunchQueue(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second", "third", "fourth", "fifth")
	queue := heldQueue(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return queue }
	elsewhere, _, err := queue.Try("elsewhere")
	if err != nil {
		t.Fatalf("Try: %v", err)
	}

	ids := []string{"elsewhere"}
	for _, sleeper := range sleepers[:3] {
		cmd := m.triageWarmCmd()
		if cmd == nil {
			t.Fatalf("no warm was requested for %s", sleeper.Name)
		}
		m.applyCmd(t, cmd)
		if !m.tmux.Exists(sleeper.ID) {
			t.Fatalf("%s was not warmed alongside the unsettled launches", sleeper.Name)
		}
		ids = append(ids, sleeper.ID)
	}
	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("no warm was requested for the fourth sleeper")
	}
	m.applyCmd(t, cmd)
	if got := queuedLaunches(t, m); !slices.Equal(got, ids) {
		t.Fatalf("queue holds %v, want %v", got, ids)
	}
	if got := liveCount(m, sleepers); got != 3 {
		t.Fatalf("warmed %d sleepers alongside an unrelated launch, want 3", got)
	}

	elsewhere.Cancel()
	m.applyCmd(t, m.triageWarmCmd())
	if !m.tmux.Exists(sleepers[3].ID) {
		t.Fatal("the fourth sleeper was not warmed once a slot freed up")
	}
}

// The board the warm gate failed on, 2026-12-09: sensitivity high on a
// 24 GiB host at 65% used. That is clear of high's 70% threshold, so the
// next handoff is warmed; at or past the threshold the sweep would only stop
// it again, so nothing starts.
func TestTriageWarmsOnHighBelowItsThreshold(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second")
	if err := m.store.SetSetting(hibernateSensitivitySetting, "high"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	m.triageWarm.sensitivity = m.hibernateSensitivity()
	for _, percent := range []float64{70, 85} {
		m.snap.MemPercent = percent
		if cmd := m.triageWarmCmd(); cmd != nil {
			t.Fatalf("a warm was requested at %v%% used on high", percent)
		}
	}
	m.snap.MemPercent = 65
	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("no warm was requested on high at 65% of 24 GiB")
	}
	m.applyCmd(t, cmd)
	if !m.tmux.Exists(sleepers[0].ID) {
		t.Fatalf("the next handoff was not warmed; err bar %q", m.errBar.text)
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
// and of the warmed sessions the hibernate sweep put back to sleep only the
// next handoff is woken again.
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
		m.reconcileTriageWarm(time.Now().Add(time.Millisecond))
		m.rebuildRows()
	}

	for range 4 * len(sleepers) {
		pass()
	}
	if got := liveCount(m, sleepers); got != 4 {
		t.Fatalf("sitting in triage warmed %d sleepers, want the next four handoffs", got)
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
	if got := liveCount(m, sleepers); got != 5 {
		t.Fatalf("one step forward left %d sleepers warmed, want the focused one plus four", got)
	}

	for _, sess := range sleepers {
		if sess.ID != reached.ID && m.tmux.Exists(sess.ID) {
			rehibernate(t, m, sess)
		}
	}
	for range 2 * len(sleepers) {
		pass()
	}
	if got := liveCount(m, sleepers); got != 2 {
		t.Fatalf("%d sleepers awake after the sweep put the warmed ones back, want the focused one and the next handoff", got)
	}
	ahead := m.triageAhead(reached.ID)
	if len(ahead) == 0 || !m.tmux.Exists(m.rows[ahead[0]].sess.ID) {
		t.Fatal("the next handoff was left asleep after the sweep put it back")
	}
}

// Triage can hand the operator a session it warmed seconds ago, whose pane
// may still be reprinting its conversation. That handoff gets the wake
// hold's placeholder; one warmed longer ago than the hold would wait does not.
func TestTriageHandoffHoldsAFreshlyWarmedPane(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		held bool
	}{
		{"fresh", 0, true},
		{"old", wakeHoldLimit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
			m := buildModel(t)
			sleeper := triageWarmFleet(t, m, "sleeper")[0]
			m.applyCmd(t, m.triageWarmCmd())
			launch, ok := m.triageWarm.launched[sleeper.ID]
			if !ok || !m.tmux.Exists(sleeper.ID) {
				t.Fatal("the next handoff was not warmed")
			}
			launch.launchedAt = launch.launchedAt.Add(-tc.age)
			m.triageWarm.launched[sleeper.ID] = launch

			current, _ := m.selected()
			for i := range m.sessions {
				switch m.sessions[i].ID {
				case current.ID:
					m.sessions[i].Status = status.Working
				case sleeper.ID:
					m.sessions[i].Status = status.Idle
				}
			}
			m.rebuildRows()
			m.leaveFocus()
			m.advanceTriageInScope(current.ID)
			reached, ok := m.selected()
			if !ok || reached.ID != sleeper.ID || m.mode != modeFocus {
				t.Fatalf("triage handed over %q in mode %v, want the warmed sleeper focused", reached.Name, m.mode)
			}
			if got := m.heldForWake(sleeper.ID); got != tc.held {
				t.Fatalf("held %v on a pane warmed %v ago, want %v", got, tc.age, tc.held)
			}
		})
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
