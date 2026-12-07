package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/sessioncost"
)

func opusSpend(usd float64) sessioncost.Spend {
	return sessioncost.Spend{Known: true, Models: []sessioncost.ModelSpend{{
		Model: "claude-opus-5-5", Provider: sessioncost.Anthropic, Priced: true, USD: usd,
		Tokens: sessioncost.Tokens{CacheRead: 9_200_000, Write1h: 220_000, Output: 61_000, Input: 140},
	}}}
}

func costModel(t *testing.T) (*Model, string) {
	t.Helper()
	m := buildModel(t)
	m.width, m.height = 120, 60
	createSession(t, m, "demo", t.TempDir(), "")
	m.applyCmd(t, nil)
	sess, ok := m.selected()
	if !ok {
		t.Fatal("no session selected")
	}
	return m, sess.ID
}

func costRail(m *Model) string { return railLinesText(m.railLines(64, m.listBodyHeight())) }

// The details header carries the selected session's spend as a share of a
// seat's week first and in dollars after it, and keeps it with the panel
// folded.
func TestDetailsHeaderShowsTheSelectedSessionsSpend(t *testing.T) {
	m, id := costModel(t)
	if rail := costRail(m); strings.Contains(rail, "cost n/a") || strings.Contains(rail, "click to explain") {
		t.Fatalf("before the first pass is read the panel should say nothing about cost:\n%s", rail)
	}
	m.Update(sessionCostMsg{spends: map[string]sessioncost.Spend{id: opusSpend(295)}})

	rail := costRail(m)
	for _, want := range []string{"▾ details  0.10 seat-wk · $295", "cost    about 0.10 seat-weeks · $295 at list price", "click to explain"} {
		if !strings.Contains(rail, want) {
			t.Fatalf("rail lacks %q:\n%s", want, rail)
		}
	}
	m.toggleRailFold(railFoldDetails)
	if rail := costRail(m); !strings.Contains(rail, "▸ details  0.10 seat-wk · $295") {
		t.Fatalf("folded details header dropped the spend:\n%s", rail)
	}
}

// A click on the cost row opens the breakdown that says what the numbers
// are, and a second click closes it.
func TestClickingTheCostRowExplainsIt(t *testing.T) {
	m, id := costModel(t)
	m.Update(sessionCostMsg{spends: map[string]sessioncost.Spend{id: opusSpend(4.93)}})

	click := func() {
		t.Helper()
		screen := ansi.Strip(m.viewListFrame())
		for y, line := range strings.Split(screen, "\n") {
			if i := strings.Index(line, "at list price"); i >= 0 {
				m.handleMouse(tea.MouseClickMsg{X: ansi.StringWidth(line[:i]), Y: y, Button: tea.MouseLeft})
				return
			}
		}
		t.Fatalf("no cost row on the board:\n%s", screen)
	}
	click()
	if !m.costOpen {
		t.Fatal("clicking the cost row did not open it")
	}
	rail := costRail(m)
	for _, want := range []string{"opus-5-5 <0.01 seat-wk · $4.93: 9.2M cache read", "220.0k cache write", "61.0k out, 140 in", "List price:", "Seat-week:", "$2,950 of Opus", "click to hide"} {
		if !strings.Contains(rail, want) {
			t.Fatalf("open breakdown lacks %q:\n%s", want, rail)
		}
	}
	if strings.Index(rail, "Seat-week:") > strings.Index(rail, "List price:") {
		t.Fatalf("the breakdown should explain the seat-week before the list price:\n%s", rail)
	}
	click()
	if m.costOpen || strings.Contains(costRail(m), "List price:") {
		t.Fatal("a second click left the breakdown open")
	}
}

// A seat-week is a Claude seat's: a Codex session shows its dollars alone,
// and a session with nothing priced reads n/a rather than $0.
func TestCostWithoutAClaudeSeatOrWithoutUsage(t *testing.T) {
	m, id := costModel(t)
	codex := sessioncost.Spend{Known: true, Models: []sessioncost.ModelSpend{{Model: "gpt-6.2-astra", Provider: sessioncost.OpenAI, Priced: true, USD: 9.08}}}
	m.Update(sessionCostMsg{spends: map[string]sessioncost.Spend{id: codex}})
	rail := costRail(m)
	if !strings.Contains(rail, "▾ details  $9.08") || strings.Contains(rail, "seat-wk") {
		t.Fatalf("a Codex session's header should read its dollars alone:\n%s", rail)
	}

	m.Update(sessionCostMsg{spends: map[string]sessioncost.Spend{}})
	m.costOpen = true
	rail = costRail(m)
	for _, want := range []string{"▾ details  cost n/a", "cost    n/a · click to hide", "No priced turn read yet."} {
		if !strings.Contains(rail, want) {
			t.Fatalf("an unread session lacks %q:\n%s", want, rail)
		}
	}
}

// Config replaces the built-in seat-week estimate family by family, and
// turning cost off takes it off the panel.
func TestCostConfigMovesTheSeatShareAndTurnsItOff(t *testing.T) {
	m, id := costModel(t)
	m.Update(sessionCostMsg{spends: map[string]sessioncost.Spend{id: opusSpend(295)}})
	m.cfg.Cost.SeatWeekUSD = map[string]float64{"opus": 5900}
	if rail := costRail(m); !strings.Contains(rail, "0.05 seat-wk · $295") {
		t.Fatalf("an opus seat-week of $5,900 should make $295 0.05:\n%s", rail)
	}
	off := false
	m.cfg.Cost.Enabled = &off
	if rail := costRail(m); strings.Contains(rail, "$295") || strings.Contains(rail, "cost") {
		t.Fatalf("cost turned off still paints:\n%s", rail)
	}
}

func TestCostFormatting(t *testing.T) {
	for v, want := range map[float64]string{0: "$0", 0.004: "<$0.01", 4.931: "$4.93", 99.99: "$99.99", 295.4: "$295", 2950: "$2,950", 12_345: "$12.3k"} {
		if got := formatUSD(v); got != want {
			t.Errorf("formatUSD(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{0: "0.00", 0.0004: "<0.01", 0.0049: "<0.01", 0.005: "0.01", 0.0167: "0.02", 0.1: "0.10", 1.4: "1.40"} {
		if got := formatSeatShare(v); got != want {
			t.Errorf("formatSeatShare(%v) = %q, want %q", v, got, want)
		}
	}
}

// With little room the header keeps the seat share, the measure that leads,
// and a session off a Claude seat keeps its dollars.
func TestShortCostBadgeKeepsTheSeatShare(t *testing.T) {
	seat := sessioncost.DefaultSeatWeek
	if got := ansi.Strip(costBadge(opusSpend(295), true, seat, true)); got != "0.10 seat-wk" {
		t.Fatalf("short Claude badge %q, want the seat share alone", got)
	}
	codex := sessioncost.Spend{Known: true, Models: []sessioncost.ModelSpend{{Model: "gpt-6.2-astra", Provider: sessioncost.OpenAI, Priced: true, USD: 9.08}}}
	for _, short := range []bool{false, true} {
		if got := ansi.Strip(costBadge(codex, true, seat, short)); got != "$9.08" {
			t.Fatalf("Codex badge (short %v) %q, want its dollars", short, got)
		}
	}
}
