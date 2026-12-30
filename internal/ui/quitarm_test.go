package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// quitPress presses ctrl+q on the list and reports whether the board quit.
func quitPress(t *testing.T, m *Model) bool {
	t.Helper()
	_, cmd := m.handleKey(key("ctrl+q"))
	if cmd == nil {
		return false
	}
	_, quit := cmd().(tea.QuitMsg)
	return quit
}

// On a phone the list's ctrl+q arms, says so, and quits on a second press
// inside the window. A doubled press, inside the bounce, does not count.
func TestAPhoneQuitArmsBeforeItQuits(t *testing.T) {
	now := time.Now()
	m := shotModel()
	m.clock = func() time.Time { return now }
	m.width, m.height = phoneCols, phoneRows

	if quitPress(t, m) {
		t.Fatal("the first ctrl+q on a phone quit the board")
	}
	if !strings.Contains(m.errBar.text, "again to quit") {
		t.Fatalf("the armed quit says nothing: %q", m.errBar.text)
	}
	now = now.Add(100 * time.Millisecond)
	if quitPress(t, m) {
		t.Fatal("a doubled ctrl+q inside the bounce quit the board")
	}
	now = now.Add(time.Second)
	if !quitPress(t, m) {
		t.Fatal("a second ctrl+q inside the window did not quit")
	}
}

// The arm ends with its window, and with any other key, which also takes its
// words off the bar.
func TestAPhoneQuitArmEnds(t *testing.T) {
	now := time.Now()
	m := shotModel()
	m.clock = func() time.Time { return now }
	m.width, m.height = phoneCols, phoneRows

	quitPress(t, m)
	now = now.Add(quitArmWindow + time.Second)
	if quitPress(t, m) {
		t.Fatal("a ctrl+q after the window quit the board")
	}

	now = now.Add(time.Second)
	m.handleKey(key("down"))
	if m.errBar.text != "" || !m.quitArmed.at.IsZero() {
		t.Fatalf("down kept the arm: %q", m.errBar.text)
	}
	now = now.Add(time.Second)
	if quitPress(t, m) {
		t.Fatal("ctrl+q after another key quit the board at once")
	}
}

// A desk quits on one press, as it always has.
func TestADeskQuitsOnOnePress(t *testing.T) {
	m := shotModel()
	m.width, m.height = 200, 50
	if !quitPress(t, m) {
		t.Fatal("ctrl+q on a desk did not quit")
	}
}
