package ui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
)

// The phone list answers "does anything need me?" on its first row. At 48x25
// the cursor can sit anywhere in a forty-session tree and the rows that are
// waiting are wherever their groups put them, so the question took a scan of
// the whole list, scrolled. The strip counts the queue triage would walk
// (the attention jump's: waiting, errored, finished, less what is muted) and
// a tap on it puts the cursor on the next of them, opening any fold over it.
// It moves the cursor rather than entering the session, which is what the
// attention key does on the desk: on a phone the list itself shows a waiting
// session's question and a resting one's replies under its row, and a second
// tap on the row opens it (see rowtap.go).

// needsYouStates are the states the strip counts by glyph, in the order it
// draws them: the one asking first.
var needsYouStates = []string{status.Waiting, status.Errored, status.Finished}

// needsYouCounts is how many listed sessions the attention walk would stop
// at, by the state they show. Dead rides with errored, as on the rows.
func (m *Model) needsYouCounts() (map[string]int, int) {
	jump := statusJumps[keymap.JumpAttention]
	counts := map[string]int{}
	total := 0
	for _, sess := range m.listedSessions() {
		if !m.jumpWants(jump, sess) {
			continue
		}
		st := m.shownStatus(sess)
		if st == status.Dead {
			st = status.Errored
		}
		counts[st]++
		total++
	}
	return counts, total
}

// needsYouLine is the strip at the head of the phone list, or false when it
// has nothing to say or no frame to say it in.
func (m *Model) needsYouLine(width int) (contentLine, bool) {
	if !m.phoneBand() || m.mode != modeList || m.showArchived || m.searching {
		return contentLine{}, false
	}
	counts, total := m.needsYouCounts()
	if total == 0 {
		return contentLine{}, false
	}
	var chips []string
	for _, st := range needsYouStates {
		if n := counts[st]; n > 0 {
			chips = append(chips, statusTint(st, fmt.Sprintf("%s %d", statusGlyph(st), n)))
		}
	}
	// An extension's claim can put a session of another state on the walk;
	// it is in the total without a chip of its own.
	rest := total
	for _, st := range needsYouStates {
		rest -= counts[st]
	}
	if rest > 0 {
		chips = append(chips, subtleText(fmt.Sprintf("+%d", rest)))
	}
	left := strings.Join(chips, "  ")
	right := accentStyle.Render("next ›")
	room := width - railGutter
	if textfmt.Width(left)+textfmt.Width(" need you")+2+textfmt.Width(right) <= room {
		left += subtleText(" need you")
	}
	return contentLine{text: rowColumns(spaces(railInset)+left, right, room), needsYou: true}, true
}

// tapNeedsYou puts the cursor on the next session the strip counts, after the
// cursor and wrapping, opening a fold over it when every such row is folded
// away.
func (m *Model) tapNeedsYou() tea.Cmd {
	jump := statusJumps[keymap.JumpAttention]
	tried := map[string]bool{}
	index, ok := m.nextJumpRow(jump, tried)
	if !ok {
		if sess, found := m.foldedJumpTarget(jump, tried); found {
			index, ok = m.revealSession(sess)
		}
	}
	if !ok {
		m.errBar.text = "nothing else needs you"
		return nil
	}
	m.errBar.text = ""
	return m.settleCursor(index)
}
