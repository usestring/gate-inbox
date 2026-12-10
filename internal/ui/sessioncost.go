package ui

import (
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/sessioncost"
	"github.com/usestring/gate-inbox/internal/store"
)

// A session's spend is what its tokens would cost at API list price, read
// from the transcript its CLI keeps (see internal/sessioncost), and for
// Claude models that spend as a share of a subscription seat's 7-day quota.
// Nothing else on the board says what a session has used, and the CLIs only
// say it for the whole account, once the account is nearly out.
//
// The refresher runs beside the history index on the same targets and hands
// the UI a copy of every session's spend whenever one moves. The details
// panel heads itself with the selected session's, and its cost row opens a
// breakdown that says what the numbers are.

const (
	// sessionCostInterval is the idle cadence: one stat per transcript. A
	// turn takes longer than this, so the figure trails the session by less
	// than a turn.
	sessionCostInterval = 5 * time.Second
	// sessionCostBudget bounds one pass's reading. Pricing skips every line
	// but an assistant turn's, at several hundred MB/s, so a cold board of
	// long sessions catches up in a pass or two.
	sessionCostBudget  = 128 << 20
	sessionCostCatchUp = 50 * time.Millisecond
	// SessionCostEnv turns the refresher off when set to "off", as
	// [cost] enabled = false does.
	SessionCostEnv = "GATE_INBOX_SESSION_COST"
)

// sessionCostMsg carries every session's spend, replacing the last.
type sessionCostMsg struct {
	spends map[string]sessioncost.Spend
}

func (m *Model) sessionCostOn() bool {
	return m.cfg.Cost.On() && !strings.EqualFold(strings.TrimSpace(os.Getenv(SessionCostEnv)), "off")
}

// seatWeek is the dollars one seat-week holds per family, config's values
// over the built-in estimate.
func (m *Model) seatWeek() sessioncost.SeatWeek {
	return sessioncost.DefaultSeatWeek.WithOverrides(m.cfg.Cost.SeatWeekUSD)
}

// currentCostTargets is the last pass's transcripts for the spend refresher.
func (p *poller) currentCostTargets() []search.Target {
	if p.costLocator == nil {
		return p.currentHistoryTargets()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.costTargets
}

func costTargets(targets []search.Target) []sessioncost.Target {
	out := make([]sessioncost.Target, 0, len(targets))
	for _, t := range targets {
		out = append(out, sessioncost.Target{Key: t.Key, Format: t.Tool, Path: t.Path})
	}
	return out
}

// runSessionCost keeps every session's spend current until the program
// exits. Like the history refresher it sends from its own goroutine, so a UI
// suspended inside a tmux attach never holds a pass up.
func (m *Model) runSessionCost(send func(tea.Msg)) {
	poller := m.poller
	book := sessioncost.NewBook()
	pending := make(chan tea.Msg, 1)
	go func() {
		for msg := range pending {
			send(msg)
		}
	}()
	ticker := time.NewTicker(sessionCostInterval)
	defer ticker.Stop()
	sent := false
	for {
		targets := poller.currentCostTargets()
		if targets == nil {
			// No pass has listed the board yet.
			<-ticker.C
			continue
		}
		changed, done := book.Refresh(costTargets(targets), sessionCostBudget)
		// The first pass always reports, so a board with nothing to price
		// still learns that its sessions read n/a.
		if changed || !sent {
			sent = true
			msg := sessionCostMsg{spends: book.Spends()}
			// The newest copy replaces one the UI has not taken yet.
			select {
			case <-pending:
			default:
			}
			pending <- msg
		}
		if !done {
			time.Sleep(sessionCostCatchUp)
			continue
		}
		<-ticker.C
	}
}

// formatUSD reads a dollar amount at the precision that matters at its size.
func formatUSD(v float64) string {
	switch {
	case v <= 0:
		return "$0"
	case v < 0.01:
		return "<$0.01"
	case v < 100:
		return fmt.Sprintf("$%.2f", v)
	case v < 10_000:
		n := int(math.Round(v))
		if n >= 1000 {
			return fmt.Sprintf("$%d,%03d", n/1000, n%1000)
		}
		return fmt.Sprintf("$%d", n)
	}
	return fmt.Sprintf("$%.1fk", v/1000)
}

// formatSeatShare reads seat-weeks as a decimal to two places, the unit the
// quota bars count in. A share too small to round to 0.01 reads "<0.01"
// rather than 0.00, which would say the session spent nothing.
func formatSeatShare(weeks float64) string {
	if weeks > 0 && weeks < 0.005 {
		return "<0.01"
	}
	return fmt.Sprintf("%.2f", weeks)
}

// selectedSpend is the selected session's spend. agent is false for a group
// or a terminal tab, which have none to show; known is false for an agent
// whose transcript the board cannot price yet.
func (m *Model) selectedSpend() (spend sessioncost.Spend, sess store.Session, agent, known bool) {
	// Until the refresher's first pass lands nothing has been read, and n/a
	// would claim a Claude session cannot be priced.
	if !m.sessionCostOn() || m.sessionCosts == nil {
		return sessioncost.Spend{}, store.Session{}, false, false
	}
	if _, group := m.selectedGroup(); group {
		return sessioncost.Spend{}, store.Session{}, false, false
	}
	sess, ok := m.selected()
	if !ok || m.isShell(sess.Tool) {
		return sessioncost.Spend{}, sess, false, false
	}
	spend, known = m.sessionCosts[sess.ID]
	return spend, sess, true, known && spend.Known
}

// costBadge is the details header's summary: "0.14 seat-wk · $4.12", the
// dollars alone off a Claude seat, or "cost n/a". The seat share leads: a
// subscription is spent in seat-weeks, and its list-price dollars are only
// a way to count them. short keeps the seat share alone.
func costBadge(spend sessioncost.Spend, known bool, seat sessioncost.SeatWeek, short bool) string {
	if !known {
		return subtleStyle.Render("cost n/a")
	}
	usd := valueStyle.Render(formatUSD(spend.USD()))
	if spend.Unpriced() {
		usd += subtleStyle.Render("+")
	}
	weeks, ok := spend.SeatWeeks(seat)
	if !ok {
		return usd
	}
	share := valueStyle.Render(formatSeatShare(weeks)) + subtleStyle.Render(" seat-wk")
	if short {
		return share
	}
	return share + subtleStyle.Render(" · ") + usd
}

// detailsHeadBadge fits the badge into the room the header row leaves.
func (m *Model) detailsHeadBadge(room int) string {
	spend, _, agent, known := m.selectedSpend()
	if !agent || room < 6 {
		return ""
	}
	seat := m.seatWeek()
	for _, short := range []bool{false, true} {
		if badge := costBadge(spend, known, seat, short); textfmt.Width(badge) <= room {
			return badge
		}
	}
	return ""
}

// costLines is the details panel's cost row and, while it is open, the
// breakdown that explains it. Each line carries cost so a click on any of
// them opens or closes it.
func (m *Model) costLines(pad string, room int) []contentLine {
	spend, sess, agent, known := m.selectedSpend()
	if !agent {
		return nil
	}
	seat := m.seatWeek()
	hint := "click to explain"
	if m.costOpen {
		hint = "click to hide"
	}
	var parts []string
	switch {
	case known:
		if weeks, ok := spend.SeatWeeks(seat); ok {
			parts = append(parts, subtleStyle.Render("about ")+valueStyle.Render(formatSeatShare(weeks))+subtleStyle.Render(" seat-weeks"))
		}
		parts = append(parts, valueStyle.Render(formatUSD(spend.USD()))+subtleStyle.Render(" at list price"))
	default:
		parts = append(parts, subtleStyle.Render("n/a"))
	}
	parts = append(parts, subtleStyle.Render(hint))
	// Laid out like the facts above it: the label in railFact's column, the
	// value wrapped at its " · " breaks under itself.
	indent := pad + spaces(railFactLabelWidth)
	inner := max(room-railFactLabelWidth, 1)
	lead := pad + labelStyle.Render(padRight("cost", railFactLabelWidth))
	var out []contentLine
	for _, line := range wrapParts(parts, subtleStyle.Render(" · "), inner) {
		out = append(out, contentLine{text: lead + textfmt.TruncateWidth(line, inner, "…"), cost: true})
		lead = indent
	}
	if !m.costOpen {
		return out
	}
	add := func(text string) {
		for _, line := range strings.Split(ansi.Wordwrap(text, inner, ""), "\n") {
			out = append(out, contentLine{text: indent + subtleStyle.Render(line), cost: true})
		}
	}
	if !known {
		format := historyToolFormats(m.cfg)[sess.Tool]
		if format == "" {
			format = sess.Tool
		}
		if !sessioncost.Readable(format) {
			add("This CLI's transcript has no token counts to price.")
		} else {
			add("No priced turn read yet.")
		}
		return out
	}
	for _, model := range spend.Models {
		add(modelSpendLine(model, seat))
	}
	if _, ok := spend.SeatWeeks(seat); ok {
		add(fmt.Sprintf("Seat-week: what one Claude seat's 7-day quota holds at list price, about %s of Opus, %s of Fable, %s of Sonnet or Haiku. An estimate; [cost] seat_week_usd in config.toml changes it.",
			formatUSD(seat[sessioncost.Opus]), formatUSD(seat[sessioncost.Fable]), formatUSD(seat[sessioncost.Sonnet])))
	} else {
		add("Seat-week: only Claude models use a Claude seat.")
	}
	add("List price: these tokens on the provider's API, at prices of " + sessioncost.PricesVersion + ". A subscription is not billed this; its quota drains with it.")
	return out
}

// modelSpendLine is one model's share of a seat-week when it fills a Claude
// seat, its dollars, and the tokens behind them in the order they usually
// rank in a long session.
func modelSpendLine(m sessioncost.ModelSpend, seat sessioncost.SeatWeek) string {
	usd := formatUSD(m.USD)
	if !m.Priced {
		usd = "unpriced"
	} else if weeks, ok := (sessioncost.Spend{Models: []sessioncost.ModelSpend{m}}).SeatWeeks(seat); ok {
		usd = formatSeatShare(weeks) + " seat-wk · " + usd
	}
	type kind struct {
		label string
		n     int64
	}
	kinds := []kind{
		{"cache read", m.Tokens.CacheRead},
		{"cache write", m.Tokens.Write5m + m.Tokens.Write1h},
		{"out", m.Tokens.Output},
		{"in", m.Tokens.Input},
	}
	var parts []string
	for _, k := range kinds {
		if k.n > 0 {
			parts = append(parts, humanTokens(int(k.n))+" "+k.label)
		}
	}
	return fmt.Sprintf("%s %s: %s", strings.TrimPrefix(m.Model, "claude-"), usd, strings.Join(parts, ", "))
}
