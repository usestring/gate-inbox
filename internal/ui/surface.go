// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// The list view sits on the terminal's own background, with the sessions
// rail filling its pane flush — header rule to footer rule, window edge to
// seam — and the selected entry lifted once more. Except in OLED mode,
// the backdrop is never painted, so the window padding around the cell
// grid carries the same color as the unpainted cells and the frame meets the window without
// a ring of a different tone. What makes the two agree depends on the
// backdrop mode: inheriting, the tones below are mixed from the terminal's
// own background, so they land a step above whatever it already draws;
// syncing, the terminal is repainted to the theme's backdrop instead.

// backdropHex is the backdrop's fill: none. paint treats it as "pad, but
// leave the terminal's background alone".
func backdropHex() string { return "" }

// panelHex lifts the rail off the backdrop except in OLED mode.
func panelHex() string {
	if current.Name == "oled" {
		return current.Bg
	}
	return themeTone("panel", backdropBase(), current.Surface, 0.55)
}

// blockHex groups content sections with a quieter fill, except in OLED mode.
func blockHex() string {
	if current.Name == "oled" {
		return current.Bg
	}
	return themeTone("block", backdropBase(), current.Surface, 0.35)
}

// quickBannerHex is the band heading the hotkey menu docked in a focused
// session. The send menu holds the keys back from the agent's prompt above
// it and takes the error red; the launch menu starts a session instead and
// takes the success green. Which of the two has the keyboard is what the band
// exists to say, so the two never share a colour.
func (m *Model) quickBannerHex() string {
	if m.quick.launch {
		return current.Success
	}
	return current.Errored
}

// selectedHex is the band under a row being renamed.
func selectedHex() string { return current.Surface }

// ruleHex is the hairline tone: lifted just far enough off the backdrop to
// draw a seam without becoming a border.
func ruleHex() string { return themeTone("rule", backdropBase(), current.Text, 0.22) }

// hrule is a horizontal seam across a painted row.
func hrule(width int) string {
	if width < 1 {
		return ""
	}
	if out, ok := hruleCache[width]; ok {
		return out
	}
	out := lipgloss.NewStyle().Foreground(lipgloss.Color(ruleHex())).Render(strings.Repeat("─", width))
	hruleCache[width] = out
	return out
}

// railTopRow opens the body half a cell under the wordmark, the mirror of
// the row that closes it. It drew a third of a cell in sextants until those
// came back as a band of replacement glyphs on the phone and on iPad; the
// frame is held to widely drawn glyphs by TestFrameStaysInWidelyDrawnGlyphs.
func (m *Model) railTopRow(paneWidth, width int) string {
	return m.boundedRuleRow(paneWidth, width, "▀")
}

// topRule opens the body. In focus mode it doubles as the top edge of the
// focused pane's ring — the mirror of focusBottomRule, which already closes
// the ring along the frame's bottom rule. The ring used to open on a row of
// its own directly under this one, which drew as two hairlines a cell apart
// and spent a line of the mirrored agent's terminal on saying twice what one
// row says. paneWidth is the rail's run, counted in from the rail's edge of
// the frame: the right edge by default, the left with the sidebar there.
func (m *Model) topRule(paneWidth, width int) string {
	if !m.ringed() {
		row := m.railTopRow(paneWidth, width)
		if width > 2 && (m.mode == modeList || m.mode == modeCleared) {
			if hint := m.remoteWaitingHint(); hint != "" {
				row = spliceAtColumn(row, " "+textfmt.TruncateWidth(hint, width-2, "…")+" ", 0)
			}
		}
		return row
	}
	key := m.focusRuleKey(paneWidth, width)
	if m.ruleMemo.ok && m.ruleMemo.key == key {
		return m.ruleMemo.out
	}
	out := m.ringedTopRule(paneWidth, width)
	m.ruleMemo = ruleMemo{ok: true, key: key, out: out}
	return out
}

// ruleMemo holds the ringed top rule across paints. A working agent's pane
// repaints the frame on every capture, and each paint spelled the title's key
// caps out of the key map and re-rendered the rail's run under it, for a row
// that changes only when the session, the scroll, the bindings, the layout or
// the theme does.
type ruleMemo struct {
	ok  bool
	key ruleKey
	out string
}

// ruleKey is everything ringedTopRule and focusRuleTail read; an input added
// to either belongs here too. gen stands in for the theme: applyTheme rebuilds
// the backdrop colour, the edge styles and the panel tone together, and moves
// renderGen when it does.
type ruleKey struct {
	paneWidth, width int
	mode             mode
	sidebar          string
	boxOK            bool
	gen              int
	reviewChatID     string
	name             string
	focusScroll      int
	keys             *keymap.Map
	goos             string
	triage           bool
	leaveMode        string
}

func (m *Model) focusRuleKey(paneWidth, width int) ruleKey {
	key := ruleKey{paneWidth: paneWidth, width: width, mode: m.mode, sidebar: m.sidebar,
		boxOK: m.pane.box.ok, gen: renderGen, reviewChatID: m.reviewChatID,
		focusScroll: m.focusScroll, keys: m.km(), goos: keymap.DisplayOS(),
		triage: m.triage, leaveMode: m.leaveMode}
	// The name is the session's as the title prints it, which a rename's
	// grace period moves with nothing else changing.
	if sess, ok := m.selected(); ok && m.mode == modeFocus && m.reviewChatID == "" {
		key.name = m.displayName(sess)
	}
	return key
}

func (m *Model) ringedTopRule(paneWidth, width int) string {
	if paneWidth >= width {
		// One pane: the mirrored terminal is the whole width, with no rail
		// to cap and no uprights for the rule to corner into.
		return paint(m.focusRuleTail(width, false), width, backdropHex())
	}
	tail := width - paneWidth - 1
	if tail < 2 || paneWidth < 2 {
		return m.railTopRow(paneWidth, width)
	}
	// The uprights are only drawn once there is a pane box to run down, so
	// without one the rule keeps the frame's own corner rather than opening
	// a ring nothing closes.
	if m.railOnLeft() {
		// Mirrored: the rail's run comes first, counted in from the left
		// edge, and the titled tail closes on the ring's right corner.
		corner := lipgloss.NewStyle().Foreground(colorBackdrop).Render("▜")
		if m.pane.box.ok {
			corner = focusEdgeStyle.Render("╭")
		}
		first := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render("▄"), 1)
		interior := lipgloss.NewStyle().Foreground(colorBackdrop).Render(strings.Repeat("▀", paneWidth-1))
		return first + paint(interior, paneWidth-1, panelHex()) + paint(corner, 1, panelHex()) +
			paint(m.focusRuleTail(tail, m.pane.box.ok), tail, backdropHex())
	}
	head := paint(m.focusRuleTail(tail, false), tail, backdropHex())
	corner := lipgloss.NewStyle().Foreground(colorBackdrop).Render("▛")
	if m.pane.box.ok {
		head = focusEdgeStyle.Render("╭") + paint(m.focusRuleTail(tail-1, false), tail-1, backdropHex())
		corner = focusEdgeStyle.Render("╮")
	}
	interior := lipgloss.NewStyle().Foreground(colorBackdrop).Render(strings.Repeat("▀", paneWidth-1))
	last := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render("▄"), 1)
	return head + paint(corner, 1, panelHex()) + paint(interior, paneWidth-1, panelHex()) + last
}

// boundedRuleRow draws one of the rows that bound the body — edge "▀" opens
// it, edge "▄" closes it. Across the content it draws the thin rule, and over
// the pane — the rail, on the right — it draws half blocks in the pane's own
// tone, the fill bleeding half a cell past its box, whose edge meets the
// rule's center line at the same height.
// The run's interior is drawn inverted — the cell background carries the
// pane tone and the glyph paints the backdrop half in the theme's backdrop
// color — but both end cells are not. The terminal extends a row's edge
// cell background into the window margin at full cell height, so an
// inverted last cell smears pane tone past the pane's corner; drawing it
// as a foreground half block keeps the margin on the terminal's own
// background. The first cell sits over the bleed column, whose fill is only
// half a cell wide, so it takes a quadrant instead of a half block and the
// pane tone stops at the corner instead of jutting past it.
func (m *Model) boundedRuleRow(paneWidth, width int, edge string) string {
	if paneWidth < 2 || paneWidth >= width {
		return paint(hrule(width), width, backdropHex())
	}
	if m.railOnLeft() {
		// Mirrored: the foreground end cell sits at the left window edge
		// and the quadrant over the bleed column at the run's right end.
		facing, corner := "▄", "▜"
		if edge == "▄" {
			facing, corner = "▀", "▟"
		}
		first := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render(facing), 1)
		interior := lipgloss.NewStyle().Foreground(colorBackdrop).
			Render(strings.Repeat(edge, paneWidth-1))
		last := lipgloss.NewStyle().Foreground(colorBackdrop).Render(corner)
		return first + paint(interior, paneWidth-1, panelHex()) + paint(last, 1, panelHex()) +
			paint(hrule(width-paneWidth-1), width-paneWidth-1, backdropHex())
	}
	facing, corner := "▄", "▛"
	if edge == "▄" {
		facing, corner = "▀", "▙"
	}
	first := lipgloss.NewStyle().Foreground(colorBackdrop).Render(corner)
	interior := lipgloss.NewStyle().Foreground(colorBackdrop).
		Render(strings.Repeat(edge, paneWidth-1))
	last := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render(facing), 1)
	return paint(hrule(width-paneWidth-1), width-paneWidth-1, backdropHex()) +
		paint(first, 1, panelHex()) + paint(interior, paneWidth-1, panelHex()) + last
}

// paneEdgeCell is one row of the one-panel frame's left column: a space
// painted in the row's tone. railEdgeCell's foreground block is right for a
// last column, whose window margin should keep the terminal's background,
// but on the left of a phone's single panel it drew a full-height bar
// wherever the terminal renders a foreground colour unlike the same
// background -- Termius and iTerm both adjust foregrounds for contrast. A
// painted space reads as the panel's own first cell in every terminal.
func paneEdgeCell(fill string) string {
	key := "pad:" + fill
	if out, ok := edgeCellCache[key]; ok {
		return out
	}
	out := paint(" ", 1, fill)
	edgeCellCache[key] = out
	return out
}

// railEdgeCell is one row of the pane's last column, drawn as a foreground
// block in the row's own tone rather than as cell background. The window
// margin beside it inherits the cell's background — the terminal's own —
// so the pane's right edge lands exactly on the cell grid.
func railEdgeCell(fill string) string {
	if out, ok := edgeCellCache[fill]; ok {
		return out
	}
	out := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(fill)).Render("█"), 1)
	edgeCellCache[fill] = out
	return out
}

// vruleColumn is the seam between two painted columns. It doubles as the
// resize grip, taking the accent while the divider is being moved.
func (m *Model) vruleColumn(height int) []string {
	lines := make([]string, height)
	for i := range lines {
		lines[i] = m.seamCell(false)
	}
	return lines
}

// bleedColumn finishes a pane's inner edge: a half block in the pane's
// tone on the backdrop, extending the fill half a cell past the seam. In
// focus mode it carries the ring's upright on the rail's side: the right
// one with the rail on the right, the left one with it on the left.
func (m *Model) bleedColumn(height int) []string {
	half, ringCorner := "▌", "╮"
	if m.railOnLeft() {
		half, ringCorner = "▐", "╭"
	}
	cell := paint(lipgloss.NewStyle().Foreground(colorBackdrop).Render(half), 1, panelHex())
	lines := make([]string, height)
	for i := range lines {
		lines[i] = cell
	}
	// Keep the edge joined to the footer even before a full capture arrives.
	if m.ringed() && m.pane.box.ok {
		edge := paint(focusEdgeStyle.Render("│"), 1, panelHex())
		corner := paint(focusEdgeStyle.Render(ringCorner), 1, panelHex())
		top := m.pane.box.y - m.listChromeRows()
		if top-1 >= 0 && top-1 < len(lines) {
			lines[top-1] = corner
		}
		for row := max(0, top); row < len(lines); row++ {
			lines[row] = edge
		}
	}
	return lines
}

// focusLeftColumn is the frame's first column: bare backdrop, and in focus
// mode the ring's left upright.
func (m *Model) focusLeftColumn(height int) []string {
	return m.focusOuterColumn(height, "╭")
}

// focusRightColumn is the frame's last column with the rail on the left:
// bare backdrop, and in focus mode the ring's right upright.
func (m *Model) focusRightColumn(height int) []string {
	return m.focusOuterColumn(height, "╮")
}

// focusOuterColumn is the content's outer column, the one on the frame's
// edge rather than the seam's side, topped by corner in focus mode.
func (m *Model) focusOuterColumn(height int, corner string) []string {
	lines := paintRows(nil, nil, 1, height, backdropHex())
	if !m.ringed() || !m.pane.box.ok {
		return lines
	}
	top := m.pane.box.y - m.listChromeRows()
	upright := plain(focusEdgeStyle.Render("│"), 1)
	for row := max(0, top-1); row < height; row++ {
		lines[row] = upright
		if row == top-1 {
			lines[row] = plain(focusEdgeStyle.Render(corner), 1)
		}
	}
	return lines
}

// focusBottomRule closes the focused pane's hairline along the frame rule
// under the body: the corner cell is the bleed column the right upright runs
// down, so the two meet exactly.
func (m *Model) focusBottomRule(paneWidth, width int) string {
	tail := width - paneWidth - 1
	if tail < 2 || paneWidth < 2 {
		return m.boundedRuleRow(paneWidth, width, "▄")
	}
	if m.railOnLeft() {
		first := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render("▀"), 1)
		interior := lipgloss.NewStyle().Foreground(colorBackdrop).Render(strings.Repeat("▄", paneWidth-1))
		corner := focusEdgeStyle.Render("╰")
		return first + paint(interior, paneWidth-1, panelHex()) + paint(corner, 1, panelHex()) +
			paint(focusEdgeStyle.Render(strings.Repeat("─", tail-1)+"╯"), tail, backdropHex())
	}
	corner := focusEdgeStyle.Render("╯")
	interior := lipgloss.NewStyle().Foreground(colorBackdrop).Render(strings.Repeat("▄", paneWidth-1))
	last := plain(lipgloss.NewStyle().Foreground(lipgloss.Color(panelHex())).Render("▀"), 1)
	return paint(focusEdgeStyle.Render("╰"+strings.Repeat("─", tail-1)), tail, backdropHex()) +
		paint(corner, 1, panelHex()) + paint(interior, paneWidth-1, panelHex()) + last
}

// seamCell is one row of the vertical seam. The column is the pane's own
// fill, so only the pane's rules cross it: a content rule carried across
// reads as the content's separator running into the sessions list.
func (m *Model) seamCell(railRule bool) string {
	// While the divider is being moved the seam becomes the grip.
	if m.split.dragging || m.split.resizeMode {
		color := colorAccent
		if m.split.dragging {
			color = colorAccent2
		}
		return paint(lipgloss.NewStyle().Foreground(color).Render("║"), 1, panelHex())
	}
	if railRule {
		return paint(hrule(1), 1, panelHex())
	}
	return paint("", 1, panelHex())
}

// paint pads a possibly-styled line to an exact width and fills every cell
// with bg. Inner SGR resets emitted by per-segment renders would drop the
// fill partway across, so each reset re-applies it. A fastStyle-cached
// style's suffix is whatever its underlying lipgloss style rendered with a
// probe string, and a foreground-only style renders the bare "\x1b[m" form
// rather than the explicit "\x1b[0m" one -- both mean the same full reset to
// a terminal, so both have to be caught here, or the fill drops right after
// the last fastStyle segment in the row (visible as a stray box around a
// lone label like "session" or "computer", the rest of the row unfilled).
// A captured pane drops back to the default background with "\x1b[49m"
// rather than a reset -- tmux writes each attribute change on its own -- so
// that takes the fill back too, or every unstyled run of agent output shows
// the terminal's colour through the frame.
func paint(s string, width int, bg string) string {
	if bg == "" {
		return plain(s, width)
	}
	fill := bgSeq(bg)
	// A row with no reset in it has nothing to re-fill, and most do not.
	// ReplaceAll would still build the replacement and walk the row.
	if strings.Contains(s, ansiReset) || strings.Contains(s, ansiResetShort) {
		refill := refillSeq(bg)
		s = strings.ReplaceAll(s, ansiReset, refill)
		s = strings.ReplaceAll(s, ansiResetShort, refill)
	}
	if strings.Contains(s, ansiDefaultBg) {
		s = strings.ReplaceAll(s, ansiDefaultBg, fill)
	}
	pad := 0
	if w := textfmt.Width(s); w > width {
		s = textfmt.TruncateWidth(s, width, "…")
	} else {
		pad = width - w
	}
	return fill + s + spaces(pad) + ansiReset
}

// plain pads a line to width without filling it, leaving the terminal's own
// background showing through. Captured agent output is drawn this way so a
// session's CLI looks exactly as it does inside the session.
func plain(s string, width int) string {
	pad := 0
	if w := textfmt.Width(s); w > width {
		s = textfmt.TruncateWidth(s, width, "")
	} else {
		pad = width - w
	}
	return ansiReset + s + spaces(pad) + ansiReset
}

// ansiReset is the sequence a per-segment render closes itself with.
const ansiReset = "\x1b[0m"

// ansiResetShort is the bare-parameter form of the same full reset. A
// fastStyle setting only a foreground renders its suffix this way (lipgloss
// omits the redundant "0"), so paint must catch it too, not just ansiReset.
const ansiResetShort = "\x1b[m"

// ansiDefaultBg returns the background alone to the terminal's default.
const ansiDefaultBg = "\x1b[49m"

// spacesRun is the padding every painted row ends in, cut from one string
// rather than built. A row is padded to the column width on every frame, and
// strings.Repeat allocates a fresh run each time for a value that is always
// the same spaces.
const spacesRun = "                                                                " +
	"                                                                " +
	"                                                                " +
	"                                                                "

// spaces is n spaces. Beyond the shared run -- a column wider than 256 cells
// -- it falls back to building them.
func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= len(spacesRun) {
		return spacesRun[:n]
	}
	return strings.Repeat(" ", n)
}

// contentLine is one row of the content column: ours to paint, a seam that
// spans the column edge to edge, or captured output that must keep the
// terminal's own backdrop. Rail rows also carry the tone their fill uses,
// so the edge column beside them can match the selected entry's band. bg
// overrides the column's fill for a row that must stand off it. link is the
// URL a click on a rail row opens, set on the lines of a pull request or
// ticket entry.
type contentLine struct {
	text      string
	raw       bool
	rule      bool
	tone      string
	bg        string
	link      string
	copyID    string
	sessionID string
	reviewKey string
	// fold names the rail panel a click on this row folds: see railfold.go.
	fold string
	// cost marks the details panel's cost rows, which a click opens or
	// closes: see sessioncost.go.
	cost bool
	// quota is the route quota row a hover or click over this row opens the
	// graph of: see quotagraph.go.
	quota string
	// choice is the 1-based dialog choice a tap on this row of the ask card
	// arms and answers: see askcard.go.
	choice int
	// replies are the phone reply bar's tap targets on this row: see
	// replybar.go. A pointer keeps the line comparable.
	replies *[]replySpan
	// press is the list action a tap on this row runs: a filter badge's way
	// out, or the empty list's hint. See railtap.go.
	press keymap.Action
	// needsYou marks the phone list's needs-you strip, which a tap walks:
	// see needsyou.go.
	needsYou bool
}

// paintContent paints a content column, leaving raw rows unfilled. A frame
// passes its paintMemo; nil paints every row.
func paintContent(memo *paintMemo, lines []contentLine, width, height int, bg string) []string {
	out := make([]string, height)
	for i := 0; i < height; i++ {
		if i >= len(lines) {
			out[i] = memo.paint("", width, bg)
			continue
		}
		if lines[i].rule {
			// Seams are drawn at the column's full width, not the inset the
			// text uses, so they meet the frame's edges exactly.
			out[i] = memo.paint(hrule(width), width, bg)
			continue
		}
		if lines[i].raw {
			out[i] = plain(lines[i].text, width)
			continue
		}
		fill := bg
		if lines[i].bg != "" {
			fill = lines[i].bg
		}
		out[i] = memo.paint(lines[i].text, width, fill)
	}
	return out
}

// paintRows paints each line of a block, padding the block itself out to
// height so a short column still fills its side of the frame. A frame passes
// its paintMemo; nil paints every row.
func paintRows(memo *paintMemo, lines []string, width, height int, bg string) []string {
	out := make([]string, height)
	for i := 0; i < height; i++ {
		content := ""
		if i < len(lines) {
			content = lines[i]
		}
		out[i] = memo.paint(content, width, bg)
	}
	return out
}

// joinColumns stitches painted columns row by row.
func joinColumns(columns ...[]string) []string {
	height := 0
	for _, col := range columns {
		if len(col) > height {
			height = len(col)
		}
	}
	rows := make([]string, height)
	for i := 0; i < height; i++ {
		size := 0
		for _, col := range columns {
			if i < len(col) {
				size += len(col[i])
			}
		}
		var b strings.Builder
		b.Grow(size)
		for _, col := range columns {
			if i < len(col) {
				b.WriteString(col[i])
			}
		}
		rows[i] = b.String()
	}
	return rows
}

// indentLines insets a block by n columns.
func indentLines(lines []string, n int) []string {
	pad := spaces(n)
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = pad + line
	}
	return out
}

// splitLines splits a rendered block into lines, treating the empty string
// as no lines rather than one blank line.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
