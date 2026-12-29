// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/snippets"
)

// openQuickMode docks the hotkey menu under the preview. It has no input:
// every row is a snippet, and the key beside it sends that snippet. Free
// text is the focused session's job, where the operator is typing into the
// agent itself.
//
// From inside a focused session the same menu answers that session, so the
// snippets are one key away without leaving the pane. fromFocus remembers
// which session the menu belongs to; the list cursor it would otherwise
// follow is not what is on screen there.
func (m *Model) openQuickMode() {
	m.errBar.text = ""
	m.quick = quickState{active: true, fromFocus: m.mode == modeFocus, closeAfterSend: m.quickCloseAfterSend()}
	// Reopening Respond can recover a draft after a short prefetch expired.
	if sess, ok := m.selected(); ok {
		if entry := m.repliesFor(sess); entry != nil && entry.cancel == nil && entry.options[0] == "" {
			delete(m.replies.entries, sess.ID)
		}
	}
}

// handleQuickKey gives both docked menus the same precedence: menu controls,
// bare selections, then shortcuts on the screen beneath the menu.
func (m *Model) handleQuickKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	context := keymap.ContextList
	if m.quick.fromFocus {
		context = keymap.ContextFocus
	}
	name := keyName(msg)
	binding := msg
	if binding.Mod&^tea.ModShift != 0 {
		binding.Text = ""
	}
	action, bound := m.sideAction(context, binding)
	if bound && action == keymap.QuickInput {
		if m.quick.launch {
			m.quick.launch = false
		} else {
			m.openLaunchSnippets()
		}
		return m, nil
	}
	if name == "esc" {
		m.closeQuickMode()
		return m, nil
	}
	if m.quick.launch {
		switch name {
		case "enter", "ctrl+y":
			// A launch needs a snippet key. Ctrl+Y remains reserved for
			// snippet suggestions while switching between the menus.
			return m, nil
		}
		if menuPassesThrough(msg) {
			if bound {
				return m.passPastMenu(msg)
			}
			return m, nil
		}
		snip, ok := m.launchSnips.Get(name)
		if !ok {
			return m, nil
		}
		m.closeQuickMode()
		return m.launchSnippet(snip)
	}
	return m.handleSendSnippetKey(msg, name, action)
}

func (m *Model) handleSendSnippetKey(msg tea.KeyPressMsg, name string, action keymap.Action) (tea.Model, tea.Cmd) {
	switch action {
	case keymap.ToggleConversation:
		return m, m.toggleConversation()
	case keymap.Rescind:
		if m.canRescindLatestSubmission() {
			return m.rescindLatestSubmission()
		}
	}
	send := m.sendSnippetToSelected
	if m.quick.fromFocus {
		send = m.sendSnippetToFocused
	}
	if entry := m.replyMenuEntry(); entry != nil && entry.options[0] != "" {
		for i, key := range m.replyKeys() {
			if key != "" && key == name {
				m.closeQuickMode()
				return send(snippets.Snippet{Text: entry.options[i], AutoSubmit: new(false)})
			}
		}
	}
	if name == "ctrl+y" {
		insert := func(text string) (tea.Model, tea.Cmd) {
			return send(snippets.Snippet{Text: text, AutoSubmit: new(false)})
		}
		if model, cmd, handled := m.acceptNextStep(insert); handled {
			return model, cmd
		}
		if candidates := m.autoSuggestions(); len(candidates) > 0 {
			model, cmd := insert(candidates[0])
			m.quick.suggestions = nil
			m.autoSuggestSeq++
			return model, cmd
		}
		// Ctrl+Y is reserved here even with no suggestion. On the list it
		// would change the CLI filter and move the menu's target.
		return m, nil
	}
	if !m.quick.fromFocus {
		switch name {
		case "up":
			return m, m.moveCursor(-1)
		case "down":
			return m, m.moveCursor(1)
		}
		// A phone's ask card answering a form takes its letters and enter
		// ahead of the pane's own choices: see askcard.go.
		if cmd, ok := m.askCardKey(name); ok {
			return m, cmd
		}
	}
	if menuPassesThrough(msg) {
		return m.passPastMenu(msg)
	}

	if choice := choiceFor(name); choice != 0 {
		if sess, ok := m.selected(); ok {
			if cmd, picked := m.pickChoice(sess, choice); picked {
				if m.quick.fromFocus {
					m.noteFocusActivity()
				}
				return m, cmd
			}
		}
	}
	if snip, ok := m.menuSnippetFor(name); ok {
		if m.quick.closeAfterSend {
			m.closeQuickMode()
		}
		return send(snip)
	}
	if m.quick.fromFocus {
		m.noteQuickBlocked(msg)
	}
	return m, nil
}

// menuSnippetFor reads a key pressed in the menu as the snippet it names:
// the menu is the one place a bare key is free to mean a snippet, because
// nothing else there is listening for it.
func (m *Model) menuSnippetFor(key string) (snippets.Snippet, bool) {
	for _, snip := range m.snips.Snippets {
		if snip.Key == key {
			return snip, true
		}
	}
	return snippets.Snippet{}, false
}

// quickCloseAfterSend reports whether the hotkey menu should dismiss itself
// once a snippet is sent. Staying open is the default; a stored "close"
// choice opts in. A store error is surfaced but still yields the default.
func (m *Model) quickCloseAfterSend() bool {
	chosen, err := m.store.Setting(quickCloseSetting)
	if err != nil {
		m.errBar.text = "reading hotkey menu setting: " + err.Error()
		return false
	}
	return chosen == "close"
}

// menuPassesThrough reports whether a key the menu did not claim belongs to
// the screen below it. A snippet is bound to a bare key, so the menu keeps
// every bare printable key, space included: one that names no snippet may be
// a mistyped one, and sending it to the pane would type a stray letter.
// The menu may forward named keys or chords according to its purpose. A
// launch menu forwards board bindings and a send menu also allows pane input.
func menuPassesThrough(msg tea.KeyPressMsg) bool {
	key := msg.Key()
	if key.Mod&^tea.ModShift != 0 {
		return true
	}
	name := msg.String()
	if name == "space" {
		return false
	}
	r := []rune(name)
	return len(r) != 1 || !unicode.IsPrint(r[0])
}

// passPastMenu gives the underlying screen one chance to act. Keep the menu
// across list and focus navigation, where it can follow the current session.
// Reviews shares modeList, so matching the mode alone would leave a hidden
// menu intercepting keys meant for the review queue.
func (m *Model) passPastMenu(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	held := m.quick
	m.closeQuickMode()
	model, cmd := m.handleScreenKey(msg)
	m.restoreQuickMode(held)
	return model, cmd
}

func (m *Model) restoreQuickMode(menu quickState) {
	if menu.active && !m.quick.active && m.canDockSnippetMenu() {
		m.quick = menu
		m.quick.fromFocus = m.mode == modeFocus
	}
}

func (m *Model) closeQuickMode() {
	m.clearQuickBlockedNotice()
	m.quick = quickState{}
}

func (m *Model) canDockSnippetMenu() bool {
	return (m.mode == modeList || m.mode == modeFocus) &&
		!m.onReviewsTab() && !m.searching && !m.split.resizeMode && !m.legendPeek.visible
}

func (m *Model) noteQuickBlocked(msg tea.KeyPressMsg) {
	if r := []rune(msg.String()); len(r) != 1 || !unicode.IsPrint(r[0]) {
		return
	}
	if _, bound := m.action(keymap.ContextFocus, msg); bound {
		return
	}
	m.errBar.text = "hotkey menu is open — esc closes it to type"
}

func (m *Model) clearQuickBlockedNotice() {
	if strings.HasPrefix(m.errBar.text, "hotkey menu is open") {
		m.errBar.text = ""
	}
}
