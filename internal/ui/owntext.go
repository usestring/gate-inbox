package ui

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// The board's own text, standing in a composer.
//
// Claude Code puts a prompt back in the composer when Escape stops its turn
// before the first output. The board presses that Escape for a message sent
// with interrupt, and the prompt it un-sends is often one the board typed
// itself. Nobody is writing that text or wants it back, so it is cleared
// where somebody's draft would be held and handed back.
//
// Clearing is safe only on proof the text is the board's. The composer shows
// it one of two ways:
//
//   - written out, with the caret at its end. A message ends on its closing
//     fence or the seal after it, and each carries a token made for that one
//     message, so a draft that reads as the end of what the board typed is
//     the board's.
//   - as the collapsed-paste label the pane drew when the board pasted it.
//     A label proves nothing by itself (see staleComposerCopy), so this one
//     counts only while it is the label that paste drew, in the agent
//     process it was pasted into, with no keystroke from a person since.

// ownTextMin is how many characters, whitespace aside, a draft must share
// with the end of the board's text to count as that text: long enough to
// take in the token the message ends on.
const ownTextMin = 24

// typedText is the last message the board typed into a session's composer.
type typedText struct {
	text string
	// labels are the collapsed-paste labels the pane drew for it, in order,
	// and nil for a pane that drew the text itself.
	labels []string
	at     time.Time
	// touched is set once the operator's own input has been forwarded into
	// the pane since: a label standing there may then be theirs.
	touched bool
}

// noteTyped records text as the last message the board typed into a session,
// with the labels the pane drew for it.
func (p *poller) noteTyped(id, text string, labels []string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.typed == nil {
		p.typed = map[string]typedText{}
	}
	p.typed[id] = typedText{text: text, labels: labels, at: at}
}

// ownDraft reports whether a draft read off a session's composer is the
// message the board last typed there, handed back unsent.
func (p *poller) ownDraft(sess store.Session, draft string, state tmux.CaptureState) bool {
	p.mu.Lock()
	typed, ok := p.typed[sess.ID]
	p.mu.Unlock()
	if !ok || draft == "" {
		return false
	}
	if labels, only := pasteLabelsOnly(draft); only {
		if typed.touched || !slices.Equal(labels, typed.labels) || sess.AgentLaunchedAt.After(typed.at) {
			return false
		}
		inputAt := state.InputAt
		if !state.Read {
			var err error
			if inputAt, err = p.tmux.SessionInputAt(sess.ID); err != nil {
				return false
			}
		}
		// tmux stamps a keystroke to the second, so one in the second the
		// text was typed in counts as after it.
		return inputAt.Before(typed.at.Truncate(time.Second))
	}
	tail := squeezed(draft)
	return utf8.RuneCountInString(tail) >= ownTextMin && strings.HasSuffix(squeezed(typed.text), tail)
}

// pasteDraw works out which collapsed-paste labels a pane drew for one
// paste, from the pane as it stood before the paste and just before its
// Enter. The screen alone would count a label an earlier prompt left in view.
type pasteDraw struct {
	looks         int
	before, after []string
}

// look takes each pane a send's hold is shown, in order.
func (d *pasteDraw) look(pane string) {
	labels := pasteLabel.FindAllString(pane, -1)
	if d.looks == 0 {
		d.before = labels
	} else {
		d.after = labels
	}
	d.looks++
}

// labels is what the paste drew: the labels on the second pane that the
// first did not already show, and none for a send that was shown one pane.
func (d *pasteDraw) labels() []string {
	if d.looks < 2 {
		return nil
	}
	seen := map[string]int{}
	for _, label := range d.before {
		seen[label]++
	}
	var drew []string
	for _, label := range d.after {
		if seen[label] > 0 {
			seen[label]--
			continue
		}
		drew = append(drew, label)
	}
	return drew
}
