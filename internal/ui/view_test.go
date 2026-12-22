// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

func lipglossWidth(s string) int { return lipgloss.Width(s) }

func TestScrollWindow(t *testing.T) {
	cases := []struct {
		name                  string
		total, cursor, height int
		wantStart, wantEnd    int
	}{
		{"fits entirely", 5, 2, 10, 0, 5},
		{"cursor at top", 100, 0, 20, 0, 18},
		{"cursor centered", 100, 50, 20, 41, 59},
		{"cursor at bottom", 100, 99, 20, 82, 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end := scrollWindow(tc.total, tc.cursor, tc.height)
			if start != tc.wantStart || end != tc.wantEnd {
				t.Fatalf("scrollWindow(%d,%d,%d) = %d,%d want %d,%d",
					tc.total, tc.cursor, tc.height, start, end, tc.wantStart, tc.wantEnd)
			}
			if tc.cursor < start || tc.cursor >= end {
				t.Fatalf("cursor %d outside window [%d,%d)", tc.cursor, start, end)
			}
		})
	}
}

func TestPaneExactPreservesBlanks(t *testing.T) {
	pane := "one\n\n\ntwo\n"
	got := paneExact(pane, 10, 80, -1)
	if len(got) != 4 || got[1] != "" || got[2] != "" {
		t.Fatalf("paneExact should keep blank rows: %q", got)
	}
	got = paneExact("a\nb\nc\nd", 2, 80, -1)
	if len(got) != 2 || got[0] != "c" || got[1] != "d" {
		t.Fatalf("paneExact oversize should take bottom lines: %q", got)
	}
}

// A pane held taller than the panel (kept tall on purpose, since a height
// shrink costs Codex its scrollback, #369) carries a blank tail under
// short output. The crop returns only its content so the renderer can
// align it without carrying the dead rows along.
func TestPaneWindowCropsBlankTailNotContent(t *testing.T) {
	tall := "one\ntwo" + strings.Repeat("\n", 40)
	lines, start := paneWindow(tall, 5, -1)
	if start != 0 || len(lines) != 2 || lines[0] != "one" || lines[1] != "two" {
		t.Fatalf("short output in a tall pane = start %d rows %q, want content only", start, lines)
	}

	full := strings.TrimSuffix(strings.Repeat("line\n", 40), "\n")
	lines, start = paneWindow(full, 5, -1)
	if start != 35 || len(lines) != 5 {
		t.Fatalf("full pane = start %d, %d rows, want the bottom five", start, len(lines))
	}

	mid := "head" + strings.Repeat("\nbody", 30) + strings.Repeat("\n", 9)
	lines, start = paneWindow(mid, 5, -1)
	if start != 26 || lines[len(lines)-1] != "body" {
		t.Fatalf("mid-ending content = start %d last %q, want the crop to end on it", start, lines[len(lines)-1])
	}
}

// The caret can rest below the last painted row, on an empty prompt line,
// and the crop must keep its row on screen.
func TestPaneWindowKeepsCaretRow(t *testing.T) {
	tall := "one" + strings.Repeat("\n", 40)
	lines, start := paneWindow(tall, 5, 20)
	if start != 16 || len(lines) != 5 {
		t.Fatalf("caret at row 20 = start %d, %d rows, want rows 16..20", start, len(lines))
	}
}

func TestClampRows(t *testing.T) {
	tall := []string{"a", "b", "c", "d", "e"}
	got := strings.Join(clampRows(tall, 3), "\n")
	if got != "a\nb\nc" {
		t.Fatalf("clampRows trim = %q", got)
	}
	lines := clampRows([]string{"x"}, 3)
	if len(lines) != 3 || lines[0] != "x" {
		t.Fatalf("clampRows pad = %q", lines)
	}
	for _, line := range lines[1:] {
		// Padding rows wear the backdrop fill rather than being bare, so
		// a short frame cannot show the terminal's background through its
		// bottom rows.
		if !strings.Contains(line, " ") {
			t.Fatalf("padding row is bare: %q", line)
		}
	}
}

func TestPreviewLine(t *testing.T) {
	colored := "\x1b[38;5;42mgreen text\x1b[39m"
	got := previewLine(colored, 80)
	if !strings.Contains(got, "\x1b[38;5;42m") {
		t.Fatalf("color escapes should survive: %q", got)
	}
	if !strings.Contains(got, "\x1b[0m") {
		t.Fatalf("line with ANSI must reset SGR: %q", got)
	}
	erased := "abc\x1b[K\x1b[2Jdef"
	if got := ansi.Strip(previewLine(erased, 80)); strings.TrimRight(got, " ") != "abcdef" {
		t.Fatalf("erase sequences should be stripped: %q", got)
	}
	scrolled := "a\x1b[1Sb\x1bMc\x1b[2Td"
	if got := ansi.Strip(previewLine(scrolled, 80)); strings.TrimRight(got, " ") != "abcd" {
		t.Fatalf("scroll sequences should be stripped: %q", got)
	}

	control := "a\rb\bc"
	if got := ansi.Strip(previewLine(control, 80)); strings.TrimRight(got, " ") != "abc" {
		t.Fatalf("control chars should be dropped: %q", got)
	}

	wide := "\x1b[31m" + strings.Repeat("x", 100) + "\x1b[0m"
	clipped := previewLine(wide, 20)
	if w := lipglossWidth(clipped); w > 20 {
		t.Fatalf("clipped ANSI line renders %d cells, want <= 20", w)
	}

	plain := previewLine("plain", 80)
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("plain line should gain no escapes: %q", plain)
	}
	if w := ansi.StringWidth(plain); w != 80 {
		t.Fatalf("pane row should fill its column, width %d", w)
	}
	mixed := ansi.Strip(previewLine("קודינג\",\"slowly\":false", 80))
	if strings.TrimRight(mixed, " ") != "קודינג\",\"slowly\":false" {
		t.Fatalf("mixed-direction pane row lost its text: %q", mixed)
	}
	// An RTL row is painted like any other row: the same cells and no
	// direction marks, so every host is handed the same frame.
	hebrew := previewLine("  העצמון 25 חולון", 40)
	if strings.ContainsAny(hebrew, "\u200e\u2066\u2069") {
		t.Fatalf("pane row must carry no bidi controls: %q", hebrew)
	}
	if w := ansi.StringWidth(hebrew); w != 40 {
		t.Fatalf("RTL row must pad to column width, got %d", w)
	}
	if body := strings.TrimRight(ansi.Strip(hebrew), " "); body != "  העצמון 25 חולון" {
		t.Fatalf("RTL row text changed: %q", body)
	}
}

// A row `go test` wrote carries literal tabs, which the frame measures as
// nothing and the host paints out to its own stops, pushing the preview,
// footer and stat rows off their positions.
func TestPaneExactExpandsTabs(t *testing.T) {
	const width = 60
	rows := paneExact("ok  \tgithub.com/usestring/gate-inbox/internal/ui\t73.163s\n", 4, width, -1)
	if len(rows) != 1 || strings.ContainsRune(rows[0], '\t') {
		t.Fatalf("tab reached the frame: %q", rows)
	}
	if !strings.HasPrefix(rows[0], "ok      github.com/") {
		t.Fatalf("tab should reach the pane's next eight-column stop: %q", rows[0])
	}
	if w := ansi.StringWidth(previewLine(rows[0], width)); w != width {
		t.Fatalf("tabbed row paints %d cells, want %d", w, width)
	}

	// A tab close to the right edge stops on the row's last cell, where
	// tmux leaves it, so the cell painted after it stays in the preview.
	// Measured on tmux 3.7b: in a 62-column pane, 58 columns then a tab
	// leaves the cursor at column 61.
	edge := paneExact(strings.Repeat("a", 58)+"\tX", 1, 62, -1)
	if want := strings.Repeat("a", 58) + "   X"; edge[0] != want {
		t.Fatalf("tab at the edge expanded to %q, want %q", edge[0], want)
	}

	// A capture taken before a resize is wider than the box it lands in,
	// and a tab past the right edge covers no cells at all.
	stale := paneExact(strings.Repeat("a", 40)+"\tX", 1, 20, -1)
	if want := strings.Repeat("a", 40) + "X"; stale[0] != want {
		t.Fatalf("tab past the edge expanded to %q, want %q", stale[0], want)
	}
}

// The capture keeps the agent's own colors on every theme: the pane is
// painted the theme's backdrop, so nothing has to be recolored on the way in.
func TestPreviewLineKeepsAgentColors(t *testing.T) {
	for _, name := range []string{"classic", "solarized light"} {
		applyTheme(themes[themeIndex(name)])
		colored := "\x1b[38;5;42mhi\x1b[39m"
		got := previewLine(colored, 4)
		if !strings.Contains(got, "\x1b[38;5;42m") {
			t.Errorf("%s: agent color dropped: %q", name, got)
		}
		if body := strings.TrimRight(ansi.Strip(got), " "); body != "hi" {
			t.Errorf("%s: preview line rewritten: %q", name, got)
		}
	}
	applyTheme(themes[0])
}

func TestTruncateRuneSafe(t *testing.T) {
	hebrew := "/home/dev/פרויקטים/gate-inbox"
	tail := truncateTail(hebrew, 10)
	if !strings.HasPrefix(tail, "…") || len([]rune(tail)) != 10 {
		t.Fatalf("truncateTail broken: %q (%d runes)", tail, len([]rune(tail)))
	}
	if truncateTail("short", 10) != "short" {
		t.Fatal("short strings should pass through")
	}
	if got := truncateTail("abcdef", 1); got != "…" {
		t.Fatalf("max 1 = %q, want ellipsis", got)
	}
	if got := truncateTail("abcdef", 0); got != "" {
		t.Fatalf("max 0 = %q, want empty", got)
	}
}

func TestTruncatePathCutsAtSeparator(t *testing.T) {
	path := "internal/api/handlers/sessions.go"
	got := truncatePath(path, 16)
	if !strings.HasPrefix(got, "…/") || !strings.HasSuffix(got, "sessions.go") {
		t.Fatalf("truncatePath = %q, want a slash-cut tail ending in sessions.go", got)
	}
	if strings.Contains(got, "ternal") {
		t.Fatalf("cut mid-segment: %q", got)
	}
	if truncatePath("short.go", 20) != "short.go" {
		t.Fatal("short paths should pass through")
	}
	if got := truncatePath(path, 1); got != "…" {
		t.Fatalf("limit 1 = %q, want ellipsis", got)
	}
	if got := truncatePath(path, 0); got != "" {
		t.Fatalf("limit 0 = %q, want empty", got)
	}
}

// TestZZShot renders a full frame to disk for visual review. Skipped
// unless GATE_INBOX_SHOT names an output path.
func TestZZShot(t *testing.T) {
	out := os.Getenv("GATE_INBOX_SHOT")
	if out == "" {
		t.Skip("set GATE_INBOX_SHOT to render a frame")
	}
	if name := os.Getenv("GATE_INBOX_SHOT_THEME"); name != "" {
		applyTheme(themes[themeIndex(name)])
		t.Cleanup(func() { applyTheme(themes[0]) })
	}

	m := shotModel()
	switch os.Getenv("GATE_INBOX_SHOT_MODE") {
	case "settings":
		m.mode = modeSettings
		m.settings = settingsState{
			toolNames: []string{"claude", "codex", "grok", "opencode"},
			toolIndex: 0, themeIndex: 1, field: settingsFieldTheme,
		}
		m.version = "0.9.2"
	case "help":
		m.mode = modeHelp
	case "agentpick":
		// The box as n opens it: prefilled with the CLI the last spawn used,
		// the rest of them beside it. GATE_INBOX_SHOT_FILTER types over the prefill,
		// which is what a shot of the filtering state needs.
		m.mode = modeAgentPick
		// A card is all this mode draws, so the frame is sized to it rather
		// than left as a board-sized sheet of backdrop around a small box.
		m.width, m.height = 96, 13
		input := textinput.New()
		input.Prompt = ""
		input.CharLimit = 40
		input.Focus()
		m.agentPick = agentPick{
			input: input,
			names: []string{"claude", "codex", "grok", "opencode"},
			fresh: true,
		}
		m.setAgentPick("claude")
		if filter := os.Getenv("GATE_INBOX_SHOT_FILTER"); filter != "" {
			m.agentPick.input.SetValue(filter)
			m.agentPick.input.SetCursor(len(filter))
			m.agentPick.fresh = false
			m.snapAgentPick()
		}
	}
	if err := os.WriteFile(out, []byte(m.frame()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func shotModel() *Model { return shotModelAt(time.Now()) }

// shotModelAt is shotModel with its sessions stamped against now, for a test
// that pins m.clock: the rail draws ages against that clock.
func shotModelAt(now time.Time) *Model {
	sess := func(name, group, tool, st string, age time.Duration) store.Session {
		return store.Session{
			ID: name, Name: name, Group: group, Tool: tool, Status: st,
			Cwd: "/Users/someone/dev/api", CreatedAt: now.Add(-24 * time.Hour),
			LastStatusAt: now.Add(-age),
		}
	}
	sessions := []store.Session{
		sess("db-migrations", "", "opencode", status.Waiting, 3*time.Minute),
		sess("notes", "", "grok", status.Idle, 12*time.Minute),
		sess("auth-refresh", "backend", "claude", status.Finished, 2*time.Minute),
		sess("add-rate-limiting", "backend", "claude", status.Working, 41*time.Second),
		sess("ui-polish", "backend/web", "codex", status.Working, 6*time.Minute),
		sess("flaky-e2e", "backend/web", "claude", status.Errored, 22*time.Minute),
	}
	rows := []treeRow{
		{sess: sessions[0]},
		{sess: sessions[1]},
		{isGroup: true, group: "backend"},
		{depth: 1, sess: sessions[2]},
		{depth: 1, sess: sessions[3]},
		{isGroup: true, group: "backend/web", depth: 1},
		{depth: 2, sess: sessions[4]},
		{depth: 2, sess: sessions[5]},
	}
	m := &Model{
		width: 120, height: 34, mode: modeList, cursor: 4,
		sessions: sessions, rows: rows, collapsed: map[string]bool{},
		groupPaths: map[string]string{"backend": "/Users/someone/dev/api"},
		split:      splitState{ratio: defaultSplitRatio},
		agents:     agentStats{count: 4, cpu: 12, ram: 9, rss: 1_530_000_000},
		net:        netStats{rates: true, down: 9_400_000, up: 2_100_000},
		snap: sysstat.Snapshot{
			CPUOK: true, CPUPercent: 22,
			MemOK: true, MemPercent: 75, MemUsed: 12_100_000_000, MemTotal: 16_000_000_000,
			SwapOK: true, SwapPercent: 43, SwapUsed: 4_500_000_000, SwapTotal: 8_000_000_000, SwapCeiling: 8_000_000_000,
			DiskOK: true, DiskPercent: 88, DiskUsed: 400_000_000_000, DiskFree: 100_000_000_000, DiskTotal: 500_000_000_000,
			CPUTempOK: true, CPUTemp: 61, GPUTempOK: true, GPUTemp: 55,
		},
		preview: previewSample,
		proc:    sysstat.ProcStat{OK: true, CPUPercent: 4.2, RamPercent: 3.6, RSS: 612_000_000},
		procFor: "add-rate-limiting",
	}
	return m
}

const previewSample = "\x1b[38;5;110m◆\x1b[0m claude \x1b[38;5;240m·\x1b[0m add-rate-limiting\n" +
	"\n" +
	"\x1b[38;5;250m❯ Add a token bucket limiter to the public API\x1b[0m\n" +
	"\n" +
	"\x1b[38;5;240m●\x1b[0m Read(internal/api/router.go)\n" +
	"  \x1b[38;5;240m└\x1b[0m 214 lines\n" +
	"\n" +
	"\x1b[38;5;240m●\x1b[0m Edit(internal/api/limiter.go)\n" +
	"  \x1b[38;5;240m└\x1b[0m +48 −3\n" +
	"\n" +
	"\x1b[38;5;214m✳\x1b[0m Running tests… (14s · esc to interrupt)\n"

// A frame line wider than the terminal wraps, which pushes the whole
// layout down a row and tears the panels. A frame with more rows than the
// terminal loses its footer to the clamp. Both have to hold at every size
// the layout still makes sense at, including the width where the header
// swaps between the wordmark and its one-line form.
func TestFrameFitsTerminal(t *testing.T) {
	for _, width := range []int{80, 100, 120, 160, 200} {
		for _, height := range []int{24, 34, 50} {
			m := shotModel()
			m.width, m.height = width, height
			// View clamps and pads, which would hide a frame that is a row
			// short or a row long, so the raw frame is what gets measured.
			raw := strings.Split(m.viewListFrame(), "\n")
			if len(raw) != height {
				t.Errorf("%dx%d: frame paints %d rows", width, height, len(raw))
			}
			lines := strings.Split(m.frame(), "\n")
			for i, line := range lines {
				if got := ansi.StringWidth(line); got > width {
					t.Errorf("%dx%d: line %d is %d wide: %q", width, height, i, got, ansi.Strip(line))
				}
			}
		}
	}
}

func TestFocusedPaneHasRightBorder(t *testing.T) {
	for _, width := range []int{80, 120, 200} {
		for _, height := range []int{12, 24, 50} {
			for _, preview := range []string{"hello", strings.Repeat("hello\n", height)} {
				m := shotModel()
				m.width, m.height, m.mode = width, height, modeFocus
				m.preview = preview
				if preview == "hello" {
					m.preview = strings.Repeat("x", m.previewPaneWidth()-1) + "Z"
				}
				rows := strings.Split(ansi.Strip(m.frame()), "\n")
				if m.pane.box.width != m.previewPaneWidth() {
					t.Fatalf("painted width %d differs from tmux width %d", m.pane.box.width, m.previewPaneWidth())
				}
				top, bottom := m.pane.box.y-1, m.listChromeRows()+m.listBodyHeight()
				right := m.pane.box.x + m.pane.box.width
				if preview == "hello" && []rune(rows[m.pane.box.y])[right-1] != 'Z' {
					t.Fatal("border overwrote the last column of pane content")
				}
				// The rail sits to the right, so the ring's right upright is
				// the bleed column just short of the seam.
				if right != m.dividerX()-1 {
					t.Fatalf("pane ends at %d, want the bleed column %d", right, m.dividerX()-1)
				}
				for y := top; y <= bottom; y++ {
					wantLeft, wantRight := '│', '│'
					if y == top {
						wantLeft, wantRight = '╭', '╮'
					}
					if y == bottom {
						wantLeft, wantRight = '╰', '╯'
					}
					if got := []rune(rows[y])[0]; got != wantLeft {
						t.Fatalf("%dx%d row %d: left border = %q, want %q", width, height, y, got, wantLeft)
					}
					if got := []rune(rows[y])[right]; got != wantRight {
						t.Fatalf("%dx%d row %d: right border = %q, want %q", width, height, y, got, wantRight)
					}
				}
				for y, row := range rows {
					if got := ansi.StringWidth(row); got > width {
						t.Fatalf("row %d width %d exceeds %d", y, got, width)
					}
				}
				focusedWidth := m.previewPaneWidth()
				m.mode = modeList
				if m.previewPaneWidth() != focusedWidth {
					t.Fatal("unfocus changes tmux width")
				}
				if strings.Contains(ansi.Strip(m.frame()), "╮") {
					t.Fatal("focus border remains after unfocus")
				}
			}
		}
	}
}

// The pane's soft edges: the opening row bleeds down by half a cell, the
// closing row bleeds up by half, and every body row starts the rail with the
// ▌ half-block edge one column short of the seam. The end cells of the edge
// rows are the corners: the last is a foreground block so the window margin
// cannot inherit pane tone and smear past the corner, and the first is
// narrowed to the bleed's half width so the fill closes at the corner
// instead of jutting left. Both rows are drawn in block elements, the
// vocabulary of the rest of the frame; TestFrameStaysInWidelyDrawnGlyphs
// is what holds the seam out of Symbols for Legacy Computing.
func TestPaneSoftEdges(t *testing.T) {
	m := shotModel()
	rows := strings.Split(m.frame(), "\n")
	seam := m.dividerX()
	last := m.width - 1

	top := []rune(ansi.Strip(rows[(m.listChromeRows() - 1)]))
	bottom := []rune(ansi.Strip(rows[(m.listChromeRows()-1)+1+m.listBodyHeight()]))
	if top[last] != '▄' || bottom[last] != '▀' {
		t.Fatalf("edge rows should close with foreground blocks, got %q and %q",
			string(top[last]), string(bottom[last]))
	}
	for col := seam; col < last; col++ {
		if top[col] != '▀' {
			t.Fatalf("top edge col %d is %q, want ▀:\n%s", col, string(top[col]), string(top))
		}
		if bottom[col] != '▄' {
			t.Fatalf("bottom edge col %d is %q, want ▄:\n%s", col, string(bottom[col]), string(bottom))
		}
	}
	if top[seam-1] != '▛' || bottom[seam-1] != '▙' {
		t.Fatalf("edge rows should open on the bleed's half width, got %q and %q",
			string(top[seam-1]), string(bottom[seam-1]))
	}
	if top[seam-2] == '▀' || bottom[seam-2] == '▄' {
		t.Fatalf("the bleed should stop before the seam's edge column")
	}
	for i := (m.listChromeRows() - 1) + 1; i < (m.listChromeRows()-1)+1+m.listBodyHeight(); i++ {
		row := []rune(ansi.Strip(rows[i]))
		if cell := row[last]; cell != '█' {
			t.Fatalf("row %d: last column is %q, want █:\n%s", i, string(cell), string(row))
		}
		if cell := row[seam-1]; cell != '▌' && cell != '─' {
			t.Fatalf("row %d: edge column is %q, want ▌:\n%s", i, string(cell), string(row))
		}
		// The seam is fill, not a drawn line: the glyphs of the old line
		// seam appearing here mean a stale seam renderer shipped again.
		if cell := row[seam]; cell != ' ' && cell != '─' {
			t.Fatalf("row %d: seam column is %q, want pane fill:\n%s", i, string(cell), string(row))
		}
	}
}

// The rendered half of the font-coverage guard: every rune the corpus puts
// on screen has to be one widelyDrawnRunes vouches for. It began as a ban on
// Symbols for Legacy Computing alone, after the rail's opening seam — drawn
// in sextants — came back on the phone and on iPad as a band of replacement
// glyphs under the wordmark. One block was too narrow a rule: the inbox
// badge broke next, on a dingbat. Run over the golden corpus rather than one
// shot, because a narrow board takes a different path through the same rules.
func TestFrameStaysInWidelyDrawnGlyphs(t *testing.T) {
	for _, tc := range goldenCases() {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.build(t)
			// The preview panel is a capture of an agent's pane. Its glyphs
			// are that agent's, so they are exempted here rather than
			// vouched for; see assertWidelyDrawnExcept.
			foreign := map[rune]bool{}
			for _, r := range ansi.Strip(m.preview) {
				foreign[r] = true
			}
			for i, line := range strings.Split(m.frame(), "\n") {
				assertWidelyDrawnExcept(t, fmt.Sprintf("row %d", i), line, foreign)
			}
		})
	}
}

// Focused, the keyboard belongs to the agent: one tier with the keys the
// manager keeps, and the app-wide keys — which would go to the agent, not
// the manager — stay out.
func TestFooterInFocusMode(t *testing.T) {
	m := buildModel(t)
	m.mode = modeFocus
	footer := ansi.Strip(m.viewFooter())
	if !strings.Contains(footer, "Focused") {
		t.Fatalf("the tier should name the mode it describes:\n%s", footer)
	}
	if !strings.Contains(footer, "back to manager") {
		t.Fatalf("focus footer should carry the reserved keys:\n%s", footer)
	}
	if strings.Contains(footer, "navigate") || strings.Contains(footer, "View") {
		t.Fatalf("app-wide keys go to the agent while focused, so the tier must go:\n%s", footer)
	}
	// Blank rows below hold the list footer's height so focusing never
	// resizes the pane.
	if lines := strings.Split(strings.TrimRight(footer, "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("focus footer should be one row of keys, got %d:\n%s", len(lines), footer)
	}
	if strings.Contains(footer, "agent UI") {
		t.Fatalf("a plain focused pane should not offer mouse pass-through:\n%s", footer)
	}

	m.pane.mouse = true
	if footer := ansi.Strip(m.viewFooter()); strings.Contains(footer, "agent UI") {
		t.Fatalf("mouse pass-through lives in the key map now, not the footer:\n%s", footer)
	}
}

// The quick bar takes its rows from the painted preview alone: resizing the
// pane for it would make an agent drawing on the normal screen redraw its
// whole transcript, so the pane stays pinned and the view crops instead.
func TestQuickBarKeepsPaneHeight(t *testing.T) {
	m := buildModel(t)
	m.conversation = nil
	createSession(t, m, "sizer", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())
	sess := m.rows[m.cursor].sess
	pinned := m.previewPaneHeight()

	rows := make([]string, pinned+10)
	for i := range rows {
		rows[i] = fmt.Sprintf("line%03d", i+1)
	}
	m.preview = strings.Join(rows, "\n") + "\n"
	listed := paintedPreview(m)

	m.openQuickMode()
	if got := m.previewPaneHeight(); got != pinned {
		t.Fatalf("box height with the quick bar open = %d, want %d", got, pinned)
	}
	painted := paintedPreview(m)
	// The bar's rows come off the top of the view; the pane's live end stays.
	if oldest := rows[len(rows)-pinned]; !strings.Contains(listed, oldest) || strings.Contains(painted, oldest) {
		t.Fatalf("the quick bar should have cropped %s off the top:\n%s", oldest, painted)
	}
	if newest := rows[len(rows)-1]; !strings.Contains(painted, newest) {
		t.Fatalf("the quick bar hid the pane's live end (%s):\n%s", newest, painted)
	}
	m.applyCmd(t, m.refreshCmd())
	if got := windowHeight(t, sess.ID); got != pinned {
		t.Fatalf("pane height with the quick bar open = %d, want %d", got, pinned)
	}

	m.quick.active = false
	m.applyCmd(t, m.refreshCmd())
	if got := windowHeight(t, sess.ID); got != pinned {
		t.Fatalf("pane height after closing the quick bar = %d, want %d", got, pinned)
	}
}

func paintedPreview(m *Model) string {
	_, rightWidth := m.splitWidths()
	var painted strings.Builder
	for _, row := range m.contentLines(rightWidth, m.listBodyHeight()) {
		painted.WriteString(ansi.Strip(row.text) + "\n")
	}
	return painted.String()
}

// Every transient tier holds the list footer's height: the footer sets the
// preview box, and a box that moves resizes every session's pane, which
// costs an agent drawing on the normal screen a full transcript redraw.
func TestTransientFootersKeepListHeight(t *testing.T) {
	m := undecidedFleet(t, 1, 120, 40)
	m.version = "1.7.0"
	m.SetBuildCommit("5961a7cf")
	label := m.buildLabel()
	listed := lipgloss.Height(m.viewFooter())

	for _, tier := range []struct {
		name string
		open func()
	}{
		{"hotkeys", func() { m.quick.active = true }},
		{"resize", func() { m.split.resizeMode = true }},
		{"rename", func() { m.mode = modeRename }},
		{"focus", func() { m.mode = modeFocus }},
	} {
		tier.open()
		footer := ansi.Strip(m.viewFooter())
		if got := lipgloss.Height(footer); got != listed {
			t.Errorf("%s footer = %d rows, want %d", tier.name, got, listed)
		}
		lastLine := footer[strings.LastIndexByte(footer, '\n')+1:]
		if !strings.HasSuffix(lastLine, label) || textfmt.Width(lastLine) != m.width-1 {
			t.Errorf("%s footer should show %q at the bottom right, got %q", tier.name, label, lastLine)
		}
		m.quick.active, m.split.resizeMode, m.mode = false, false, modeList
	}
}

func TestFooterWithoutASelectedRow(t *testing.T) {
	m := buildModel(t)
	m.rows = nil
	if footer := ansi.Strip(m.viewFooter()); strings.TrimSpace(footer) != m.version {
		t.Fatalf("no row selected, want only the build version:\n%s", footer)
	}
}

// The footer names the build as its version and commit, right-aligned on its
// last line. As the width shrinks it gives up the commit first and the
// version last.
func TestFooterNamesTheBuildCommit(t *testing.T) {
	m := buildModel(t)
	m.rows = nil
	m.SetBuildCommit("5961a7cf")
	label := m.version + " · 5961a7cf"
	for _, tc := range []struct {
		width int
		want  string
	}{
		{120, label},
		// Two columns of gap and one spare: the narrowest the label fits.
		{textfmt.Width(label) + 3, label},
		{textfmt.Width(label) + 2, m.version},
		{textfmt.Width(m.version) + 2, ""},
	} {
		m.width = tc.width
		footer := ansi.Strip(m.viewFooter())
		if got := strings.TrimSpace(footer); got != tc.want {
			t.Fatalf("width %d: footer %q, want %q", tc.width, got, tc.want)
		}
		if tc.want != "" && textfmt.Width(footer) != tc.width-1 {
			t.Fatalf("width %d: label is not right-aligned: %q", tc.width, footer)
		}
	}
}

// A one-row footer has always given the version its room ahead of the row's
// keys. The commit beside it only takes room the keys were not using, so at
// every width the footer shows the keys the version alone would have left.
func TestOneRowFooterNeverCutsAKeyForTheCommit(t *testing.T) {
	m := undecidedFleet(t, 6, phoneCols, phoneRows)
	m.version = "1.7.0"
	const commit = "5961a7cf"
	full := m.version + " · " + commit
	if rows := m.legendRows(); rows != 1 {
		t.Fatalf("legend rows = %d, want the one-row footer", rows)
	}
	var sawFull, sawVersion bool
	for width := 20; width <= 200; width++ {
		m.width = width
		m.SetBuildCommit("")
		before := ansi.Strip(m.viewFooter())
		m.SetBuildCommit(commit)
		after := ansi.Strip(m.viewFooter())
		if !strings.Contains(before, "more") || strings.Contains(after, "\n") {
			t.Fatalf("width %d: not the one-row footer:\nwithout commit %q\nwith commit    %q", width, before, after)
		}
		keys, ok := strings.CutSuffix(after, full)
		if !ok {
			if after != before {
				t.Fatalf("width %d: without room for the commit the footer changed:\nwithout commit %q\nwith commit    %q", width, before, after)
			}
			sawVersion = sawVersion || strings.HasSuffix(before, m.version)
			continue
		}
		if want, _ := strings.CutSuffix(before, m.version); strings.TrimRight(keys, " ") != strings.TrimRight(want, " ") {
			t.Fatalf("width %d: the commit cost the row keys:\nwithout commit %q\nwith commit    %q", width, before, after)
		}
		if textfmt.Width(after) != width-1 {
			t.Fatalf("width %d: the label is not right-aligned: %q", width, after)
		}
		sawFull = true
	}
	if !sawFull || !sawVersion {
		t.Fatalf("the sweep never exercised both forms: full label %v, version alone %v", sawFull, sawVersion)
	}
}

func TestFooterTierFollowsTheCursor(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "legend", t.TempDir(), "")
	m.applyCmd(t, m.refreshCmd())

	for i, row := range m.rows {
		if !row.isGroup {
			m.cursor = i
			break
		}
	}
	if footer := ansi.Strip(m.viewFooter()); !strings.Contains(footer, "Session") {
		t.Fatalf("a session under the cursor should title the tier Session:\n%s", footer)
	}

	for i, row := range m.rows {
		if row.isGroup {
			m.cursor = i
			break
		}
	}
	footer := ansi.Strip(m.viewFooter())
	if !strings.Contains(footer, "Group") {
		t.Fatalf("a group under the cursor should title the tier Group:\n%s", footer)
	}
	if strings.Contains(footer, "fork") {
		t.Fatalf("a group cannot be forked, so the key should not be offered:\n%s", footer)
	}
}

// A toggle's label names what the key will do next, not the state it is
// already in, so the footer reads as an instruction.
func TestFooterTogglesNameTheNextAction(t *testing.T) {
	m := buildModel(t)
	// Wide enough that the row budget keeps every app-wide binding.
	m.width = 260
	dir := t.TempDir()
	if err := m.store.AddGroup("work", dir); err != nil {
		t.Fatalf("seed group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "toggles", dir, "work")
	m.applyCmd(t, m.refreshCmd())

	if footer := m.peekLegend(m.listBodyHeight()); !strings.Contains(footer, keyCapQuiet(m.tightCap(keymap.ContextList, keymap.StatusFilter), "attention")) {
		t.Fatalf("an open tree should offer the attention filter:\n%s", ansi.Strip(footer))
	}
	m.cycleStatusFilter()
	if footer := m.peekLegend(m.listBodyHeight()); !strings.Contains(footer, keyCapQuiet(m.tightCap(keymap.ContextList, keymap.StatusFilter), "show all")) {
		t.Fatalf("a filtered tree should offer the way back:\n%s", ansi.Strip(footer))
	}
	m.cycleStatusFilter()

	group := -1
	for i, row := range m.rows {
		if row.isGroup && !row.isRoot() {
			group = i
			break
		}
	}
	if group < 0 {
		t.Fatalf("the fixture should list a group to fold, rows: %v", m.groupRowPaths())
	}
	m.cursor = group
	m.toggleCollapse()
	if footer := m.viewFooter(); !strings.Contains(footer, keyCap("↵", "unfold")) {
		t.Fatalf("a collapsed group should offer unfolding:\n%s", ansi.Strip(footer))
	}

	m.showArchived = true
	bindTestKey(t, m, keymap.ArchivedView, "t")
	if legend := m.peekLegend(m.listBodyHeight()); !strings.Contains(legend, keyCapQuiet("t", "back to active")) {
		t.Fatalf("the archived view should offer the way back:\n%s", ansi.Strip(legend))
	}
}

// Skip is the same gesture in both modes -- "." on the list, "alt+." in a
// pane -- so both footers name it: a key nobody can find is a key nobody
// uses on purpose and somebody eventually hits by accident.
func TestFootersNameSkipInBothModes(t *testing.T) {
	m := buildModel(t)
	liveTriageFleet(t, m, map[string]string{
		"ask":  status.Waiting,
		"busy": status.Working,
	})
	m.rebuildRows()

	m.selectSessionRow(t, "ask")
	if footer := ansi.Strip(m.viewFooter()); !strings.Contains(footer, "skip") ||
		!strings.Contains(footer, m.tightCap(keymap.ContextList, keymap.Dismiss)) {
		t.Fatalf("the list footer does not offer the skip key on a waiting session:\n%s", footer)
	}

	// A working session has nothing to skip, so the key stays off the
	// footer rather than offering a press that would only refuse it.
	m.selectSessionRow(t, "busy")
	if footer := ansi.Strip(m.viewFooter()); strings.Contains(footer, "skip") {
		t.Fatalf("the list footer offers skip on a working session:\n%s", footer)
	}

	m.enterFocusOn(t, "ask")
	footer := ansi.Strip(m.viewFooter())
	if key := m.fullCap(keymap.ContextFocus, keymap.Dismiss); key == "" ||
		!strings.Contains(footer, key) || !strings.Contains(footer, "skip") {
		t.Fatalf("the focused footer does not offer the skip key:\n%s", footer)
	}
}
