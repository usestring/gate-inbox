package ui

import "time"

// tapBounce is the shortest gap a second tap must clear to act on what the
// first one armed. iOS hands a double tap, and a finger that bounces, to
// the terminal as two clicks well inside it, while a person who reads
// "tap again" and taps on purpose takes longer. A tap inside it is dropped
// and the arm stays, so the deliberate tap after it still answers.
const tapBounce = 250 * time.Millisecond

// tapBounced reports whether a tap lands too soon after the one that armed
// an answer whose window ends at until. Every arm here is askArmWindow long,
// so its start is read back off its end.
func (m *Model) tapBounced(until time.Time) bool {
	return m.now().Before(until.Add(-askArmWindow + tapBounce))
}
