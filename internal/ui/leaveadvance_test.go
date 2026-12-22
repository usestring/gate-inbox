package ui

import (
	"slices"
	"testing"

	"github.com/usestring/gate-inbox/internal/status"
)

// The default is unchanged: with no queue armed and the setting untouched,
// ctrl+q returns to the board and stops there.
func TestLeavingReturnsToTheListByDefault(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf("ctrl+q carried on into %q with the setting at its default", focusedName(t, m))
	}
}

// With the setting on, the same key walks the queue without triage having
// been armed first -- which is the whole complaint: the walk existed and
// nothing said so.
func TestLeavingAdvancesWithTheSettingOnAndNoTriage(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
		"busy":  status.Working,
	})
	m.leaveMode = leaveToNext
	m.rebuildRows()
	if m.triage {
		t.Fatal("the fixture armed triage; this test is about the setting alone")
	}

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode != modeFocus {
		t.Fatalf("ctrl+q dropped to the list instead of advancing: %s", m.errBar.text)
	}
	if got := focusedName(t, m); got != "broke" {
		t.Fatalf("ctrl+q landed on %q, want the next session needing a person (broke)", got)
	}

	updated, _ = m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode != modeFocus || focusedName(t, m) != "ask" {
		t.Fatalf("the skipped question did not return: mode %v", m.mode)
	}
}

// A working session is not somebody's turn to take, so the walk must not
// hand one over even when it is the only row left.
func TestLeavingNeverAdvancesIntoAWorkingSession(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"busy": status.Working,
	})
	m.leaveMode = leaveToNext
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode == modeFocus {
		t.Fatalf("the walk entered %q, which is mid-turn", focusedName(t, m))
	}
}

// ctrl+\ is the way out whatever the setting says. Without this the setting
// would take away the only key that reliably returns to the board.
func TestTheSecondExitStillLeavesWithTheSettingOn(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.leaveMode = leaveToNext
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(ctrlBackslash())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf("ctrl+backslash advanced into %q instead of leaving", focusedName(t, m))
	}
}

// Triage is a queue armed on purpose and walks it whatever the setting says,
// so turning the setting off cannot break the drain. The walk is the hand-over
// key; leaving is ctrl+q, and inside a drain it stops there.
func TestTriageStillWalksWithTheSettingOff(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.triage, m.leaveMode = true, leaveToList
	m.smartTriage = false // the strict order; smart triage has triagesmart_test.go
	m.rebuildRows()
	if got, want := sessionNames(m), []string{"ask", "broke"}; !slices.Equal(got, want) {
		t.Fatalf("queue = %v want %v", got, want)
	}

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeFocus {
		t.Fatalf("triage stopped walking when the setting was off: %s", m.errBar.text)
	}
	if got := focusedName(t, m); got != "broke" {
		t.Errorf("triage landed on %q, want broke", got)
	}

	// And leaving is still leaving: the key pressed to get out returns to the
	// board and stops the drain rather than handing the queue on, so a queue
	// cannot walk the operator somewhere they did not ask to go.
	updated, _ = m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf("ctrl+q inside the drain ended in mode %v on %q, want the list", m.mode, focusedName(t, m))
	}
	if m.triageResume {
		t.Error("ctrl+q left the drain open (triageResume), but it was the request to end it")
	}
}

// The hand-over key is the walk. Out of triage with the setting at its default
// there is no queue to walk, so it is the exit ctrl+q is, and nothing moves.
func TestTheHandOverKeyLeavesWhenThereIsNoQueue(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	updated, _ := m.handleFocusKey(handOver())
	m = updated.(*Model)
	if m.mode != modeList {
		t.Fatalf("ctrl+. carried on into %q with no queue and no setting", focusedName(t, m))
	}
}

// An advance nothing announces reads as the manager losing your place, and
// the focused footer is the only surface left to announce it on.
func TestTheFocusedFooterNamesTheAdvance(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"ask": status.Waiting})
	m.rebuildRows()
	m.enterFocusOn(t, "ask")

	if hint := m.leaveAdvanceHint(); hint == "" {
		t.Fatal("the advance has no hint to put on the footer")
	}
	if m.advancesOnLeave() {
		t.Fatal("the default advertises an advance it does not do")
	}
	m.leaveMode = leaveToNext
	if !m.advancesOnLeave() {
		t.Error("the setting did not turn the advance on")
	}
	// The hint stays one word whatever the scope or the setting says.
	m.triageScope = "team"
	if got := m.leaveAdvanceHint(); got != "skip to next" {
		t.Errorf("outside triage the hint reads %q; want skip to next", got)
	}
	m.triage = true
	if got := m.leaveAdvanceHint(); got != "skip to next" {
		t.Errorf("in triage the hint reads %q; want skip to next", got)
	}
}

// The choice survives the panel and the store, and an unknown stored value
// leaves ctrl+q doing what it has always done.
func TestLeaveModeRoundTripsAndFailsSafe(t *testing.T) {
	m := buildModel(t)
	m.openSettings()
	m.settings.field = settingsFieldLeave
	m.applyCmd(t, m.cycleSetting(1))
	if _, cmd := m.saveAndCloseSettings(); cmd != nil {
		m.applyCmd(t, cmd)
	}
	if m.leaveMode != leaveToNext {
		t.Fatalf("model leaveMode %q, want %q", m.leaveMode, leaveToNext)
	}
	if got := storedLeaveMode(m.store); got != leaveToNext {
		t.Fatalf("stored %q, want %q", got, leaveToNext)
	}

	if err := m.store.SetSetting(leaveSetting, "onwards"); err != nil {
		t.Fatal(err)
	}
	if got := storedLeaveMode(m.store); got != leaveToList {
		t.Errorf("an unknown stored value read as %q, want %q", got, leaveToList)
	}
}

// With the setting on and no drain armed, entering a session must not write
// its acknowledgement there and then: that write waits behind whichever poll
// pass owns the store's connection, and it sat between ctrl+q and the next
// pane. The acknowledgement is held and spent on the way out, as a drain's is.
func TestLeavingToNextHoldsTheAckUntilLeaving(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":   status.Waiting,
		"broke": status.Errored,
	})
	m.leaveMode = leaveToNext
	m.rebuildRows()

	m.enterFocusOn(t, "ask")
	sess, ok := m.selected()
	if !ok || sess.Name != "ask" {
		t.Fatal("not focused on ask")
	}
	if m.heldAckID != sess.ID {
		t.Fatalf("entering with the setting on held %q, want the acknowledgement held for %q", m.heldAckID, sess.ID)
	}
	updated, _ := m.handleFocusKey(ctrlQ())
	m = updated.(*Model)
	if m.mode != modeFocus || focusedName(t, m) != "broke" {
		t.Fatalf("ctrl+q did not walk on to broke: mode %v", m.mode)
	}
	if next, _ := m.selected(); m.heldAckID != next.ID {
		t.Fatalf("leaving left the hold on %q, want it moved to the session walked into", m.heldAckID)
	}
}
