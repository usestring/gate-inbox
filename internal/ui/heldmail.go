package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// What a session's own dialog is holding back from it.
//
// A session stopped on a dialog of its own takes no message until its user
// answers it: typed in, a message would answer the dialog instead of being
// read. So whatever its children send waits behind the question, their
// reports and the board's relays of their own dialogs alike, and once the
// queue reaches store.DefaultInboxLimits.QueueCap the next relay is refused.
// The row read "waiting" with a count beside it, and nothing said a child was
// stuck behind the question on screen. On one busy board over the 3.65 days
// to 2026-12-07, messages held this way were 91% of the time mail spent in
// flight, and children waited 16.5 agent-hours a day on parent and board
// hops.
//
// The board only says so. Answering or dismissing the question stays the
// user's call, and nothing here goes around the parent.

// heldMail is one waiting session's held queue as the words the row and the
// pane header draw. The poll pass writes them, so a frame only looks them up.
type heldMail struct {
	// badge is the short form, beside the row's status.
	badge string
	// note is the sentence over the session's dialog.
	note string
}

// heldMail reads what each session on a dialog of its own is holding back,
// from the queues the pass has already read and the relays the inbox
// refused.
func (p *poller) heldMail(sessions []store.Session, queues map[string]store.Queued) map[string]heldMail {
	// A refused relay is in no queue, so only the poller knows of it, and
	// its child is just as stuck.
	refused := map[string][]string{}
	for child, relay := range p.childDialogs {
		if relay.msgID == 0 && relay.parentID != "" {
			refused[relay.parentID] = append(refused[relay.parentID], child)
		}
	}
	held := map[string]heldMail{}
	for _, sess := range sessions {
		if sess.Archived || sess.Status != status.Waiting {
			continue
		}
		queue := queues[sess.ID]
		questions := len(queue.ChildDialogs)
		for _, child := range refused[sess.ID] {
			if !slices.Contains(queue.ChildDialogs, child) {
				questions++
			}
		}
		full := queue.Total >= store.DefaultInboxLimits.QueueCap
		if mail, ok := describeHeld(questions, queue.ChildReports, queue.Others, full); ok {
			held[sess.ID] = mail
		}
	}
	return held
}

// describeHeld words a held queue. It is ok only when a child is waiting:
// mail from anyone else already has the row's inbox badge, and a full queue
// matters for the relay it will refuse next.
func describeHeld(questions, reports, others int, full bool) (heldMail, bool) {
	if questions == 0 && reports == 0 {
		return heldMail{}, false
	}
	var parts []string
	if questions > 0 {
		parts = append(parts, fmt.Sprintf("%d child %s", questions, plural(questions, "question", "questions")))
	}
	if reports > 0 {
		parts = append(parts, fmt.Sprintf("%d child %s", reports, plural(reports, "report", "reports")))
	}
	if others > 0 {
		parts = append(parts, fmt.Sprintf("%d other %s", others, plural(others, "message", "messages")))
	}
	note := "This dialog is holding " + andList(parts) + ". Answer or dismiss it to let them in."
	if full {
		note += " The queue is full, so new mail to this session is refused until it reads."
	}
	// The row's badge shares a rail line with the status, the CLI and the
	// age, so it says "child" once and asks for questions; the note over the
	// dialog has the room to spell it out.
	var badge string
	switch {
	case questions > 0 && reports > 0:
		badge = fmt.Sprintf("holds %d %s, %d %s", questions, plural(questions, "ask", "asks"), reports, plural(reports, "report", "reports"))
	case questions > 0:
		badge = fmt.Sprintf("holds %d child %s", questions, plural(questions, "ask", "asks"))
	default:
		badge = fmt.Sprintf("holds %d child %s", reports, plural(reports, "report", "reports"))
	}
	return heldMail{badge: badge, note: note}, true
}

// andList joins "a", "a and b", "a, b and c".
func andList(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}
