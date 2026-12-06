package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/providers"
)

func TestHeadroomLinesKeepQuotaWithinRail(t *testing.T) {
	const quota = "5h 80% · week 65%"
	for _, name := range []string{"codex", "long-custom-tool-name", "工具工具工具工具工具"} {
		t.Run(name, func(t *testing.T) {
			const width = 36
			m := Model{headroom: map[string]string{name: quota}}
			lines := m.headroomLines(width)
			if len(lines) != 2 {
				t.Fatalf("got %d lines, want heading and one quota row", len(lines))
			}
			row := ansi.Strip(lines[1])
			if got := ansi.StringWidth(row); got > width {
				t.Errorf("row width = %d, want at most %d: %q", got, width, row)
			}
			if !strings.HasSuffix(row, quota) {
				t.Errorf("quota missing from row: %q", row)
			}
			if prefix := strings.TrimSuffix(row, quota); ansi.StringWidth(prefix) != railInset+9 {
				t.Errorf("quota starts at column %d, want %d", ansi.StringWidth(prefix), railInset+9)
			}
		})
	}
}

// A route's quota with a meter is its CLI's own group: the name as a
// heading, then the label, a bar of the machine meters' width and colour
// ramp, the share used and the words, all within the rail.
func TestRouteQuotaDrawsAMeterUnderItsCLIsName(t *testing.T) {
	const width = 40
	m := Model{routeQuota: map[string]extension.ProviderQuota{
		"claude": {Label: "cap", Meter: true, Used: 64.6, Text: "5h 0.42/0.65sw and more words than fit"},
	}}
	lines := m.routeQuotaLines(width)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want the heading and one row: %q", len(lines), lines)
	}
	pad := spaces(railInset)
	if got := ansi.Strip(lines[0]); got != pad+"claude" {
		t.Fatalf("heading %q, want the CLI's name", got)
	}
	row := ansi.Strip(lines[1])
	if got := ansi.StringWidth(row); got > width {
		t.Errorf("row width = %d, want at most %d: %q", got, width, row)
	}
	room := width - railInset - 5 - meterWidth(width) - 5
	want := pad + "cap  " + strings.Repeat(gaugeGlyph, meterWidth(width)) + "  65% " + textfmt.TruncateWidth("5h 0.42/0.65sw and more words than fit", room-1, "…")
	if row != want {
		t.Errorf("row %q, want %q: label, bar, share and words", row, want)
	}
	if !strings.Contains(lines[1], gauge(64.6, meterWidth(width), false)) {
		t.Errorf("row does not draw the machine meters' gauge: %q", lines[1])
	}
}

// A route's quota without a meter is its words alone, dimmed, under the
// same heading; a full one is a full bar in the ramp's alarm colour.
func TestRouteQuotaWithoutAMeterIsWordsAlone(t *testing.T) {
	m := Model{routeQuota: map[string]extension.ProviderQuota{
		"claude": {Text: "unlocked · 48h runway"},
	}}
	row := m.routeQuotaLines(40)[1]
	if got := ansi.Strip(row); got != spaces(railInset)+"     unlocked · 48h runway" {
		t.Fatalf("row %q, want the words alone", got)
	}
	if strings.Contains(row, gaugeGlyph) || strings.Contains(row, "%") {
		t.Fatalf("a quota with no meter drew one: %q", ansi.Strip(row))
	}
	full := Model{routeQuota: map[string]extension.ProviderQuota{"claude": {Label: "pool", Meter: true, Used: 100, Text: "full · rst 3h"}}}
	if row := full.routeQuotaLines(40)[1]; !strings.Contains(row, gauge(100, meterWidth(40), false)) || !strings.Contains(ansi.Strip(row), "100% full · rst 3h") {
		t.Fatalf("full row %q, want a full bar", ansi.Strip(row))
	}
}

// The machine meters, the subscription block and each route's group are
// told apart by a blank line and a heading each, and a CLI whose route
// reports its quota is not listed again under subscription.
func TestRouteQuotaIsAGroupApartFromTheMachineAndSubscriptions(t *testing.T) {
	m := &Model{width: 120, height: 34,
		headroom:   map[string]string{"claude": "own login 90%", "codex": "5h 80%"},
		routeQuota: map[string]extension.ProviderQuota{"claude": {Label: "cap", Meter: true, Used: 20, Text: "24h 0.3/1.5sw"}},
	}
	var plain []string
	for _, line := range m.computerLines(40) {
		plain = append(plain, strings.TrimSpace(ansi.Strip(line)))
	}
	text := strings.Join(plain, "\n")
	sub := strings.Index(text, "\n\nsubscription\ncodex")
	group := strings.Index(text, "\n\nclaude\ncap")
	if sub < 0 || group < sub {
		t.Fatalf("want the subscription block, then claude's group, each after a blank line:\n%s", text)
	}
	if strings.Contains(text, "own login 90%") {
		t.Fatalf("claude listed under subscription too:\n%s", text)
	}
}

// routeQuotaChooser routes launches and reports its routes' quota.
type routeQuotaChooser struct {
	quotas map[string]extension.ProviderQuota
	asked  *[]string
}

func (routeQuotaChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return "", nil
}

func (c routeQuotaChooser) ProviderQuotas(_ context.Context, names []string) map[string]extension.ProviderQuota {
	*c.asked = names
	return c.quotas
}

// A build whose provider chooser reports its routes' quota is asked for it
// on the panel's interval, even with no account chooser to report the
// subscriptions, and the answer reaches the panel.
func TestHeadroomAsksTheProviderChooserForItsRoutes(t *testing.T) {
	var asked []string
	want := map[string]extension.ProviderQuota{"claude": {Label: "cap", Meter: true, Used: 40, Text: "24h 0.6/1.5sw"}}
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return routeQuotaChooser{quotas: want, asked: &asked}, nil
	}))
	m := buildModel(t)
	if m.headroomStart() == nil {
		t.Fatal("no headroom read with a provider chooser that reports quota")
	}
	m.update(m.headroomCmd()())
	if len(asked) == 0 || m.routeQuota["claude"] != want["claude"] {
		t.Fatalf("asked for %q, panel holds %+v", asked, m.routeQuota)
	}
	if lines := m.routeQuotaLines(40); len(lines) != 2 {
		t.Fatalf("panel drew %q", lines)
	}
}

// The routes' quota heads the details tab in one line whatever is
// selected, a session or a group: the CLI's name in the facts' label
// column, a short bar of the machine meters' colours and the fuller words,
// then a gap before the selection's own facts. Every width keeps it inside
// the column.
func TestRouteQuotaHeadsTheDetailsTab(t *testing.T) {
	capped := extension.ProviderQuota{Label: "cap", Meter: true, Used: 28, Text: "24h 0.42/1.5sw", Detail: "5h 0.14/0.65 · 24h 0.42/1.5"}
	session := shotModel()
	session.routeQuota = map[string]extension.ProviderQuota{"claude": capped}
	lines := detailText(session.sessionDetailLines(60))
	pad := spaces(railInset)
	if got, want := ansi.Strip(lines[0]), pad+"claude  "+ansi.Strip(gauge(28, detailQuotaBar, false))+" 5h 0.14/0.65 · 24h 0.42/1.5"; got != want {
		t.Fatalf("first line %q, want %q", got, want)
	}
	if !strings.Contains(lines[0], gauge(28, detailQuotaBar, false)) {
		t.Fatalf("the line does not draw the machine meters' gauge: %q", lines[0])
	}
	if lines[1] != "" || !strings.HasPrefix(ansi.Strip(lines[2]), pad+"cli") {
		t.Fatalf("want a gap, then the session's facts: %q", lines[:3])
	}

	group := shotModel()
	for i, row := range group.rows {
		if row.isGroup && row.group == "backend" {
			group.cursor = i
		}
	}
	group.routeQuota = map[string]extension.ProviderQuota{"claude": {Text: "unlocked · 48h runway"}}
	first := detailText(group.sessionDetailLines(60))[0]
	if got := ansi.Strip(first); got != pad+"claude  unlocked · 48h runway" {
		t.Fatalf("a group's first line %q, want the words alone", got)
	}
	if strings.Contains(first, gaugeGlyph) {
		t.Fatalf("a quota with no meter drew a bar: %q", ansi.Strip(first))
	}

	for _, width := range []int{20, 32, 46, 70, 120} {
		for i, line := range detailText(session.sessionDetailLines(width)) {
			if got := ansi.StringWidth(line); got > width {
				t.Errorf("at %d: line %d is %d wide: %q", width, i, got, ansi.Strip(line))
			}
		}
	}
}
