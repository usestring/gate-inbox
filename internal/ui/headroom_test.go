package ui

import (
	"context"
	"slices"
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

// A route's quota is its CLI's own group: the name as a heading, then a
// line per row, each the label, a bar of the machine meters' width and
// colour ramp, the share used and the words, all within the rail.
func TestRouteQuotaDrawsARowPerWindowUnderItsCLIsName(t *testing.T) {
	const width = 40
	m := Model{routeQuota: map[string][]extension.ProviderQuota{"claude": {
		{Label: "5h", Meter: true, Used: 11.4, Text: "0.07/0.65sw"},
		{Label: "24h", Meter: true, Used: 64.6, Text: "0.97/1.5sw and more words than fit"},
	}}}
	lines := m.routeQuotaLines(width)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want the heading and two rows: %q", len(lines), lines)
	}
	pad := spaces(railInset)
	if got := ansi.Strip(lines[0]); got != pad+"claude" {
		t.Fatalf("heading %q, want the CLI's name", got)
	}
	room := width - railInset - 5 - meterWidth(width) - 5
	for i, want := range []string{
		pad + "5h   " + ansi.Strip(gauge(11.4, meterWidth(width), false)) + "  11% 0.07/0.65sw",
		pad + "24h  " + ansi.Strip(gauge(64.6, meterWidth(width), false)) + "  65% " + textfmt.TruncateWidth("0.97/1.5sw and more words than fit", room-1, "…"),
	} {
		row := ansi.Strip(lines[i+1])
		if row != want {
			t.Errorf("row %d %q, want %q: label, bar, share and words", i, row, want)
		}
		if got := ansi.StringWidth(row); got > width {
			t.Errorf("row %d width = %d, want at most %d: %q", i, got, width, row)
		}
	}
	if !strings.Contains(lines[1], gauge(11.4, meterWidth(width), false)) || !strings.Contains(lines[2], gauge(64.6, meterWidth(width), false)) {
		t.Errorf("rows do not draw the machine meters' gauge: %q", lines[1:])
	}
}

// A row without a meter is its words alone, dimmed, under the same heading.
func TestRouteQuotaWithoutAMeterIsWordsAlone(t *testing.T) {
	m := Model{routeQuota: map[string][]extension.ProviderQuota{"claude": {{Label: "5h", Text: "0.07sw"}}}}
	row := m.routeQuotaLines(40)[1]
	if got := ansi.Strip(row); got != spaces(railInset)+"5h   0.07sw" {
		t.Fatalf("row %q, want the label and words alone", got)
	}
	if strings.Contains(row, gaugeGlyph) || strings.Contains(row, "%") {
		t.Fatalf("a row with no meter drew one: %q", ansi.Strip(row))
	}
}

// The machine meters, the subscription block and each route's group are
// told apart by a blank line and a heading each, and a CLI whose route
// reports its quota is not listed again under subscription. A CLI whose
// route has no rows to show stays under subscription.
func TestRouteQuotaIsAGroupApartFromTheMachineAndSubscriptions(t *testing.T) {
	panel := func(routes map[string][]extension.ProviderQuota) string {
		m := &Model{width: 120, height: 34,
			headroom:   map[string]string{"claude": "own login 90%", "codex": "5h 80%"},
			routeQuota: routes,
		}
		var plain []string
		for _, line := range m.computerLines(40) {
			plain = append(plain, strings.TrimSpace(ansi.Strip(line)))
		}
		return strings.Join(plain, "\n")
	}
	text := panel(map[string][]extension.ProviderQuota{"claude": {
		{Label: "5h", Meter: true, Used: 11, Text: "0.07/0.65sw"},
		{Label: "24h", Meter: true, Used: 18, Text: "0.26/1.5sw"},
	}})
	sub := strings.Index(text, "\n\nsubscription\ncodex")
	group := strings.Index(text, "\n\nclaude\n5h")
	if sub < 0 || group < sub || !strings.Contains(text[group:], "\n24h") {
		t.Fatalf("want the subscription block, then claude's group with both rows, each after a blank line:\n%s", text)
	}
	if strings.Contains(text, "own login 90%") {
		t.Fatalf("claude listed under subscription too:\n%s", text)
	}
	if text := panel(map[string][]extension.ProviderQuota{"claude": nil}); !strings.Contains(text, "own login 90%") || strings.Contains(text, "\n\nclaude") {
		t.Fatalf("a route with no rows should leave claude under subscription and draw no group:\n%s", text)
	}
}

// routeQuotaChooser routes launches and reports its routes' quota.
type routeQuotaChooser struct {
	quotas map[string][]extension.ProviderQuota
	asked  *[]string
}

func (routeQuotaChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return "", nil
}

func (c routeQuotaChooser) ProviderQuotas(_ context.Context, names []string) map[string][]extension.ProviderQuota {
	*c.asked = names
	return c.quotas
}

// A build whose provider chooser reports its routes' quota is asked for it
// on the panel's interval, even with no account chooser to report the
// subscriptions, and the answer reaches the panel.
func TestHeadroomAsksTheProviderChooserForItsRoutes(t *testing.T) {
	var asked []string
	want := map[string][]extension.ProviderQuota{"claude": {
		{Label: "5h", Meter: true, Used: 40, Text: "0.26/0.65sw"},
		{Label: "24h", Meter: true, Used: 40, Text: "0.6/1.5sw"},
	}}
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return routeQuotaChooser{quotas: want, asked: &asked}, nil
	}))
	m := buildModel(t)
	if m.headroomStart() == nil {
		t.Fatal("no headroom read with a provider chooser that reports quota")
	}
	m.update(m.headroomCmd()())
	if len(asked) == 0 || !slices.Equal(m.routeQuota["claude"], want["claude"]) {
		t.Fatalf("asked for %q, panel holds %+v", asked, m.routeQuota)
	}
	if lines := m.routeQuotaLines(40); len(lines) != 3 {
		t.Fatalf("panel drew %q", lines)
	}
}

// The routes' quota is the system panel's alone: the details tab shows the
// selection's facts and nothing of it.
func TestRouteQuotaStaysOutOfTheDetailsTab(t *testing.T) {
	m := shotModel()
	m.routeQuota = map[string][]extension.ProviderQuota{"claude": {{Label: "5h", Meter: true, Used: 11, Text: "0.07/0.65sw"}}}
	for _, line := range detailText(m.sessionDetailLines(60)) {
		if got := ansi.Strip(line); strings.Contains(got, "claude ") || strings.Contains(got, "0.07/0.65sw") || strings.Contains(line, gaugeGlyph) {
			t.Fatalf("the details tab drew the route's quota: %q", got)
		}
	}
}
