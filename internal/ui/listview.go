// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/clipboard"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

// railGutter is the left inset every rail line shares, and contentGutter
// the content column's. Consistent insets are what make an unbordered
// layout read as columns.
const (
	railGutter    = 2
	contentGutter = 2
	// railInset is the pad inside the rail's own column, one short of
	// railGutter because the edge column already occupies the first cell.
	railInset = railGutter - 1
)

const shellGlyph = "❯"

// viewListFrame is the session content beside the sessions rail, both
// painted surfaces rather than drawn panels. The rail sits on the right by
// default, so the agent's pane keeps the left edge the eye starts a line
// from; the sidebar setting puts it on the left instead (see sidebar.go).
func (m *Model) viewListFrame() string {
	return strings.Join(m.viewListRows(), "\n")
}

// viewListRows is viewListFrame as the rows it joins. The frame is pinned to
// the terminal's height and, on OLED, repainted row by row before it is
// joined; handing those steps the rows saves splitting and rejoining the
// whole screen for each of them.
func (m *Model) viewListRows() []string {
	leftWidth, rightWidth := m.splitWidths()
	footer := m.viewFooter()
	bodyHeight := m.listBodyHeightFor(footerHeight(footer))

	if rightWidth == 0 {
		return m.viewOnePaneRows(bodyHeight, footer)
	}

	// The seam between the content and the rail tees into the top rule and
	// runs down to meet the footer's.
	contentWidth := rightWidth - 1

	frame := []string{}
	// The rail's fill runs from the seam column through the edge column,
	// and bleeds half a cell further left, and half a cell above and below
	// its body rows — soft edges drawn with half blocks, the finest step a
	// character cell allows. The last column is drawn as foreground blocks
	// so the window margin beside it keeps the terminal's own background
	// and the fill's corners land exactly on the cell grid.
	bleedWidth := contentWidth - 2
	railWidth := leftWidth - 1
	// Set before the content is laid out: the pane box it records for hit
	// testing starts here. With the rail on the left the content starts
	// past the edge, the rail, the seam and the bleed.
	m.pane.columnX = 1
	if m.railOnLeft() {
		m.pane.columnX = leftWidth + 2
	}
	railRows := m.railLines(railWidth, bodyHeight)
	railX := rightWidth
	if m.railOnLeft() {
		railX = 1
	}
	m.railHit = newRailHitMap(railRows, railX, railWidth)
	contentRows := m.contentLines(bleedWidth, bodyHeight)
	seam := make([]string, bodyHeight)
	edge := make([]string, bodyHeight)
	for i := range seam {
		seam[i] = m.seamCell(i < len(railRows) && railRows[i].rule)
		tone := panelHex()
		if i < len(railRows) && railRows[i].tone != "" {
			tone = railRows[i].tone
		}
		edge[i] = railEdgeCell(tone)
	}
	frame = append(frame, m.topRule(leftWidth+1, m.width))
	if m.railOnLeft() {
		// The mirror image: the rail's edge column opens the row, and the
		// content ends on the ring's right upright.
		frame = append(frame, joinColumns(
			edge,
			paintContent(m.paints(), railRows, railWidth, bodyHeight, panelHex()),
			seam,
			m.bleedColumn(bodyHeight),
			paintContent(m.paints(), contentRows, bleedWidth, bodyHeight, backdropHex()),
			m.focusRightColumn(bodyHeight),
		)...)
	} else {
		frame = append(frame, joinColumns(
			m.focusLeftColumn(bodyHeight),
			paintContent(m.paints(), contentRows, bleedWidth, bodyHeight, backdropHex()),
			m.bleedColumn(bodyHeight),
			seam,
			paintContent(m.paints(), railRows, railWidth, bodyHeight, panelHex()),
			edge,
		)...)
	}
	bottom := m.boundedRuleRow(leftWidth+1, m.width, "▄")
	if m.ringed() && m.pane.box.ok {
		bottom = m.focusBottomRule(leftWidth+1, m.width)
	}
	frame = append(frame, bottom)
	for _, line := range splitLines(footer) {
		frame = append(frame, m.paints().paint(line, m.width, backdropHex()))
	}
	frame = m.overlayLegendPeek(frame, bodyHeight)
	return m.overlayTopRight(frame, m.statusToast(), m.listChromeRows()+1)
}

// viewOnePaneRows draws a single panel across the whole terminal, for a width
// too narrow to give either panel a usable share.
//
// Which panel depends on what the operator is doing: focus mode is driving a
// live agent and the pane it mirrors is the whole point, so it takes the
// screen; everything else shows the list. Collapsing to the list in both cases
// would leave a focused session with nowhere to draw.
func (m *Model) viewOnePaneRows(bodyHeight int, footer string) []string {
	frame := []string{}
	paneWidth := m.width - 1
	rows := m.railLines(paneWidth, bodyHeight)
	tone := panelHex()
	// No content column, so a click can never land in a pane.
	m.pane.columnX = m.width + 1
	m.railHit = newRailHitMap(rows, 1, paneWidth)
	if m.ringed() || m.mode == modeCleared || m.reviewPageOpen() {
		// Set before the content is laid out: the pane box it records for
		// hit testing starts here, and the off-screen column above would
		// put every click outside it.
		m.pane.columnX = 1
		rows = m.contentLines(paneWidth, bodyHeight)
		tone = backdropHex()
		m.railHit = railHitMap{}
	}

	edge := make([]string, bodyHeight)
	for i := range edge {
		cell := tone
		if i < len(rows) && rows[i].tone != "" {
			cell = rows[i].tone
		}
		edge[i] = paneEdgeCell(cell)
	}

	// There is no seam to decorate, so the caps fall back to the plain rule --
	// focused, the top one still carries the mode's title.
	if !m.bareTop() {
		frame = append(frame, m.topRule(m.width, m.width))
	}
	frame = append(frame, joinColumns(edge, paintContent(m.paints(), rows, paneWidth, bodyHeight, tone))...)
	if m.frameNoticeOnRule() {
		frame = append(frame, m.frameNoticeRule(m.width))
	} else {
		frame = append(frame, m.boundedRuleRow(m.width, m.width, "▄"))
	}
	for _, line := range splitLines(footer) {
		frame = append(frame, m.paints().paint(line, m.width, backdropHex()))
	}
	frame = m.overlayLegendPeek(frame, bodyHeight)
	return m.overlayTopRight(frame, m.statusToast(), m.listChromeRows()+1)
}

// searchFieldLine is the live filter at the head of the rail: the typed
// query with a caret, and the key that closes it when there is room. With
// the field closed and a query still applied it drops the caret and offers
// to edit instead, so the rail always accounts for the entries it is
// holding back.
func (m *Model) searchFieldLine(width int) string {
	indent := spaces(railInset)
	glyph := keyStyle.Render("≡ ")
	caret := lipgloss.NewStyle().Foreground(colorAccent).Render("▏")
	// hints run widest first; the field shows the first that fits. The tab
	// hint names the scope tab switches to, as esc's names what it does, and
	// outlasts esc on a narrow rail because it is the less guessable key.
	toggle := "title only"
	if m.searchTitleOnly {
		// A title-only query says so beside the glyph, so a short list
		// reads as narrowed rather than as sessions gone missing.
		glyph += subtleStyle.Render("title: ")
		toggle = "all"
	}
	var hints []string
	if m.searching {
		tab := keyCapQuiet("tab", toggle)
		hints = []string{tab + " " + keyCapQuiet("esc", "close"), tab}
	} else {
		caret = ""
		if key := m.cap(keymap.ContextList, keymap.Search); key != "" {
			hints = []string{keyCapQuiet(key, "edit")}
		}
	}
	chrome := railInset + textfmt.Width(glyph) + textfmt.Width(caret)

	if m.search == "" {
		placeholder := "fuzzy session search"
		if m.searchTitleOnly {
			placeholder = "name or generated title"
		}
		field := glyph + caret + subtleStyle.Render(placeholder)
		for _, hint := range hints {
			if gap := width - railInset - textfmt.Width(field) - textfmt.Width(hint) - 1; gap >= 2 {
				return indent + field + spaces(gap) + hint
			}
		}
		return indent + field
	}
	// A query longer than the rail keeps its end: that is where the caret is
	// and where the next keystroke lands.
	hint, room := "", width-chrome
	for _, h := range hints {
		if r := width - chrome - textfmt.Width(h) - 2; r >= 8 {
			hint, room = h, r
			break
		}
	}
	query := m.search
	if textfmt.Width(query) > room {
		query = "…" + string([]rune(query)[len([]rune(query))-max(room-1, 1):])
	}
	field := glyph + valueStyle.Render(query) + caret
	if hint == "" {
		return indent + field
	}
	gap := width - railInset - textfmt.Width(field) - textfmt.Width(hint) - 1
	return indent + field + spaces(max(gap, 1)) + hint
}

// matchedInPane reports that the filter kept this session for what its pane
// is showing and for nothing the row prints. Such a row carries the query
// nowhere the reader can see it, so it reads as a stray match unless it says
// where the hit was.
func (m *Model) matchedInPane(sess store.Session) bool {
	query := strings.ToLower(strings.TrimSpace(m.search))
	if query == "" || m.searchTitleOnly {
		return false
	}
	return m.termsFound(sess, query).needsPane()
}

// paneHitBadge wears the search field's own glyph, so the mark and the field
// that caused it read as one thing. Foreground only, like the inbox badge: a
// fill would punch through the band a selected row paints behind it.
func paneHitBadge() string {
	return keyStyle.Render("≡") + subtleStyle.Render("pane")
}

// A banner over the rail's entries costs the list the rows it paints plus its
// padding, so each one is only laid while entries still have railListMin rows
// under it: a rail that is all banner says nothing about the fleet.
const railBannerRows, railListMin = 3, 3

// railLines is the sessions rail: the entry list on top and the machine
// meters docked under it.
func (m *Model) railLines(width, height int) []contentLine {
	// The entry lists read the next marker, so it is settled before either.
	m.triageNext = m.computeTriageNext()
	// Both queues folded hand the rail back to its docked panels, under
	// the two headings.
	if m.reviewQueue && (m.showsBoth() || m.onReviewsTab()) && !m.queuesFolded() {
		return m.workspaceRailLines(width, height)
	}
	// Each docked panel heads itself with a fold row (see railfold.go); a
	// folded panel is that row alone.
	full := m.computerLines(width)
	// A folded dock costs its header alone, so the tier is judged on that
	// row: the rows it gave back are what lets the details panel still fit.
	dockRows := len(full) + 1
	if m.railFolds[railFoldSystem] {
		dockRows = 1
	}
	tier := m.dockTier(height, dockRows)
	var meters []contentLine
	switch {
	case tier == dockNone:
	case m.railFolds[railFoldSystem]:
		meters = []contentLine{m.railFoldHead(railFoldSystem, width)}
	case tier == dockBrief:
		meters = []contentLine{{text: m.computerBrief(width)}}
		if m.phoneBand() {
			meters[0].bg, meters[0].tone = blockHex(), blockHex()
		}
	default:
		meters = append(meters, m.railFoldHead(railFoldSystem, width))
		keys := m.routeQuotaRowKeys(len(full))
		for i, line := range full {
			meters = append(meters, contentLine{text: line, quota: keys[i]})
		}
		// The graph is left out of the tier: opening it must not fold the
		// dock it opens in.
		meters = m.withQuotaGraph(meters, width, height-len(meters)-1-railListMin)
	}
	// On a phone the one-line reading is a band of its own tone, so it
	// needs no rule to set it off the list: the rule is a session row.
	meterRule := 1
	if m.phoneBand() && tier == dockBrief && !m.railFolds[railFoldSystem] {
		meterRule = 0
	}
	listHeight := height
	if meters != nil {
		listHeight = height - len(meters) - meterRule
	}
	// The opening block only rides a rail with the full dock, and only while
	// the list keeps the rows the full dock itself promises it. The selected
	// row's facts sit right above the prompt it was launched with, since both
	// answer "what is this" before the dock answers "how loaded is the
	// machine".
	var opening []contentLine
	// On a phone a waiting session's question takes the opening block's place
	// whatever the dock's tier: it is the reason the board was opened. It
	// keeps the list its floor, giving up the question's own rows first.
	if card := m.askCardLines(width); len(card) > 0 {
		for len(card) > 0 && listHeight-len(card)-1 < railListMin {
			card = dropAskPromptRow(card)
		}
		if len(card) > 0 {
			opening = card
			listHeight -= len(card) + 1
		}
	}
	if opening == nil && tier == dockFull && m.mode != modeCleared {
		block := m.sessionDetailLines(width)
		for _, line := range m.promptLines(width) {
			block = append(block, contentLine{text: line})
		}
		if len(block) > 0 {
			head := m.railFoldHead(railFoldDetails, width)
			if m.railFolds[railFoldDetails] {
				block = nil
			}
			block = append([]contentLine{head}, block...)
			if listHeight-len(block)-1 >= dockFullMinList {
				opening = block
				listHeight -= len(block) + 1
			}
		}
	}
	// On a phone the replies a session at rest is waiting for ride one row
	// over the opening block, or stand in for it, while the list keeps its
	// floor.
	if line, ok := m.replyBarLine(width); ok {
		if opening == nil && listHeight-2 >= railListMin {
			opening = []contentLine{line}
			listHeight -= 2
		} else if opening != nil && listHeight-1 >= railListMin {
			opening = append([]contentLine{line}, opening...)
			listHeight--
		}
	}
	var rows []contentLine
	// The tab bar heads the rail whenever the Review queue experiment is on,
	// so the Reviews tab is one key away and its count shows from Sessions.
	if m.reviewQueue {
		rows = append(rows, contentLine{text: m.reviewsTabBar(width)})
	}
	if m.queuesFolded() {
		rows = append(rows, m.queueHead(railFoldSessions, width), m.queueHead(railFoldReviews, width))
	} else {
		rows = m.sessionRailLines(rows, width, listHeight)
	}
	if len(rows) > listHeight {
		rows = rows[:listHeight]
	}
	// The dock is pinned at the rail's foot, with the opening block right
	// above it, so both sit at the same place on every terminal however
	// short the list is: the reader's eye goes to the bottom-left corner for
	// the machine, and just above it for what the selected agent was asked.
	//
	// A phone is the exception for the opening block. Its list is often
	// shorter than the screen, most of all with the keyboard down, and a
	// question or reply row pinned to the foot sits twenty blank rows from
	// the session it is about. There it rides right under the list, and the
	// blank rows go below it.
	if opening != nil && m.phoneBand() {
		listHeight += 1 + len(opening)
		rows = append(rows, contentLine{rule: true})
		rows = append(rows, opening...)
		opening = nil
	}
	for len(rows) < listHeight {
		rows = append(rows, contentLine{})
	}
	if opening != nil {
		rows = append(rows, contentLine{rule: true})
		rows = append(rows, opening...)
	}
	if meters != nil {
		if meterRule > 0 {
			rows = append(rows, contentLine{rule: true})
		}
		rows = append(rows, meters...)
	}
	for len(rows) < height {
		rows = append(rows, contentLine{})
	}
	return rows[:height]
}

// sessionRailLines is the Sessions tab's part of the rail, under whatever
// rows already head it: the search field, the filter badges and the entries.
func (m *Model) sessionRailLines(rows []contentLine, width, listHeight int) []contentLine {
	// A tight terminal skips the padding rows outright: the blank line either
	// side of a field is a row the list needs more than the field does.
	tight := m.tight()
	room := func(cost int) bool { return listHeight-len(rows)-cost >= railListMin }
	// Search heads the list it filters, so the query sits over the entries it
	// is narrowing. It is also the field being typed into, so a rail too tight
	// for the padded block keeps the bare field rather than dropping it.
	if m.searching || m.search != "" {
		field := contentLine{text: m.searchFieldLine(width)}
		switch {
		case !tight && room(railBannerRows):
			rows = append(rows, contentLine{}, field, contentLine{})
		case room(1):
			rows = append(rows, field)
		}
	}
	// On a phone the list opens on what needs the operator: see needsyou.go.
	if line, ok := m.needsYouLine(width); ok && room(1) {
		rows = append(rows, line)
	}
	// The list starts straight under the pane's top edge; the empty state
	// centers itself in the full list area instead. Every filter the rail is
	// under gets a badge here, since a narrowed list cannot show what it is
	// leaving out. A rail too tight for the padded block keeps the bare
	// badges, the way the search field does.
	if lines := m.filterBadgeLines(); len(lines) > 0 {
		switch {
		case !tight && room(len(lines)+2):
			rows = append(rows, contentLine{})
			rows = append(rows, lines...)
			rows = append(rows, contentLine{})
		case room(len(lines)):
			rows = append(rows, lines...)
		}
	}
	return append(rows, m.railEntryLines(width, max(listHeight-len(rows), 0))...)
}

// firstPromptRows is how many opening prompts the rail shows for the
// selected session: every one the conversation index keeps.
const firstPromptRows = convo.FirstPromptCount

// promptBlockRows is the most rows the opening block spends on prompt text.
// One long prompt takes them all, cut short at the end; short prompts share
// them, so a session opened with "fix the build" and "then run it" shows
// both.
const promptBlockRows = 4

// openingPrompts is what the session was started for, as typed: the
// source's opening for a migration, otherwise the conversation's own opening
// once the sweep has read it, and the launch prompt until then. An opening
// read from a conversation the row has left is not shown at all: the rail
// sits beside the conversation on screen, and a prompt the session there
// never saw is worse than a block that waits a tick for the new one.
func (m *Model) openingPrompts(sess store.Session) []string {
	if sess.MigrationID != "" && sess.MigrationID != sess.ID {
		for _, source := range m.sessions {
			if source.ID == sess.MigrationID {
				if opening := m.openingPrompts(source); len(opening) > 0 {
					return opening
				}
				break
			}
		}
	}
	if opening := typedPrompts(sess.MigrationOpening); len(opening) > 0 {
		return opening
	}
	if opening := m.firstPrompts[sess.ID]; len(opening) > 0 && m.openingOnConversation(sess) {
		return opening
	}
	// The launch prompt belongs to the conversation the row was created on.
	// A restart on an empty context retires that one, so the prompt it was
	// launched with describes an agent that is no longer in the pane.
	if typed := launch.TypedPrompt(sess.LaunchPrompt); typed != "" && sess.RetiredAgentSessionID == "" {
		return []string{typed}
	}
	return nil
}

// promptLines is the opening block above the machine dock: a label and the
// selected session's first prompts, wrapped to the rail. Nothing for a
// group row, or a session with no opening on file yet.
func (m *Model) promptLines(width int) []string {
	sess, ok := m.selected()
	if !ok {
		return nil
	}
	opening := m.openingPrompts(sess)
	if len(opening) == 0 {
		return nil
	}
	pad := spaces(railInset)
	room := width - railInset - 2
	if room < 8 {
		return nil
	}
	lines := []string{pad + subtleStyle.Render("prompt")}
	// A phone's rail is its whole screen, and a launch prompt wrapped at 48
	// columns ran to a dozen rows under the list. There it keeps a glance's
	// worth: phonePromptRows rows, the last ending on an ellipsis.
	type promptRow struct {
		text  string
		first bool
	}
	var rows []promptRow
	for _, wrapped := range m.promptWrap.rows(opening, room) {
		for j, line := range wrapped {
			rows = append(rows, promptRow{text: line, first: j == 0})
		}
	}
	if m.phoneKeys() && len(rows) > phonePromptRows {
		rows = rows[:phonePromptRows]
		last := &rows[len(rows)-1]
		last.text = textfmt.TruncateWidth(last.text, room-1, "") + "…"
	}
	for _, row := range rows {
		lead := "  "
		if row.first {
			lead = subtleStyle.Render("❯ ")
		}
		lines = append(lines, pad+lead+valueStyle.Render(row.text))
	}
	return lines
}

// phonePromptRows caps the selected session's launch prompt on a phone.
const phonePromptRows = 2

// railFactLabelWidth is the column every label in a rail identity block
// (session or group) is padded to, so the values under it line up.
const railFactLabelWidth = 8

// railFact is one label:value line of a rail identity block. value must
// already fit the room the caller computed, since a label column this
// narrow leaves no room for a second truncation pass.
func railFact(pad, label, value string) string {
	return pad + labelStyle.Render(padRight(label, railFactLabelWidth)) + value
}

// sessionDetailLines is the selected session's or group's identity: the
// facts that place it, right above the prompt block it sits beside. A
// session's name, its queued-message badge, its state and its age are left
// to the cursor row, which already draws them one glance away, so the block
// carries only what the row does not. Its start time stays: the row's clock
// is the last activity, which reads the same on a session launched a minute
// ago as on one that has been up for days.
func (m *Model) sessionDetailLines(width int) []contentLine {
	pad := spaces(railInset)
	room := width - railInset - 2
	if room < 8 {
		return nil
	}
	var lines []contentLine
	appendLines := func(texts ...string) {
		for _, text := range texts {
			lines = append(lines, contentLine{text: text})
		}
	}
	if group, ok := m.selectedGroup(); ok {
		appendLines(m.groupDetailLines(group, pad, room)...)
		return lines
	}
	sess, ok := m.selected()
	if !ok {
		return nil
	}
	tool := shortToolName(sess.Tool)
	if m.mode == modeRename && m.rename.sessID == sess.ID {
		if picked := m.renameTool(); picked != "" {
			tool = shortToolName(picked)
		}
	}
	// A session on a chosen model wears it on the same chip as the CLI it
	// qualifies. Most sessions run their CLI's default and say nothing, so
	// the chip only grows where the answer is not the obvious one.
	if sess.Model != "" {
		tool += " " + sess.Model
	}
	// And whose subscription it spends, or the provider it runs on, for the
	// same reason. A model the CLI already spells "<provider>/<model>" names
	// its provider itself.
	if sess.Account != "" {
		tool += " as " + sess.Account
	} else if sess.Provider != "" && !strings.HasPrefix(sess.Model, sess.Provider+"/") {
		tool += " via " + sess.Provider
	}
	factRoom := max(room-railFactLabelWidth, 1)
	usage := ""
	if m.procFor == sess.ID && m.proc.OK {
		usage = textfmt.TruncateWidth(
			labelStyle.Render("cpu ")+valueStyle.Render(fmt.Sprintf("%.1f%%", m.proc.CPUPercent))+
				subtleStyle.Render(" · ")+labelStyle.Render("ram ")+valueStyle.Render(fmt.Sprintf("%.1f%%", m.proc.RamPercent))+
				subtleStyle.Render(" · ")+valueStyle.Render(humanBytes(m.proc.RSS)),
			factRoom, "…")
	}
	appendLines(
		railFact(pad, "cli", chipStyle.Render(textfmt.TruncateWidth(tool, max(factRoom-2, 1), "…"))),
		railFact(pad, "group", lipgloss.NewStyle().Foreground(colorAccent2).Render(textfmt.TruncateWidth(displayGroup(sess.Group), factRoom, "…"))),
		railFact(pad, "dir", mutedStyle.Render(truncateTail(homeRelative(sess.Cwd), factRoom))),
		railFact(pad, "started", subtleStyle.Render(textfmt.TruncateWidth(relSince(sess.LaunchTime()), factRoom, "…"))),
	)
	if id := strings.TrimSpace(sess.AgentSessionID); id != "" {
		for _, text := range wideFact(pad, "session id", valueStyle.Render(id)+subtleStyle.Render(" · click to copy"), room) {
			lines = append(lines, contentLine{text: text, copyID: id})
		}
	}
	appendLines(trackedFact(pad, sess, room)...)
	if usage != "" {
		appendLines(railFact(pad, "usage", usage))
	}
	lines = append(lines, m.costLines(pad, room)...)
	now := time.Now()
	boardCompacts := false
	for _, fact := range m.extFacts[sess.ID] {
		boardCompacts = boardCompacts || fact.Label == compactLabel
		appendLines(wideFact(pad, fact.Label, extensionFactText(fact, now), room)...)
	}
	// Where an extension compacts the session itself, its line is the
	// auto-compact one and the settings file's window is only the CLI's own
	// fallback, so that one is named for what it is.
	if view, ok := m.compactWindows[sess.ID]; ok {
		label := compactLabel
		if boardCompacts {
			label = "claude window"
		}
		appendLines(wideFact(pad, label, compactFact(view, now), room)...)
	}
	// What its spawner granted it on its user's approval, one line each:
	// a widened permission is the one fact about a session nobody should
	// have to go looking for.
	for _, granted := range m.granted[sess.ID] {
		appendLines(railFact(pad, "grant", annotationStyle.Render(textfmt.TruncateWidth(granted, factRoom, "…"))))
	}
	return lines
}

// groupDetailLines is sessionDetailLines' counterpart for a selected group
// row: its name, how many agents sit under it, where it starts new ones, and
// what they are all doing.
func (m *Model) groupDetailLines(group, pad string, room int) []string {
	count := m.groupSessionCount(group)
	countLabel := fmt.Sprintf("%d agents", count)
	if count == 1 {
		countLabel = "1 agent"
	}
	title := lipgloss.NewStyle().Foreground(colorAccent2).Bold(true).Render(displayGroup(group))
	lines := []string{
		pad + subtleStyle.Render("group"),
		pad + textfmt.TruncateWidth(title+"  "+chipStyle.Render(countLabel), room, "…"),
	}
	path := m.groupPaths[group]
	suffix := ""
	if path == "" {
		path = m.shownGroupDir(group)
		suffix = " " + subtleStyle.Render("inherited")
	} else if m.pinnedGroups[group] {
		suffix = " " + subtleStyle.Render("pinned")
	}
	dir := mutedStyle.Render(truncateTail(homeRelative(path), max(room-railFactLabelWidth-textfmt.Width(suffix), 1))) + suffix
	lines = append(lines, railFact(pad, "dir", dir))
	if breakdown := m.groupStatusBreakdown(group); breakdown != "" {
		lines = append(lines, railFact(pad, "state", trimmedValue(breakdown)(max(room-railFactLabelWidth, 1))))
	}
	return lines
}

// promptPlain flattens a prompt to one run of words, so line breaks in what
// was typed do not spend the opening block's rows on blank lines. A pasted
// image reaches the agent as the path it was written to, which says nothing
// about the task, so the pictures drop out and the words stay.
func promptPlain(prompt string) string {
	var plain strings.Builder
	plain.Grow(len(prompt))
	for word := range strings.FieldsSeq(prompt) {
		if clipboard.IsPastePath(word) {
			continue
		}
		if plain.Len() > 0 {
			plain.WriteByte(' ')
		}
		plain.WriteString(word)
	}
	return plain.String()
}

// filterBadgeLines is one badge per narrowing the rail is under, each next
// to the key that lifts it. Ordered widest to narrowest: triage rebuilds
// the whole rail, the archive is a different fleet, the status and tool
// filters hide sessions, hiding empty groups only hides scaffolding.
func (m *Model) filterBadgeLines() []contentLine {
	var lines []contentLine
	badge := func(label, key, action string) {
		hint := legendLabelStyle.Render(action)
		if key != "" {
			hint = keyCap(key, action)
		}
		lines = append(lines, contentLine{text: spaces(railInset) + scopeBadgeStyle.Render(label) +
			subtleStyle.Render("  ") + hint})
	}
	list := keymap.ContextList
	// A badge the board lifts itself is a tap target that presses the key
	// it names; see railtap.go. On a phone it says tap rather than naming a
	// key the phone may not send.
	pressBadge := func(label string, press keymap.Action, out string) {
		if m.phoneBand() {
			lines = append(lines, contentLine{text: spaces(railInset) + scopeBadgeStyle.Render(label) +
				subtleStyle.Render("  ") + tapLabel(out), press: press})
			return
		}
		badge(label, m.hintKey(list, press), out)
		lines[len(lines)-1].press = press
	}
	if m.triage {
		// The rail has flattened the groups away by the time this paints, so
		// the badge is the only thing left saying which group the queue was
		// drawn from. Truncated rather than wrapped: the badge shares its
		// line with the key that lifts it.
		label := "TRIAGE"
		if m.triageScope != "" {
			label += " " + strings.ToUpper(textfmt.TruncateWidth(baseName(m.triageScope), 12, "…"))
		}
		pressBadge(label, keymap.Triage, "back to groups")
	}
	if m.layout == layoutBoard {
		// The other badges here narrow what the list shows; this one
		// reports the frame. It earns its row because the state hides its
		// own way out: a focused session with the rail away has no list to
		// print the key on, so the board has to carry it.
		pressBadge("WIDE", keymap.ToggleRail, "bring the pane back")
	}
	if m.showArchived {
		pressBadge("ARCHIVED", keymap.ArchivedView, "back to active")
	}
	if m.statusFilter.active() {
		pressBadge(strings.ToUpper(m.statusFilter.label()), keymap.StatusFilter, "show all")
	}
	if m.toolFilterActive() {
		pressBadge(m.toolFilterLabel(), keymap.ToolFilter, "show all")
	}
	m.extensionFilterBadges(badge)
	if m.hideEmptyGroups && !m.showArchived {
		pressBadge("HIDE EMPTY", keymap.EmptyGroups, "show empty")
	}
	return lines
}

// entryLines renders the visible slice of rows, which sit at offset in
// m.rows so the cursor and the tree guides still resolve against the whole
// list. Entries are two lines tall, so the window is measured in lines
// rather than rows. Each line carries the tone its entry painted, which the
// edge column matches.
func (m *Model) entryLines(rows []treeRow, offset, width, height int) []contentLine {
	boxed := m.cursorBoxed()
	isSelected := func(i int) bool { return m.mode != modeCleared && offset+i == m.cursor }
	render := func(entry treeRow, selected bool, index int, tone string) string {
		if !boxed || height < m.entryHeight(entry)+2 {
			return m.renderTreeRowContent(entry, selected, width, index, tone)
		}
		return m.renderTreeRow(entry, selected, width, index, tone)
	}
	// Root alone is still an empty list: it says what the rail holds, not
	// what to do about it being empty.
	if rest := rowsBelowRoot(rows); len(rest) == 0 {
		var lines []contentLine
		for i, entry := range rows {
			for _, line := range splitLines(render(entry, isSelected(i), offset+i, panelHex())) {
				lines = append(lines, contentLine{text: line})
			}
		}
		empty, hintAt, press := m.emptyRailLines(width, height-len(lines))
		for i, line := range empty {
			entry := contentLine{text: line}
			if i == hintAt {
				entry.press = press
			}
			lines = append(lines, entry)
		}
		return lines
	}
	heights := make([]int, len(rows))
	// An extension's header over a session is a line of the entry, drawn
	// outside its box, so the window keeps it with the row it heads.
	headers := make([][]string, len(rows))
	for i := range heights {
		headers[i] = m.extensionHeaderLines(rows[i], width, offset+i)
		heights[i] = m.entryHeight(rows[i]) + len(headers[i])
		if boxed && isSelected(i) && height >= heights[i]+2 && width >= 4 {
			heights[i] += 2
		}
	}
	top := m.listTop.index
	if m.listTop.key != "" {
		for i := range rows {
			if rowKey(rows[i]) == m.listTop.key {
				top = i
				break
			}
		}
	}
	start, end := lineWindow(heights, m.cursor-offset, height, top)
	if start < len(rows) {
		m.listTop = listAnchor{key: rowKey(rows[start]), index: start}
	}

	var lines []contentLine
	for i := start; i < end; i++ {
		selected := isSelected(i)
		entry := rows[i]
		// The cursor's entry is marked by its box rather than a fill; a row
		// being renamed lifts onto the band, behind the field being typed, and
		// so does the cursor's entry where there are no rows for the box.
		tone := panelHex()
		if m.renamingRow(entry) || (selected && !boxed) {
			tone = selectedHex()
		}
		for _, line := range headers[i] {
			lines = append(lines, contentLine{text: line, tone: panelHex()})
		}
		link := ""
		if entry.isArtifact() && entry.art.more == 0 {
			link = entry.art.url
		}
		sessionID := ""
		if entry.entersAs() {
			sessionID = entry.sess.ID
		}
		for _, line := range splitLines(render(entry, selected, offset+i, tone)) {
			lines = append(lines, contentLine{text: line, tone: tone, link: link, sessionID: sessionID})
		}
	}
	// The counters ride in whatever room the entries leave. Claiming a line
	// they do not have would trim an entry's last line away, and half a
	// two-line entry reads as a whole one that lost its meta.
	spare := height - len(lines)
	if start > 0 && spare > 0 {
		lines = append([]contentLine{{text: subtleText(spaces(railInset) + fmt.Sprintf("↑ %d more", start))}}, lines...)
		spare--
	}
	if end < len(rows) && spare > 0 {
		lines = append(lines, contentLine{text: subtleText(spaces(railInset) + fmt.Sprintf("↓ %d more", len(rows)-end))})
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return lines
}

// entryHeight is how many lines an entry paints: one in the compact list,
// two once the comfortable density unstacks the meta onto its own line.
// Groups match sessions either way, since a ragged list of one- and
// two-line rows reads as gaps rather than as rhythm.
func (m *Model) entryHeight(entry treeRow) int {
	// An artifact has no second line to unstack: its state already rides
	// beside it, and a blank line under every pull request would cost the
	// rail more rows than the work it is showing.
	if entry.isArtifact() || entry.isHead() {
		return 1
	}
	if m.stackedRows() {
		return 2
	}
	return 1
}

// listAnchor names the rail's top entry by identity, so a row a poll adds or
// drops above it does not slide the window; the index is the fallback once
// that entry is gone.
type listAnchor struct {
	key   string
	index int
}

// scrollMargin is how many entries the window keeps past the cursor before
// it scrolls, so a step shows what comes next.
const scrollMargin = 1

// lineWindow keeps the cursor's entry fully visible inside a line budget,
// scrolling by whole entries so an entry is never cut in half. The window
// starts where the last frame's did and moves only as far as the cursor and
// its margin need: a window rebuilt around the cursor every frame slides the
// whole list under a cursor that stays put, which reads as the list jumping
// on every step. One line stays free for a "more" counter.
func lineWindow(heights []int, cursor, budget, top int) (int, int) {
	if len(heights) == 0 || budget <= 0 {
		return 0, 0
	}
	cursor = min(max(cursor, 0), len(heights)-1)
	total := 0
	for _, h := range heights {
		total += h
	}
	if total <= budget {
		return 0, len(heights)
	}
	room := budget - 1
	span := func(from, to int) int {
		used := 0
		for i := from; i <= to; i++ {
			used += heights[i]
		}
		return used
	}
	start := min(max(top, 0), cursor)
	start = min(start, max(cursor-scrollMargin, 0))
	below := min(cursor+scrollMargin, len(heights)-1)
	for start < cursor && span(start, below) > room {
		start++
	}
	end, used := start, 0
	for end < len(heights) && used+heights[end] <= room {
		used += heights[end]
		end++
	}
	if end <= cursor {
		end = cursor + 1
	}
	// Never leave the bottom of the rail empty while entries above are cut.
	for end == len(heights) && start > 0 && used+heights[start-1] <= room {
		start--
		used += heights[start]
	}
	return start, end
}

// emptyRailLines is the empty list's block, centred in height rows, with the
// index of its hint line and the action a tap on that line presses ("" for
// none). On a phone the hint says tap, since the key it names may be one the
// phone cannot send.
func (m *Model) emptyRailLines(width, height int) ([]string, int, keymap.Action) {
	list := keymap.ContextList
	title := "no sessions yet"
	press, label, tapped := keymap.NewSession, "starts one", "start one"
	if m.showArchived {
		title = "nothing archived"
		press, label, tapped = keymap.ArchivedView, "back to active", "back to active"
	}
	if m.triage && m.triageScope != "" {
		title = "nothing in " + baseName(m.triageScope)
		press, label, tapped = keymap.Triage, "back to groups", "back to groups"
	}
	if m.statusFilter.active() {
		title = "nothing needs " + m.statusFilter.label()
		press, label, tapped = keymap.StatusFilter, "show all", "show all"
	}
	if m.toolFilterActive() {
		title = "nothing on " + m.toolFilter
		press, label, tapped = keymap.ToolFilter, "show all", "show all"
	}
	hint := m.keyHint(list, press, label)
	if m.phoneBand() {
		hint = tapLabel(tapped)
	}
	if search := strings.TrimSpace(m.search); search != "" {
		title = "no matches"
		hint = subtleStyle.Render("for \"" + search + "\"")
		press = ""
	}
	titleLine := centerLine(
		lipgloss.NewStyle().Bold(true).Foreground(colorBright).Render(title),
		width,
	)
	hintLine := centerLine(hint, width)
	block := []string{titleLine, "", hintLine}
	if height <= 0 {
		return block, 2, press
	}
	if height < len(block) {
		return block[:height], 2, press
	}
	out := make([]string, height)
	start := (height - len(block)) / 2
	copy(out[start:], block)
	return out, start + 2, press
}

// centerLine pads a styled string so its visible text sits in the middle
// of width columns.
func centerLine(s string, width int) string {
	if width <= 0 {
		return s
	}
	w := textfmt.Width(s)
	if w >= width {
		return textfmt.TruncateWidth(s, width, "…")
	}
	left := (width - w) / 2
	return spaces(left) + s
}

// treeGuidesAt is the ancestry trail left of a nested entry: a branch
// connector — ├─ mid-list, ╰─ for the last child — behind one guide per
// ancestor, so a group's children hang off its branch the way the legacy
// tree drew them. A slot goes quiet once its level has no further
// siblings below, which is what closes a branch off.
func (m *Model) treeGuidesAt(index int) string {
	return m.treeGuides(index, false)
}

func (m *Model) treeGuides(index int, trail bool) string {
	if index < 0 || index >= len(m.rows) {
		return ""
	}
	entry := m.rows[index]
	depth := entry.depth
	if depth <= 0 {
		return ""
	}
	// A compact rail spends one column on each slot but the row's own, which
	// keeps two: a level still reads as a step to the right, each upright
	// still lands under the corner it hangs from, and a row four deep keeps
	// seven columns of its name that three-wide slots took.
	compact := m.compactRail()
	var guides strings.Builder
	for slot := 1; slot <= depth; slot++ {
		continues := m.slotContinues(index, slot)
		branch := slot == depth || (entry.migrationHead && slot == entry.migrationDepth-1)
		corner := " "
		switch {
		case !trail && entry.migrationHead && slot == entry.migrationDepth:
			corner = "╭"
		case !trail && branch && continues:
			corner = "├"
		case !trail && branch:
			corner = "╰"
		case continues:
			corner = "│"
		}
		glyph := corner + "  "
		switch {
		case compact && slot == depth:
			glyph = corner + " "
		case compact:
			glyph = corner
		case corner == "╭" || corner == "├" || corner == "╰":
			glyph = corner + "─ "
		}
		if slot == entry.migrationDepth {
			guides.WriteString(lipgloss.NewStyle().Foreground(colorAccent).Render(glyph))
		} else {
			guides.WriteString(subtleText(glyph))
		}
	}
	return guides.String()
}

// treeGuideTrail is the same ancestry read one line lower: every branch
// the entry's own row connected to carries straight down past its second
// line, so a two-line entry cannot leave a gap in the tree.
func (m *Model) treeGuideTrail(index int) string {
	return m.treeGuides(index, true)
}

// slotContinues reports whether the level named by slot has another entry
// below index. A slot goes quiet once its level has no further siblings,
// which is what closes a branch off.
func (m *Model) slotContinues(index, slot int) bool {
	for j := index + 1; j < len(m.rows); j++ {
		depth := m.rows[j].depth
		if m.rows[j].migrationHead {
			depth--
		}
		if depth < slot {
			return false
		}
		if depth == slot {
			return true
		}
	}
	return false
}

// selectionBorder draws the cursor's box from eighth blocks: the top rule sits
// at the bottom of the line above and the bottom rule at the top of the line
// below, so the frame hugs the row's text rather than standing a full cell off
// it the way box-drawing lines do.
var selectionBorder = lipgloss.Border{
	Top: "▁", Bottom: "▔", Left: "▏", Right: "▕",
	TopLeft: "▁", TopRight: "▁", BottomLeft: "▔", BottomRight: "▔",
}

// cursorBoxed reports whether the cursor's entry is framed in its box. The box
// costs a row above the entry and one below it, which a short terminal cannot
// spare, so there the entry lifts onto the selection band instead -- the same
// band a row being renamed sits on.
//
// A phone frame never boxes it, at any height: the box is drawn from eighth
// blocks that sit at the cell's edge, and a phone terminal font with any line
// spacing floats them off the row or seams them. The band is one painted row.
func (m *Model) cursorBoxed() bool {
	return !m.short() && !m.phoneKeys()
}

// renderTreeRow paints one entry: a status dot, the name, and what the
// entry is doing set against the row's far edge. The selected entry is
// framed in a box that takes the inset cell and the last column for its sides,
// so the name and status keep their room. The frame is muted while the list
// has the keyboard and turns accent while the entry's pane holds focus, so the
// row says which mode it is in without a badge pushing its status aside.
func (m *Model) renderTreeRow(entry treeRow, selected bool, width, index int, bg string) string {
	if !selected || width < 4 {
		return m.renderTreeRowContent(entry, selected, width, index, bg)
	}
	lines := splitLines(m.renderTreeRowContent(entry, selected, width, index, bg))
	for i, line := range lines {
		lines[i] = ansi.Cut(line, 1, width-1)
	}
	edge := colorDim
	if m.ringed() {
		edge = colorAccent
	}
	return lipgloss.NewStyle().
		Border(selectionBorder).
		BorderForeground(edge).
		BorderBackground(lipgloss.Color(bg)).
		Render(strings.Join(lines, "\n"))
}

func (m *Model) renderTreeRowContent(entry treeRow, selected bool, width, index int, bg string) string {
	pad := spaces(railInset)
	guides := m.treeGuidesAt(index)
	trail := m.treeGuideTrail(index)

	if m.renamingRow(entry) {
		line := pad + guides + m.renameRowInput(entry, width-railGutter-textfmt.Width(guides))
		row := paint(line, width, selectedHex())
		if m.stackedRows() {
			row += "\n" + paint(pad+trail, width, selectedHex())
		}
		return row
	}

	if entry.isArtifact() {
		return m.renderArtifactEntry(entry, selected, width, pad, guides, bg)
	}
	if entry.isHosted() {
		return m.renderHostedEntry(entry, selected, width, pad, guides, trail, bg)
	}
	if entry.isHead() {
		return m.renderHeadEntry(entry, selected, width, index, pad, bg)
	}
	if entry.isGroup {
		return m.renderGroupEntry(entry, selected, width, pad, guides, trail, bg)
	}
	return m.renderSessionEntry(entry, selected, width, pad, guides, trail, bg)
}

// A shell takes a caret rather than an idle dot it would never leave, but
// a pane that has gone still has to say so.
func (m *Model) sessionGlyph(sess store.Session) string {
	if sess.Muted {
		return subtleText(mutedGlyph())
	}
	if sess.Status == status.Starting {
		return statusTint(status.Starting, startupFrames[m.startupPhase%len(startupFrames)])
	}
	resting := sess.Status != status.Dead && sess.Status != status.Errored
	if resting && m.isShell(sess.Tool) {
		return subtleText(shellGlyph)
	}
	st := m.shownStatus(sess)
	return statusTint(st, statusGlyph(st))
}

// namePlaceholder stands in for the name a spawn generated while the agent
// it asked to name itself has not answered, so the row settles on one name
// instead of flashing a throwaway one first.
const namePlaceholder = "…"

// placeholderPromptWidth caps the prompt a waiting row borrows. It is what
// the narrowest rail affords beside a starting row's state, tool and age, so
// the row keeps the shape every other row has instead of pushing a column
// off its own end.
const placeholderPromptWidth = 12

// renameGrace caps the wait for that answer. It spans the whole way there,
// the boot, the directive reaching the agent, and the command it runs, so it
// is generous; past it the session keeps the name it was given.
const renameGrace = time.Minute

// awaitedRename is what a spawn launched with: the name generated for it,
// which it falls back to, and the prompt it was given, which says which task
// the row is while it has no name of its own.
type awaitedRename struct {
	generated string
	prompt    string
}

// awaitingRename drops the record it reads as soon as the wait is over, so
// a session settling on its name needs nothing to sweep the map after it.
func (m *Model) awaitingRename(sess store.Session) bool {
	awaited, ok := m.awaitedRenames[sess.ID]
	if !ok {
		return false
	}
	if sess.Name == awaited.generated && sess.Status != status.Dead &&
		m.drawNow().Sub(sess.CreatedAt) < renameGrace {
		m.noteTurn(sess.CreatedAt.Add(renameGrace))
		return true
	}
	delete(m.awaitedRenames, sess.ID)
	return false
}

// displayName is what every reading of a session prints, so the rail row and
// the columns beside it never disagree about who an agent is.
func (m *Model) displayName(sess store.Session) string {
	if !m.awaitingRename(sess) {
		if sess.MigrationID != "" {
			return "⇄ " + sess.Name
		}
		return sess.Name
	}
	// The stored LaunchPrompt is the decorated one, carrying the rename
	// directive the agent was sent; what the row wants is what was typed.
	if preview := promptPreview(m.awaitedRenames[sess.ID].prompt); preview != "" {
		return preview
	}
	return namePlaceholder
}

// promptPreview flattens a prompt into the one short line a row can wear as
// a name, so five agents spawned in a burst say which is which right away.
// A pasted image reaches the agent as the path it was written to, which
// would name every image-first spawn the same thing, so the pictures drop
// out of the preview and the words stay.
func promptPreview(prompt string) string {
	return textfmt.TruncateWidth(promptPlain(prompt), placeholderPromptWidth, "…")
}

func (m *Model) renderSessionEntry(entry treeRow, selected bool, width int, pad, guides, trail, bg string) string {
	sess := entry.sess
	dot := m.sessionGlyph(sess)
	nameStyle := valueStyle
	if selected {
		nameStyle = selectedNameStyle
	}
	name := m.displayName(sess)
	fullName := name
	arrowTookMeta := false
	head := pad + guides + m.railWorkFold(sess) + dot + " " + nameStyle.Render(name)
	// Where an extension's badge that asks to follow the name goes in, and
	// where the name starts, so a compact row can cut it in place.
	nameEnd := len(head)
	nameStart := nameEnd - len(nameStyle.Render(name))
	if queued := m.queuedMessages[sess.ID]; queued > 0 {
		head += " " + inboxBadge(queued)
	}
	if m.matchedInPane(sess) {
		head += " " + paneHitBadge()
	} else if m.matchedInHistory(sess) {
		hit, _ := m.historyHit(sess)
		head += " " + historyHitBadge(hit)
	}
	// A muted row stays on the rail rather than being filtered out of it:
	// silencing something the operator can no longer see is how a session
	// gets lost, and the mark is also the only prompt that "." un-mutes it.
	// A persistently muted row already reads "muted" as its state, so the drain's
	// own mark would only double the glyph.
	if !sess.Muted && m.isMuted(sess) {
		head += " " + subtleText(mutedGlyph())
	}
	// Beside the mute rather than in place of the status mark, and for the
	// same reason: "waiting" is still true of the session. What the mark adds
	// is that nobody can answer it from here -- which is why it is drawn in
	// the errored tint rather than the subtle one. A mute is a queue
	// decision; this is a fault.
	if m.isDeaf(sess) {
		head += " " + statusTint(status.Errored, deafGlyph())
	}
	// Last of the three, and the only one that is not a complaint: the status
	// beside it is true, and the mark adds only that the pane is all the
	// board has to derive it from.
	if m.isHookless(sess) {
		head += " " + subtleText(hooklessGlyph())
	}
	// Errored tint, like ⊗: not a fault, but the one thing about the row
	// the operator must never forget is true of it.
	if sess.SkipPermissions {
		head += " " + statusTint(status.Errored, skipPermsGlyph())
	}
	if m.isDiedWhileClosed(sess) {
		head += " " + statusTint(status.Errored, diedGlyph())
	}
	head += m.priorityMarker(sess)
	if m.triageNext.session != "" && m.triageNext.session == sess.ID {
		head += " " + accentStyle.Render(triageNextLabel)
	}

	metaText := subtleText
	if selected {
		metaText = mutedText
	}
	// A session names its state in words as well as in its dot; a group,
	// whose row rolls several states together, is left to its dots.
	state := m.displayStatusText(sess, m.displayStatusLabel(sess))
	// Beside the label rather than in place of it: the board does not know
	// what the session is really doing, only that the label has sat over a
	// screen that has not moved for longer than any turn runs.
	marks := ""
	// A dead row waiting in a bulk relaunch says so, and where it is in the
	// queue, rather than reading as one nothing is happening to.
	if queued := m.bulkQueuedLabel(sess.ID); queued != "" {
		marks += " " + queued
	}
	if m.isStale(sess) {
		marks += " " + statusTint(status.Errored, "stale")
	}
	// The board has told this session its processes are holding the
	// machine. Beside the label for the same reason as stale: the status is
	// still true, and this says what else is going on.
	if badge := hogBadge(m.hogBadges[sess.ID]); badge != "" {
		marks += " " + badge
	}
	// The same again for a child stuck behind this session's own question;
	// see heldmail.go.
	if held := m.heldMail[sess.ID]; held.badge != "" {
		marks += " " + statusTint(status.Waiting, held.badge)
	}
	if entry := m.repliesFor(sess); entry != nil && entry.cancel != nil {
		marks += " " + metaText(replyGenerating)
	}
	state += marks
	tool := metaText(" · " + shortToolName(sess.Tool))
	if m.rowMarks() {
		// The tinted mark ahead of the name already says the state, so the
		// word goes and the CLI is written as its letters. See rowdetail.go.
		state = strings.TrimPrefix(marks, " ")
		tool = m.toolLabel(sess.Tool, metaText)
		if state != "" {
			tool = " " + tool
		}
	}
	compact := m.compactRail()
	label := state
	if !compact || sess.Tool != m.commonTool {
		state += tool
	}
	// An archived row is on a clock, and the clock is the one thing about it
	// that is not recoverable by looking. It goes after the age, in the same
	// muted weight: it is a fact about the row, not a warning, right up
	// until it is the last day. Both trail off one styling call rather than
	// two, which is the whole cost of carrying it on every frame.
	now := m.drawNow()
	last := lastActivity(sess)
	idle := now.Sub(last)
	if next := textfmt.AgeChangesAt(idle); next != 0 {
		m.noteTurn(last.Add(next))
	}
	trailing := " · " + textfmt.Age(idle) + " ago"
	if compact {
		trailing = " · " + textfmt.Age(idle)
	}
	if left, turn := archiveTimeLeft(sess, now); left != "" {
		m.noteTurn(turn)
		trailing += " · " + left
	}
	if state == "" {
		trailing = strings.TrimPrefix(trailing, " · ")
	}
	age := metaText(trailing)
	meta := state + age
	// A compact row gives up its CLI, then its state word, before it gives up
	// any of the name: the glyph ahead of the name is tinted with the same
	// state, and a name cut short is a row nobody can find. What is left is
	// the age alone, and the room the word gave back is the name's, so the
	// summary does not move into it.
	glyphOnly := false
	if compact && !m.stackedRows() {
		fits := func(meta string) bool {
			return textfmt.Width(head)+2+textfmt.Width(meta) <= width-railGutter
		}
		if !fits(meta) {
			meta = label + age
			if label == "" {
				meta = metaText(strings.TrimPrefix(trailing, " · "))
			}
		}
		// A long name gives up its middle before the row gives up its state
		// word: on a phone the word is what says waiting from working
		// without colour, and the name keeps both ends, where ticket-style
		// names differ. See compactrow.go.
		if !fits(meta) && label != "" && m.phoneKeys() {
			over := textfmt.Width(head) + 2 + textfmt.Width(meta) - (width - railGutter)
			if cut, ok := middleCutName(name, textfmt.Width(name)-over); ok {
				styled := nameStyle.Render(cut)
				head = head[:nameStart] + styled + head[nameEnd:]
				nameEnd = nameStart + len(styled)
				name = cut
			}
		}
		if !fits(meta) {
			meta = strings.TrimPrefix(marks+" ", " ") + metaText(strings.TrimPrefix(trailing, " · "))
			glyphOnly = true
		}
	}
	// An armed row says what its second tap does, where the eye already is.
	if selected && m.rowArmed(sess.ID) {
		meta = accentStyle.Render(rowTapCue)
		glyphOnly = true
	}
	indent := metaIndent(pad, trail) + spaces(m.railFoldReserve())

	// The badge is the folded reading of the rows underneath; once they are
	// on screen it is the same thing said twice, in less detail. Wherever it
	// goes, it goes outside the state, the tool and the age rather than into
	// them: spliced between the state and the age it pushed "claude · 2h ago"
	// a different distance on every row that had work, and the run a reader
	// finds a row by stopped reading down the list at all.
	//
	// Which side it goes to is the one thing the two densities differ on,
	// because they have their spare cells in different places. A one-line row
	// sets the meta hard against the right edge, so the badge goes left, with
	// the name -- and there it competes with the name, and the name wins. A
	// row whose name already fills the line wears no count rather than a
	// truncated name; the work's fold arrow ahead of the name still says
	// there is work, so all that is lost is the count. The child fold arrow
	// is the exception: it is the only sign a folded fan-out has, so the name
	// gives up the arrow's cells rather than the row losing it.
	//
	// A comfortable row already puts the meta on its own line at a fixed
	// indent, so nothing there was ever out of column and the badge has no
	// reason to leave. It would be worse off if it did: the name line is
	// where the long names are, and on a forty-column rail moving the badge
	// up there cost the row its count for no alignment gained. So it stays on
	// the meta line and follows the age instead of interrupting it.
	//
	// The arrow is the one part of it that never gives way (see childBadge).
	// Where the line has no cells left for it, the name gives up the cells it
	// needs: never more of it than the arrow's own width beyond what the
	// row's edge was already cutting off. A stacked row whose meta line is
	// full moves the arrow up beside the name.
	cutName := func(over int) {
		keep := textfmt.Width(name) - over
		if over <= 0 || keep < 1 {
			return
		}
		cut := textfmt.TruncateWidth(name, keep, "…")
		// A name the phone row cut in the middle is cut there again, from
		// the whole name, so it keeps both ends. See compactrow.go.
		if name != fullName {
			if mid, ok := middleCutName(fullName, keep); ok {
				cut = mid
			}
		}
		styled := nameStyle.Render(cut)
		head = head[:nameStart] + styled + head[nameEnd:]
		nameEnd = nameStart + len(styled)
		name = cut
	}
	// A folded parent must not be the only place in the program where a
	// fan-out is invisible.
	if m.stackedRows() {
		child, short := m.childBadge(sess.ID, width-textfmt.Width(indent)-textfmt.Width(meta))
		if short == 0 {
			meta += child
		} else {
			cutName(textfmt.Width(head) + textfmt.Width(child) - (width - railGutter))
			head += child
		}
	} else {
		// Short, the arrow is drawn anyway. The name gives up the arrow's
		// cells and the meta stays, as on a phone row whose name was already
		// cut to keep its state word, while the name keeps most of itself.
		// Otherwise the meta goes, as it does beside any name too long for
		// the row, and the name is cut only by what the line cannot hold.
		// The cells the meta leaves are the arrow's, not the summary's.
		child, short := m.childBadge(sess.ID, width-railGutter-textfmt.Width(head)-2-textfmt.Width(meta))
		if short > 0 {
			over := textfmt.Width(head) + textfmt.Width(child) - (width - railGutter)
			withMeta := over + 2 + textfmt.Width(meta)
			// A compact row cuts a long name and keeps its age either way
			// (the last pass below), so there the name only has to keep
			// enough to find the row by.
			keep := textfmt.Width(name) - withMeta
			if keep >= minArrowName && (keep*2 >= textfmt.Width(name) || compact && over > 0) {
				cutName(withMeta)
			} else {
				meta = ""
				arrowTookMeta = true
				cutName(over)
			}
		}
		head += child
	}

	if !m.railWorkExpanded(sess.ID) {
		if m.stackedRows() {
			meta += m.workBadge(sess.ID, width-textfmt.Width(indent)-textfmt.Width(meta))
		} else {
			head += m.workBadge(sess.ID, width-railGutter-textfmt.Width(head)-2-textfmt.Width(meta))
		}
	}

	// A tracked session says so on its row, before any extension's badge
	// can take the room.
	if m.stackedRows() {
		meta += trackedBadge(sess, width-textfmt.Width(indent)-textfmt.Width(meta))
	} else {
		head += trackedBadge(sess, width-railGutter-textfmt.Width(head)-2-textfmt.Width(meta))
	}

	// An extension's badges come last, after everything the board says
	// about the row itself, and take only the room that is left. One that
	// asks to follow the name is drawn there instead when that room allows,
	// so it never cuts the name or pushes out the board's own badges.
	if m.stackedRows() {
		after, slot := m.extensionBadges(sess.ID, width-textfmt.Width(head), width-textfmt.Width(indent)-textfmt.Width(meta), false)
		head = head[:nameEnd] + after + head[nameEnd:]
		meta += slot
	} else {
		room := width - railGutter - textfmt.Width(head) - 2 - textfmt.Width(meta)
		after, slot := m.extensionBadges(sess.ID, room, room, true)
		head = head[:nameEnd] + after + head[nameEnd:] + slot
	}

	// The summary takes whatever the name, its marks and the meta leave, and
	// is the first thing to go: the name is still what a row is found by.
	summaryRoom := width - railGutter - textfmt.Width(head) - 2
	if !m.stackedRows() {
		summaryRoom -= textfmt.Width(meta) + 2
	}
	// A compact row's summary needs room to say something: a prompt cut to
	// eight cells is noise beside the name.
	if !glyphOnly && !arrowTookMeta && (!compact || !m.phoneKeys() || summaryRoom >= minCompactSummary) {
		head += m.summaryTag(sess, summaryRoom, metaText)
	}

	if m.stackedRows() {
		return stackedRow(head, indent+meta, width, bg)
	}
	// Whatever still does not fit never comes off the meta, where paint would
	// cut the age mid-word. A name that fits the row on its own keeps it and
	// the age goes; one too long for the row either way is cut, and keeps
	// the age beside it.
	if room := width - railGutter - 2 - textfmt.Width(meta); compact && textfmt.Width(head) > room {
		if textfmt.Width(head) <= width-railGutter {
			meta = ""
		} else {
			head = ansi.Truncate(head, max(room, 1), "…")
		}
	}
	return m.paints().paint(rowColumns(head, meta, width-railGutter), width, bg)
}

// minArrowName is the fewest cells of a name a one-line row keeps beside the
// child fold arrow and the meta. Shorter, the meta goes instead: a name cut
// to a few letters no longer finds the row.
const minArrowName = 8

// minSummary is the fewest cells of a summary worth drawing: any shorter and
// the row wears a word or two that says less than the name beside it.
const minSummary = 12

// summaryTag is what the session is about, set after its name: the title its
// own CLI wrote for the conversation, or the prompt it was opened with until
// it has one. An archived row leads with why it was archived, when its
// archive recorded a reason. Nothing when there is not room for it, or when
// it would only repeat the name.
func (m *Model) summaryTag(sess store.Session, room int, style func(string) string) string {
	if room < minSummary {
		return ""
	}
	text := m.sessionSummary(sess)
	if why := m.archiveReasons[sess.ID]; sess.Archived && why != "" {
		text = strings.TrimSuffix(why+" · "+text, " · ")
	}
	since := m.activitySince
	if activity := m.workingActivities[sess.ID]; m.textScroll != textScrollOff &&
		sess.Status == status.Working && activity.text != "" {
		text, since = activity.text, activity.since
	}
	if text == "" {
		return ""
	}
	if m.scrollsRow(sess.ID) {
		if m.textScroll == textScrollHover && m.activityHoverSince.After(since) {
			since = m.activityHoverSince
		}
		return "  " + style(scrollActivity(text, room-2, time.Since(since)))
	}
	return "  " + style(textfmt.TruncateWidth(text, room-2, "…"))
}

func (m *Model) sessionSummary(sess store.Session) string {
	// A row still waiting on its name already wears the prompt as one.
	if m.awaitingRename(sess) {
		return ""
	}
	text := strings.TrimSpace(m.titles[sess.ID])
	if text == "" {
		if opening := m.openingPrompts(sess); len(opening) > 0 {
			text = promptPlain(opening[0])
		}
	}
	if text == "" || sameWords(text, sess.Name) {
		return ""
	}
	return text
}

// sameWords reports whether two labels say the same thing once case and
// separators are set aside, as "Fix login bug" and fix-login-bug do.
func sameWords(a, b string) bool {
	split := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	x, y := strings.FieldsFunc(strings.ToLower(a), split), strings.FieldsFunc(strings.ToLower(b), split)
	return strings.Join(x, " ") == strings.Join(y, " ")
}

// renderArtifactEntry paints one pull request or ticket under the session
// working on it, in the shape a session row already has: a coloured mark, a
// name, and the state set against the far edge. The rail is narrower than the
// work card, so the repository gives way before the number does -- a
// truncated "example-org/sample-repo…" loses the only part that names the thing.
func (m *Model) renderArtifactEntry(entry treeRow, selected bool, width int, pad, guides, bg string) string {
	art := entry.art
	nameStyle := mutedStyle
	metaText := subtleText
	if selected {
		nameStyle = selectedLabelStyle
		metaText = mutedText
	}
	// The "N more" row says as much about opening it as leaves its count
	// whole: every key that does on a wide rail, the first alone on a narrow
	// one. Below that it keeps the count and lets the edge cut the key.
	if len(art.moreDetails) > 0 {
		for _, detail := range art.moreDetails {
			if textfmt.Width(guides)+2+textfmt.Width(art.label)+2+textfmt.Width(detail) <= width-railGutter {
				shown := *art
				shown.detail = detail
				art = &shown
				break
			}
		}
	}
	room := width - railGutter - textfmt.Width(guides) - 2 - textfmt.Width(art.detail) - 2
	// A compact rail always takes the short form: the repository is the same
	// on most rows under one session, and the number is what a thumb taps.
	label := art.label
	if textfmt.Width(label) > room || m.compactRail() {
		label = art.short
	}
	// The child a rolled-up row came from gives way before the number does:
	// the number names the artifact, and the child is only where it came from.
	detail := art.detail
	if art.from != "" {
		spare := room - textfmt.Width(label) - textfmt.Width(childMark)
		if spare < minChildName && label != art.short {
			label = art.short
			spare = room - textfmt.Width(label) - textfmt.Width(childMark)
		}
		if spare >= minChildName {
			tag := childMark + textfmt.TruncateWidth(art.from, spare, "…")
			detail += tag
			room -= textfmt.Width(tag)
		}
	}
	// Unlike the work card, the link is not gated on width: a narrow rail has
	// already swapped the label for its short form, and the number is still
	// the thing to click.
	head := pad + guides + tinted(art.stateHint).Render(art.glyph) +
		" " + hyperlink(art.url, nameStyle.Render(textfmt.TruncateWidth(label, max(room, 1), "…")))
	return m.paints().paint(rowColumns(head, metaText(detail), width-railGutter), width, bg)
}

// childMark leads the name of the child a rolled-up artifact came from, and
// minChildName is the fewest cells of that name worth drawing at all.
const (
	childMark    = " ↳ "
	minChildName = 4
)

// metaIndent lines a second row line up under the name on the first, past
// the entry's guides and the glyph column ahead of it.
func metaIndent(pad, trail string) string {
	return pad + trail + "  "
}

func stackedRow(head, meta string, width int, bg string) string {
	return paint(head, width, bg) + "\n" + paint(meta, width, bg)
}

func (m *Model) renderGroupEntry(entry treeRow, selected bool, width int, pad, guides, trail, bg string) string {
	marker := "▾"
	if m.groupFolded(entry.group) {
		marker = "▸"
	}
	nameStyle := groupNameStyle
	if selected {
		nameStyle = selectedNameStyle
	}
	name := baseName(entry.group)
	if entry.isRoot() {
		// Nothing nests under root, so the marker is a blank that holds the column.
		marker, name = " ", "root"
		if !selected {
			nameStyle = rootGroupNameStyle
		}
	}
	head := pad + guides + subtleText(marker) + " " + m.groupNumberLabel(entry.group) + nameStyle.Render(name)
	if badge := m.rowPriorityBadge(groupFlashKey(entry.group), m.scale().Clamp(m.priorityGroups[entry.group])); badge != "" {
		head += " " + badge
	}

	// What the group is doing rides on the same line as its name, so a
	// folded group still reports its subtree without being opened. It is
	// written in dots rather than words: the counts state the size too.
	meta := m.groupStatusGlyphs(entry.group)
	if m.compactRail() && m.phoneKeys() {
		// See groupchips.go.
		meta = m.phoneGroupChips(entry.group)
	}
	if meta == "" {
		meta = subtleText("no agents yet")
	}

	if m.stackedRows() {
		return stackedRow(head, metaIndent(pad, trail)+meta, width, bg)
	}
	return m.paints().paint(rowColumns(head, meta, width-railGutter), width, bg)
}

// groupNumberLabel is the outline number printed ahead of a group's name,
// with the trailing space that separates them, or "" when the view is not
// numbering groups.
//
// While a number is still being typed towards a group, the ones it could
// still become are lifted into the key tint, so a half-finished number shows
// what finishing it would reach. Once the digits name a group the tint is
// that group's alone: its children carry the number as a prefix, and lighting
// "1.1" up alongside the "1" the cursor just landed on reads as though both
// were selected.
func (m *Model) groupNumberLabel(path string) string {
	number := m.groupNumber(path)
	if number == "" {
		return ""
	}
	if m.jumpTints(number) {
		return keyStyle.Render(number) + " "
	}
	return subtleText(number) + " "
}

// jumpTints reports whether the number being typed should light this group's
// number up.
func (m *Model) jumpTints(number string) bool {
	if m.jump.buffer == "" {
		return false
	}
	if m.namesGroup(m.jump.buffer) {
		return number == m.jump.buffer
	}
	return strings.HasPrefix(number, m.jump.buffer)
}

// meterKey includes every sample and the selected context so changing sessions
// cannot leave the previous token reading in the dock.
type meterKey struct {
	gen        int
	width      int
	snap       sysstat.Snapshot
	net        netStats
	hasContext bool
	usage      search.TokenUsage
	headroom   string
}

// computerLines is the summary docked at the rail's foot: the selected
// session's context, and one thin meter per machine resource.
func (m *Model) computerLines(width int) []string {
	usage, hasContext := m.selectedTokenUsage()
	key := meterKey{gen: renderGen, width: width, snap: m.snap, net: m.net, hasContext: hasContext, usage: usage, headroom: m.headroomKey()}
	if m.meterMemoOK && m.meterMemoKey == key {
		return m.meterMemo
	}
	out := m.buildComputerLines(width)
	m.meterMemo, m.meterMemoKey, m.meterMemoOK = out, key, true
	return out
}

func (m *Model) buildComputerLines(width int) []string {
	snap := m.snap
	pad := spaces(railInset)
	barWidth := meterWidth(width)

	render := func(label string, percent float64, extra, bar string) string {
		line := pad + labelStyle.Width(5).Render(label) + bar +
			valueStyle.Render(fmt.Sprintf(" %3.0f%%", percent))
		if extra != "" {
			line += subtleStyle.Render(" " + extra)
		}
		return line
	}
	meter := func(label string, percent float64, ok bool, extra string) string {
		if !ok {
			return pad + labelStyle.Width(5).Render(label) + subtleStyle.Render("n/a")
		}
		return render(label, percent, extra, gauge(percent, barWidth, false))
	}

	// The selected session's context window: how many tokens its last turn
	// carried, against the model's window where the CLI reports one.
	var lines []string
	if usage, ok := m.selectedTokenUsage(); ok {
		line := pad + labelStyle.Width(8).Render("context")
		if !usage.Known {
			line += subtleStyle.Render("n/a")
		} else if usage.Capacity > 0 {
			percent := float64(usage.Tokens) / float64(usage.Capacity) * 100
			line += gauge(percent, barWidth, false) + valueStyle.Render(fmt.Sprintf(" %3.0f%%", percent)) + subtleStyle.Render(" "+humanTokens(usage.Tokens)+"/"+humanTokens(usage.Capacity))
		} else {
			line += valueStyle.Render(humanTokens(usage.Tokens)) + subtleStyle.Render(" tokens")
		}
		lines = append(lines, line, "")
	}
	lines = append(lines, pad+subtleStyle.Render("computer"))
	lines = append(lines,
		meter("cpu", snap.CPUPercent, snap.CPUOK, ""),
		meter("mem", snap.MemPercent, snap.MemOK, humanBytes(snap.MemUsed)+"/"+humanBytes(snap.MemTotal)),
	)
	if snap.SwapOK && snap.SwapCeiling > 0 {
		// Percent is used/ceiling: how far swap is from running out, not
		// how full macOS's current, pressure-sized allocation is.
		lines = append(lines, meter("swap", snap.SwapPercent, true,
			humanBytes(snap.SwapUsed)+"/"+humanBytes(snap.SwapCeiling)))
	}
	if snap.DiskOK {
		lines = append(lines, meter("disk", snap.DiskPercent, true,
			humanBytes(snap.DiskFree)+" free"))
	} else {
		lines = append(lines, meter("disk", 0, false, ""))
	}
	if snap.BatteryOK {
		extra := ""
		if snap.BatteryCharging {
			extra = "charging"
		}
		lines = append(lines, render("batt", snap.BatteryPercent, extra,
			gauge(snap.BatteryPercent, barWidth, true)))
	}
	if temps := tempReadings(snap); temps != "" {
		lines = append(lines, pad+labelStyle.Width(5).Render("temp")+temps)
	}
	if m.net.rates {
		lines = append(lines, pad+labelStyle.Width(5).Render("net")+
			valueStyle.Render("↓ "+humanBytes(m.net.down)+"/s")+
			subtleStyle.Render("  ↑ "+humanBytes(m.net.up)+"/s"))
	}

	if sub := m.headroomLines(width); len(sub) > 0 {
		lines = append(append(lines, ""), sub...)
	}
	if routes := m.routeQuotaLines(width); len(routes) > 0 {
		lines = append(append(lines, ""), routes...)
	}

	return append(lines, "")
}

// meterWidth is a meter's bar in a rail width columns wide: what is left
// beside its label and figures, from 4 to 10 cells.
func meterWidth(width int) int {
	return min(max(width-22, 4), 10)
}

func (m *Model) selectedTokenUsage() (search.TokenUsage, bool) {
	if m.mode == modeCleared {
		return search.TokenUsage{}, false
	}
	sess, ok := m.selected()
	if !ok || m.isShell(sess.Tool) {
		return search.TokenUsage{}, false
	}
	c := m.conversation
	if c == nil {
		return search.TokenUsage{}, false
	}
	key := m.conversationIdentity(sess)
	if c.key == key {
		return c.usage, true
	}
	if m.tokens.key == key {
		return m.tokens.usage, true
	}
	return search.TokenUsage{}, true
}

func humanTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// computerBrief folds the summary to one line for a short rail: the machine
// readings and the selected session's context.
func (m *Model) computerBrief(width int) string {
	snap := m.snap
	sep := subtleStyle.Render(" · ")
	reading := func(label string, percent float64, ok bool) string {
		if !ok {
			return labelStyle.Render(label+" ") + subtleStyle.Render("n/a")
		}
		return labelStyle.Render(label+" ") + valueStyle.Render(fmt.Sprintf("%.0f%%", percent))
	}
	line := reading("cpu", snap.CPUPercent, snap.CPUOK) + sep + reading("mem", snap.MemPercent, snap.MemOK)
	if usage, ok := m.selectedTokenUsage(); ok {
		tokens := "n/a"
		if usage.Known {
			tokens = humanTokens(usage.Tokens)
		}
		compact := labelStyle.Render("ctx ") + valueStyle.Render(tokens)
		return spaces(railInset) + textfmt.TruncateWidth(line+sep+compact, width-railInset, "…")
	}
	if disk := reading("disk", snap.DiskPercent, snap.DiskOK); textfmt.Width(line)+textfmt.Width(sep)+textfmt.Width(disk)+railInset <= width {
		line += sep + disk
	}
	return spaces(railInset) + textfmt.TruncateWidth(line, width-railInset, "…")
}

func tempReadings(snap sysstat.Snapshot) string {
	var parts []string
	if snap.CPUTempOK {
		parts = append(parts, valueStyle.Render(fmt.Sprintf("cpu %.0f°C", snap.CPUTemp)))
	}
	if snap.GPUTempOK {
		parts = append(parts, valueStyle.Render(fmt.Sprintf("gpu %.0f°C", snap.GPUTemp)))
	}
	if snap.SoCTempOK {
		parts = append(parts, valueStyle.Render(fmt.Sprintf("soc %.0f°C", snap.SoCTemp)))
	}
	return strings.Join(parts, subtleStyle.Render("  "))
}

// contentLines is the right column: what the cursor is on, then its live
// pane, with the hotkey menu docked at the foot when it is open. width is
// the whole column; our own blocks sit inside its gutters, while the
// captured pane spans it edge to edge.
func (m *Model) contentLines(width, height int) []contentLine {
	gutter := spaces(contentGutter)
	inner := width - 2*contentGutter
	ours := func(lines []string) []contentLine {
		out := make([]contentLine, len(lines))
		for i, line := range lines {
			out[i] = contentLine{text: gutter + line}
		}
		return out
	}

	var bar []contentLine
	if m.quick.active {
		bar = append([]contentLine{{}}, ours(splitLines(m.viewQuickBar(inner, quickBarMaxRows)))...)
		if m.quickHoldsPane() {
			bar[0].text = gutter + m.quickBanner(inner)
			for i := range bar {
				bar[i].bg = m.quickBannerHex()
			}
		}
	}
	// The review pane keeps its own action bar docked at the foot: the keys
	// that act on the ask or the pull request in front of the operator, on
	// screen whether or not the footer is. The snippet menu owns the bottom
	// while it is up, so the bar waits under it rather than naming keys the
	// menu is holding.
	var dock []contentLine
	if m.onReviewsTab() && m.reviewChatID == "" && !m.quick.active {
		// A pane too short for the bar and a body drops the bar rather than
		// the review it is describing.
		if rows := m.reviewActionBar(inner); len(rows) > 0 && height-len(rows) >= 3 {
			dock = ours(rows)
			for i := range dock {
				dock[i].bg = blockHex()
			}
		}
	}
	var body []contentLine
	// The frame's own top rule already seams the header off the body, so the
	// column opens straight into its content: a second hairline one row under
	// the first drew as a thickened line and cost the mirrored pane a row.
	rest := height - len(bar) - len(dock)
	if rest >= 3 {
		if m.mode == modeCleared {
			body = append(body, ours(m.clearedLines(inner, rest))...)
		} else if m.reviewChatID != "" {
			body = ours(m.reviewChatHeader(inner, rest))
			for i := range body {
				body[i].bg = blockHex()
			}
			m.previewBodyOffset = len(body)
			body = append(body, m.previewLines(width, rest-len(body), gutter)...)
		} else if m.reviewPageOpen() {
			body = append(body, ours(m.reviewPageLines(inner, rest))...)
		} else if m.onReviewsTab() {
			body = append(body, ours(m.reviewDetailLines(inner))...)
		} else if group, ok := m.selectedGroup(); ok {
			body = append(body, ours(splitLines(m.viewGroupAgents(group, inner, rest)))...)
		} else {
			if page, ok := m.headPaneLines(width, rest, gutter); ok {
				m.previewBodyOffset = len(body)
				body = append(body, page...)
			} else if sess, ok := m.selected(); !ok {
				body = append(body, ours(splitLines(mutedStyle.Render("Select a session to inspect it.")))...)
			} else {
				header := m.stoppedConversationHeader(inner)
				if label, hint := m.turnFailureNotice(sess); hint != "" {
					header = splitLines(ansi.Wrap(statusTint(status.Errored, label)+": "+hint, max(inner, 1), ""))
				}
				// Over the dialog it is about, where the user deciding
				// whether to answer it is already looking.
				if held := m.heldMail[sess.ID]; held.note != "" {
					header = append(header, splitLines(ansi.Wrap(statusTint(status.Waiting, held.note), max(inner, 1), ""))...)
				}
				header = append(m.recoveryLines(sess, inner), header...)
				header = header[:min(len(header), max(0, rest-2))]
				body = append(body, ours(header)...)
				m.previewBodyOffset = len(body)
				body = append(body, m.previewLines(width, rest-len(header), gutter)...)
			}
		}
	}
	for len(body)+len(bar)+len(dock) < height {
		body = append(body, contentLine{})
	}
	out := append(body[:max(height-len(bar)-len(dock), 0)], dock...)
	return append(out, bar...)
}

// focusRuleTail is the titled run of the focused pane's top edge, drawn over
// the content column of the frame rule the body already spends. It titles the
// ring so the mode names itself where the eye already is, and scrolled back it
// says how far and how to catch up: this row is on every terminal, where the
// notice card is not. corner closes it on the ring's right upright, which is
// only drawn once there is a pane box for the uprights to run down.
func (m *Model) focusRuleTail(width int, corner bool) string {
	focus := keymap.ContextFocus
	edge := 0
	if corner {
		edge = 1
	}
	room := max(0, width-edge)
	label := "focused"
	if m.reviewChatID != "" {
		label = "review chat"
	}
	title := " " + label
	// A review chat's input goes to the review, not the selected row, so only
	// a pane focus names the session it is typing at.
	if sess, ok := m.selected(); m.mode == modeFocus && m.reviewChatID == "" && ok {
		name := textfmt.OneLine(cleanText(m.displayName(sess)))
		if name != "" {
			title += ": " + name
			if textfmt.Width(title)+1 > room {
				// Give a narrow border to the destination before the hints.
				title = " " + name
			}
		}
	}
	title = textfmt.TruncateWidth(title, max(0, room-1), "…")
	addHint := func(hint string) bool {
		if textfmt.Width(title)+textfmt.Width(hint)+4 > room {
			return false
		}
		title += " · " + hint
		return true
	}
	if m.scrolledBack() && m.mode != modeHeadPane {
		catchUp := "type"
		if key := m.fullCap(focus, keymap.PreviewDown); key != "" {
			catchUp = key + " or type"
		}
		back := fmt.Sprintf("%d lines back", m.focusScroll)
		if !addHint(back + " · " + catchUp + " to catch up") {
			addHint(back)
		}
	} else {
		// The walk belongs to the hand-over key, so the hint names that key
		// while a queue is being walked; leaving names the walk itself only
		// with on-leaving set to next. A hand-over left unbound leaves the
		// plain exit named rather than a walk with no key beside it.
		leaveKey := m.fullCap(focus, keymap.Leave)
		walkKey := ""
		if walk := m.fullCap(focus, keymap.HandOver); walk != "" {
			walkKey = walk
		}
		if m.leaveWalks() {
			walkKey = leaveKey
		}
		switch {
		case m.mode == modeFocus && m.advancesOnLeave() && walkKey != "":
			addHint(walkKey + " " + m.leaveAdvanceHint())
		case leaveKey != "":
			addHint(leaveKey + " back")
		}
		// A page scrolls with its own keys, which the footer names.
		if key := m.pairCap(focus, keymap.PreviewUp, keymap.PreviewDown); key != "" && m.mode != modeHeadPane {
			addHint(key + " scroll")
		}
	}
	if title != "" {
		title += " "
	}
	rest := room - textfmt.Width(title)
	rule := annotationStyle.Render(title)
	if rest > 0 {
		rule += focusEdgeStyle.Render(strings.Repeat("─", rest))
	}
	if corner {
		rule += focusEdgeStyle.Render("╮")
	}
	return rule
}

var startupFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const startupRingPoints = 12

func (m *Model) startupLoader(width, height int) []string {
	sess, ok := m.selected()
	if !ok || m.mode == modeFocus || sess.Status != status.Starting || paneBooted(m.preview) {
		return nil
	}
	return ringLoader(width, height, "starting up", m.startupPhase)
}

func ringLoader(width, height int, label string, phase int) []string {
	accent := lipgloss.NewStyle().Foreground(statusColor(status.Starting)).Bold(true)
	glow := lipgloss.NewStyle().Foreground(statusColor(status.Starting))
	phase = phase % startupRingPoints
	dot := func(position int) string {
		switch position {
		case phase:
			return accent.Render("●")
		case (phase + startupRingPoints - 1) % startupRingPoints:
			return glow.Render("•")
		default:
			return subtleStyle.Render("·")
		}
	}

	block := []string{
		centerLine(dot(11)+"   "+dot(0)+"   "+dot(1), width),
		centerLine(dot(10)+"       "+dot(2), width),
		centerLine(dot(9)+"       "+dot(3), width),
		centerLine(dot(8)+"       "+dot(4), width),
		centerLine(dot(7)+"   "+dot(6)+"   "+dot(5), width),
		centerLine(valueStyle.Bold(true).Render(label), width),
	}
	if height <= len(block) {
		return block[:height]
	}
	lines := make([]string, height)
	copy(lines[(height-len(block))/2:], block)
	return lines
}

// previewLines is the captured pane, filling every row under the detail
// separator. The captured rows are marked raw and drawn without the
// column's gutters: painting our backdrop behind an agent's own CLI colors
// would replace the background it drew itself, and insetting its output
// would put a margin around a terminal that has its own.
func (m *Model) previewLines(width, height int, gutter string) []contentLine {
	if m.showsConversation() {
		return m.conversationLines(width, height)
	}
	if m.selectedHeldForWake() {
		return m.wakeHoldLines(width, height)
	}
	var lines []contentLine
	loader := m.startupLoader(width, height)
	prompt := m.lastPromptLines(width, height)
	pane := m.linkedPaneRows(paneExact(m.displayPreview(), height-len(prompt), width, m.paneCaretRow()), width)
	if len(pane) == 0 {
		// No rows painted means nothing to hit-test: a box left over from
		// the previous session would catch clicks on empty space.
		m.pane.box = paneBox{}
		if loader != nil {
			for _, line := range loader {
				lines = append(lines, contentLine{text: previewLine(line, width), raw: true})
			}
			return lines
		}
		return append(lines, contentLine{text: gutter + mutedStyle.Render("(no output yet)")})
	}
	// Record where these rows land so mouse hit-testing reads the same
	// geometry the paint used.
	m.pane.box = paneBox{
		x:      m.paneOriginX(),
		y:      m.listChromeRows() + m.previewBodyOffset,
		width:  width,
		height: len(pane),
		ok:     true,
	}
	m.paneRows.begin()
	for i, line := range pane {
		if i < len(loader) && loader[i] != "" {
			lines = append(lines, contentLine{text: previewLine(loader[i], width), raw: true})
			continue
		}
		lines = append(lines, contentLine{text: m.renderPaneRow(i, line, width), raw: true})
	}
	lines = append(lines, prompt...)
	// Rows past the capture stay raw too: a painted tail under unpainted
	// output would read as a box drawn around the agent's last line.
	for len(lines) < height {
		lines = append(lines, contentLine{raw: true})
	}
	return lines
}

// detailLabelWidth is the column every fact label in the content head is
// padded to, so the values under it line up as one column.
const detailLabelWidth = 7

// trimmedValue is a rail fact value cut to the columns it gets, for readings
// that grow with the fleet rather than with the terminal.
func trimmedValue(value string) func(int) string {
	return func(room int) string { return textfmt.TruncateWidth(value, room, "…") }
}

// fitColumns lays the richest pair of readings that fits: rights are tried
// from richest to plainest, and for each, the lefts in turn. Nothing fitting
// means the plainest left is trimmed to what the column has.
func fitColumns(lefts, rights []string, width int) string {
	for _, right := range rights {
		for _, left := range lefts {
			if textfmt.Width(left)+textfmt.Width(right)+2 <= width {
				return rowColumns(left, right, width)
			}
		}
	}
	// Nothing fits whole, so the plainest left is trimmed to keep the richest
	// reading that still leaves it something readable.
	last := lefts[len(lefts)-1]
	for _, right := range rights {
		if room := width - textfmt.Width(right) - 2; room >= 8 {
			return rowColumns(textfmt.TruncateWidth(last, room, "…"), right, width)
		}
	}
	return rowColumns(textfmt.TruncateWidth(last, max(width, 1), "…"), "", width)
}

// rosterToolColumn is the column a roster's tool names start at, so the
// roster reads as a table rather than as ragged pairs, and rosterNameMin
// the width under which a name column stops being worth reading.
const (
	rosterToolColumn = 14
	rosterNameMin    = 8
)

// viewGroupAgents lists a group's sessions where a session's pane preview
// would sit, so a group reads as a roster: one row per agent, its name, the
// CLI running it, and what it is doing.
func (m *Model) viewGroupAgents(group string, width, height int) string {
	total := m.groupSessionCount(group)
	if total == 0 {
		empty := "(none yet)"
		if key := m.hintKey(keymap.ContextList, keymap.NewSession); key != "" {
			empty = "(none yet — press " + key + " to start one)"
		}
		return subtleStyle.Render("agents") + "\n" + mutedStyle.Render(empty)
	}

	type rosterRow struct{ name, tool, state string }
	var rows []rosterRow
	overflow := ""
	shown := 0
	for _, sess := range m.listedAgents() {
		if !inGroupSubtree(sess.Group, group) {
			continue
		}
		if shown >= height-2 && total > shown+1 {
			overflow = subtleStyle.Render(fmt.Sprintf("… %d more", total-shown))
			break
		}
		rows = append(rows, rosterRow{
			name:  m.displayStatusText(sess, m.displayStatusGlyph(sess)) + " " + valueStyle.Render(m.displayName(sess)),
			tool:  subtleText(shortToolName(sess.Tool)),
			state: m.displayStatusText(sess, m.displayStatusLabel(sess)) + subtleText(" · "+relSince(lastActivity(sess))),
		})
		shown++
	}

	// The name column is as wide as the longest name allows, bounded by what
	// the tool and state columns need, so tools land on one column and the
	// states share a right edge. A column too narrow for all three gives up
	// the tool first and the state second: a roster of names still answers
	// "who is in this group".
	nameWidth, toolWidth, stateWidth := rosterToolColumn, 0, 0
	for _, row := range rows {
		if w := textfmt.Width(row.name) + 2; w > nameWidth {
			nameWidth = w
		}
		if w := textfmt.Width(row.tool); w > toolWidth {
			toolWidth = w
		}
		if w := textfmt.Width(row.state); w > stateWidth {
			stateWidth = w
		}
	}
	showTool, showState := true, true
	if width-toolWidth-stateWidth-3 < rosterNameMin {
		showTool, toolWidth = false, 0
	}
	if width-stateWidth-2 < rosterNameMin {
		showState, stateWidth = false, 0
	}
	if room := width - toolWidth - stateWidth - 3; nameWidth > room {
		nameWidth = max(room, rosterNameMin)
	}

	head := padRight(subtleStyle.Render("agent"), nameWidth)
	if showTool {
		head += subtleStyle.Render("tool")
	}
	activity := ""
	if showState {
		activity = subtleStyle.Render("last activity")
	}
	lines := []string{rowColumns(head, activity, width)}
	for _, row := range rows {
		// A name trimmed to the column exactly would touch the tool beside
		// it, so the trim leaves the column's last cell as the gap.
		line := padRight(textfmt.TruncateWidth(row.name, max(nameWidth-1, 1), "…"), nameWidth)
		if showTool {
			line += row.tool
		}
		state := row.state
		if !showState {
			state = ""
		}
		lines = append(lines, rowColumns(line, state, width))
	}
	if overflow != "" {
		lines = append(lines, overflow)
	}
	return strings.Join(lines, "\n")
}

// lastActivity is when a session last changed state: the agent answering,
// finishing, erroring, or the moment a prompt set it working. It is what
// "how long since anything happened here" means to someone scanning the
// rail, where uptime says nothing about whether an agent is stuck.
func lastActivity(sess store.Session) time.Time {
	if sess.LastStatusAt.IsZero() {
		return sess.CreatedAt
	}
	return sess.LastStatusAt
}

// quickHoldsPane reports whether the hotkey menu is docked over a focused
// session, where it takes the keys the pane would otherwise get.
func (m *Model) quickHoldsPane() bool {
	return m.quick.active && m.mode == modeFocus
}

// quickBanner heads the focused dock on its band, on the row that otherwise
// only spaces it off the pane: what has the keyboard, and the key that gives
// it back. The band is the send menu's red or the launch menu's green, so the
// two are one glance apart. The pane keeps its colours; the band alone says so.
func (m *Model) quickBanner(width int) string {
	title := "HOTKEY MENU OPEN"
	if m.quick.launch {
		title = "LAUNCH SNIPPETS"
	}
	if note := " · esc to close"; textfmt.Width(title+note) <= width {
		title += note
	}
	return quickBandInk(true)(title)
}

// quickBandInk is the text style on a banner band: the theme's background
// colour, since the accent and muted inks the list dock uses wash out on a
// saturated fill.
func quickBandInk(bold bool) func(...string) string {
	return lipgloss.NewStyle().Bold(bold).Foreground(lipgloss.Color(current.Bg)).Render
}

// quickMenuInks are the styles the menu's keys, labels and notes render in:
// the band's own ink when the dock sits on a band, the list's otherwise. The
// launch menu takes the success green wherever it is docked, so the two menus
// are told apart by colour on the list as well as over a pane.
func (m *Model) quickMenuInks() (key, label, note func(...string) string) {
	if m.quickHoldsPane() {
		return quickBandInk(true), quickBandInk(false), quickBandInk(false)
	}
	if m.quick.launch {
		return launchKeyStyle.Render, launchTextStyle.Render, launchTextStyle.Render
	}
	return keyStyle.Render, mutedStyle.Render, subtleStyle.Render
}

// viewQuickBar is the docked hotkey menu: the session a key would answer,
// then every snippet under the key that sends it from here. Over a focused
// session the target is the pane on screen, so the dock leaves it unnamed.
func (m *Model) viewQuickBar(width, maxRows int) string {
	label := func(text string) string { return labelStyle.Render(padRight(text, detailLabelWidth)) }
	target := rowColumns(label("target")+mutedStyle.Render("no selection"), "", width)
	entry, ok := m.selectedRow()
	if ok && entry.isGroup {
		target = rowColumns(label("target")+mutedStyle.Render("a group: select a session to send to"), "", width)
	} else if ok {
		sess := entry.sess
		state := m.displayStatusText(sess, m.displayStatusGlyph(sess)+" "+m.displayStatusLabel(sess))
		target = fitColumns(
			[]string{label("send") + lipgloss.NewStyle().Foreground(colorBright).Bold(true).Render(m.displayName(sess))},
			[]string{state + " " + chipStyle.Render(shortToolName(sess.Tool)), state, ""}, width)
	}
	limit := max(1, min(maxRows, quickBarMaxRows))
	if m.mode == modeFocus {
		limit = min(limit, max(1, m.listBodyHeight()-6))
	}
	var extras []string
	// One suggestion line: the card worked out from pull request state when
	// there is one, since it is about what just happened, else Auto Suggest's.
	suggestion := ""
	if step, ok := m.nextStepCard(); ok {
		suggestion = m.nextStepLine(step)
	} else if picked := m.selectedAutoSuggestion(); picked != "" {
		suggestion = "ctrl+y insert · " + picked
	}
	if !m.quick.launch && suggestion != "" && limit > 1 {
		_, _, note := m.quickMenuInks()
		extras = append(extras, note(truncateTail(suggestion, width)))
	}
	if replies := m.quickReplyLines(width, limit); len(replies) > 0 {
		extras = append(replies, extras...)
	}
	extras = extras[:min(len(extras), limit)]
	var lines []string
	if rows := limit - len(extras); rows > 0 {
		lines = m.quickMenuLines(width, rows)
	}
	lines = append(lines, extras...)
	if m.quickHoldsPane() {
		return strings.Join(lines, "\n")
	}
	if m.quick.launch {
		target = rowColumns(label("launch")+mutedStyle.Render("new session · "+m.defaultTool()), "", width)
	}
	return target + "\n" + strings.Join(lines, "\n")
}

func (m *Model) quickReplyLines(width, limit int) []string {
	entry := m.replyMenuEntry()
	if entry == nil {
		return nil
	}
	keyInk, _, note := m.quickMenuInks()
	if entry.cancel != nil {
		return []string{note(textfmt.TruncateWidth(replyGenerating, width, "…"))}
	}
	keys := m.replyKeys()
	if entry.options[0] == "" || keys[0] == "" {
		return nil
	}
	line := func(i, width int) string {
		key := keymap.Display(keys[i])
		return keyInk(key) + " " + note(textfmt.TruncateWidth(entry.options[i], max(1, width-textfmt.Width(key)-1), "…"))
	}
	if limit >= 3 {
		return []string{line(0, width), line(1, width)}
	}
	const gap = "   "
	oneRow := line(0, width) + gap + line(1, width)
	if textfmt.Width(oneRow) <= width {
		return []string{oneRow}
	}
	leftWidth := (width - len(gap)) / 2
	return []string{padRight(line(0, leftWidth), leftWidth) + gap + line(1, width-len(gap)-leftWidth)}
}

// quickMenuLines lays the snippets out as the menu's body: each key beside
// its preview, packed across the width and wrapped onto at most limit lines.
// The dock's height is measured from what this returns, so the cap is what
// keeps a long snippets file from pushing the live pane off the screen; the
// last line says how many did not fit, and the key map lists them all.
func (m *Model) quickMenuLines(width, limit int) []string {
	keyInk, labelInk, noteInk := m.quickMenuInks()
	set, loadErr, path := m.snips, m.snipErr, snippets.Path(m.configDir())
	if m.quick.launch {
		set, loadErr, path = m.launchSnips, m.launchSnipErr, snippets.LaunchPath(m.configDir())
	}
	if loadErr != "" {
		errInk := errStyle.Render
		if m.quickHoldsPane() {
			errInk = keyInk
		}
		return []string{errInk(truncateTail(filepath.Base(path)+" could not be read: "+loadErr, width))}
	}
	if len(set.Snippets) == 0 {
		return []string{labelInk(truncateTail("no snippets yet: add them to "+path, width))}
	}
	type cell struct {
		text  string
		width int
	}
	const gap = 3
	var lines [][]cell
	var line []cell
	used := 0
	for _, snip := range set.Snippets {
		key, title := snip.Key, snip.Preview
		if title == "" {
			title = snip.Title()
		}
		title = strings.Join(strings.Fields(title), " ")
		title = textfmt.TruncateWidth(title, max(1, width-textfmt.Width(key)-1), "…")
		c := cell{keyInk(key) + " " + labelInk(title), textfmt.Width(key) + 1 + textfmt.Width(title)}
		if len(line) > 0 && used+gap+c.width > width {
			lines, line, used = append(lines, line), nil, 0
		}
		if len(line) > 0 {
			used += gap
		}
		line, used = append(line, c), used+c.width
	}
	lines = append(lines, line)
	lineWidth := func(cells []cell) int {
		w := 0
		for i, c := range cells {
			if i > 0 {
				w += gap
			}
			w += c.width
		}
		return w
	}
	shown := lines
	var more string
	if len(lines) > limit {
		shown = lines[:limit]
		last := shown[limit-1]
		hidden := 0
		for _, l := range lines[limit:] {
			hidden += len(l)
		}
		// The note takes the last line's tail, and the cells it displaces
		// are counted in it.
		for {
			more = "+" + strconv.Itoa(hidden) + " more in the key map"
			if len(last) == 0 || lineWidth(last)+gap+textfmt.Width(more) <= width {
				break
			}
			last, hidden = last[:len(last)-1], hidden+1
		}
		shown[limit-1] = last
	}
	sep := strings.Repeat(" ", gap)
	out := make([]string, len(shown))
	for i, l := range shown {
		parts := make([]string, len(l))
		for j, c := range l {
			parts[j] = c.text
		}
		out[i] = strings.Join(parts, sep)
	}
	if more != "" {
		if out[limit-1] != "" {
			out[limit-1] += sep
		}
		out[limit-1] += noteInk(truncateTail(more, width))
	}
	return out
}

// archiveTimeLeft is how long an archived row has before the retention sweep
// deletes it, empty for a row that is not on that clock. Rounded up and
// coarse on purpose: the number is there to say whether a session is about
// to go, and "6d" answers that as well as an exact duration would. turn is
// when the text as of now first reads differently, zero once it never will.
func archiveTimeLeft(sess store.Session, now time.Time) (text string, turn time.Time) {
	if !sess.Archived || sess.ArchivedAt.IsZero() {
		return "", time.Time{}
	}
	due := sess.ArchivedAt.Add(archiveRetention)
	left := due.Sub(now)
	text = archiveLeftText(left)
	if left <= 0 {
		return text, time.Time{}
	}
	// The count is rounded up, so it holds until left falls through the
	// whole unit below it, and the last minute holds until the sweep is due.
	var below time.Duration
	switch {
	case left < time.Minute:
	case left < time.Hour:
		below = left/time.Minute*time.Minute - 1
	case left < 24*time.Hour:
		below = left/time.Hour*time.Hour - 1
	default:
		below = time.Duration(int(left.Hours()/24))*24*time.Hour - 1
	}
	// The day count is a float, and a large one can turn before the whole
	// day it should; what it prints is the authority.
	if archiveLeftText(below+1) != text {
		below = left - time.Duration(sort.Search(int(left-below), func(i int) bool {
			return archiveLeftText(left-time.Duration(i)) != text
		}))
	}
	return text, due.Add(-below)
}

func archiveLeftText(left time.Duration) string {
	// Concatenation rather than Sprintf: this runs for every archived row on
	// every frame the archived view paints, and the format verb is a single
	// integer either way.
	switch {
	case left <= 0:
		return "due to go"
	case left < time.Hour:
		return strconv.Itoa(int(left.Minutes())+1) + "m left"
	case left < 24*time.Hour:
		return strconv.Itoa(int(left.Hours())+1) + "h left"
	default:
		return strconv.Itoa(int(left.Hours()/24)+1) + "d left"
	}
}
