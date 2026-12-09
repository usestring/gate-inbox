package ui

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/keymap"
)

// Opening Settings reads a dozen stored settings on the event loop: launch
// confirmation, the pi modes, each experiment, the backdrop. Queued on the
// store's one connection, those reads would leave the key doing nothing for
// as long as a poll pass, an extension or a write waiting on another process
// held it. The board's reads have connections of their own, so the screen
// opens while the connection is held.
func TestOpeningSettingsDoesNotWaitOnTheStore(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "settingsread", t.TempDir(), "")
	bindTestKey(t, m, keymap.Settings, ",")

	updateWhileBlocked(t, m, key(","))
	if m.mode != modeSettings {
		t.Fatalf("the settings key left the board in mode %v, want the settings screen (err %q)", m.mode, m.errBar.text)
	}
	if painted := m.frame(); painted == "" {
		t.Fatal("the settings screen painted nothing")
	}
}
