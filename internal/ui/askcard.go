package ui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
)

// On a phone the board is one panel: the preview that shows a waiting
// session's question on a desk is not drawn, so the most common reason to
// open the board from a phone -- something is asking -- is the one thing the
// list does not say. The ask card is that question, under the list where the
// machine panels sit, with its choices lettered the way the hotkey menu
// letters them (a is 1 through e is 5) and each one a tap target.
//
// A tap arms a choice and a second tap on the same choice answers it. A
// phone tap is coarse, and the choices a dialog lines up are often the
// difference between "yes" and "yes, and don't ask again": one tap that
// lands a row off must not answer for the operator.

// askArmWindow is how long an armed choice waits for its second tap.
const askArmWindow = 4 * time.Second

// askCardPromptRows caps the question's own rows, so a long prompt leaves
// the choices, which are what gets tapped, on screen.
const askCardPromptRows = 3

// askArm is a choice tapped once, waiting for the tap that answers it.
type askArm struct {
	sessionID string
	choice    int
	option    string
	until     time.Time
}

// askCardDialog is the selected session's held dialog when the ask card may
// answer it: one question, single-choice, with the selection marker read.
// The rest -- a multi-select, a stepper of several questions, a dialog whose
// marker is not on screen -- is answered in the session's own pane.
func (m *Model) askCardDialog() (dialog.Dialog, bool) {
	if m.mode != modeList || !m.phoneKeys() {
		return dialog.Dialog{}, false
	}
	sess, ok := m.selected()
	if !ok || sess.Archived || sess.Status != status.Waiting || m.isShell(sess.Tool) {
		return dialog.Dialog{}, false
	}
	held, ok := dialog.Inspect(ansi.Strip(m.preview))
	if !ok || len(held.Options) == 0 || held.MultiSelect || held.Steps > 1 || held.Cursor == 0 {
		return dialog.Dialog{}, false
	}
	return held, true
}

// askCardLines is the card's rows at width: the question, then a row per
// choice that a tap can reach, then how to answer. nil when there is no
// question to show.
func (m *Model) askCardLines(width int) []contentLine {
	held, ok := m.askCardDialog()
	if !ok {
		return nil
	}
	sess, _ := m.selected()
	pad := spaces(railInset)
	room := width - railInset - 1
	if room < 12 {
		return nil
	}
	lines := []contentLine{{text: pad + keyStyle.Render("◆ ") + valueStyle.Render(textfmt.TruncateWidth(m.displayName(sess)+" asks", room-2, "…"))}}
	prompt := textfmt.Wrap(strings.Join(strings.Fields(held.Prompt), " "), room)
	// The prompt is everything the pane shows over the choices, which for an
	// edit or a command is the diff or the command before the question. The
	// question is last, so a long prompt keeps its tail.
	if len(prompt) > askCardPromptRows {
		prompt = prompt[len(prompt)-askCardPromptRows:]
		prompt[0] = textfmt.TruncateWidth("… "+prompt[0], room, "…")
	}
	for _, line := range prompt {
		lines = append(lines, contentLine{text: pad + valueStyle.Render(line)})
	}
	armed := m.askArmed()
	for i, option := range held.Options {
		if i >= len(choiceKeys) {
			break
		}
		n := i + 1
		letter := string(choiceKeys[i])
		label := strings.Join(strings.Fields(option), " ")
		style := legendLabelStyle
		if armed.choice == n && armed.sessionID == sess.ID {
			label = "tap again: " + label
			style = selectedTextStyle
		}
		text := pad + keyStyle.Render(letter) + "  " + style.Render(textfmt.TruncateWidth(label, room-3, "…"))
		lines = append(lines, contentLine{text: text, choice: n})
	}
	how := "tap twice to answer"
	if menu := m.tightCap(keymap.ContextList, keymap.QuickInput); menu != "" {
		how += " · " + menu + " then a–" + string(choiceKeys[min(len(held.Options), len(choiceKeys))-1])
	}
	lines = append(lines, contentLine{text: pad + subtleStyle.Render(textfmt.TruncateWidth(how, room, "…"))})
	return lines
}

// askArmed is the choice waiting for its second tap, or the zero arm once
// its window has passed.
func (m *Model) askArmed() askArm {
	if m.askArm.until.IsZero() || m.now().After(m.askArm.until) {
		return askArm{}
	}
	return m.askArm
}

// tapAskChoice answers a tap on the card's n-th choice: the first tap arms
// it, a second on the same choice within the window answers it.
func (m *Model) tapAskChoice(n int) tea.Cmd {
	held, ok := m.askCardDialog()
	if !ok || n < 1 || n > len(held.Options) {
		m.askArm = askArm{}
		return nil
	}
	sess, _ := m.selected()
	option := held.Options[n-1]
	armed := m.askArmed()
	if armed.sessionID != sess.ID || armed.choice != n || armed.option != option {
		m.askArm = askArm{sessionID: sess.ID, choice: n, option: option, until: m.now().Add(askArmWindow)}
		return m.armAskExpiry()
	}
	m.askArm = askArm{}
	// The answer is keyed against the pane as it is now, not the frame the
	// card was drawn from: a dialog that moved on since must not take the
	// keys meant for the old one.
	_, pane := m.dialogHold(sess)
	now, ok := dialog.Inspect(pane)
	if !ok || n > len(now.Options) || dialog.Compact(now.Options[n-1]) != dialog.Compact(option) {
		m.errBar.text = m.displayName(sess) + " is asking something else now — tap again to answer it"
		return nil
	}
	cmd, picked := m.pickChoice(sess, n)
	if !picked {
		m.errBar.text = m.displayName(sess) + "'s question has gone"
	}
	return cmd
}

// askArmExpiredMsg repaints the card once an armed choice's window ends, so
// "tap again" does not stay on screen promising an answer it will not give.
type askArmExpiredMsg struct{}

func (m *Model) armAskExpiry() tea.Cmd {
	return tea.Tick(askArmWindow, func(time.Time) tea.Msg { return askArmExpiredMsg{} })
}

// dropAskPromptRow takes one row off a card too tall for the rail: the
// question's last row, then the how-to row, and once only the heading and
// the choices are left, the choices from the bottom. Without its choices the
// card has nothing to tap, so it goes whole.
func dropAskPromptRow(card []contentLine) []contentLine {
	for i := len(card) - 1; i > 0; i-- {
		if card[i].choice == 0 && i+1 < len(card) && card[i+1].choice > 0 {
			return append(card[:i:i], card[i+1:]...)
		}
	}
	if last := card[len(card)-1]; last.choice == 0 && len(card) > 1 {
		return card[:len(card)-1]
	}
	if len(card) > 2 {
		return card[:len(card)-1]
	}
	return nil
}
