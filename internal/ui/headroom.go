package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/providers"
)

// headroomInterval is how often the rail asks the build how much subscription
// quota each CLI has left. The reporter answers from its own cache, so this
// only bounds how stale the dock can be.
const headroomInterval = time.Minute

type headroomTickMsg struct{}

// headroomMsg is one summary line per CLI the build could read, and the
// quota rows of each CLI's default route where the build's provider chooser
// reports them.
type headroomMsg struct {
	quotas map[string]string
	routes map[string][]extension.ProviderQuota
}

func headroomTick() tea.Cmd {
	return tea.Tick(headroomInterval, func(time.Time) tea.Msg { return headroomTickMsg{} })
}

// headroomStart reads now and keeps reading on the interval. A build whose
// choosers cannot report quota asks nothing, ever.
func (m *Model) headroomStart() tea.Cmd {
	if m.headroomReporter() == nil && providers.QuotaReporter() == nil {
		return nil
	}
	return tea.Batch(m.headroomCmd(), headroomTick())
}

func (m *Model) headroomReporter() extension.ToolQuotaReporter {
	chooser, ok := toolChooser()
	if !ok {
		return nil
	}
	reporter, _ := chooser.(extension.ToolQuotaReporter)
	return reporter
}

// headroomCmd reads the CLI names on the event loop and asks the reporters
// off it.
func (m *Model) headroomCmd() tea.Cmd {
	reporter, routes := m.headroomReporter(), providers.QuotaReporter()
	if reporter == nil && routes == nil {
		return nil
	}
	names := m.enabledToolNames()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var msg headroomMsg
		if reporter != nil {
			msg.quotas = reporter.ToolQuotaSummaries(ctx, names)
		}
		if routes != nil {
			msg.routes = routes.ProviderQuotas(ctx, names)
		}
		return msg
	}
}

// headroomLines is the subscription block under the machine meters, one line
// per CLI with a reading, or nothing when no CLI has one. A CLI whose route
// reports its quota is left to its own group (routeQuotaLines).
func (m *Model) headroomLines(width int) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(m.headroom)) {
		if len(m.routeQuota[name]) == 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	pad := spaces(railInset)
	lines := []string{pad + subtleStyle.Render("subscription")}
	for _, name := range names {
		label := textfmt.TruncateWidth(name, 9, "…")
		lines = append(lines, pad+labelStyle.Width(9).Render(label)+valueStyle.Render(textfmt.TruncateWidth(m.headroom[name], max(width-railInset-9, 1), "…")))
	}
	return lines
}

// routeQuotaLines is a group per CLI whose route reports its quota: the
// CLI's name as a heading of its own, then a line per row, each a meter
// drawn and coloured like the machine meters when the row has one. The
// heading is what keeps the bars from being read as more machine resources.
func (m *Model) routeQuotaLines(width int) []string {
	pad := spaces(railInset)
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		rows := m.routeQuota[name]
		if len(rows) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, pad+subtleStyle.Render(textfmt.TruncateWidth(name, max(width-railInset, 1), "…")))
		for _, q := range rows {
			lines = append(lines, routeQuotaRow(q, width))
		}
	}
	return lines
}

func routeQuotaRow(q extension.ProviderQuota, width int) string {
	pad := spaces(railInset)
	row := pad + labelStyle.Width(5).Render(textfmt.TruncateWidth(q.Label, 5, ""))
	room := width - railInset - 5
	if !q.Meter {
		return row + subtleStyle.Render(textfmt.TruncateWidth(q.Text, max(room, 1), "…"))
	}
	used := min(max(q.Used, 0), 100)
	bar := meterWidth(width)
	if q.AheadText != "" {
		row += markedGauge(used, q.Ahead, bar)
	} else {
		row += gauge(used, bar, false)
	}
	room -= bar
	if q.Text != "" && room > 1 {
		row += valueStyle.Render(" " + textfmt.TruncateWidth(q.Text, room-1, "…"))
		room -= 1 + textfmt.Width(q.Text)
	}
	// What the marker stands for, when it fits whole: a cut figure misreads.
	if ahead := " ┃ " + q.AheadText; q.AheadText != "" && textfmt.Width(ahead) <= room {
		row += lipgloss.NewStyle().Foreground(colorBright).Render(" ┃ ") + subtleStyle.Render(q.AheadText)
	}
	return row
}

// headroomKey is the block's readings in a comparable form for meterKey.
func (m *Model) headroomKey() string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(m.headroom)) {
		b.WriteString(name + "\x00" + m.headroom[name] + "\n")
	}
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		for _, q := range m.routeQuota[name] {
			fmt.Fprintf(&b, "route\x00%s\x00%s\x00%t\x00%g\x00%s\x00%g\x00%s\x00%t\n", name, q.Label, q.Meter, q.Used, q.Text, q.Ahead, q.AheadText, q.Outlook != nil)
		}
	}
	return b.String()
}
