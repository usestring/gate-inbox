// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// focusKeyID is a key as bubbletea reports it: a code plus the modifiers
// that are part of the tmux name. Alt is left out - it prefixes whatever
// name the rest of the key resolves to.
type focusKeyID struct {
	code rune
	mod  tea.KeyMod
}

// focusNamedKeys maps bubbletea keys to tmux send-keys key names. Ctrl+I and
// Ctrl+M need no entry of their own: the terminal sends them as the Tab and
// Enter bytes and bubbletea decodes them back to those keys, so they reach
// the pane under those names.
var focusNamedKeys = map[focusKeyID]string{
	{code: tea.KeyEnter}:                    "Enter",
	{code: tea.KeyTab}:                      "Tab",
	{code: tea.KeyTab, mod: tea.ModShift}:   "BTab",
	{code: tea.KeyBackspace}:                "BSpace",
	{code: tea.KeyEsc}:                      "Escape",
	{code: tea.KeyUp}:                       "Up",
	{code: tea.KeyDown}:                     "Down",
	{code: tea.KeyLeft}:                     "Left",
	{code: tea.KeyRight}:                    "Right",
	{code: tea.KeyUp, mod: tea.ModShift}:    "S-Up",
	{code: tea.KeyDown, mod: tea.ModShift}:  "S-Down",
	{code: tea.KeyLeft, mod: tea.ModShift}:  "S-Left",
	{code: tea.KeyRight, mod: tea.ModShift}: "S-Right",
	{code: tea.KeyUp, mod: tea.ModCtrl}:     "C-Up",
	{code: tea.KeyDown, mod: tea.ModCtrl}:   "C-Down",
	{code: tea.KeyLeft, mod: tea.ModCtrl}:   "C-Left",
	{code: tea.KeyRight, mod: tea.ModCtrl}:  "C-Right",
	{code: tea.KeyHome}:                     "Home",
	{code: tea.KeyEnd}:                      "End",
	{code: tea.KeyPgUp}:                     "PPage",
	{code: tea.KeyPgDown}:                   "NPage",
	{code: tea.KeyDelete}:                   "DC",
	{code: tea.KeyInsert}:                   "IC",
	{code: tea.KeyF1}:                       "F1",
	{code: tea.KeyF2}:                       "F2",
	{code: tea.KeyF3}:                       "F3",
	{code: tea.KeyF4}:                       "F4",
	{code: tea.KeyF5}:                       "F5",
	{code: tea.KeyF6}:                       "F6",
	{code: tea.KeyF7}:                       "F7",
	{code: tea.KeyF8}:                       "F8",
	{code: tea.KeyF9}:                       "F9",
	{code: tea.KeyF10}:                      "F10",
	{code: tea.KeyF11}:                      "F11",
	{code: tea.KeyF12}:                      "F12",
}

func init() {
	for r := 'a'; r <= 'z'; r++ {
		focusNamedKeys[focusKeyID{code: r, mod: tea.ModCtrl}] = "C-" + string(r)
	}
}

// lockMods are the keyboard lock states a terminal can report with a key.
const lockMods = tea.ModCapsLock | tea.ModNumLock | tea.ModScrollLock

// forwardedKey returns key with its lock states cleared.
func forwardedKey(key tea.Key) tea.Key {
	key.Mod &^= lockMods
	return key
}

// focusKeyCommand encodes one key press as a tmux send-keys command for
// the focused session. Text goes as hex byte codes (-H), which sidesteps
// tmux command-line quoting entirely; special keys go by tmux key name.
// ok is false for keys tmux cannot represent, which are dropped.
func focusKeyCommand(target string, msg tea.KeyMsg) (string, bool) {
	key := forwardedKey(msg.Key())
	if text := focusKeyText(key); text != "" {
		raw := []byte(text)
		codes := make([]string, 0, len(raw)+1)
		if key.Mod.Contains(tea.ModAlt) {
			// Alt arrives as an ESC prefix on the wire; replay it as one.
			codes = append(codes, "1b")
		}
		for _, b := range raw {
			codes = append(codes, fmt.Sprintf("%02x", b))
		}
		return "send-keys -t " + target + " -H " + strings.Join(codes, " "), true
	}
	name, ok := focusNamedKeys[focusKeyID{code: key.Code, mod: key.Mod &^ tea.ModAlt}]
	if !ok {
		return "", false
	}
	if key.Mod.Contains(tea.ModAlt) {
		name = "M-" + name
	}
	return "send-keys -t " + target + " " + name, true
}

// focusKeyText returns the characters a key stands for, or "" for a key that
// carries none and has to go by name. An alt-modified printable rune has to
// be rebuilt from its code: bubbletea clears Key.Text when it folds the ESC
// prefix into the modifier, and it reports a shifted rune as the unshifted
// one plus ModShift, so the shifted code is the character actually typed.
func focusKeyText(key tea.Key) string {
	if key.Text != "" {
		return key.Text
	}
	if !key.Mod.Contains(tea.ModAlt) || key.Mod&^(tea.ModAlt|tea.ModShift) != 0 {
		return ""
	}
	code := key.Code
	if key.Mod.Contains(tea.ModShift) {
		if key.ShiftedCode != 0 {
			code = key.ShiftedCode
		} else {
			code = unicode.ToUpper(code)
		}
	}
	if code < ' ' || code == 0x7f || code > unicode.MaxRune {
		return ""
	}
	return string(code)
}

// focusKeyParts splits a forwarded key for PaneInput: the characters it
// typed, or else the tmux name it goes by. An alt-modified rune is a
// command to the line editor (alt+b, alt+f) rather than a character, so it
// goes by name too. The rune is masked as typed text is, so alt+b is "M-x":
// a character typed just after Escape arrives as alt with it, and its name
// would otherwise carry what was typed.
func focusKeyParts(key tea.Key) (text, name string) {
	key = forwardedKey(key)
	alt := key.Mod.Contains(tea.ModAlt)
	if text = focusKeyText(key); text != "" {
		if alt {
			return "", "M-" + maskText(text)
		}
		return text, ""
	}
	if name = focusNamedKeys[focusKeyID{code: key.Code, mod: key.Mod &^ tea.ModAlt}]; alt && name != "" {
		name = "M-" + name
	}
	return "", name
}

// paneUp reports whether sess's pane is up, for a key that enters the row.
// The latest poll scan answers when it can vouch for the pane, and tmux is
// asked only when it cannot: the fork holds the event loop for as long as the
// server takes to answer, which is seconds when it is busy.
//
// The row is read from m.sessions, not the list's copy: a kill marks it dead
// there before the list is redrawn, so a row the board ended since the scan
// still asks tmux. A pane that went any other way in the scan's few seconds
// (its agent exited, a hibernate sweep stopped it) is entered anyway, and the
// next refresh, seeing it dead, takes focus back off it.
func (m *Model) paneUp(sess store.Session) bool {
	if current, ok := m.sessionByID(sess.ID); ok && current.Status != status.Dead &&
		m.scanSawLive(current, time.Now()) {
		return true
	}
	return m.tmux.Exists(sess.ID)
}

// focusSelected enters focus mode: keys go to the selected session's pane
// while the manager, its rail and its live preview stay on screen.
func (m *Model) focusSelected() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok {
		return m, nil
	}
	if sess.Archived {
		m.errBar.text = m.archivedFocusHint()
		return m, nil
	}
	// Focusing a hibernated session wakes it on its conversation, so the
	// operator lands in its pane rather than on a dead-row hint.
	if !m.paneUp(sess) {
		if !m.isHibernated(sess) {
			m.errBar.text = m.deadSessionHint()
			return m, nil
		}
		// Focus goes in when the woken pane is up (landRelaunch).
		return m, m.wakeForFocus(sess, relaunchThenFocus)
	} else {
		m.errBar.text = ""
	}
	return m.enterFocus(sess)
}

// enterFocus is focusSelected for a row whose pane is up.
func (m *Model) enterFocus(sess store.Session) (tea.Model, tea.Cmd) {
	if m.advancesOnLeave() {
		// A drain hands the session over and the operator starts reading and
		// typing an answer into it. Acknowledging here spends the alert
		// immediately, and a poll or so later -- which is about when the
		// first characters go in -- the row they are working in drops from
		// finished to idle and slides down the queue under them. Nothing
		// about being handed a session says it has been dealt with, so the
		// acknowledgement waits for the one act that does say it: leaving.
		//
		// Held whatever the status, not only when finished: the write is
		// conditional on a finish in the store and the next poll drops a
		// hold on a session not resting on one, so holding costs nothing, while
		// writing here would put the drain's entry -- pressing "i" over a
		// queue -- behind whichever poll pass owns the connection. The same
		// holds for a key walking on with the "on leaving: next" setting
		// and no drain armed: the write would sit between the key and the
		// next session's pane.
		m.heldAckID = sess.ID
	} else if err := m.queueWrite(func(st *store.Store) error { return st.AcknowledgeFinished(sess.ID) }); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	// Keys follow the selected row, not the session asked for, so focus is
	// refused rather than entered with the cursor somewhere else.
	if m.reviewChatID == "" && !m.focusSession(sess.ID) {
		m.errBar.text = "session is no longer in this view"
		return m, nil
	}
	m.mode = modeFocus
	delete(m.triageWarm.launched, sess.ID)
	delete(m.triageWarm.failed, sess.ID)
	m.lastInteractionAt = time.Now()
	// Recorded here rather than at the top: every guard above returns
	// without a pane on screen, and a refusal must not count as a session
	// the operator was on. See lastpane.go.
	m.noteFocused(sess.ID)
	// Focusing is somebody sitting down at the pane, so it starts on the
	// fast cadence rather than waiting for the first keystroke to earn it.
	m.noteFocusActivity()
	m.clearSelection()
	m.focusScroll = 0
	// Pane facts read from a previously focused session must not route this
	// one's wheel. The read below reports the real values a moment later;
	// facts already held for this same session stay, so re-entering a pane
	// does not route it as a plain pane with no history in between.
	if m.pane.forID != sess.ID {
		m.pane.mouse = false
		m.pane.motion = false
		m.pane.sgr = false
		m.pane.history = 0
	}
	// A caret from another session would crop this pane to the wrong row.
	if m.pane.forID != sess.ID {
		m.pane.cursor = paneCursor{}
	}
	// Mouse reporting makes the pane a closed window: clicks land here
	// instead of the host terminal, so a drag selects pane text alone and
	// never the rail beside it. The view declares it for the whole app, so
	// entering focus mode no longer has to arm it.
	// Entering focus is the moment the pane has to be at the preview
	// panel's geometry: the operator is about to read and type into it, and
	// a pane still at its own window's size paints a band across the top of
	// a taller panel. Pinning is now tied to being previewed rather than
	// done to every session up front, so this is where a focused pane earns
	// its size.
	return m, tea.Batch(m.resizeSessions(), m.paneStateCmd(sess.ID), m.readConversation(), m.triageWarmCmd())
}

// caretAtInputStart reports whether the agent's caret sits at the head of
// its prompt, with nothing but the prompt marker to its left. Left is a
// no-op for the agent there, which is what frees the key to mean "back to
// the list" without ever costing a keystroke inside the prompt: anywhere
// else it still moves the caret.
//
// A wrapped prompt's continuation rows carry no marker, so a caret at the
// head of one of them forwards Left as usual and reaches the end of the
// row above.
func (m *Model) caretAtInputStart(sessID, tool string) bool {
	rows, y, ok := m.caretRows(sessID)
	if !ok {
		return false
	}
	row, caretX := ansi.Strip(rows[y]), m.pane.cursor.x
	prefix, ok := m.engine.InputPrefix(tool, row)
	if !ok {
		return m.caretAtBareComposerStart(tool, rows, y, caretX)
	}
	if textBeforeCaret(m.engine, tool, row, caretX) || caretX < textfmt.Width(prefix) {
		return false
	}
	return m.composerAboveIsBlank(tool, rows, y)
}

// caretAtBareComposerStart is caretAtInputStart for a composer with no marker
// (input_between_rules): the caret's row lies between the last two rules,
// nothing is written to its left, and the composer rows above it are blank.
// The last check is what keeps Left with the pane at the head of a second
// line of a message.
func (m *Model) caretAtBareComposerStart(tool string, rows []string, y, caretX int) bool {
	top, ok := m.engine.ComposerBetweenRules(tool, rows, y)
	if !ok || status.TextBetweenCells(ansi.Strip(rows[y]), 0, caretX) {
		return false
	}
	for i := top + 1; i < y; i++ {
		if strings.TrimSpace(ansi.Strip(rows[i])) != "" {
			return false
		}
	}
	return true
}

// composerAboveIsBlank reports whether the rows of the composer above the
// caret's own are empty, which is how a message that has wrapped is told from
// a prompt nobody has typed at.
//
// It exists because a boxed composer marks EVERY row it owns, not just the
// first. A tool whose marker is drawn once (claude's "\u276f") leaves a wrapped
// continuation row unmarked and never reaches here, but opencode draws its bar
// down the whole box, so a caret resting at the head of a blank second line --
// the operator pressed Enter for a newline mid-message -- looks exactly like a
// caret at the head of an empty prompt. Reading only the caret's row, Left
// would abandon a half-written message to go back to the list.
func (m *Model) composerAboveIsBlank(tool string, rows []string, y int) bool {
	for i := y - 1; i >= 0; i-- {
		row := ansi.Strip(rows[i])
		prefix, ok := m.engine.InputPrefix(tool, row)
		if !ok {
			return true
		}
		if strings.TrimSpace(row[len(prefix):]) != "" {
			return false
		}
	}
	return true
}

// railOnRight reports which side of the frame the sessions rail sits on.
// The side is the sidebar setting (see sidebar.go).
func (m *Model) railOnRight() bool { return !m.railOnLeft() }

// caretAtInputEnd reports whether the agent's caret sits at the end of its
// prompt, with nothing typed past it. Right is a no-op for the agent there,
// which is what frees the key to mean "back to the list" without ever
// costing a keystroke inside the prompt: anywhere else it still moves the
// caret.
//
// An empty composer reads as the end on tools that draw a placeholder hint
// past the caret (codex's "Ask Codex to do anything", opencode's "Ask
// anything..."): the hint is not typed text, and with nothing written
// anywhere -- before the caret, above it or below it -- Right has nothing to
// move through. A caret at the head of a typed line shares that shape, so on
// those tools it reads as the end too; that over-read is the price of the
// hint being indistinguishable from typed text in a capture. Claude's hint is
// the suggested next prompt it offers after a turn, and that one the capture
// can tell apart: it is drawn faint, which typed text never is. Tools with no
// hint leave the head of a typed line to the agent.
func (m *Model) caretAtInputEnd(sessID, tool string) bool {
	rows, y, ok := m.caretRows(sessID)
	if !ok {
		return false
	}
	row, caretX := ansi.Strip(rows[y]), m.pane.cursor.x
	prefix, ok := m.engine.InputPrefix(tool, row)
	if !ok || caretX < textfmt.Width(prefix) {
		return false
	}
	if !textAfterCaret(m.engine, tool, row, caretX) {
		return m.composerEndsBelow(tool, rows, y)
	}
	if tool != "codex" && tool != "opencode" && !status.FaintAfterCell(rows[y], caretX) {
		return false
	}
	return !textBeforeCaret(m.engine, tool, row, caretX) &&
		m.composerAboveIsBlank(tool, rows, y) &&
		m.composerEndsBelow(tool, rows, y)
}

// composerEndsBelow reports whether the composer stops at the caret's own
// row. Any marked row below means it runs on past the caret -- carrying text
// (a second line) or blank (a newline just taken), Right moves down into it
// either way. The first unmarked row ends the scan the way it does above:
// box dividers and status lines below a prompt are chrome around the
// composer, not lines of it.
func (m *Model) composerEndsBelow(tool string, rows []string, y int) bool {
	if y+1 >= len(rows) {
		return true
	}
	row := ansi.Strip(rows[y+1])
	if _, ok := m.engine.InputPrefix(tool, row); ok {
		return false
	}
	return true
}

// caretRow is the pane row the caret is standing on, stripped of styling,
// with the column it stands at. Every judgement about what a key means to the
// pane starts here, and every one of them needs the same three things to be
// true first: a status engine to read the row with, a cursor position that
// belongs to this session, and a pane showing its own live bottom. A
// scrolled-back pane is showing history, so the row under the caret is not
// where the next keystroke lands.
func (m *Model) caretRow(sessID string) (string, int, bool) {
	rows, y, ok := m.caretRows(sessID)
	if !ok {
		return "", 0, false
	}
	return ansi.Strip(rows[y]), m.pane.cursor.x, true
}

// caretRows is caretRow's pane: its rows as captured, with the index of the
// one the caret stands on. Anything that has to read the rows around the
// caret -- a composer that has wrapped over several of them -- needs the pane
// rather than the single row.
//
// The rows come back styled. Stripping is left to whoever reads a row because
// this runs on the keystroke path, several times per key, and the caret's
// neighbourhood is a handful of rows out of a screenful: stripping the whole
// capture up front would spend the pane's entire height on every press to
// read three rows of it.
func (m *Model) caretRows(sessID string) ([]string, int, bool) {
	if m.engine == nil || !m.pane.cursor.ok || m.pane.forID != sessID || m.scrolledBack() {
		return nil, 0, false
	}
	rows := strings.Split(strings.TrimSuffix(m.preview, "\n"), "\n")
	if m.pane.cursor.y < 0 || m.pane.cursor.y >= len(rows) {
		return nil, 0, false
	}
	return rows, m.pane.cursor.y, true
}

// selectionDialogUp reports whether the session is stopped on a dialog
// waiting to be chosen from: the caret parked short of the prompt marker
// rather than past it, with the status rules agreeing the session is waiting
// on a person.
//
// The rule match is what proves a dialog is up at all. Without it a composer
// whose caret happens to sit inside the marker would read the same.
func (m *Model) selectionDialogUp(sessID, tool string) bool {
	row, caretX, ok := m.caretRow(sessID)
	if !ok {
		return false
	}
	prefix, ok := m.engine.InputPrefix(tool, row)
	if !ok || caretX >= textfmt.Width(prefix) {
		return false
	}
	pane := strings.Join(m.paneTextLines(), "\n")
	state, matched := m.engine.RuleMatch(tool, pane)
	return matched && state == status.Waiting
}

// leftLeavesFocus reports whether Left may leave focus rather than becoming a
// keystroke the pane wanted: at the head of a prompt, and on a dialog that
// does nothing with the horizontal arrows.
//
// The dialog half is the one that matters in a drain. A selection dialog puts
// the caret on its own marker, which is not the head of a prompt, so Left used
// to reach the agent and the operator stayed pinned in the session -- exactly
// when they most want to step out and come back, since the session is asking
// them something. A dialog that navigates with the arrows still keeps them.
//
// A dialog with a question stepper answers that question itself, and better
// than its legend does: Left is the previous question there, so it leaves only
// on the first entry, where the dialog has nothing to step back to and the key
// is going spare.
func (m *Model) leftLeavesFocus(sessID, tool string) bool {
	if m.caretAtInputStart(sessID, tool) {
		return true
	}
	if tool == "opencode" && m.opencodeQuestionDialogUp() {
		// A custom answer being typed into the dialog stays the pane's:
		// Left there is line editing, not a spare key.
		if row, caretX, ok := m.caretRow(sessID); ok {
			if _, isInput := m.engine.InputPrefix(tool, row); isInput && textBeforeCaret(m.engine, tool, row, caretX) {
				return false
			}
		}
		return true
	}
	if !m.selectionDialogUp(sessID, tool) {
		return false
	}
	if first, ok := m.engine.DialogStepIsFirst(tool, m.preview); ok {
		return first
	}
	return !m.engine.DialogOwnsArrows(tool, strings.Join(m.paneTextLines(), "\n"))
}

// rightLeavesFocus reports whether Right may leave focus rather than becoming
// a keystroke the pane wanted: at the end of a prompt, and on a dialog that
// does nothing with the horizontal arrows. It mirrors leftLeavesFocus.
//
// A dialog with a question stepper answers that question itself: Right is
// the next question there, so it leaves only on the last entry, where the
// dialog has nothing to step forward to and the key is going spare.
func (m *Model) rightLeavesFocus(sessID, tool string) bool {
	if m.caretAtInputEnd(sessID, tool) {
		return true
	}
	if tool == "opencode" && m.opencodeQuestionDialogUp() {
		// A custom answer being typed into the dialog stays the pane's:
		// Right there is line editing, not a spare key.
		if row, caretX, ok := m.caretRow(sessID); ok {
			if _, isInput := m.engine.InputPrefix(tool, row); isInput && textAfterCaret(m.engine, tool, row, caretX) {
				return false
			}
		}
		return true
	}
	if !m.selectionDialogUp(sessID, tool) {
		return false
	}
	if last, ok := m.engine.DialogStepIsLast(tool, m.preview); ok {
		return last
	}
	return !m.engine.DialogOwnsArrows(tool, strings.Join(m.paneTextLines(), "\n"))
}

// opencodeQuestionLegend is the legend an opencode question dialog closes
// with. It mirrors the waiting rule the shipped config reads the dialog by --
// "enter <verb>  esc dismiss", the verb being the dialog's own (submit,
// toggle, confirm) -- so the two agree on what counts as the dialog.
var opencodeQuestionLegend = regexp.MustCompile(`(?m)^.*\benter (?:submit|toggle|confirm)[ \x{A0}]+esc dismiss[ \x{A0}]*$`)

// opencodeQuestionDialogUp reports whether an opencode session is stopped on
// one of its question dialogs.
//
// The caret cannot say so: opencode parks it outside the dialog it is asking
// from, at the end of the "→ Asked N question(s)" summary line above the
// composer box, so selectionDialogUp's caret-on-the-marker rule never fires
// there and Right would be forwarded into a dialog that does nothing with the
// horizontal arrows. The pane text says it instead, read the same way the
// status rules read it.
//
// The permission overlay is the counter-case and is excluded two ways: its
// "⇆ select" legend owns the horizontal arrows (see arrow_dialog_line), and
// it draws no enter-verb/esc-dismiss legend of its own.
func (m *Model) opencodeQuestionDialogUp() bool {
	if m.engine == nil {
		return false
	}
	pane := strings.Join(m.paneTextLines(), "\n")
	if pane == "" {
		// No painted box yet -- the first frame before a render records
		// one. The control-mode capture carries styling the rules do
		// not read, so strip it the way the preview path does.
		pane = ansi.Strip(m.preview)
	}
	state, matched := m.engine.RuleMatch("opencode", pane)
	if !matched || state != status.Waiting {
		return false
	}
	if m.engine.DialogOwnsArrows("opencode", pane) {
		return false
	}
	return opencodeQuestionLegend.MatchString(pane)
}

// textBeforeCaret reports whether anything but blanks sits between a tool's
// prompt marker and the caret on this row, which is how a line someone has
// half written is told from an empty prompt. A row that is not an input line
// carries no such text. Claude pads its marker with a non-breaking space, so
// blank means any space rune, not the ASCII one alone; tmux trims a row's
// trailing blanks, so a row that ends before the caret is blank the rest of
// the way.
func textBeforeCaret(engine *status.Engine, tool, row string, caretX int) bool {
	prefix, ok := engine.InputPrefix(tool, row)
	if !ok {
		return false
	}
	return status.TextBetweenCells(row, textfmt.Width(prefix), caretX)
}

// textAfterCaret reports whether anything but blanks sits between the caret
// and the end of the row, which is how a caret resting mid-line is told from
// one at the end of what was typed. tmux trims a row's trailing blanks, so a
// row that ends at the caret is blank the rest of the way. A placeholder
// hint an empty composer draws past the caret reads as text here; the
// end-of-input read accounts for that case itself.
func textAfterCaret(engine *status.Engine, tool, row string, caretX int) bool {
	if _, ok := engine.InputPrefix(tool, row); !ok {
		return false
	}
	return status.TextBetweenCells(row, caretX, -1)
}

// leaveFocus returns to the list. Mouse reporting stays on: handing it back
// to the terminal here would let a wheel notch scroll the manager out of
// view, so the list swallows the wheel instead.
func (m *Model) leaveFocus() tea.Cmd {
	m.mode = modeList
	m.clearSelection()
	m.pending = pendingClick{}
	m.endForwardedGesture()
	// An answer still pending lands for the record, but it no longer moves
	// the operator anywhere: they have already gone.
	m.keepLandingHere()
	if m.reviewChatID != "" {
		m.reviewChatID = ""
		m.clearPreviewState()
		m.previewGen++
	}
	return m.releaseHeldAck()
}

// dropHeldAckOnNewTurn lets go of a held acknowledgement once a poll reports
// the session doing something other than resting on the turn it was held
// for. The operator answered, the agent went back to work, and whatever it
// ends on next is a turn they have not been shown -- so leaving must raise
// that one rather than spend the hold on it. A session that has left the
// board is dropped for the same reason: there is nothing to acknowledge.
func (m *Model) dropHeldAckOnNewTurn() {
	if m.heldAckID == "" {
		return
	}
	for _, sess := range m.sessions {
		if sess.ID != m.heldAckID {
			continue
		}
		if !acknowledgeable(sess) {
			m.heldAckID = ""
		}
		return
	}
	m.heldAckID = ""
}

// acknowledgeable is a session resting on a turn the operator can mark seen: a
// plain finish, or one that ended with a shell (background) or children
// (delegating) still going behind it. The store writes the ack only on a
// stored finish or background, so a delegating row over a plain idle rest
// acknowledges nothing.
func acknowledgeable(sess store.Session) bool {
	return sess.Status == status.Finished || sess.Status == status.Background || sess.Status == status.Delegating
}

// releaseHeldAck spends the acknowledgement focusSelected held back. Every
// way out of a focused session runs through leaveFocus -- ctrl+. on to the
// next one, ctrl+q or ctrl+\ out of the drain, the pane being archived or
// vanishing -- so this is the only place it is spent, and clearing the field
// here rather
// than inside the command keeps the next session's hold from overwriting it
// when an advance batches the two together.
//
// The write is deferred off the event loop for the reason persistTriage's is:
// a poll pass owns the single connection for as long as its own reads take,
// and a key that waits behind it feels dead. A session archived or killed in
// the meantime has nothing left to acknowledge.
func (m *Model) releaseHeldAck() tea.Cmd {
	id := m.heldAckID
	m.heldAckID = ""
	if id == "" {
		return nil
	}
	return m.deferStoreWrite(func(st *store.Store) error {
		return ignoreDeletedSession(st.AcknowledgeFinished(id))
	})
}

// handleFocusKey forwards every key into the focused pane. Ctrl+Q and
// ctrl+\ return to the list, ctrl+x archives the session, ctrl+h opens the
// key map, and every plain character - q included - reaches the agent.
//
// § is ctrl+.'s older key and reads the same in both modes: in triage it
// hands over, outside it returns to the manager. The hand-over is what walks
// a queue; ctrl+q leaves one instead, so a key pressed to get out never moves
// the operator on (see mute.go for the drain). ctrl+\ stays the way out
// whatever the on-leaving setting says.
//
// A forwarded key paints nothing. The character it stands for is not on
// screen yet -- it appears in the frame the echo chase brings back once the
// pane has painted it, which is the frame the operator actually reads -- and
// the caret was already lit, because typing is what lights it. So the frame
// after a forwarded key is the frame already on screen, and painting it
// again was the whole cost of a keystroke: the forward itself is a write
// down a pipe the manager already holds. TestFocusedKeystrokeLatencyBreakdown
// is the measurement.
func (m *Model) handleFocusKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// The hotkey menu owns the bare keys while it is up, answering the
	// focused session from its snippet keys; enter and chords pass through
	// it back to this handler (see passPastMenu). Anything that is not a
	// key press -- a paste -- falls through to the pane below it.
	if press, ok := msg.(tea.KeyPressMsg); ok && m.quick.active {
		return m.handleQuickKey(press)
	}
	action, bound := m.sideAction(keymap.ContextFocus, msg)
	if bound && (action == keymap.Leave || action == keymap.LeaveHard || action == keymap.HandOver) {
		leftID := ""
		sess, onRow := m.selected()
		if onRow {
			leftID = sess.ID
		}
		// Handing over walks the queue whenever there is one to walk -- triage
		// armed, or on-leaving set to next. Leaving walks it only when the
		// setting asks for that: ctrl+q is the way out, and pressed inside a
		// drain it ends it.
		advance := action == keymap.HandOver && m.advancesOnLeave() ||
			action == keymap.Leave && m.leaveWalks()
		if !advance {
			// Leaving the drain outright ends it: a queue left open by an
			// earlier handover must not pull the operator back in on the
			// next poll. See triageResume.
			m.triageResume = false
			if _, ok := m.focusedReview(); ok {
				return m, m.returnToReviewQueue()
			}
			return m, m.leaveFocus()
		}
		if onRow {
			if m.reviewChatID != "" {
				m.mute(sess)
				// Leaving a review's chat passes over the review, unless an
				// answer to the chat already took it out of the pass.
				if r, ok := m.focusedReview(); ok && m.reviewQueued(r) {
					m.deferTriageReview(r)
					leave := m.leaveFocus()
					if next := m.advanceTriage(reviewTriedKey(r)); next != nil {
						return m, tea.Sequence(next, leave)
					}
					return m, leave
				}
			}
			keyAt := time.Now()
			m.deferTriageSession(sess.ID)
			cmd := m.moveOnFrom(sess)
			m.traceLeaveHandover(sess, keyAt)
			return m, cmd
		}
		return m, tea.Batch(m.leaveFocus(), m.advanceTriage(leftID))
	}
	sess, ok := m.selected()
	if !ok {
		return m, m.leaveFocus()
	}
	if bound && action == keymap.Rescind {
		return m.rescindLatestSubmission()
	}
	if bound && action == keymap.LowerPriority {
		if m.triage && !m.isShell(sess.Tool) {
			return m.lowerSessionPriority(sess)
		}
		bound = false
	}
	// A snippet's direct chord answers the pane in one press without the menu,
	// unless either screen's map binds it: a manager action wins, as on the list.
	if snip, ok := m.snippetChordFor(msg); ok && !bound {
		m.noteFocusActivity()
		return m, m.sendSentence(sess, snip.Text, snip.Quoted(), snip.Submits(), m.autoProceeds())
	}
	// The one snippet key outside the menu answers the pane the same way.
	// Everything else this handler does not claim is forwarded to the
	// agent, and the snippets package doc has that reasoning in full.
	if snip, ok := m.snippetFor(msg.String()); ok {
		m.noteFocusActivity()
		// A snippet is a whole answer -- the sentence the drain exists to
		// send -- so auto-proceed hands the session over once it lands. One
		// that only typed its text arms nothing: the operator has the line
		// still to finish.
		return m, m.sendSentence(sess, snip.Text, snip.Quoted(), snip.Submits(), m.autoProceeds())
	}
	// ctrl+x archives, matching the list's x. Everything this handler does
	// not claim reaches the agent, and archive is a deliberate exception:
	// ctrl+x is readline's kill-line prefix and an agent's line editor
	// answers it, so claiming it does take a working key away from the pane.
	// A one-chord archive from inside a focused session is worth that trade;
	// alt+x goes back to the agent to pay for it.
	//
	// Matched on the name rebuilt from the code and the modifiers rather
	// than on String(), which answers with Key.Text where a terminal reports
	// one - and an enhanced keyboard protocol does report text for an
	// alt-modified rune, which would leave the key reading as a plain letter
	// and forwarding on. See keyName.
	if bound {
		switch {
		case action == keymap.Archive:
			return m.archiveFocused(sess)
		case action == keymap.Attach:
			if m.reviewChatID != "" {
				return m, m.attachCmd(sess.ID)
			}
			leave := m.leaveFocus()
			model, attach := m.attachSelected()
			return model, tea.Batch(leave, attach)
		case action == keymap.NewSession || action == keymap.NewSessionPick:
			return m.startSessionOnHost(action)
		case action == keymap.TriageContent:
			return m, m.cycleTriageContent()
		case action == keymap.ReviewsTab:
			return m, m.toggleReviewsTab()
		case action == keymap.CombinedViews:
			return m, m.toggleCombinedViews()
		case action == keymap.QuickActions:
			if _, ok := m.focusedReview(); ok {
				m.openQuickActions()
				return m, nil
			}
			return m.runBoardActionFromFocus(action, msg)
		case action == keymap.CopySessionID:
			return m.copySessionID(sess)
		case action == keymap.OpenLastURL:
			return m, m.openLastURL(sess)
		case action == keymap.PickReference:
			return m, m.openRefPicker(sess)
		case action == keymap.CopyJev:
			return m.copyWithJev(sess)
		case action == keymap.RunJev:
			return m.runWithJev(sess)
		case action == keymap.LastPane:
			return m.focusBack()
		case action == keymap.JumpPane:
			m.openPanePicker()
			return m, tea.ClearScreen
		case action == keymap.Priority:
			return m.cyclePrioritySelected()
		case action == keymap.Mute:
			return m.toggleMuteSelected()
		case action == keymap.Snooze:
			return m.cycleSnoozeSelected()
		case action == keymap.UnmuteAll:
			return m.unmuteAllListed()
		case action == keymap.RestoreAll:
			return m.restoreAllDead()
		case action == keymap.Dismiss:
			// The skip a one-at-a-time drain needs: a session that turns
			// out to want nothing is taken off the queue from inside it,
			// rather than left first and dismissed from its row. See
			// focusactions.go.
			return m, m.dismissFocused(sess)
		case action == keymap.ToggleConversation:
			// The focused-view setting under a key: a session kept on its
			// conversation goes back to the terminal here, and one on the
			// terminal goes back to the conversation the list was showing.
			return m, m.toggleConversation()
		case boardActionsFromFocus[action]:
			return m.runBoardActionFromFocus(action, msg)
		case action == keymap.ToggleChrome:
			// The footer is the manager's own row, not the agent's: hiding
			// it from here gives the pane the rows back without leaving
			// the session to say so.
			return m, m.toggleChrome()
		case action == keymap.ToggleRail:
			// The list beside the pane is the manager's own columns, and
			// the same argument runs sideways: a session that wants the
			// width gets it without a trip back to the board.
			return m, m.toggleRail()
		case action == keymap.FoldRailDetails:
			m.toggleRailFold(railFoldDetails)
			return m, nil
		case action == keymap.FoldRailSystem:
			m.toggleRailFold(railFoldSystem)
			return m, nil
		case action == keymap.FoldRailSessions:
			m.toggleQueueFold(railFoldSessions)
			return m, nil
		case action == keymap.FoldRailReviews:
			m.toggleQueueFold(railFoldReviews)
			return m, nil
		case action == keymap.ExpandRecovery:
			m.toggleRecoveryExpanded()
			return m, nil
		case action == keymap.QuotaGraph:
			m.toggleQuotaGraph()
			return m, nil
		case action == keymap.Help:
			m.openHelp()
			return m, nil
		case action == keymap.QuickInput:
			m.openQuickMode()
			return m, nil
		case isScrollAction(action):
			// The pane scrolls for the operator with no wheel: a phone, or a
			// terminal that sends a swipe as arrows.
			return m, m.keyScrollFocus(scrollKindOf(action))
		}
	}
	key := forwardedKey(msg.Key())
	// Either arrow leaves at its own prompt edge, where the agent would do
	// nothing with it: Left at the head, Right at the end, and either one on
	// a dialog that spares the horizontal arrows. Triage still reads Right
	// as the drain on a finished session -- it hands over to the next one,
	// while Left is back, to the list, with the queue still armed. The
	// arrowsStay flag hands both arrows to the session instead.
	if bound && action == keymap.BackAtPrompt && key.Mod == 0 && !m.arrowsStay {
		if key.Code == tea.KeyRight && m.rightLeavesFocus(sess.ID, sess.Tool) {
			if m.reviewChatID == "" && m.triage && sess.Status == status.Finished {
				return m, m.handOverFocused(sess)
			}
			return m, m.leaveFocus()
		}
		if key.Code == tea.KeyLeft && m.leftLeavesFocus(sess.ID, sess.Tool) {
			return m, m.leaveFocus()
		}
	}
	// Whether a dialog is up for this key to answer, read before anything
	// below moves: once the key has landed the dialog is gone, and the
	// scrolled-back pane the next lines pull back to its live bottom was
	// showing history rather than where the key lands.
	keyAt := time.Now()
	selectionDialog := m.selectionDialogUp(sess.ID, sess.Tool)
	dialog := selectionDialog || sess.Status == status.Waiting || paneHasDialog(sess.Tool, m.preview)
	// A key that might answer the session arms a landing; whether it did is
	// for the session to show. Enter submits a composer line or picks a
	// dialog's row, and on a dialog a printable key can pick one too. A
	// modifier rules the key out: shift+enter and alt+enter are how every
	// agent CLI on the board takes a newline. Any other key means the
	// operator is still at work in the session, so an answer already
	// pending stops carrying them off it. See landing.go.
	arms := key.Mod == 0 && (key.Code == tea.KeyEnter || (selectionDialog && key.Text != ""))
	if !arms {
		m.keepLandingHere()
	}
	handsOver := arms && m.autoProceeds()
	// The terminal draws the caret, so a keystroke changes no drawn cell
	// through it: the frame on screen stands until the pane answers.
	quiet := true
	// Keystrokes land at the live bottom, so the view follows them there.
	var resume tea.Cmd
	if m.scrolledBack() {
		quiet = false
		m.focusScroll = 0
		resume = m.requestFocusRegion(sess.ID)
	}
	command, ok := focusKeyCommand(m.tmux.TargetName(sess.ID), msg)
	if !ok {
		return m, resume
	}
	// What the pane looked like before this key, which is what the chase
	// below measures the echo against. Read here rather than inside the
	// chase so it is unambiguously "before": the send is on this goroutine
	// and in order, and a baseline taken after it could already contain the
	// echo it is supposed to detect.
	//
	// Only when this key is arming a chase or an answer check. The baseline
	// is a forked capture, and so is every look the chase takes. A held key repeats faster
	// than a chase completes: one each would fork dozens of times a second,
	// which is the shape that pinned a core on the wheel. An answer needs a
	// fresh baseline even with a chase in flight: the preview may still show
	// the prompt from before the agent started working. A key that arms
	// nothing sets echoPending instead, and the chase already out lands a
	// trailing one for it -- so no character waits on a tick.
	baseline := ""
	chase := resume == nil && !m.focusChasing
	if chase || arms {
		baseline = m.echoBaseline(sess.ID)
		dialog = dialog || paneHasDialog(sess.Tool, baseline) || m.pickerUp(sess.Tool, baseline)
	}
	if !chase && resume == nil {
		m.echoPending = true
	}
	// Armed before the send, so every source it snapshots is from before
	// anything the key caused.
	var landing tea.Cmd
	if arms {
		landing = m.armLanding(sess, keyAt, extension.OperatorPane, "", dialog, handsOver, baseline)
	}
	m.poller.noteOperatorInputAt(sess.ID, keyAt)
	// SendRawAt takes the pooled pipe where there is one and forks where
	// there is not, so this is one write down a pipe the manager already
	// holds in the case that matters.
	if err := m.sendFocusKey(sess.ID, command); err != nil {
		m.errBar.text = err.Error()
		quiet = false
		// The key never reached the pane, so there is nothing to land or to
		// report.
		if arms {
			m.dropLanding(sess.ID)
			landing = nil
		}
	} else {
		text, name := focusKeyParts(key)
		m.notePaneInput(extension.PaneInput{SessionID: sess.ID, Text: text, Key: name, Dialog: dialog, Sends: arms, At: keyAt})
	}
	// The key is the pane's now, so start looking for what it did with it.
	// This is the whole echo path: no timer, no client, and no cost at all
	// on a pane nobody is typing into.
	m.noteFocusActivity()
	// A scrolled-back pane is being pulled back to its live bottom by this
	// very key, and the region read is what paints that; chasing the live
	// frame alongside it would race the two. That is the other half of what
	// chase already answers.
	var echo tea.Cmd
	if chase {
		echo = m.startChase(sess, baseline)
	}
	if quiet {
		m.frameUnchanged()
	}
	// Codex also uses Enter to complete text and advance nested pickers, so it
	// must wait for observed submission even on a composer-looking screen.
	// Dialog keys and slash commands can advance CLI pickers without submitting
	// a prompt, so only an ordinary composer Enter may hand over before the
	// answer is seen landing. Its check still runs and returns the session to
	// the queue if the answer never lands; see handOverOnEnter. A key that pulls
	// a scrolled-back pane to its live bottom was typed at history, not at the
	// prompt, and stays. The echo chase is dropped: its frames are for the pane
	// being left, and its captures would contend with the next pane's first one.
	codexEnter := key.Code == tea.KeyEnter && historyToolFormats(m.cfg)[sess.Tool] == search.ToolCodex
	if landing != nil && resume == nil && key.Code == tea.KeyEnter && !codexEnter && handsOver && !dialog && baseline != "" && !m.paneHasSlashCommand(sess.Tool, baseline) {
		if next := m.handOverOnEnter(sess, keyAt); next != nil {
			return m, tea.Batch(landing, next)
		}
	}
	return m, tea.Batch(resume, echo, landing)
}

// handleFocusPaste sends a bracketed paste into the focused pane through the
// tmux buffer: as raw key bytes its newlines would land as Enter presses and
// submit the agent's prompt.
func (m *Model) handleFocusPaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok {
		return m, m.leaveFocus()
	}
	m.keepLandingHere()
	quiet := true
	// Pasted text lands at the live bottom, so the view follows it there.
	var resume tea.Cmd
	if m.scrolledBack() {
		quiet = false
		m.focusScroll = 0
		resume = m.requestFocusRegion(sess.ID)
	}
	// The same "before this key" baseline the keystroke path takes, and for
	// the same reason: the frame on screen is not a reliable picture of the
	// pane once anything else has touched it.
	baseline := ""
	chase := resume == nil && !m.focusChasing
	if chase {
		baseline = m.echoBaseline(sess.ID)
	} else if resume == nil {
		m.echoPending = true
	}
	pastedAt := time.Now()
	m.poller.noteOperatorInputAt(sess.ID, pastedAt)
	if err := m.sendFocusPaste(sess.ID, msg.Content); err != nil {
		m.errBar.text = err.Error()
		quiet = false
	} else {
		dialog := sess.Status == status.Waiting || paneHasDialog(sess.Tool, m.preview)
		m.notePaneInput(extension.PaneInput{SessionID: sess.ID, Text: msg.Content, Paste: true, Dialog: dialog, At: pastedAt})
	}
	m.noteFocusActivity()
	var echo tea.Cmd
	if chase {
		echo = m.startChase(sess, baseline)
	}
	if quiet {
		m.frameUnchanged()
	}
	return m, tea.Batch(resume, echo)
}

// archiveFocused files the focused session away from inside its own pane, so
// a triage drain never has to go back to the list to be done with a session.
// Keep the focus origin so declining the dialog returns keys to the pane.
func (m *Model) archiveFocused(sess store.Session) (tea.Model, tea.Cmd) {
	target, ok := m.archiveConfirmFor(sess)
	if !ok {
		return m, nil
	}
	target.fromFocus = sess.ID
	return m.confirmArchive(target)
}
