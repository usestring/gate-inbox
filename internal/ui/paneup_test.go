package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/keyconfine"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tracetest"
)

// rowTheScanSawUp is a board session the latest poll scan, taken at at, saw
// with its pane up.
func rowTheScanSawUp(t *testing.T, at time.Time) (*Model, store.Session) {
	t.Helper()
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	createSession(t, m, "live", t.TempDir(), "")
	sess := m.sessionRows()[0]
	m.triageLiveness = triageLivenessFromScan(at, m.sessions, map[string]int{sess.ID: 1})
	return m, sess
}

// tmuxChecks counts the has-session forks in spans, the question a key that
// enters a row puts to tmux.
func tmuxChecks(spans []tracetest.Span) int {
	n := 0
	for _, span := range spans {
		if span.Name == "tmux.has-session" {
			n++
		}
	}
	return n
}

// A key that enters a row the latest scan saw up goes straight in. Asking tmux
// again would hold the board for as long as a busy server takes to answer.
func TestEnteringARowTheScanSawUpAsksTmuxNothing(t *testing.T) {
	for name, enters := range map[string]func(*Model) bool{
		"focus":  func(m *Model) bool { m.focusSelected(); return m.mode == modeFocus },
		"attach": func(m *Model) bool { _, cmd := m.attachSelected(); return cmd != nil },
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := rowTheScanSawUp(t, time.Now())
			read := tracetest.Capture(t)
			if !enters(m) {
				t.Fatalf("did not enter the live row; err bar %q", m.errBar.text)
			}
			if n := tmuxChecks(read()); n != 0 {
				t.Fatalf("asked tmux %d times about a pane the scan had just seen up", n)
			}
		})
	}
}

// The idle switch picks the row to hand over the same way, and checked each
// candidate it weighed with a fork of its own.
func TestTheIdleSwitchHandsOverOnTheScanAlone(t *testing.T) {
	t.Cleanup(keyconfine.UseForTests(keyconfine.Unconfined, nil))
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"reading": status.Working,
		"ask":     status.Waiting,
		"also":    status.Waiting,
	})
	m.rebuildRows()
	m.enterFocusOn(t, "reading")
	m.lastInteractionAt = time.Now().Add(-time.Hour)
	pids := map[string]int{}
	for _, sess := range m.sessions {
		pids[sess.ID] = 1
	}
	m.triageLiveness = triageLivenessFromScan(time.Now(), m.sessions, pids)

	read := tracetest.Capture(t)
	if cmd := m.handOverOnIdle(time.Now()); cmd == nil {
		t.Fatal("the idle switch did not hand over")
	}
	if name := focusedName(t, m); name == "reading" {
		t.Fatalf("the idle switch left focus on %q", name)
	}
	if n := tmuxChecks(read()); n != 0 {
		t.Fatalf("the idle switch asked tmux %d times about panes the scan had just seen up", n)
	}
}

// When the scan cannot vouch for the pane, tmux still answers: the scan is
// too old to trust, or the board has ended the row since it ran.
func TestEnteringARowTheScanCannotVouchForAsksTmux(t *testing.T) {
	t.Run("old scan", func(t *testing.T) {
		m, _ := rowTheScanSawUp(t, time.Now().Add(-time.Minute))
		read := tracetest.Capture(t)
		m.focusSelected()
		if m.mode != modeFocus {
			t.Fatalf("focus did not enter the live row; err bar %q", m.errBar.text)
		}
		if n := tmuxChecks(read()); n != 1 {
			t.Fatalf("asked tmux %d times, want once for a scan a minute old", n)
		}
	})
	// The list still holds the row as it was drawn before the kill.
	t.Run("ended since", func(t *testing.T) {
		m, sess := rowTheScanSawUp(t, time.Now())
		if err := m.killSession(sess); err != nil {
			t.Fatalf("kill: %v", err)
		}
		read := tracetest.Capture(t)
		m.focusSelected()
		if m.mode == modeFocus || m.errBar.text != m.deadSessionHint() {
			t.Fatalf("mode %v, err bar %q; want the dead-row hint", m.mode, m.errBar.text)
		}
		if n := tmuxChecks(read()); n != 1 {
			t.Fatalf("asked tmux %d times, want once for a row ended since the scan", n)
		}
	})
}

// A pane that died behind the board's back in the scan's few seconds is
// entered, and the poll that notices takes focus back off it.
func TestFocusOnAPaneThatDiedUnseenEndsAtTheNextPoll(t *testing.T) {
	m, sess := rowTheScanSawUp(t, time.Now())
	if err := m.tmux.Kill(sess.ID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	m.focusSelected()
	if m.mode != modeFocus {
		t.Fatalf("focus refused a row the scan had just seen up; err bar %q", m.errBar.text)
	}
	m.applyCmd(t, nil)
	if m.mode == modeFocus {
		t.Fatal("focus stayed on a pane the poll found gone")
	}
}
