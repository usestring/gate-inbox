package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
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

// applyWarm runs a warm look and the launch its answer hands back, the way
// the runtime runs what Update returns, and stops there: the next look the
// landing asks for is left to the caller.
func (m *Model) applyWarm(t testing.TB, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	updated, launch := m.Update(msg)
	*m = *updated.(*Model)
	if launch == nil {
		return
	}
	if landed, ok := launch().(relaunchedMsg); ok {
		updated, _ = m.Update(landed)
		*m = *updated.(*Model)
	}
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
		m.applyWarm(t, cmd)
		if !m.tmux.Exists(sleeper.ID) {
			t.Fatalf("%s was not warmed alongside the unsettled launches", sleeper.Name)
		}
		ids = append(ids, sleeper.ID)
	}
	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("no warm was requested for the fourth sleeper")
	}
	m.applyWarm(t, cmd)
	if got := queuedLaunches(t, m); !slices.Equal(got, ids) {
		t.Fatalf("queue holds %v, want %v", got, ids)
	}
	if got := liveCount(m, sleepers); got != 3 {
		t.Fatalf("warmed %d sleepers alongside an unrelated launch, want 3", got)
	}

	elsewhere.Cancel()
	m.applyWarm(t, m.triageWarmCmd())
	if !m.tmux.Exists(sleepers[3].ID) {
		t.Fatal("the fourth sleeper was not warmed once a slot freed up")
	}
}

// On high, a warm still starts above the 70% sweep threshold: a Mac on high
// sits near 72%, and gating there left every handoff to start cold. Only
// the 90% ceiling stops it.
func TestTriageWarmsOnHighAboveItsSweepThreshold(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second")
	if err := m.store.SetSetting(hibernateSensitivitySetting, "high"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	m.triageWarm.sensitivity = m.hibernateSensitivity()
	for _, percent := range []float64{90, 95} {
		m.snap.MemPercent = percent
		if cmd := m.triageWarmCmd(); cmd != nil {
			t.Fatalf("a warm was requested at %v%% used on high", percent)
		}
	}
	m.snap.MemPercent = 72
	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("no warm was requested on high at 72% of 24 GiB")
	}
	m.applyWarm(t, cmd)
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
// and warmed sessions the hibernate sweep put back to sleep are woken again
// while they are among those handoffs, not only once one is next.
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
			m.applyWarm(t, cmd)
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
	if got := liveCount(m, sleepers); got != 1+triageWarmAhead {
		t.Fatalf("%d sleepers awake after the sweep put the warmed ones back, want the focused one and the next %d handoffs", got, triageWarmAhead)
	}
	for _, index := range m.triageAhead(reached.ID) {
		if sess := m.rows[index].sess; !m.tmux.Exists(sess.ID) {
			t.Fatalf("%s, among the next handoffs, was left asleep after the sweep put it back", sess.Name)
		}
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
			m.applyWarm(t, m.triageWarmCmd())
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
		m.applyWarm(t, func() tea.Msg { return msg })
	case <-time.After(10 * time.Second):
		t.Fatal("the queue never answered once its lock was free")
	}
	if !m.tmux.Exists(sleeper.ID) {
		t.Fatalf("the sleeper was not warmed once the queue answered; err bar %q", m.errBar.text)
	}
}

// drainWarmCmds runs cmd and every warm command its answer returns, the way
// the runtime runs what Update hands back, and counts the starts. A scheduled
// retry is reported rather than slept through.
func drainWarmCmds(t *testing.T, m *Model, cmd tea.Cmd) (looks int, retry bool) {
	t.Helper()
	for cmd != nil && !m.triageWarm.retryArmed {
		msg := cmd()
		switch msg.(type) {
		case triageWarmMsg:
			looks++
		case relaunchedMsg:
		default:
			return looks, m.triageWarm.retryArmed
		}
		updated, next := m.Update(msg)
		*m = *updated.(*Model)
		cmd = next
	}
	return looks, m.triageWarm.retryArmed
}

// The window refills at the queue's pace, not one start per poll pass: a
// warm that lands asks for the next at once, so one look fills every sleeper
// in the window with no poll pass in between.
func TestTriageWarmChainsUntilTheWindowIsWarm(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second", "third", "fourth", "fifth", "sixth")
	queue := heldQueue(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return queue }

	looks, retry := drainWarmCmds(t, m, m.triageWarmCmd())
	if got := liveCount(m, sleepers); got != triageWarmAhead {
		t.Fatalf("one look warmed %d sleepers, want the next %d handoffs", got, triageWarmAhead)
	}
	for _, sleeper := range sleepers[:triageWarmAhead] {
		if !m.tmux.Exists(sleeper.ID) {
			t.Fatalf("%s, among the next handoffs, was not warmed", sleeper.Name)
		}
	}
	if looks != triageWarmAhead || retry {
		t.Fatalf("filling the window took %d looks (retry armed %v), want %d and none pending", looks, retry, triageWarmAhead)
	}
}

// A queue still inside its launch gap answers with how long until the turn
// can come, and the pass looks again then rather than waiting for a poll. One
// retry is pending at a time, and its look asks the queue again.
func TestTriageWarmLooksAgainWhenTheQueueSays(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second")
	queue := launchpace.New(m.configDir(), launchpace.Limits{MinGap: time.Hour, MaxGap: time.Hour}, nil)
	m.newPacer = func() *launchpace.Pacer { return queue }

	looks, retry := drainWarmCmds(t, m, m.triageWarmCmd())
	if !m.tmux.Exists(sleepers[0].ID) || m.tmux.Exists(sleepers[1].ID) {
		t.Fatal("the first look should start the first sleeper and the gap hold the second")
	}
	if looks != 2 || !retry {
		t.Fatalf("got %d looks and retry armed %v, want the start, a refused look and a retry pending", looks, retry)
	}
	refused := triageWarmMsg{id: sleepers[1].ID, wait: time.Hour, err: launchpace.ErrBusy}
	if _, cmd := m.Update(refused); cmd != nil {
		t.Fatal("a second refusal scheduled another retry while one was pending")
	}
	updated, cmd := m.Update(triageWarmRetryMsg{})
	*m = *updated.(*Model)
	if m.triageWarm.retryArmed || cmd == nil {
		t.Fatalf("the retry did not look again (armed %v, cmd %v)", m.triageWarm.retryArmed, cmd != nil)
	}
	if msg, ok := cmd().(triageWarmMsg); !ok || msg.id != sleepers[1].ID || !errors.Is(msg.err, launchpace.ErrBusy) {
		t.Fatalf("the retry's look answered %+v, want the second sleeper refused by the gap", msg)
	}
}

// The warm pass and the sweep's hold walk from the same place, so the sweep
// holds the window the pass fills wherever the operator is: in a pane, under
// help opened over it, or on the list with triage on, where warming once
// stopped altogether while the sweep still held a window.
func TestTriageWarmsTheWindowTheSweepHolds(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second", "third", "fourth", "fifth", "sixth")
	queue := heldQueue(m.configDir())
	m.newPacer = func() *launchpace.Pacer { return queue }
	windowIDs := func() []string {
		var ids []string
		for _, index := range m.triageAhead(m.triageDrainFrom()) {
			ids = append(ids, m.rows[index].sess.ID)
		}
		return ids
	}

	m.help.returnMode = m.mode
	m.mode = modeHelp
	if got, want := m.triageSweepHold(), windowIDs(); !slices.Equal(got, want) {
		t.Fatalf("under help the sweep holds %v, the warm pass walks %v", got, want)
	}
	sess, reason := m.triageWarmCandidate()
	if reason != "" || sess.ID != sleepers[0].ID {
		t.Fatalf("under help the warm pass picked %q (%s), want %s", sess.Name, reason, sleepers[0].Name)
	}

	m.mode = modeList
	if got, want := m.triageSweepHold(), windowIDs(); !slices.Equal(got, want) {
		t.Fatalf("on the list the sweep holds %v, the warm pass walks %v", got, want)
	}
	drainWarmCmds(t, m, m.triageWarmCmd())
	for _, id := range m.triageSweepHold() {
		if sess, ok := m.sessionByID(id); ok && slices.ContainsFunc(sleepers, func(s store.Session) bool { return s.ID == id }) && !m.tmux.Exists(id) {
			t.Fatalf("%s is held by the sweep but was not warmed on the list", sess.Name)
		}
	}
	if liveCount(m, sleepers) == 0 {
		t.Fatal("triage on the list warmed nothing")
	}
}

// A look that starts nothing says why at debug level, once per reason rather
// than on every poll pass.
func TestTriageWarmLogsWhyALookStartedNothing(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	triageWarmFleet(t, m, "first")
	path := filepath.Join(t.TempDir(), "warm.log")
	logger, err := logging.Open(logging.Options{Path: path, Level: logging.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	previous := logging.SetDefault(logger)
	t.Cleanup(func() { logging.SetDefault(previous) })

	m.snap.MemPercent = 95
	for range 3 {
		if cmd := m.triageWarmCmd(); cmd != nil {
			t.Fatal("a warm was requested at 95% memory")
		}
	}
	m.snap.MemPercent = 60
	m.triage = false
	m.triageWarmCmd()
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if got := strings.Count(text, `msg="triage warm skipped" reason="memory use is at the warm ceiling"`); got != 1 {
		t.Fatalf("the ceiling was logged %d times over three looks, want once:\n%s", got, text)
	}
	if !strings.Contains(text, `msg="triage warm skipped" reason="triage is off"`) {
		t.Fatalf("a change of reason was not logged:\n%s", text)
	}
}

// A warm's launch (a tmux window and the store's writes) runs in the command
// Update hands back, not in Update: run on the loop it held the board for a
// second or more per warm. The landing enters the row quietly, keeps the
// operator where they are, enters the queue once, and looks for the next.
func TestTriageWarmLaunchesOffTheEventLoop(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second")
	m.newPacer = func() *launchpace.Pacer { return heldQueue(m.configDir()) }

	answer := m.triageWarmCmd()()
	updated, launch := m.Update(answer)
	*m = *updated.(*Model)
	if m.tmux.Exists(sleepers[0].ID) {
		t.Fatal("the warm launched inside Update")
	}
	if launch == nil || !m.relaunching[sleepers[0].ID] {
		t.Fatal("the warm handed back no launch to run off the loop")
	}
	// A poll pass while the launch runs asks for the next sleeper, not a
	// second turn for the one already coming up.
	if sess, reason := m.triageWarmCandidate(); reason != "" || sess.ID != sleepers[1].ID {
		t.Fatalf("mid-launch the candidate is %q (%s), want %q", sess.Name, reason, sleepers[1].Name)
	}

	landed, ok := launch().(relaunchedMsg)
	if !ok || landed.err != nil {
		t.Fatalf("the launch came back %#v", landed)
	}
	updated, next := m.Update(landed)
	*m = *updated.(*Model)
	if !m.tmux.Exists(sleepers[0].ID) || m.isHibernated(sleepers[0]) {
		t.Fatal("the landed warm left the sleeper down")
	}
	if _, ok := m.triageWarm.launched[sleepers[0].ID]; !ok {
		t.Fatal("the landed warm was not recorded as triage's")
	}
	if got := focusedName(t, m); got != "current" {
		t.Fatalf("the landed warm moved focus to %q", got)
	}
	if strings.Contains(m.errBar.text, "woke") {
		t.Fatalf("the warm announced itself like a key's wake: %q", m.errBar.text)
	}
	if got := queuedLaunches(t, m); !slices.Equal(got, []string{sleepers[0].ID}) {
		t.Fatalf("queue holds %v, want the warm's one turn", got)
	}
	if next == nil {
		t.Fatal("the landed warm did not look for the next sleeper")
	}
	if msg, ok := next().(triageWarmMsg); !ok || msg.id != sleepers[1].ID {
		t.Fatalf("the next look asked for %#v, want %q", msg, sleepers[1].Name)
	}
}

// The drain can reach a sleeper after its warm's launch is under way but
// before its pane is up. Entering it then is not refused as a second wake:
// the warm's landing enters it, as a key's own wake would have.
func TestTriageHandoffDuringAWarmEntersOnLanding(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleeper := triageWarmFleet(t, m, "sleeper")[0]
	m.newPacer = func() *launchpace.Pacer { return heldQueue(m.configDir()) }

	updated, launch := m.Update(m.triageWarmCmd()())
	*m = *updated.(*Model)
	if launch == nil || !m.relaunching[sleeper.ID] {
		t.Fatal("the warm handed back no launch to run off the loop")
	}

	current, _ := m.selected()
	for i := range m.sessions {
		if m.sessions[i].ID == current.ID {
			m.sessions[i].Status = status.Working
		}
	}
	m.rebuildRows()
	m.leaveFocus()
	// advanceTriage, not its scoped half: a nil handoff there reads as the
	// drain exhausted and widens or clears past the waking row.
	cmd := m.advanceTriage(current.ID)
	if cmd == nil {
		t.Fatal("the handoff to a warming sleeper read as the drain exhausted")
	}
	if msg := cmd(); msg != nil {
		t.Fatalf("the handoff started a second launch for a sleeper already coming up: %#v", msg)
	}
	if m.mode == modeCleared {
		t.Fatal("the drain cleared while its next handoff was still waking")
	}
	if reached, ok := m.selected(); !ok || reached.ID != sleeper.ID {
		t.Fatalf("triage handed over %q, want the warming sleeper", reached.Name)
	}
	if strings.Contains(m.errBar.text, "already coming back") {
		t.Fatalf("the handoff was refused: %q", m.errBar.text)
	}

	landed, ok := launch().(relaunchedMsg)
	if !ok || landed.err != nil {
		t.Fatalf("the launch came back %#v", landed)
	}
	updated, _ = m.Update(landed)
	*m = *updated.(*Model)
	if got := focusedName(t, m); got != "sleeper" || m.mode != modeFocus {
		t.Fatalf("the landed warm left focus on %q in mode %v, want the sleeper entered", got, m.mode)
	}
	if !m.heldForWake(sleeper.ID) {
		t.Fatal("the freshly woken pane went in without the wake hold")
	}
}

// A launch the queue admitted that came back with no pane gives its turn
// back and leaves the session out of later looks.
func TestTriageWarmThatStartedNothingGivesItsTurnBack(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second")
	m.newPacer = func() *launchpace.Pacer { return heldQueue(m.configDir()) }

	answer := m.triageWarmCmd()().(triageWarmMsg)
	updated, _ := m.Update(answer)
	*m = *updated.(*Model)
	failed := relaunchedMsg{run: relaunchRun{sess: sleepers[0], wake: true, warm: true, slot: answer.slot}, err: errors.New("tmux refused")}
	updated, _ = m.Update(failed)
	*m = *updated.(*Model)
	if got := queuedLaunches(t, m); len(got) != 0 {
		t.Fatalf("queue still holds %v after a warm that started nothing", got)
	}
	if !m.triageWarm.failed[sleepers[0].ID] || m.relaunching[sleepers[0].ID] {
		t.Fatal("the failed warm was not set aside")
	}
	if sess, _ := m.triageWarmCandidate(); sess.ID != sleepers[1].ID {
		t.Fatalf("after the failure the candidate is %q, want %q", sess.Name, sleepers[1].Name)
	}
}

// Memory holding a warm back is right, but it must not be silent: the board
// names it in the footer, in a pane as on the list, and the log says when it
// starts and when it ends. Either gate counts, the board's warm ceiling or
// macOS's memory pressure. A window with nothing left asleep is not paused.
func TestTriageWarmShowsWhenMemoryPausesIt(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first")
	path := filepath.Join(t.TempDir(), "warm.log")
	logger, err := logging.Open(logging.Options{Path: path, Level: logging.LevelInfo})
	if err != nil {
		t.Fatal(err)
	}
	previous := logging.SetDefault(logger)
	t.Cleanup(func() { logging.SetDefault(previous) })
	paused := func() bool {
		return strings.Contains(ansi.Strip(m.viewFooter()), "warming paused")
	}

	m.snap.MemPercent = 95
	m.triageWarmCmd()
	m.triageWarmCmd()
	if !m.triageWarm.memoryPaused || !paused() {
		t.Fatalf("at the warm ceiling the focus footer reads %q", ansi.Strip(m.viewFooter()))
	}

	m.snap.MemPercent = 60
	m.updateWarm(t, triageWarmMsg{id: sleepers[0].ID, err: launchpace.ErrMemoryPressure})
	if !m.triageWarm.memoryPaused {
		t.Fatal("macOS memory pressure did not pause warming")
	}

	m.applyWarm(t, m.triageWarmCmd())
	if m.triageWarm.memoryPaused || paused() {
		t.Fatal("warming still reads paused after a warm started")
	}
	m.snap.MemPercent = 95
	if _, reason := m.triageWarmCandidate(); reason == triageWarmCeiling {
		t.Fatal("a window with nothing asleep was held for memory")
	}

	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if got := strings.Count(text, "triage warming paused"); got != 1 {
		t.Fatalf("the pause was logged %d times, want once while it lasted:\n%s", got, text)
	}
	if !strings.Contains(text, "triage warming resumed") {
		t.Fatalf("the end of the pause was not logged:\n%s", text)
	}
}

func (m *Model) updateWarm(t testing.TB, msg tea.Msg) {
	t.Helper()
	updated, _ := m.Update(msg)
	*m = *updated.(*Model)
}
