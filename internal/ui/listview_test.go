// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/sysstat"
)

func TestComputerLinesTemperatures(t *testing.T) {
	cases := []struct {
		name string
		snap sysstat.Snapshot
		want string
	}{
		{
			name: "cpu and gpu",
			snap: sysstat.Snapshot{CPUTempOK: true, CPUTemp: 61, GPUTempOK: true, GPUTemp: 55},
			want: "temp cpu 61°C gpu 55°C",
		},
		{
			name: "soc alone",
			snap: sysstat.Snapshot{SoCTempOK: true, SoCTemp: 60.4},
			want: "temp soc 60°C",
		},
		{
			name: "no sensors",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{width: 120, height: 34, snap: tc.snap}
			var temp string
			for _, line := range m.computerLines(40) {
				plain := strings.TrimSpace(ansi.Strip(line))
				if strings.HasPrefix(plain, "temp") {
					temp = strings.Join(strings.Fields(plain), " ")
				}
			}
			if tc.want == "" {
				if temp != "" {
					t.Fatalf("expected no temp row, got %q", temp)
				}
				return
			}
			if temp != tc.want {
				t.Fatalf("temp row = %q, want %q", temp, tc.want)
			}
		})
	}
}

func TestComputerLinesBattery(t *testing.T) {
	cases := []struct {
		name string
		snap sysstat.Snapshot
		want string
	}{
		{
			name: "discharging",
			snap: sysstat.Snapshot{BatteryOK: true, BatteryPercent: 84},
			want: "batt " + strings.Repeat("━", 10) + " 84%",
		},
		{
			name: "charging",
			snap: sysstat.Snapshot{BatteryOK: true, BatteryPercent: 50, BatteryCharging: true},
			want: "batt " + strings.Repeat("━", 10) + " 50% charging",
		},
		{
			name: "no battery",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{width: 120, height: 34, snap: tc.snap}
			var batt string
			for _, line := range m.computerLines(40) {
				plain := strings.TrimSpace(ansi.Strip(line))
				if strings.HasPrefix(plain, "batt") {
					batt = strings.Join(strings.Fields(plain), " ")
				}
			}
			if tc.want == "" {
				if batt != "" {
					t.Fatalf("expected no battery row, got %q", batt)
				}
				return
			}
			if batt != tc.want {
				t.Fatalf("battery row = %q, want %q", batt, tc.want)
			}
		})
	}
}

// A battery gauge colors off how empty it is, the opposite of every other
// meter: low charge should read as alarming, a full battery as calm.
func TestGaugeInvertFlipsTheColorRamp(t *testing.T) {
	lowCharge := sgrOf(gauge(5, 10, true))
	highUsage := sgrOf(gauge(95, 10, false))
	if lowCharge != highUsage {
		t.Fatalf("5%% inverted = %q, want the same alarm color as 95%% uninverted %q", lowCharge, highUsage)
	}

	highCharge := sgrOf(gauge(95, 10, true))
	lowUsage := sgrOf(gauge(5, 10, false))
	if highCharge != lowUsage {
		t.Fatalf("95%% inverted = %q, want the same calm color as 5%% uninverted %q", highCharge, lowUsage)
	}

	if lowCharge == highCharge {
		t.Fatal("low and high battery charge rendered the same color")
	}
}

// The separator carries its own reset, so a reading cannot inherit color.
func TestTemperatureReadingsEachKeepTheirColor(t *testing.T) {

	row := tempReadings(sysstat.Snapshot{CPUTempOK: true, CPUTemp: 61, GPUTempOK: true, GPUTemp: 55})
	want := sgrOf(valueStyle.Render("x"))
	for _, reading := range []string{"cpu 61°C", "gpu 55°C"} {
		before, _, found := strings.Cut(row, reading)
		if !found {
			t.Fatalf("row %q is missing %q", row, reading)
		}
		if got := lastSGR(before); got != want {
			t.Fatalf("%q renders under %q, want %q", reading, got, want)
		}
	}
}

func lastSGR(s string) string {
	idx := strings.LastIndex(s, "\x1b[")
	if idx < 0 {
		return ""
	}
	code, _, _ := strings.Cut(s[idx+2:], "m")
	return code
}

func TestGroupRowRendersGroupPane(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("create group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "api-agent", dir, "backend")
	for i, row := range m.rows {
		if row.isGroup && row.group == "backend" {
			m.cursor = i
		}
	}

	detail := ansi.Strip(strings.Join(detailText(m.sessionDetailLines(60)), "\n"))
	if !strings.Contains(detail, filepath.Base(dir)) {
		t.Fatalf("group detail missing path %q:\n%s", dir, detail)
	}
	if !strings.Contains(detail, "1 agent") {
		t.Fatalf("group detail missing agent count:\n%s", detail)
	}

	agents := ansi.Strip(m.viewGroupAgents("backend", 112, 10))
	if !strings.Contains(agents, "api-agent") {
		t.Fatalf("agents list missing session:\n%s", agents)
	}

	inherited := ansi.Strip(strings.Join(m.groupDetailLines("backend/sub", spaces(railInset), 90), "\n"))
	if !strings.Contains(inherited, filepath.Base(dir)) || !strings.Contains(inherited, "inherited") {
		t.Fatalf("subgroup should inherit the ancestor path:\n%s", inherited)
	}
}

func TestArchivedViewShowsOnlyArchivedSessions(t *testing.T) {
	m := buildModel(t)
	dir := t.TempDir()
	createSession(t, m, "live-one", dir, "")
	createSession(t, m, "old-one", dir, "")

	m.selectSessionRow(t, "old-one")
	m.archiveSelected()
	_, cmd := m.handleConfirmKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m.applyCmd(t, cmd)

	if names := sessionNames(m); len(names) != 1 || names[0] != "live-one" {
		t.Fatalf("active view = %v want [live-one]", names)
	}

	m.showArchived = true
	m.applyCmd(t, m.refreshCmd())
	if names := sessionNames(m); len(names) != 1 || names[0] != "old-one" {
		t.Fatalf("archived view = %v want [old-one]", names)
	}
}

func railText(t *testing.T, m *Model) []string {
	t.Helper()
	return railTextAt(m, 60)
}

func railTextAt(m *Model, width int) []string {
	var out []string
	for _, line := range m.entryLines(m.rows, 0, width, 20) {
		out = append(out, strings.TrimRight(ansi.Strip(line.text), " "))
	}
	return out
}

func lineWith(t *testing.T, lines []string, want string) int {
	t.Helper()
	for i, line := range lines {
		if strings.Contains(line, want) {
			return i
		}
	}
	t.Fatalf("no rail line carrying %q:\n%s", want, strings.Join(lines, "\n"))
	return -1
}

// Compact keeps a session on one line; comfortable moves its meta to a
// second line under the name, and the choice persists.
func TestSettingsTogglesListDensity(t *testing.T) {
	m := buildModel(t)
	createSession(t, m, "alpha", t.TempDir(), "")
	m.selectSessionRow(t, "alpha")

	lines := railText(t, m)
	head := lineWith(t, lines, "alpha")
	if !strings.Contains(lines[head], "cld") {
		t.Fatalf("compact row should carry its meta inline: %q", lines[head])
	}
	if got := m.entryHeight(m.rows[0]); got != 1 {
		t.Fatalf("compact entry height = %d want 1", got)
	}

	m.openSettings()
	if m.settings.comfortableRows {
		t.Fatal("settings should open on compact by default")
	}
	for i := 0; i < settingsFieldDensity; i++ {
		m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if m.settings.field != settingsFieldDensity {
		t.Fatalf("stepping down should reach the density field, got %d", m.settings.field)
	}
	if card := ansi.Strip(m.viewSettings()); !strings.Contains(card, "list density") {
		t.Fatalf("settings card has no density row:\n%s", card)
	}
	m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if card := ansi.Strip(m.viewSettings()); !strings.Contains(card, "comfortable") {
		t.Fatalf("toggled card does not read comfortable:\n%s", card)
	}
	m.handleSettingsKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.comfortableRows {
		t.Fatal("model did not pick up the comfortable density")
	}
	if !storedComfortableRows(m.store) {
		t.Fatal("comfortable density did not persist")
	}
	if got := m.entryHeight(m.rows[0]); got != 2 {
		t.Fatalf("comfortable entry height = %d want 2", got)
	}

	lines = railText(t, m)
	head = lineWith(t, lines, "alpha")
	if strings.Contains(lines[head], "cld") {
		t.Fatalf("comfortable name line should not carry meta: %q", lines[head])
	}
	if head+1 >= len(lines) {
		t.Fatalf("comfortable row has no meta line:\n%s", strings.Join(lines, "\n"))
	}
	meta := lines[head+1]
	if !strings.Contains(meta, "cld") || !strings.Contains(meta, statusLabel(m.rows[0].sess.Status)) {
		t.Fatalf("meta line = %q", meta)
	}
	metaContent := strings.Replace(meta, selectionBorder.Left, " ", 1)
	if indent := len(metaContent) - len(strings.TrimLeft(metaContent, " ")); indent < railInset+2 {
		t.Fatalf("meta line should sit under the name, indent = %d: %q", indent, meta)
	}
}

// Groups follow the same density so the list keeps one rhythm.
func TestComfortableGroupRowStacks(t *testing.T) {
	m := buildModel(t)
	m.comfortableRows = true
	m.openGroupForm()
	m.groupForm.name.SetValue("fleet")
	if _, _ = m.submitGroupForm(); m.errBar.text != "" {
		t.Fatalf("create group: %q", m.errBar.text)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "beta", t.TempDir(), "fleet")

	lines := railText(t, m)
	head := lineWith(t, lines, "fleet")
	if head+1 >= len(lines) || strings.TrimSpace(lines[head+1]) == "" {
		t.Fatalf("group row has no meta line:\n%s", strings.Join(lines, "\n"))
	}
}

// A rail too short for the counters keeps the selected entry whole: a
// two-line row trimmed to one reads as a compact row that lost its meta.
func TestComfortableRowSurvivesShortRail(t *testing.T) {
	m := buildModel(t)
	m.comfortableRows = true
	for _, name := range []string{"one", "two", "three", "four"} {
		createSession(t, m, name, t.TempDir(), "")
	}
	m.selectSessionRow(t, "three")

	lines := m.entryLines(m.rows, 0, 60, 2)
	if len(lines) != 2 {
		t.Fatalf("entry lines = %d want 2", len(lines))
	}
	head := lineWith(t, []string{ansi.Strip(lines[0].text), ansi.Strip(lines[1].text)}, "three")
	if head != 0 {
		t.Fatalf("selected entry should start the window, got line %d", head)
	}
	meta := ansi.Strip(lines[1].text)
	if !strings.Contains(meta, "cld") {
		t.Fatalf("selected entry lost its meta line: %q", meta)
	}
}

// A nested entry's second line carries its ancestors' branches straight
// down, so the tree column has no gap between an entry and the next.
func TestComfortableMetaLineKeepsTreeGuides(t *testing.T) {
	m := buildModel(t)
	m.comfortableRows = true
	m.openGroupForm()
	m.groupForm.name.SetValue("outer")
	if _, _ = m.submitGroupForm(); m.errBar.text != "" {
		t.Fatalf("create outer group: %q", m.errBar.text)
	}
	m.applyCmd(t, m.refreshCmd())
	m.selectGroupRow(t, "outer")
	m.openGroupForm()
	m.groupForm.name.SetValue("inner")
	if _, _ = m.submitGroupForm(); m.errBar.text != "" {
		t.Fatalf("create inner group: %q", m.errBar.text)
	}
	m.applyCmd(t, m.refreshCmd())
	createSession(t, m, "nested", t.TempDir(), "outer/inner")
	createSession(t, m, "sibling", t.TempDir(), "outer")

	lines := railText(t, m)
	head := lineWith(t, lines, "sibling")
	if head+1 >= len(lines) {
		t.Fatalf("entry has no meta line:\n%s", strings.Join(lines, "\n"))
	}
	name, meta := lines[head], lines[head+1]
	nameRunes, metaRunes := []rune(name), []rune(meta)
	guideAt := -1
	for i, r := range nameRunes {
		if r == '├' {
			guideAt = i
			break
		}
	}
	if guideAt < 0 {
		t.Fatalf("entry has no branch connector: %q\n%s", name, strings.Join(lines, "\n"))
	}
	if len(metaRunes) <= guideAt || metaRunes[guideAt] != '│' {
		t.Fatalf("meta line breaks the guide column at %d:\n%q\n%q", guideAt, name, meta)
	}
}

// A message waiting for a session is marked on its row in either density,
// and on no row that has nothing waiting.
func TestInboxBadgeRidesTheRowWithMessages(t *testing.T) {
	for _, comfortable := range []bool{false, true} {
		m := shotModel()
		m.comfortableRows = comfortable
		m.queuedMessages = map[string]int{"add-rate-limiting": 2}

		rows := railText(t, m)
		badged := lineWith(t, rows, "add-rate-limiting")
		if !strings.Contains(rows[badged], "»2") {
			t.Fatalf("comfortable=%v: row lost its badge: %q", comfortable, rows[badged])
		}
		for i, row := range rows {
			if i != badged && strings.Contains(row, "»") {
				t.Errorf("comfortable=%v: line %d wears a badge it has no messages for: %q",
					comfortable, i, row)
			}
		}
	}
}

// A session nobody has written to renders exactly as it did before the
// badge existed: no glyph, and not one cell of padding.
func TestRowsWithoutMessagesRenderUnchanged(t *testing.T) {
	bare := railText(t, shotModel())
	badged := shotModel()
	badged.queuedMessages = map[string]int{"add-rate-limiting": 2}
	marked := railText(t, badged)

	if len(bare) != len(marked) {
		t.Fatalf("badge changed the row count: %d then %d", len(bare), len(marked))
	}
	at := lineWith(t, marked, "»2")
	for i := range bare {
		if i != at && bare[i] != marked[i] {
			t.Errorf("line %d moved for a badge it does not carry:\n%q\n%q", i, bare[i], marked[i])
		}
	}
	for _, row := range bare {
		if strings.Contains(row, "»") {
			t.Errorf("a rail with no queued messages drew a badge: %q", row)
		}
	}
}

// A rail too narrow for the whole row gives up the tool and the age before
// the badge: those readings are on the row beside it, a waiting message is
// nowhere else.
func TestInboxBadgeOutlivesTheRowMeta(t *testing.T) {
	for _, width := range []int{28, 30, 36, 44, 60} {
		m := shotModel()
		m.queuedMessages = map[string]int{"add-rate-limiting": 2}

		for _, line := range m.entryLines(m.rows, 0, width, 20) {
			if got := ansi.StringWidth(line.text); got > width {
				t.Errorf("width %d: rail line is %d wide: %q", width, got, ansi.Strip(line.text))
			}
		}
		rows := railTextAt(m, width)
		row := rows[lineWith(t, rows, "»2")]
		if !strings.Contains(row, "add-rate-limiting") {
			t.Errorf("width %d: the badge cost the name: %q", width, row)
		}
	}

	m := shotModel()
	m.queuedMessages = map[string]int{"add-rate-limiting": 2}
	rows := railTextAt(m, 30)
	row := rows[lineWith(t, rows, "»2")]
	if strings.Contains(row, "ago") {
		t.Fatalf("30 columns still fit the age, so the row shed nothing: %q", row)
	}
}

func TestRootRowLeadsTheList(t *testing.T) {
	m := shotModel()
	m.rebuildRows()
	if len(m.rows) == 0 {
		t.Fatal("no rows, want root")
	}
	if !m.rows[0].isRoot() {
		t.Fatalf("first row is %+v, want root", m.rows[0])
	}
	// Its sessions stay flat rather than nesting under it.
	for _, row := range m.rows[1:] {
		if !row.isGroup && row.sess.Group == "" && row.depth != 0 {
			t.Fatalf("ungrouped session %q nested at depth %d", row.sess.Name, row.depth)
		}
	}
	if !strings.Contains(ansi.Strip(m.frame()), "root") {
		t.Fatal("root row is not painted")
	}
}

// Root is not a stored group, so group edits refuse it rather than running
// against an empty path.
func TestRootRowRefusesGroupEdits(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*Model)
	}{
		{"rename", func(m *Model) { m.openRename() }},
		{"archive", func(m *Model) { m.archiveSelected() }},
		{"reorder", func(m *Model) { m.reorderSelected(1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := shotModel()
			m.rebuildRows()
			m.cursor = 0
			tc.run(m)
			if m.errBar.text == "" {
				t.Fatal("no message explaining the refusal")
			}
			if m.mode != modeList {
				t.Fatalf("mode changed to %v", m.mode)
			}
			if m.confirm.label != "" {
				t.Fatalf("a confirmation was staged: %q", m.confirm.label)
			}
		})
	}
}

// Root's rollup counts top-level sessions, not the whole tree.
func TestRootRollupCountsUngroupedOnly(t *testing.T) {
	m := shotModel()
	counts := m.groupStatusCounts(rootGroup)
	total := 0
	for _, n := range counts {
		total += n
	}
	ungrouped := 0
	for _, sess := range m.sessions {
		if sess.Group == "" {
			ungrouped++
		}
	}
	if total != ungrouped {
		t.Fatalf("root rollup counts %d sessions, want %d ungrouped", total, ungrouped)
	}
}

// A launch opens on a session, not on root's rollup.
func TestCursorSkipsRootOnFirstBuild(t *testing.T) {
	m := shotModel()
	m.cursor = 0
	m.rebuildRows()
	if len(m.rows) < 2 {
		t.Fatalf("want root and a row below it, got %d rows", len(m.rows))
	}
	if m.rows[m.cursor].isRoot() {
		t.Fatal("cursor parked on root with rows available below it")
	}
	// With nothing but root to land on, it is the selection.
	bare := shotModel()
	bare.sessions, bare.rows, bare.cursor = nil, nil, 0
	bare.rebuildRows()
	if len(bare.rows) != 1 || !bare.rows[0].isRoot() || bare.cursor != 0 {
		t.Fatalf("empty list should rest on root, got %d rows cursor %d", len(bare.rows), bare.cursor)
	}
}

// Root reads quieter than the groups the user named.
func TestRootRowIsDimmerThanNamedGroups(t *testing.T) {
	// The suite's default Ascii profile strips every color sequence.

	m := shotModel()
	m.rebuildRows()
	if len(m.rows) == 0 {
		t.Fatal("no rows, want root")
	}
	root := m.renderTreeRow(m.rows[0], false, 40, 0, panelHex())
	dimmed := strings.TrimPrefix(fgSeq(mix(current.Accent2, current.Subtle, 0.5)), "\x1b[")
	if !strings.Contains(root, dimmed) {
		t.Fatalf("root is not painted in the dimmed tone: %q", root)
	}
	if accent := strings.TrimPrefix(fgSeq(current.Accent2), "\x1b["); strings.Contains(root, accent) {
		t.Fatalf("root still carries the group accent: %q", root)
	}
}

// Root pins a row at the top, which must not stand in for having sessions:
// an empty list still says so.
func TestEmptyListKeepsItsGuidance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(*Model)
		wantText string
		// A search drops every group row, root's rollup with them, so the
		// query that matched nothing has only its guidance to show.
		wantRoot bool
	}{
		{"no sessions", func(m *Model) {}, "no sessions yet", true},
		{"no matches", func(m *Model) { m.search = "nothing-matches-this" }, "no matches", false},
		{"nothing archived", func(m *Model) { m.showArchived = true }, "nothing archived", true},
		{"nothing needs attention", func(m *Model) { m.statusFilter = statusFilterAttention }, "nothing needs attention", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := shotModel()
			m.sessions, m.rows = nil, nil
			tc.setup(m)
			m.rebuildRows()
			rail := ansi.Strip(strings.Join(splitLines(joinContentText(m.railLines(40, 20))), "\n"))
			if !strings.Contains(rail, tc.wantText) {
				t.Fatalf("rail is missing %q:\n%s", tc.wantText, rail)
			}
			if got := strings.Contains(rail, "root"); got != tc.wantRoot {
				t.Fatalf("root row in the rail = %v, want %v:\n%s", got, tc.wantRoot, rail)
			}
		})
	}
}

func joinContentText(lines []contentLine) string {
	var out []string
	for _, line := range lines {
		out = append(out, line.text)
	}
	return strings.Join(out, "\n")
}

// Root is pinned first, so it can never be the sibling a top-level group
// swaps with; parentGroup("") is "" too, which would otherwise match.
func TestReorderSkipsRootAsSibling(t *testing.T) {
	m := shotModel()
	m.rebuildRows()
	var groupRow, index = treeRow{}, -1
	for i, row := range m.rows {
		if row.isGroup && !row.isRoot() && parentGroup(row.group) == "" {
			groupRow, index = row, i
			break
		}
	}
	if index < 0 {
		t.Fatal("no top-level group row to test with")
	}
	m.cursor = index
	if target, ok := m.visibleReorderTarget(groupRow, -1); ok && target.isRoot() {
		t.Fatalf("root matched as a reorder sibling of %q", groupRow.group)
	}
}

// sgrOf returns the color sequence a style emits under the active profile,
// so contrast assertions track the live theme instead of a hardcoded index.
func sgrOf(rendered string) string {
	_, seq, found := strings.Cut(rendered, "\x1b[")
	if !found {
		return ""
	}
	code, _, _ := strings.Cut(seq, "m")
	return code
}

func TestSelectedRowMetaUsesBrightNotSubtle(t *testing.T) {

	m := &Model{}
	entry := treeRow{
		sess: store.Session{
			ID:        "s1",
			Name:      "demo-session",
			Tool:      "grok",
			Status:    status.Finished,
			CreatedAt: time.Now().Add(-3 * time.Hour),
		},
	}
	selected := m.renderTreeRow(entry, true, 80, 0, selectedHex())
	unselected := m.renderTreeRow(entry, false, 80, 0, panelHex())

	if !strings.Contains(selected, "\x1b[") {
		t.Fatal("selected row has no SGR; color profile not active")
	}
	subtleSeq := sgrOf(subtleStyle.Render("x"))
	brightSeq := sgrOf(lipgloss.NewStyle().Foreground(colorBright).Render("x"))
	if strings.Contains(selected, subtleSeq) {
		t.Fatalf("selected row still uses the subtle fg %q:\n%q", subtleSeq, selected)
	}
	if !strings.Contains(unselected, subtleSeq) {
		t.Fatalf("unselected row should use the subtle fg %q:\n%q", subtleSeq, unselected)
	}
	if !strings.Contains(selected, brightSeq) {
		t.Fatalf("selected row missing the bright reapply fg %q:\n%q", brightSeq, selected)
	}
	if !strings.Contains(selected, " · grok") {
		t.Fatalf("selected missing meta text:\n%q", selected)
	}
}

// A spawn hands its agent the rename directive, so the row stands in for
// the generated name until the agent answers, and settles on the generated
// one as soon as that answer can no longer come.
func TestSessionRowStandsInForAnAwaitedName(t *testing.T) {
	const generated = "claude-ab12"
	now := time.Now()
	for _, tc := range []struct {
		name    string
		sess    store.Session
		awaited bool
		want    string
	}{
		{
			name:    "waiting on the agent",
			sess:    store.Session{ID: "s1", Name: generated, Tool: "claude", Status: status.Starting, CreatedAt: now},
			awaited: true,
			want:    namePlaceholder,
		},
		{
			name:    "rename landed",
			sess:    store.Session{ID: "s1", Name: "row-placeholder", Tool: "claude", Status: status.Working, CreatedAt: now},
			awaited: true,
			want:    "row-placeholder",
		},
		{
			name:    "pane died before renaming",
			sess:    store.Session{ID: "s1", Name: generated, Tool: "claude", Status: status.Dead, CreatedAt: now},
			awaited: true,
			want:    generated,
		},
		{
			name:    "grace ran out",
			sess:    store.Session{ID: "s1", Name: generated, Tool: "claude", Status: status.Working, CreatedAt: now.Add(-renameGrace - time.Second)},
			awaited: true,
			want:    generated,
		},
		{
			name: "no directive was sent",
			sess: store.Session{ID: "s1", Name: generated, Tool: "claude", Status: status.Starting, CreatedAt: now},
			want: generated,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{}
			if tc.awaited {
				m.awaitedRenames = map[string]awaitedRename{tc.sess.ID: {generated: generated}}
			}
			row := ansi.Strip(m.renderTreeRow(treeRow{sess: tc.sess}, false, 80, 0, panelHex()))
			if !strings.Contains(row, tc.want) {
				t.Fatalf("row is missing %q:\n%s", tc.want, row)
			}
			if tc.want != generated && strings.Contains(row, generated) {
				t.Fatalf("row still shows the generated name:\n%s", row)
			}
			if tc.want == namePlaceholder {
				return
			}
			if strings.Contains(row, namePlaceholder) {
				t.Fatalf("row still stands in for a name it has:\n%s", row)
			}
			if _, still := m.awaitedRenames[tc.sess.ID]; still {
				t.Fatal("a wait that is over should drop what it was holding")
			}
		})
	}
}

// The rail row is not the only place a name is printed, and the roster sits
// beside it in the same frame, so every reading of a session stands in for
// the awaited name together.
func TestEveryReadingOfASessionStandsInForAnAwaitedName(t *testing.T) {
	m := buildModel(t)
	enableNamingPrompts(m)
	dir := t.TempDir()
	if err := m.store.CreateGroup("backend", dir); err != nil {
		t.Fatalf("create group: %v", err)
	}
	m.applyCmd(t, m.refreshCmd())
	const generated = "claude-ab12"
	if err := m.spawnSession("claude", generated, dir, "backend", "do things", true); err != nil {
		t.Fatalf("spawn: %v", err)
	}

	type reading struct{ where, text string }
	m.selectGroupRow(t, "backend")
	readings := []reading{{"roster", ansi.Strip(m.viewGroupAgents("backend", 112, 10))}}
	m.selectSessionRow(t, generated)
	m.openQuickMode()
	readings = append(readings, reading{"hotkey menu", ansi.Strip(m.viewQuickBar(112, quickBarMaxRows))})

	// The prompt the spawn was given is what every reading wears until the
	// agent answers with a name of its own.
	const standIn = "do things"
	for _, shown := range readings {
		if strings.Contains(shown.text, generated) {
			t.Errorf("%s shows the generated name:\n%s", shown.where, shown.text)
		}
		if !strings.Contains(shown.text, standIn) {
			t.Errorf("%s does not stand in for the awaited name:\n%s", shown.where, shown.text)
		}
	}
}

// A content separator stops at the pane's edge instead of crossing the seam.
func TestContentRuleStopsAtSeam(t *testing.T) {
	m := shotModel()
	seam := m.dividerX()
	rows := strings.Split(m.frame(), "\n")
	start, end := m.bodyYRange()

	crossings := 0
	for i := start; i < end; i++ {
		row := []rune(ansi.Strip(rows[i]))
		contentRule := row[seam-2] == '─'
		railRule := row[seam+2] == '─'
		if contentRule && !railRule && row[seam] == '─' {
			t.Fatalf("row %d: content rule crosses the seam:\n%s", i, string(row))
		}
		if railRule && row[seam] == '─' {
			crossings++
		}
	}
	// The rail's own rule still runs the width of its pane, seam included.
	if crossings == 0 {
		t.Fatal("no rail rule crossed the seam; the pane's own rules should")
	}
}

// Whatever the cursor is on has to be on screen. A window that reserves
// room for one overflow indicator but paints two loses a row at the bottom,
// and the row it loses is the one the cursor just moved to.
func TestRailCursorAlwaysPainted(t *testing.T) {
	now := time.Now()
	sessions := make([]store.Session, 40)
	rows := make([]treeRow, len(sessions))
	for i := range sessions {
		name := fmt.Sprintf("session-%02d", i)
		sessions[i] = store.Session{
			ID: name, Name: name, Tool: "claude", Status: status.Idle,
			CreatedAt: now, LastStatusAt: now,
		}
		rows[i] = treeRow{sess: sessions[i]}
	}

	for _, size := range []struct{ w, h int }{{80, 16}, {100, 24}, {120, 30}, {160, 44}} {
		for _, cursor := range []int{0, 1, len(rows) / 2, len(rows) - 2, len(rows) - 1} {
			m := &Model{
				width: size.w, height: size.h, mode: modeList,
				sessions: sessions, rows: rows, cursor: cursor,
				collapsed: map[string]bool{}, split: splitState{ratio: defaultSplitRatio},
			}
			view := ansi.Strip(m.frame())
			if !strings.Contains(view, sessions[cursor].Name) {
				t.Errorf("%dx%d cursor=%d: %q is selected but never painted:\n%s",
					size.w, size.h, cursor, sessions[cursor].Name, view)
			}
		}
	}
}

// Every filter the list is under names itself over the list, beside the key
// that lifts it, and the header stops repeating them.
func TestFilterBadgesStackOverTheList(t *testing.T) {
	m := shotModel()
	m.width, m.height = 120, 40
	m.showArchived, m.hideEmptyGroups = true, true
	m.statusFilter = statusFilterAttention
	rail := ansi.Strip(railLinesText(m.railLines(36, m.listBodyHeight())))
	var painted []string
	for _, line := range strings.Split(rail, "\n") {
		if strings.TrimSpace(line) != "" {
			painted = append(painted, line)
		}
	}
	want := [][2]string{
		{"ARCHIVED", m.hintKey(keymap.ContextList, keymap.ArchivedView) + " back to active"},
		{"ATTENTION", m.hintKey(keymap.ContextList, keymap.StatusFilter) + " show all"},
	}
	if len(painted) < len(want) {
		t.Fatalf("rail painted %d lines, want the %d badges first:\n%s", len(painted), len(want), rail)
	}
	for i, badge := range want {
		line := painted[i]
		if !strings.Contains(line, badge[0]) || !strings.Contains(line, badge[1]) {
			t.Errorf("rail line %d = %q, want %q beside %q", i, line, badge[0], badge[1])
		}
	}
}

func TestHideEmptyBadgeBelongsToTheActiveRail(t *testing.T) {
	m := shotModel()
	m.width, m.height = 120, 40
	m.hideEmptyGroups = true
	for _, tc := range []struct {
		archived bool
		want     bool
	}{{false, true}, {true, false}} {
		m.showArchived = tc.archived
		rail := ansi.Strip(railLinesText(m.railLines(36, m.listBodyHeight())))
		if got := strings.Contains(rail, "HIDE EMPTY"); got != tc.want {
			t.Errorf("showArchived=%v: HIDE EMPTY painted = %v, want %v:\n%s", tc.archived, got, tc.want, rail)
		}
	}
}

// blankCapture is what tmux hands back for a session whose agent has not
// painted yet: one empty row per pane line, not an empty capture.
const blankCapture = "\n\n\n\n\n\n\n\n\n\n"

func previewModel(sessionStatus, preview string) *Model {
	return &Model{
		width: 120, height: 40, mode: modeList, preview: preview,
		rows: []treeRow{{sess: store.Session{ID: "boot", Name: "boot", Status: sessionStatus}}},
	}
}

func previewText(m *Model) string {
	var out []string
	for _, line := range m.previewLines(80, 12, "  ") {
		out = append(out, ansi.Strip(line.text))
	}
	return strings.Join(out, "\n")
}

// A launching agent paints nothing for a while, and the blank block that
// leaves reads as a broken session; the preview says it is coming up. The
// blank rows are still the session's pane, so they stay hit-testable.
func TestPreviewShowsLoaderWhileSessionStarts(t *testing.T) {
	m := previewModel(status.Starting, blankCapture)
	if got := previewText(m); !strings.Contains(got, "starting up") {
		t.Fatalf("preview should carry the launch loader, got %q", got)
	}
	if !m.pane.box.ok || m.pane.box.height != len(paneExact(blankCapture, 12, 80, -1)) {
		t.Fatalf("the loader must not cost the pane its geometry, box = %+v", m.pane.box)
	}
}

// With no capture at all there are no pane rows to ride, so the loader
// stands in for the empty-preview line.
func TestPreviewShowsLoaderBeforeTheFirstCapture(t *testing.T) {
	m := previewModel(status.Starting, "")
	got := previewText(m)
	if !strings.Contains(got, "starting up") {
		t.Fatalf("preview should carry the launch loader, got %q", got)
	}
	if strings.Contains(got, "(no output yet)") {
		t.Fatalf("a starting session should not read as empty, got %q", got)
	}
	if m.pane.box.ok {
		t.Fatalf("no pane rows painted means nothing to hit-test, box = %+v", m.pane.box)
	}
}

func TestPreviewLoaderClearsOnFirstFrame(t *testing.T) {
	m := previewModel(status.Starting, "❯ hello\n")
	got := previewText(m)
	if strings.Contains(got, "starting up") {
		t.Fatalf("a captured frame should replace the loader, got %q", got)
	}
	if !strings.Contains(got, "hello") {
		t.Fatalf("preview should paint the captured frame, got %q", got)
	}
	if !m.pane.box.ok {
		t.Fatalf("captured rows must stay hit-testable, box = %+v", m.pane.box)
	}
}

// Only the launch state spins: a session that is up with a cleared pane, and
// one that never came up at all, both keep the plain preview.
func TestPreviewSkipsLoaderForSettledSessions(t *testing.T) {
	live := previewModel(status.Idle, blankCapture)
	if got := previewText(live); strings.Contains(got, "starting up") {
		t.Fatalf("an idle session must not spin, got %q", got)
	}
	if !live.pane.box.ok {
		t.Fatalf("an idle session keeps its pane rows, box = %+v", live.pane.box)
	}
	gone := previewModel(status.Dead, "")
	if got := previewText(gone); !strings.Contains(got, "(no output yet)") {
		t.Fatalf("a session that failed to start should read as empty, got %q", got)
	}
}

func TestPreviewLoaderIsCenteredAndMovesOnThePreviewTick(t *testing.T) {
	m := previewModel(status.Starting, blankCapture)
	first := previewText(m)
	lines := strings.Split(first, "\n")
	painted := make([]int, 0, 6)
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			painted = append(painted, i)
		}
	}
	if len(painted) != 6 || painted[0] != 3 || painted[5] != 8 {
		t.Fatalf("loader rows = %v, want the middle of a 12-row preview", painted)
	}
	if strings.Count(first, "●") != 1 || strings.Count(first, "•") != 1 {
		t.Fatalf("loader should show one head and one trailing dot, got %q", first)
	}
	for _, row := range painted {
		left := len(lines[row]) - len(strings.TrimLeft(lines[row], " "))
		content := strings.TrimSpace(lines[row])
		right := 80 - left - ansi.StringWidth(content)
		if diff := left - right; diff < -1 || diff > 1 {
			t.Fatalf("loader row %q is not centered: left=%d right=%d", lines[row], left, right)
		}
	}
	m.Update(startupTickMsg{})
	if next := previewText(m); next == first {
		t.Fatal("preview loader did not move on the startup tick")
	}
}

func TestStartingSessionGlyphMovesOnTheStartupTick(t *testing.T) {
	for _, tool := range []string{"agent", "shell"} {
		m := previewModel(status.Starting, blankCapture)
		m.rows[0].sess.Tool = tool
		m.cfg.Tools = map[string]config.Tool{"shell": {Shell: true}}
		first := ansi.Strip(m.sessionGlyph(m.rows[0].sess))
		m.Update(startupTickMsg{})
		second := ansi.Strip(m.sessionGlyph(m.rows[0].sess))
		if first == second {
			t.Fatalf("starting %s glyph stayed on %q", tool, first)
		}
		if second == shellGlyph {
			t.Fatal("starting shell used the resting shell glyph")
		}
	}
}

// The loader borrows no mark that already names a state: a frame caught
// mid-turn would otherwise read as that state, and the rail detail beside
// the preview is painting the real one.
func TestPreviewLoaderFramesAreNotStatusMarks(t *testing.T) {
	states := []string{status.Working, status.Starting, status.Waiting, status.Finished, status.Errored, status.Dead, status.Idle}
	for _, frame := range startupFrames {
		for _, state := range states {
			if frame == statusGlyph(state) {
				t.Fatalf("loader frame %q is the %s mark", frame, state)
			}
		}
	}
}

// A focused pane is the screen the user types on, so its first captured row
// keeps the caret drawn there rather than the loader.
func TestPreviewLeavesTheFocusedPaneAlone(t *testing.T) {

	m := previewModel(status.Starting, blankCapture)
	m.mode = modeFocus
	m.cursorOn = true
	m.pane.cursor = paneCursor{ok: true}
	first := m.previewLines(80, 12, "  ")[0].text
	if strings.Contains(ansi.Strip(first), "starting up") {
		t.Fatalf("the loader took the focused pane's first row: %q", first)
	}
	if !strings.Contains(first, "\x1b[") {
		t.Fatalf("focused row 0 lost its caret: %q", first)
	}
}

func TestRingLoaderWrapsThePhaseRoundTheRing(t *testing.T) {
	const width, height = 30, 6
	for _, phase := range []int{startupRingPoints, startupRingPoints + 3, startupRingPoints * 4} {
		want := ringLoader(width, height, "starting up", phase%startupRingPoints)
		if got := ringLoader(width, height, "starting up", phase); !slices.Equal(got, want) {
			t.Fatalf("phase %d rendered\n%s\nwant the phase %d ring\n%s",
				phase, strings.Join(got, "\n"), phase%startupRingPoints, strings.Join(want, "\n"))
		}
	}
	lit := ringLoader(width, height, "starting up", 0)
	if slices.Equal(lit, ringLoader(width, height, "starting up", 1)) {
		t.Fatal("neighbouring phases render the same ring, so the comparison proves nothing")
	}

	const label = "reviving"
	rendered := ansi.Strip(strings.Join(ringLoader(width, height, label, 0), "\n"))
	if !strings.Contains(rendered, label) {
		t.Fatalf("the ring dropped the label it was given:\n%s", rendered)
	}
}

// The cursor's box is one row of content between two rules: at most three
// lines for a one-line entry, inside the rail's width, and with the name and
// status still on the row rather than squeezed out by a badge.
func TestSelectedRowBoxFitsRail(t *testing.T) {
	m := shotModel()
	for _, width := range []int{20, 36, 80} {
		for i, entry := range m.rows {
			if m.entryHeight(entry) != 1 {
				continue
			}
			lines := splitLines(m.renderTreeRow(entry, true, width, i, panelHex()))
			if len(lines) != 3 {
				t.Fatalf("width %d row %d: box is %d lines, want 3", width, i, len(lines))
			}
			top, mid, bottom := ansi.Strip(lines[0]), ansi.Strip(lines[1]), ansi.Strip(lines[2])
			if strings.Trim(top, selectionBorder.Top) != "" || strings.Trim(bottom, selectionBorder.Bottom) != "" {
				t.Fatalf("width %d row %d: rules are not solid:\n%s\n%s", width, i, top, bottom)
			}
			if !strings.HasPrefix(mid, selectionBorder.Left) || !strings.HasSuffix(mid, selectionBorder.Right) {
				t.Fatalf("width %d row %d: content row is not framed: %q", width, i, mid)
			}
			for _, line := range lines {
				if textfmt.Width(line) != width {
					t.Fatalf("width %d row %d: box line is %d cells: %q", width, i, textfmt.Width(line), ansi.Strip(line))
				}
			}
			plain := ansi.Strip(m.renderTreeRowContent(entry, false, width, i, panelHex()))
			if want := strings.TrimSpace(ansi.Cut(plain, 1, width-1)); strings.TrimSpace(unboxed.Replace(mid)) != want {
				t.Fatalf("width %d row %d: box squeezed the row:\n got %q\nwant %q", width, i, unboxed.Replace(mid), want)
			}
		}
	}
}

// A rail too short for the box keeps the bare row rather than half a frame.
func TestSelectedRowSkipsTheBoxWhenShort(t *testing.T) {
	m := shotModel()
	for _, line := range m.entryLines(m.rows, 0, 36, 2) {
		if strings.ContainsAny(ansi.Strip(line.text), selectionBorder.Top+selectionBorder.Bottom) {
			t.Fatalf("a two-line rail drew a rule: %q", ansi.Strip(line.text))
		}
	}
}

func TestSessionTokenMetersFollowSelectionAndUsage(t *testing.T) {
	m := drainFleet(t)
	sess, _ := m.selected()
	c := m.conversation
	c.key = m.conversationIdentity(sess)
	c.usage = search.TokenUsage{Tokens: 50000, Capacity: 200000, Known: true}
	draw := func() string { return ansi.Strip(strings.Join(m.computerLines(40), "\n")) }
	if got := draw(); !strings.Contains(got, "25%") || !strings.Contains(got, "50.0k/200.0k") {
		t.Fatalf("missing usage: %s", got)
	}
	if got := ansi.Strip(m.computerBrief(64)); !strings.Contains(got, "ctx 50.0k") {
		t.Fatalf("compact tokens missing: %s", got)
	}
	c.usage.Tokens = 100000
	if got := draw(); !strings.Contains(got, "50%") {
		t.Fatalf("cached old usage: %s", got)
	}
	c.key = "another-session"
	if got := draw(); strings.Contains(got, "100.0k") || !strings.Contains(got, "n/a") {
		t.Fatalf("stale usage after switching: %s", got)
	}
	c.key = m.conversationIdentity(sess)
	c.usage = search.TokenUsage{Tokens: 2440, Known: true}
	if got := draw(); !strings.Contains(got, "2.4k") {
		t.Fatalf("count without capacity missing: %s", got)
	}
	m.rows = nil
	if got := draw(); strings.Contains(got, "context") {
		t.Fatalf("context without selection: %s", got)
	}
}

func TestContextLineReadsWhileConversationIsOffScreen(t *testing.T) {
	m := drainFleet(t)
	sess, _ := m.selected()
	m.conversation.key = "another-session"
	draw := func() string { return ansi.Strip(strings.Join(m.computerLines(40), "\n")) }
	if got := draw(); !strings.Contains(got, "context") || !strings.Contains(got, "n/a") {
		t.Fatalf("unread context should say n/a: %s", got)
	}
	m.applyTokenUsage(tokenUsageMsg{key: m.conversationIdentity(sess), stamp: "s", usage: search.TokenUsage{Tokens: 91000, Known: true}})
	if got := draw(); !strings.Contains(got, "91.0k tokens") {
		t.Fatalf("off-screen reading missing: %s", got)
	}
	if strings.Contains(draw(), "sessions") {
		t.Fatalf("dock still counts sessions: %s", draw())
	}
}

// The rail draws a group's inherited directory on every frame, so it takes
// the poll pass's word on which group paths are gone instead of asking the
// filesystem: a directory removed since the last pass stays on show until the
// next pass finds it gone, and then the rail falls back to the next ancestor.
func TestTheRailTakesGoneGroupDirsFromThePollPass(t *testing.T) {
	top, mid := t.TempDir(), filepath.Join(t.TempDir(), "mid")
	if err := os.Mkdir(mid, 0o755); err != nil {
		t.Fatal(err)
	}
	m := &Model{groupPaths: map[string]string{"top": top, "top/mid": mid, "top/mid/leaf": ""}}
	m.goneGroupDirs = goneDirs(m.groupPaths)
	if got := m.shownGroupDir("top/mid/leaf"); got != mid {
		t.Fatalf("before the removal the leaf shows %q, want %q", got, mid)
	}
	if err := os.Remove(mid); err != nil {
		t.Fatal(err)
	}
	if got := m.shownGroupDir("top/mid/leaf"); got != mid {
		t.Fatalf("the rail checked the filesystem itself: shows %q before a pass, want %q", got, mid)
	}
	m.goneGroupDirs = goneDirs(m.groupPaths)
	if got := m.shownGroupDir("top/mid/leaf"); got != top {
		t.Fatalf("after the pass the leaf shows %q, want the next ancestor %q", got, top)
	}
}
