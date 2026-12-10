// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// paneAt sets up a model with a known pane box and captured text so
// selection can be driven in terminal coordinates.
func paneAt(t *testing.T, lines ...string) *Model {
	t.Helper()
	m := &Model{}
	m.mode = modeFocus
	m.cursorOn = true
	m.preview = strings.Join(lines, "\n") + "\n"
	m.pane.box = paneBox{x: 10, y: 5, width: 40, height: len(lines), ok: true}
	return m
}

// A pane held taller than the panel crops at its content and never at the
// caret, which can sit below the content on an empty prompt row; the caret
// must land on the painted row the crop gave it.
func TestCaretRowSurvivesTallPaneCrop(t *testing.T) {
	rows := append([]string{"one", "two"}, make([]string, 38)...)
	m := paneAt(t, rows...)
	m.pane.box.height = 10
	m.pane.cursor = paneCursor{x: 0, y: 25, ok: true}
	row, col, ok := m.cursorCell(m.pane.box.height)
	if !ok || row != 9 || col != 0 {
		t.Fatalf("caret at pane row 25 = (%d,%d,%v), want painted row 9", row, col, ok)
	}
}

// The hotkey menu maps single keys to snippets, so the focused caret is held
// off while it is up: a caret still blinking would say the pane was taking
// typing when it is not.
func TestHotkeyMenuHidesTheFocusedCaret(t *testing.T) {
	m := paneAt(t, "one")
	m.pane.cursor = paneCursor{x: 0, y: 0, ok: true}
	if _, _, ok := m.cursorCell(m.pane.box.height); !ok {
		t.Fatal("test setup: the caret was already hidden")
	}
	m.quick.active = true
	if _, _, ok := m.cursorCell(m.pane.box.height); ok {
		t.Fatal("the caret is still drawn while the hotkey menu is up")
	}
}

// Focus can paint before the newly focused session pushes its first
// frame, and until then the cached caret is the last session's. Followed
// into this pane's blank tail it would crop away every painted row.
func TestFocusDropsTheLastSessionsCaret(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")
	m.pane.forID = "another-session"
	m.pane.cursor = paneCursor{x: 0, y: 25, ok: true}
	updated, _ := m.focusSelected()
	m = updated.(*Model)
	if m.mode != modeFocus {
		t.Fatalf("test setup: focus alpha, mode = %v, err = %q", m.mode, m.errBar.text)
	}
	m.preview = "one\ntwo" + strings.Repeat("\n", 38)
	rows := paneExact(m.preview, 10, 40, m.paneCaretRow())
	if len(rows) != 2 || rows[0] != "one" {
		t.Fatalf("focused pane = %q, want the painted rows", rows)
	}
}

func press(m *Model, x, y int) {
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: x, Y: y})
}

func drag(m *Model, x, y int) {
	m.handleFocusMouse(tea.MouseMotionMsg{Button: tea.MouseLeft, X: x, Y: y})
}

// A click outside the pane selects nothing: that region belongs to the
// rail, and the whole point of focus mode is that it is a closed window.
func TestSelectionIgnoresOutsidePane(t *testing.T) {
	m := paneAt(t, "alpha beta", "gamma delta")
	press(m, 2, 6)
	if m.sel.active {
		t.Fatal("click on the rail started a selection")
	}
	if _, _, ok := m.paneCell(9, 5); ok {
		t.Fatal("column left of the pane hit-tested inside it")
	}
	if _, _, ok := m.paneCell(50, 5); ok {
		t.Fatal("column right of the pane hit-tested inside it")
	}
}

// Alt is only a pass-through gesture for applications that claim the mouse;
// a plain pane keeps its ordinary selection and copy behavior.
func TestAltClickSelectsPlainPane(t *testing.T) {
	m := paneAt(t, "alpha beta")
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, Mod: tea.ModAlt, X: 10, Y: 5})
	if !m.sel.active {
		t.Fatal("Alt-click on a plain pane did not start a selection")
	}
}

func TestAltMouseForwardingKeepsTheRelease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		button tea.MouseButton
		want   int
	}{
		{name: "left", button: tea.MouseLeft, want: leftButton},
		{name: "middle", button: tea.MouseMiddle, want: middleButton},
		{name: "right", button: tea.MouseRight, want: rightButton},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Drive the real forwarding path through a focused tmux session,
			// so forwardFocusMouse reaches its send instead of returning
			// early on an empty selection.
			m, sess := focusedMouseApp(t, "mouse-tool", "release-"+tc.name)
			x, y := m.pane.box.x+2, m.pane.box.y+1

			m.handleFocusMouse(tea.MouseClickMsg{Button: tc.button, Mod: tea.ModAlt, X: x, Y: y})
			if !m.forwardingMouse || m.sel.active {
				t.Fatalf("Alt press did not start forwarding: forwarding=%v selection=%v", m.forwardingMouse, m.sel.active)
			}
			if m.forwardingButton != tc.want {
				t.Fatalf("forwardingButton = %d, want %d", m.forwardingButton, tc.want)
			}

			// X10 reports a release as MouseButtonNone, so the stored pressed
			// button must supply the SGR release code that reaches the app.
			m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseNone, X: x, Y: y})
			if m.forwardingMouse || m.forwardingButton != leftButton {
				t.Fatalf("release did not clear forwarding state: active=%v button=%d", m.forwardingMouse, m.forwardingButton)
			}

			deadline := time.Now().Add(5 * time.Second)
			for {
				pane, err := m.tmux.CapturePane(sess.ID)
				if err != nil {
					t.Fatalf("capture: %v", err)
				}
				// A press report (terminator M) and its matching release (m),
				// both carrying the button that was pressed.
				if sgrMouseReportRe(tc.want, false).MatchString(pane) &&
					sgrMouseReportRe(tc.want, true).MatchString(pane) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("release report never reached the pane: %q", pane)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}

// In a mouse-tracking pane a press is held back: motion proves it a
// selection drag anchored at the press cell, and the app never sees it.
func TestDeferredPressBecomesDragSelection(t *testing.T) {
	m := paneAt(t, "abcdef", "ghijkl")
	m.pane.mouse = true
	press(m, 12, 5)
	if m.sel.active || !m.pending.active {
		t.Fatalf("press in a mouse pane should defer, not select: sel=%v pending=%v", m.sel.active, m.pending.active)
	}
	drag(m, 13, 6)
	if m.pending.active {
		t.Fatal("motion should resolve the pending press")
	}
	if got := m.selectionText(); got != "cdef\nghi" {
		t.Fatalf("deferred drag copied %q", got)
	}
}

// Release at the press cell proves a click; nothing selects, and with no
// live focus session the forward is simply dropped.
func TestDeferredPressReleaseIsAClick(t *testing.T) {
	m := paneAt(t, "alpha beta")
	m.pane.mouse = true
	press(m, 12, 5)
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 12, Y: 5})
	if m.pending.active || m.sel.active {
		t.Fatalf("click left state behind: pending=%v sel=%v", m.pending.active, m.sel.active)
	}
}

// A terminal limited to plain button reporting sends no motion between
// press and release, so a release away from the press cell is that
// terminal's drag: it selects instead of clicking or vanishing.
func TestDeferredPressMotionlessDragSelects(t *testing.T) {
	m := paneAt(t, "abcdef", "ghijkl")
	m.pane.mouse = true
	press(m, 12, 5)
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 13, Y: 6})
	if m.pending.active {
		t.Fatal("release should resolve the pending press")
	}
	if got := m.selectionText(); got != "cdef\nghi" {
		t.Fatalf("motionless drag copied %q", got)
	}
}

// The second press of a double click stays on the selection path even in a
// mouse-tracking pane, so word and line copy keep working there.
func TestDoubleClickStillSelectsInMousePane(t *testing.T) {
	m := paneAt(t, "alpha beta gamma")
	m.pane.mouse = true
	press(m, 16, 5)
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 16, Y: 5})
	press(m, 16, 5)
	if got := m.selectionText(); got != "beta" {
		t.Fatalf("double click in a mouse pane copied %q", got)
	}
}

// A deferred click that reaches a live pane arrives as a complete
// press-release pair.
func TestDeferredClickForwardsPressReleasePair(t *testing.T) {
	m, sess := focusedMouseApp(t, "mouse-tool", "deferred-click")
	x, y := m.pane.box.x+2, m.pane.box.y+1
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: x, Y: y})
	if m.sel.active {
		t.Fatal("press in a mouse pane should not open a selection")
	}
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: x, Y: y})
	deadline := time.Now().Add(5 * time.Second)
	for {
		pane, err := m.tmux.CapturePane(sess.ID)
		if err != nil {
			t.Fatalf("capture: %v", err)
		}
		if sgrMouseReportRe(leftButton, false).MatchString(pane) &&
			sgrMouseReportRe(leftButton, true).MatchString(pane) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("click pair never reached the pane: %q", pane)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Triple click takes exactly the pane line it landed on.
func TestTripleClickSelectsPaneLineOnly(t *testing.T) {
	m := paneAt(t, "first line here", "second line here")
	for i := 0; i < 3; i++ {
		press(m, 13, 6)
	}
	if got := m.selectionText(); got != "second line here" {
		t.Fatalf("triple click copied %q", got)
	}
}

func TestDoubleClickSelectsWord(t *testing.T) {
	m := paneAt(t, "alpha beta gamma")
	press(m, 16, 5)
	press(m, 16, 5)
	if got := m.selectionText(); got != "beta" {
		t.Fatalf("double click copied %q", got)
	}
}

func TestDragSelectsAcrossRows(t *testing.T) {
	m := paneAt(t, "abcdef", "ghijkl")
	press(m, 12, 5)
	drag(m, 13, 6)
	if got := m.selectionText(); got != "cdef\nghi" {
		t.Fatalf("drag copied %q", got)
	}
}

// Mouse coordinates are terminal cells, not rune offsets. A CJK glyph uses
// two cells, so treating the cell as a rune index selected text to the right
// of the pointer.
func TestDragSelectsWideRunesAtDisplayColumns(t *testing.T) {
	m := paneAt(t, "甲乙丙丁")
	press(m, 12, 5) // display column 2: 乙
	drag(m, 16, 5)  // display column 6: before 丁
	if got := m.selectionText(); got != "乙丙" {
		t.Fatalf("drag copied %q, want %q", got, "乙丙")
	}
}

func TestDragSelectionKeepsCompleteGraphemes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		line       string
		start, end int
		want       string
	}{
		{name: "wide rune end inside glyph", line: "甲乙丙丁", start: 2, end: 5, want: "乙丙"},
		{name: "emoji sequence", line: "x👩‍💻y", start: 1, end: 2, want: "👩‍💻"},
		{name: "nfd combining mark", line: "e\u0301 x", start: 0, end: 1, want: "e\u0301"},
		{name: "keycap sequence", line: "#\ufe0f\u20e3", start: 0, end: 1, want: "#\ufe0f\u20e3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := paneAt(t, tc.line)
			press(m, m.pane.box.x+tc.start, m.pane.box.y)
			drag(m, m.pane.box.x+tc.end, m.pane.box.y)
			if got := m.selectionText(); got != tc.want {
				t.Fatalf("drag copied %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWordSelectionKeepsWideGraphemeWhole(t *testing.T) {
	m := paneAt(t, "甲乙")
	m.sel = focusSelection{
		active: true, granule: selectWord,
		anchorRow: 0, anchorCol: 1,
		headRow: 0, headCol: 1,
	}
	m.expandSelection()
	if m.sel.anchorCol != 0 || m.sel.headCol != 4 {
		t.Fatalf("word bounds = [%d,%d), want [0,4)", m.sel.anchorCol, m.sel.headCol)
	}
	if got := m.selectionText(); got != "甲乙" {
		t.Fatalf("word selection copied %q, want %q", got, "甲乙")
	}
}

func TestWordSelectionKeepsCompleteGraphemes(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		col  int
		want string
	}{
		{name: "nfd combining mark", line: "e\u0301 x", col: 0, want: "e\u0301"},
		{name: "keycap sequence", line: "#\ufe0f\u20e3", col: 0, want: "#\ufe0f\u20e3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := paneAt(t, tc.line)
			m.sel = focusSelection{
				active: true, granule: selectWord,
				anchorRow: 0, anchorCol: tc.col,
				headRow: 0, headCol: tc.col,
			}
			m.expandSelection()
			if got := m.selectionText(); got != tc.want {
				t.Fatalf("word selection copied %q, want %q", got, tc.want)
			}
		})
	}
}

// Selection indices are taken from the plain text of a colored capture, so
// escape sequences never shift what gets copied.
func TestSelectionIgnoresANSI(t *testing.T) {
	m := paneAt(t, "\x1b[31mred\x1b[0m plain")
	press(m, 10, 5)
	press(m, 10, 5)
	if got := m.selectionText(); got != "red" {
		t.Fatalf("double click on colored text copied %q", got)
	}
}

func TestSelectionOverlayPreservesSurroundingANSI(t *testing.T) {
	m := paneAt(t, "\x1b[31mred\x1b[0m \x1b[34mblue\x1b[0m")
	m.sel = focusSelection{
		active:    true,
		anchorRow: 0,
		anchorCol: 3,
		headRow:   0,
		headCol:   4,
	}
	row := m.renderPaneRow(0, m.preview, 20, m.paintedCaret())
	overlay := selectionStyle().Render(" ")
	redStart := strings.Index(row, "\x1b[31mred")
	overlayStart := strings.Index(row, overlay)
	blueStart := strings.Index(row, "\x1b[34mblue")
	if redStart < 0 || overlayStart < 0 || blueStart < 0 ||
		redStart >= overlayStart || overlayStart >= blueStart {
		t.Fatalf("selection overlay missing or misplaced: %q", row)
	}
}

// A selection edge landing on one cell of a wide grapheme snaps outward to
// the whole grapheme; the styled splice must keep the row's text intact
// rather than repeating the grapheme on both sides of the edge.
func TestSelectionOverlayKeepsWideGraphemesWhole(t *testing.T) {
	m := paneAt(t, "a\U0001f600b")
	m.sel = focusSelection{
		active:    true,
		anchorRow: 0,
		anchorCol: 0,
		headRow:   0,
		headCol:   2,
	}
	row := m.renderPaneRow(0, m.preview, 10, m.paintedCaret())
	if plain := strings.TrimRight(ansi.Strip(row), " "); plain != "a\U0001f600b" {
		t.Fatalf("selection overlay changed row text: %q", plain)
	}
}

func TestSelectionSurvivesShortLines(t *testing.T) {
	m := paneAt(t, "ab", "", "later")
	press(m, 10, 5)
	drag(m, 40, 6)
	if got := m.selectionText(); got != "ab\n" {
		t.Fatalf("copied %q", got)
	}
}

// The recorded pane box must match where the frame actually paints the
// captured rows: every selection coordinate depends on it.
func TestPaneBoxMatchesPaintedFrame(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "boxed", t.TempDir(), "")
	m.selectSessionRow(t, "boxed")
	marker := "PANE-BOX-MARKER"
	m.preview = marker + "\nsecond row\n"

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	*m = *updated.(*Model)

	frame := splitLines(m.frame())
	if !m.pane.box.ok {
		t.Fatal("pane box never recorded")
	}
	if m.pane.box.y >= len(frame) {
		t.Fatalf("pane box row %d past frame of %d rows", m.pane.box.y, len(frame))
	}
	row := plainCells(frame[m.pane.box.y])
	if m.pane.box.x+len(marker) > len(row) {
		t.Fatalf("pane box x %d past row width %d", m.pane.box.x, len(row))
	}
	got := string(row[m.pane.box.x : m.pane.box.x+len(marker)])
	if got != marker {
		t.Fatalf("row %d at column %d = %q, want %q\nrow: %q",
			m.pane.box.y, m.pane.box.x, got, marker, string(row))
	}
}

// With the rail hidden the pane is drawn across the whole terminal, and the
// box selection hit-tests against must start where those rows land. It was
// recorded at the off-screen column a rail-only frame uses, so no click or
// drag in the pane could start a selection.
func TestPaneBoxMatchesPaintedFrameWithRailHidden(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "wide", t.TempDir(), "")
	m.selectSessionRow(t, "wide")
	m.preview = "pane row one\npane row two\n"

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	*m = *updated.(*Model)
	m.toggleRail()
	frame := splitLines(m.frame())
	if !m.pane.box.ok || m.pane.box.x >= m.width {
		t.Fatalf("pane box %+v falls outside a %d-column frame", m.pane.box, m.width)
	}
	row := plainCells(frame[m.pane.box.y])
	if got := string(row[m.pane.box.x : m.pane.box.x+len("pane row one")]); got != "pane row one" {
		t.Fatalf("box column %d reads %q, want the pane row\nrow: %q", m.pane.box.x, got, string(row))
	}

	press(m, m.pane.box.x, m.pane.box.y)
	drag(m, m.pane.box.x+8, m.pane.box.y+1)
	if got := m.selectionText(); got != "pane row one\npane row" {
		t.Fatalf("drag selected %q, want the pane text", got)
	}
}

// A triple click on a painted pane row copies that row and nothing from
// the rail beside it.
func TestTripleClickOnRealFrameTakesPaneRowOnly(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "railmate", t.TempDir(), "")
	m.selectSessionRow(t, "railmate")
	m.preview = "pane row one\npane row two\n"

	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	*m = *updated.(*Model)
	m.frame()

	y := m.pane.box.y + 1
	for i := 0; i < 3; i++ {
		press(m, m.pane.box.x+3, y)
	}
	got := m.selectionText()
	if got != "pane row two" {
		t.Fatalf("triple click copied %q, want the pane row alone", got)
	}
	if strings.Contains(got, "railmate") {
		t.Fatalf("selection leaked rail content: %q", got)
	}
}

// plainCells is a painted frame row as visible cells, escape sequences
// removed, so a column index in the frame is a column on screen.
func plainCells(row string) []rune {
	return []rune(ansi.Strip(row))
}

// Captures of the focused pane run concurrently: a keystroke's echo chase
// can overtake a tick already in flight. A frame taken before the key would
// take the typed character back off the screen for one beat, so previewMsg
// carries the moment it was captured and an older one is dropped rather than
// painted.
//
// This guarded the same invariant across a control-mode mirror and the poll
// while the mirror existed. The mirror is gone -- it exhausted the operator's
// tmux server on 2026-08-27, see controlleak_test.go -- and every focused
// frame is a previewMsg now, so the race that is left is between two of them
// and msg.at is what settles it.
func TestNewerPreviewWinsOverAStaleOne(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "typing", t.TempDir(), "")
	m.selectSessionRow(t, "typing")
	sess := m.rows[m.cursor].sess

	older := time.Now()
	newer := older.Add(20 * time.Millisecond)

	fresh := "typed-just-now"
	updated, _ := m.Update(previewMsg{sessID: sess.ID, at: newer, preview: fresh})
	*m = *updated.(*Model)
	if m.preview != fresh {
		t.Fatalf("the newer capture was not stored: %q", m.preview)
	}

	updated, _ = m.Update(previewMsg{sessID: sess.ID, at: older, preview: "stale-capture"})
	*m = *updated.(*Model)
	if m.preview != fresh {
		t.Fatalf("a capture taken %v before the frame on screen painted over it: %q",
			newer.Sub(older), m.preview)
	}

	// The guard is "older than what is on screen", not "anything after the
	// first": a genuinely newer frame still has to land, or the pane freezes.
	newest := "typed-after-that"
	updated, _ = m.Update(previewMsg{sessID: sess.ID, at: newer.Add(20 * time.Millisecond), preview: newest})
	*m = *updated.(*Model)
	if m.preview != newest {
		t.Fatalf("preview = %q, want the newest capture", m.preview)
	}
}

// TestPollPreviewResumesAfterWatcherStops was deleted here. It asserted that
// the ordinary capture paths took the preview back once the control-mode
// mirror let go of a session, so an unfocused row would not freeze on its
// last pushed frame. There is no mirror to let go now and no push to resume
// from: the capture paths are the only source of frames there has ever been
// one of, which is the condition the test was checking for.

// Trailing blank pane rows are content: dropping them shifts every line up,
// which is what made two capture paths disagree about where the pane's text
// sat. ExecShape is what holds the pooled-pipe read and the forked one to the
// same bytes, and it is the shape every frame in this package is measured in.
func TestCaptureKeepsTrailingBlankRows(t *testing.T) {
	pane := "top line\n\n\n"
	if got, want := tmux.ExecShape(pane), "top line\n\n\n"; got != want {
		t.Fatalf("tmux.ExecShape(%q) = %q, want %q", pane, got, want)
	}
	if got := len(strings.Split(strings.TrimSuffix(tmux.ExecShape(pane), "\n"), "\n")); got != 3 {
		t.Fatalf("kept %d rows, want 3", got)
	}
	// The shaping is idempotent, which is what lets a frame pass through it
	// on either capture path without gaining or losing a row.
	if got := tmux.ExecShape(tmux.ExecShape(pane)); got != pane {
		t.Fatalf("tmux.ExecShape applied twice = %q, want %q", got, pane)
	}
}

func TestApplyPaneState(t *testing.T) {
	var msg paneFacts
	applyPaneState(&msg, "12,34,010,250,0,1,1789424421\n")
	if !msg.cursorOK || msg.cursorX != 12 || msg.cursorY != 34 {
		t.Fatalf("cursor = (%d,%d,%v)", msg.cursorX, msg.cursorY, msg.cursorOK)
	}
	if !msg.paneMouse {
		t.Fatal("mouse flag 1 not read as pane-owned mouse")
	}
	if msg.historySize != 250 {
		t.Fatalf("historySize = %d, want 250", msg.historySize)
	}
	if msg.paneMotion {
		t.Fatal("a button-tracking pane read as tracking all motion")
	}
	if !msg.activityOK || msg.activity != 1789424421 {
		t.Fatalf("activity = (%d,%v)", msg.activity, msg.activityOK)
	}

	// A reply that is one field short of the format is the old format, or a
	// tmux that does not know #{window_activity}: none of it is read, and
	// the tick that asked falls back to capturing.
	var short paneFacts
	applyPaneState(&short, "12,34,010,250,0,1")
	if short.cursorOK || short.activityOK {
		t.Fatalf("a six-field reply was read as pane state: %+v", short)
	}

	// tmux reports 1003 in mouse_all_flag, the apps that want a pointer
	// move with every event.
	var motion paneFacts
	applyPaneState(&motion, "0,0,100,0,1,1,1789424421")
	if !motion.paneMouse || !motion.paneMotion {
		t.Fatalf("all-motion pane state = %+v", motion)
	}

	var plain paneFacts
	applyPaneState(&plain, "0,0,000,0,0,0,1789424421")
	if plain.paneMouse || plain.paneMotion || plain.historySize != 0 || !plain.cursorOK {
		t.Fatalf("plain pane state = %+v", plain)
	}

	// tmux answers an unquoted format with its default status message;
	// that must never read as pane state.
	var bogus paneFacts
	applyPaneState(&bogus, "[gi_x] 0:zsh, current pane 0 - (00:43)")
	if bogus.cursorOK || bogus.paneMouse || bogus.historySize != 0 {
		t.Fatal("applyPaneState accepted tmux's default message")
	}
	applyPaneState(&bogus, "nonsense")
	if bogus.cursorOK {
		t.Fatal("applyPaneState accepted junk")
	}
}

// The cursor is drawn at the pane cell tmux reported, shifted when the
// capture is taller than the panel showing its bottom rows.
func TestCursorCellMapsIntoVisibleRows(t *testing.T) {
	m := paneAt(t, "one", "two", "three")
	m.pane.cursor = paneCursor{x: 2, y: 1, ok: true}
	row, col, ok := m.cursorCell(3)
	if !ok || row != 1 || col != 2 {
		t.Fatalf("cursorCell = (%d,%d,%v), want (1,2,true)", row, col, ok)
	}

	// A capture taller than the panel is shown from its bottom, so the
	// cursor row shifts by the lines the panel dropped.
	tall := paneAt(t, "r0", "r1", "r2", "r3", "r4")
	tall.pane.box.height = 3
	tall.pane.cursor = paneCursor{x: 4, y: 4, ok: true}
	row, col, ok = tall.cursorCell(3)
	if !ok || row != 2 || col != 4 {
		t.Fatalf("shifted cursorCell = (%d,%d,%v), want (2,4,true)", row, col, ok)
	}

	// A cursor above the visible window is not drawn.
	tall.pane.cursor = paneCursor{x: 0, y: 1, ok: true}
	if _, _, ok := tall.cursorCell(3); ok {
		t.Fatal("cursor above the shown rows was mapped in")
	}
}

// The drawn row carries the cursor cell; unfocused rows stay untouched.
func TestCursorPaintedOnItsRow(t *testing.T) {

	m := paneAt(t, "abc", "def")
	m.pane.cursor = paneCursor{x: 1, y: 0, ok: true}
	withCursor := m.renderPaneRow(0, "abc", 20, m.paintedCaret())
	if !strings.Contains(withCursor, "\x1b[") {
		t.Fatalf("cursor row carries no styling: %q", withCursor)
	}
	if plain := strings.TrimRight(string(plainCells(withCursor)), " "); plain != "abc" {
		t.Fatalf("cursor changed the row text: %q", plain)
	}
	if other := m.renderPaneRow(1, "def", 20, m.paintedCaret()); other != previewLine("def", 20) {
		t.Fatalf("non-cursor row was restyled: %q", other)
	}
}

// tmux reports the cursor in display cells, so a wide rune ahead of it
// must not shift the drawn cursor off its cell.
func TestRuneAtColumn(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		column int
		index  int
	}{
		{"ascii", "abc", 1, 1},
		{"after wide rune", "世界x", 4, 2},
		{"inside wide rune", "世界x", 1, 0},
		{"past end", "ab", 4, 2},
		{"empty line", "", 0, 0},
	}
	for _, c := range cases {
		if index := runeAtColumn([]rune(c.line), c.column); index != c.index {
			t.Errorf("%s: runeAtColumn(%q,%d) = %d, want %d",
				c.name, c.line, c.column, index, c.index)
		}
	}
}

// The cursor is drawn even when it sits past the end of a short line,
// which is where a shell prompt leaves it most of the time.
func TestCursorPastEndOfLine(t *testing.T) {

	m := paneAt(t, "ab")
	m.pane.cursor = paneCursor{x: 5, y: 0, ok: true}
	row := m.renderPaneRow(0, "ab", 20, m.paintedCaret())
	if !strings.Contains(row, "\x1b[") {
		t.Fatalf("no cursor drawn past end of line: %q", row)
	}
	if plain := strings.TrimRight(string(plainCells(row)), " "); plain != "ab" {
		t.Fatalf("cursor changed the line text: %q", plain)
	}
}

// tmux reports the caret and takes the mouse in painted cells, so on a row
// `go test` wrote the tab's cells have to count for the caret and the
// selection the same way they count for the paint.
func TestTabbedRowSharesItsColumns(t *testing.T) {

	const width = 30
	m := paneAt(t, "ok  \tgithub.com/x/y\t1.5s")
	m.pane.box.width = width
	rows := paneExact(m.preview, m.pane.box.height, width, -1)

	// Column 8 is where the pane paints the package name's first letter.
	m.pane.cursor = paneCursor{x: 8, y: 0, ok: true}
	row := m.renderPaneRow(0, rows[0], width, m.paintedCaret())
	if !strings.Contains(row, cursorStyle().Render("g")) {
		t.Fatalf("caret missed the cell tmux reported: %q", row)
	}

	// The caret at the end of the painted row still lands inside the frame.
	m.pane.cursor = paneCursor{x: 28, y: 0, ok: true}
	if end := m.renderPaneRow(0, rows[0], width, m.paintedCaret()); !strings.Contains(end, "\x1b[") ||
		ansi.StringWidth(end) != width {
		t.Fatalf("caret at the row's end paints %d cells: %q", ansi.StringWidth(end), end)
	}

	m.pane.cursor = paneCursor{}
	press(m, m.pane.box.x+8, m.pane.box.y)
	drag(m, m.pane.box.x+15, m.pane.box.y)
	if text := m.selectionText(); text != "github." {
		t.Fatalf("dragging over the painted columns copied %q", text)
	}
}

// tmux refuses a control client on a pane the manager did not create, so an
// adopted agent's mouse claim only ever reaches the model through the poll
// tick's own read. Without it the manager takes a mouse-tracking agent for a
// plain pane and turns every click into a text selection, so nothing the
// agent draws -- its jump-to-bottom pill included -- can be clicked.
func TestAdoptedMousePaneClickReachesTheAgent(t *testing.T) {
	m, socket, pane := adoptedFocus(t, `printf '\033[?1003h\033[?1006h' && cat`)
	deadline := time.Now().Add(10 * time.Second)
	for !m.pane.mouse {
		if time.Now().After(deadline) {
			t.Fatal("focused adopted pane never reported the mouse claim it holds")
		}
		m.applyTickBatch(t, previewTickMsg{})
	}
	if !m.pane.sgr || !m.pane.motion {
		t.Fatalf("adopted pane state incomplete: sgr=%v motion=%v", m.pane.sgr, m.pane.motion)
	}
	m.frame()
	if !m.pane.box.ok {
		t.Fatal("focused adopted pane painted no rows to hit-test")
	}
	x, y := m.pane.box.x+2, m.pane.box.y+1
	m.handleFocusMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: x, Y: y})
	if m.sel.active {
		t.Fatal("press in an adopted mouse-tracking pane opened a selection")
	}
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: x, Y: y})
	foreignPaneContains(t, socket, pane, func(out string) bool {
		return sgrMouseReportRe(leftButton, false).MatchString(out) &&
			sgrMouseReportRe(leftButton, true).MatchString(out)
	})
}

// A click somewhere else ends the previous selection, in a pane that tracks
// the mouse and forwards the press as much as in one that selects on it: a
// highlight left standing reads as text still selected, and the copy
// confirmation belongs to the highlight it counted.
func TestClickElsewhereClearsSelection(t *testing.T) {
	for _, tracksMouse := range []bool{false, true} {
		m := paneAt(t, "alpha beta", "gamma delta")
		m.pane.mouse = tracksMouse
		press(m, 10, 5)
		drag(m, 14, 5)
		m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 14, Y: 5})
		if got := m.selectionText(); got != "alph" {
			t.Fatalf("mouse=%v: drag selected %q", tracksMouse, got)
		}
		m.copied = 4

		press(m, 12, 6)
		if got := m.selectionText(); got != "" {
			t.Fatalf("mouse=%v: click elsewhere still selects %q", tracksMouse, got)
		}
		if m.copied != 0 {
			t.Fatalf("mouse=%v: click elsewhere kept the copy confirmation: %d", tracksMouse, m.copied)
		}
		m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 12, Y: 6})
		if got := m.selectionText(); got != "" {
			t.Fatalf("mouse=%v: releasing the click restored the selection %q", tracksMouse, got)
		}
	}
}

// The clipboard writer runs off the update loop, so its confirmation can
// land after a click elsewhere has already dropped the highlight it counted.
// Re-arming the banner there would put "copied N chars" under no selection,
// which is the state this file exists to prevent.
func TestLateCopyConfirmationIsDroppedAfterTheSelectionGoes(t *testing.T) {
	m := paneAt(t, "alpha beta", "gamma delta")
	press(m, 10, 5)
	drag(m, 14, 5)
	m.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 14, Y: 5})
	inFlight := focusCopiedMsg{chars: 4, gen: m.copyGen}

	press(m, 12, 6)
	m.Update(inFlight)
	if m.copied != 0 {
		t.Fatalf("a write that landed after the click re-armed the count: %d", m.copied)
	}

	// The same confirmation still counts while its own selection stands.
	m2 := paneAt(t, "alpha beta", "gamma delta")
	press(m2, 10, 5)
	drag(m2, 14, 5)
	m2.handleFocusMouse(tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 14, Y: 5})
	m2.Update(focusCopiedMsg{chars: 4, gen: m2.copyGen})
	if m2.copied != 4 {
		t.Fatalf("the write for the standing selection was dropped: %d", m2.copied)
	}
}

// Copying the focused conversation must not carry the message box with it:
// every content row wears a two-column │ gutter on screen, and pasting that
// gutter indents each copied line and breaks code.
func TestConversationCopyStripsTheMessageFrame(t *testing.T) {
	m := conversationInputModel(t, "codex", "", paneCursor{})
	m.conversation.messages = []search.Message{
		{Role: "assistant", Text: "line one\n```\n  indented\n```"},
	}
	m.conversation.dirty = true
	width := 40
	m.previewLines(width, 12, "")
	rows := m.paneTextLines()
	content := -1
	for i, row := range rows {
		if strings.Contains(row, "line one") {
			content = i
			break
		}
	}
	if content < 0 {
		t.Fatalf("test setup: no content row in %q", strings.Join(rows, "\n"))
	}
	// A full-width drag over the content rows, the way a line-wise select
	// lands, copies the words without the frame.
	m.sel = focusSelection{active: true, anchorRow: content, anchorCol: 0, headRow: content + 1, headCol: width}
	if got := m.selectionText(); got != "line one\n  indented" {
		t.Fatalf("framed copy = %q, want the bare content", got)
	}
	// A drag confined to the frame itself copies nothing, not the border.
	m.sel = focusSelection{active: true, anchorRow: content, anchorCol: 0, headRow: content, headCol: 1}
	if got := m.selectionText(); got != "" {
		t.Fatalf("frame-only copy = %q, want empty", got)
	}
	// The box borders copy as empty lines rather than box art.
	m.sel = focusSelection{active: true, anchorRow: 0, anchorCol: 0, headRow: 0, headCol: width}
	if got := m.selectionText(); got != "" {
		t.Fatalf("border copy = %q, want empty", got)
	}
}
