package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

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
// quota of each CLI's default route where the build's provider chooser
// reports one.
type headroomMsg struct {
	quotas map[string]string
	routes map[string]extension.ProviderQuota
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
		if _, routed := m.routeQuota[name]; !routed {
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
// CLI's name as a heading of its own, then its row, a meter drawn and
// coloured like the machine meters when the quota has one. The heading is
// what keeps the bar from being read as one more machine resource.
func (m *Model) routeQuotaLines(width int) []string {
	pad := spaces(railInset)
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		q := m.routeQuota[name]
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, pad+subtleStyle.Render(textfmt.TruncateWidth(name, max(width-railInset, 1), "…")))
		row := pad + labelStyle.Width(5).Render(textfmt.TruncateWidth(q.Label, 5, ""))
		room := width - railInset - 5
		if q.Meter {
			used := min(max(q.Used, 0), 100)
			bar := meterWidth(width)
			row += gauge(used, bar, false) + valueStyle.Render(fmt.Sprintf(" %3.0f%%", used))
			room -= bar + 5
			if q.Text != "" && room > 1 {
				row += subtleStyle.Render(" " + textfmt.TruncateWidth(q.Text, room-1, "…"))
			}
		} else {
			row += subtleStyle.Render(textfmt.TruncateWidth(q.Text, max(room, 1), "…"))
		}
		lines = append(lines, row)
	}
	return lines
}

// detailQuotaBar is the bar's width on the details tab's quota line: short,
// so the line stays one line beside the words.
const detailQuotaBar = 6

// routeQuotaFacts is a line per CLI whose route reports its quota, to head
// the details tab: the CLI's name in the facts' label column, a short bar
// drawn and coloured like the machine meters when the quota has one, and its
// words. It draws the panel's last answer and asks nothing of its own.
func (m *Model) routeQuotaFacts(pad string, room int) []string {
	words := max(room-railFactLabelWidth, 1)
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		q := m.routeQuota[name]
		text := q.Detail
		if text == "" {
			text = q.Text
		}
		value := subtleStyle.Render(textfmt.TruncateWidth(text, words, "…"))
		if q.Meter && words > detailQuotaBar+1 {
			value = gauge(min(max(q.Used, 0), 100), detailQuotaBar, false) + " " +
				valueStyle.Render(textfmt.TruncateWidth(text, words-detailQuotaBar-1, "…"))
		}
		lines = append(lines, railFact(pad, textfmt.TruncateWidth(name, railFactLabelWidth-1, "…"), value))
	}
	return lines
}

// headroomKey is the block's readings in a comparable form for meterKey.
func (m *Model) headroomKey() string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(m.headroom)) {
		b.WriteString(name + "\x00" + m.headroom[name] + "\n")
	}
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		q := m.routeQuota[name]
		fmt.Fprintf(&b, "route\x00%s\x00%s\x00%t\x00%g\x00%s\x00%s\n", name, q.Label, q.Meter, q.Used, q.Text, q.Detail)
	}
	return b.String()
}
