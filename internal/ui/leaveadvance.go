package ui

import "github.com/usestring/gate-inbox/internal/store"

// Walking the queue -- answer a session, hand it on, land in the next one
// that needs a person -- is the hand-over key, ctrl+., and § before it, on
// the keyboards that have that key. Leaving is the way out: ctrl+q returns to
// the board, and inside a drain it stops there rather than moving on.
//
// The setting below is for the opposite: an operator who wants ctrl+q itself
// to walk, without arming triage with i first. Somebody who answers a session
// and presses ctrl+q lands back on the list every time and concludes the
// manager cannot do it, which is what happened in the thread this setting
// comes from.

const (
	leaveSetting = "on_leaving"
	// leaveToList is the default and today's behaviour: ctrl+q returns to
	// the board and stops there.
	leaveToList = "list"
	// leaveToNext carries on into the next session needing a person.
	leaveToNext = "next"
)

// leaveModes is the setting's cycle order.
var leaveModes = []string{leaveToList, leaveToNext}

func storedLeaveMode(st *store.Store) string {
	chosen, err := st.Setting(leaveSetting)
	if err != nil {
		return leaveToList
	}
	return normalizeLeaveMode(chosen)
}

func normalizeLeaveMode(chosen string) string {
	for _, mode := range leaveModes {
		if chosen == mode {
			return mode
		}
	}
	return leaveToList
}

// advancesOnLeave reports whether this screen walks the queue: a drain armed
// with i, or the on-leaving setting, means the next session needing a person
// follows. It is what the hand-over key does, what the auto-proceed walk and
// the prompt-edge arrows follow, and what the focused footer names.
func (m *Model) advancesOnLeave() bool {
	return m.triage || m.leaveMode == leaveToNext
}

// leaveWalks reports whether leaving itself carries on into the next session
// rather than returning to the board. Only the setting asks for that: a drain
// is walked with the hand-over key, so ctrl+q stays the way out of one even
// while triage is armed (see handleFocusKey).
func (m *Model) leaveWalks() bool {
	return m.leaveMode == leaveToNext
}

// leaveAdvanceHint is what the focus border and footer call the hand-over key.
func (m *Model) leaveAdvanceHint() string {
	return "skip to next"
}
