package ui

import (
	"strings"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// On a phone the way to a kill is Enter to run the action, then Enter to
// confirm it: a double Enter, which a phone keyboard sends from one double
// tap on its return key. So in the phone frame a dialog whose answer takes
// something away (kill, delete, restart, merge, close) does not take Enter
// as yes. Its other confirm key, y by default, still answers, and its hint
// leads with the way out. A dialog that only moves something (restore,
// revive) keeps Enter, as does the desk.

// confirmSparesEnter reports whether Enter is refused as yes on the open
// confirm. A map that binds the confirm to Enter alone keeps it, so the
// dialog always has a key that answers it.
func (m *Model) confirmSparesEnter() bool {
	if !m.phoneKeys() || !m.confirmDestructive() {
		return false
	}
	for _, key := range m.km().Keys(keymap.ContextConfirm, keymap.Confirm) {
		if key != "enter" {
			return true
		}
	}
	return false
}

// confirmYesCap is the confirm's yes keys as the dialog prints them: every
// key it answers to, less Enter when Enter is spared.
func (m *Model) confirmYesCap() string {
	keys := m.keysCap(keymap.ContextConfirm, keymap.Confirm)
	if !m.confirmSparesEnter() {
		return keys
	}
	enter := keymap.Display("enter")
	var kept []string
	for _, key := range strings.Split(keys, "/") {
		if key != enter {
			kept = append(kept, key)
		}
	}
	return strings.Join(kept, "/")
}

// phoneConfirmHint puts the cancel first on a confirm that spares Enter, so
// the hint a thumb reaches first is the safe one.
func (m *Model) phoneConfirmHint(hint [][2]string) [][2]string {
	if !m.confirmSparesEnter() {
		return hint
	}
	out := make([][2]string, 0, len(hint))
	var rest [][2]string
	for _, h := range hint {
		if h[1] == "cancel" {
			out = append(out, h)
		} else {
			rest = append(rest, h)
		}
	}
	return append(out, rest...)
}
