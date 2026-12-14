package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tracetest"
)

// landRelaunchCmd runs a key's relaunch command and feeds what it brings back
// through Update, as the runtime does. It returns the command the landing
// hands on: the focus or attach that follows the relaunch.
func (m *Model) landRelaunchCmd(t testing.TB, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	if cmd == nil {
		t.Fatalf("the key started no relaunch; status %q", m.errBar.text)
	}
	msg := cmd()
	if _, ok := msg.(relaunchedMsg); !ok {
		t.Fatalf("the key's command brought back %T, want a relaunch", msg)
	}
	updated, next := m.Update(msg)
	*m = *updated.(*Model)
	m.settleResize(t)
	return next
}

// reviveLanded presses revive on the selected row and lands its relaunch.
func (m *Model) reviveLanded(t testing.TB) {
	t.Helper()
	_, cmd := m.reviveSelected()
	m.landRelaunchCmd(t, cmd)
}

// tmuxLaunchSpans is the tmux work in spans other than asking whether a
// pane is up, which the key's decision still does.
func tmuxLaunchSpans(spans []tracetest.Span) []string {
	var launched []string
	for _, span := range spans {
		if strings.HasPrefix(span.Name, "tmux.") && span.Name != "tmux.has-session" {
			launched = append(launched, span.Name)
		}
	}
	return launched
}

// The revive key settles what to launch and hands the launch to a command.
// Nothing comes up on the event loop; the row is back once the command lands,
// with the status line the key used to leave.
func TestTheReviveKeyLaunchesOffTheEventLoop(t *testing.T) {
	m := buildModel(t)
	sess := deadRows(t, m, "", "phoenix")[0]
	m.selectSessionRow(t, "phoenix")

	read := tracetest.Capture(t)
	_, cmd := m.reviveSelected()
	if launched := tmuxLaunchSpans(read()); len(launched) > 0 {
		t.Fatalf("the revive key ran %v on the event loop", launched)
	}
	if cmd == nil {
		t.Fatalf("the revive key returned no command; status %q", m.errBar.text)
	}
	if m.tmux.Exists(sess.ID) {
		t.Fatal("the pane came up before the command ran")
	}

	m.landRelaunchCmd(t, cmd)
	if !m.tmux.Exists(sess.ID) {
		t.Fatalf("the landed revive left no pane; status %q", m.errBar.text)
	}
	if m.errBar.text != "" {
		t.Fatalf("status %q after a clean revive", m.errBar.text)
	}
	if got := sessionNamed(t, m, "phoenix").Status; got == status.Dead {
		t.Fatal("the revived row still reads dead once the relaunch landed")
	}
	if m.relaunching[sess.ID] {
		t.Fatal("the row is still held as coming back after its landing")
	}
}

// A second press while the first relaunch is still out starts nothing: two
// agents on one conversation is the thing revive refuses.
func TestASecondReviveWhileOneIsOutStartsNothing(t *testing.T) {
	m := buildModel(t)
	sess := deadRows(t, m, "", "phoenix")[0]
	m.selectSessionRow(t, "phoenix")

	_, first := m.reviveSelected()
	if first == nil {
		t.Fatalf("the first press started no relaunch; status %q", m.errBar.text)
	}
	if _, again := m.reviveSelected(); again != nil {
		t.Fatal("a second press started another relaunch while the first was out")
	}
	if !strings.Contains(m.errBar.text, "already coming back") {
		t.Fatalf("status %q, want the row named as already coming back", m.errBar.text)
	}
	m.landRelaunchCmd(t, first)
	if !m.tmux.Exists(sess.ID) {
		t.Fatalf("the first revive did not land; status %q", m.errBar.text)
	}
}

// A row the operator deleted or filed between the key and the launch is left
// as it now is. The command checks the store before it launches.
func TestARelaunchSkipsARowThatMovedOnMeanwhile(t *testing.T) {
	cases := []struct {
		name    string
		moveOn  func(t *testing.T, m *Model, id string)
		message string
	}{
		{
			name: "deleted",
			moveOn: func(t *testing.T, m *Model, id string) {
				if err := m.store.Delete(id); err != nil {
					t.Fatalf("Delete: %v", err)
				}
			},
			message: "no longer on the board",
		},
		{
			name: "archived",
			moveOn: func(t *testing.T, m *Model, id string) {
				if err := m.store.SetArchived(id, true); err != nil {
					t.Fatalf("SetArchived: %v", err)
				}
			},
			message: "filed or restored",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := buildModel(t)
			sess := deadRows(t, m, "", "phoenix")[0]
			m.selectSessionRow(t, "phoenix")
			_, cmd := m.reviveSelected()
			if cmd == nil {
				t.Fatalf("the key started no relaunch; status %q", m.errBar.text)
			}
			tc.moveOn(t, m, sess.ID)

			m.landRelaunchCmd(t, cmd)
			if m.tmux.Exists(sess.ID) {
				t.Fatal("the relaunch launched a row that had moved on")
			}
			if !strings.Contains(m.errBar.text, tc.message) {
				t.Fatalf("status %q, want it to say the row %s", m.errBar.text, tc.message)
			}
			if m.relaunching[sess.ID] {
				t.Fatal("a skipped relaunch left the row held as coming back")
			}
		})
	}
}

// A row write the loop queued while the store was busy lands before the
// relaunch reads the row: a row deleted that way is not brought back.
func TestARelaunchSeesTheWritesQueuedBeforeIt(t *testing.T) {
	m := buildModel(t)
	sess := deadRows(t, m, "", "phoenix")[0]
	m.selectSessionRow(t, "phoenix")
	_, cmd := m.reviveSelected()

	release, err := m.store.Hold(context.Background())
	if err != nil {
		t.Fatalf("Hold: %v", err)
	}
	if landed, err := m.store.Queue(0, func() error { return m.store.Delete(sess.ID) }); landed || err != nil {
		release()
		t.Fatalf("Queue(0) behind a held store = %v, %v; want not landed, no error", landed, err)
	}
	time.AfterFunc(20*time.Millisecond, release)

	m.landRelaunchCmd(t, cmd)
	if m.tmux.Exists(sess.ID) {
		t.Fatal("the relaunch brought back a row deleted before it ran")
	}
	if !strings.Contains(m.errBar.text, "no longer on the board") {
		t.Fatalf("status %q, want it to say the row is gone", m.errBar.text)
	}
}

// Entering a hibernated row wakes it off the event loop, and focus goes in
// when the woken pane is up.
func TestFocusingAHibernatedRowFocusesOnceTheWakeLands(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")

	read := tracetest.Capture(t)
	_, cmd := m.focusSelected()
	if launched := tmuxLaunchSpans(read()); len(launched) > 0 {
		t.Fatalf("entering a hibernated row ran %v on the event loop", launched)
	}
	if m.mode == modeFocus {
		t.Fatal("focus went in before the woken pane was up")
	}

	m.landRelaunchCmd(t, cmd)
	if m.mode != modeFocus {
		t.Fatalf("mode = %v once the wake landed, want focus on the woken pane", m.mode)
	}
	if got := focusedName(t, m); got != sess.Name {
		t.Fatalf("focused %q, want %q", got, sess.Name)
	}
}

// An operator who moved to another row while the wake was out stays where
// they went. The wake still lands; focus does not follow it.
func TestAWakeLandingAfterTheOperatorMovedOnLeavesThemThere(t *testing.T) {
	m := buildModel(t)
	sess := hibernatedRow(t, m, "sleeper")
	createSession(t, m, "elsewhere", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	m.selectSessionRow(t, "sleeper")

	_, cmd := m.focusSelected()
	m.selectSessionRow(t, "elsewhere")
	m.landRelaunchCmd(t, cmd)

	if !m.tmux.Exists(sess.ID) {
		t.Fatalf("the wake did not land; status %q", m.errBar.text)
	}
	if m.mode == modeFocus {
		t.Fatal("focus followed the wake onto a row the operator had left")
	}
	if got := focusedName(t, m); got != "elsewhere" {
		t.Fatalf("selection moved to %q, want it left on elsewhere", got)
	}
}

// A drain whose next handoff is asleep waits on its wake rather than walking
// past it, and hands it over once it is up.
func TestTheDrainWaitsOnAWakingHead(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	sleeper := hibernatedRow(t, m, "sleeper")
	createSession(t, m, "current", t.TempDir(), "")
	loadStoredRows(t, m)
	m.triage = true
	m.smartTriage = false
	m.rebuildRows()
	m.enterFocusOn(t, "current")

	current, _ := m.selected()
	for i := range m.sessions {
		if m.sessions[i].ID == current.ID {
			m.sessions[i].Status = status.Working
		}
	}
	m.leaveFocus()
	cmd := m.advanceTriageInScope(current.ID)
	if got := focusedName(t, m); got != sleeper.Name {
		t.Fatalf("the drain moved to %q, want it waiting on %q", got, sleeper.Name)
	}
	if !m.relaunching[sleeper.ID] {
		t.Fatal("the drain's head is not waking")
	}

	m.landRelaunchCmd(t, cmd)
	if got := focusedName(t, m); m.mode != modeFocus || got != sleeper.Name {
		t.Fatalf("the drain handed over %q in mode %v, want %q focused", got, m.mode, sleeper.Name)
	}
}
