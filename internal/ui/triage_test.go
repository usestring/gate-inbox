package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

func triageRail(m *Model) string {
	return ansi.Strip(railLinesText(m.railLines(44, m.listBodyHeight())))
}

// seedTriageFleet lays out a fleet whose triage order is nothing like its
// group order: the longest-blocked session is in one group, a second
// waiting session is folded away inside another, and the rest cover every
// remaining tier.
func seedTriageFleet(t *testing.T, m *Model) {
	t.Helper()
	base := time.Date(2026, 8, 24, 9, 0, 0, 0, time.UTC)
	for _, seed := range []struct {
		sess    store.Session
		blocked time.Duration
	}{
		{store.Session{ID: "s1", Name: "old-block", Group: "alpha", Status: status.Waiting}, 0},
		{store.Session{ID: "s2", Name: "grinder", Group: "alpha", Status: status.Working}, 7 * time.Minute},
		{store.Session{ID: "s3", Name: "new-block", Group: "beta", Status: status.Waiting}, 2 * time.Minute},
		{store.Session{ID: "s4", Name: "crashed", Group: "beta", Status: status.Errored}, time.Minute},
		{store.Session{ID: "s5", Name: "reviewme", Status: status.Finished}, 3 * time.Minute},
		{store.Session{ID: "s6", Name: "napping", Status: status.Idle}, 4 * time.Minute},
		{store.Session{ID: "s7", Name: "gone", Status: status.Dead}, 5 * time.Minute},
		{store.Session{ID: "s8", Name: "booting", Status: status.Starting}, 6 * time.Minute},
	} {
		sess := seed.sess
		sess.Tool = "claude"
		sess.Cwd = "/tmp"
		sess.CreatedAt = base
		sess.LastStatusAt = base.Add(seed.blocked)
		if err := m.store.CreateSession(sess); err != nil {
			t.Fatalf("create session %q: %v", sess.ID, err)
		}
	}
	loadStoredRows(t, m)
}

func TestTriageRailOrdersByUrgencyThenOldest(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	seedTriageFleet(t, m)
	m.collapsed["beta"] = true
	m.rebuildRows()

	if got := triageRail(m); strings.Contains(got, "new-block") {
		t.Fatalf("a folded group should hide new-block in normal mode:\n%s", got)
	}

	updated, cmd := m.handleKey(key("ctrl+i"))
	m = updated.(*Model)
	if cmd != nil {
		m.applyCmd(t, cmd)
	}
	if !m.triage {
		t.Fatal("i did not turn triage on")
	}

	want := []string{"old-block", "new-block", "reviewme", "napping", "grinder", "booting", "crashed", "gone"}
	if got := sessionNames(m); !slices.Equal(got, want) {
		t.Fatalf("triage order = %v want %v", got, want)
	}

	rail := triageRail(m)
	if !strings.Contains(rail, "TRIAGE") {
		t.Fatalf("triage mode is invisible in the rail:\n%s", rail)
	}
	at := make([]int, len(want))
	for i, name := range want {
		if at[i] = strings.Index(rail, name); at[i] < 0 {
			t.Fatalf("%q missing from the rail:\n%s", name, rail)
		}
	}
	if !slices.IsSorted(at) {
		t.Fatalf("rendered rail is not in triage order (%v):\n%s", at, rail)
	}
	for _, row := range m.rows {
		if row.isGroup {
			t.Fatalf("triage should flatten the groups away:\n%s", rail)
		}
	}
}

func TestTriageTiebreakIsOldestBlockedFirst(t *testing.T) {
	m := buildModel(t)
	seedTriageFleet(t, m)
	m.triage = true
	m.rebuildRows()
	first := sessionNames(m)[0]

	// Only the time in the state differs, so a lost tiebreak shows up as the
	// newer of the two waiting sessions being handed over first.
	if err := m.store.UpdateStatus("s1", status.Working); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	loadStoredRows(t, m)
	if got := sessionNames(m)[0]; got == first {
		t.Fatalf("head of the queue = %q even after it stopped waiting", got)
	} else if got != "new-block" {
		t.Fatalf("head of the queue = %q want new-block", got)
	}
}

func TestTriageReorderKeyRefusesAndSaysWhy(t *testing.T) {
	m := buildModel(t)
	seedTriageFleet(t, m)
	m.triage = true
	m.rebuildRows()
	before := sessionNames(m)

	m.selectSessionRow(t, "crashed")
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	m = updated.(*Model)
	if !strings.Contains(m.errBar.text, "press "+m.cap(keymap.ContextList, keymap.Triage)+" to leave triage") {
		t.Fatalf("reorder in triage said %q", m.errBar.text)
	}
	if got := sessionNames(m); !slices.Equal(got, before) {
		t.Fatalf("reorder moved a row in triage: %v", got)
	}
}

func TestTriagePersistsAcrossToggles(t *testing.T) {
	m := buildModel(t)
	seedTriageFleet(t, m)
	// The toggle queues the write and batches the head's entry with the
	// preview it leaves scheduled; the flush waits for the write to land.
	runStoreCmd(t, m.toggleTriage())
	m.store.FlushWrites()
	if !storedTriage(m.store) {
		t.Fatal("triage was not persisted on")
	}
	runStoreCmd(t, m.toggleTriage())
	m.store.FlushWrites()
	if storedTriage(m.store) {
		t.Fatal("triage was not persisted off")
	}
}

func TestRequiresInputIsTheAttentionFilter(t *testing.T) {
	for _, st := range []string{
		status.Waiting, status.Errored, status.Finished, status.Delegating,
		status.Idle, status.Working, status.Starting, status.Dead,
	} {
		if requiresInput(st) != statusFilterAttention.matches(st) {
			t.Fatalf("requiresInput(%q) and the attention filter disagree", st)
		}
	}
}

// liveTriageFleet spawns real panes, since focusing one drives tmux, and
// stamps each with the status the queue should read.
func liveTriageFleet(t *testing.T, m *Model, statuses map[string]string) {
	t.Helper()
	dir := t.TempDir()
	names := make([]string, 0, len(statuses))
	for name := range statuses {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		createSession(t, m, name, dir, "")
	}
	for _, sess := range m.sessions {
		if st, ok := statuses[sess.Name]; ok {
			if err := m.store.UpdateStatus(sess.ID, st); err != nil {
				t.Fatalf("UpdateStatus %q: %v", sess.Name, err)
			}
		}
	}
	loadStoredRows(t, m)
}

func ctrlQ() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 'q', Mod: tea.ModCtrl} }

// handOver is ctrl+., the key that hands a focused session over to the next
// one that needs a person. ctrl+q is the way out of a queue, not a step
// through it, so a walk that is meant to move on presses this.
func handOver() tea.KeyPressMsg { return tea.KeyPressMsg{Code: '.', Mod: tea.ModCtrl} }

func ctrlBackslash() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl}
}

func focusedName(t *testing.T, m *Model) string {
	t.Helper()
	sess, ok := m.selected()
	if !ok {
		t.Fatal("nothing is selected")
	}
	return sess.Name
}

func (m *Model) enterFocusOn(t *testing.T, name string) {
	t.Helper()
	m.selectSessionRow(t, name)
	if _, cmd := m.focusSelected(); cmd == nil && m.mode != modeFocus {
		t.Fatalf("focusing %q failed: %s", name, m.errBar.text)
	}
	if m.mode != modeFocus {
		t.Fatalf("focusing %q left mode %v: %s", name, m.mode, m.errBar.text)
	}
}

// A board that comes up with triage already on enters the head of its queue
// on the first poll, the way turning triage on does, rather than waiting on
// the list for an enter press.
func TestTriageStartupEntersTheHeadOfTheQueue(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"next": status.Waiting,
	})
	m.triage = true
	m.triageStartupEnter = true
	m.rebuildRows()

	updated, _ := m.Update(refreshMsg{sessions: m.sessions, listedAt: time.Now()})
	m = updated.(*Model)
	if m.mode != modeFocus {
		t.Fatalf("a board restored in triage opened in mode %v: %s", m.mode, m.errBar.text)
	}
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("a board restored in triage opened on %q, want the head of the queue", got)
	}
	if m.triageStartupEnter {
		t.Fatal("the startup entry did not stand down after entering")
	}
}

func TestTriageStartupEntryFollowsTheStoredMode(t *testing.T) {
	m := buildModel(t)
	if m.triageStartupEnter {
		t.Fatal("a board with triage disabled armed the startup entry")
	}
	for _, setting := range []string{"", "on", "off"} {
		if err := m.store.SetSetting(triageSetting, setting); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		restored := New(m.cfg, m.store, m.tmux, m.engine, m.hooks, "dev")
		want := setting != "off"
		if restored.triage != want || restored.triageStartupEnter != want {
			t.Fatalf("stored mode %q: triage=%v, startup entry=%v; want %v", setting, restored.triage, restored.triageStartupEnter, want)
		}
	}
}

func TestTriageAutoAdvanceWalksTheQueue(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
		"done":  status.Finished,
		"busy":  status.Working,
	})
	m.triage = true
	m.rebuildRows()
	// The errored row falls back under the working one, and the drain, which
	// never enters the working row, still hands it over.
	if got, want := sessionNames(m), []string{"ask", "done", "busy", "broke"}; !slices.Equal(got, want) {
		t.Fatalf("queue = %v want %v", got, want)
	}

	// Starting from the middle still offers the unanswered question first.
	m.enterFocusOn(t, "done")
	for _, want := range []string{"ask", "broke"} {
		updated, _ := m.handleFocusKey(handOver())
		m = updated.(*Model)
		if m.mode != modeFocus {
			t.Fatalf("ctrl+. dropped out of the queue before %q: %s", want, m.errBar.text)
		}
		if got := focusedName(t, m); got != want {
			t.Fatalf("ctrl+. landed on %q want %q", got, want)
		}
	}
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeFocus || focusedName(t, m) != "done" {
		t.Fatalf("the skipped finish did not return: mode %v", m.mode)
	}
}

func TestTriageAutoAdvanceSkipsTheSessionJustLeft(t *testing.T) {
	m := buildModel(t)
	adoptForeignPane(t, m, "ask", "ask", status.Waiting)
	adoptForeignPane(t, m, "busy", "busy", status.Working)
	m.triage = true
	loadStoredRows(t, m)
	m.statusesAsOf = m.now()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf("skipping the unanswered question left mode %v, want the list", m.mode)
	}
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf("the cursor moved off the unanswered question to %q", got)
	}
}

func TestTriageAutoAdvanceStopsWhenTheQueueDrains(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
		"busy":  status.Working,
	})
	m.triage = true
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if got := focusedName(t, m); got != "broke" || m.mode != modeFocus {
		t.Fatalf("first hop landed on %q in mode %v", got, m.mode)
	}
	// broke is answered and both agents are back at work, so nothing but
	// working sessions is left and the queue has to let go rather than
	// offer one.
	if err := m.store.UpdateStatus(m.rows[m.cursor].sess.ID, status.Working); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	for i := range m.sessions {
		if m.sessions[i].Name == "broke" {
			m.sessions[i].Status = status.Working
		}
		if m.sessions[i].Name == "ask" {
			m.sessions[i].Status = status.Working
		}
	}
	m.rebuildRows()
	m.statusesAsOf = m.now()

	updated, _ = m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeCleared || m.form.focus != fieldPrompt || !m.form.prompt.input.Focused() {
		t.Fatalf("a drained queue left mode %v, want the focused inbox-cleared pane", m.mode)
	}
}

// A drain that has answered everything carries on into the idle sessions:
// nothing is waiting, but a session with nothing running is one the operator
// can give work to, and the walk is the same gesture. Each idle hop mutes
// the session it leaves, so the idle pass drains too.
func TestTriageDrainCarriesOnIntoIdleSessions(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"calm": status.Idle,
		"rest": status.Idle,
		"busy": status.Working,
	})
	m.triage = true
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	for _, want := range []string{"calm", "rest"} {
		updated, _ := m.handleFocusKey(handOver())
		m = updated.(*Model)
		if m.mode != modeFocus {
			t.Fatalf("ctrl+. dropped out of the queue before %q: %s", want, m.errBar.text)
		}
		if got := focusedName(t, m); got != want {
			t.Fatalf("ctrl+. landed on %q want %q", got, want)
		}
	}
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeFocus || focusedName(t, m) != "ask" {
		t.Fatalf("the skipped question did not return after the idle pass: mode %v", m.mode)
	}
}

// An idle session is never handed over while a waiting session is
// still unanswered, whatever order the ring puts them in around the session
// just left.
func TestTriageIdleWaitsBehindWaitingSessions(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
		"calm":  status.Idle,
	})
	m.triage = true
	m.rebuildRows()
	if got, want := sessionNames(m), []string{"ask", "calm", "broke"}; !slices.Equal(got, want) {
		t.Fatalf("queue = %v want %v", got, want)
	}

	// From calm the ring reaches broke before it wraps to ask; ask has to
	// come first regardless.
	m.enterFocusOn(t, "calm")
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if got := focusedName(t, m); got != "ask" || m.mode != modeFocus {
		t.Fatalf("ctrl+. landed on %q in mode %v want ask", got, m.mode)
	}
	updated, _ = m.handleFocusKey(handOver())
	m = updated.(*Model)
	if got := focusedName(t, m); got != "broke" || m.mode != modeFocus {
		t.Fatalf("with the waiting and idle sessions answered ctrl+. landed on %q in mode %v want broke", got, m.mode)
	}
}

// Turning triage on over a queue with nothing waiting opens the head of the
// idle pass rather than leaving the operator on the list.
func TestTriageHeadFallsBackToIdle(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"calm": status.Idle,
		"busy": status.Working,
	})
	m.applyIfAny(t, m.toggleTriage())
	if m.mode != modeFocus {
		t.Fatalf("triage opened in mode %v with an idle session on its queue: %s", m.mode, m.errBar.text)
	}
	if got := focusedName(t, m); got != "calm" {
		t.Fatalf("head landed on %q want calm", got)
	}
}

func TestTriageCtrlBackslashLeavesWithoutAdvancing(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.triage = true
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(ctrlBackslash())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf(`ctrl+\ advanced into %q`, focusedName(t, m))
	}
	if got := focusedName(t, m); got != "ask" {
		t.Fatalf(`ctrl+\ moved the cursor to %q`, got)
	}
}

func TestTriageAutoAdvanceSurvivesTheFocusedSessionVanishing(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.triage = true
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	// The row goes while the pane is focused, the way a kill, an archive or
	// a filter takes it. The session left behind then has no place in the
	// queue to advance from, and the rest of the queue still has to be
	// handed over rather than the advance stranding on a missing anchor.
	gone := m.rows[m.cursor].sess.ID
	m.sessions = slices.DeleteFunc(m.sessions, func(sess store.Session) bool { return sess.ID == gone })
	m.rebuildRows()

	m.advanceTriage(gone)
	if m.mode != modeFocus || focusedName(t, m) != "broke" {
		t.Fatalf("advance after a vanished session ended in mode %v on %q", m.mode, focusedName(t, m))
	}
}

func TestNormalModeOrderAndCtrlQUnchanged(t *testing.T) {
	m := buildModel(t)
	seedTriageFleet(t, m)
	if m.triage {
		t.Fatal("triage should respect the stored opt-out")
	}
	// The store's own order: root first, then each group's sessions in the
	// order they were made, untouched by status.
	want := []string{"reviewme", "napping", "gone", "booting", "old-block", "grinder", "new-block", "crashed"}
	if got := sessionNames(m); !slices.Equal(got, want) {
		t.Fatalf("normal order = %v want %v", got, want)
	}
	if rail := triageRail(m); !strings.Contains(rail, "alpha") || strings.Contains(rail, "TRIAGE") {
		t.Fatalf("normal mode rail lost its groups or claimed triage:\n%s", rail)
	}

	live := buildModel(t)
	liveTriageFleet(t, live, map[string]string{"ask": status.Waiting, "broke": status.Errored})
	live.enterFocusOn(t, "ask")
	updated, _ := live.handleFocusKey(ctrlQ())
	live = updated.(*Model)
	if live.mode != modeList {
		t.Fatalf("ctrl+q outside triage advanced into %q", focusedName(t, live))
	}
	if got := focusedName(t, live); got != "ask" {
		t.Fatalf("ctrl+q outside triage moved the cursor to %q", got)
	}
}

// A session with an answer in flight is one the drain has just dealt with:
// its row still reads waiting, finished or idle, because the answer only
// counts once the agent is seen to have taken it. The walk keeps going past
// it the way it walks past a muted row -- through the finished and idle
// rows as well as the waiting ones -- instead of handing back the session
// the operator just answered.
func TestTriageWalkKeepsGoingPastSessionsWithSubmissionsInFlight(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"done": status.Finished,
		"calm": status.Idle,
	})
	m.triage = true
	m.rebuildRows()
	if got, want := sessionNames(m), []string{"ask", "done", "calm"}; !slices.Equal(got, want) {
		t.Fatalf("queue = %v want %v", got, want)
	}
	next := func(leftID string) (string, bool) {
		t.Helper()
		i, ok := m.nextTriageInput(leftID, map[string]bool{})
		if !ok {
			return "", false
		}
		return m.rows[i].sess.Name, true
	}

	// No submissions: from ask the walk hands over done (finished).
	if got, ok := next(sessionID(t, m, "ask")); !ok || got != "done" {
		t.Fatalf("walk from ask = %q, %v, want done", got, ok)
	}

	// A submission in flight on done: the walk keeps going past the
	// finished row to calm, rather than handing back the session just
	// answered.
	m.landings = map[string]*pendingLanding{sessionID(t, m, "done"): {}}
	if got, ok := next(sessionID(t, m, "ask")); !ok || got != "calm" {
		t.Fatalf("walk past a submitted finished row = %q, %v, want calm", got, ok)
	}

	// Submissions on done and calm: nothing walkable is left past ask.
	m.landings[sessionID(t, m, "calm")] = &pendingLanding{}
	if got, ok := next(sessionID(t, m, "ask")); ok {
		t.Fatalf("walk past submitted finished and idle rows = %q, want the drain to end", got)
	}

	// The waiting row is no exception: a submission on ask means a walk
	// from the head keeps going past it to done.
	m.landings = map[string]*pendingLanding{sessionID(t, m, "ask"): {}}
	if got, ok := next(""); !ok || got != "done" {
		t.Fatalf("walk past a submitted waiting row = %q, %v, want done", got, ok)
	}
}

// An answer seen landing is still not news the board has polled: the row
// reads the state it was answered in until a poll listed after the landing
// reports the turn the answer started. The walk keeps going past it until
// then, so an answer sent from the list to one row that lands while the
// operator works another is not handed straight back to them.
func TestTriageWalkKeepsGoingPastLandedAnswerUntilNextPoll(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"done": status.Finished,
		"calm": status.Idle,
	})
	m.triage = true
	m.rebuildRows()
	next := func(leftID string) string {
		t.Helper()
		i, ok := m.nextTriageInput(leftID, map[string]bool{})
		if !ok {
			return ""
		}
		return m.rows[i].sess.Name
	}
	doneID := sessionID(t, m, "done")
	done, _ := m.sessionByID(doneID)
	m.landings = map[string]*pendingLanding{doneID: {gen: 1, probe: &landingProbe{}, sess: done}}
	m.applyLandingCheck(landingCheckMsg{id: doneID, gen: 1, verdict: landingSeen})
	if _, pending := m.landings[doneID]; pending {
		t.Fatal("landing still pending after it was seen")
	}
	if got := next(sessionID(t, m, "ask")); got != "calm" {
		t.Fatalf("walk past a landed, unpolled row = %q, want calm", got)
	}

	landedAt := m.settling[doneID].at
	m.settleLandings(landedAt.Add(time.Millisecond), map[string]bool{doneID: true})
	if got := next(sessionID(t, m, "ask")); got != "calm" {
		t.Fatalf("walk after a poll that could not capture the landed row = %q, want calm", got)
	}

	// A pass listed before the landing but delivered after a newer one
	// captured the row as it stood before the answer.
	m.settleLandings(landedAt.Add(-time.Millisecond), nil)
	if got := next(sessionID(t, m, "ask")); got != "calm" {
		t.Fatalf("walk after an older pass delivered late = %q, want calm", got)
	}

	// A pass past the landing that still reads the finish just answered has
	// not seen the agent take it: the hooks report the new turn a beat
	// later, and handing the row over now puts the operator in a session
	// that is already at work.
	m.settleLandings(landedAt.Add(2*time.Millisecond), nil)
	if got := next(sessionID(t, m, "ask")); got != "calm" {
		t.Fatalf("walk after a poll still reading the answered finish = %q, want calm", got)
	}

	// The turn the answer started has finished: that finish is news.
	setSessionState(t, m, doneID, status.Finished, landedAt.Add(time.Second))
	m.settleLandings(landedAt.Add(2*time.Second), nil)
	if got := next(sessionID(t, m, "ask")); got != "done" {
		t.Fatalf("walk after a poll past the new finish = %q, want done", got)
	}
}

// A landed answer the board never sees start a turn does not hide the row
// for the rest of the drain: past settleHold, whatever the board reads is
// the session's own.
func TestTriageLandedAnswerSettlesAfterTheHold(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"done": status.Finished,
	})
	m.triage = true
	m.rebuildRows()
	doneID := sessionID(t, m, "done")
	done, _ := m.sessionByID(doneID)
	m.noteSettling(done, time.Now())
	landedAt := m.settling[doneID].at

	m.settleLandings(landedAt.Add(settleHold-time.Millisecond), nil)
	if _, held := m.settling[doneID]; !held {
		t.Fatal("the mark lapsed inside the hold with the answered finish still showing")
	}
	m.settleLandings(landedAt.Add(settleHold), nil)
	if _, held := m.settling[doneID]; held {
		t.Fatal("the mark outlived the hold")
	}
}

// setSessionState puts the board's row for id in st since at, as a poll
// reading it would.
func setSessionState(t *testing.T, m *Model, id, st string, at time.Time) {
	t.Helper()
	for i := range m.sessions {
		if m.sessions[i].ID == id {
			m.sessions[i].Status, m.sessions[i].LastStatusAt = st, at
			m.rebuildRows()
			return
		}
	}
	t.Fatalf("session %s is not on the board", id)
}

// Sessions tied on status and priority queue by the deadlines extensions
// set, earliest first, ahead of sessions with none; and the order follows
// the deadlines as each pass brings them, not only when a status changes.
func TestTriageTieBreaksOnQueueDeadlines(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	seedTriageFleet(t, m)
	m.triage = true
	m.rebuildRows()
	if got := sessionNames(m)[0]; got != "old-block" {
		t.Fatalf("baseline head = %q, want the oldest waiting session", got)
	}
	now := time.Now()
	pass := func(deadlines map[string]time.Time) {
		t.Helper()
		sessions, err := m.store.ListSessions(true)
		if err != nil {
			t.Fatal(err)
		}
		m.Update(refreshMsg{sessions: sessions, listedAt: time.Now(), queueDeadlines: deadlines})
	}
	pass(map[string]time.Time{"s1": now.Add(4 * time.Minute), "s3": now.Add(2 * time.Minute)})
	if got := sessionNames(m)[:2]; got[0] != "new-block" || got[1] != "old-block" {
		t.Fatalf("order = %v, want the earlier deadline first", got)
	}
	pass(map[string]time.Time{"s1": now.Add(4 * time.Minute), "s3": now.Add(9 * time.Minute)})
	if got := sessionNames(m)[0]; got != "old-block" {
		t.Fatalf("head = %q after new-block's deadline moved out", got)
	}
	pass(map[string]time.Time{"s3": now.Add(9 * time.Minute)})
	if got := sessionNames(m)[0]; got != "new-block" {
		t.Fatalf("head = %q, want the only session with a deadline", got)
	}
	pass(map[string]time.Time{"s3": now.Add(-time.Second)})
	if got := sessionNames(m)[0]; got != "old-block" {
		t.Fatalf("head = %q once new-block's deadline passed", got)
	}
	// A deadline never crosses a status tier.
	pass(map[string]time.Time{"s5": now.Add(10 * time.Second)})
	if got := sessionNames(m)[:2]; got[0] == "reviewme" || got[1] == "reviewme" {
		t.Fatalf("a deadline crossed a status tier: %v", got)
	}
	// With no extension setting any, the order is the plain one.
	pass(nil)
	if got := sessionNames(m)[0]; got != "old-block" {
		t.Fatalf("head = %q with no deadlines", got)
	}
}

func TestTriageDrainHandsOverIdleBeforeErrored(t *testing.T) {
	m := buildModel(t)
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"done":  status.Finished,
		"rest":  status.Idle,
		"broke": status.Errored,
	})
	m.triage = true
	m.rebuildRows()
	m.enterFocusOn(t, "ask")
	for _, want := range []string{"done", "rest", "broke"} {
		updated, _ := m.handleFocusKey(handOver())
		m = updated.(*Model)
		if got := focusedName(t, m); got != want || m.mode != modeFocus {
			t.Fatalf("ctrl+. landed on %q in mode %v want %q", got, m.mode, want)
		}
	}
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeFocus || focusedName(t, m) != "ask" {
		t.Fatalf("the skipped question did not return after the errored session: mode %v", m.mode)
	}
}
