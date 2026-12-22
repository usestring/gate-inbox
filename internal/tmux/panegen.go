package tmux

import (
	"strings"
	"sync/atomic"
)

// paneGeneration moves whenever this process sends tmux a command that can
// add, remove, move or rename a pane. A caller holding a pane listing it read
// at generation g knows nothing this process did has changed the listing
// while PaneGeneration still returns g. Other processes on the same server are
// not seen, so it bounds staleness only together with an age limit.
var paneGeneration atomic.Uint64

// paneVerbs are the tmux commands that change which panes exist, where they
// sit, or what they are called. A send-keys changes a pane's screen, not the
// listing, so it is not here.
var paneVerbs = map[string]bool{
	"new-session": true, "kill-session": true, "rename-session": true,
	"new-window": true, "kill-window": true, "rename-window": true,
	"move-window": true, "link-window": true, "unlink-window": true, "respawn-window": true,
	"split-window": true, "kill-pane": true, "respawn-pane": true,
	"join-pane": true, "break-pane": true, "move-pane": true, "swap-pane": true, "swap-window": true,
	"kill-server": true,
}

// PaneGeneration is the current pane generation; see paneGeneration.
func PaneGeneration() uint64 { return paneGeneration.Load() }

// notePaneArgs bumps the generation when a forked command list names a
// pane-changing verb anywhere: as an argument of its own, since a create rides
// behind set-environment in one list, or inside one, since a kill rides inside
// an if-shell's command string. A word that merely spells a verb costs one
// spurious bump, which only makes a cache list again.
func notePaneArgs(full []string) {
	for _, arg := range full {
		if namesPaneVerb(arg) {
			paneGeneration.Add(1)
			return
		}
	}
}

// notePaneCommand is notePaneArgs for a command line written to a control
// client.
func notePaneCommand(command string) {
	if namesPaneVerb(command) {
		paneGeneration.Add(1)
	}
}

func namesPaneVerb(text string) bool {
	if paneVerbs[text] {
		return true
	}
	if !strings.Contains(text, " ") {
		return false
	}
	for _, word := range strings.Fields(text) {
		if paneVerbs[strings.Trim(word, `"';{}`)] {
			return true
		}
	}
	return false
}
