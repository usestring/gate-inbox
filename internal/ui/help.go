// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/usestring/gate-inbox/extension/textfmt"
)

// The key map is the one place every binding in the app is written down, so
// it is grouped the way the keys are learned - by what is under the cursor
// or which screen is up - rather than listed alphabetically. Long enough to
// outgrow a terminal, it scrolls, and it opens with its search on to narrow
// it to the one line the reader came for.

type helpState struct {
	scroll     int
	query      string
	searching  bool
	returnMode mode
	// legend shows the glyph map instead of the key map: the same card, its
	// own sections, its own colors. Toggled with l from either side.
	legend bool
	// cursor is which binding the screen is on, as an index into the rows a
	// search leaves visible. The key map is where a binding is changed now,
	// so it needs a selection: capturing is set while it is waiting for the
	// key to bind, and notes carries what the last rebind had to say.
	cursor    int
	capturing bool
	// follow is set when the cursor moved and the page has to catch up. Off,
	// the page is what moved and the cursor catches up instead.
	follow bool
	notes  []string
	// clash holds a rebind onto a key another action on the same screen
	// already answers to, until the operator says whether to move it.
	clash *rebindClash
}

// rebindClash is a rebind waiting on that answer: the binding being changed,
// the key it asked for as it will be stored, and the action holding it now.
type rebindClash struct {
	ctx    keymap.Context
	action keymap.Action
	key    string
	owner  keymap.Action
}

// helpKeyColumn is the width the key column is padded to: the widest key in
// the whole catalog plus a gap. Measured rather than fixed, so a binding
// added later cannot render clipped against its own description, and always
// over the whole catalog rather than a search's hits, so narrowing the map
// does not shift the column under the reader. Over the live map rather than
// the defaults, because a chord bound today is wider than the letter it
// replaced.
func (m *Model) helpKeyColumn() int {
	width := 0
	for _, section := range m.helpCatalogSections() {
		for _, row := range section.rows {
			if w := textfmt.Width(row.key); w > width {
				width = w
			}
		}
	}
	return width + 2
}

// helpCardMaxWidth keeps the card readable on a wide terminal: past this the
// eye has to travel too far from a key to its description.
const helpCardMaxWidth = 92

// matchHelp narrows the catalog to the rows whose key or description
// contains the query, dropping the sections left with nothing. A section
// whose own title matches keeps all of its rows: "the name sweep" should
// answer with that screen, not with the rows that happen to spell the word.
func matchHelp(sections []resolvedSection, query string) []resolvedSection {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return sections
	}
	var kept []resolvedSection
	for _, section := range sections {
		if strings.Contains(strings.ToLower(section.title), query) {
			kept = append(kept, section)
			continue
		}
		var rows []resolvedRow
		for _, row := range section.rows {
			if strings.Contains(strings.ToLower(row.key), query) ||
				strings.Contains(strings.ToLower(row.text), query) ||
				strings.Contains(strings.ToLower(string(row.action)), query) {
				rows = append(rows, row)
			}
		}
		if len(rows) > 0 {
			kept = append(kept, resolvedSection{title: section.title, rows: rows})
		}
	}
	return kept
}

func helpRowCount(sections []resolvedSection) int {
	count := 0
	for _, section := range sections {
		for _, row := range section.rows {
			if row.key != "" {
				count++
			}
		}
	}
	return count
}

// helpBodyLines lays the catalog out as one scrollable column: a titled rule
// per section, then its bindings in two aligned columns.
//
// anchors comes back beside the lines: for each rebindable row, in order,
// the line its key landed on. That is what lets the cursor move by binding
// rather than by line -- a row whose description wrapped over three lines is
// one stop, not three -- and what tells the scroll where the cursor is.
func (m *Model) helpBodyLines(sections []resolvedSection, width int, query string) ([]string, []int) {
	keyColumn := m.helpKeyColumn()
	if room := width / 3; keyColumn > room {
		keyColumn = max(room, 4)
	}
	var lines []string
	var anchors []int
	for i, section := range sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, divider(section.title, width))
		for _, row := range section.rows {
			// A row with no key is a note about the one above it, so it
			// recedes into the description column instead of claiming a
			// binding of its own.
			indent := spaces(keyColumn)
			room := max(width-keyColumn, 1)
			if row.key == "" && !row.rebindable {
				for _, line := range textfmt.Wrap(row.text, room) {
					lines = append(lines, indent+subtleStyle.Render(line))
				}
				continue
			}
			selected := false
			if row.rebindable {
				selected = len(anchors) == m.help.cursor
				anchors = append(anchors, len(lines))
			}
			cap, text := row.key, row.text
			if cap == "" {
				// An action the operator unbound keeps its row: it is the
				// only place left that can offer the key back.
				cap = "—"
			}
			if selected && m.help.capturing {
				text = "press the key to bind — esc cancels"
			}
			// The description wraps rather than truncating: on a narrow card
			// the half that gets cut is the half that says what the key does.
			style := keyStyle
			if !row.available {
				style = subtleStyle
			}
			key := padRight(style.Render(cap), keyColumn)
			if selected {
				// Padded before it is rendered, not after: the selected row
				// is a band across the card, and padding a rendered cap
				// leaves the band starting mid-row at the description.
				style = selectedKeyStyle
				key = style.Render(padRight(cap, keyColumn))
			}
			for i, line := range textfmt.Wrap(text, room) {
				prefix := key
				if i > 0 {
					prefix = indent
				}
				body := highlightMatch(line, query, room)
				if !row.available {
					body = subtleStyle.Render(textfmt.TruncateWidth(line, max(room, 1), "…"))
				}
				if selected {
					body = selectedTextStyle.Render(textfmt.TruncateWidth(line, max(room, 1), "…"))
				}
				lines = append(lines, prefix+body)
			}
		}
	}
	return lines, anchors
}

// highlightMatch renders a description with the matched run picked out, so
// a search lands the eye on the word it found instead of on the row.
func highlightMatch(text, query string, width int) string {
	text = textfmt.TruncateWidth(text, max(width, 1), "…")
	query = strings.TrimSpace(query)
	if query == "" {
		return mutedStyle.Render(text)
	}
	// Case folding can change a string's byte length, so the run to paint is
	// as long as the folded query, and a fold that moved the offsets past the
	// original drops the highlight instead of slicing out of range.
	folded := strings.ToLower(query)
	at := strings.Index(strings.ToLower(text), folded)
	if at < 0 || at+len(folded) > len(text) {
		return mutedStyle.Render(text)
	}
	hit := lipgloss.NewStyle().Foreground(colorBright).Bold(true)
	return mutedStyle.Render(text[:at]) + hit.Render(text[at:at+len(folded)]) +
		mutedStyle.Render(text[at+len(folded):])
}

func helpCardWidth(terminalWidth int) int {
	width := helpCardMaxWidth
	limit := terminalWidth - 4
	if terminalWidth < minSplitWidth {
		limit = terminalWidth // a phone's card takes the width, as cardMaxWidth
	}
	if terminalWidth >= 28 && width > limit {
		width = limit
	}
	return width
}

// helpBodyRoom is the rows of catalog the card can show: the frame's own
// chrome, the search line when one is up, and the error row come off the
// terminal's height first.
func (m *Model) helpBodyRoom() int {
	inner := cardInnerWidth(helpCardWidth(m.width))
	// Title, the blank under it, the blank above the rule, the rule itself,
	// the hint - which wraps on a narrow card - and the bottom rule.
	room := m.height - 5 - lipgloss.Height(legendInline(m.helpHint(), inner))
	if m.helpSearchActive() {
		room -= 2
	}
	if m.errBar.text != "" {
		room -= 2
	}
	// The notes under the body are drawn after it, so they come off the
	// body's own budget rather than off the bottom of the terminal. The
	// legend shows neither note: rebinds and refused overrides belong to
	// the key map, not to the glyphs.
	if !m.help.legend {
		room -= len(m.help.notes) + len(m.keyProblems)
	}
	return max(room, 1)
}

// resolvedRow is a help row with the key it is bound to now filled in.
type resolvedRow struct {
	key  string
	text string
	// ctx and action are set on a row the cursor can rebind; rebindable
	// says so without every reader having to know that an empty action is
	// what a prose row carries.
	ctx        keymap.Context
	action     keymap.Action
	rebindable bool
	available  bool
}

type resolvedSection struct {
	title string
	rows  []resolvedRow
}

// helpCatalog is the key map as this run shows it: any extension the config
// switched off, the static sections, then the operator's own snippets.
func (m *Model) helpCatalog() []helpSection {
	var catalog []helpSection
	if section, ok := m.configLeftoverHelpSection(); ok {
		catalog = append(catalog, section)
	}
	if section, ok := m.extensionHelpSection(); ok {
		catalog = append(catalog, section)
	}
	catalog = append(catalog, m.withoutHiddenExperiments(helpSections())...)
	catalog = append(catalog, m.extensionHelpSections()...)
	return append(catalog, m.snippetHelpSection(), m.launchSnippetHelpSection())
}

// SetExtensionNotes hands the board what configuring its extensions came
// to: one line per extension switched off, and per section nothing owns.
func (m *Model) SetExtensionNotes(notes []string) {
	m.extensionNotes = notes
}

// extensionHelpSection is the note the key map opens with when an
// extension is not serving, or nothing when every one is.
func (m *Model) extensionHelpSection() (helpSection, bool) {
	if len(m.extensionNotes) == 0 {
		return helpSection{}, false
	}
	rows := []helpRow{note("Fix the section with `gate-inbox config edit` and restart the board; sessions pick it up on their next MCP start.")}
	for _, text := range m.extensionNotes {
		rows = append(rows, lit("✕", text))
	}
	return helpSection{title: "disabled extensions", rows: rows}, true
}

// resolvedHelp is the catalog with every binding row asking the key map what
// it is bound to. This is the whole reason the screen prints live keys: no
// row holds one.
func (m *Model) resolvedHelp() []resolvedSection {
	catalog := m.helpCatalog()
	current := m.currentLegendRow()
	out := make([]resolvedSection, 0, len(catalog))
	for _, section := range catalog {
		rows := make([]resolvedRow, 0, len(section.rows))
		for _, row := range section.rows {
			if row.action == "" {
				rows = append(rows, resolvedRow{key: row.key, text: row.text})
				continue
			}
			rows = append(rows, resolvedRow{
				// On a phone the key shown is one it can send; an action with
				// none reads as unbound, which is the row to rebind it from.
				key:        keymap.Display(m.sideKey(row.ctx, row.action, m.hintBinding(row.ctx, row.action))),
				text:       m.sideHelpText(row.ctx, row.action, row.text),
				ctx:        row.ctx,
				action:     row.action,
				rebindable: true,
				available:  m.applies(row.ctx, row.action, current),
			})
		}
		out = append(out, resolvedSection{title: section.title, rows: rows})
	}
	return out
}

// helpCatalogSections is whichever catalog the card is showing: the key
// map, or the glyph legend one key off it.
func (m *Model) helpCatalogSections() []resolvedSection {
	if m.help.legend {
		return m.resolvedLegend()
	}
	return m.resolvedHelp()
}

// resolvedLegend is the glyph map as this run shows it. Every row is
// literal, so there is nothing to resolve and nothing to rebind; it is kept
// in resolved shape so search, layout and scroll read the same code as the
// key map.
func (m *Model) resolvedLegend() []resolvedSection {
	out := make([]resolvedSection, 0, len(legendSections()))
	for _, section := range legendSections() {
		rows := make([]resolvedRow, 0, len(section.rows))
		for _, row := range section.rows {
			rows = append(rows, resolvedRow{key: row.key, text: row.text})
		}
		out = append(out, resolvedSection{title: section.title, rows: rows})
	}
	var badges []resolvedRow
	for _, ext := range m.extUIs {
		if ext.BadgeLabel != "" && ext.BadgeDetail != "" {
			badges = append(badges, resolvedRow{key: ext.BadgeLabel, text: ext.BadgeDetail})
		}
	}
	if len(badges) > 0 {
		out = append(out, resolvedSection{title: "legend: extension badges", rows: badges})
	}
	return out
}

// legendDivider is divider in the legend's colors: the tick runs on the
// secondary accent rather than the primary, so the glyph map reads as its
// own screen rather than as more key map.
func legendDivider(label string, width int) string {
	head := lipgloss.NewStyle().Foreground(colorAccent2).Bold(true).Render("▍"+label) + " "
	dashes := width - textfmt.Width(label) - 2
	if dashes < 0 {
		dashes = 0
	}
	return head + lipgloss.NewStyle().Foreground(colorBorder).Render(strings.Repeat("─", dashes))
}

// legendGlyph renders one legend symbol in the colors the board itself uses:
// a session mark in its status tint, a pull request or ticket mark in the
// secondary accent. The key map paints every key in the primary accent, so
// the legend's palette tells the two screens apart at a glance.
func legendGlyph(key string) string {
	if state, ok := legendMarkStatus(key); ok {
		return statusTint(state, key)
	}
	return lipgloss.NewStyle().Foreground(colorAccent2).Bold(true).Render(key)
}

// legendMarkStatus names the session status a legend symbol stands for, for
// the rows that carry one. A pull request or ticket glyph names no status,
// so it falls through to the accent.
func legendMarkStatus(key string) (string, bool) {
	if key == "◒ "+statusLabel(status.Background) {
		return status.Background, true
	}
	fields := strings.Fields(key)
	if len(fields) == 0 {
		return "", false
	}
	switch fields[len(fields)-1] {
	case status.Working:
		return status.Working, true
	case status.Waiting:
		return status.Waiting, true
	case status.Finished:
		return status.Finished, true
	case status.Idle:
		return status.Idle, true
	case status.Delegating:
		return status.Delegating, true
	case status.Background:
		return status.Background, true
	case status.Pending:
		return status.Pending, true
	case status.Hibernating:
		return status.Hibernating, true
	case status.Errored:
		return status.Errored, true
	case status.Starting:
		return status.Starting, true
	}
	return "", false
}

// highlightLegendMatch renders a legend description with the matched run
// picked out. The key map's base is dim prose; the legend's is full body
// text on the same bright hit, so a search lands the same way on a screen
// that otherwise sits one tone up.
func highlightLegendMatch(text, query string, width int) string {
	text = textfmt.TruncateWidth(text, max(width, 1), "…")
	query = strings.TrimSpace(query)
	if query == "" {
		return valueStyle.Render(text)
	}
	folded := strings.ToLower(query)
	at := strings.Index(strings.ToLower(text), folded)
	if at < 0 || at+len(folded) > len(text) {
		return valueStyle.Render(text)
	}
	hit := lipgloss.NewStyle().Foreground(colorBright).Bold(true)
	return valueStyle.Render(text[:at]) + hit.Render(text[at:at+len(folded)]) +
		valueStyle.Render(text[at+len(folded):])
}

// legendBodyLines lays the glyph map out the way helpBodyLines lays the key
// map: a titled rule per section, then its symbols in two aligned columns.
// The legend has no rebind cursor, so every row is prose and nothing lands
// an anchor.
func (m *Model) legendBodyLines(sections []resolvedSection, width int, query string) ([]string, []int) {
	keyColumn := m.helpKeyColumn()
	if room := width / 3; keyColumn > room {
		keyColumn = max(room, 4)
	}
	var lines []string
	for i, section := range sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, legendDivider(section.title, width))
		for _, row := range section.rows {
			indent := spaces(keyColumn)
			room := max(width-keyColumn, 1)
			if row.key == "" {
				for _, line := range textfmt.Wrap(row.text, room) {
					lines = append(lines, indent+subtleStyle.Render(line))
				}
				continue
			}
			symbol := padRight(legendGlyph(row.key), keyColumn)
			for i, line := range textfmt.Wrap(row.text, room) {
				prefix := symbol
				if i > 0 {
					prefix = indent
				}
				lines = append(lines, prefix+highlightLegendMatch(line, query, room))
			}
		}
	}
	return lines, nil
}

// helpBindings is every rebindable row on screen, in the order the cursor
// walks them. Read off the same narrowed sections the body renders, so a
// search that hides a row also takes it out of the cursor's way. The legend
// binds nothing, so it walks nowhere.
func (m *Model) helpBindings() []resolvedRow {
	var rows []resolvedRow
	for _, section := range matchHelp(m.helpCatalogSections(), m.help.query) {
		for _, row := range section.rows {
			if row.rebindable {
				rows = append(rows, row)
			}
		}
	}
	return rows
}

func (m *Model) helpSearchActive() bool {
	return m.help.searching || m.help.query != ""
}

func (m *Model) helpScrollLimit() int {
	sections := matchHelp(m.helpCatalogSections(), m.help.query)
	inner := cardInnerWidth(helpCardWidth(m.width))
	var body []string
	if m.help.legend {
		body, _ = m.legendBodyLines(sections, inner, m.help.query)
	} else {
		body, _ = m.helpBodyLines(sections, inner, m.help.query)
	}
	return max(0, len(body)-m.helpBodyRoom())
}

func (m *Model) viewHelp() string {
	width := helpCardWidth(m.width)
	inner := cardInnerWidth(width)
	sections := matchHelp(m.helpCatalogSections(), m.help.query)

	var head []string
	if m.helpSearchActive() {
		head = append(head, m.helpSearchLine(sections), "")
	}

	var body []string
	var anchors []int
	if m.help.legend {
		body, anchors = m.legendBodyLines(sections, inner, m.help.query)
	} else {
		body, anchors = m.helpBodyLines(sections, inner, m.help.query)
	}
	m.followHelpCursor(anchors, len(body))
	if len(body) == 0 {
		empty := "no key matches that"
		if m.help.legend {
			empty = "no symbol matches that"
		}
		body = []string{subtleStyle.Render(empty)}
	}
	lines := append(head, fitBody(body, m.helpBodyRoom(), m.help.scroll)...)
	if !m.help.legend {
		// What the last rebind had to say, and anything keys.toml asked for and
		// did not get. Both belong on the key map and nowhere else: a refused
		// override is otherwise a key that does nothing with its explanation in
		// a process nobody can see.
		for i, note := range append(append([]string{}, m.help.notes...), m.keyProblems...) {
			style := subtleStyle
			if i == 0 && m.help.clash != nil {
				style = errStyle
			}
			lines = append(lines, style.Render(textfmt.TruncateWidth("· "+note, inner, "…")))
		}
	}

	title := " Keys · " + m.keysScope()
	if m.help.legend {
		title = " Legend"
	}
	return m.cardSized(width, m.helpTitleCap()+title, strings.Join(lines, "\n"), m.helpHint())
}

// helpSearchLine is the search's own row: what was typed, and how much of
// the map still answers to it.
func (m *Model) helpSearchLine(sections []resolvedSection) string {
	line := keyStyle.Render("search ") + valueStyle.Render(m.help.query)
	if m.help.searching {
		line += lipgloss.NewStyle().Foreground(colorAccent).Render("▏")
	}
	count := helpRowCount(sections)
	label := " keys"
	if count == 1 {
		label = " key"
	}
	if m.help.legend {
		label = " symbols"
		if count == 1 {
			label = " symbol"
		}
	}
	return line + subtleStyle.Render(fmt.Sprintf("   %d%s", count, label))
}

func (m *Model) helpHint() [][2]string {
	if m.help.legend {
		if m.help.searching {
			return [][2]string{{"type", "search"}, {"↵", "done"}, {"↑↓", "scroll"}, {"esc", "clear"}}
		}
		if m.help.query != "" {
			return [][2]string{{"↑↓", "scroll"}, {"ctrl+u/d", "page"}, {"l", "keys"},
				{"esc", "clear search"}, {"q/h/^h", "close"}}
		}
		return [][2]string{
			{"↑↓", "scroll"}, {"ctrl+u/d", "page"}, {"/", "search"}, {"l", "keys"}, {"esc/q/h/^h", "close"},
		}
	}
	if m.help.capturing {
		return [][2]string{{"any key", "bind it"}, {"esc", "cancel"}}
	}
	if m.help.clash != nil {
		return [][2]string{{m.keysCap(keymap.ContextConfirm, keymap.Confirm), "move it here"}, {"esc/n", "leave both as they are"}}
	}
	if m.help.searching {
		return [][2]string{{"type", "search"}, {"↵", "done"}, {"↑↓", "scroll"}, {"esc", "clear"}}
	}
	if m.help.query != "" {
		return [][2]string{{m.navCap(keymap.ContextList), "select"}, {"↵", "rebind"}, {"r", "default"},
			{"l", "legend"}, {"esc", "clear search"}, {"q/h/^h", "close"}}
	}
	return [][2]string{
		{m.navCap(keymap.ContextList), "select"}, {"↵", "rebind"}, {"r", "default"},
		{"ctrl+u/d", "page"}, {"/", "search"}, {"l", "legend"}, {"w", "welcome guide"}, {"esc/q/h/^h", "close"},
	}
}

// helpTitleCap is the key the card prints in its own title. It is read from
// the live map rather than written as a literal, so a rebind of Help -- or the
// H default this screen also answers to -- is named on the frame the reader is
// looking at instead of the key it had when the title was written.
func (m *Model) helpTitleCap() string {
	if cap := keymap.Display(m.km().Key(keymap.ContextList, keymap.Help)); cap != "" {
		return cap
	}
	return "?"
}

func (m *Model) openHelp() {
	m.help = helpState{returnMode: m.mode, searching: true}
	m.mode = modeHelp
}

func (m *Model) closeHelp() {
	back := m.help.returnMode
	m.help = helpState{}
	m.mode = back
}

// followHelpCursor keeps the selected binding on screen and the cursor on a
// row that exists: a search narrows the list under it, and a rebind can move
// the row it is on.
func (m *Model) followHelpCursor(anchors []int, body int) {
	if len(anchors) == 0 {
		m.help.cursor = 0
		return
	}
	m.help.cursor = min(max(m.help.cursor, 0), len(anchors)-1)
	room := m.helpBodyRoom()
	line := anchors[m.help.cursor]
	if m.help.follow {
		// The cursor moved: the page goes to it.
		switch {
		case line < m.help.scroll:
			m.help.scroll = line
		case line >= m.help.scroll+room:
			m.help.scroll = line - room + 1
		}
		m.help.scroll = min(max(m.help.scroll, 0), max(0, body-room))
		m.help.follow = false
		return
	}
	// The page moved instead -- a page key, a search, a card that resized --
	// so the cursor goes to it. Leaving the selection off screen would leave
	// ↵ rebinding a row nobody is looking at.
	if line >= m.help.scroll && line < m.help.scroll+room {
		return
	}
	for i, anchor := range anchors {
		if anchor >= m.help.scroll && anchor < m.help.scroll+room {
			m.help.cursor = i
			return
		}
	}
}

// moveHelpCursor steps the selection over the bindings on screen.
func (m *Model) moveHelpCursor(delta int) {
	count := len(m.helpBindings())
	if count == 0 {
		return
	}
	m.help.cursor = min(max(m.help.cursor+delta, 0), count-1)
	m.help.follow = true
	m.help.notes = nil
}

func (m *Model) scrollHelp(delta int) {
	m.help.scroll = min(max(m.help.scroll+delta, 0), m.helpScrollLimit())
}

// helpPage is how far a page key scrolls: the rows fitBody leaves showing
// between its "more above" and "more below" markers, less one kept for
// context. A step of room-1 put one row under a marker at every boundary,
// and a binding that landed there was on no page at all.
func (m *Model) helpPage() int {
	return max(m.helpBodyRoom()-3, 1)
}

func (m *Model) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	if m.help.searching {
		return m.handleHelpSearchKey(msg)
	}
	// While the screen is waiting for a key to bind, every key is that key.
	// Nothing below may claim one: the whole point is that any key can be
	// bound, esc included -- which is why esc is read first and means cancel
	// rather than binding itself.
	if m.help.capturing {
		return m.captureRebind(msg)
	}
	if m.help.clash != nil {
		return m.answerRebindClash(msg)
	}
	// The legend binds nothing, so its keys scroll rather than select: up
	// and down move the page the cursor would have pulled along, and l
	// walks back to the key map it came from.
	if m.help.legend {
		switch msg.String() {
		case "esc":
			if m.help.query != "" {
				m.help.query = ""
				m.help.scroll = 0
				return m, nil
			}
			m.closeHelp()
			return m, m.startStartupTick()
		case "q", "?", "h", "H", "shift+h", "ctrl+h":
			m.closeHelp()
			return m, m.startStartupTick()
		case "l":
			m.help.legend = false
			m.help.scroll = 0
			m.help.cursor = 0
		case "w":
			m.closeHelp()
			return m, m.openWelcome()
		case "/":
			m.help.searching = true
		case "up", "k":
			m.scrollHelp(-1)
		case "down", "j":
			m.scrollHelp(1)
		case "pgup", "ctrl+u":
			m.scrollHelp(-m.helpPage())
		case "pgdown", "ctrl+d":
			m.scrollHelp(m.helpPage())
		case "g", "home":
			m.help.scroll = 0
		case "G", "end":
			m.help.scroll = m.helpScrollLimit()
		}
		return m, nil
	}
	switch msg.String() {
	case "esc":
		if m.help.query != "" {
			m.help.query = ""
			m.help.scroll = 0
			return m, nil
		}
		m.closeHelp()
		return m, m.startStartupTick()
	case "q", "?", "h", "H", "shift+h", "ctrl+h":
		m.closeHelp()
		return m, m.startStartupTick()
	case "w":
		// The welcome card again, from the one screen every operator finds:
		// it is where the first-run checklist is, and it shows only once.
		m.closeHelp()
		return m, m.openWelcome()
	case "enter":
		return m.armRebind()
	case "r":
		return m.resetSelectedBinding()
	case "l":
		// The glyph map, off the key map: session marks and work marks in
		// their own colors, back with the same key.
		m.help.legend = true
		m.help.scroll = 0
		m.help.cursor = 0
	case "/":
		m.help.searching = true
	case "up", "k":
		m.moveHelpCursor(-1)
	case "down", "j":
		m.moveHelpCursor(1)
	case "pgup", "ctrl+u":
		m.scrollHelp(-m.helpPage())
	case "pgdown", "ctrl+d":
		m.scrollHelp(m.helpPage())
	case "g", "home":
		m.help.scroll = 0
	case "G", "end":
		m.help.scroll = m.helpScrollLimit()
	}
	return m, nil
}

// selectedBinding is the row the rebind cursor is on.
func (m *Model) selectedBinding() (resolvedRow, bool) {
	rows := m.helpBindings()
	if m.help.cursor < 0 || m.help.cursor >= len(rows) {
		return resolvedRow{}, false
	}
	return rows[m.help.cursor], true
}

// armRebind puts the screen into capture: the next key pressed becomes the
// selected action's key. It is ↵ because ↵ is what opens the thing under a
// cursor everywhere else here; the key that used to close this screen is now
// q, esc and ? -- three ways out, which is two more than it needs.
func (m *Model) armRebind() (tea.Model, tea.Cmd) {
	row, ok := m.selectedBinding()
	if !ok {
		m.help.notes = []string{"nothing here to rebind"}
		return m, nil
	}
	m.help.capturing = true
	m.help.notes = []string{"rebinding " + string(row.action) + " — press the key, esc to cancel"}
	return m, nil
}

// captureRebind takes the key the operator pressed and binds it.
//
// One key replaces the whole binding rather than being added to it. The
// second and third spellings a default carries are the same press reported
// differently by different terminals, and there is no way to ask an operator
// for those: they press one key, and the one they pressed is what the map
// records. keyName is what it is recorded as, so a chord binds as the chord
// rather than as the character its terminal reported.
func (m *Model) captureRebind(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.help.capturing = false
	if msg.String() == "esc" {
		m.help.notes = []string{"left as it was"}
		return m, nil
	}
	row, ok := m.selectedBinding()
	if !ok {
		return m, nil
	}
	key := keyName(msg)
	// A side-following binding is stored as the right-hand rail reads it, so
	// a key pressed with the rail on the left is mirrored back before it is
	// written.
	stored := m.sideKey(row.ctx, row.action, key)
	if owner, taken := m.km().Action(row.ctx, stored); taken && owner != row.action {
		// A move the map would refuse anyway -- the last key of an action the
		// screen needs -- is refused now rather than offered and then refused.
		if refusals := m.rebindRefusals(row.ctx, row.action, stored); len(refusals) > 0 {
			m.help.notes = refusals
			return m, nil
		}
		m.help.clash = &rebindClash{ctx: row.ctx, action: row.action, key: stored, owner: owner}
		m.help.notes = []string{
			keymap.Display(key) + " is already bound to " + m.actionName(row.ctx, owner),
			"move it to " + string(row.action) + "? " + string(owner) + " loses it",
		}
		return m, nil
	}
	m.applyRebind(row.ctx, row.action, stored, "")
	return m, nil
}

// answerRebindClash takes the operator's answer to a clash. It is a
// confirmation like any other, so yes is the confirm dialog's own binding and
// no is the n/esc every dialog reads. Moving the key unbinds it from the
// action that held it, which the map does as part of the rebind; anything but
// a yes or a no leaves the question up.
func (m *Model) answerRebindClash(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	clash := m.help.clash
	if m.isAction(keymap.ContextConfirm, keymap.Confirm, msg) {
		m.help.clash = nil
		m.applyRebind(clash.ctx, clash.action, clash.key, clash.owner)
		return m, nil
	}
	switch msg.String() {
	case "esc", "n":
		m.help.clash = nil
		m.help.notes = []string{"left as it was: " + keymap.Display(clash.key) + " stays on " + string(clash.owner)}
	}
	return m, nil
}

// applyRebind writes the binding and says what changed, naming the action
// that gave the key up when there was one.
func (m *Model) applyRebind(ctx keymap.Context, action keymap.Action, key string, from keymap.Action) {
	if notes := m.rebind(ctx, action, []string{key}); len(notes) > 0 {
		m.help.notes = notes
		return
	}
	m.help.notes = []string{string(action) + " is now " + keymap.Display(key)}
	if from != "" {
		left := "no key"
		if keys := m.km().Keys(ctx, from); len(keys) > 0 {
			left = keymap.Display(keys[0])
		}
		m.help.notes = append(m.help.notes, string(from)+" gave it up and is now on "+left)
	}
}

// rebindRefusals is what the map would refuse about moving action onto key,
// asked without installing the result.
func (m *Model) rebindRefusals(ctx keymap.Context, action keymap.Action, key string) []string {
	_, problems := m.km().Rebind(ctx, action, []string{key})
	var refusals []string
	for _, problem := range problems {
		if problem.Context == ctx && problem.Action == action {
			refusals = append(refusals, problem.Error())
		}
	}
	return refusals
}

// actionName is an action as the key map lists it: its label from the live
// map, an extension's included, with the name the key file uses beside it.
func (m *Model) actionName(ctx keymap.Context, action keymap.Action) string {
	for _, binding := range m.km().Bindings(ctx) {
		if binding.Action == action && binding.Label != "" {
			return `"` + binding.Label + `" (` + string(action) + ")"
		}
	}
	return string(action)
}

// resetSelectedBinding puts the selected action back on the keys it shipped
// with.
func (m *Model) resetSelectedBinding() (tea.Model, tea.Cmd) {
	row, ok := m.selectedBinding()
	if !ok {
		return m, nil
	}
	m.help.notes = append([]string{string(row.action) + " is back on its default"},
		m.resetBinding(row.ctx, row.action)...)
	return m, nil
}

// handleHelpSearchKey types into the search. Scrolling stays live while it
// is up, so a query with more hits than the card can show is still readable
// without leaving the field.
func (m *Model) handleHelpSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter":
		m.help.searching = false
	case "esc":
		if m.help.query == "" {
			m.closeHelp()
			return m, m.startStartupTick()
		}
		m.help.searching = false
		m.help.query = ""
		m.help.scroll = 0
	case "ctrl+h":
		m.closeHelp()
		return m, m.startStartupTick()
	case "backspace":
		if runes := []rune(m.help.query); len(runes) > 0 {
			m.help.query = string(runes[:len(runes)-1])
			m.help.scroll = 0
		}
	case "up":
		m.scrollHelp(-1)
	case "down":
		m.scrollHelp(1)
	case "pgup":
		m.scrollHelp(-m.helpPage())
	case "pgdown":
		m.scrollHelp(m.helpPage())
	default:
		// v2 fills Text only for printable keys, which is exactly the
		// KeyRunes-or-space pair the v1 type switch matched here.
		if text := msg.Key().Text; text != "" {
			m.help.query += text
			m.help.scroll = 0
		}
	}
	return m, nil
}
