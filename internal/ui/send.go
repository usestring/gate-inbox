package ui

import (
	"database/sql"
	"errors"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"

	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

const snippetSenderID = store.SnippetSenderID

// errComposerDraft is an automatic prompt left unsent over the operator's
// draft.
var errComposerDraft = errors.New("a draft is in its composer")

// sendSentence is the guarded path behind every key that answers a session
// with a canned line: each of the operator's own snippets, from any surface.
//
// One function for every caller, because what makes this safe is the
// sequence -- archived, shell, alive, no dialog, send, un-ack -- and a second
// copy is where a guard goes missing. quoted is passed in rather than
// derived so the commentary can name the snippet the operator recognises
// rather than re-quote a sentence they just read on the footer.
//
// submit false types the sentence and leaves it in the prompt: the snippet's
// AutoSubmit is off, so the operator finishes the line and presses Enter
// themselves. Nothing has been sent yet, so none of what follows a send --
// undo, the operator note, clearing the ack, a landing -- happens.
//
// Reaching the pane is not the agent taking the line, so a submitted send only
// arms a landing (see landing.go): the sentence counts as submitted, and with
// handOver the drain moves on, once the agent is seen to have taken it. A
// refused send -- an archived session, a shell, a dead pane -- arms nothing,
// and its reason stays in the error bar rather than being carried off screen
// by a handover.
//
// The paste, its wait and the Enter run on the session's send line, off the
// event loop (see operatorsend.go), and so does asking whether the pane is
// still there: the key returns once the send is queued, and sentenceSent does
// the rest when it has gone out.
func (m *Model) sendSentence(sess store.Session, text, quoted string, submit, handOver bool) tea.Cmd {
	started := time.Now()
	// The finish check's own prompts go out with nobody at the keys, so they
	// never answer a question and never go over a draft (see the send below).
	auto := submit && isCloseoutPrompt(text)
	if sess.Archived {
		m.errBar.text = m.displayName(sess) + " is archived — " + m.pressTo(keymap.ContextList, keymap.Restore, "restore it first")
		return nil
	}
	// SendText pastes and presses Enter, so on a shell row the sentence
	// would run as a command. Same guard, same reason as a snippet.
	if m.isShell(sess.Tool) {
		m.errBar.text = shellPromptHint(sess.Name)
		return nil
	}
	// A dead pane is found on the line, once the send's turn comes. The
	// dialog check reading it first is safe: its capture fails, and a failed
	// capture reads as no dialog.
	if hold, pane := m.dialogHold(sess); hold != "" {
		// A question with a free-text row takes the sentence there instead:
		// the words are typed into its "Type something" row and submitted,
		// which is the same answer the operator would key by hand.
		if submit && !auto && m.typeQuestion != nil {
			if held, ok := dialog.Inspect(pane); ok && held.TakesWords() {
				// Offline, the answer would start a turn the agent cannot
				// finish, and the outbox below types into a prompt, not a
				// dialog, so it cannot hold this one: refuse it instead.
				if m.poller.offline() {
					m.errBar.text = "offline — " + quoted + " was not sent; " + m.displayName(sess) + "'s question waits for the network"
					return nil
				}
				return m.typeIntoQuestion(sess, text, quoted, started, handOver)
			}
		}
		m.errBar.text = hold
		return nil
	}
	if !submit {
		return m.typeSentence(sess, text, quoted)
	}
	// Offline, a line typed into the pane is a turn the agent starts and cannot
	// finish. It waits in the outbox as the operator's own words instead, and
	// the poller types it in once the network is back (see netwatch). No
	// landing check runs: nothing reaches the pane until then.
	if m.poller.offline() {
		// The outbox would hold the line for a pane that is gone, so the
		// pane is asked about here, on the loop. Only offline, and nothing
		// is pasted, so there is no wait behind it.
		if !paneAlive(m.tmux, sess.ID) {
			m.refuseDeadSend(sess, text, true)
			return nil
		}
		id, err := m.store.EnqueueHeldSnippet(store.InboxMessage{
			SessionID:   sess.ID,
			SenderID:    snippetSenderID,
			Body:        text,
			Fingerprint: textfmt.Fingerprint(text),
			SentAt:      time.Now(),
		}, handOver)
		if err != nil {
			m.errBar.text = err.Error()
			return nil
		}
		m.armLanding(sess, started, extension.OperatorSnippet, text, false, handOver, m.echoBaseline(sess.ID))
		if m.heldSnippets == nil {
			m.heldSnippets = map[int64]*pendingLanding{}
		}
		m.heldSnippets[id] = m.landings[sess.ID]
		m.heldSnippets[id].inboxID = id
		delete(m.landings, sess.ID)
		m.errBar.text = "offline — " + quoted + " is held for " + m.displayName(sess) + " and sends when the network returns"
		m.requestRefresh()
		return nil
	}
	// Armed before the send is queued, so every offset it takes is from
	// before the paste. Its looks start once the send has gone out.
	m.armLanding(sess, started, extension.OperatorSnippet, text, false, handOver, m.echoBaseline(sess.ID))
	armed := m.landings[sess.ID]
	driver := m.tmux
	// Nothing on screen says a key that sends a sentence did anything until
	// the pane repaints, and a pane mid-launch can take a moment: the line
	// is the acknowledgement, and sentenceSent replaces it with the outcome.
	m.errBar.text = "sending " + quoted + " to " + m.displayName(sess)
	poller := m.poller
	return m.queueSend(sess.ID, func() error {
		if !paneAlive(driver, sess.ID) {
			return errPaneGone
		}
		// The Enter would submit the operator's unsent line with the prompt.
		// The composer is read here, on the send line, since it is two tmux
		// calls; a read that fails sends nothing either.
		if auto {
			if draft, err := poller.composerDraft(sess, tmux.Capture{}); err != nil {
				return err
			} else if draft != "" {
				return errComposerDraft
			}
		}
		return sendTextTo(driver, sess.ID, text)
	}, func(m *Model, err error) tea.Cmd {
		return m.sentenceSent(sess, text, quoted, started, armed, err)
	})
}

// sentenceSent is what follows a submitted sentence, on the loop, once the
// line has sent it or failed to. armed is the landing its key armed; a later
// key to the session, a poll that saw the answer land, or an undo may have
// replaced or dropped it since, and then it is no longer this send's to look
// for or to drop.
//
// The outcome names the session, because the operator may be on another row
// by the time it arrives.
func (m *Model) sentenceSent(sess store.Session, text, quoted string, started time.Time, armed *pendingLanding, err error) tea.Cmd {
	ours := armed != nil && m.landings[sess.ID] == armed
	if err != nil {
		if ours {
			m.dropLanding(sess.ID)
		}
		if errors.Is(err, errPaneGone) {
			m.refuseDeadSend(sess, text, true)
			return nil
		}
		m.errBar.text = "could not send " + quoted + " to " + m.sendName(sess) + ": " + err.Error()
		return nil
	}
	// SendText pastes the sentence and presses Enter, which sends whatever
	// the operator had written in the composer with it.
	m.notePaneInput(extension.PaneInput{SessionID: sess.ID, Text: text, Paste: true, Sends: true, At: started})
	m.noteFinishPrompt(sess, text)
	var look tea.Cmd
	if ours {
		// The window runs from the Enter: time spent queued behind an earlier
		// send is not time the agent had to take this one.
		armed.deadline = time.Now().Add(landingWindow)
		look = landingLook(sess.ID, armed)
	}
	// The agent has been given something to do, so the operator wants the
	// alert it raises when it is done with it.
	if err := m.store.SetAcked(sess.ID, false); err != nil {
		m.errBar.text = "sent " + quoted + " to " + m.sendName(sess) + ", but clearing the alert ack failed: " + err.Error()
		return look
	}
	m.errBar.text = "sent " + quoted + " to " + m.sendName(sess)
	m.requestRefresh()
	return look
}

// typeSentence types text into sess's prompt without submitting it. The
// operator finishes the line by hand, so the paste goes out on the loop when
// nothing is queued for the session -- it is two tmux calls with no wait for
// the pane, and the keys typed after it must land after it. Behind a send
// still going out it queues instead: on the loop it would wait for that
// send's pane claim, and it would land ahead of it.
func (m *Model) typeSentence(sess store.Session, text, quoted string) tea.Cmd {
	typed := func(m *Model, err error) tea.Cmd {
		if errors.Is(err, errPaneGone) {
			m.refuseDeadSend(sess, text, false)
			return nil
		}
		if err != nil {
			m.errBar.text = "could not type " + quoted + " into " + m.sendName(sess) + ": " + err.Error()
			return nil
		}
		m.notePaneInput(extension.PaneInput{SessionID: sess.ID, Text: text, Paste: true, At: time.Now()})
		m.errBar.text = "typed " + quoted + " into " + m.sendName(sess) + " — press enter to send"
		m.requestRefresh()
		return nil
	}
	driver := m.tmux
	paste := func() error {
		if !paneAlive(driver, sess.ID) {
			return errPaneGone
		}
		return pasteFocused(driver, sess.ID, text)
	}
	if !m.sendQueued(sess.ID) {
		return typed(m, paste())
	}
	return m.queueSend(sess.ID, paste, typed)
}

// refuseDeadSend answers a send whose pane is gone. A submitted line to a
// session park or hibernate stopped brings it back and waits for it (see
// unparkForSend); anything else gets the dead-row hint, under the session's
// name since the outcome can arrive after the operator has moved on.
func (m *Model) refuseDeadSend(sess store.Session, text string, submit bool) {
	if submit && m.unparkForSend(sess, text) {
		return
	}
	m.errBar.text = m.sendName(sess) + ": " + m.deadSessionHint()
}

// dialogHold reports why a pasted sentence must not be sent to this pane yet,
// or "" when the pane rests at a prompt that reads what it is handed.
//
// SendText pastes and presses Enter, and a dialog answers both: the paste
// lands on whatever row the dialog's selection is parked on and the Enter
// commits it. The sentence is never read, and the send reports success, so
// nothing on the board says why the session is still waiting.
//
// The read is RuleMatch rather than the poller's TypingHold, which looks like
// the obvious reuse and is wrong here. TypingHold answers Working the moment
// the tool has not drawn its input line, before it consults a rule at all --
// and a full-screen question dialog is exactly a pane with no input line, so
// on the shape that caused this it reported Working and let the paste through.
// Measured against the real capture in internal/status/testdata: the board
// derives waiting from the rules while TypingHold says working.
//
// Only Waiting holds. The Waiting rules are the dialog patterns, so a rule
// match is a dialog on screen; a question an agent left in prose at a resting
// prompt trips nothing and still takes the sentence. Working is the agent
// mid-turn, where a line sent at the operator's own key is steering and lands
// in the prompt to be read when the turn ends.
//
// pane is the stripped capture the hold was read from, for the caller to
// look at the dialog it found.
//
// It fails open. A capture that errors says nothing about what is on the pane,
// and swallowing the operator's key over a tmux hiccup is worse than the paste
// it is guarding against; a pane that has actually gone is refused above, and
// SendText reports whatever is left.
func (m *Model) dialogHold(sess store.Session) (hold, pane string) {
	if m.engine == nil {
		return "", ""
	}
	raw, err := m.tmux.CapturePane(sess.ID)
	if err != nil {
		return "", ""
	}
	pane = ansi.Strip(raw)
	// A session's own hooks say so even when its dialog's legend matches no
	// rule; see poller.hookDialog.
	if state, matched := m.engine.RuleMatch(sess.Tool, pane); (!matched || state != status.Waiting) && !m.poller.hookDialog(sess) {
		return "", pane
	}
	return m.displayName(sess) + " has a dialog open - enter it to answer; a pasted line would answer the dialog", pane
}

func (m *Model) resumeHeldSnippets() tea.Cmd {
	var checks []tea.Cmd
	if !m.heldSnippetsRestored {
		held, err := m.store.HeldSnippets()
		if err != nil {
			m.errBar.text = err.Error()
			return nil
		}
		if m.heldSnippets == nil {
			m.heldSnippets = map[int64]*pendingLanding{}
		}
		for id, handOver := range held {
			if m.heldSnippets[id] == nil {
				m.heldSnippets[id] = &pendingLanding{inboxID: id, via: extension.OperatorSnippet, handOver: handOver}
			}
		}
		m.heldSnippetsRestored = true
	}
	// This runs on every refresh, on the event loop, and the store has one
	// connection a slow poll pass can hold for tens of seconds. With nothing
	// held -- nearly always -- there is nothing the queue heads would decide,
	// so they are not asked for.
	if len(m.heldSnippets) == 0 {
		return nil
	}
	heads, err := m.store.HeadMessages()
	if err != nil {
		m.errBar.text = err.Error()
		return nil
	}
	for id, pending := range m.heldSnippets {
		if pending.probing != nil {
			continue
		}
		msg, err := m.store.Message(id, snippetSenderID)
		if err != nil {
			m.errBar.text = err.Error()
			if errors.Is(err, sql.ErrNoRows) {
				if err := m.store.ForgetHeldSnippet(id); err != nil {
					m.errBar.text = err.Error()
					continue
				}
				m.poller.snippetRecipients.Delete(id)
				delete(m.heldSnippets, id)
			}
			continue
		}
		if !msg.DroppedAt.IsZero() || msg.SupersededBy != 0 {
			if err := m.store.ForgetHeldSnippet(id); err != nil {
				m.errBar.text = err.Error()
				continue
			}
			m.poller.snippetRecipients.Delete(id)
			delete(m.heldSnippets, id)
			continue
		}
		restoredDelivery := pending.probe == nil && !msg.DeliveredAt.IsZero()
		recipient, ready := m.poller.snippetRecipients.Load(id)
		prepare := msg.DeliveredAt.IsZero() && heads[msg.SessionID].ID == id && (!ready || recipient != msg.SessionID)
		if pending.sess.ID != msg.SessionID || prepare {
			sess, err := m.store.Get(msg.SessionID)
			if err != nil {
				m.errBar.text = err.Error()
				continue
			}
			pending.probing = &heldProbe{
				id:        id,
				sess:      sess,
				text:      msg.Body,
				armed:     time.Now(),
				prepare:   prepare,
				delivered: !msg.DeliveredAt.IsZero(),
				restored:  restoredDelivery,
				sources:   m.landingSourcesFor(sess, ownLocator(m.landingLocator)),
			}
			checks = append(checks, pending.probing.cmd(pending))
			continue
		}
		if msg.DeliveredAt.IsZero() {
			continue
		}
		checks = append(checks, m.landHeldSnippet(id, msg.SessionID, pending, restoredDelivery))
	}
	return tea.Batch(checks...)
}

// heldProbe is the baseline a held snippet is being given for its current
// recipient. The capture forks tmux and the probe reads files, so both run off
// the loop. The poller is told the recipient only once they land: it delivers
// to no one before then, and so the baseline predates the delivery.
type heldProbe struct {
	id      int64
	sess    store.Session
	text    string
	armed   time.Time
	prepare bool
	// delivered is a message that went in before this baseline was asked
	// for, and restored is one that went in before this board saw it held,
	// which can no longer be confirmed.
	delivered, restored bool
	sources             landingSources
}

type heldSnippetProbedMsg struct {
	pending *pendingLanding
	held    *heldProbe
	probe   *landingProbe
}

func (h *heldProbe) cmd(pending *pendingLanding) tea.Cmd {
	sources := h.sources
	return func() tea.Msg {
		pane := ""
		if sources.driver != nil {
			pane, _ = sources.driver.CapturePane(sources.sess.ID)
		}
		return heldSnippetProbedMsg{pending: pending, held: h, probe: sources.probe(false, pane)}
	}
}

// heldSnippetProbed puts a baseline in place, if the snippet it was taken for
// is still held and waiting on it.
func (m *Model) heldSnippetProbed(msg heldSnippetProbedMsg) tea.Cmd {
	pending, held := msg.pending, msg.held
	if pending.probing != held || m.heldSnippets[held.id] != pending {
		return nil
	}
	pending.probing = nil
	m.landingGen++
	pending.gen = m.landingGen
	pending.sess = held.sess
	pending.text = held.text
	pending.armed = held.armed
	pending.probe = msg.probe
	pending.observed = *msg.probe
	if !held.delivered {
		if held.prepare {
			m.poller.snippetRecipients.Store(held.id, held.sess.ID)
		}
		return nil
	}
	return m.landHeldSnippet(held.id, held.sess.ID, pending, held.restored)
}

// landHeldSnippet turns a held snippet the poller has delivered into a
// landing like any other.
func (m *Model) landHeldSnippet(id int64, sessionID string, pending *pendingLanding, restored bool) tea.Cmd {
	delete(m.heldSnippets, id)
	m.poller.snippetRecipients.Delete(id)
	pending.deadline = time.Now().Add(landingWindow)
	if m.landings == nil {
		m.landings = map[string]*pendingLanding{}
	}
	if previous := m.landings[sessionID]; previous != nil {
		m.dropLanding(sessionID)
	}
	m.landings[sessionID] = pending
	if restored {
		m.dropLanding(sessionID)
		recordLanding(pending, "restored-unconfirmed")
		return nil
	}
	return landingLook(sessionID, pending)
}

// unparkForSend brings back a session park or hibernate stopped when the
// operator sends to it, and queues the sentence for the poller to type once
// the agent is at its prompt (see maybeSendPendingInputWhenReady). Both
// leave a row that reads dead on purpose and is meant to come back on its
// next message: unpark brings parked sessions back one at a time, which on a
// large set takes the best part of an hour, and a hibernated one waits for
// mail. A reply typed on the board is that message, so it brings the row
// back now rather than showing the dead-row hint. A dead row neither
// stopped gets the hint as before. It reports whether it took the send.
func (m *Model) unparkForSend(sess store.Session, text string) bool {
	if m.store == nil {
		return false
	}
	parked, err := m.store.Parked()
	if err != nil {
		return false
	}
	isParked := slices.Contains(parked, sess.ID)
	hibernated, err := m.store.IsHibernated(sess.ID)
	if err != nil || (!isParked && !hibernated) {
		return false
	}
	why := "is parked"
	if !isParked {
		why = "is hibernated"
	}
	// Queued before the revive, so a revive that fails keeps the message
	// for the next one instead of dropping what the operator typed.
	if err := m.store.QueuePendingInput(sess.ID, text); err != nil {
		m.errBar.text = m.displayName(sess) + " " + why + " and the message could not be queued for it: " + err.Error()
		return true
	}
	if err := m.reviveSession(sess); err != nil {
		m.reportLaunchError(err)
		return true
	}
	ids := []string{sess.ID}
	for _, drop := range []func([]string) error{m.store.RemoveParked, m.store.RemoveDormant, m.store.RemoveInterrupted, m.store.RemoveHibernated} {
		if err := drop(ids); err != nil {
			logging.Warn("revived session still on a parked or hibernated set", "session", sess.ID, logging.Err(err))
		}
	}
	verb := "brought " + m.displayName(sess) + " back from park"
	if !isParked {
		verb = "woke " + m.displayName(sess) + " from hibernation"
	}
	m.errBar.text = ""
	m.reportDone(verb + "; the message goes in once it is at its prompt")
	m.requestRefresh()
	return true
}
