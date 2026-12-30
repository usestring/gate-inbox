// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

func (m *Model) cardWidth() int {
	width := 64
	if m.width >= 28 && width > m.cardMaxWidth() {
		width = m.cardMaxWidth()
	}
	return width
}

// cardMaxWidth is the widest a card may be: the terminal less a two-column
// margin each side, except on a terminal too narrow for two panels, a phone
// held upright, where the card takes the whole width. There the margin and
// the desk's padding left a 38-column body on a 48-column screen, and the
// Settings labels cut to "ask before killi…" four rows running.
func (m *Model) cardMaxWidth() int {
	if m.width < minSplitWidth {
		return m.width
	}
	return m.width - 4
}

// cardPadFor is the columns a card of this width pads its body with each
// side: the desk's three, or one on a card narrower than cardNarrowWidth,
// which is a phone's.
func cardPadFor(width int) int {
	if width < cardNarrowWidth {
		return 1
	}
	return cardPaddingX
}

const (
	cardPaddingX = 3
	// cardNarrowWidth is the narrowest card that keeps the desk's padding.
	cardNarrowWidth = 56
	// cardChromeX is the two border columns a card spends on its frame.
	cardChromeX = 2
)

// cardBorderStyle is the card's frame: the theme's border tone pulled toward
// the accent, so a dialog reads as the app's own surface rather than as a
// box drawn around it.
func cardBorderStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(mix(current.Border, current.Accent, 0.35)))
}

// card floats a modal on the app backdrop: a framed panel with its title set
// into the top edge and its keys on a foot below a hairline.
func (m *Model) card(title, body string, hint [][2]string) string {
	return m.cardSized(m.cardWidth(), title, body, hint)
}

// cardFlex is card, but the panel grows with its content up to the terminal
// width so long settings rows are not clipped.
func (m *Model) cardFlex(title, body string, hint [][2]string) string {
	return m.cardSized(m.flexCardWidth(title, body, hint), title, body, hint)
}

func cardInnerWidth(width int) int { return width - cardChromeX - 2*cardPadFor(width) }

// flexCardWidth picks a width that fits every content line, never under the
// default card width and never past the terminal edge.
func (m *Model) flexCardWidth(title, body string, hint [][2]string) int {
	need := m.cardWidth()
	measure := func(s string) {
		for _, line := range strings.Split(s, "\n") {
			if w := lipgloss.Width(line) + cardChromeX + 2*cardPaddingX; w > need {
				need = w
			}
		}
	}
	measure(body)
	measure(cardTitle(title))
	measure(legendInline(hint, 1<<30))
	if m.errBar.text != "" {
		measure(m.statusMessage("▲", "●"))
	}
	if m.width >= 28 && need > m.cardMaxWidth() {
		need = m.cardMaxWidth()
	}
	return need
}

func cardTitle(title string) string {
	return lipgloss.NewStyle().Foreground(colorAccent).Bold(true).Render(title)
}

// cardSized is card at an explicit width, for the key map, whose lines are
// too long to read inside the default column.
func (m *Model) cardSized(width int, title, body string, hint [][2]string) string {
	inner := cardInnerWidth(width)
	border := cardBorderStyle()
	pad := spaces(cardPadFor(width))
	edge := border.Render("│")

	row := func(line string) string {
		return paint(edge+pad+padRight(line, inner)+pad+edge, width, blockHex())
	}
	rule := func(left, right string) string {
		return paint(border.Render(left+strings.Repeat("─", width-2)+right), width, blockHex())
	}

	closeX := -1
	head := cardTitleRow(width, title, border)
	if m.cardCloses() {
		head, closeX = cardTitleRowClose(width, title, border)
	}
	bodyLines := strings.Split(body, "\n")
	lines := []string{head, row("")}
	for _, line := range bodyLines {
		lines = append(lines, row(line))
	}
	if m.errBar.text != "" {
		// Wrapped, not cut: a refusal names what to change at its end
		// ("…or provider \"none\" for the own login"), and a row truncated
		// to the card's width hid it.
		lines = append(lines, row(""))
		for _, line := range m.statusLines("▲", "●", inner) {
			lines = append(lines, row(line))
		}
	}
	lines = append(lines, row(""))
	hintN := 0
	if len(hint) > 0 {
		lines = append(lines, rule("├", "┤"))
		for _, line := range strings.Split(legendInline(hint, inner), "\n") {
			lines = append(lines, row(line))
			hintN++
		}
	}
	lines = append(lines, rule("╰", "╯"))
	if m.painting {
		m.recordModal(lines, len(bodyLines), hintN, hint, closeX)
	}
	return m.centerOnBackdrop(lines)
}

// cardTitleRow sets the title into the top edge, so the frame names the
// dialog instead of spending a content row on it.
func cardTitleRow(width int, title string, border lipgloss.Style) string {
	label := " " + cardTitle(title) + " "
	dashes := width - 4 - lipgloss.Width(label)
	if dashes < 0 {
		dashes = 0
	}
	head := border.Render("╭──") + label + border.Render(strings.Repeat("─", dashes)+"╮")
	return paint(head, width, blockHex())
}

// cardTitleRowClose is cardTitleRow with the ✕ a tap closes the card by set
// into the right of the edge, and the column the ✕ target starts at.
func cardTitleRowClose(width int, title string, border lipgloss.Style) (string, int) {
	label := " " + cardTitle(title) + " "
	closeW := textfmt.Width(modalCloseCap)
	// The title gives way to the ✕: a card with no way back is the bug.
	room := width - 4 - closeW - 1
	if lipgloss.Width(label) > room {
		label = " " + cardTitle(textfmt.TruncateWidth(title, max(1, room-2), "…")) + " "
	}
	dashes := max(0, width-4-closeW-1-lipgloss.Width(label))
	closeX := 3 + lipgloss.Width(label) + dashes
	head := border.Render("╭──") + label + border.Render(strings.Repeat("─", dashes)) +
		keyStyle.Render(modalCloseCap) + border.Render("─╮")
	return paint(head, width, blockHex()), closeX
}

// centerOnBackdrop floats a block of pre-painted lines in the middle of
// the app frame, filling the rest with the backdrop.
func (m *Model) centerOnBackdrop(box []string) string {
	width := maxLineWidth(box)
	height := max(m.height, len(box))
	left := max((m.width-width)/2, 0)
	frameWidth := max(m.width, left+width)
	top := max((height-len(box))/2, 0)
	frame := make([]string, 0, height)
	for i := 0; i < height; i++ {
		row := ""
		if i >= top && i-top < len(box) {
			row = paint("", left, backdropHex()) + box[i-top]
		}
		frame = append(frame, paint(row, frameWidth, backdropHex()))
	}
	return strings.Join(frame, "\n")
}

func maxLineWidth(lines []string) int {
	width := 0
	for _, line := range lines {
		if w := lipgloss.Width(line); w > width {
			width = w
		}
	}
	return width
}

// fitBody returns a scrollable window without letting a short terminal eat
// the modal border or hints. Continuation rows make hidden content explicit.
// fitBodyStart is the first body line fitBody's window shows, so a tap on
// the window can be read back to the line it landed on.
func fitBodyStart(n, room, offset int) int {
	room = max(room, 1)
	if room >= n {
		return 0
	}
	return min(max(offset, 0), max(0, n-room))
}

func fitBody(body []string, room, offset int) []string {
	if room < 1 {
		room = 1
	}
	if room >= len(body) {
		return body
	}
	offset = fitBodyStart(len(body), room, offset)
	window := append([]string(nil), body[offset:min(offset+room, len(body))]...)
	above := offset > 0
	below := offset+room < len(body)
	if len(window) == 1 && above && below {
		window[0] = subtleStyle.Render("↕ more…")
		return window
	}
	if above {
		window[0] = subtleStyle.Render("↑ more above…")
	}
	if below {
		window[len(window)-1] = subtleStyle.Render("↓ more below…")
	}
	return window
}

func (m *Model) viewForm() string {
	if m.form.worktrees != nil {
		return m.viewWorktreePicker()
	}
	m.form.prompt.input.SetHeight(textareaRows(m.form.prompt.input, m.formValueWidth()-2, formPromptMaxRows))

	var b strings.Builder
	// Each field's rows are tap targets that focus it; see tapFormRows.
	fieldLines := map[int]int{}
	put := func(field int, row string) {
		line := strings.Count(b.String(), "\n")
		for i := range strings.Count(row, "\n") {
			fieldLines[line+i] = field
		}
		b.WriteString(row)
	}
	local := m.formLocal()
	if m.formShowsHost() {
		put(fieldHost, formField("where", m.viewHostField(), m.form.focus == fieldHost))
	}
	put(fieldTool, formField("tool", m.viewToolField(), m.form.focus == fieldTool))
	if local && m.formShowsProvider() {
		put(fieldProvider, formField("provider", m.viewProviderField(), m.form.focus == fieldProvider))
	}
	put(fieldModel, formField("model", m.viewModelField(), m.form.focus == fieldModel))
	if local && m.formShowsEffort() {
		put(fieldEffort, formField("effort", m.viewEffortField(), m.form.focus == fieldEffort))
	}
	// The permissions, group and directory are this machine's to answer. A
	// worker applies its own, so the card does not offer them rather than
	// offering choices it would have to drop on the way there.
	if local {
		put(fieldSkip, formField("perms", m.viewSkipToggle(m.form.skip, m.formSkipSupported()), m.form.focus == fieldSkip))
		put(fieldChildrenSkip, formField("children", m.viewSkipToggle(m.form.childrenSkip, true), m.form.focus == fieldChildrenSkip))
	}
	put(fieldName, formField("name", m.form.name.View(), m.form.focus == fieldName))
	// Chips are tokens inside the typed text, so they wrap and reflow with
	// the words around them; painting happens on the rendered prompt.
	put(fieldPrompt, formField("prompt", m.form.prompt.renderChips(m.form.prompt.input.View()), m.form.focus == fieldPrompt))
	if m.form.focus == fieldPrompt {
		if line := m.promptSuggestionLine(&m.form.prompt, m.formValueWidth()); line != "" {
			b.WriteString(formField("suggest", line, false))
		}
	}
	if !local {
		m.tapFormRows(fieldLines)
		return m.card("◆ New Session on "+m.form.host, strings.TrimRight(b.String(), "\n"), m.formRemoteHint())
	}
	put(fieldGroup, formField("group", groupBadge(displayGroup(m.form.groups[m.form.groupIndex].path)), m.form.focus == fieldGroup))

	// The picker trims its own trailing newline, so the break belongs here:
	// without it the dir field lands on the end of the last group row.
	if m.form.focus == fieldGroup {
		b.WriteString("\n")
		line := strings.Count(b.String(), "\n")
		for i := range m.form.groups {
			fieldLines[line+i] = formGroupRow + i
		}
		b.WriteString(m.viewGroupPicker() + "\n")
	}

	put(fieldDir, formField("dir", m.form.dir.View(), m.form.focus == fieldDir))
	if m.hasRecentWorktree() {
		b.WriteString(formField("recent", m.viewRecentWorktree(), false))
	}
	if m.form.focus == fieldDir && m.pathSugg.showing() {
		b.WriteString(m.viewPathSuggestions() + "\n")
	}
	// The extensions' fields follow the form's own, drawn like the CLI
	// picker: the value between the arrows that change it.
	for i, e := range m.formExtras() {
		value := subtleStyle.Render("\u25c2 ") + valueStyle.Render(e.value()) + subtleStyle.Render(" \u25b8")
		put(fieldCount+i, formField(e.field.Label, value, m.form.focus == fieldCount+i))
	}

	hint := [][2]string{{"tab/↑↓", "move"}, {"←→", "change"}, {"↵", "create"}, {"esc", "cancel"}}
	if m.form.focus == fieldHost {
		hint = [][2]string{{"←→", "pick"}, {"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	}
	if m.form.focus == fieldTool {
		hint = [][2]string{{"type", "pick a CLI"}, {"←→", "change"}, {"tab/↑↓", "move"}, {"↵", "create"}}
	}
	if m.form.focus == fieldPrompt {
		hint = [][2]string{{"ctrl+v", "paste an image"}, {"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	}
	if m.form.focus == fieldGroup {
		hint = [][2]string{{"←→", "pick group"}, {"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	}
	if m.form.focus == fieldDir && m.pathSugg.showing() {
		hint = pathSuggestHint(m.pathSugg)
	}
	if e, ok := m.form.focusedExtra(); ok {
		change := [2]string{"←→", "change"}
		if e.field.Kind == extension.FormToggle {
			change = [2]string{"space/←→", "toggle"}
		}
		hint = [][2]string{change, {"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	}
	hint = append([][2]string{{"F2", "worktrees"}}, hint...)
	if m.hasRecentWorktree() {
		hint = append([][2]string{{"F4", "use recent"}}, hint...)
	}
	m.tapFormRows(fieldLines)
	return m.card("◆ New Session", strings.TrimRight(b.String(), "\n"), hint)
}

// formRemoteHint is the card's legend on a worker, where the keys that browse
// this machine's directories and worktrees have nothing to browse.
func (m *Model) formRemoteHint() [][2]string {
	switch m.form.focus {
	case fieldHost:
		return [][2]string{{"←→", "pick"}, {"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	case fieldTool:
		return [][2]string{{"type", "pick a CLI"}, {"←→", "change"}, {"tab/↑↓", "move"}, {"↵", "create"}}
	case fieldPrompt:
		// No image paste: those files are on this machine, and a worker
		// cannot open them.
		return [][2]string{{"tab/↑↓", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	}
	return [][2]string{{"tab/↑↓", "move"}, {"←→", "change"}, {"↵", "create"}, {"esc", "cancel"}}
}

// viewToolField renders the CLI picker: every configured CLI in display
// order, the selected one bracketed and bold, then the filter the operator is
// typing. The list never reorders or drops a name as the selection moves, so
// the field keeps its shape while ←→ walks it; a filter only dims the names it
// rules out.
func (m *Model) viewToolField() string {
	// A worker's list arrives after the row does, and a worker that cannot
	// answer at all says so on the destination row above.
	if !m.formLocal() && m.form.hostLoading {
		return subtleStyle.Render("checking installed CLIs…")
	}
	if len(m.form.toolNames) == 0 {
		if !m.formLocal() {
			return mutedStyle.Render("(nothing from " + m.form.host + " yet)")
		}
		return subtleStyle.Render("(none configured)")
	}
	// On a phone the grid of every CLI took twelve of the card's 22 rows and
	// pushed the name, prompt and directory off the bottom. Unfocused, the
	// field is the one CLI it holds; focusing it (tab, or a tap on the row)
	// opens the grid to choose from.
	if m.phoneKeys() && m.form.focus != fieldTool {
		return subtleStyle.Render("◂ ") + valueStyle.Render(m.selectedToolName()) + subtleStyle.Render(" ▸")
	}
	matches := m.formToolMatches()
	allowed := make(map[string]bool, len(matches))
	for _, name := range matches {
		allowed[name] = true
	}
	width := m.formValueWidth()
	rows := toolPickerRows(m.form.toolNames, m.selectedToolName(), allowed, m.missingTools, width)
	if m.form.focus != fieldTool {
		return strings.Join(rows, "\n")
	}
	filter := m.form.toolFilter.View()
	if len(matches) == 0 {
		filter += "  " + mutedStyle.Render("(no CLI matches)")
	}
	last := len(rows) - 1
	if lipgloss.Width(rows[last])+2+lipgloss.Width(filter) <= width {
		rows[last] += "  " + filter
	} else {
		rows = append(rows, filter)
	}
	return strings.Join(rows, "\n")
}

// toolPickerRows lays every CLI out as a fixed-width cell, "[name]" for the
// selected one and " name " for the rest, wrapping wherever the next cell
// would pass budget columns. Every cell is as wide selected as not, so where
// the rows break depends on the names alone and never on the selection. A CLI
// in missing is struck through: configured, but not on PATH, so never picked.
func toolPickerRows(names []string, selected string, allowed, missing map[string]bool, budget int) []string {
	var lines []string
	var line strings.Builder
	width := 0
	for _, name := range names {
		w := lipgloss.Width(name) + 2
		if width > 0 && width+1+w > budget {
			lines = append(lines, line.String())
			line.Reset()
			width = 0
		}
		if width > 0 {
			line.WriteString(" ")
			width++
		}
		switch {
		case missing[name]:
			line.WriteString(" " + missingToolStyle.Render(name) + " ")
		case name == selected:
			line.WriteString(focusEdgeStyle.Render("[") + selectedNameStyle.Render(name) + focusEdgeStyle.Render("]"))
		case allowed[name]:
			line.WriteString(" " + subtleStyle.Render(name) + " ")
		default:
			line.WriteString(" " + mutedStyle.Render(name) + " ")
		}
		width += w
	}
	return append(lines, line.String())
}

func groupBadge(path string) string {
	return lipgloss.NewStyle().Foreground(colorAccent2).Render(path)
}

func pathSuggestHint(pc pathComplete) [][2]string {
	switch {
	case pc.browsing:
		return [][2]string{{"↑↓", "pick"}, {"←→", "out/in"}, {"↵", "use"}, {"esc", "close"}}
	case pc.auto:
		// The listing is only offered here: the keys that leave the field
		// still leave it, so the hint stays the form's own until ↓ enters.
		return [][2]string{{"↓", "browse"}, {"tab", "move"}, {"↵", "create"}, {"esc", "cancel"}}
	default:
		return [][2]string{{"↑↓", "pick"}, {"tab", "complete"}, {"↵", "create"}, {"esc", "close"}}
	}
}

// pathWindow is how many directories the dropdown shows at once. The listing
// behind it scrolls, so a deep tree is walked without the card growing.
const pathWindow = 6

// viewPathSuggestions renders the directory listing under a focused path
// field: the children of wherever the field points, as a window that follows
// the highlight.
func (m *Model) viewPathSuggestions() string {
	pc := m.pathSugg
	if !pc.active() {
		// Browsing a directory that holds no others. The walk is still on, so
		// it says so rather than vanishing and leaving ←→ unexplained.
		return "      " + mutedStyle.Render("(no directories here)")
	}
	start := 0
	if pc.index >= pathWindow {
		start = pc.index - pathWindow + 1
	}
	end := min(start+pathWindow, len(pc.suggestions))
	var b strings.Builder
	for i := start; i < end; i++ {
		marker := "  "
		style := mutedStyle
		// An offered listing highlights nothing: nothing is picked out of it
		// until an arrow key says so.
		if i == pc.index && pc.capturing() {
			marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
			style = groupNameStyle
		}
		b.WriteString("      " + marker + style.Render(truncateTail(filepath.Base(pc.suggestions[i])+"/", 40)) + "\n")
	}
	if remaining := len(pc.suggestions) - end; remaining > 0 {
		b.WriteString("        " + subtleStyle.Render(fmt.Sprintf("+%d more", remaining)) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Model) viewGroupPicker() string {
	var b strings.Builder
	for i, opt := range m.form.groups {
		selected := i == m.form.groupIndex
		marker := "  "
		if selected {
			marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
		}
		label := displayGroup(opt.path)
		if opt.sessID != "" {
			label = strings.Repeat("  ", opt.depth) + opt.name
		} else if opt.path != "" {
			label = strings.Repeat("  ", opt.depth) + baseName(opt.path)
		}
		style := mutedStyle
		if selected {
			style = groupNameStyle
		}
		b.WriteString("  " + marker + style.Render(label) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Model) viewGroupForm() string {
	var b strings.Builder
	b.WriteString(formField("name", m.groupForm.name.View(), m.groupForm.focus == gfName))
	b.WriteString(formField("parent", groupBadge(displayGroup(m.selectedGroupPath())), m.groupForm.focus == gfParent))
	start := "default to path"
	if m.groupForm.pin {
		start = "always at path"
	}
	b.WriteString(formField("start", start, m.groupForm.focus == gfPin))
	b.WriteString(formField("path", m.groupForm.path.View(), m.groupForm.focus == gfPath))
	if m.groupForm.focus == gfPath && m.pathSugg.showing() {
		b.WriteString(m.viewPathSuggestions() + "\n")
	}
	if m.groupForm.focus == gfParent {
		b.WriteString("\n" + m.viewGroupPicker())
	}
	title, submit := "✦ New Group", "create"
	if m.groupForm.editing != "" {
		title, submit = "✦ Edit Group", "save"
	}
	hint := [][2]string{{"tab/↑↓", "move"}, {"↵", submit}, {"esc", "cancel"}}
	if m.groupForm.focus == gfParent {
		hint = [][2]string{{"←→", "pick parent"}, {"tab/↑↓", "move"}, {"↵", submit}, {"esc", "cancel"}}
	}
	if m.groupForm.focus == gfPin {
		hint = [][2]string{{"←→/space", "toggle"}, {"tab/↑↓", "move"}, {"↵", submit}, {"esc", "cancel"}}
	}
	if m.groupForm.focus == gfPath && m.pathSugg.showing() {
		hint = pathSuggestHint(m.pathSugg)
	}
	return m.card(title, strings.TrimRight(b.String(), "\n"), hint)
}

// settingsLabelColumn is the label width a card wide enough to afford it uses.
const settingsLabelColumn = 18

// settingsPhoneLabelColumn fits the longest settings label and its gap.
const settingsPhoneLabelColumn = 23

func (m *Model) viewSettings() string {
	if m.settings.cliPicker {
		return m.viewCLIPicker()
	}
	if m.settings.experimentalPicker {
		return m.viewExperimentalSettings()
	}
	if m.settings.jevPanel {
		return m.viewJevSettings()
	}
	rows := m.settingsRows(false)
	var visible []string
	var section string
	selectedLine := 0
	lineField := map[int]int{}
	for _, field := range m.matchingSettings() {
		if name := settingsSection(field); name != section {
			section = name
			visible = append(visible, cardTitle(section))
		}
		if field == m.settings.field {
			selectedLine = len(visible)
		}
		lineField[len(visible)] = field
		visible = append(visible, rows[field])
	}
	if len(visible) == 0 {
		visible = append(visible, mutedStyle.Render("No settings match"))
	}
	first := 0
	if m.height > 0 {
		room := max(3, m.height-10)
		first = fitBodyStart(len(visible), room, selectedLine-room/2)
		visible = fitBody(visible, room, selectedLine-room/2)
	}
	// The search line is body line 0; the window's lines follow it.
	items := map[int]int{}
	for line := range visible {
		if field, ok := lineField[first+line]; ok {
			items[1+line] = field
		}
	}
	m.tapModalRows(modalRows{items: items, selected: m.settings.field, pick: m.tapSetting, again: settingsTapAgain(m.settings.field)})
	m.settings.search.SetWidth(cardInnerWidth(m.cardWidth()) - len("Search  "))
	search := valueStyle.Render("Search") + "  " + m.settings.search.View()
	body := search + "\n" + strings.Join(visible, "\n")
	escLabel := "save"
	if m.settings.search.Value() != "" {
		escLabel = "clear"
	}
	hint := [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"←→", "change"}, {"↵/esc", "save"}}
	switch m.settings.field {
	case settingsFieldJev:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "classifier provider and key"}, {"esc", escLabel}}
	case settingsFieldExperimental:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "experimental features"}, {"esc", escLabel}}
	case settingsFieldSnippets:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "edit snippets"}, {"esc", escLabel}}
	case settingsFieldRestartFlags:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "edit restart flags"}, {"esc", escLabel}}
	case settingsFieldCLIs:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "manage CLIs"}, {"esc", escLabel}}
	case settingsFieldGuide:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "show the guide"}, {"esc", escLabel}}
	case settingsFieldKeys:
		hint = [][2]string{{"type", "filter"}, {"↑↓", "field"}, {"↵", "rebind keys"}, {"esc", escLabel}}
	}
	return m.cardFlex("▣ Settings", body, hint)
}

func (m *Model) settingsRows(forSearch bool) [settingsFieldCount]string {
	density := "compact"
	if m.settings.comfortableRows {
		density = "comfortable"
	}
	quickClose := "stay open"
	if m.settings.quickCloseSend {
		quickClose = "close"
	}
	focusVerb, attachVerb := "focus", "attach"
	if !m.settings.enterFocuses {
		focusVerb, attachVerb = attachVerb, focusVerb
	}
	var focusKeys []string
	if key := m.cap(keymap.ContextList, keymap.Open); key != "" {
		focusKeys = append(focusKeys, key+" "+focusVerb)
	}
	if key := m.cap(keymap.ContextList, keymap.Attach); key != "" {
		focusKeys = append(focusKeys, key+" "+attachVerb)
	}
	focusKey := strings.Join(focusKeys, " · ")
	backdrop := "inherit"
	if m.settings.backdropSync {
		backdrop = "match theme"
	}
	if current.Name == "oled" {
		// OLED paints the whole terminal black whatever this says; see
		// backdropSyncing.
		backdrop = "black (oled)"
	}
	autoProceed := "off"
	if m.settings.autoProceed {
		autoProceed = "on"
	}
	inboxZero := "on"
	if m.settings.skipInboxZero {
		inboxZero = "off"
	}
	smartTriage := "off"
	if m.settings.smartTriage {
		smartTriage = "on"
	}
	triageKeepAlives := "off"
	if m.settings.triageKeepAlives {
		triageKeepAlives = "on"
	}
	idleSwitch := "off"
	if m.settings.idleSwitch {
		idleSwitch = "on"
	}
	confirmLaunches := "off"
	if m.settings.confirmLaunches {
		confirmLaunches = "on"
	}
	toolValue := ""
	if len(m.settings.toolNames) > 0 {
		toolValue = m.settings.toolNames[m.settings.toolIndex]
	}
	// The label column yields on a narrow card. Held at its full width it
	// leaves too little for the value, and the value is the part that says
	// what the setting currently is.
	labelColumn := settingsLabelColumn
	if room := cardInnerWidth(m.cardWidth()) / 2; labelColumn > room {
		labelColumn = max(room, 8)
	}
	// A phone's full-width card has the columns for the longest label
	// ("ask before restarting") and still leaves the value twenty: the four
	// "ask before …" rows read the same when the label is cut at 17.
	if inner := cardInnerWidth(m.cardWidth()); m.cardWidth() < cardNarrowWidth && inner-settingsPhoneLabelColumn >= 20 {
		labelColumn = settingsPhoneLabelColumn
	}
	lead := func(field int, name string) string {
		// Search keeps the full label even when the terminal clips its displayed column.
		if forSearch {
			return name + " "
		}
		marker := "  "
		labelStyle := valueStyle
		if m.settings.field == field {
			marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
			labelStyle = annotationStyle
		}
		// Truncate a column short so a cut label keeps a gap before the value.
		return marker + padRight(labelStyle.Render(textfmt.TruncateWidth(name, labelColumn-1, "…")), labelColumn)
	}
	row := func(field int, name, value string) string {
		return lead(field, name) + subtleStyle.Render("◂ ") + valueStyle.Render(value) + subtleStyle.Render(" ▸")
	}
	// An action row: enter runs it, so it carries no picker arrows.
	actionRow := func(field int, name, action string) string {
		return lead(field, name) + keyStyle.Render("↵") + mutedStyle.Render(" "+action)
	}
	deviceScope := "shared default"
	if m.themeDevice != "" {
		deviceScope = m.themeDevice
	}
	return [settingsFieldCount]string{
		settingsFieldHibernate:       row(settingsFieldHibernate, "hibernation", m.settings.hibernateSensitivity),
		settingsFieldLeave:           row(settingsFieldLeave, "on leaving a session", normalizeLeaveMode(m.settings.leaveMode)),
		settingsFieldReopenSessions:  row(settingsFieldReopenSessions, "on reopen", reopenSessionsLabel(m.settings.reopenSessions)),
		settingsFieldOutsidePanes:    row(settingsFieldOutsidePanes, "outside panes", outsidePanesLabel(m.settings.outsidePanes)),
		settingsFieldIdleSwitch:      row(settingsFieldIdleSwitch, "switch when idle", idleSwitch),
		settingsFieldArchiveConfirm:  row(settingsFieldArchiveConfirm, "ask before killing", normalizeArchiveConfirm(m.settings.archiveConfirm)),
		settingsFieldDeleteConfirm:   row(settingsFieldDeleteConfirm, "ask before deleting", normalizeConfirmAsk(m.settings.deleteConfirm)),
		settingsFieldRestartConfirm:  row(settingsFieldRestartConfirm, "ask before restarting", normalizeConfirmAsk(m.settings.restartConfirm)),
		settingsFieldReviveConfirm:   row(settingsFieldReviveConfirm, "ask before reviving", normalizeConfirmAsk(m.settings.reviveConfirm)),
		settingsFieldTool:            row(settingsFieldTool, "default tool", toolValue),
		settingsFieldAccountRouting:  row(settingsFieldAccountRouting, "launch accounts", m.settings.launchAccountValue()),
		settingsFieldNewSessionAgent: row(settingsFieldNewSessionAgent, "new session agent", normalizeNewSessionAgent(m.settings.newSessionAgent)),
		settingsFieldConfirmLaunches: row(settingsFieldConfirmLaunches, "confirm launches", confirmLaunches),
		settingsFieldCLIs:            actionRow(settingsFieldCLIs, "CLIs", "show or hide for new sessions"),
		settingsFieldClaudeSetup:     row(settingsFieldClaudeSetup, "claude code setup", claudeSetupLabel(m.cfg.ClaudeCode.SetupOn(), m.settings.claudeSetup)),
		settingsFieldRestartFlags:    actionRow(settingsFieldRestartFlags, "restart flags", "edit restart flag presets"),
		settingsFieldTheme: row(settingsFieldTheme, "theme", themes[m.settings.themeIndex].Name) + "  " +
			themeSwatch(themes[m.settings.themeIndex]) + "  " + mutedStyle.Render(deviceScope),
		settingsFieldBackdrop:         row(settingsFieldBackdrop, "terminal background", backdrop),
		settingsFieldLayout:           row(settingsFieldLayout, "layout", normalizeLayout(m.settings.layout)) + "  " + mutedStyle.Render(deviceScope),
		settingsFieldSidebar:          row(settingsFieldSidebar, "sidebar", normalizeSidebar(m.settings.sidebar)),
		settingsFieldDensity:          row(settingsFieldDensity, "list density", density),
		settingsFieldPalette:          row(settingsFieldPalette, "colour", normalizePalette(m.settings.palette)),
		settingsFieldGlyphs:           row(settingsFieldGlyphs, "status marks", normalizeGlyphs(m.settings.glyphs)+"  "+statusGlyph("waiting")+statusGlyph("finished")+statusGlyph("errored")),
		settingsFieldRowDetail:        row(settingsFieldRowDetail, "row detail", normalizeRowDetail(m.settings.rowDetail)),
		settingsFieldWorkingActivity:  row(settingsFieldWorkingActivity, "scrolling text", workingActivityLabel(m.settings.textScroll)),
		settingsFieldListSort:         row(settingsFieldListSort, "sort", normalizeListSort(m.settings.listSort)),
		settingsFieldListConsistency:  row(settingsFieldListConsistency, "list consistency", normalizeListConsistency(m.settings.listConsistency)),
		settingsFieldPriorityScale:    row(settingsFieldPriorityScale, "priority tiers", parsePriorityScale(m.settings.priorityScale).Label()),
		settingsFieldAutoProceed:      row(settingsFieldAutoProceed, "triage auto proceed", autoProceed),
		settingsFieldInboxZero:        row(settingsFieldInboxZero, "Inbox Zero", inboxZero),
		settingsFieldSmartTriage:      row(settingsFieldSmartTriage, "smart triage", smartTriage),
		settingsFieldTriageOrder:      row(settingsFieldTriageOrder, "triage order", triageOrderLabel(m.settings.triageOrder)),
		settingsFieldTriageContent:    row(settingsFieldTriageContent, "triage includes", normalizeTriageContent(m.settings.triageContent)),
		settingsFieldReviewAutoOpen:   row(settingsFieldReviewAutoOpen, "open diff on GitHub", onOff(m.settings.reviewAutoOpen)),
		settingsFieldTriageKeepAlives: row(settingsFieldTriageKeepAlives, "walk keep-alives", triageKeepAlives),
		settingsFieldChrome:           row(settingsFieldChrome, "key hints", normalizeChrome(m.settings.chrome)),
		settingsFieldFocusKey:         row(settingsFieldFocusKey, "session keys", focusKey),
		settingsFieldQuickClose:       row(settingsFieldQuickClose, "after hotkey send", quickClose),
		settingsFieldSnippets:         actionRow(settingsFieldSnippets, "snippets", "edit quick replies"),
		settingsFieldKeys:             actionRow(settingsFieldKeys, "keys", "see and rebind every key"),
		settingsFieldJev:              actionRow(settingsFieldJev, "JEV & permissions", m.jevSettingsSummary()),
		settingsFieldExperimental:     actionRow(settingsFieldExperimental, "experimental", "features (default off)"),
		settingsFieldGuide:            actionRow(settingsFieldGuide, "welcome guide", "read the first-run introduction again"),
		settingsFieldVersion:          m.settingsVersionRow(lead),
	}
}

// settingsVersionRow reports the running build. It carries no action: this
// binary is built from a branch, so there is nothing to update to.
func (m *Model) settingsVersionRow(lead func(int, string) string) string {
	return lead(settingsFieldVersion, "version") + valueStyle.Render(m.buildLabel())
}

func (m *Model) viewCLIPicker() string {
	var b strings.Builder
	for i, name := range m.settings.cliNames {
		marker := "  "
		labelStyle := valueStyle
		if m.settings.cliCursor == i {
			marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
			labelStyle = annotationStyle
		}
		box := "[x]"
		if m.settings.cliHidden[name] {
			box = "[ ]"
		}
		b.WriteString(marker)
		b.WriteString(labelStyle.Render(box + " " + name))
		b.WriteByte('\n')
	}
	hint := [][2]string{{"↑↓", "move"}, {"J/K", "reorder"}, {"space/↵", "toggle"}, {"esc", "back"}}
	// Fixed card width: short checkbox rows must not stretch a wide empty panel.
	return m.card("▣ CLIs", strings.TrimRight(b.String(), "\n"), hint)
}

// themeSwatch previews a palette as a run of blocks, so a theme can be
// picked by eye rather than by name.
func themeSwatch(t Theme) string {
	var b strings.Builder
	for _, hex := range []string{t.Accent, t.Accent2, t.Working, t.Waiting, t.Finished, t.Errored} {
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render("█"))
	}
	return b.String()
}

func (m *Model) viewMove() string {
	items := map[int]int{}
	for i := range m.form.groups {
		items[i] = i
	}
	m.tapModalRows(modalRows{items: items, selected: m.form.groupIndex,
		pick: func(i int) { m.moveGroupCursor(i - m.form.groupIndex) }})
	return m.card("⇄ Move", m.viewGroupPicker(),
		[][2]string{{"↑↓", "pick"}, {"↵", "move"}, {"esc", "cancel"}})
}

func formField(label, value string, focused bool) string {
	return formFieldAt(label, value, focused, formLabelWidth)
}

// formFieldAt is formField with the label column named, for a card whose
// labels do not fit the nine columns every other card's do.
//
// The width has to be given rather than measured per label, because the
// values line up on it: a column sized to each row in turn would step in and
// out down the card. A label longer than the column wraps mid-word, which is
// what this exists to let a card avoid.
func formFieldAt(label, value string, focused bool, labelWidth int) string {
	marker := "  "
	style := labelStyle
	if focused {
		marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
		style = annotationStyle
	}
	lines := strings.Split(value, "\n")
	var b strings.Builder
	b.WriteString(fmt.Sprintf("%s%s %s\n", marker, style.Width(labelWidth).Render(label), lines[0]))
	for _, line := range lines[1:] {
		b.WriteString(spaces(formMarkerWidth+labelWidth+1) + line + "\n")
	}
	return b.String()
}

// viewAgentPick draws the one-question card n opens: the box, holding the CLI
// the last spawn used, and under it every CLI still matching what has been
// typed over it -- the terminal among them -- with the one enter would start
// picked out.
//
// The matches are drawn rather than hidden behind the arrows, because the box
// opens prefilled and a prefilled field with no visible alternatives reads as
// a label rather than as a question. The selection is drawn among them because
// once the box holds a filter rather than a name -- "co" -- nothing else on
// the card says which CLI that resolved to.
func (m *Model) viewAgentPick() string {
	if len(m.agentPick.names) == 0 {
		return m.card("◆ New Session", subtleStyle.Render("(no CLIs configured)"),
			[][2]string{{"esc", "cancel"}})
	}
	inner := m.formValueWidth()
	// Inputs reserve the cursor cell that renders past the last character,
	// and textinput recomputes its scroll window only inside Update, SetValue
	// or SetCursor -- so the width is followed by a cursor set, as the form's
	// own fields are.
	m.agentPick.input.SetWidth(max(4, inner-3))
	m.agentPick.input.SetCursor(m.agentPick.input.Position())

	more := m.fullCap(keymap.ContextList, keymap.NewSessionForm)
	launch := [][2]string{{"↵", "start"}}
	if more != "" {
		launch = append(launch, [2]string{more, "more options"})
	}
	launch = append(launch, [2]string{"esc", "cancel"})
	hint := append([][2]string{{"type", "pick a CLI"}, {"←→", "change"}}, launch...)
	if rows := m.pickRowNames(); rows != "" {
		hint = append([][2]string{{"type", "pick a CLI"}, {"←→", "change"}, {"tab", rows}}, launch...)
	}
	hintRows := lipgloss.Height(legendInline(hint, cardInnerWidth(m.cardWidth())))
	room := m.height - 6 - hintRows
	if m.errBar.text != "" {
		room -= 2
	}
	if room < 1 {
		hint = [][2]string{{"←→", "pick"}, {"↵", "start"}, {"esc", "cancel"}}
		if more != "" {
			options := [2]string{m.tightCap(keymap.ContextList, keymap.NewSessionForm), "options"}
			hint = [][2]string{{"↵", "start"}, options, {"esc", "cancel"}}
			// A long binding such as ctrl+alt+n wraps the footer at this size;
			// enter is the obvious key, so its hint is the one to give up.
			if lipgloss.Height(legendInline(hint, cardInnerWidth(m.cardWidth()))) > 1 {
				hint = [][2]string{options, {"esc", "cancel"}}
			}
		}
		room += hintRows - lipgloss.Height(legendInline(hint, cardInnerWidth(m.cardWidth())))
	}
	quotaRows := agentPickQuotaRows(m.agentPick.names, m.agentPick.quotas, m.agentPick.recommended, m.agentPick.reason, inner)
	if room-len(quotaRows) < 1 {
		quotaRows = nil
	}
	room -= len(quotaRows)
	// The ranked accounts under a focused account row take their room from
	// the CLI list, which still keeps the selected CLI in view.
	accountRows := m.viewPickAccount(inner)
	room -= max(lipgloss.Height(accountRows)-1, 0)
	var b strings.Builder
	b.WriteString(formField("agent", m.agentPick.input.View(), m.agentPick.focus == pickFocusAgent))
	shown := m.agentPickShown()
	if len(shown) == 0 {
		b.WriteString(spaces(formLabelColumn) + mutedStyle.Render("(no CLI matches)") + "\n")
	} else {
		words := map[int]bool{}
		for i, row := range agentPickWindow(shown, m.agentPickName(), m.agentPickDisabled(), inner, room) {
			words[1+i] = true
			b.WriteString(spaces(formLabelColumn) + row + "\n")
		}
		m.tapAgentPickRows(words)
	}
	b.WriteString(m.viewPickRows())
	b.WriteString(accountRows)
	for _, row := range quotaRows {
		b.WriteString(spaces(formLabelColumn) + row + "\n")
	}
	return m.card("◆ New Session", strings.TrimRight(b.String(), "\n"), hint)
}

// agentPickQuotaRows lists each CLI's quota left under the names, in the box's
// order, with the CLI auto would start marked. It is a blank line and then
// one row per CLI the chooser could read, each cut to width, and last why
// auto picks what it picks, in the chooser's words when it gave them.
func agentPickQuotaRows(names []string, quotas map[string]string, recommended, reason string, width int) []string {
	if len(quotas) == 0 && recommended == "" && reason == "" {
		return nil
	}
	rows := []string{""}
	for _, name := range names {
		quota, ok := quotas[name]
		if !ok && name != recommended {
			continue
		}
		if !ok {
			quota = "quota unread"
		}
		label := mutedStyle.Render(name)
		if name == recommended {
			label = annotationStyle.Render(name + " (auto)")
		}
		rows = append(rows, ansi.Truncate(label+"  "+subtleStyle.Render(quota), width, "…"))
	}
	switch {
	case reason != "":
		// Wrapped, not cut: the end of a reason is often what says why.
		for _, line := range strings.Split(ansi.Wordwrap("(auto): "+reason, width, ""), "\n") {
			rows = append(rows, subtleStyle.Render(ansi.Truncate(line, width, "…")))
		}
	case recommended != "":
		rows = append(rows, subtleStyle.Render(ansi.Truncate("(auto): most quota left before reset", width, "…")))
	}
	return rows
}

// agentPickWindow cuts the drawn CLIs to the room the card has, keeping the
// selected one in view.
func agentPickWindow(names []string, selected string, disabled map[string]bool, width, room int) []string {
	rows := agentPickRows(names, selected, disabled, width)
	room = max(1, room)
	if len(rows) <= room {
		return rows
	}
	selectedRow := 0
	for i, name := range names {
		if name == selected {
			selectedRow = len(agentPickRows(names[:i+1], selected, disabled, width)) - 1
			break
		}
	}
	visible := max(1, room-1)
	start := min(max(0, selectedRow-visible/2), len(rows)-visible)
	window := append([]string(nil), rows[start:start+visible]...)
	if room > 1 {
		window = append(window, subtleStyle.Render(fmt.Sprintf("↑ %d · ↓ %d rows", start, len(rows)-start-visible)))
	}
	return window
}

// agentPickRows lays the matching CLIs out in reading order, the selected one
// in the value tone and the rest muted, starting a new line wherever the next
// name would run past budget columns. A CLI in disabled is struck through: an
// option the board knows and this pick cannot start.
func agentPickRows(names []string, selected string, disabled map[string]bool, budget int) []string {
	sep := mutedStyle.Render(" \u00b7 ")
	var lines []string
	var line strings.Builder
	width := 0
	for _, name := range names {
		w := lipgloss.Width(name)
		if width > 0 && width+3+w > budget {
			lines = append(lines, line.String())
			line.Reset()
			width = 0
		}
		if width > 0 {
			line.WriteString(sep)
			width += 3
		}
		switch {
		case disabled[name]:
			line.WriteString(missingToolStyle.Render(name))
		case name == selected:
			line.WriteString(valueStyle.Render(name))
		default:
			line.WriteString(mutedStyle.Render(name))
		}
		width += w
	}
	if width > 0 {
		lines = append(lines, line.String())
	}
	return lines
}

// viewSkipToggle draws a skip-permissions toggle between the arrows that
// flip it, in the warning colour while on, and says so where the selected CLI
// has no flag to honour it.
func (m *Model) viewSkipToggle(on, supported bool) string {
	return m.viewSkipToggleFor(on, supported, m.selectedToolName())
}

func (m *Model) viewSkipToggleFor(on, supported bool, toolName string) string {
	value := valueStyle.Render("ask")
	if on {
		value = errStyle.Render("skip all prompts")
	}
	out := subtleStyle.Render("◂ ") + value + subtleStyle.Render(" ▸")
	if !supported {
		out += subtleStyle.Render("  (no flag on " + toolName + ")")
	}
	return out
}
