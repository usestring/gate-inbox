package ui

import (
	"fmt"
	"image/color"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// A route quota row with an outlook opens it as a graph in the system panel,
// drawn over the CLI's rows so the bars stay under the pointer. A hover or a
// click opens it for quotaGraphLinger, a pointer still on the row or the
// graph keeps it open, and the QuotaGraph key pins it and switches between
// its two views.

// quotaGraphLinger is how long a hover or click keeps the graph open after
// the pointer last touched it.
const quotaGraphLinger = 4 * time.Second

// quotaGraphRows is the height of a graph's plot, in rows of eighths.
const quotaGraphRows = 4

type quotaGraphTickMsg struct{}

// quotaGraphState is the open graph: the row it belongs to (quotaRowKey),
// when it closes unless pinned, and which view it shows.
type quotaGraphState struct {
	key    string
	until  time.Time
	pinned bool
	// spend shows spend per hour rather than what the window will hold if
	// spending stops now.
	spend   bool
	ticking bool
}

func quotaRowKey(name, label string) string { return name + "\x00" + label }

// quotaRow is the route quota row a key names, when it has an outlook.
func (m *Model) quotaRow(key string) (extension.ProviderQuota, bool) {
	name, label, ok := strings.Cut(key, "\x00")
	if !ok {
		return extension.ProviderQuota{}, false
	}
	for _, q := range m.routeQuota[name] {
		if q.Label == label && q.Outlook != nil {
			return q, true
		}
	}
	return extension.ProviderQuota{}, false
}

// quotaHoverable is whether a pointer over the system panel can open a graph:
// it is unfolded and some route quota row has an outlook.
func (m *Model) quotaHoverable() bool {
	if m.railFolds[railFoldSystem] {
		return false
	}
	for _, rows := range m.routeQuota {
		for _, q := range rows {
			if q.Outlook != nil {
				return true
			}
		}
	}
	return false
}

// touchQuotaGraph opens the graph of the row under the pointer, or keeps it
// open: for quotaGraphLinger from now, or for good while pinned.
func (m *Model) touchQuotaGraph(key string) tea.Cmd {
	if _, ok := m.quotaRow(key); !ok {
		return nil
	}
	g := &m.quotaGraph
	if g.key != key && !g.pinned {
		g.spend = false
	}
	g.key, g.until = key, m.now().Add(quotaGraphLinger)
	return m.quotaGraphTick()
}

func (m *Model) quotaGraphTick() tea.Cmd {
	g := &m.quotaGraph
	if g.ticking || g.pinned || g.key == "" {
		return nil
	}
	g.ticking = true
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return quotaGraphTickMsg{} })
}

// expireQuotaGraph closes a graph the pointer left quotaGraphLinger ago.
func (m *Model) expireQuotaGraph() tea.Cmd {
	g := &m.quotaGraph
	g.ticking = false
	if g.pinned || g.key == "" {
		return nil
	}
	if !m.now().Before(g.until) {
		*g = quotaGraphState{}
		return nil
	}
	return m.quotaGraphTick()
}

// toggleQuotaGraph answers the QuotaGraph key: a closed or passing graph is
// pinned on spend per hour, a pinned one switches back to what the window
// will hold if spending stops now, and pressed on that it closes.
func (m *Model) toggleQuotaGraph() {
	g := &m.quotaGraph
	if _, ok := m.quotaRow(g.key); !ok {
		g.key = m.firstQuotaGraphKey()
		g.pinned = false
	}
	if g.key == "" {
		*g = quotaGraphState{}
		return
	}
	switch {
	case !g.pinned:
		g.pinned, g.spend = true, true
	case g.spend:
		g.spend = false
	default:
		*g = quotaGraphState{}
	}
}

func (m *Model) firstQuotaGraphKey() string {
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		for _, q := range m.routeQuota[name] {
			if q.Outlook != nil {
				return quotaRowKey(name, q.Label)
			}
		}
	}
	return ""
}

// routeQuotaRowKeys is, for each of the lines computerLines gives, the key of
// the route quota row it draws when that row has an outlook, else "". The
// route groups end the summary, before its closing blank line, so they are
// laid from the end.
func (m *Model) routeQuotaRowKeys(lines int) []string {
	var tail []string
	for _, name := range slices.Sorted(maps.Keys(m.routeQuota)) {
		rows := m.routeQuota[name]
		if len(rows) == 0 {
			continue
		}
		if len(tail) > 0 {
			tail = append(tail, "")
		}
		tail = append(tail, "")
		for _, q := range rows {
			key := ""
			if q.Outlook != nil {
				key = quotaRowKey(name, q.Label)
			}
			tail = append(tail, key)
		}
	}
	keys := make([]string, lines)
	if start := lines - 1 - len(tail); len(tail) > 0 && start >= 0 {
		copy(keys[start:], tail)
	}
	return keys
}

// withQuotaGraph lays the open graph over its CLI's first row, when the rail
// has rows enough to spare it. Everything under the graph keeps its place,
// since the dock is pinned to the rail's foot.
func (m *Model) withQuotaGraph(meters []contentLine, width, room int) []contentLine {
	key := m.quotaGraph.key
	if key == "" {
		return meters
	}
	q, ok := m.quotaRow(key)
	if !ok {
		return meters
	}
	name, _, _ := strings.Cut(key, "\x00")
	at := slices.IndexFunc(meters, func(l contentLine) bool { return strings.HasPrefix(l.quota, name+"\x00") })
	if at < 0 {
		return meters
	}
	graph := m.quotaGraphLines(q, width)
	if len(graph) > room {
		return meters
	}
	for i := range graph {
		graph[i].quota = key
	}
	return slices.Concat(meters[:at], graph, meters[at:])
}

// quotaGraphLines is the open graph: a heading with the key that pins it,
// the plot, its time axis and a line of figures.
func (m *Model) quotaGraphLines(q extension.ProviderQuota, width int) []contentLine {
	o := q.Outlook
	pad := spaces(railInset)
	plot := max(width-railInset-2, 8)
	var title string
	var body []string
	if m.quotaGraph.spend {
		title = "spend per hour · last " + quotaSpan(o.Window)
		body = spendGraph(o, plot)
	} else {
		title = "if you stop now · next " + quotaSpan(o.Window)
		body = stopGraph(o, plot)
	}
	context := keymap.ContextList
	if m.mode == modeFocus {
		context = keymap.ContextFocus
	}
	key := ""
	if k := m.cap(context, keymap.QuotaGraph); k != "" {
		key = subtleStyle.Render(k)
	}
	lines := []contentLine{{text: rowColumns(pad+labelStyle.Render(q.Label+" ")+subtleStyle.Render(title), key, max(width-2, 1))}}
	for _, line := range body {
		lines = append(lines, contentLine{text: pad + line})
	}
	return lines
}

// stopGraph is what the window will hold from now to a whole window ahead if
// spending stops now, against the cap, with the row's marker as a rule.
func stopGraph(o *extension.QuotaOutlook, width int) []string {
	top := o.Limit
	for _, v := range o.Stop {
		top = max(top, v)
	}
	if top <= 0 {
		top = 1
	}
	marker := quotaColumn(o.Horizon, o.Window, width)
	capLevel := -1
	if o.Limit > 0 {
		capLevel = int(math.Round(o.Limit / top * quotaGraphRows * 8))
	}
	values := make([]float64, width)
	for c := range values {
		values[c] = sampleAt(o.Stop, float64(c)/float64(max(width-1, 1)))
	}
	rows := make([]string, quotaGraphRows)
	for r := range rows {
		base := (quotaGraphRows - 1 - r) * 8
		var b strings.Builder
		for c, v := range values {
			level := min(max(int(math.Round(v/top*quotaGraphRows*8))-base, 0), 8)
			glyph, ink := blockGlyph(level), gaugeInk(v, o.Limit)
			switch {
			case level == 0 && c == marker:
				glyph, ink = "│", colorAccent
			case level == 0 && capLevel > base && capLevel <= base+8:
				glyph, ink = "┄", colorErrored
			case c == marker:
				ink = colorAccent
			}
			b.WriteString(lipgloss.NewStyle().Foreground(ink).Render(glyph))
		}
		rows[r] = b.String()
	}
	axis := quotaAxis(width, map[int]string{0: "now", marker: quotaSpan(o.Horizon), width - 1: quotaSpan(o.Window)})
	now := sampleAt(o.Stop, 0)
	then := sampleAt(o.Stop, float64(o.Horizon)/float64(max(o.Window, 1)))
	facts := valueStyle.Render(formatSeatShare(now)) + subtleStyle.Render(" → ") +
		valueStyle.Render(formatSeatShare(then)) + subtleStyle.Render(" in "+quotaSpan(o.Horizon))
	if o.Limit > 0 {
		facts += subtleStyle.Render(" · cap " + formatSeatShare(o.Limit))
	}
	return append(rows, subtleStyle.Render(axis), withUnit(facts, o.Unit, width))
}

// spendGraph is what each hour of the window spent, oldest first, the part
// that ages out by the marker drawn apart from the part that stays.
func spendGraph(o *extension.QuotaOutlook, width int) []string {
	hours, leaving := o.Hourly, o.Leaving
	group := max(int(math.Ceil(float64(len(hours))/float64(width))), 1)
	var spent, gone []float64
	for i := 0; i < len(hours); i += group {
		s, g := 0.0, 0.0
		for j := i; j < min(i+group, len(hours)); j++ {
			s += hours[j]
			if j < len(leaving) {
				g += min(max(leaving[j], 0), hours[j])
			}
		}
		spent, gone = append(spent, s), append(gone, g)
	}
	cols := max(width/max(len(spent), 1), 1)
	top := 0.0
	for _, v := range spent {
		top = max(top, v)
	}
	if top <= 0 {
		top = 1
	}
	rows := make([]string, quotaGraphRows)
	for r := range rows {
		base := (quotaGraphRows - 1 - r) * 8
		var b strings.Builder
		for i, v := range spent {
			level := min(max(int(math.Round(v/top*quotaGraphRows*8))-base, 0), 8)
			ink := colorAccent
			// The lower part of a bar is the part that ages out: an hour
			// leaves the window from its start.
			if gone[i] > 0 && float64(base)+4 <= gone[i]/top*quotaGraphRows*8 {
				ink = colorFinished
			}
			b.WriteString(lipgloss.NewStyle().Foreground(ink).Render(strings.Repeat(blockGlyph(level), cols)))
		}
		rows[r] = b.String()
	}
	var under strings.Builder
	total, out := 0.0, 0.0
	for i, v := range spent {
		total += v
		out += gone[i]
		if gone[i] > 0 {
			under.WriteString(lipgloss.NewStyle().Foreground(colorFinished).Render(strings.Repeat("▔", cols)))
		} else {
			under.WriteString(strings.Repeat(" ", cols))
		}
	}
	facts := valueStyle.Render(formatSeatShare(out)) + subtleStyle.Render(" of ") +
		valueStyle.Render(formatSeatShare(total)) + subtleStyle.Render(" drops off in "+quotaSpan(o.Horizon))
	return append(rows, under.String(), withUnit(facts, o.Unit, width))
}

// withUnit is a graph's figures with their unit, when it fits.
func withUnit(facts, unit string, width int) string {
	if unit != "" && textfmt.Width(facts)+1+textfmt.Width(unit) <= width {
		return facts + subtleStyle.Render(" "+unit)
	}
	return textfmt.TruncateWidth(facts, width, "…")
}

// markedGauge is gauge with a marker at another reading: where the quota will
// stand later.
func markedGauge(percent, marker float64, width int) string {
	width = max(width, 1)
	percent = min(max(percent, 0), 100)
	units := percent / 100 * float64(width)
	filled := min(int(units), width)
	half := units-float64(filled) >= 0.5 && filled < width
	at := min(int(min(max(marker, 0), 100)/100*float64(width)), width-1)
	ramp := lipgloss.Color(gaugeRamp(percent))
	glyphs, inks := make([]string, width), make([]color.Color, width)
	for c := range width {
		switch {
		case c == at:
			glyphs[c], inks[c] = "┃", colorBright
		case c < filled:
			glyphs[c], inks[c] = gaugeGlyph, ramp
		case c == filled && half:
			glyphs[c], inks[c] = gaugeHalf, ramp
		default:
			glyphs[c], inks[c] = gaugeGlyph, colorOverlay
		}
	}
	var b strings.Builder
	for c := 0; c < width; {
		end := c + 1
		for end < width && inks[end] == inks[c] && glyphs[end] == glyphs[c] {
			end++
		}
		b.WriteString(lipgloss.NewStyle().Foreground(inks[c]).Render(strings.Repeat(glyphs[c], end-c)))
		c = end
	}
	return b.String()
}

// gaugeInk is a reading's ink against its cap, the meters' ramp.
func gaugeInk(v, limit float64) color.Color {
	if limit <= 0 {
		return colorAccent
	}
	return lipgloss.Color(gaugeRamp(min(v/limit, 1) * 100))
}

func blockGlyph(eighths int) string {
	return [...]string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}[min(max(eighths, 0), 8)]
}

// sampleAt reads evenly spaced samples at a fraction of their span, straight
// between the two either side.
func sampleAt(samples []float64, at float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	if len(samples) == 1 || at <= 0 {
		return samples[0]
	}
	pos := min(at, 1) * float64(len(samples)-1)
	i := min(int(pos), len(samples)-2)
	return samples[i] + (samples[i+1]-samples[i])*(pos-float64(i))
}

// quotaColumn is the plot column a point ahead falls in.
func quotaColumn(at, span time.Duration, width int) int {
	if span <= 0 {
		return 0
	}
	return min(max(int(math.Round(float64(at)/float64(span)*float64(width-1))), 0), width-1)
}

// quotaAxis lays labels under a plot, each starting at its column, the last
// ending at the edge; a label that would run into the one before is left out.
func quotaAxis(width int, labels map[int]string) string {
	line := []rune(strings.Repeat(" ", width))
	next := 0
	for _, col := range slices.Sorted(maps.Keys(labels)) {
		label := []rune(labels[col])
		start := min(col, width-len(label))
		if start < next || start < 0 {
			continue
		}
		copy(line[start:], label)
		next = start + len(label) + 1
	}
	return string(line)
}

// quotaSpan is a span in its own words: "1h", "24h", "90m", "1h30m".
func quotaSpan(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
