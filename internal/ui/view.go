// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"os"
	"regexp"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/tracing"
)

func (m *Model) View() tea.View {
	view := tea.NewView(m.frame())
	m.noteKeyDrawn()
	view.AltScreen = true
	// The app holds mouse reporting so a drag on the split divider and an
	// Alt-click forwarded into a pane both reach handleMouse.
	view.MouseMode = tea.MouseModeCellMotion
	if m.textScroll == textScrollHover && (m.mode == modeList || m.mode == modeFocus) {
		view.MouseMode = tea.MouseModeAllMotion
	}
	// A hover over a route quota row opens its graph, so the list hears the
	// pointer move while some row has one to open.
	if m.mode == modeList && m.quotaHoverable() {
		view.MouseMode = tea.MouseModeAllMotion
	}
	// Ask the terminal to say when it gains and loses focus. It costs
	// nothing and, where the terminal answers, it releases the manager's
	// window pin the instant the operator looks away rather than at the next
	// poll. Inside tmux this is gated on the server's focus-events option,
	// which is off by default -- see visible.go for the read that covers
	// that case without writing to somebody else's tmux server.
	view.ReportFocus = true
	view.KeyboardEnhancements.ReportEventTypes = true
	view.KeyboardEnhancements.ReportAllKeysAsEscapeCodes = true
	view.KeyboardEnhancements.ReportAssociatedText = true
	// The terminal draws the caret at the focused pane's own cell and
	// blinks it there, so no frame is repainted on a blink timer.
	view.Cursor = m.terminalCaret()
	return view
}

// frameUnchanged marks a message whose handler returned without touching
// anything the frame reads. Bubble Tea renders after every message rather than
// on a clock, so a held key -- which arms one superseded preview settle per
// keystroke -- and the idle timers that only re-arm themselves each cost a
// full frame to paint what is already on screen.
func (m *Model) frameUnchanged() { m.frameReuse = true }

// frameReuseWindow bounds how stale a reused frame may be: any message that
// changes something paints in full, so the window bounds only what moves on
// its own. Half a second can still carry an age across its step, so a frame
// is never reused past frameDue, however young.
const frameReuseWindow = 500 * time.Millisecond

// frame renders the screen and, when the operator is tracing, times it. The
// guard is here rather than inside paint because neither clock read is free
// at sixty frames a second, and because the reuse fast path exists to cost
// almost nothing.
func (m *Model) frame() string {
	// The phone inks follow the frame, which a resize, a device or a layout
	// change can each move; reading it here catches all three before paint.
	m.syncPhoneContrast()
	if !tracing.Enabled() {
		out, _ := m.paint()
		return out
	}
	started := time.Now()
	out, reused := m.paint()
	m.traceFrame(started, reused)
	return out
}

// paint renders the screen and reports whether the reuse fast path answered
// it rather than a repaint. Split from View so the v2 view fields are set in
// one place and every mode still returns a plain string.
func (m *Model) paint() (string, bool) {
	reuse := m.frameReuse
	m.frameReuse = false
	if m.width == 0 {
		return "loading...", false
	}
	if reuse && m.lastFrame != "" && m.lastFrameW == m.width && m.lastFrameH == m.height &&
		time.Since(m.lastFrameAt) < frameReuseWindow && (m.frameDue.IsZero() || m.now().Before(m.frameDue)) {
		return m.lastFrame, true
	}
	// The slow-loop guard (slowloop.go) times only a full paint: a reused
	// frame cannot hold the loop, and two clock reads are noise beside a
	// paint's few hundred microseconds.
	started := loopNow()
	m.painting, m.frameListed, m.frameAgents = true, nil, nil
	m.modalHit, m.modalPending = modalHitMap{}, modalRows{}
	m.frameDue = time.Time{}
	m.workMemo = map[string][]workRow{}
	releaseLineage := m.holdLineage()
	defer func() {
		m.painting, m.frameListed, m.frameAgents = false, nil, nil
		m.workMemo = nil
		releaseLineage()
		m.paintMemo.turn()
		if took := loopNow().Sub(started); took >= loopSlow {
			m.noteSlowFrame(took)
		}
	}()
	var frame string
	var rows []string
	switch m.mode {
	case modeForm:
		frame = m.viewForm()
	case modeHelp:
		frame = m.viewHelp()
	case modeConfirmDelete:
		frame = m.viewConfirm()
	case modeLaunchHint:
		frame = m.viewLaunchHint()
	case modeSettings:
		frame = m.viewSettings()
	case modeFork:
		frame = m.viewFork()
	case modeMigrate:
		frame = m.viewMigrate()
	case modeLimitSwitch:
		frame = m.viewLimitSwitch()
	case modeAccount:
		frame = m.viewAccountSwitch()
	case modeMove:
		frame = m.viewMove()
	case modeGroupForm:
		frame = m.viewGroupForm()
	case modeNameSweep:
		frame = m.viewNameSweep()
	case modeWelcome:
		frame = m.viewWelcome()
	case modeTmuxHint:
		frame = m.viewTmuxHint()
	case modeAgentPick:
		frame = m.viewAgentPick()
	case modePlacing:
		frame = m.viewPlacing()
	case modeExtensionView:
		frame = m.viewExtension()
	case modeQuickActions:
		frame = m.viewQuickActions()
	case modeRemoteSessions:
		frame = m.viewRemoteSessions()
	case modePanePicker:
		frame = m.viewPanePicker()
	case modeRefPicker:
		frame = m.viewRefPicker()
	case modeRestartWith:
		frame = m.viewRestartWith()
	case modeApprovals:
		frame = m.viewApprovals()
	default:
		rows = splitRows(m.viewListRows())
	}
	if rows == nil {
		rows = strings.Split(frame, "\n")
	}
	rows = clampRows(rows, m.height)
	if current.Name == "oled" {
		// Explicit cell backgrounds keep OLED black when OSC 11 is ignored.
		rows = paintRows(m.paints(), rows, m.width, m.height, current.Bg)
	}
	// The frame is joined once, after it is pinned and repainted.
	out := strings.Join(rows, "\n")
	m.lastFrame, m.lastFrameAt = out, time.Now()
	m.lastFrameW, m.lastFrameH = m.width, m.height
	return out, false
}

// clampRows pins a rendered frame's rows to exactly height so the outer
// terminal cannot scroll the TUI away when a layout overshoots.
func clampRows(rows []string, height int) []string {
	if height <= 0 {
		return rows
	}
	if len(rows) > height {
		rows = rows[:height]
	}
	for len(rows) < height {
		// Padding rows carry the backdrop too; a bare row would show the
		// terminal's own background through the bottom of a short frame.
		rows = append(rows, paint("", 1, backdropHex()))
	}
	return rows
}

// splitRows breaks any row holding a newline into the screen rows it draws,
// so that row i of the result is the frame's line i. Rows almost never hold
// one, and then the rows come back as they are.
func splitRows(rows []string) []string {
	for _, row := range rows {
		if strings.IndexByte(row, '\n') >= 0 {
			return strings.Split(strings.Join(rows, "\n"), "\n")
		}
	}
	return rows
}

// splitWidths is the body's horizontal split: the sessions panel takes
// splitRatio of the terminal (default 40%), floored so both sides stay
// usable when the window is wide enough.
func (m *Model) splitWidths() (int, int) {
	if m.width <= 0 {
		return 0, 0
	}
	// One panel, not two slivers. A zero right width is the signal to draw
	// it -- which is also what the board and mobile layouts ask for, on a
	// terminal wide enough for two. Mobile holds it at any width because a
	// phone zoomed out has the columns for two panels and the screen for one:
	// measured, every pinch would swap the frame under the operator.
	if m.width < minSplitWidth || m.layout == layoutBoard || m.frameLayout() == layoutMobile {
		return m.width, 0
	}
	ratio := m.split.ratio
	if ratio <= 0 || ratio >= 1 {
		ratio = defaultSplitRatio
	}
	leftWidth := int(float64(m.width)*ratio + 0.5)
	leftWidth = clampSplitLeft(leftWidth, m.width)
	return leftWidth, m.width - leftWidth
}

// previewPaneWidth is the sidebar's inner content width: the columns the
// pane preview can actually show. Sessions size to it so captured lines
// fit the panel instead of getting clipped on the right.
func (m *Model) previewPaneWidth() int {
	leftWidth, rightWidth := m.splitWidths()
	// A collapsed preview still has a pane behind it, and this width sizes the
	// real tmux pane rather than only the drawing of it. Falling through as
	// zero would start every agent in a one-column terminal.
	if rightWidth == 0 {
		return max(1, leftWidth-2)
	}
	// Reserve the border even in list mode so focusing does not reflow the agent.
	w := rightWidth - 3
	if w < 1 {
		return 1
	}
	return w
}

// paneTargetSize is the tmux window size sessions are pinned to: the
// preview panel's box.
func (m *Model) paneTargetSize() (int, int) {
	return m.previewPaneWidth(), m.previewPaneHeight()
}

// previewPaneHeight is the rows of session pane content the Preview
// section can show with nothing transient over it, which is what tmux is
// pinned to: the painted view crops a taller pane, where resizing it for
// a passing overlay would cost an agent a full transcript redraw.
func (m *Model) previewPaneHeight() int {
	if m.height < 1 {
		return 1
	}
	avail := m.listBodyHeight()
	if avail < 1 {
		return 1
	}
	// Reserve the same rows that contentLines puts above the review pane.
	rest := avail - m.reviewChatHeaderHeight(avail)
	if rest < 3 {
		// Preview section is hidden; keep a tiny pane for create/attach paths.
		return 3
	}
	return rest
}

// focusPaneRows is the rows of pane content the focused view paints.
func (m *Model) focusPaneRows() int {
	return m.previewPaneHeight()
}

// statusLine is the transient message: prompts, search, and self-dismissing
// errors. It floats in a card over the frame rather than taking a row, so the
// body keeps its height whether or not a notice is up. A bulk relaunch in
// progress keeps its own line at the top of the card, in focus as on the
// list, so another notice neither hides its countdown nor is hidden by it.
func (m *Model) statusLine() string {
	bulk, notice := m.bulkLine(), m.statusNotice()
	switch {
	case bulk == "":
		return notice
	case notice == "":
		return bulk
	default:
		return bulk + "\n" + notice
	}
}

// statusNotice is statusLine without the bulk relaunch's line.
func (m *Model) statusNotice() string {
	switch {
	// Errors outrank the focus notices: a scrolled or focused pane must
	// not hide a failure report.
	case m.mode == modeFocus && m.errBar.text != "":
		return m.statusMessage("✕", "●")
	case m.scrolledBack():
		// Nothing typed reaches a pane nobody is focused on, so an unfocused
		// preview is named its own way back: the wheel, or leaving the row.
		catchUp := "wheel down or type to catch up"
		if key := m.fullCap(keymap.ContextFocus, keymap.PreviewDown); key != "" {
			catchUp = key + ", " + catchUp
		}
		if m.mode != modeFocus {
			catchUp = "wheel down or move the cursor to catch up"
		}
		return keyStyle.Render("scrolled ") +
			subtleStyle.Render(fmt.Sprintf("%d lines back · %s", m.focusScroll, catchUp))
	case m.mode == modeFocus && m.copied > 0:
		return keyStyle.Render("copied ") +
			subtleStyle.Render(fmt.Sprintf("%d chars to clipboard", m.copied))
	case m.split.resizeMode:
		hint := "←→ resize · drag divider · enter set · esc cancel"
		if m.split.dragging {
			hint = "release to set · esc cancels"
		}
		return keyStyle.Render("resize ") + subtleStyle.Render(hint)
	case m.replies.hold != nil:
		return subtleStyle.Render(replyGenerating)
	case m.errBar.text != "":
		return m.statusMessage("✕", "●")
	default:
		return ""
	}
}

// statusLines is statusMessage wrapped to width: the plain text is wrapped
// first and each line styled after, so a break never lands inside an escape
// sequence and every line keeps its colour.
func (m *Model) statusLines(fail, done string, width int) []string {
	glyph, style := fail, errStyle
	if m.errBar.worked() {
		glyph, style = done, doneStyle
	}
	lines := strings.Split(ansi.Wrap(glyph+" "+m.errBar.text, width, " "), "\n")
	for i, line := range lines {
		lines[i] = style.Render(line)
	}
	return lines
}

// statusMessage styles whatever sits on the status bar: an action that went
// through reads as an outcome, everything else as a failure, in the glyphs
// the calling surface marks the two with.
func (m *Model) statusMessage(fail, done string) string {
	if m.errBar.worked() {
		return doneStyle.Render(done + " " + m.errBar.text)
	}
	return errStyle.Render(fail + " " + m.errBar.text)
}

// inGroupSubtree reports whether a session's group sits at or below the
// given group in the tree.
func inGroupSubtree(sessGroup, group string) bool {
	return sessGroup == group || strings.HasPrefix(sessGroup, group+"/")
}

func (m *Model) groupSessionCount(path string) int {
	count := 0
	for _, sess := range m.listedAgents() {
		if inGroupSubtree(sess.Group, path) {
			count++
		}
	}
	return count
}

// rowColumns lays a list row out as a name column and a right-aligned meta
// column, so status, tool and age line up down the list instead of ragging
// off the end of each name. Rows too narrow to split keep meta inline and
// let the caller's truncation decide what survives.
func rowColumns(lead, meta string, width int) string {
	if meta == "" {
		return lead
	}
	const gap = 2
	leadWidth := textfmt.Width(lead)
	metaWidth := textfmt.Width(meta)
	if width < 1 || leadWidth+gap+metaWidth > width {
		return lead + spaces(gap) + meta
	}
	return lead + spaces(width-leadWidth-metaWidth) + meta
}

func (m *Model) renamingRow(entry treeRow) bool {
	return m.mode == modeRename && entry.isSession() && entry.sess.ID == m.rename.sessID
}

// renameRowInput renders the inline name editor in place of the row's
// label, keeping the row's glyph so the edit reads in context.
func (m *Model) renameRowInput(entry treeRow, width int) string {
	lead := m.sessionGlyph(entry.sess)
	if fieldWidth := width - 4; fieldWidth >= 5 {
		m.rename.input.SetWidth(fieldWidth)
	}
	return lead + " " + m.rename.input.View()
}

// divider renders a labeled section rule that fills the given width: an
// accent tick, the label, then a hairline out to the edge.
func divider(label string, width int) string {
	head := sectionStyle.Render("▍"+label) + " "
	dashes := width - textfmt.Width(label) - 2
	if dashes < 0 {
		dashes = 0
	}
	return head + lipgloss.NewStyle().Foreground(colorBorder).Render(strings.Repeat("─", dashes))
}

// quickBarMaxRows caps the hotkey menu's snippet lines, so the dock never
// swallows the sidebar.
const quickBarMaxRows = 5

func textareaRows(input textarea.Model, textWidth, maxRows int) int {
	rows := 0
	if input.LineCount() == 1 {
		rows = input.LineInfo().Height
	} else {
		if textWidth < 1 {
			textWidth = 1
		}
		// A line filling its last row exactly wraps onto one more empty row.
		for _, line := range strings.Split(input.Value(), "\n") {
			rows += 1 + max(lipgloss.Width(line), 1)/textWidth
		}
	}
	if rows > maxRows {
		rows = maxRows
	}
	if rows < 1 {
		rows = 1
	}
	return rows
}

func (m *Model) selectedGroup() (string, bool) {
	if entry, ok := m.selectedRow(); ok && entry.isGroup {
		return entry.group, true
	}
	return "", false
}

func parentGroup(group string) string {
	if idx := strings.LastIndex(group, "/"); idx >= 0 {
		return group[:idx]
	}
	return ""
}

// groupStatusBreakdown renders "2 working · 1 waiting" for the subtree,
// each count tinted in its status color, skipping zero statuses.
func (m *Model) groupStatusBreakdown(group string) string {
	if m.rowMarks() {
		return m.groupStatusGlyphs(group)
	}
	counts := m.groupStatusCounts(group)
	var parts []string
	for _, st := range []string{status.Working, status.Delegating, status.Background, status.Waiting, status.Finished, status.Errored, status.Pending, status.Idle, status.Hibernating, status.Dead} {
		if counts[st] > 0 {
			// The count carries the state's color, the word stays quiet: a
			// rollup line should read as one texture, not as six labels
			// competing with the session names above it.
			parts = append(parts, statusTint(st, fmt.Sprintf("%d", counts[st]))+subtleText(" "+statusLabel(st)))
		}
	}
	return strings.Join(parts, subtleText(" · "))
}

func (m *Model) groupStatusCounts(group string) map[string]int {
	counts := map[string]int{}
	for _, sess := range m.listedAgents() {
		if inGroupSubtree(sess.Group, group) {
			counts[m.shownStatus(sess)]++
		}
	}
	return counts
}

// groupStatusGlyphs is the subtree's rollup written in dots: each state
// present as its own glyph and count, tinted its own color. A one-line
// group row has no width to spell the states out, and the glyphs are the
// same ones the sessions under it wear.
func (m *Model) groupStatusGlyphs(group string) string {
	return strings.Join(statusCountGlyphs(m.groupStatusCounts(group)), subtleText("  "))
}

// statusCountGlyphs is each non-zero count as a tinted "glyph n", in the
// order the rail lists states. A group header draws its subtree this way.
func statusCountGlyphs(counts map[string]int) []string {
	var parts []string
	for _, st := range []string{status.Working, status.Delegating, status.Background, status.Waiting, status.Finished, status.Errored, status.Pending, status.Idle, status.Hibernating, status.Dead} {
		if counts[st] == 0 {
			continue
		}
		parts = append(parts, statusTint(st, fmt.Sprintf("%s %d", statusGlyph(st), counts[st])))
	}
	return parts
}

// previewDangerSeqs strips capture sequences that would scroll or clear the
// outer manager terminal when embedded in View output: erase (K/J), scroll
// (S/T), insert/delete lines (L/M), set scroll region (r), and the 7-bit
// index / reverse-index / next-line controls (D/M/E).
var previewDangerSeqs = regexp.MustCompile(
	`\x1b\[[0-9;]*[KJLMSTr]|\x1b[DEM]`,
)

func previewLine(line string, width int) string {
	line = previewDangerSeqs.ReplaceAllString(line, "")
	line = strings.Map(func(r rune) rune {
		if r < 0x20 && r != 0x1b && r != '\t' {
			return -1
		}
		return r
	}, line)
	w := textfmt.Width(line)
	if w > width {
		line = textfmt.TruncateWidth(line, width, "")
		w = textfmt.Width(line)
	}
	// Reset before padding so an open background from the agent does not
	// paint the rest of the column.
	if strings.ContainsRune(line, 0x1b) {
		line += "\x1b[0m"
		// A link cut off by the truncation above would carry on into
		// every cell after the column; closing one costs nothing when none
		// is open.
		if strings.Contains(line, "\x1b]8;") {
			line += "\x1b]8;;\x1b\\"
		}
	}
	if w < width {
		line += spaces(width - w)
	}
	return line
}

// expandPaneTabs writes a captured row's tabs out as the spaces the pane
// already painted. tmux serializes a tab as the single byte even though it
// spans the cells up to the next eight-column stop, so a row that keeps one
// measures narrower than it paints and overflows its column. The stops
// count from the row's start, which is pane column zero; escape sequences
// hold no column. A tab that would reach past the row's last cell stops on
// it, which is where tmux leaves the cursor.
func expandPaneTabs(line string, width int) string {
	if !strings.ContainsRune(line, '\t') {
		return line
	}
	const tabStop = 8
	var out strings.Builder
	column := 0
	for i, segment := range strings.Split(line, "\t") {
		if i > 0 {
			pad := max(min(tabStop-column%tabStop, width-1-column), 0)
			out.WriteString(spaces(pad))
			column += pad
		}
		out.WriteString(segment)
		column += textfmt.Width(segment)
	}
	return out.String()
}

// paneWindow picks the half-open row range of a capture the panel shows.
// A pane is left taller than the panel on purpose, since shrinking it
// costs agents like Codex their whole scrollback (#369), so the window
// drops a blank tail instead. A completely blank, not-yet-painted pane
// keeps its rows hit-testable, and a live caret keeps its row in view.
func paneWindow(pane string, n, caretRow int) (lines []string, start int) {
	if n <= 0 || pane == "" {
		return nil, 0
	}
	// capture-pane often ends with a trailing newline; drop only that.
	lines = strings.Split(strings.TrimSuffix(pane, "\n"), "\n")
	end := len(lines)
	for end > 0 && blankPaneRow(lines[end-1]) {
		end--
	}
	if end == 0 {
		end = min(n, len(lines))
	}
	if caretRow+1 > end {
		end = caretRow + 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	start = end - n
	if start < 0 {
		start = 0
	}
	return lines[start:end], start
}

func blankPaneRow(line string) bool {
	return strings.TrimSpace(ansi.Strip(line)) == ""
}

// paneExact returns up to n lines of pane text as the pane painted them,
// preserving blank rows so a full-screen agent TUI looks the same in the
// preview. caretRow is the capture row the live caret sits on, or -1 when
// none is in play. Rows arrive here before anything measures them, so this
// is where a tab becomes the cells it covers and the frame, the caret and
// the selection all count one set of columns.
func paneExact(pane string, n, width, caretRow int) []string {
	lines, _ := paneWindow(pane, n, caretRow)
	for i, line := range lines {
		lines[i] = expandPaneTabs(line, width)
	}
	return lines
}

func padToHeight(s string, height int) string {
	missing := height - lipgloss.Height(s)
	if missing > 0 {
		s += strings.Repeat("\n", missing)
	}
	return s
}

// viewFooter is the app's legend: the row tier, then the snippets tier,
// then the peek key. A transient mode (hotkey menu, rename, resize) owns the legend
// alone while it is up.
func (m *Model) viewFooter() string {
	// A half-typed group number is the one piece of state with no home on a
	// row: the rail tints what it could still match, and the footer says what
	// has been typed so far.
	if m.jump.buffer != "" {
		return m.transientFooter(legendSection{title: "Group " + m.jump.buffer, pairs: [][2]string{
			{"0-9", "walk in"}, {m.tightCap(keymap.ContextList, keymap.Dismiss), "level separator"},
			{"any other key", "done"},
		}})
	}
	if m.quick.active {
		context := keymap.ContextList
		if m.quick.fromFocus {
			context = keymap.ContextFocus
		}
		launchCap := m.tightCap(context, keymap.QuickInput)
		if m.quick.launch {
			pairs := [][2]string{{"key", "launch session"}}
			if launchCap != "" {
				pairs = append(pairs, [2]string{launchCap, "back to snippets"})
			}
			pairs = append(pairs, [2]string{"esc", "close"})
			return m.transientFooter(legendSection{title: "Launches", pairs: pairs})
		}
		closeCap := "esc"
		pairs := [][2]string{
			{"key", "send snippet"}, {"↑↓", "switch target"}, {closeCap, "close"},
		}
		if m.quick.fromFocus {
			// The focused menu answers the session on screen: the cursor
			// the arrows would move is not the target.
			pairs = [][2]string{
				{"key", "send snippet"}, {closeCap, "close"},
			}
		}
		if m.phoneKeys() && !m.quick.fromFocus {
			// A phone's row holds about three hints, and the one that
			// closes the menu was the one the cut took. The letters are
			// on the reply row, or on the ask card when one is up, so the
			// row only has to say a letter sends and esc closes.
			send := "send"
			if _, _, asking := m.askCardSession(); asking {
				send = "answer"
			}
			return m.transientFooter(legendSection{title: "Hotkeys", pairs: [][2]string{
				{"letter", send}, {"↑↓", "target"}, {closeCap, "close"},
			}})
		}
		if launchCap != "" {
			pairs = append(pairs, [2]string{launchCap, "launch snippets"})
		}
		if m.showsConversation() {
			pairs = append(pairs, [2]string{m.fullCap(keymap.ContextList, keymap.ToggleConversation), m.conversationToggleLabel()})
		}
		if m.canRescindLatestSubmission() {
			pairs = append(pairs, [2]string{m.fullCap(keymap.ContextList, keymap.Rescind), "undo"})
		}
		return m.transientFooter(legendSection{title: "Hotkeys", pairs: pairs})
	}
	if m.split.resizeMode {
		return m.transientFooter(legendSection{title: "Resize", pairs: [][2]string{
			{"←→", "nudge"}, {"drag", "divider"},
			{m.tightCap(keymap.ContextList, keymap.Resize) + " / release", "commit"},
			{"esc", "cancel"},
		}})
	}
	if m.mode == modeRename {
		pairs := [][2]string{{"↵", "save"}, {"esc", "cancel"}}
		if tool := m.renameTool(); tool != "" {
			pairs = [][2]string{{"tab", "tool: " + tool}, {"↵", "save"}, {"esc", "cancel"}}
		}
		return m.transientFooter(legendSection{title: "Rename", pairs: pairs})
	}
	if m.mode == modeHeadPane {
		return m.transientFooter(m.headPaneLegend())
	}
	if m.searching && m.mode == modeList {
		return m.transientFooter(m.searchLegend())
	}
	// Focused, the keyboard belongs to the agent: the tier says so in its
	// title, carries the few keys the manager keeps, and drops the app-wide
	// tier, which would name keys the agent receives.
	if m.mode == modeFocus {
		// The walk and the exit are different acts: ctrl+. hands the next
		// session over, while ctrl+q and ctrl+\ leave, and inside triage both
		// of them end the drain. Naming the exits together is what keeps a
		// user who wants out from pressing the key that moves them on. §
		// answers beside ctrl+. but the footer row is full at the widths that
		// matter -- naming a third key here wraps it -- and § is the one exit
		// a user does not have to be told about. Help names it.
		exits := [][2]string{{m.capJoinFull(keymap.ContextFocus, " / ", keymap.Leave, keymap.LeaveHard), "back to manager"}}
		// A phone's row is about 48 columns: ctrl+\ is a desk's second
		// exit and "back to manager" says in fifteen columns what "back"
		// says in four, and together they pushed the walk off the row the
		// docs say it leads. The rule over the pane names the scroll.
		if m.phoneKeys() {
			exits = [][2]string{{m.fullCap(keymap.ContextFocus, keymap.Leave), "back"}}
			if key := m.fullCap(keymap.ContextFocus, keymap.HandOver); key != "" {
				exits = append(exits, [2]string{key, "next"})
			}
		}
		if m.advancesOnLeave() {
			// It is also the only place the walk is named at all for
			// somebody driving it from the setting rather than from a
			// queue they armed: an advance nothing announces reads as the
			// manager losing the operator's place. See leaveadvance.go.
			out := "back to manager"
			if m.triage {
				out = "stop triage"
			}
			skip := m.fullCap(keymap.ContextFocus, keymap.HandOver)
			if m.leaveWalks() {
				skip = m.capJoinFull(keymap.ContextFocus, " / ", keymap.HandOver, keymap.Leave)
			}
			// With the hand-over key unbound and the setting at its default
			// there is no key left that walks, so the exits keep their one row
			// rather than advertising a walk nothing answers to.
			if skip != "" {
				exits = [][2]string{
					{skip, m.leaveAdvanceHint()},
					{m.fullCap(keymap.ContextFocus, keymap.LeaveHard), out},
				}
				// A phone's row is about 48 columns, and the way out is what
				// someone on a phone looks for first: it leads, on ctrl+q
				// alone (which ends a drain as ctrl+\ does), and the walk
				// follows under its short name (alt+>).
				if m.phoneKeys() && !m.leaveWalks() {
					exits = [][2]string{
						{m.fullCap(keymap.ContextFocus, keymap.Leave), out},
						{skip, "next"},
					}
				}
			}
		}
		title := "Focused"
		if m.reviewChatID != "" {
			title = "Review chat"
			if !m.advancesOnLeave() {
				exits[0][1] = "back to Reviews"
			}
		}
		pairs := append([][2]string{}, exits...)
		if _, ok := m.focusedReview(); ok {
			pairs = append(pairs, [2]string{m.tightCap(keymap.ContextFocus, keymap.QuickActions), "quick actions"})
		}
		if m.reviewChatID != "" {
			pairs = append(pairs,
				[2]string{m.tightCap(keymap.ContextFocus, keymap.ReviewsTab), "sessions"},
				[2]string{m.tightCap(keymap.ContextFocus, keymap.CombinedViews), m.combinedViewsLabel()},
			)
		}
		if key := m.fullCap(keymap.ContextFocus, keymap.Dismiss); key != "" {
			pairs = append(pairs, [2]string{key, "skip"})
		}
		// The way back to the pane just left, named where the keys are
		// actually pressed: inside a session every plain key goes to the
		// agent, so an unlisted chord is an undiscoverable one.
		if len(m.focusHistory) > 0 {
			if key := m.fullCap(keymap.ContextFocus, keymap.LastPane); key != "" {
				pairs = append(pairs, [2]string{key, "last pane"})
			}
		}
		if m.canRescindLatestSubmission() {
			pairs = append(pairs, [2]string{m.fullCap(keymap.ContextFocus, keymap.Rescind), "undo"})
		}
		if sess, ok := m.selected(); ok && !m.isShell(sess.Tool) {
			// The focused view can be the conversation rather than the
			// terminal, and this is the only place the key back is named
			// for somebody who arrived on the setting rather than on the
			// list. It is dropped first at a narrow width, where the
			// footer's own note says the key map has it.
			if key := m.fullCap(keymap.ContextFocus, keymap.ToggleConversation); key != "" {
				pairs = append(pairs, [2]string{key, m.focusConversationLabel()})
			}
		}
		pairs = append(pairs,
			// Named on the footer rather than left to the key map: it is
			// destructive, and a key nobody knows about is a key nobody
			// uses on purpose and somebody eventually hits by accident.
			[2]string{m.fullCap(keymap.ContextFocus, keymap.Archive), "kill"},
		)
		return m.transientFooter(legendSection{title: title, pairs: pairs})
	}
	if m.mode == modeCleared {
		var pairs [][2]string
		if key := m.clearedBackCap(); m.focusedID != "" && key != "" {
			pairs = append(pairs, [2]string{key, "last pane"})
		}
		return m.transientFooter(legendSection{quiet: true, pairs: pairs})
	}
	return m.listFooter()
}

func (m *Model) listFooter() string {
	legendRows := m.legendRows()
	if legendRows == 0 {
		return ""
	}
	row := m.defaultRowLegend()
	peekCap := m.moreCap()
	// A one-row footer is a budget of one row, not one row and the peek's.
	// Reserve room for the peek key so it stays visible when the row tier
	// is clipped.
	if legendRows == 1 && peekCap != "" && len(row.pairs) > 0 {
		peek := keyCapQuiet(peekCap, "more")
		room := m.width - textfmt.Width(peek) - 1
		if labels := m.footerBuildLabels(); len(labels) > 0 {
			// The version takes its room ahead of the row's keys. The
			// commit beside it only goes in the padding those keys leave,
			// so it never costs the row a key.
			versionRoom := room - textfmt.Width(labels[len(labels)-1]) - 3
			line := legendBar([]legendSection{row}, versionRoom, 1)
			compact := line + " " + peek
			if footer := m.withFooterBuild(compact); footer != compact {
				return footer
			}
		}
		line := legendBar([]legendSection{row}, room, 1)
		return line + spaces(max(m.width-textfmt.Width(line)-textfmt.Width(peek)-1, 1)) + peek
	}
	footer := legendBar([]legendSection{row}, m.width, 1)
	if len(row.pairs) > 0 && legendRows > 1 && !m.onReviewsTab() {
		if snips := m.snippetLegend(); len(snips.pairs) > 0 {
			if line := legendBar([]legendSection{snips}, m.width, 1); line != "" {
				if footer == "" {
					footer = line
				} else {
					footer += "\n" + line
				}
			}
		}
	}
	if footer == "" || peekCap == "" {
		return m.withFooterBuild(footer)
	}
	// The peek key keeps a quiet line of its own: it is the one binding on
	// the list that has no row of its own to belong to, and the row tier
	// above can be cut before it at a narrow width. ? opens the whole
	// applicable legend, so "more" is still what it says.
	peek := legendBar([]legendSection{{quiet: true, pairs: [][2]string{{peekCap, "more"}}}}, m.width, 1)
	return m.withFooterBuild(footer + "\n" + peek)
}

// moreCap is the key the list footer names for "more". It is the peek, which
// shows every key while it is held, except on a phone: there the peek's ctrl+/
// has no byte to arrive as, and a terminal that reports no key releases shows
// the peek for half a second, so the footer names the key map instead.
func (m *Model) moreCap() string {
	if m.phoneKeys() {
		return m.tightCap(keymap.ContextList, keymap.Help)
	}
	return m.tightCap(keymap.ContextList, keymap.LegendPeek)
}

// SetBuildCommit hands the board the short commit the running build was made
// from, for the footer and settings to show beside the version. Empty when
// the build recorded none.
func (m *Model) SetBuildCommit(commit string) {
	m.commit = commit
}

// buildLabel names the running build: its version and, when the build
// recorded one, the commit it was made from.
func (m *Model) buildLabel() string {
	switch {
	case m.commit == "":
		return m.version
	case m.version == "":
		return m.commit
	}
	return m.version + " · " + m.commit
}

// footerBuildLabels are the forms of the build label the footer tries, widest
// first. A narrow footer gives up the commit first and the version last.
func (m *Model) footerBuildLabels() []string {
	full := m.buildLabel()
	switch {
	case full == "":
		return nil
	case full == m.version || m.version == "":
		return []string{full}
	}
	return []string{full, m.version}
}

// withFooterBuild right-aligns the widest build label that leaves at least
// two columns after the footer's last line, and leaves the footer as it is
// when none does. A footer notice goes ahead of the label and outranks it:
// a narrow footer gives up the label before the notice.
func (m *Model) withFooterBuild(footer string) string {
	lastLine := footer[strings.LastIndexByte(footer, '\n')+1:]
	room := m.width - textfmt.Width(lastLine) - 1
	labels := m.footerBuildLabels()
	notice := m.footerNotice()
	if notice != "" {
		labels = append(labels, "")
	}
	for _, label := range labels {
		width, out := textfmt.Width(label), mutedStyle.Render(label)
		if notice != "" {
			width += textfmt.Width(notice)
			out = errStyle.Render(notice)
			if label != "" {
				width += 2
				out += "  " + mutedStyle.Render(label)
			}
		}
		if padding := room - width; padding >= 2 && width > 0 {
			return footer + spaces(padding) + out
		}
	}
	return footer
}

// footerNotice is a standing condition the operator should see wherever
// they are, in a pane or on the list, as long as it lasts. The footer's
// pairs are keys only (see TestNoKeyHintIsWrittenAsALiteral), so it rides
// on the right edge beside the build label.
func (m *Model) footerNotice() string {
	// Triage spends most of its time in a pane, and a warm held back for
	// memory leaves the handoffs ahead to start cold until it clears.
	if m.triage && m.triageWarm.memoryPaused {
		return "warming paused: low memory"
	}
	return ""
}

func (m *Model) defaultRowLegend() legendSection {
	if m.onReviewsTab() {
		return m.rowLegend()
	}
	row, ok := m.cursorRow()
	if !ok {
		return legendSection{}
	}
	if row.isArtifact() || row.isHead() {
		return m.rowLegend()
	}
	openKey := m.tightCap(keymap.ContextList, keymap.Open)
	if row.isGroup {
		action := "fold"
		if m.groupFolded(row.group) {
			action = "unfold"
		}
		pairs := [][2]string{{openKey, action}}
		if m.applies(keymap.ContextList, keymap.Archive, row) {
			if key := m.capJoin(keymap.ContextList, "/", keymap.Archive, keymap.ArchiveAll); key != "" {
				text := "kill"
				if m.km().Bound(keymap.ContextList, keymap.ArchiveAll) {
					text = "kill / all"
				}
				pairs = append(pairs, [2]string{key, text})
			}
		}
		return legendSection{title: "Group", pairs: pairs}
	}

	attachKey := m.tightCap(keymap.ContextList, keymap.Attach)
	enterHint, attachHint := "focus", "attach"
	if !m.enterFocuses() {
		enterHint, attachHint = "attach", "focus"
		attachKey = openKey
	}
	if row.sess.Archived {
		return legendSection{title: "Session", pairs: [][2]string{
			{attachKey, "attach"},
			{m.tightCap(keymap.ContextList, keymap.Restore), "restore to focus"},
		}}
	}

	title := "Session"
	// Priority leads the toolbar: it is the one key that reorders the
	// queue, and the footer names what the next press sets.
	var pairs [][2]string
	if key := m.tightCap(keymap.ContextList, keymap.Priority); key != "" {
		pairs = append(pairs, [2]string{key, priorityLegend(m.scale(), row.sess.Priority)})
	}
	pairs = append(pairs,
		[2]string{openKey, enterHint}, [2]string{m.tightCap(keymap.ContextList, keymap.Attach), attachHint})
	// Last pane rides the core row rather than the cut-first tail: it is
	// the way back to the session just left, and a key nobody sees is a
	// key nobody presses.
	if key := m.tightCap(keymap.ContextList, keymap.LastPane); key != "" {
		pairs = append(pairs, [2]string{key, "last pane"})
	}
	if m.applies(keymap.ContextList, keymap.QuickInput, row) {
		if key := m.tightCap(keymap.ContextList, keymap.QuickInput); key != "" {
			pairs = append(pairs, [2]string{key, "hotkeys"})
		}
	} else if m.isShell(row.sess.Tool) {
		title = "Shell"
	}
	if m.applies(keymap.ContextList, keymap.Dismiss, row) {
		if key := m.tightCap(keymap.ContextList, keymap.Dismiss); key != "" {
			pairs = append(pairs, [2]string{key, "skip"})
		}
	}
	if m.applies(keymap.ContextList, keymap.Rescind, row) {
		if key := m.tightCap(keymap.ContextList, keymap.Rescind); key != "" {
			pairs = append(pairs, [2]string{key, "undo"})
		}
	}
	if m.showsConversation() {
		pairs = append(pairs, [2]string{m.tightCap(keymap.ContextList, keymap.ToggleConversation), m.conversationToggleLabel()})
	}
	if key := m.tightCap(keymap.ContextList, keymap.Archive); key != "" {
		pairs = append(pairs, [2]string{key, "kill"})
	}
	// The rest of the daily loop rides the same row: starting, finding,
	// and the palette that runs everything without a key. The row holds
	// one terminal line, so a narrow window cuts from this end first and
	// the pairs above always survive.
	for _, extra := range []struct {
		action keymap.Action
		text   string
	}{
		{keymap.NewSession, "new"}, {keymap.Search, "search"},
		{keymap.QuickActions, "quick actions"},
	} {
		if !m.applies(keymap.ContextList, extra.action, row) {
			continue
		}
		if key := m.tightCap(keymap.ContextList, extra.action); key != "" {
			pairs = append(pairs, [2]string{key, extra.text})
		}
	}
	if m.phoneKeys() {
		pairs = phoneRowPairs(pairs, enterHint)
	}
	return legendSection{title: title, pairs: pairs}
}

// phoneRowPairs reorders a session row's footer for a phone. Its one row holds
// about three hints before the cut, and a tap on a hint presses its key, so
// the row leads with what a phone does most -- open the session, start one,
// find one -- and the rest follow in their desk order for the width to cut.
// Priority is left out: it is the one hint that changes something on a single
// tap with nothing to undo it, so it stays on its key, in the key map and in
// quick actions. "search" is spelled "find" for the columns.
func phoneRowPairs(pairs [][2]string, enterHint string) [][2]string {
	lead := map[string]int{enterHint: 0, "new": 1, "search": 2}
	front := make([][2]string, 3)
	var rest [][2]string
	for _, pair := range pairs {
		if at, ok := lead[pair[1]]; ok && front[at][0] == "" {
			if pair[1] == "search" {
				pair[1] = "find"
			}
			front[at] = pair
			continue
		}
		if strings.HasPrefix(pair[1], "priority") {
			continue
		}
		rest = append(rest, pair)
	}
	out := make([][2]string, 0, len(pairs))
	for _, pair := range front {
		if pair[0] != "" {
			out = append(out, pair)
		}
	}
	return append(out, rest...)
}

func (m *Model) peekLegendSections() []legendSection {
	sections := []legendSection{m.rowLegend(), m.viewLegend()}
	if snips := m.snippetLegend(); len(snips.pairs) > 0 && !m.onReviewsTab() {
		sections = append(sections, snips)
	}
	return sections
}

func (m *Model) rowLegend() legendSection {
	if m.reviewPageOpen() {
		return legendSection{title: "Review", pairs: [][2]string{
			{m.tightCap(keymap.ContextReviewPage, keymap.ReviewStart), "chat"},
			{m.tightCap(keymap.ContextList, keymap.QuickActions), "quick actions"},
			{m.tightCap(keymap.ContextReviewPage, keymap.Close), "queue"},
			{m.tightCap(keymap.ContextList, keymap.ReviewsTab), "sessions"},
			{m.tightCap(keymap.ContextList, keymap.CombinedViews), m.combinedViewsLabel()},
		}}
	}
	if m.onReviewsTab() {
		return legendSection{title: "Reviews", pairs: [][2]string{
			{m.tightCap(keymap.ContextReviews, keymap.ReviewView), "open"},
			{m.tightCap(keymap.ContextReviews, keymap.ReviewStart), "chat"},
			{m.tightCap(keymap.ContextList, keymap.ReviewsTab), "sessions"},
			{m.tightCap(keymap.ContextList, keymap.CombinedViews), m.combinedViewsLabel()},
		}}
	}
	row, ok := m.cursorRow()
	if !ok {
		return legendSection{}
	}
	if row.isHead() {
		// The header opens what its extension says it heads; every other
		// key on it is the session's, which the session's own row lists.
		verb := "open"
		if m.headPaneOf(row.head) != nil {
			verb = "focus"
		}
		return legendSection{title: "Header", pairs: [][2]string{
			{m.tightCap(keymap.ContextList, keymap.Open), verb},
			{m.navCap(keymap.ContextList), "navigate"},
		}}
	}
	if row.isArtifact() {
		title := "Pull request"
		switch row.art.kind {
		case kindTicket:
			title = "Ticket"
		case kindArtifact:
			title = "Artifact"
		}
		return legendSection{title: title, pairs: [][2]string{
			{m.tightCap(keymap.ContextList, keymap.Open), "open"},
			{m.tightCap(keymap.ContextList, keymap.StepOut), "fold"},
			{m.navCap(keymap.ContextList), "navigate"},
		}}
	}
	if row.isGroup {
		foldAction := "fold"
		if m.groupFolded(row.group) {
			foldAction = "unfold"
		}
		pairs := [][2]string{{m.tightCap(keymap.ContextList, keymap.Open), foldAction}}
		for _, candidate := range []struct {
			action keymap.Action
			text   string
		}{
			{keymap.RenameSelf, "rename"}, {keymap.Move, "move"},
			{keymap.Priority, priorityLegend(m.scale(), m.priorityGroups[row.group])},
			{keymap.Archive, "kill"}, {keymap.Revive, "revive"}, {keymap.Restore, "restore"},
		} {
			if m.applies(keymap.ContextList, candidate.action, row) {
				if key := m.tightCap(keymap.ContextList, candidate.action); key != "" {
					pairs = append(pairs, [2]string{key, candidate.text})
				}
			}
		}
		return legendSection{title: "Group", pairs: pairs}
	}

	title := "Session"
	if m.isShell(row.sess.Tool) {
		title = "Shell"
	}
	if row.sess.Archived {
		return legendSection{title: title, pairs: [][2]string{
			{m.tightCap(keymap.ContextList, keymap.Attach), "attach"},
			{m.tightCap(keymap.ContextList, keymap.Restore), "restore to focus"},
		}}
	}
	section := m.defaultRowLegend()
	section.title = title
	pairs := append([][2]string{}, section.pairs...)
	for _, candidate := range []struct {
		action keymap.Action
		text   string
	}{
		{keymap.Fork, "fork"}, {keymap.RenameSelf, "rename"}, {keymap.Move, "move"},
		{keymap.Revive, "revive"}, {keymap.ReviveAll, "revive all"},
		{keymap.SwitchAccount, "account"}, {keymap.Restart, "restart"},
		{keymap.ArchiveAll, "kill all"},
		// Priority is not repeated here: the row tier above already leads
		// with it.
	} {
		if m.applies(keymap.ContextList, candidate.action, row) {
			if key := m.tightCap(keymap.ContextList, candidate.action); key != "" {
				pairs = append(pairs, [2]string{key, candidate.text})
			}
		}
	}
	if len(m.undo.sessions) > 0 {
		if key := m.tightCap(keymap.ContextList, keymap.UndoArchive); key != "" {
			pairs = append(pairs, [2]string{key, "undo archive"})
		}
	}
	return legendSection{title: title, pairs: pairs}
}

func (m *Model) viewLegend() legendSection {
	row := m.currentLegendRow()
	list := keymap.ContextList
	pairs := [][2]string{{m.navCap(list), "navigate"}}
	for _, candidate := range []struct {
		action keymap.Action
		text   string
	}{
		{keymap.LastPane, "last pane"},
		{keymap.NewSession, "new"}, {keymap.NewSessionPick, "new: ask"}, {keymap.NewSessionForm, "new…"},
		{keymap.NewTerminal, "terminal"}, {keymap.NewGroup, "group"}, {keymap.Search, "search"},
		{keymap.ArchivedView, "archived"}, {keymap.RestoreAll, "restore all"}, {keymap.UnmuteAll, "unmute all"},
		{keymap.StatusFilter, "attention"}, {keymap.ToolFilter, "CLI"}, {keymap.Triage, "triage"}, {keymap.EmptyGroups, "hide empty"}, {keymap.RecentSort, "recent first"},
		{keymap.Help, "full key map"}, {keymap.Quit, "quit"},
		{keymap.FoldAll, "fold all"}, {keymap.Resize, "resize"}, {keymap.Settings, "settings"},
	} {
		if !m.applies(list, candidate.action, row) {
			continue
		}
		key := m.tightCap(list, candidate.action)
		if key == "" {
			// Unbound by default: the key map (h) still offers the
			// row for rebinding, but the peek names only keys that work.
			continue
		}
		text := candidate.text
		switch candidate.action {
		case keymap.ArchivedView:
			if m.showArchived {
				text = "back to active"
			}
		case keymap.StatusFilter:
			if m.statusFilter.active() {
				text = "show all"
			}
		case keymap.ToolFilter:
			if m.toolFilterActive() {
				text = "show all"
			}
		case keymap.Triage:
			if m.triage {
				text = "back to groups"
				if m.triageScope != "" {
					text = "triage: " + baseName(m.triageScope)
				}
				text += " · " + triageOrderLabel(m.triageOrder)
			}
		case keymap.EmptyGroups:
			if m.hideEmptyGroups {
				text = "show empty"
			}
		case keymap.RecentSort:
			if normalizeListSort(m.listSort) == listSortRecent {
				text = "previous order"
			}
		case keymap.FoldAll:
			if m.allFoldsCollapsed() {
				text = "unfold all"
			}
		}
		pairs = append(pairs, [2]string{key, text})
	}
	if m.applies(list, keymap.ReorderUp, row) || m.applies(list, keymap.ReorderDown, row) {
		pairs = append(pairs, [2]string{m.capJoin(list, "/", keymap.ReorderUp, keymap.ReorderDown), "reorder"})
	}
	return legendSection{title: "Available", quiet: true, pairs: pairs}
}

func (m *Model) footerRows() int { return footerHeight(m.viewFooter()) }

// footerHeight is the rows a rendered footer takes: none when the legend is
// hidden, which lipgloss.Height would still count as one.
func footerHeight(footer string) int {
	if footer == "" {
		return 0
	}
	return lipgloss.Height(footer)
}

// transientFooter renders one tier at the list footer's height: the footer
// sets the preview box, and a box that moves resizes every session's pane,
// which costs an agent drawing on the normal screen a full transcript redraw.
func (m *Model) transientFooter(section legendSection) string {
	rows := m.legendRows()
	if rows == 0 {
		return ""
	}
	height := m.listFooterHeight()
	if checkFooterHeight {
		if drawn := lipgloss.Height(m.listFooter()); drawn != height {
			panic(fmt.Sprintf("listFooterHeight counted %d lines, listFooter drew %d", height, drawn))
		}
	}
	footer := padToHeight(legendBar([]legendSection{section}, m.width, rows), height)
	return m.withFooterBuild(footer)
}

// checkFooterHeight has transientFooter draw the list footer it only counts
// and panic when the two disagree. The ui suite sets it, so a branch
// listFooter gains without listFooterHeight fails a test instead of shifting
// every pane by a line.
var checkFooterHeight bool

// listFooterHeight is lipgloss.Height(m.listFooter()), counted instead of
// drawn: a focused pane pads its footer to it on every paint, and drawing the
// list footer spelled out every key cap on the cursor's row only to count its
// lines. It mirrors listFooter's choice of lines, so a line listFooter gains
// or drops belongs here too; checkFooterHeight holds the two together under
// test.
func (m *Model) listFooterHeight() int {
	rows := m.legendRows()
	// The row tier has pairs on every row and on the reviews tab. Without it
	// listFooter draws nothing but the build label.
	if _, ok := m.cursorRow(); rows == 0 || !ok && !m.onReviewsTab() {
		return 1
	}
	peek := m.moreCap() != ""
	if rows == 1 && peek {
		return 1
	}
	height := 1
	if rows > 1 && !m.onReviewsTab() {
		if snips := m.snippetLegend(); len(snips.pairs) > 0 {
			height += snippetTierHeight(snips, m.width)
		}
	}
	if peek {
		height++
	}
	return height
}

// snippetTierHeight is the lines the snippet tier draws in one legend row. Key
// caps and the row tier's labels never hold a newline, but a snippet with no
// label is titled by its text, which can.
func snippetTierHeight(snips legendSection, width int) int {
	for _, pair := range snips.pairs {
		if strings.Contains(pair[0], "\n") || strings.Contains(pair[1], "\n") {
			return lipgloss.Height(legendBar([]legendSection{snips}, width, 1))
		}
	}
	return 1
}

func displayGroup(path string) string {
	if path == "" {
		return "root"
	}
	return path
}

// relSince is t's age worded as a moment in the past, for columns that
// answer "when did this last happen" rather than "how long has this run".
func relSince(t time.Time) string {
	return textfmt.Age(time.Since(t)) + " ago"
}

func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// homeRelative shows a path under the home directory as ~/..., the way a
// shell prompt does. The detail pane's dir row is the one place the board
// prints a session's full path, and the home prefix is the part of it that
// says nothing about the session but names the account: it is the first thing
// cut by truncateTail on a narrow rail anyway, and it is what a screenshot or
// a recorded capture would otherwise publish.
func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == "/" {
		return path
	}
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, strings.TrimSuffix(home, "/")+"/"); ok {
		return "~/" + rest
	}
	return path
}

// truncateTail keeps the end of the string (best for paths).
func truncateTail(s string, max int) string {
	runes := []rune(s)
	if max <= 0 {
		return ""
	}
	if len(runes) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return "…" + string(runes[len(runes)-max+1:])
}

func truncatePath(path string, limit int) string {
	runes := []rune(path)
	if limit <= 0 {
		return ""
	}
	if len(runes) <= limit {
		return path
	}
	if limit == 1 {
		return "…"
	}
	tail := string(runes[len(runes)-limit+1:])
	if i := strings.IndexByte(tail, '/'); i >= 0 && i < len(tail)-1 {
		return "…" + tail[i:]
	}
	return "…" + tail
}

// scrollWindow keeps the cursor visible inside a height-limited window of
// single-line rows, reserving one line for each overflow indicator.
func scrollWindow(total, cursor, height int) (int, int) {
	if total <= height {
		return 0, total
	}
	visible := height - 2
	if visible < 1 {
		visible = 1
	}
	start := cursor - visible/2
	if start < 0 {
		start = 0
	}
	if start+visible > total {
		start = total - visible
	}
	return start, start + visible
}
