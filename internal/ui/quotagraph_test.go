package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/keymap"
)

// rollOffOutlook is a 5h window at 0.52 of a 0.65 cap that drops to 0.31 an
// hour from now and empties over the window.
func rollOffOutlook() *extension.QuotaOutlook {
	stop := make([]float64, 61)
	for i := range stop {
		stop[i] = max(0.52-0.21*float64(i)/12, 0.31*float64(60-i)/48)
		if i > 12 {
			stop[i] = 0.31 * float64(60-i) / 48
		}
	}
	return &extension.QuotaOutlook{
		Unit: "sw", Limit: 0.65, Window: 5 * time.Hour, Horizon: time.Hour,
		Stop:    stop,
		Hourly:  []float64{0.06, 0.15, 0.10, 0.08, 0.09, 0.04},
		Leaving: []float64{0.06, 0.15, 0, 0, 0, 0},
	}
}

func rollOffRows() map[string][]extension.ProviderQuota {
	return map[string][]extension.ProviderQuota{"claude": {
		{Label: "5h", Meter: true, Used: 80, Text: "0.52/0.65 sw", Ahead: 47.7, AheadText: "0.31 in 1h", Outlook: rollOffOutlook()},
		{Label: "24h", Meter: true, Used: 18, Text: "0.27/1.50 sw"},
	}}
}

// The marker stands where the reading will be: its cell is the one the ahead
// reading fills to, and the bar keeps its width.
func TestMarkedGaugeMarksTheAheadReading(t *testing.T) {
	for _, tc := range []struct {
		used, ahead float64
		at          int
	}{{80, 47.7, 4}, {80, 0, 0}, {50, 100, 9}, {100, 99.9, 9}} {
		bar := []rune(ansi.Strip(markedGauge(tc.used, tc.ahead, 10)))
		if len(bar) != 10 {
			t.Fatalf("used %v ahead %v: bar %q is %d cells, want 10", tc.used, tc.ahead, string(bar), len(bar))
		}
		if i := slices.Index(bar, '┃'); i != tc.at {
			t.Errorf("used %v ahead %v: marker at %d in %q, want %d", tc.used, tc.ahead, i, string(bar), tc.at)
		}
	}
}

// A row with a marker says what it stands for after the reading, whole or not
// at all.
func TestRouteQuotaRowSaysWhatTheMarkStandsFor(t *testing.T) {
	q := rollOffRows()["claude"][0]
	wide := ansi.Strip(routeQuotaRow(q, 60))
	if !strings.HasSuffix(wide, "0.52/0.65 sw ┃ 0.31 in 1h") || !strings.Contains(wide, "┃━") && !strings.Contains(wide, "━┃") {
		t.Fatalf("wide row %q, want the marker on the bar and its reading after the text", wide)
	}
	narrow := ansi.Strip(routeQuotaRow(q, 36))
	if strings.Contains(narrow, "in 1h") || !strings.HasSuffix(narrow, "0.52/0.65 sw") || ansi.StringWidth(narrow) > 36 {
		t.Fatalf("narrow row %q, want the reading alone within 36 columns", narrow)
	}
	over := q
	over.AheadText = "ok in 1h20m"
	if got := ansi.Strip(routeQuotaRow(over, 60)); !strings.HasSuffix(got, "┃ ok in 1h20m") {
		t.Fatalf("row over its cap %q, want when it is back under", got)
	}
}

func TestStopGraphLabelsNowTheMarkAndTheWindow(t *testing.T) {
	lines := stopGraph(rollOffOutlook(), 30)
	if len(lines) != quotaGraphRows+2 {
		t.Fatalf("got %d lines, want %d plot rows, the axis and the figures", len(lines), quotaGraphRows)
	}
	for _, line := range lines {
		if w := ansi.StringWidth(line); w > 30 {
			t.Errorf("line %q is %d wide, want at most 30", ansi.Strip(line), w)
		}
	}
	axis := ansi.Strip(lines[quotaGraphRows])
	if !strings.HasPrefix(axis, "now") || !strings.HasSuffix(axis, "5h") || !strings.Contains(axis, " 1h ") {
		t.Errorf("axis %q, want now, 1h and 5h", axis)
	}
	if got := ansi.Strip(lines[quotaGraphRows+1]); got != "0.52 → 0.31 in 1h · cap 0.65" {
		t.Errorf("figures %q", got)
	}
	plot := ansi.Strip(strings.Join(lines[:quotaGraphRows], "\n"))
	if !strings.Contains(plot, "│") || !strings.Contains(plot, "┄") {
		t.Errorf("plot wants the marker's rule and the cap line:\n%s", plot)
	}
}

// The spend graph sets apart what leaves by the marker, a partial hour
// included, and says how much.
func TestSpendGraphMarksWhatDropsOff(t *testing.T) {
	o := rollOffOutlook()
	o.Leaving = []float64{0.06, 0.05, 0, 0, 0, 0}
	lines := spendGraph(o, 30)
	if got := ansi.Strip(lines[quotaGraphRows+1]); got != "0.11 of 0.52 drops off in 1h" {
		t.Errorf("figures %q", got)
	}
	under := ansi.Strip(lines[quotaGraphRows])
	if strings.Count(under, "▔") != 2*5 {
		t.Errorf("under %q, want the two leaving hours marked across their 5 columns", under)
	}
}

// A hover opens the graph over the CLI's rows, which stay put; it closes once
// the pointer has been gone quotaGraphLinger, unless it was touched again.
func TestHoverOpensTheGraphAboveTheRowsAndLetsItGo(t *testing.T) {
	clock := time.Unix(1_796_500_000, 0)
	m := shotModelAt(clock)
	m.width, m.height = 120, 60
	m.routeQuota = rollOffRows()
	m.clock = func() time.Time { return clock }
	height := m.listBodyHeight()
	closed := m.railLines(40, height)
	row := slices.IndexFunc(closed, func(l contentLine) bool { return l.quota != "" })
	if row < 0 {
		t.Fatalf("no row carries its quota key:\n%s", ansi.Strip(railLinesText(closed)))
	}
	if !m.quotaHoverable() {
		t.Fatal("a row with an outlook should make the panel hoverable")
	}
	if m.touchQuotaGraph(closed[row].quota) == nil {
		t.Fatal("opening the graph should start its clock")
	}
	open := m.railLines(40, height)
	if open[row].text != closed[row].text {
		t.Fatalf("the 5h row moved: %q", ansi.Strip(open[row].text))
	}
	text := ansi.Strip(railLinesText(open))
	if !strings.Contains(text, "if you stop now · next 5h") || strings.Index(text, "if you stop now") > strings.Index(text, "5h   ") {
		t.Fatalf("want the graph above the rows:\n%s", text)
	}
	clock = clock.Add(quotaGraphLinger - time.Second)
	m.expireQuotaGraph()
	if m.quotaGraph.key == "" {
		t.Fatal("closed before the linger ran out")
	}
	m.touchQuotaGraph(closed[row].quota)
	clock = clock.Add(quotaGraphLinger - time.Second)
	m.expireQuotaGraph()
	if m.quotaGraph.key == "" {
		t.Fatal("a touch should have kept it open")
	}
	clock = clock.Add(time.Second)
	m.expireQuotaGraph()
	if m.quotaGraph.key != "" {
		t.Fatal("still open after the linger")
	}
	if got := m.railLines(40, height); ansi.Strip(railLinesText(got)) != ansi.Strip(railLinesText(closed)) {
		t.Fatal("the rail did not go back once the graph closed")
	}
}

// The key pins the graph on spend per hour, goes back to stop-now, then
// closes, and a pinned graph outlives the linger.
func TestQuotaGraphKeyPinsAndCycles(t *testing.T) {
	m := shotModel()
	m.routeQuota = rollOffRows()
	clock := time.Unix(1_796_500_000, 0)
	m.clock = func() time.Time { return clock }
	m.toggleQuotaGraph()
	if g := m.quotaGraph; g.key != quotaRowKey("claude", "5h") || !g.pinned || !g.spend {
		t.Fatalf("first press: %+v, want 5h pinned on spend", g)
	}
	clock = clock.Add(time.Hour)
	m.expireQuotaGraph()
	if m.quotaGraph.key == "" {
		t.Fatal("a pinned graph closed on its own")
	}
	m.toggleQuotaGraph()
	if g := m.quotaGraph; !g.pinned || g.spend {
		t.Fatalf("second press: %+v, want pinned on stop-now", g)
	}
	m.toggleQuotaGraph()
	if m.quotaGraph != (quotaGraphState{}) {
		t.Fatalf("third press: %+v, want closed", m.quotaGraph)
	}
	if k := m.hintKey(keymap.ContextList, keymap.QuotaGraph); k == "" {
		t.Fatal("the key is unbound")
	}
}

// Without an outlook nothing opens and the pointer is not asked for.
func TestNoOutlookNoGraph(t *testing.T) {
	m := shotModel()
	m.routeQuota = map[string][]extension.ProviderQuota{"claude": {{Label: "5h", Meter: true, Used: 10, Text: "0.07/0.65 sw"}}}
	if m.quotaHoverable() {
		t.Fatal("hoverable with no outlook")
	}
	m.toggleQuotaGraph()
	if m.quotaGraph != (quotaGraphState{}) {
		t.Fatalf("the key opened %+v with nothing to show", m.quotaGraph)
	}
}

func TestQuotaSpanWords(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Hour: "1h", 24 * time.Hour: "24h", 90 * time.Minute: "1h30m", 20 * time.Minute: "20m"} {
		if got := quotaSpan(d); got != want {
			t.Errorf("quotaSpan(%v) = %q, want %q", d, got, want)
		}
	}
}
