package ui

import (
	"fmt"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// draftWaiter is what a draft standing in a composer keeps out: a queued
// message, or a command the board types itself.
type draftWaiter struct {
	// what names it on a log line, and from in what the operator is told.
	what, from string
	// attrs identify it on a log line.
	attrs []any
}

func messageWaiter(msg store.InboxMessage) draftWaiter {
	return draftWaiter{
		what:  "a queued message",
		from:  "a message from " + msg.SenderName,
		attrs: []any{"message", msg.ID, "sender", msg.SenderID},
	}
}

var commandWaiter = draftWaiter{what: "a board command", from: "a command the board is typing"}

// log is the attributes of a line about the waiter and the session whose
// composer it waits on.
func (w draftWaiter) log(sess store.Session, rest ...any) []any {
	return append(append([]any{"session", sess.ID}, w.attrs...), rest...)
}

// standingDraft is what the board makes of a draft in a composer it is about
// to type into.
type standingDraft struct {
	// own is a message the board typed there itself and the tool handed
	// back; stale is a copy of prompts the conversation already took.
	// Neither is anybody's, so neither is typed back.
	own, stale bool
	// stash sends somebody's draft to the tool's own stash, which hands it
	// back after the next submit.
	stash bool
}

// cleared reports whether the draft is one the board clears for good.
func (d standingDraft) cleared() bool { return d.own || d.stale }

// weighDraft classifies a draft read off a session's composer. clean is the
// pane it was read from, and state came back with that pane.
func (p *poller) weighDraft(sess store.Session, draft, clean string, state tmux.CaptureState) standingDraft {
	if draft == "" {
		return standingDraft{}
	}
	var d standingDraft
	clearable := len(p.clearInputKeys[sess.Tool]) > 0
	d.own = clearable && p.ownDraft(sess, draft, state)
	d.stale = !d.own && clearable && p.staleComposerCopy(sess, draft)
	d.stash = !d.cleared() && len(p.stashInputKeys[sess.Tool]) > 0 && !p.engine.StashHeld(sess.Tool, clean)
	return d
}

// SetDraftAside empties a session's composer for a command the board is
// about to type there, by the rules a queued message goes by: the board's
// own text is cleared, and somebody's draft waits out draftHoldLimit with no
// keystroke, then goes into the tool's stash, which hands it back after the
// command. A draft that stays is an error wrapping extension.ErrNotAtPrompt,
// so the caller tries again as it does for any session not at its prompt.
//
// A command never clears somebody's draft to type it back, as a message
// does: a command can open a dialog, and a draft typed back onto a dialog is
// keys pressed in it.
func (m *Model) SetDraftAside(sess store.Session) error {
	return m.poller.setDraftAsideForCommand(sess)
}

func (p *poller) setDraftAsideForCommand(sess store.Session) error {
	held := func(why string) error {
		return fmt.Errorf("session %s %s: %w", sess.ID, why, extension.ErrNotAtPrompt)
	}
	p.asideMu.Lock()
	defer p.asideMu.Unlock()
	// Read here rather than taken from the caller: the screen, the caret and
	// the keystroke stamp have to be one frame, and the caller's look at the
	// pane is as old as its wait for asideMu.
	capture := p.tmux.CapturePanes([]string{sess.ID})[sess.ID]
	if p.operatorTyping(sess, capture.State) {
		p.restartDraftHold(sess.ID)
		return held("has someone typing in it")
	}
	screen, err := p.readComposer(sess, capture)
	if err != nil {
		return err
	}
	draft := p.engine.DraftText(sess.Tool, screen.clean, screen.caretX, screen.caretY)
	if draft == "" {
		return nil
	}
	standing := p.weighDraft(sess, draft, screen.clean, capture.State)
	switch {
	case standing.own:
		logging.Info("the composer holds a message the board typed, handed back unsent; clearing it",
			commandWaiter.log(sess, "draft", draft)...)
	case !standing.stale && !standing.stash:
		return held("has a draft at its prompt, and its tool has no free stash to take it")
	case !p.draftAbandoned(sess, commandWaiter, capture.State):
		return held(fmt.Sprintf("has a draft at its prompt, held for %s in case someone is writing it", draftHoldLimit))
	}
	if p.draftBackingOff(sess.ID) {
		return held("has a draft at its prompt that its keys did not take")
	}
	cleared, err := p.clearDraft(sess, commandWaiter, draft, "", standing.stash)
	if err != nil {
		return err
	}
	if !cleared {
		return held("has a draft at its prompt that its keys did not take")
	}
	return nil
}
