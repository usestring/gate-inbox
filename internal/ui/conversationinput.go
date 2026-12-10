package ui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/status"
)

// conversationFloor is the fewest rows of conversation worth drawing above a
// waiting session's dialog. Under it the dialog takes the pane: whoever is
// answering it has to see all of it, and the conversation is one answer away.
const conversationFloor = 6

func (m *Model) focusConversationRows(width, height int) []string {
	c := m.conversation
	c.liveStart, c.liveTop, c.liveCount = 0, 0, 0
	if m.mode != modeFocus || height <= 0 {
		return m.conversationRows(width, height)
	}
	live, start, full := m.conversationInteraction(width, height)
	if len(live) == 0 {
		return m.conversationRows(width, height)
	}
	room := height - len(live)
	var rows []string
	if !full && room > 0 {
		rows = m.conversationRows(width, room)
		for len(rows) < room {
			rows = append(rows, "")
		}
	}
	c.liveStart, c.liveTop, c.liveCount = start, len(rows), len(live)
	return append(rows, live...)
}

func (m *Model) conversationInteraction(width, height int) ([]string, int, bool) {
	sess, ok := m.selected()
	if !ok || m.preview == "" || m.pane.forID != sess.ID {
		return nil, 0, false
	}
	preview := m.displayPreview()
	raw, windowStart := paneWindow(preview, height, m.paneCaretRow())
	full := func() ([]string, int, bool) {
		return paneExact(preview, height, width, m.paneCaretRow()), windowStart, true
	}
	if m.engine == nil || !m.pane.cursor.ok {
		return full()
	}
	clean := ansi.Strip(m.preview)
	if state, matched := m.engine.RuleMatch(sess.Tool, clean); matched && state == status.Waiting {
		// A dialog is answered in the shortened conversation like anything
		// else, with its own rows under it, rather than replacing it with the
		// terminal. Only a dialog the board cannot place, or one too tall to
		// leave the conversation a row to be read in, takes the pane.
		if live, start, ok := m.paneDialog(sess.Tool, clean, raw, windowStart, width, height); ok {
			return live, start, false
		}
		return full()
	}
	rows := strings.Split(strings.TrimSuffix(clean, "\n"), "\n")
	caret := m.pane.cursor.y
	if caret < 0 || caret >= len(rows) {
		return full()
	}
	start := -1
	for y := caret; y >= max(0, caret-12); y-- {
		if _, input := m.engine.InputPrefix(sess.Tool, rows[y]); input {
			start = y
			continue
		}
		if start >= 0 || y < caret && strings.TrimSpace(rows[y]) == "" {
			break
		}
	}
	// Unknown overlays must stay actionable even when they have no composer marker.
	if start < 0 {
		return full()
	}
	if start > 0 && strings.Trim(rows[start-1], " ─━╭╮┌┐") == "" {
		start--
	}
	start = max(start, windowStart)
	live := raw[start-windowStart:]
	for i, row := range live {
		live[i] = expandPaneTabs(row, width)
	}
	return live, start, false
}

// paneDialog is the dialog a waiting pane is stopped on, and the capture row
// it starts on. ok is false when the board cannot place the dialog, or it is
// tall enough that the conversation would have nothing left to be read in.
func (m *Model) paneDialog(tool, clean string, raw []string, windowStart, width, height int) ([]string, int, bool) {
	top, ok := m.dialogRow(tool, clean)
	if !ok || top < windowStart {
		return nil, 0, false
	}
	start := top - windowStart
	// The rule a dialog opens on is its top edge, which the reading counts
	// from below: drawn with the dialog, the way the composer path takes the
	// rule above its marker, rather than left behind with the conversation.
	dialog := strings.Split(strings.TrimSuffix(clean, "\n"), "\n")
	if start > 0 && start <= len(dialog) && strings.Trim(dialog[start-1], " ─━╭╮┌┐") == "" {
		start--
	}
	if start >= len(raw) || len(raw)-start > height-conversationFloor {
		return nil, 0, false
	}
	live := make([]string, 0, len(raw)-start)
	for _, row := range raw[start:] {
		live = append(live, expandPaneTabs(row, width))
	}
	return live, top, true
}

// dialogRow is the row the pane's dialog starts on, read once per pane
// rather than once for every row the frame draws from it.
func (m *Model) dialogRow(tool, clean string) (int, bool) {
	c := &m.dialogTop
	if c.tool == tool && c.pane == clean {
		return c.row, c.ok
	}
	*c = dialogTop{tool: tool, pane: clean}
	c.row, c.ok = dialog.TopRow(tool, clean)
	return c.row, c.ok
}

// dialogTop is this pane's placement of the dialog it holds, kept for the
// width of one pane's paint.
type dialogTop struct {
	tool, pane string
	row        int
	ok         bool
}

func (m *Model) livePaneRow(row int) bool {
	if !m.showsConversation() {
		return true
	}
	c := m.conversation
	return m.mode == modeFocus && row >= c.liveTop && row < c.liveTop+c.liveCount
}

func (m *Model) conversationStream(width int) []string {
	sess, ok := m.selected()
	if !ok || m.preview == "" || m.pane.forID != sess.ID || m.engine == nil {
		return nil
	}
	clean := ansi.Strip(m.preview)
	if state, matched := m.engine.RuleMatch(sess.Tool, clean); matched && state == status.Waiting {
		return nil
	}
	raw := strings.Split(strings.TrimSuffix(clean, "\n"), "\n")
	end := len(raw)
	if live, start, full := m.conversationInteraction(width, len(raw)); !full && len(live) > 0 {
		end = start
	}
	for end > 0 && strings.TrimSpace(raw[end-1]) == "" {
		end--
	}
	height := m.previewPaneHeight()
	if m.pane.box.ok {
		height = m.pane.box.height
	}
	count := min(8, max(0, height/3-1), end)
	if count == 0 {
		return nil
	}
	rows := []string{mutedStyle.Render(previewLine("── Live output ──", width))}
	for _, row := range raw[end-count : end] {
		rows = append(rows, previewLine(expandPaneTabs(row, width), width))
	}
	return rows
}
