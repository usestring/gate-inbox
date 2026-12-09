package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/notify"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// autoProceedSetting is the drain's hands-free handover: with it on, the key
// that answers a focused session also hands it over, so a pass down the queue
// is answering one agent after another rather than answering and then
// remembering to press § between each pair.
//
// On is the default. Walking the queue is what the mode is for, and an
// operator who opened one has already said they mean to walk it, so the
// handover is the promise and stopping on each session is the part worth
// asking for. It was off for as long as it was on the argument that reading
// "done with this one" out of a keystroke is a guess. Other answering keys
// wait for the answer to be seen landing; composer Enter hands over at once,
// and a session whose answer never lands rejoins the queue. See landing.go. A
// queue that silently does not advance costs more than a missed handover: it
// reads as the mode being broken rather than as a setting being off, which is
// exactly how it was reported.
const autoProceedSetting = "triage_auto_proceed"

// autoProceedDefaultSetting records that a store has been through the flip
// above, so a deliberate "off" survives it.
//
// The value alone cannot say who wrote it. saveSettings writes every field on
// every save, so a store whose owner only ever changed the theme still
// carries an explicit triage_auto_proceed=off -- and a default that only read
// an UNSET value as on would reach nobody who had opened settings even once.
// So the flip is applied to the value itself, once per store. After it, off
// is the operator's own word and stays.
const (
	autoProceedDefaultSetting = "triage_auto_proceed_default_on"
	autoProceedDefaultDone    = "done"
)

// storedAutoProceed reads the persisted choice, applying the flip to a store
// that has not had it yet.
//
// On for a store that cannot be read: the default is what something with no
// answer should behave as, and the alternative is the silent no-advance this
// flip exists to end. A failed write leaves the marker unset so the next
// start tries again, which is the right way round -- a flip that did not
// persist should be retried, and one applied twice is the same flip.
func storedAutoProceed(st *store.Store) bool {
	migrated, err := st.Setting(autoProceedDefaultSetting)
	if err != nil {
		return true
	}
	if migrated != autoProceedDefaultDone {
		if err := st.SetSetting(autoProceedSetting, "on"); err == nil {
			_ = st.SetSetting(autoProceedDefaultSetting, autoProceedDefaultDone)
		}
		return true
	}
	chosen, err := st.Setting(autoProceedSetting)
	if err != nil {
		return true
	}
	return chosen == "on"
}

// autoProceeds uses the same queue choice as an explicit leave, so submitting
// and skipping agree on whether the operator is walking the sessions.
func (m *Model) autoProceeds() bool {
	if !m.autoProceed || !m.advancesOnLeave() || m.mode != modeFocus {
		return false
	}
	// Submitting in a review chat starts a conversation about the PR.
	_, reviewing := m.focusedReview()
	return !reviewing
}

// handOverFocused is the explicit handover: mute the session so the walk
// converges, leave it, and enter the next one that needs a person. The mute
// is what makes the queue shrink as it is drained -- the status the session
// is left showing lags a poll behind whatever was just done in it. See
// mute.go.
func (m *Model) handOverFocused(sess store.Session) tea.Cmd {
	m.mute(sess)
	return m.moveOnFrom(sess)
}

// handOverLanded is auto-proceed's handover, taken once the answer the
// operator gave sess has been seen landing at at. Its mute is keyed to that
// landing rather than to the state sess was left in; see muteUntilSeen.
func (m *Model) handOverLanded(sess store.Session, at time.Time) tea.Cmd {
	m.muteUntilSeen(sess, at)
	return m.moveOnFrom(sess)
}

// paneHasSlashCommand reports whether the composer holds a slash command,
// which the CLI runs itself rather than sending to the agent as a prompt.
func (m *Model) paneHasSlashCommand(tool, pane string) bool {
	if m.engine == nil {
		return false
	}
	rows := strings.Split(ansi.Strip(pane), "\n")
	// A composer with no prompt marker (pi's) is the rows between the last
	// two rules. Read it first: the marker search below would take the bottom
	// rule for an input line and never reach the command typed above it.
	for y := len(rows) - 1; y >= 0; y-- {
		top, ok := m.engine.ComposerBetweenRules(tool, rows, y)
		if !ok {
			continue
		}
		for i := top + 1; i <= y; i++ {
			if line := strings.TrimSpace(rows[i]); line != "" {
				return strings.HasPrefix(line, "/")
			}
		}
		return false
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if prefix, ok := m.engine.InputPrefix(tool, rows[i]); ok {
			return strings.HasPrefix(strings.TrimSpace(rows[i][len(prefix):]), "/")
		}
	}
	return false
}

// pickerUp reports whether the tool's pane rules read pane as waiting. A
// tool whose status comes from hooks still draws pickers of its own that no
// hook reports: pi's /model, /login and /resume replace its editor, and its
// row stays finished while one is up. Enter there picks a row rather than
// sending a prompt, so it must not hand the operator over to the next
// session. The rules are what know those pickers.
func (m *Model) pickerUp(tool, pane string) bool {
	if m.engine == nil || pane == "" {
		return false
	}
	state, matched := m.engine.RuleMatch(tool, ansi.Strip(pane))
	return matched && state == status.Waiting
}

// handOverOnEnter is auto-proceed's handover on the Enter itself, keyAt being
// when the key arrived. The answer check armed for the key keeps running but
// no longer moves the drain; if it never sees the answer land, the session
// is unmuted so the queue offers it again. A nil command means nothing
// was handed over and the operator stays where they are.
func (m *Model) handOverOnEnter(sess store.Session, keyAt time.Time) tea.Cmd {
	pending, ok := m.landings[sess.ID]
	if !ok {
		return nil
	}
	start := time.Now()
	pending.handOver = false
	pending.early = true
	if m.heldAckID == sess.ID {
		m.heldAckID = ""
	}
	m.muteUntilSeen(sess, keyAt)
	cmd := m.moveOnFrom(sess)
	to := ""
	if next, ok := m.selected(); ok && m.mode == modeFocus && next.ID != sess.ID {
		to = next.ID
	}
	m.handoverTrace = handoverTrace{to: to, keyAt: keyAt}
	// took runs from the key; switch is the part spent leaving and entering,
	// so the rest is the key's own send and answer check.
	logging.Info("triage handover", "from", sess.ID, "to", to,
		"took", time.Since(keyAt).Round(time.Microsecond).String(),
		"switch", time.Since(start).Round(time.Microsecond).String())
	return cmd
}

// traceLeaveHandover times a hand-over key's walk the way handOverOnEnter times
// an Enter one: the switch itself now, and the next session's first frame
// when it lands (see noteHandoverFrame).
func (m *Model) traceLeaveHandover(from store.Session, keyAt time.Time) {
	next, ok := m.selected()
	if !ok || m.mode != modeFocus || next.ID == from.ID {
		return
	}
	m.handoverTrace = handoverTrace{to: next.ID, keyAt: keyAt}
	logging.Info("leave handover", "from", from.ID, "to", next.ID,
		"switch", time.Since(keyAt).Round(time.Microsecond).String())
}

// handoverTrace times the next session's first fresh frame after an Enter
// handover, the moment the operator can read it.
type handoverTrace struct {
	to    string
	keyAt time.Time
}

// noteHandoverFrame logs the first fresh frame of the session an Enter
// handed over to.
func (m *Model) noteHandoverFrame(sessID string) {
	if m.handoverTrace.to == "" || m.handoverTrace.to != sessID {
		return
	}
	logging.Info("triage handover frame", "to", sessID,
		"took", time.Since(m.handoverTrace.keyAt).Round(time.Microsecond).String())
	m.handoverTrace = handoverTrace{}
}

// moveOnFrom leaves sess and enters the next session that needs a person.
// When the queue is drained it stays armed (see triageResume), so work
// arriving later can still be picked up.
//
// The next session's commands run before the leave's: the leave only spends
// the held acknowledgement of the session just left, a store write nobody is
// waiting on, and it must not compete with the jump for the connection or the
// CPU.
func (m *Model) moveOnFrom(sess store.Session) tea.Cmd {
	leave := m.leaveFocus()
	if next := m.advanceTriage(sess.ID); next != nil {
		return tea.Sequence(next, leave)
	}
	return leave
}

// readingHistory reports whether what the operator is looking at is history
// rather than a live bottom: the conversation on screen scrolled up past the
// newest turn, or the pane on screen scrolled back into its own scrollback.
// Neither takes a key once it is there, which is why no timer may treat the
// operator as gone while either holds. Only the view on screen counts: F3
// keeps the hidden one's offset, and scrolling the visible one cannot clear it.
func (m *Model) readingHistory() bool {
	if m.showsConversation() {
		return m.conversation.offset > 0
	}
	return m.scrolledBack()
}

// focusedStatus is the focused session's status as the board last had it,
// read before a poll pass replaces the rows.
func (m *Model) focusedStatus() (string, bool) {
	if m.mode != modeFocus {
		return "", false
	}
	sess, ok := m.selected()
	return sess.Status, ok
}

// handOverOnWork moves the drain on once a poll shows the focused session
// gone from before to working after the operator submitted an answer that
// would have handed it over. The answer check watches for the same thing from
// the key and usually gets there first, but it gives up after a few seconds
// and on any hook it reads as a fresh dialog, and the session it gave up on
// then held the operator for as long as the agent worked. Work that follows
// no such answer is the operator's own turn in progress -- a prompt still
// being typed, a session already working when it was entered -- and keeps
// them there.
func (m *Model) handOverOnWork(before string) tea.Cmd {
	if before == status.Working || !m.triage || !m.autoProceeds() {
		return nil
	}
	sess, ok := m.selected()
	if !ok || sess.Status != status.Working {
		return nil
	}
	pending, inFlight := m.landings[sess.ID]
	if !m.unseenAnswers[sess.ID] && !(inFlight && pending.handOver) {
		return nil
	}
	if inFlight {
		pending.observed.decided = "poll"
		recordLanding(pending, "seen")
		m.noteSubmission(pending.sess)
		m.noteOperator(pending.sess, pending.via, pending.text, pending.probe.dialog, pending.armed)
	}
	m.dropLanding(sess.ID)
	return m.handOverFocused(sess)
}

// idleSwitchSetting turns handOverOnIdle on or off. On is the default.
const idleSwitchSetting = "idle_switch"

// storedIdleSwitch reads whether an idle operator is moved off a working
// session. Anything but "off" is on, so an unset or unreadable store keeps
// the behaviour the board had before the setting existed.
func storedIdleSwitch(st *store.Store) bool {
	chosen, err := st.Setting(idleSwitchSetting)
	return err != nil || chosen != "off"
}

// handOverOnIdle moves an operator who has sat three minutes in a working
// session to the next session needing a person. The "switch when idle"
// setting turns it off.
//
// A reader is the one operator the idle clock cannot see. Scrolling is a key
// and reading is what comes after it, so three minutes spent reading look
// exactly like three minutes nobody was there, and the switch then took the
// pane away from somebody who was still on it -- most visibly when the work it
// moved them to was a permission prompt that had just appeared elsewhere. The
// board already holds that reader's view still: setPreview refuses a live
// frame over a scrolled-back pane and the conversation keeps the offset it was
// left at. Moving the selection out from under them undoes the one thing that
// hold buys. Whoever needs a person now waits for the history to be put down,
// which is the same key that starts the clock again.
func (m *Model) handOverOnIdle(now time.Time) tea.Cmd {
	if !m.idleSwitch || m.mode != modeFocus || m.lastInteractionAt.IsZero() || now.Sub(m.lastInteractionAt) < 3*time.Minute {
		return nil
	}
	if m.readingHistory() {
		return nil
	}
	current, ok := m.selected()
	if !ok || current.Status != status.Working {
		return nil
	}
	next := -1
	for i, row := range m.rows {
		if !m.triageHandable(row, current.ID, nil) || !m.needsPerson(row.sess) || !m.inTriageContent(row.sess) {
			continue
		}
		if next < 0 || m.triageLess(row.sess, m.rows[next].sess) {
			if m.tmux.Exists(row.sess.ID) {
				next = i
			}
		}
	}
	if next < 0 {
		return nil
	}

	target := m.rows[next].sess
	m.noteIdleSwitch(current, target, now.Sub(m.lastInteractionAt))
	leave := m.leaveFocus()
	m.cursor = next
	m.clearPreviewState()
	m.previewGen++
	if m.headPaneTriage(next) {
		return tea.Batch(leave, m.schedulePreview())
	}
	_, enter := m.focusSelected()
	return tea.Batch(leave, enter, m.handoverPreviewCmd(target, m.previewGen))
}

// noteIdleSwitch tells the operator the board moved them. The switch happens
// while nobody is at the keys, and the focus view looks the same after it, so
// with nothing said it reads as the board jumping to another pane at random.
func (m *Model) noteIdleSwitch(from, to store.Session, idle time.Duration) {
	logging.Info("idle handover", "from", from.ID, "to", to.ID,
		"idle", idle.Round(time.Second).String())
	if m.poller == nil || m.poller.escalate == nil {
		return
	}
	m.poller.escalate(notify.Note{
		Subject: to.Name,
		Body: fmt.Sprintf("Switched here from %s, which is still working: no keys for %d min.",
			from.Name, int(idle.Minutes())),
		Kind: notify.Waiting,
	})
}
