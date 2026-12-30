package ui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// On a phone the snippets are the answers an operator sends most, but their
// keys are option chords: a phone sends one only through an extra-keys bar,
// and the footer row that lists them is the first thing a phone's short
// footer drops. The reply bar is those answers as tap targets, one row under
// the list, while the session under the cursor is at rest and waiting on a
// sentence rather than on a dialog (the ask card has that case).
//
// A tap arms a reply and a second tap on it sends it, as on the ask card: a
// tap a few columns off must not send "yes" for the operator.

// replySpan is one reply's columns on the bar, from the rail's left edge.
type replySpan struct {
	from, to int
	key      string
}

// replyArm is a reply tapped once, waiting for the tap that sends it.
type replyArm struct {
	sessionID string
	key       string
	until     time.Time
}

// replyBarSession is the selected session when the reply bar may answer it.
func (m *Model) replyBarSession() (store.Session, bool) {
	if m.mode != modeList || !m.phoneKeys() || len(m.snips.Snippets) == 0 {
		return store.Session{}, false
	}
	// A session holding any dialog is answered on the dialog, by the card or
	// in its pane: a sentence typed onto one would land in its choices.
	if _, _, asking := m.askCardSession(); asking {
		return store.Session{}, false
	}
	entry, ok := m.selectedRow()
	if !ok || entry.isGroup {
		return store.Session{}, false
	}
	sess := entry.sess
	if sess.Archived || m.isShell(sess.Tool) {
		return store.Session{}, false
	}
	switch sess.Status {
	case status.Waiting, status.Finished, status.Idle:
		return sess, true
	}
	return store.Session{}, false
}

// replyBarLine is the bar at width: as many snippets as fit, in the file's
// order, each a tap target. ok is false when there is no bar to draw.
func (m *Model) replyBarLine(width int) (contentLine, bool) {
	sess, ok := m.replyBarSession()
	if !ok {
		return contentLine{}, false
	}
	pad := spaces(railInset)
	head := "reply "
	sep := " · "
	room := width - 1
	col := textfmt.Width(pad) + textfmt.Width(head)
	text := pad + subtleStyle.Render(head)
	armed := m.replyArmed()
	var spans []replySpan
	// With the hotkey menu open the row is the menu: a phone has no preview
	// to draw it in, so each reply carries the letter that sends it.
	lettered := m.quick.active && !m.quick.launch
	for _, snip := range m.snips.Snippets {
		label := snip.Title()
		letter := ""
		if lettered && snip.Key != "" {
			letter = snip.Key + " "
		}
		style := legendLabelStyle
		if armed.sessionID == sess.ID && armed.key == snip.Key {
			label = "tap again: " + label
			style = selectedTextStyle
		}
		lead := ""
		if len(spans) > 0 {
			lead = sep
		}
		w := textfmt.Width(lead) + textfmt.Width(letter) + textfmt.Width(label)
		if col+w > room {
			// An armed reply that would fall off the end still has to say
			// what the next tap sends, so it is the one that stays.
			break
		}
		if lead != "" {
			text += subtleStyle.Render(lead)
			col += textfmt.Width(lead)
		}
		if letter != "" {
			text += keyStyle.Render(letter)
		}
		text += style.Render(label)
		end := col + textfmt.Width(letter) + textfmt.Width(label)
		spans = append(spans, replySpan{from: col, to: end, key: snip.Key})
		col = end
	}
	if len(spans) == 0 {
		return contentLine{}, false
	}
	return contentLine{text: text, replies: &spans}, true
}

// replyArmed is the reply waiting for its second tap, or the zero arm once
// its window has passed.
func (m *Model) replyArmed() replyArm {
	if m.replyArm.until.IsZero() || m.now().After(m.replyArm.until) {
		return replyArm{}
	}
	return m.replyArm
}

// tapReply answers a tap on the bar's reply for the snippet key: the first
// tap arms it, a second on the same reply within the window sends it to the
// selected session.
func (m *Model) tapReply(key string) tea.Cmd {
	sess, ok := m.replyBarSession()
	i := slices.IndexFunc(m.snips.Snippets, func(s snippets.Snippet) bool { return s.Key == key })
	if !ok || i < 0 {
		m.replyArm = replyArm{}
		return nil
	}
	armed := m.replyArmed()
	if armed.sessionID != sess.ID || armed.key != key {
		m.replyArm = replyArm{sessionID: sess.ID, key: key, until: m.now().Add(askArmWindow)}
		return m.armAskExpiry()
	}
	if m.tapBounced(armed.until) {
		return nil
	}
	m.replyArm = replyArm{}
	_, cmd := m.sendSnippetToSelected(m.snips.Snippets[i])
	return cmd
}

// replyAt is the snippet key a tap at column x of a bar row lands on: the
// span under it, or else the nearest one. A thumb is wider than the gap
// between two names, and a tap that landed in the gap used to do nothing and
// say nothing. Snapping is safe because a tap only arms a reply; the second
// tap on the armed name is what sends it.
func replyAt(spans []replySpan, x int) string {
	best, bestDist := "", -1
	for _, span := range spans {
		if x >= span.from && x < span.to {
			return span.key
		}
		dist := span.from - x
		if x >= span.to {
			dist = x - span.to + 1
		}
		if bestDist < 0 || dist < bestDist {
			best, bestDist = span.key, dist
		}
	}
	return best
}
