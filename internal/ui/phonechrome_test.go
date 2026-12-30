package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The phone list starts on the screen's first row and its machine line needs
// no rules, so a 48x25 phone with the keyboard up keeps two more session rows
// than the desk's chrome would leave it.
func TestThePhoneListGivesItsChromeRowsBack(t *testing.T) {
	m := fleetModel(t, 30, 48, 25)
	rows := strings.Split(ansi.Strip(m.frame()), "\n")
	if len(rows) != 25 {
		t.Fatalf("the frame is %d rows, want 25", len(rows))
	}
	if strings.Trim(rows[0], "─ ") == "" {
		t.Errorf("the phone list still opens on a bare rule: %q", rows[0])
	}
	rules := 0
	for _, row := range rows {
		if strings.Trim(row, " ") != "" && strings.Trim(row, "─ ") == "" {
			rules++
		}
	}
	if rules != 1 {
		t.Errorf("the phone frame draws %d bare rules, want only the one over the footer:\n%s", rules, strings.Join(rows, "\n"))
	}
	machine := rows[len(rows)-1-m.footerRows()-1]
	if !strings.Contains(machine, "cpu") {
		t.Errorf("the machine line is not right over the footer's rule: %q", machine)
	}
	if got := m.listChromeRows(); got != 0 {
		t.Errorf("the phone list reserves %d chrome rows over itself", got)
	}

	m.mode = modeFocus
	if got := m.listChromeRows(); got != 1 {
		t.Errorf("focus lost the title rule over its pane: %d chrome rows", got)
	}
}

// A desk keeps its chrome as it was.
func TestTheDeskKeepsItsTopRule(t *testing.T) {
	m := fleetModel(t, 30, 120, 34)
	if got := m.listChromeRows(); got != 1 {
		t.Errorf("the desk list lost its top rule: %d chrome rows", got)
	}
	m = fleetModel(t, 30, 48, 25)
	m.layout = layoutDesktop
	if got := m.listChromeRows(); got != 1 {
		t.Errorf("a narrow desktop layout lost its top rule: %d chrome rows", got)
	}
}

// A phone frame never boxes the cursor in eighth blocks, at any height.
func TestThePhoneCursorIsABandAtEveryHeight(t *testing.T) {
	for _, height := range []int{25, 45} {
		m := fleetModel(t, 30, 48, height)
		if m.cursorBoxed() {
			t.Errorf("48x%d: the phone cursor is boxed", height)
		}
		if frame := ansi.Strip(m.frame()); strings.ContainsAny(frame, "▁▔▏▕") {
			t.Errorf("48x%d: the phone frame draws hairline blocks", height)
		}
	}
	if m := fleetModel(t, 30, 120, 45); !m.cursorBoxed() {
		t.Errorf("the desk cursor lost its box")
	}
}
