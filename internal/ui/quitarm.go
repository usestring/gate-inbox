package ui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// A phone has one documented way out of a session, ctrl+q, and the same
// chord on the list quits the board. Two or three taps on a phone's extra
// keys make the chord, and a press that lands late or doubled is common, so
// a leave followed by one more press dropped the operator on a bare shell.
// On a phone the list's quit therefore arms first and quits on a second
// press inside a window. A desk keeps the one-press quit: its keyboard sends
// the chord once, and its operator is used to it.

// quitArmWindow is how long an armed quit waits for its second press.
const quitArmWindow = 3 * time.Second

// quitBounce is the gap a second press must clear to count. A doubled
// keypress from a phone keyboard arrives well inside it, and a person
// pressing again on purpose takes longer.
const quitBounce = 300 * time.Millisecond

// quitArm is a quit waiting for its second press: when the first came, and
// the status line it put on the bar, so dropping the arm takes off only its
// own words.
type quitArm struct {
	at   time.Time
	text string
}

// holdQuit reports whether a quit press should wait rather than quit. Off a
// phone it never does. On a phone the first press arms and says so; a press
// inside the window and past the bounce goes through; a bounce is swallowed
// and leaves the arm as it was.
func (m *Model) holdQuit() bool {
	if !m.phoneKeys() {
		return false
	}
	now := m.now()
	if armed := m.quitArmed; !armed.at.IsZero() && now.Sub(armed.at) < quitArmWindow {
		if now.Sub(armed.at) < quitBounce {
			return true
		}
		m.quitArmed = quitArm{}
		return false
	}
	text := m.cap(keymap.ContextList, keymap.Quit) + " again to quit the board · sessions keep running"
	m.errBar.text = text
	m.quitArmed = quitArm{at: now, text: text}
	return true
}

// dropQuitArm forgets an armed quit, and takes its words off the status bar
// if nothing has replaced them there.
func (m *Model) dropQuitArm() {
	if m.quitArmed.at.IsZero() {
		return
	}
	if m.errBar.text == m.quitArmed.text {
		m.errBar.text = ""
	}
	m.quitArmed = quitArm{}
}

// quitKey answers the list's quit key: quit at once, or arm on a phone.
func (m *Model) quitKey() (tea.Model, tea.Cmd) {
	if m.holdQuit() {
		return m, nil
	}
	return m, tea.Quit
}
