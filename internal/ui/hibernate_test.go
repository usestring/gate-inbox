package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

func TestAutomaticHibernateDefaultsOnAndHonorsSavedOff(t *testing.T) {
	m := buildModel(t)
	m.cfg.HibernateAfter.Duration = 0
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 16 << 30, MemPercent: 50}
	if got := m.hibernateSensitivity(); got != "balanced" {
		t.Fatalf("default sensitivity = %q", got)
	}
	if cmd := m.settleHibernated(); cmd == nil || m.hibernateSweptAt.IsZero() {
		t.Fatal("default policy did not schedule automatic hibernation")
	}
	m.hibernating = false
	m.hibernateSweptAt = time.Time{}
	m.openSettings()
	m.settings.hibernateSensitivity = "off"
	m.persistSettings()
	m.openSettings()
	if m.settings.hibernateSensitivity != "off" {
		t.Fatal("saved opt-out did not survive reopening settings")
	}
	m.settleHibernated()
	if !m.hibernateSweptAt.IsZero() {
		t.Fatal("disabled policy still scheduled a sweep")
	}
}

func TestHibernateSweepUsesCachedPressureCrossingsAndTenMinuteBackstop(t *testing.T) {
	m := &Model{
		cfg: config.Config{Tools: map[string]config.Tool{"terminal": {Shell: true}}},
		// Within ten points of balanced's 80% threshold, where the count budget applies.
		snap: sysstat.Snapshot{MemOK: true, MemTotal: 4 << 30, MemPercent: 75},
		sessions: []store.Session{
			{Tool: "claude", Status: status.Working},
			{Tool: "claude", Status: status.Idle},
			{Tool: "claude", Status: status.Dead},
			{Tool: "claude", Status: status.Idle, Archived: true},
			{Tool: "terminal", Status: status.Idle},
		},
	}
	start := time.Unix(1_700_000_000, 0)
	if !m.hibernateSweepDue("balanced", start) {
		t.Fatal("startup did not run the backstop sweep")
	}
	if m.hibernateSweepDue("balanced", start.Add(time.Minute)) {
		t.Fatal("healthy board repeated the full sweep after only a minute")
	}
	m.sessions = append(m.sessions, store.Session{Tool: "claude", Status: status.Starting})
	if !m.hibernateSweepDue("balanced", start.Add(2*time.Minute)) {
		t.Fatal("crossing the session budget did not trigger a sweep")
	}
	if m.hibernateSweepDue("balanced", start.Add(3*time.Minute)) {
		t.Fatal("sustained pressure repeated the full sweep after only a minute")
	}
	if m.hibernateSweepDue("balanced", start.Add(12*time.Minute-time.Nanosecond)) {
		t.Fatal("backstop ran before ten minutes elapsed")
	}
	if !m.hibernateSweepDue("balanced", start.Add(12*time.Minute)) {
		t.Fatal("sustained pressure did not retry after ten minutes")
	}
	m.sessions = m.sessions[:2]
	if m.hibernateSweepDue("balanced", start.Add(13*time.Minute)) {
		t.Fatal("recovering below the budget triggered a sweep")
	}
	m.snap.MemPercent = 80
	if !m.hibernateSweepDue("balanced", start.Add(14*time.Minute)) {
		t.Fatal("crossing the memory threshold below the session budget did not trigger a sweep")
	}
	m.snap.MemPercent = 50
	m.hibernateSweepDue("balanced", start.Add(15*time.Minute))
	m.snap.MemPercent = 80
	if !m.hibernateSweepDue("balanced", start.Add(16*time.Minute)) {
		t.Fatal("a new pressure crossing after recovery did not trigger a sweep")
	}
	m.snap.MemPercent = 50
	m.hibernateSweepDue("balanced", start.Add(17*time.Minute))
	if !m.hibernateSweepDue("balanced", start.Add(26*time.Minute)) {
		t.Fatal("healthy board did not run the ten-minute backstop")
	}
}

// A sweep stops at most a batch, so while the pressure that called it holds,
// one that stopped a full batch is followed by the next shortly after
// rather than at the ten-minute backstop. A sweep that found less to stop,
// or pressure that has passed, leaves the next to the usual triggers.
func TestHibernateSweepFollowsAFullBatchWhilePressureHolds(t *testing.T) {
	m := buildModel(t)
	// Within ten points of balanced's 80% threshold, where a 4 GiB host's
	// budget is two agents.
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 4 << 30, MemPercent: 75}
	m.sessions = []store.Session{
		{Tool: "claude", Status: status.Idle},
		{Tool: "claude", Status: status.Idle},
		{Tool: "claude", Status: status.Idle},
	}
	start := time.Unix(1_700_000_000, 0)
	if !m.hibernateSweepDue("balanced", start) {
		t.Fatal("crossing the session budget did not trigger a sweep")
	}
	m.applyHibernateSettled(hibernateSettledMsg{swept: true, hibernated: sessioncmd.HibernateSweepMax})
	// Passes that only settle mail come between sweeps and say nothing
	// about how much is left to stop.
	m.applyHibernateSettled(hibernateSettledMsg{})
	if m.hibernateSweepDue("balanced", start.Add(hibernateSweepFollowUp-time.Nanosecond)) {
		t.Fatal("the follow-up sweep ran before its interval")
	}
	if !m.hibernateSweepDue("balanced", start.Add(hibernateSweepFollowUp)) {
		t.Fatal("a full batch under sustained pressure was not followed up")
	}

	at := start.Add(hibernateSweepFollowUp)
	m.applyHibernateSettled(hibernateSettledMsg{swept: true, hibernated: sessioncmd.HibernateSweepMax - 1})
	if m.hibernateSweepDue("balanced", at.Add(hibernateSweepFollowUp)) {
		t.Fatal("a sweep that ran out of sessions to stop was followed up")
	}
	if !m.hibernateSweepDue("balanced", at.Add(hibernateSweepEvery)) {
		t.Fatal("sustained pressure lost its ten-minute backstop")
	}

	at = at.Add(hibernateSweepEvery)
	m.applyHibernateSettled(hibernateSettledMsg{swept: true, hibernated: sessioncmd.HibernateSweepMax})
	m.sessions = m.sessions[:2]
	if m.hibernateSweepDue("balanced", at.Add(hibernateSweepFollowUp)) {
		t.Fatal("a full batch was followed up after the pressure passed")
	}
}

func TestHibernateSweepRequiresEnabledPolicyAndMemoryReading(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sensitivity string
		memory      sysstat.Snapshot
	}{
		{"disabled", "off", sysstat.Snapshot{MemOK: true, MemTotal: 1 << 30, MemPercent: 99}},
		{"missing reading", "balanced", sysstat.Snapshot{}},
		{"missing total", "balanced", sysstat.Snapshot{MemOK: true, MemPercent: 99}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{snap: tc.memory, sessions: []store.Session{{Status: status.Idle}}}
			if m.hibernateSweepDue(tc.sensitivity, time.Unix(1_700_000_000, 0)) || !m.hibernateSweptAt.IsZero() {
				t.Fatal("disabled or unreadable policy scheduled a sweep")
			}
		})
	}
}

// The sweep leaves up the session the operator is in, triage or not.
// Reading a pane gives the agent no turn, so its status time stands still
// and, past the grace period, the sweep would stop it under them. The sweep
// stops the next resting session in its place. A row the cursor merely
// rests on in the list is not held.
func TestHibernateSweepHoldsTheFocusedSession(t *testing.T) {
	m, dbPath := buildModelWithStorePath(t)
	createSession(t, m, "reading", t.TempDir(), "")
	createSession(t, m, "other", t.TempDir(), "")
	reading, _ := m.sessionByID(sessionID(t, m, "reading"))
	other, _ := m.sessionByID(sessionID(t, m, "other"))

	// The sweep loads its own config and store from the config dir, as the
	// board's does: point it at this model's store and tmux server.
	home := filepath.Dir(dbPath)
	raw := fmt.Sprintf("tmux_socket = %q\n\n[tools.%s]\ncommand = \"cat\"\ndefault_status = \"idle\"\n", testSocket, reading.Tool)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.HomeEnv, home)
	now := time.Now()
	for i, sess := range []store.Session{reading, other} {
		// A conversation to resume on wake: the sweep leaves up a session
		// that could not be woken as it was.
		if err := m.store.SetAgentSessionID(sess.ID, fmt.Sprintf("conversation-%d", i)); err != nil {
			t.Fatal(err)
		}
		// Idle well past the grace period, the one being read the longest,
		// so it is the first the sweep would stop.
		if err := m.store.ApplyDerivedStates(now.Add(-time.Duration(2-i)*time.Hour),
			[]store.DerivedState{{ID: sess.ID, Status: status.Idle}}); err != nil {
			t.Fatal(err)
		}
	}
	loadStoredRows(t, m)
	m.enterFocusOn(t, "reading")
	// A 2 GiB host within ten points of balanced's threshold: a budget of
	// one agent, so the sweep stops one of the two.
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 2 << 30, MemPercent: 75}
	sweep := func() {
		t.Helper()
		// The fixture's refreshes start passes of their own that nothing
		// here runs, and a sweep is due only after the last one.
		m.hibernating = false
		m.hibernateSweptAt = time.Time{}
		cmd := m.settleHibernated()
		if cmd == nil {
			t.Fatal("no sweep was scheduled")
		}
		msg := cmd().(hibernateSettledMsg)
		m.applyHibernateSettled(msg)
		if !msg.swept || msg.err != nil {
			t.Fatalf("sweep: swept=%v err=%v", msg.swept, msg.err)
		}
	}

	sweep()
	if !m.tmux.Exists(reading.ID) {
		t.Fatal("the sweep stopped the session the operator is in")
	}
	if m.tmux.Exists(other.ID) {
		t.Fatal("the sweep did not stop the next resting session in its place")
	}

	// Past the threshold the budget falls below the one agent left. Help
	// open over the pane still has the operator in it: closing it puts them
	// back there.
	m.snap.MemPercent = 85
	m.openHelp()
	sweep()
	if !m.tmux.Exists(reading.ID) {
		t.Fatal("the sweep stopped the session under the operator's help screen")
	}
	m.closeHelp()

	// Left without the refresh a key would start: a poll pass reads the
	// fixture's pane afresh and can move the row off the idle it rests on.
	m.leaveFocus()
	if sess, ok := m.selected(); !ok || sess.ID != reading.ID || m.mode != modeList {
		t.Fatalf("fixture: want %q under the cursor on the list, got %q in mode %v", reading.Name, sess.Name, m.mode)
	}
	sweep()
	if m.tmux.Exists(reading.ID) {
		t.Fatal("the sweep held a row that was only under the cursor on the list")
	}
}

// hibernatedRow is a board session whose pane hibernate stopped: the row
// dead in the store and in m.sessions, its id on the hibernated set.
func hibernatedRow(t *testing.T, m *Model, name string) store.Session {
	t.Helper()
	createSession(t, m, name, t.TempDir(), "")
	sess, _ := m.sessionByID(sessionID(t, m, name))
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
	sess, _ = m.sessionByID(sess.ID)
	return sess
}

// Focusing a hibernated session is asking for it back. It wakes on its
// conversation and focus lands on its pane, rather than on the dead-row
// hint that sent people to revive it by hand.
func TestFocusingAHibernatedSessionWakesIt(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")

	_, cmd := m.focusSelected()
	m.landRelaunchCmd(t, cmd)

	if !m.tmux.Exists(sess.ID) {
		t.Fatalf("focus did not wake the hibernated session; err bar %q", m.errBar.text)
	}
	if m.mode != modeFocus {
		t.Fatalf("mode = %v, want focus on the woken pane", m.mode)
	}
	if still, _ := m.store.IsHibernated(sess.ID); still {
		t.Fatal("the woken session is still marked hibernated")
	}
	if got := m.shownStatus(m.sessionRows()[0]); got == status.Dead {
		t.Fatal("the woken row reads dead until the next refresh")
	}
}

// The warm pass starts a sleeper among the handoffs the drain is about to
// make, before its turn comes, while memory is below the sweep's threshold.
// One further down waits until the operator gets near it.
func TestTriageWarmsASleeperBeforeItIsNext(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleeping := hibernatedRow(t, m, "sleeper")
	hibernatedRow(t, m, "next-sleeper")
	for _, name := range []string{"current", "ready-one", "ready-two", "ready-three", "ready-four"} {
		createSession(t, m, name, t.TempDir(), "")
	}
	// The awake handoffs rest at a prompt. Left as whatever their panes read,
	// they can come up errored, which falls back behind the sleepers.
	for i := range m.sessions {
		if name := m.sessions[i].Name; name == "current" || strings.HasPrefix(name, "ready-") {
			m.sessions[i].Status = status.Idle
		}
	}
	for i := range 15 {
		m.sessions = append(m.sessions, store.Session{
			ID: fmt.Sprintf("busy-%d", i), Tool: "claude", Status: status.Working,
		})
	}
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 24 << 30, MemPercent: 75}
	m.hibernateSweepDue("balanced", time.Now())
	if !m.hibernatePressure {
		t.Fatal("fixture must exceed the balanced live session estimate")
	}
	m.triage = true
	m.smartTriage = false
	m.rebuildRows()
	m.enterFocusOn(t, "current")

	// The sleeper sorts five handoffs down the rail, out of reach.
	if cmd := m.triageWarmCmd(); cmd != nil {
		t.Fatal("warming reached past the next handoffs for a sleeper")
	}
	// One awake handoff goes to work and leaves the queue, so the
	// sleeper is fourth. 75% is below the warm ceiling.
	for i := range m.sessions {
		if m.sessions[i].Name == "ready-one" {
			m.sessions[i].Status = status.Working
		}
	}
	m.rebuildRows()
	cmd := m.triageWarmCmd()
	if cmd == nil {
		t.Fatal("warming did not reach the sleeper among the next handoffs")
	}
	m.applyWarm(t, cmd)
	if got := focusedName(t, m); got != "current" {
		t.Fatalf("warming moved focus to %q", got)
	}
	if !m.tmux.Exists(sleeping.ID) {
		t.Fatal("the sleeper was not relaunched ahead of handoff")
	}
	if still, err := m.store.IsHibernated(sleeping.ID); err != nil || still {
		t.Fatalf("the sleeper is still marked hibernated: %v, %v", still, err)
	}

	// Another handoff goes to work, bringing the next sleeper into reach.
	for i := range m.sessions {
		if m.sessions[i].Name == "ready-two" {
			m.sessions[i].Status = status.Working
		}
	}
	m.rebuildRows()
	m.snap.MemPercent = 90
	if cmd := m.triageWarmCmd(); cmd != nil {
		t.Fatal("warming started at the memory ceiling")
	}
	m.snap.MemPercent = 85
	if cmd := m.triageWarmCmd(); cmd == nil {
		t.Fatal("warming did not resume above balanced's threshold, where the sweep holds the handoffs")
	}
}

// Among the next handoffs, a sleeping row of low-priority work does not take
// a start from the raised work the operator is waiting on. It is warmed in its
// own turn, once nothing above it there is still asleep.
func TestTriageWarmsRaisedWorkBeforeALowSleeper(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	clone := hibernatedRow(t, m, "low-clone")
	raised := hibernatedRow(t, m, "release-fix")
	if err := m.store.SetPriority(clone.ID, priority.Low); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}
	if err := m.store.SetPriority(raised.ID, priority.High); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}
	for _, name := range []string{"current", "ready-one"} {
		createSession(t, m, name, t.TempDir(), "")
	}
	m.snap = sysstat.Snapshot{MemOK: true, MemTotal: 24 << 30, MemPercent: 70}
	loadStoredRows(t, m)
	m.triage = true
	m.rebuildRows()
	m.enterFocusOn(t, "current")

	m.applyWarm(t, m.triageWarmCmd())
	if !m.tmux.Exists(raised.ID) {
		t.Fatal("the raised session was not warmed")
	}
	if m.tmux.Exists(clone.ID) {
		t.Fatal("the low-priority clone was warmed while raised work was asleep")
	}

	// Nothing above it is still asleep, so the clone's turn comes.
	m.applyWarm(t, m.triageWarmCmd())
	if !m.tmux.Exists(clone.ID) {
		t.Fatal("the clone was not warmed once no raised work was left asleep")
	}
}

func TestTriagePrewarmPreservesTheNextHandoffAfterRefresh(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	first := hibernatedRow(t, m, "first-sleeper")
	second := hibernatedRow(t, m, "second-sleeper")
	createSession(t, m, "current", t.TempDir(), "")
	loadStoredRows(t, m)
	m.triage = true
	m.smartTriage = false
	m.rebuildRows()
	m.enterFocusOn(t, "current")

	m.applyWarm(t, m.triageWarmCmd())
	if !m.tmux.Exists(first.ID) || m.tmux.Exists(second.ID) {
		t.Fatal("prewarm should start only the first sleeper on the queue")
	}
	// The refreshed row reports the new status time from the relaunch.
	loadStoredRows(t, m)
	if got := focusedName(t, m); got != "current" {
		t.Fatalf("prewarm moved focus to %q", got)
	}
	current, _ := m.selected()
	m.leaveFocus()
	m.advanceTriageInScope(current.ID)
	if got := focusedName(t, m); m.mode != modeFocus || got != first.Name {
		t.Fatalf("triage handed over %q in mode %v, want %q focused", got, m.mode, first.Name)
	}
}

// While triage is on, the sweep leaves up the drain's next handoffs: the
// window the warm pass fills, walked from the session in front of the
// operator, so it moves on as they do. Outside triage it holds nothing.
func TestHibernateSweepHoldsTheNextTriageHandoffs(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleepers := triageWarmFleet(t, m, "first", "second", "third", "fourth", "fifth", "sixth")
	ids := func(sessions []store.Session) []string {
		out := make([]string, len(sessions))
		for i, sess := range sessions {
			out[i] = sess.ID
		}
		return out
	}
	for range 2 * len(sleepers) {
		if cmd := m.triageWarmCmd(); cmd != nil {
			m.applyWarm(t, cmd)
		}
	}
	if got := liveCount(m, sleepers); got != triageWarmAhead {
		t.Fatalf("warmed %d sleepers, want the next %d handoffs", got, triageWarmAhead)
	}
	window := sleepers[:triageWarmAhead]
	if got, want := m.triageSweepHold(), ids(window); !slices.Equal(got, want) {
		t.Fatalf("the sweep holds %v, want the warmed handoffs %v", got, want)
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
	if got := focusedName(t, m); m.mode != modeFocus || got != sleepers[0].Name {
		t.Fatalf("triage handed over %q in mode %v, want %q focused", got, m.mode, sleepers[0].Name)
	}
	if got, want := m.triageSweepHold(), ids(sleepers[1:1+triageWarmAhead]); !slices.Equal(got, want) {
		t.Fatalf("after a step forward the sweep holds %v, want %v", got, want)
	}

	m.triage = false
	if hold := m.triageSweepHold(); hold != nil {
		t.Fatalf("the sweep holds %v outside triage", hold)
	}
}

// Attaching wakes it the same way.
func TestAttachingAHibernatedSessionWakesIt(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")

	_, wake := m.attachSelected()
	cmd := m.landRelaunchCmd(t, wake)

	if !m.tmux.Exists(sess.ID) || cmd == nil {
		t.Fatalf("attach did not wake and attach the hibernated session (cmd %v); err bar %q", cmd != nil, m.errBar.text)
	}
}

// A row that really died is not woken by focus: it still gets the hint.
func TestFocusingADeadSessionStillGetsTheHint(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "gone", t.TempDir(), "")
	sess := m.sessionRows()[0]
	if err := m.tmux.Kill(sess.ID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	// The poll that sees the pane gone. Before it, focus trusts the scan that
	// saw the pane up (TestFocusOnAPaneThatDiedUnseenEndsAtTheNextPoll).
	m.applyCmd(t, nil)

	m.focusSelected()

	if m.tmux.Exists(sess.ID) {
		t.Fatal("focus revived a session hibernate never stopped")
	}
	if m.errBar.text != m.deadSessionHint() {
		t.Fatalf("err bar = %q, want the dead-row hint", m.errBar.text)
	}
}

// The board draws a hibernated row as hibernating, never dead, and triage
// ranks it below everything that could use the operator. A dead row beside
// it keeps its dead mark.
func TestAHibernatedRowShowsHibernatingAndTriageDemotesIt(t *testing.T) {
	m := &Model{hibernated: []string{"sleep001"}}
	sleeping := store.Session{ID: "sleep001", Status: status.Dead}
	gone := store.Session{ID: "gone0001", Status: status.Dead}

	if got := m.shownStatus(sleeping); got != status.Hibernating {
		t.Fatalf("shownStatus = %s, want hibernating", got)
	}
	if got := m.shownStatus(gone); got != status.Dead {
		t.Fatalf("shownStatus of a dead row = %s, want dead", got)
	}
	if statusGlyph(status.Hibernating) == statusGlyph(status.Dead) {
		t.Fatal("a hibernated row wears the dead mark")
	}
	if got := m.triageStateOf(sleeping); got != status.Hibernating {
		t.Fatalf("triage state = %s, want hibernating", got)
	}
	if requiresInput(m.triageStateOf(sleeping)) {
		t.Fatal("a hibernated row counts as needing the operator")
	}
	if triageRank(status.Hibernating) <= triageRank(status.Starting) {
		t.Fatal("triage ranks a hibernated row above a starting one")
	}
}

// Wake-all brings back every hibernated row in view, one turn in the
// relaunch queue each, ignores a second press while its run is going, and
// leaves a row that really died for revive.
func TestWakeAllWakesEveryHibernatedSessionAndNoDeadOne(t *testing.T) {
	m := buildModel(t)
	byName := map[string]store.Session{}
	for _, name := range []string{"gone", "sleeper-one", "sleeper-two"} {
		createSession(t, m, name, t.TempDir(), "")
	}
	for _, sess := range m.sessionRows() {
		byName[sess.Name] = sess
		if err := m.tmux.Kill(sess.ID); err != nil {
			t.Fatalf("kill: %v", err)
		}
		if err := m.store.UpdateStatus(sess.ID, status.Dead); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
	}
	dead, first, second := byName["gone"], byName["sleeper-one"], byName["sleeper-two"]
	m.hibernated = []string{first.ID, second.ID}
	if err := m.store.AddHibernated(m.hibernated); err != nil {
		t.Fatalf("AddHibernated: %v", err)
	}
	for i := range m.sessions {
		m.sessions[i].Status = status.Dead
	}
	m.rebuildRows()

	if !m.applies(keymap.ContextList, keymap.WakeAll, treeRow{}) {
		t.Fatal("wake-all does not apply with hibernated rows listed")
	}
	_, cmd := m.runListAction(keymap.WakeAll, tea.KeyPressMsg{})
	if cmd == nil || m.bulk == nil {
		t.Fatalf("wake-all started no paced run; err bar %q", m.errBar.text)
	}
	if _, again := m.runListAction(keymap.WakeAll, tea.KeyPressMsg{}); again != nil {
		t.Fatal("a second press started another wake-all run")
	}
	if line := m.bulkLine(); !strings.Contains(line, "already queued") || m.bulk.total != 2 {
		t.Fatalf("status on a second press = %q with %d in the run, want both already queued", line, m.bulk.total)
	}
	m.drainBulk(t, cmd)

	for _, sess := range []store.Session{first, second} {
		if !m.tmux.Exists(sess.ID) {
			t.Fatalf("wake-all did not wake %s; err bar %q", sess.Name, m.errBar.text)
		}
		if still, _ := m.store.IsHibernated(sess.ID); still {
			t.Fatalf("%s is still marked hibernated", sess.Name)
		}
	}
	if m.tmux.Exists(dead.ID) {
		t.Fatal("wake-all revived a session hibernate never stopped")
	}
	if len(m.hibernated) != 0 {
		t.Fatalf("m.hibernated = %v, want empty", m.hibernated)
	}
	if m.applies(keymap.ContextList, keymap.WakeAll, treeRow{}) {
		t.Fatal("wake-all still applies with nothing hibernated")
	}
}
