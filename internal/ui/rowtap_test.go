package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/status"
)

// rowTapPhone is a phone-sized board of two live sessions with the cursor
// on the first, painted once.
func rowTapPhone(t *testing.T) *Model {
	t.Helper()
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{"alpha": status.Idle, "beta": status.Idle})
	m.rebuildRows()
	m.selectSessionRow(t, "alpha")
	m.width, m.height = phoneCols, phoneRows
	m.lastFrame = m.frame()
	return m
}

// On a phone the first tap on a row selects it and says the next tap opens
// it; the second tap opens it the way ↵ does.
func TestAPhoneRowOpensOnItsSecondTap(t *testing.T) {
	m := rowTapPhone(t)
	tapText(t, m, "beta")
	if got := focusedName(t, m); got != "beta" {
		t.Fatalf("the first tap selected %q, want beta", got)
	}
	if m.mode != modeList {
		t.Fatalf("the first tap left the list for mode %v", m.mode)
	}
	if line := railRowLine(t, ansi.Strip(m.lastFrame), "beta"); !strings.Contains(line, rowTapCue) {
		t.Fatalf("the armed row does not say a second tap opens it: %q", line)
	}
	tapText(t, m, "beta")
	if m.mode != modeFocus {
		t.Fatalf("the second tap left mode %v, want focus: %s", m.mode, m.errBar.text)
	}
}

// A tap on the row the keys already selected arms it rather than opening
// it at once: the operator may only have meant to look.
func TestATapOnTheKeySelectedRowOnlyArms(t *testing.T) {
	m := rowTapPhone(t)
	tapText(t, m, "alpha")
	if m.mode != modeList {
		t.Fatalf("one tap opened the row: mode %v", m.mode)
	}
	if !m.rowArmed(sessionNamed(t, m, "alpha").ID) {
		t.Fatal("the tap did not arm the row")
	}
}

// The arm lapses: a second tap after the window selects again rather than
// opening.
func TestARowArmLapses(t *testing.T) {
	m := rowTapPhone(t)
	tapText(t, m, "beta")
	m.rowArm.until = m.now().Add(-1)
	m.lastFrame = m.frame()
	if strings.Contains(ansi.Strip(m.lastFrame), rowTapCue) {
		t.Fatal("a lapsed arm still promises the open")
	}
	tapText(t, m, "beta")
	if m.mode != modeList {
		t.Fatalf("a tap after the window opened the row: mode %v", m.mode)
	}
}

// A desk keeps one click as a select, with no second-click open.
func TestADeskRowClickOnlySelects(t *testing.T) {
	m := rowTapPhone(t)
	m.width, m.height = 200, 50
	m.lastFrame = m.frame()
	tapText(t, m, "beta")
	tapText(t, m, "beta")
	if m.mode != modeList {
		t.Fatalf("two clicks on a desk opened the row: mode %v", m.mode)
	}
	if strings.Contains(ansi.Strip(m.lastFrame), rowTapCue) {
		t.Fatal("a desk row shows the phone's tap cue")
	}
}
