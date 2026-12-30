package ui

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/junegunn/fzf/src/algo"
	"github.com/junegunn/fzf/src/util"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/relayask"
)

// Quick Actions is the command palette for the current view. Typing filters
// its actions, and Enter runs the selected action through the view's dispatch.
//
// The list and PR details include key bindings. Review chat actions are
// available through the palette so the agent keeps its typing keys.

// quickActionsHidden are list actions the palette leaves out: cursor and
// scroll steps, which nobody runs by name, and the keys that only mean
// something as a held or repeated press.
var quickActionsHidden = map[keymap.Action]bool{
	keymap.CursorUp:        true,
	keymap.CursorDown:      true,
	keymap.CursorTop:       true,
	keymap.CursorBottom:    true,
	keymap.StepIn:          true,
	keymap.StepOut:         true,
	keymap.PreviewUp:       true,
	keymap.PreviewDown:     true,
	keymap.PreviewPageUp:   true,
	keymap.PreviewPageDown: true,
	keymap.PreviewTop:      true,
	keymap.PreviewBottom:   true,
	keymap.LegendPeek:      true,
	keymap.QuickActions:    true,
}

// quickActionsRecentMax is how many recently run actions lead an empty
// palette.
const quickActionsRecentMax = 5

type quickActions struct {
	input      textinput.Model
	cursor     int
	returnMode mode
	// recent is the actions run from here, newest first. It outlives the
	// palette closing so the next open starts on what was just used.
	recent []keymap.Action
}

type quickActionEntry struct {
	action keymap.Action
	key    string
	label  string
	// nativeRef is set on an entry that opens one live Codex approval; it is
	// the same reference the relay's paste action carries.
	nativeRef string
}

// openCodexApproval names the entries that open a live Codex approval. It is
// not a key binding: each entry is one session's dialog as the last pass saw
// it, and running one verifies the live pane before focusing it.
const openCodexApproval keymap.Action = "open_codex_approval"

// nativeApprovalEntries lists one entry per Codex session with a verified
// live approval, in board order, so the operator can open it by name instead
// of pasting the relayed action.
func (m *Model) nativeApprovalEntries() []quickActionEntry {
	if len(m.nativeApprovals) == 0 || m.actions.returnMode == modeFocus || m.reviewPageOpen() || m.onReviewsTab() {
		return nil
	}
	var out []quickActionEntry
	for _, sess := range m.sessions {
		approval := m.nativeApprovals[sess.ID]
		if approval == nil || sess.Archived {
			continue
		}
		out = append(out, quickActionEntry{
			action:    openCodexApproval,
			label:     fmt.Sprintf("Open Codex approval in %s (%d choices)", sess.Name, len(approval.Choices)),
			nativeRef: approval.Ref,
		})
	}
	return out
}

func (m *Model) openQuickActions() {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "type what you want to do"
	input.CharLimit = 80
	input.Focus()
	m.actions.input = input
	m.actions.cursor = 0
	m.errBar.text = ""
	m.actions.returnMode = m.mode
	m.mode = modeQuickActions
}

// quickActionEntries lists the actions available from the view that opened the palette.
func (m *Model) quickActionEntries() []quickActionEntry {
	if m.actions.returnMode == modeFocus {
		return m.reviewChatActions()
	}
	ctx := keymap.ContextList
	if m.reviewPageOpen() {
		ctx = keymap.ContextReviewPage
	}
	var out []quickActionEntry
	for _, binding := range m.km().Bindings(ctx) {
		if quickActionsHidden[binding.Action] || m.experimentHidden(binding.Action) || (ctx == keymap.ContextList && m.onReviewsTab() && !reviewsTabAllows[binding.Action]) {
			continue
		}
		out = append(out, quickActionEntry{
			action: binding.Action,
			key:    m.cap(ctx, binding.Action),
			label:  binding.Label,
		})
	}
	return out
}

// quickActionMatches narrows the entries to the query. Every word typed has to
// fuzzy match the label, the action's name or its key, and the best matches
// come first. An empty query lists everything, recently run actions first.
func (m *Model) quickActionMatches() []quickActionEntry {
	// A waiting approval leads the palette, ahead of recent actions.
	approvals := m.nativeApprovalEntries()
	entries := slices.Concat(approvals, m.quickActionEntries())
	query := strings.ToLower(strings.TrimSpace(m.actions.input.Value()))
	if query == "" {
		return slices.Concat(approvals, withRecentFirst(entries[len(approvals):], m.actions.recent))
	}
	type scored struct {
		entry quickActionEntry
		score int
	}
	var hits []scored
	for _, entry := range entries {
		if score, ok := quickActionScore(entry, query); ok {
			hits = append(hits, scored{entry, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := make([]quickActionEntry, len(hits))
	for i, hit := range hits {
		out[i] = hit.entry
	}
	return out
}

func quickActionScore(entry quickActionEntry, query string) (int, bool) {
	// A query that is the key itself ranks that action first: typing "n" to
	// check what n does should answer with n.
	exactKey := 0
	if strings.EqualFold(entry.key, query) {
		exactKey = 1 << 20
	}
	name := strings.ReplaceAll(string(entry.action), "_", " ")
	haystack := util.ToChars([]byte(strings.ToLower(entry.label + " " + name + " " + entry.key)))
	nameChars := util.ToChars([]byte(name))
	score := 0
	for _, term := range strings.Fields(query) {
		pattern := []rune(term)
		match, _ := algo.FuzzyMatchV2(false, false, true, &haystack, pattern, false, nil)
		if match.Start < 0 {
			if exactKey > 0 {
				return exactKey, true
			}
			return 0, false
		}
		score += match.Score
		// WHY: A label can mention another action's verb ("or fold the
		// group" on open); the action's own name is the stronger signal.
		if named, _ := algo.FuzzyMatchV2(false, false, true, &nameChars, pattern, false, nil); named.Start >= 0 {
			score += named.Score
		}
	}
	return score + exactKey, true
}

func withRecentFirst(entries []quickActionEntry, recent []keymap.Action) []quickActionEntry {
	if len(recent) == 0 {
		return entries
	}
	out := make([]quickActionEntry, 0, len(entries))
	for _, action := range recent {
		for _, entry := range entries {
			if entry.action == action {
				out = append(out, entry)
			}
		}
	}
	for _, entry := range entries {
		if !slices.Contains(recent, entry.action) {
			out = append(out, entry)
		}
	}
	return out
}

func (m *Model) handleQuickActionsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	matches := m.quickActionMatches()
	switch msg.String() {
	case "esc":
		m.mode = m.actions.returnMode
		return m, nil
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		if ref, ok := strings.CutPrefix(strings.TrimSpace(m.actions.input.Value()), relayask.OpenNativeApproval); ok {
			return m.openNativeApproval(ref)
		}
		if len(matches) == 0 {
			return m, nil
		}
		return m.runQuickAction(matches[min(m.actions.cursor, len(matches)-1)])
	case "up", "ctrl+p", "shift+tab":
		if len(matches) > 0 {
			m.actions.cursor = (m.actions.cursor - 1 + len(matches)) % len(matches)
		}
		return m, nil
	case "down", "ctrl+n", "tab":
		if len(matches) > 0 {
			m.actions.cursor = (m.actions.cursor + 1) % len(matches)
		}
		return m, nil
	}
	before := m.actions.input.Value()
	var cmd tea.Cmd
	m.actions.input, cmd = m.actions.input.Update(msg)
	if m.actions.input.Value() != before {
		m.actions.cursor = 0
	}
	return m, cmd
}

// runQuickAction closes the palette before dispatch so the action sees
// the same pane the operator opened it from.
func (m *Model) runQuickAction(entry quickActionEntry) (tea.Model, tea.Cmd) {
	if entry.nativeRef != "" {
		return m.openNativeApproval(entry.nativeRef)
	}
	m.mode = m.actions.returnMode
	m.rememberQuickAction(entry.action)
	m.reportAction(string(entry.action), "", extension.ViaPalette)
	m.errBar.text = ""
	fromChat := m.mode == modeFocus
	model, cmd := m.dispatchQuickAction(entry.action)
	if m.errBar.text == "" && !fromChat {
		if entry.key != "" {
			m.reportDone("next time press " + entry.key + " for " + string(entry.action))
		} else {
			m.reportDone(string(entry.action) + " has no key: bind one from the key map (" +
				m.cap(keymap.ContextList, keymap.Help) + ")")
		}
	}
	return model, cmd
}

func (m *Model) dispatchQuickAction(action keymap.Action) (tea.Model, tea.Cmd) {
	if m.mode == modeFocus {
		if r, ok := m.focusedReview(); ok {
			return m.reviewAction(r, action)
		}
		m.errBar.text = "review is no longer in the queue"
		return m, nil
	}
	if m.reviewPageOpen() {
		return m.handleReviewPageKey(action, true)
	}
	if action == keymap.RemoteSessions {
		return m, m.openRemoteSessions()
	}
	if model, cmd, answered := m.reviewsTabListAction(action); answered {
		return model, cmd
	}
	if action == keymap.JumpPane {
		m.openPanePicker()
		return m, nil
	}
	if jump, isJump := statusJumps[action]; isJump {
		return m.jumpToStatus(jump)
	}
	if model, cmd, answered := m.artifactRowAction(action, true); answered {
		return model, cmd
	}
	if model, cmd, answered := m.headRowAction(action, true); answered {
		return model, cmd
	}
	return m.runListAction(action, tea.KeyPressMsg{})
}

func (m *Model) rememberQuickAction(action keymap.Action) {
	recent := []keymap.Action{action}
	for _, previous := range m.actions.recent {
		if previous != action && len(recent) < quickActionsRecentMax {
			recent = append(recent, previous)
		}
	}
	m.actions.recent = recent
}

// quickActionsCardMaxWidth leaves room for the label and the action's name on
// one line without stretching across a wide terminal.
const quickActionsCardMaxWidth = 96

func (m *Model) viewQuickActions() string {
	width := quickActionsCardMaxWidth
	if m.width >= 28 && width > m.cardMaxWidth() {
		width = m.cardMaxWidth()
	}
	inner := cardInnerWidth(width)
	m.actions.input.SetWidth(max(4, inner-4))
	m.actions.input.SetCursor(m.actions.input.Position())

	matches := m.quickActionMatches()
	if m.actions.cursor >= len(matches) {
		m.actions.cursor = max(0, len(matches)-1)
	}
	var b strings.Builder
	// The phone layout marks the picked row with the same ❯, and two on
	// adjacent lines read as a double cursor; the palette also opens on :.
	prompt := "❯ "
	if m.phoneKeys() {
		prompt = ": "
	}
	b.WriteString(keyStyle.Render(prompt) + m.actions.input.View() + "\n\n")
	if _, ok := strings.CutPrefix(strings.TrimSpace(m.actions.input.Value()), relayask.OpenNativeApproval); ok {
		b.WriteString(valueStyle.Render("Open the exact Codex approval") + "\n")
		return m.cardSized(width, "▸ Quick actions", strings.TrimRight(b.String(), "\n"),
			[][2]string{{"↵", "verify and open"}, {"esc", "close"}})
	}
	if len(matches) == 0 {
		b.WriteString(mutedStyle.Render("no action matches") + "\n")
	}

	if m.phoneKeys() {
		return m.viewQuickActionsPhone(width, &b, matches)
	}
	keyColumn := 0
	for _, entry := range matches {
		keyColumn = max(keyColumn, textfmt.Width(entry.key))
	}
	if keyColumn > 0 || m.actions.returnMode != modeFocus {
		keyColumn = max(keyColumn, 1) + 2
	}
	nameColumn := 0
	for _, entry := range matches {
		nameColumn = max(nameColumn, textfmt.Width(string(entry.action)))
	}
	labelColumn := inner - 2 - keyColumn - nameColumn - 2
	if labelColumn < 16 {
		// Too narrow for the name: the label is what says what the row does.
		nameColumn = 0
		labelColumn = inner - 2 - keyColumn
	}

	rows := max(3, min(14, m.height-12))
	start := 0
	if m.actions.cursor >= rows {
		start = m.actions.cursor - rows + 1
	}
	end := min(len(matches), start+rows)
	// The input and the blank line under it come first, then one line per
	// match in the window.
	m.tapQuickActionRows(matches, start, end)
	for i := start; i < end; i++ {
		entry := matches[i]
		selected := i == m.actions.cursor
		marker := "  "
		label := mutedStyle
		if selected {
			marker = keyStyle.Render("❯ ")
			label = valueStyle
		}
		key := entry.key
		keyText := keyStyle.Render(key)
		if key == "" {
			keyText = subtleStyle.Render("—")
		}
		line := marker
		if keyColumn > 0 {
			line += padRight(keyText, keyColumn)
		}
		line += padRight(label.Render(textfmt.TruncateWidth(entry.label, max(1, labelColumn), "…")), labelColumn)
		if nameColumn > 0 {
			line += "  " + subtleStyle.Render(string(entry.action))
		}
		b.WriteString(line + "\n")
	}
	if hidden := len(matches) - end; hidden > 0 {
		b.WriteString(subtleStyle.Render("  … "+strconv.Itoa(hidden)+" more") + "\n")
	}
	return m.cardSized(width, "▸ Quick actions", strings.TrimRight(b.String(), "\n"),
		[][2]string{{"type", "filter"}, {"↑↓", "pick"}, {"↵", "run"}, {"esc", "close"}})
}

// tapQuickActionRows registers the window of matches shown as tap targets.
// The input and the blank line under it come first, then one line per match.
// A second tap runs the action, unless it is one a tap never runs.
func (m *Model) tapQuickActionRows(matches []quickActionEntry, start, end int) {
	items := map[int]int{}
	for i := start; i < end; i++ {
		items[2+i-start] = i
	}
	m.tapModalRows(modalRows{items: items, selected: m.actions.cursor, pick: func(i int) { m.actions.cursor = i },
		again: func(int, string) string {
			if entry := matches[min(m.actions.cursor, len(matches)-1)]; m.tapRefusedAction(entry.action, entry.key) {
				return ""
			}
			return "enter"
		}})
}
