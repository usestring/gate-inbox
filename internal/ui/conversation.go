package ui

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/resumecheck"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

type conversationView struct {
	targets map[string]search.Target
	locator *search.Locator
	// transcripts follows the selected row's file forward, so a tick on a
	// live session costs its new bytes and coming back to a row costs one
	// stat. See search.TranscriptReader.
	transcripts *search.TranscriptReader
	busy        bool
	// truncated reports that the conversation begins earlier than what the
	// read holds, which the pane says rather than pretending the file opens
	// where the screen does.
	truncated        bool
	pendingKey       string
	key, stamp       string
	messages         []search.Message
	activity         map[int]string
	usage            search.TokenUsage
	err              error
	stoppedWhy       string
	opening          string
	offset           int
	lines            []string
	starts           []int
	activityRows     map[int]string
	expandedActivity string
	width, theme     int
	dirty            bool
	compact          bool
	liveStart        int
	liveTop          int
	liveCount        int
	// hovered is the group expanded under the pointer in compact mode,
	// -1 when none.
	hovered int
}

type conversationTickMsg struct{}
type conversationMsg struct {
	key, stamp string
	messages   []search.Message
	activity   map[int]string
	usage      search.TokenUsage
	err        error
	unchanged  bool
	// truncated reports a conversation older than the read holds.
	truncated  bool
	stoppedWhy string
	opening    string
}

func conversationTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return conversationTickMsg{} })
}

func (m *Model) showsConversation() bool {
	sess, ok := m.selected()
	if m.conversation == nil || !ok || m.isShell(sess.Tool) {
		return false
	}
	if m.mode == modeList || m.mode == modeRename {
		return true
	}
	// Focused, the pane belongs to the agent, but the focused-view setting
	// can keep the conversation on screen instead until F3 asks for the
	// terminal back. See focusview.go.
	return m.mode == modeFocus && m.focusView == focusViewConversation
}

func conversationKey(id, agentID string) string { return id + "\x00" + agentID }

// conversationLoaded reports whether the conversation on hand is the
// selected row's own.
func (m *Model) conversationLoaded() bool {
	sess, ok := m.selected()
	return ok && m.conversation != nil && m.conversation.key == m.conversationIdentity(sess)
}

func (m *Model) conversationIdentity(sess store.Session) string {
	id := sess.AgentSessionID
	if id == "" && sess.TmuxPaneID != "" {
		id = m.conversation.targets[sess.ID].AgentID
	}
	return conversationKey(sess.ID, id)
}

// conversationTarget finds sess's transcript off the event loop. What it
// reads from the model is taken now, on the loop.
func (m *Model) conversationTarget(sess store.Session, locator *search.Locator) func() (search.Target, bool) {
	matched := m.conversation.targets[sess.ID]
	tool := historyToolFormats(m.cfg)[sess.Tool]
	if tool == "" {
		tool = sess.Tool
	}
	return func() (search.Target, bool) {
		target, ok := locator.Target(sess.ID, tool, sess.Cwd, sess.AgentSessionID)
		if !ok && sess.AgentSessionID == "" && sess.TmuxPaneID != "" && matched.AgentID != "" {
			return matched, true
		}
		return target, ok
	}
}

// transcriptReader is the conversation view's transcript reader, created on
// first use so a conversationView a test built by hand needs no wiring.
func (m *Model) transcriptReader() *search.TranscriptReader {
	if m.conversation.transcripts == nil {
		m.conversation.transcripts = search.NewTranscriptReader()
	}
	return m.conversation.transcripts
}

func (m *Model) readConversation() tea.Cmd {
	if !m.showsConversation() {
		return m.readTokenUsage()
	}
	sess, _ := m.selected()
	c := m.conversation
	key := m.conversationIdentity(sess)
	// A read for this very row is already out; a read for a row the cursor
	// has since left is superseded rather than blocking the new one. The
	// guard is per row, not per view: a cursor walk must be free to fetch
	// the row it lands on without waiting out the one before it.
	if c.busy && c.pendingKey == key {
		return nil
	}
	c.busy = true
	c.pendingKey = key
	locate := m.conversationTarget(sess, c.locator)
	reader := m.transcriptReader()
	previousKey, previousStamp := c.key, c.stamp
	database := opencodeDBPath()
	replacement, superseded := m.supersededBy(sess)
	tool := m.cfg.Tools[sess.Tool]
	return func() tea.Msg {
		msg := conversationMsg{key: key}
		if sess.Status == status.Dead {
			msg.stamp = status.Dead + ";"
			msg.stoppedWhy = classifyEnd(sess, m.loadEndEvidence()).why
			if superseded {
				msg.stoppedWhy = "conversation is running in " + replacement.Name
			}
		}
		target, ok := locate()
		if !ok {
			if sess.Status == status.Dead {
				if sess.AgentSessionID == "" {
					msg.err = fmt.Errorf("no conversation ID was recorded for this session")
				} else if gone := resumecheck.MissingTranscript(sess.Tool, tool, sess); gone != nil {
					msg.err = gone
					msg.stoppedWhy = "conversation transcript was deleted"
				} else {
					msg.err = fmt.Errorf("no saved %s conversation was found for the recorded ID", sess.Tool)
				}
			}
			return msg
		}
		paths := []string{target.Path}
		if target.Tool == search.ToolOpenCode {
			paths = []string{database, database + "-wal"}
		}
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				if path == database+"-wal" && os.IsNotExist(err) {
					continue
				}
				msg.err = err
				return msg
			}
			msg.stamp += fmt.Sprintf("%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
		}
		if key == previousKey && msg.stamp == previousStamp {
			msg.unchanged = true
			return msg
		}
		var retryActivity bool
		var conv search.Transcript
		conv, msg.activity, retryActivity, msg.err = readConversationActivity(reader, m.store, sess.ID, target, database)
		msg.messages, msg.truncated = conv.Messages, conv.Truncated
		if retryActivity {
			msg.stamp = ""
		}
		if sess.Status == status.Dead && target.Tool != search.ToolOpenCode && msg.err == nil {
			if prompts, err := search.ReadFirstPrompts(target, 1); err == nil && len(prompts) > 0 {
				msg.opening = prompts[0]
			}
		}
		msg.usage = search.ReadTokenUsage(target)
		return msg
	}
}

func (m *Model) applyConversation(msg conversationMsg) {
	c := m.conversation
	if c == nil {
		return
	}
	// Only the read this view is still waiting on clears the pending mark. A
	// frame for a row the cursor has since left must not: it would release
	// the preload the new row is still owed, and the retention that keeps
	// the last conversation on screen reads the mark to know a fetch is out.
	if msg.key == c.pendingKey {
		c.busy, c.pendingKey = false, ""
	}
	sess, ok := m.selected()
	if !ok || msg.key != m.conversationIdentity(sess) {
		return
	}
	c.stoppedWhy = msg.stoppedWhy
	if msg.unchanged {
		return
	}
	c.opening = msg.opening
	if c.key != msg.key {
		c.offset, c.lines, c.starts = 0, nil, nil
		c.hovered, c.expandedActivity = -1, ""
	}
	m.sel = focusSelection{}
	c.key, c.stamp, c.messages, c.err = msg.key, msg.stamp, msg.messages, msg.err
	c.activity, c.usage, c.truncated = msg.activity, msg.usage, msg.truncated
	if msg.err != nil {
		c.stamp = ""
	}
	if len(c.messages) == 0 || c.hovered >= len(c.messages) {
		c.hovered = -1
	}
	c.dirty = true
}

func (c *conversationView) wrapped(width int) []string {
	if !c.dirty && c.width == width && c.theme == renderGen {
		return c.lines
	}
	oldHeight := len(c.lines)
	c.lines, c.starts, c.activityRows = nil, nil, nil
	// You renders in the errored (red) tone against the assistant's teal
	// accent: Accent vs Accent2 differed only in the blue channel and read
	// as the same box. Sequential turns from one speaker share one box.
	userStyle := newFastStyle(lipgloss.NewStyle().Foreground(colorErrored).Bold(true))
	type convoGroup struct {
		role     string
		label    string
		style    fastStyle
		texts    []string
		activity string
	}
	var groups []convoGroup
	// The pane opens on a session's last turns. Say so where the conversation
	// first appears, so the top of the screen is never mistaken for the top of
	// the transcript.
	if c.truncated {
		c.lines = append(c.lines, mutedStyle.Render(textfmt.TruncateWidth("… older turns not held here", width, "…")))
	}
	for i, message := range c.messages {
		if activity, ok := c.activity[i]; ok {
			if n := len(groups); n > 0 && groups[n-1].role == "activity" {
				groups[n-1].texts = append(groups[n-1].texts, message.Text)
				continue
			}
			groups = append(groups, convoGroup{role: "activity", style: mutedStyle, texts: []string{message.Text}, activity: activity})
			continue
		}
		label, style := "Assistant", sectionStyle
		switch message.Role {
		case "user":
			label, style = "You", userStyle
		case "error":
			label, style = "Error", userStyle
		}
		if n := len(groups); n > 0 && groups[n-1].role == message.Role {
			groups[n-1].texts = append(groups[n-1].texts, message.Text)
			continue
		}
		groups = append(groups, convoGroup{role: message.Role, label: label, style: style, texts: []string{message.Text}})
	}
	for gi, group := range groups {
		isActivity := group.role == "activity"
		c.starts = append(c.starts, len(c.lines))
		if isActivity {
			if c.activityRows == nil {
				c.activityRows = make(map[int]string)
			}
			c.activityRows[len(c.lines)] = group.texts[0]
			expanded := !c.compact || c.expandedActivity == group.texts[0]
			label := "▸ Agent activity"
			if expanded {
				label = "▾ Agent activity"
			}
			if len(group.texts) > 1 {
				label += fmt.Sprintf(" (%d updates)", len(group.texts))
			}
			if !expanded {
				summary := label + " · " + textfmt.OneLine(ansi.Strip(group.activity))
				c.lines = append(c.lines, mutedStyle.Render(textfmt.TruncateWidth(summary, width, "…")))
				continue
			}
			group.label = label
		}
		inner := max(1, width-4)
		text := strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if r != '\n' && unicode.IsControl(r) {
				return -1
			}
			return r
		}, ansi.Strip(strings.Join(group.texts, "\n\n")))
		heading := textfmt.TruncateWidth(" "+group.label+" ", max(1, width-2), "")
		c.lines = append(c.lines, group.style.Render("╭"+heading+strings.Repeat("─", max(0, width-2-textfmt.Width(heading)))+"╮"))
		messageLines := markdownLines(text, inner)
		// Shortened mode keeps every older group to four lines. The newest
		// group stays full, as does whichever group the pointer is over.
		if c.compact && !isActivity && len(messageLines) > 4 && gi != len(groups)-1 && gi != c.hovered {
			messageLines = append(messageLines[:4:4], mutedStyle.Render(textfmt.TruncateWidth(fmt.Sprintf("… %d more lines", len(messageLines)-4), inner, "…")))
		}
		for _, line := range messageLines {
			c.lines = append(c.lines, group.style.Render("│")+" "+padRight(line, inner)+" "+group.style.Render("│"))
		}
		c.lines = append(c.lines, group.style.Render("╰"+strings.Repeat("─", max(0, width-2))+"╯"), "")
	}
	if c.offset > 0 && c.width == width {
		c.offset += max(0, len(c.lines)-oldHeight)
	}
	c.width, c.theme, c.dirty = width, renderGen, false
	return c.lines
}

func (m *Model) conversationLines(width, height int) []contentLine {
	m.pane.box = paneBox{x: m.paneOriginX(), y: m.listChromeRows() + m.previewBodyOffset, width: width, height: height, ok: true}
	rows := m.linkedPaneRows(m.focusConversationRows(width, height), width)
	lines := make([]contentLine, 0, height)
	m.paneRows.begin()
	for i, row := range rows {
		lines = append(lines, contentLine{text: m.renderPaneRow(i, row, width), raw: true})
	}
	return lines
}

func (m *Model) conversationRows(width, height int) []string {
	c := m.conversation
	sess, _ := m.selected()
	identity := m.conversationIdentity(sess)
	var rows []string
	switch {
	case c.key == identity:
		rows = c.wrapped(width)
	case c.busy && sess.Status != status.Dead:
		// A read for the newly selected row is in flight. Keep the last
		// conversation on screen rather than flashing the empty placeholder
		// the key mismatch would draw: it is replaced by the new row's own
		// messages the moment the read lands. The read rides the cursor
		// move itself (see settleCursor), so this window is a message hop
		// rather than the next conversation tick.
		rows = c.wrapped(width)
	}
	rows = m.withQuestionCard(rows, width, height)
	if len(rows) == 0 {
		text := "No user-facing messages yet. Open the terminal to interact."
		if sess.Status == status.Dead {
			text = "No user-facing messages were found in the saved conversation."
			if c.key != identity {
				text = "Loading saved conversation…"
			}
		}
		if c.key == identity && c.err != nil {
			text = "Conversation unavailable: " + c.err.Error()
		}
		return m.withWorkingRow([]string{mutedStyle.Render(textfmt.TruncateWidth(text, width, "…"))}, width)
	}
	rows = m.withWorkingRow(rows, width)
	c.offset = min(c.offset, max(0, len(rows)-height))
	end := len(rows) - c.offset
	working := m.conversationWorking()
	if working {
		end--
		height--
	}
	start := max(0, end-height)
	visible := rows[start:end]
	if working {
		visible = append(visible[:len(visible):len(visible)], rows[len(rows)-1])
	}
	return visible
}

func (m *Model) conversationWorking() bool {
	sess, ok := m.selected()
	return ok && sess.Status == status.Working && m.showsConversation()
}

// withWorkingRow copies rows rather than appending in place: they are the
// wrapped cache, and the spinner frame changes on every loader tick.
func (m *Model) withWorkingRow(rows []string, width int) []string {
	if !m.conversationWorking() {
		return rows
	}
	sess, _ := m.selected()
	frame := statusTint(status.Working, startupFrames[m.startupPhase%len(startupFrames)])
	// A muted row wears the mute mark here as it does everywhere else; a
	// spinner beside "muted" would say the row is two things at once.
	if sess.Muted {
		frame = m.displayStatusText(sess, m.displayStatusGlyph(sess))
	}
	text := m.displayStatusLabel(sess) + " · " + relSince(lastActivity(sess))
	row := frame + " " + mutedStyle.Render(textfmt.TruncateWidth(text, max(1, width-2), "…"))
	out := append(rows[:len(rows):len(rows)], m.conversationStream(width)...)
	return append(out, row)
}

func (m *Model) conversationBody(width int) []string {
	return m.withWorkingRow(m.withQuestionCard(m.conversation.wrapped(width), width, m.previewPaneHeight()), width)
}

// withQuestionCard copies rows for the same reason withWorkingRow does: they
// are the wrapped cache.
func (m *Model) withQuestionCard(rows []string, width, height int) []string {
	// A focused waiting session draws the pane's own dialog under the
	// conversation, so a card of the same question would say it twice.
	if m.dialogUnderTranscript() {
		return rows
	}
	card := m.previewQuestions(width, height)
	if len(card) == 0 {
		card = m.previewSingleClaudeQuestion(width, height)
	}
	if len(card) == 0 {
		return rows
	}
	return append(rows[:len(rows):len(rows)], card...)
}

// dialogUnderTranscript reports whether the pane's own dialog is drawn under
// the conversation, which is what a focused session stopped on a question
// shows. See conversationinput.go.
func (m *Model) dialogUnderTranscript() bool {
	if m.engine == nil || m.mode != modeFocus || m.focusView != focusViewConversation || m.preview == "" {
		return false
	}
	sess, ok := m.selected()
	if !ok || m.pane.forID != sess.ID {
		return false
	}
	clean := ansi.Strip(m.preview)
	if state, matched := m.engine.RuleMatch(sess.Tool, clean); !matched || state != status.Waiting {
		return false
	}
	_, ok = m.dialogRow(sess.Tool, clean)
	return ok
}

func (m *Model) toggleConversation() tea.Cmd {
	if m.mode == modeFocus {
		// Focused, F3 switches between the conversation and the terminal
		// itself rather than between the conversation's two densities: the
		// choice is the focused-view setting, so a deliberate toggle sticks
		// past this visit. Shells have no conversation to show.
		sess, ok := m.selected()
		if !ok || m.isShell(sess.Tool) {
			return nil
		}
		value := focusViewTerminal
		if m.focusView != focusViewConversation {
			value = focusViewConversation
		}
		m.focusView = value
		if m.conversation != nil {
			m.conversation.hovered, m.conversation.dirty = -1, true
		}
		return m.deferSetting(focusViewSetting, value)
	}
	if !m.showsConversation() {
		return nil
	}
	c := m.conversation
	c.compact, c.dirty, c.offset, c.hovered, c.expandedActivity = !c.compact, true, 0, -1, ""
	m.sel = focusSelection{}
	return nil
}

func (m *Model) conversationToggleLabel() string {
	if m.conversation != nil && m.conversation.compact {
		return "full view"
	}
	return "shorten"
}

// focusConversationLabel names what F3 reaches for from inside a focused
// session -- the other side of the focused-view setting.
func (m *Model) focusConversationLabel() string {
	if m.focusView == focusViewConversation {
		return "terminal"
	}
	return "conversation"
}

func (m *Model) scrollConversation(lines int) tea.Cmd {
	c := m.conversation
	rows := m.conversationBody(m.previewPaneWidth())
	height := m.previewPaneHeight()
	if m.pane.box.ok {
		height = m.pane.box.height
	}
	c.offset = min(max(0, c.offset-lines), max(0, len(rows)-height))
	// Scrolling moves the text under a still pointer, so the hovered group
	// would no longer sit under it. Drop it until the pointer moves again.
	if c.hovered != -1 {
		c.hovered, c.dirty = -1, true
	}
	return nil
}

// updateConversationHover expands the shortened group under the pointer,
// reporting whether anything changed. Terminal coordinates map onto the
// same windowed rows the paint used, so the hovered group is the one the
// operator actually sees there. The newest group is already full and the
// question card and spinner own no group, so hovering those clears.
func (m *Model) updateConversationHover(x, y int) bool {
	c := m.conversation
	if c == nil {
		return false
	}
	clear := func() bool {
		if c.hovered != -1 {
			c.hovered, c.dirty = -1, true
			return true
		}
		return false
	}
	if !m.showsConversation() || !c.compact {
		return clear()
	}
	lineIdx := m.conversationLineAt(x, y)
	if lineIdx < 0 {
		return clear()
	}
	group := -1
	for i, s := range c.starts {
		if s <= lineIdx {
			group = i
		} else {
			break
		}
	}
	if group < 0 || group == len(c.starts)-1 || c.activityRows[c.starts[group]] != "" {
		return clear()
	}
	if group == c.hovered {
		return false
	}
	c.hovered, c.dirty = group, true
	return true
}

// toggleConversationActivity handles only the activity heading. Text in the
// expanded box still participates in the pane's normal selection gestures.
func (m *Model) toggleConversationActivity(x, y int) bool {
	c := m.conversation
	if !m.showsConversation() || !c.compact {
		return false
	}
	sess, _ := m.selected()
	if c.key != m.conversationIdentity(sess) {
		return false
	}
	row := m.conversationLineAt(x, y)
	text := c.activityRows[row]
	if text == "" {
		return false
	}
	if c.expandedActivity == text {
		c.expandedActivity = ""
	} else {
		c.expandedActivity = text
	}
	c.hovered, c.dirty = -1, true
	m.clearSelection()
	return true
}

// conversationLineAt maps the painted window back to a transcript row. The
// live pane, cards, and spinner do not own conversation rows.
func (m *Model) conversationLineAt(x, y int) int {
	c := m.conversation
	box := m.pane.box
	if !box.ok || box.width <= 0 || box.height <= 0 ||
		x < box.x || x >= box.x+box.width || y < box.y || y >= box.y+box.height {
		return -1
	}
	height := box.height
	if m.mode == modeFocus && c.liveCount > 0 {
		height = c.liveTop
		if y-box.y >= height {
			return -1
		}
	}
	body := m.withWorkingRow(m.withQuestionCard(c.wrapped(box.width), box.width, height), box.width)
	offset := min(c.offset, max(0, len(body)-height))
	end := len(body) - offset
	if m.conversationWorking() {
		end--
		height--
		if y-box.y >= height {
			return -1
		}
	}
	start := max(0, end-height)
	lineIdx := start + (y - box.y)
	if lineIdx < 0 || lineIdx >= end || lineIdx >= len(c.lines) {
		return -1
	}
	return lineIdx
}

func (m *Model) stoppedConversationHeader(width int) []string {
	sess, ok := m.selected()
	if !ok || sess.Status != status.Dead || !m.showsConversation() {
		return nil
	}
	c := m.conversation
	why := "agent is no longer running"
	if c.key == m.conversationIdentity(sess) && c.stoppedWhy != "" {
		why = c.stoppedWhy
	}
	rows := []string{"Stopped · " + why, "Engine: " + sess.Tool + " · last active " + relSince(lastActivity(sess))}
	if sess.AgentSessionID != "" {
		rows = append(rows, "Conversation: "+sess.AgentSessionID)
	}
	if c.key == m.conversationIdentity(sess) && c.opening != "" {
		rows = append(rows, "Started with: "+strings.Join(strings.Fields(ansi.Strip(c.opening)), " "))
	}
	var actions []string
	for _, action := range []struct{ key, label string }{
		{m.cap(keymap.ContextList, keymap.Revive), "reactivate"},
		{m.cap(keymap.ContextList, keymap.Archive), "archive"},
	} {
		if action.key != "" {
			actions = append(actions, action.key+" "+action.label)
		}
	}
	rows = append(rows, strings.Join(actions, " · "), "")
	for i, row := range rows {
		rows[i] = mutedStyle.Render(textfmt.TruncateWidth(cleanText(row), width, "…"))
	}
	return rows
}
