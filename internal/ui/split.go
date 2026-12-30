// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strconv"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/keymap"
)

const (
	splitRatioSetting = "split_ratio"
	defaultSplitRatio = 0.4
	minSplitSide      = 30
	// minSplitWidth is the narrowest terminal that still earns two panels.
	// Below it the rail cannot hold a session name and the preview cannot hold
	// a line of pane output, so the frame draws one panel rather than two
	// slivers that are each useless.
	minSplitWidth = minSplitSide * 2
	// How many columns on either side of the panel junction count as the
	// divider hit target. Wide enough to grab without hunting.
	splitHitSlop = 1
)

// settingReader is the store surface loadSplitRatio needs; tests stub it.
type settingReader interface {
	Setting(key string) (string, error)
}

// loadSplitRatio restores the sessions/sidebar ratio, or the 40% default
// when nothing is stored or the value is unusable.
func loadSplitRatio(st settingReader) float64 {
	raw, err := st.Setting(splitRatioSetting)
	if err != nil || raw == "" {
		return defaultSplitRatio
	}
	ratio, err := strconv.ParseFloat(raw, 64)
	if err != nil || ratio <= 0 || ratio >= 1 {
		return defaultSplitRatio
	}
	return ratio
}

// persistSplitRatio writes the current ratio so the next launch reopens
// at the same split.
func (m *Model) persistSplitRatio() {
	if m.store == nil {
		return
	}
	if err := m.queueSetting(splitRatioSetting, strconv.FormatFloat(m.split.ratio, 'f', 4, 64)); err != nil {
		m.errBar.text = err.Error()
	}
}

// clampSplitLeft keeps both panels above minSplitSide when the terminal
// is wide enough; on a narrow terminal it just keeps both sides visible.
func clampSplitLeft(left, width int) int {
	if width < 2 {
		if width < 1 {
			return 0
		}
		return 1
	}
	if width < minSplitSide*2 {
		if left < 1 {
			left = 1
		}
		if left >= width {
			left = width - 1
		}
		return left
	}
	if left < minSplitSide {
		left = minSplitSide
	}
	if width-left < minSplitSide {
		left = width - minSplitSide
	}
	return left
}

// setSplitFromX pins the seam to terminal column x, which leaves the rail
// every column on its side -- to the right of it, or to the left with the
// sidebar on the left -- and updates the stored ratio. The ratio is the
// rail's share whichever side it is on, so a saved split keeps its meaning
// when the side changes. Live during a drag; consumers re-read via
// splitWidths on the next View.
func (m *Model) setSplitFromX(x int) {
	if m.width <= 0 {
		return
	}
	rail := m.width - x - 1
	if m.railOnLeft() {
		rail = x
	}
	rail = clampSplitLeft(rail, m.width)
	m.split.ratio = float64(rail) / float64(m.width)
}

// enterResizeMode arms divider dragging, which the arrow keys drive. The
// app holds mouse reporting, so a drag here reaches handleMouse too.
func (m *Model) enterResizeMode() (tea.Model, tea.Cmd) {
	if m.mode != modeList || m.searching || m.quick.active {
		return m, nil
	}
	m.split.resizeMode = true
	m.split.dragging = false
	m.split.ratioBefore = m.split.ratio
	m.errBar.text = ""
	return m, nil
}

// exitResizeMode leaves divider-drag mode. When commit is true the current
// ratio is persisted; cancel restores the pre-mode ratio. Either path ends
// with a pane resize so the preview stays 1:1 with the panel.
func (m *Model) exitResizeMode(commit bool) (tea.Model, tea.Cmd) {
	if !m.split.resizeMode && !m.split.dragging {
		return m, nil
	}
	if !commit {
		m.split.ratio = m.split.ratioBefore
	} else {
		m.persistSplitRatio()
	}
	m.split.dragging = false
	m.split.resizeMode = false
	return m, m.resizeSessions()
}

// nudgeSplit moves the divider by delta columns while resize mode is on.
// UI reflows instantly; tmux reflow is deferred to commit (| / mouse up)
// so holding an arrow does not spawn a resize-window per keystroke.
func (m *Model) nudgeSplit(delta int) {
	if m.width <= 0 || delta == 0 {
		return
	}
	m.setSplitFromX(m.dividerX() + delta)
}

// listChromeRows is the number of rows above the sessions/content body: the
// rule that opens the rail/content columns. Shared by View and bodyYRange so
// hit-testing cannot drift from paint.
func (m *Model) listChromeRows() int {
	if m.bareTop() {
		return 0
	}
	return 1
}

// listBodyHeight is the vertical budget for the sessions/sidebar panels.
// Matches View: height - (header, seam, footer). Notices float over the body
// instead of taking a row, so the budget is the same with one up.
func (m *Model) listBodyHeight() int { return m.listBodyHeightFor(m.footerRows()) }

// listBodyHeightFor is listBodyHeight with the footer's rows already counted.
// A paint holds the rendered footer, and rendering it again only to count its
// rows costs the frame a second legend.
func (m *Model) listBodyHeightFor(footerRows int) int {
	bodyHeight := m.height - m.listChromeRows() - 1 - footerRows
	if bodyHeight < 3 {
		bodyHeight = 3
	}
	return bodyHeight
}

// bodyYRange is the inclusive-start exclusive-end row range of the main
// sessions/sidebar body, matching the layout in View.
func (m *Model) bodyYRange() (start, end int) {
	return m.listChromeRows(), m.listChromeRows() + m.listBodyHeight()
}

// dividerX is the column index of the content/rail junction: the seam,
// which is also the grip column when resize mode is on.
func (m *Model) dividerX() int {
	rail, _ := m.splitWidths()
	if m.railOnLeft() {
		// Past the rail's edge cell and its rail-1 columns of list.
		return rail
	}
	return m.width - rail - 1
}

// onDivider reports whether terminal column x is close enough to the
// split junction to start a drag.
func (m *Model) onDivider(x int) bool {
	div := m.dividerX()
	return x >= div-splitHitSlop && x <= div+splitHitSlop
}

// railHitMap is where the last painted rail sat and what each of its
// body rows targets, so a click resolves against what is on screen rather
// than against layout arithmetic redone in the handler.
type railHitMap struct {
	x, width int
	links    []string
	copyIDs  map[int]string
	folds    map[int]string
	costs    map[int]bool
	sessions []string
	reviews  map[int]string
	quotas   map[int]string
	choices  map[int]int
	replies  map[int][]replySpan
	presses  map[int]keymap.Action
	needsYou map[int]bool
	covered  []railHitCover
}

type railHitCover struct {
	x, y, width int
}

func (h *railHitMap) cover(x, y, width int) {
	if y < 0 || y >= len(h.links) || width <= 0 || x >= h.x+h.width || x+width <= h.x {
		return
	}
	h.covered = append(h.covered, railHitCover{x: x, y: y, width: width})
}

func newRailHitMap(rows []contentLine, x, width int) railHitMap {
	links := make([]string, len(rows))
	copyIDs := make(map[int]string)
	folds := make(map[int]string)
	costs := make(map[int]bool)
	sessions := make([]string, len(rows))
	var reviews, quotas map[int]string
	var choices map[int]int
	var replies map[int][]replySpan
	var needsYou map[int]bool
	var presses map[int]keymap.Action
	for i, row := range rows {
		if row.press != "" {
			if presses == nil {
				presses = make(map[int]keymap.Action)
			}
			presses[i] = row.press
		}
		if row.needsYou {
			if needsYou == nil {
				needsYou = make(map[int]bool)
			}
			needsYou[i] = true
		}
		if row.replies != nil {
			if replies == nil {
				replies = make(map[int][]replySpan)
			}
			replies[i] = *row.replies
		}
		if row.choice > 0 {
			if choices == nil {
				choices = make(map[int]int)
			}
			choices[i] = row.choice
		}
		if row.quota != "" {
			if quotas == nil {
				quotas = make(map[int]string)
			}
			quotas[i] = row.quota
		}
		if row.reviewKey != "" {
			if reviews == nil {
				reviews = make(map[int]string)
			}
			reviews[i] = row.reviewKey
		}
		links[i] = row.link
		if row.copyID != "" {
			copyIDs[i] = row.copyID
		}
		if row.fold != "" {
			folds[i] = row.fold
		}
		if row.cost {
			costs[i] = true
		}
		sessions[i] = row.sessionID
	}
	return railHitMap{x: x, width: width, links: links, copyIDs: copyIDs, folds: folds, costs: costs, sessions: sessions, reviews: reviews, quotas: quotas, choices: choices, replies: replies, presses: presses, needsYou: needsYou}
}

func (h railHitMap) contains(x, y int) bool {
	if x < h.x || x >= h.x+h.width || y < 0 || y >= len(h.links) {
		return false
	}
	for _, cover := range h.covered {
		if y == cover.y && x >= cover.x && x < cover.x+cover.width {
			return false
		}
	}
	return true
}

// linkAt is the link under column x of body row y, or "" for none.
func (h railHitMap) linkAt(x, y int) string {
	if !h.contains(x, y) {
		return ""
	}
	return h.links[y]
}

// quotaAt is the route quota row whose graph a pointer at column x of body
// row y opens, or "" for none.
func (h railHitMap) quotaAt(x, y int) string {
	if !h.contains(x, y) {
		return ""
	}
	return h.quotas[y]
}

func (h railHitMap) sessionAt(x, y int) string {
	if !h.contains(x, y) {
		return ""
	}
	return h.sessions[y]
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if model, cmd, handled := m.handleModalMouse(msg); handled {
		return model, cmd
	}
	if m.mode == modeRemoteSessions {
		return m, nil
	}
	if click, ok := msg.(tea.MouseClickMsg); ok && click.Button == tea.MouseLeft {
		if cmd, handled := m.clickPastMenu(click); handled {
			return m, cmd
		}
		if model, cmd, handled := m.tapHint(click); handled {
			return model, cmd
		}
		if cmd, handled := m.tapListMore(click); handled {
			return m, cmd
		}
	}
	// Pane gestures stay with the focused session until their release.
	if m.mode == modeFocus {
		return m.handleFocusMouse(msg)
	}

	// Mouse events are always consumed so the host terminal / outer tmux
	// never scrolls the manager off-screen. A notch over the preview walks
	// the previewed pane, the same way it does under focus. Over the rail it
	// is still swallowed: there a notch would move the session cursor,
	// silently retargeting every keystroke that follows (#110). A deliberate
	// click selects a session; pull request and ticket links open without
	// moving the cursor. Resize mode reserves clicks for the divider.
	if wheel, ok := msg.(tea.MouseWheelMsg); ok {
		// The divider drag owns the frame while it is armed, down to its own
		// legend tier: a notch mid-drag is a slip, not a scroll.
		if m.split.resizeMode {
			return m, nil
		}
		// The phone frame has no preview: a swipe there scrolls the list.
		// See listwheel.go.
		if m.listScrolls() {
			switch wheel.Button {
			case tea.MouseWheelUp:
				return m, m.scrollList(-listWheelStep)
			case tea.MouseWheelDown:
				return m, m.scrollList(listWheelStep)
			}
			return m, nil
		}
		switch wheel.Button {
		case tea.MouseWheelUp:
			return m, m.wheelPreview(true, wheel.X, wheel.Y)
		case tea.MouseWheelDown:
			return m, m.wheelPreview(false, wheel.X, wheel.Y)
		}
		return m, nil
	}
	if !m.split.resizeMode {
		// A pointer over a route quota row opens its graph, and over the
		// graph keeps it open.
		if motion, ok := msg.(tea.MouseMotionMsg); ok {
			if key := m.railHit.quotaAt(motion.X, motion.Y-m.listChromeRows()); key != "" {
				return m, m.touchQuotaGraph(key)
			}
		}
		// A pointer drifting over the shortened conversation expands the
		// group under it.
		if motion, ok := msg.(tea.MouseMotionMsg); ok && m.showsConversation() {
			if m.updateConversationHover(motion.X, motion.Y) {
				return m, nil
			}
			m.frameUnchanged()
			return m, nil
		}
		return m, nil
	}

	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		y0, y1 := m.bodyYRange()
		if msg.Y < y0 || msg.Y >= y1 {
			return m, nil
		}
		if !m.onDivider(msg.X) {
			return m, nil
		}
		m.split.dragging = true
		m.split.ratioBefore = m.split.ratio
		m.setSplitFromX(msg.X)
		return m, nil

	case tea.MouseMotionMsg:
		if !m.split.dragging {
			return m, nil
		}
		// Button may be reported as left or none depending on terminal;
		// once a drag has started, any motion updates the live ratio.
		m.setSplitFromX(msg.X)
		return m, nil

	case tea.MouseReleaseMsg:
		if !m.split.dragging {
			return m, nil
		}
		m.setSplitFromX(msg.X)
		return m.exitResizeMode(true)
	}
	return m, nil
}

// clickPastMenu answers a click the way passPastMenu answers a key: the
// docked hotkey menu steps aside while the click acts, then docks again
// on whatever the click selected. A click out of focus or onto another
// session leaves the menu answering the session now on screen. A click
// that lands on nothing leaves the menu as it was.
func (m *Model) clickPastMenu(click tea.MouseClickMsg) (tea.Cmd, bool) {
	held := m.quick
	m.quick = quickState{}
	cmd, handled := m.clickBoard(click)
	if !handled {
		m.quick = held
		return nil, false
	}
	m.clearQuickBlockedNotice()
	m.restoreQuickMode(held)
	return cmd, true
}

// clickBoard acts on a left click on a rail row or a conversation activity
// line, and reports whether the click landed on one.
func (m *Model) clickBoard(click tea.MouseClickMsg) (tea.Cmd, bool) {
	if (m.mode == modeList || m.mode == modeFocus || m.mode == modeCleared) && !m.split.resizeMode &&
		!m.sel.dragging && !m.pending.active && !m.forwardingMouse &&
		(!m.reviewPageOpen() || m.reviewPage().compose == nil) {
		rowY := m.railHit.slackRow(click.X, click.Y-m.listChromeRows())
		if id := m.railHit.copyIDs[rowY]; id != "" && m.railHit.contains(click.X, rowY) {
			return copySessionIDCmd(id), true
		}
		if section := m.railHit.folds[rowY]; section != "" && m.railHit.contains(click.X, rowY) {
			m.toggleRailFold(section)
			return nil, true
		}
		if key := m.railHit.quotaAt(click.X, rowY); key != "" {
			return m.touchQuotaGraph(key), true
		}
		if action := m.railHit.presses[rowY]; action != "" && m.mode == modeList && m.railHit.contains(click.X, rowY) {
			_, cmd := m.runListAction(action, tea.KeyPressMsg{})
			return cmd, true
		}
		if m.railHit.needsYou[rowY] && m.mode == modeList && m.railHit.contains(click.X, rowY) {
			return m.tapNeedsYou(), true
		}
		if n := m.railHit.choices[rowY]; n > 0 && m.mode == modeList && m.railHit.contains(click.X, rowY) {
			return m.tapAskChoice(n), true
		}
		if spans := m.railHit.replies[rowY]; len(spans) > 0 && m.mode == modeList && m.railHit.contains(click.X, rowY) {
			if key := replyAt(spans, click.X-m.railHit.x); key != "" {
				return m.tapReply(key), true
			}
			return nil, true
		}
		if m.railHit.costs[rowY] && m.railHit.contains(click.X, rowY) {
			m.costOpen = !m.costOpen
			return nil, true
		}
		if key := m.railHit.reviews[rowY]; key != "" && m.railHit.contains(click.X, rowY) {
			for i, review := range m.reviews {
				if reviewKey(review) != key {
					continue
				}
				leave := m.returnToReviewQueue()
				if m.mode == modeCleared {
					m.dismissCleared()
				}
				m.reviewsCursor = i
				// A click opens the review the way enter does; its chat
				// stays on s.
				var open tea.Cmd
				if page := m.reviewPage(); page == nil || reviewKey(page.review) != key {
					m.closePullRequest()
					open = m.openReview(review)
				}
				return tea.Batch(leave, m.resizeSessions(), open), true
			}
		}
		if id := m.railHit.sessionAt(click.X, rowY); id != "" {
			for i, row := range m.rows {
				if row.entersAs() && row.sess.ID == id {
					var leave tea.Cmd
					if m.mode == modeFocus || m.mode == modeCleared {
						// Selecting a session by hand ends the drain.
						m.triageResume = false
					}
					switch m.mode {
					case modeFocus:
						leave = m.leaveFocus()
					case modeCleared:
						m.dismissCleared()
					}
					m.searching = false
					m.reviewsTab = false
					if m.rowTapOpens() {
						return m.tapSessionRow(i, id), true
					}
					return tea.Batch(leave, m.settleCursor(i)), true
				}
			}
		}
		// Mouse reporting keeps the terminal from following the row's OSC 8
		// link itself, and mosh never shows it the link at all, so the press
		// is answered here, the way ↵ answers it, focused or not.
		if url := m.railHit.linkAt(click.X, rowY); url != "" {
			return openLink(url), true
		}
	}
	if (m.mode == modeList || m.mode == modeFocus) && click.Mod == 0 && !m.split.resizeMode && !m.sel.dragging &&
		!m.pending.active && !m.forwardingMouse && m.toggleConversationActivity(click.X, click.Y) {
		return nil, true
	}
	return nil, false
}
