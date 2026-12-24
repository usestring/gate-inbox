package sessioncost

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// One million tokens of each kind costs exactly the list price of that kind,
// so every column of the table is reachable and none is crossed with another.
func TestCostPricesEachTokenKindAtItsListRate(t *testing.T) {
	const m = 1_000_000
	for _, tc := range []struct {
		model string
		u     Usage
		want  float64
	}{
		{"claude-opus-5-5", Usage{Input: m}, 4},
		{"claude-opus-5-5", Usage{Output: m}, 20},
		{"claude-opus-5-5", Usage{CacheRead: m}, 0.20},
		{"claude-opus-5-5", Usage{Write5m: m}, 5},
		{"claude-opus-5-5", Usage{Write1h: m}, 8},
		{"claude-opus-5-6", Usage{Input: m, Output: m, CacheRead: m, Write5m: m, Write1h: m}, 4 + 20 + 0.20 + 5 + 8},
		// No published fast price: charged at twice the base rate.
		{"claude-opus-5-6", Usage{Input: m, Output: m, Fast: true}, 8 + 40},
		{"claude-fable-5-2", Usage{Input: m, Output: m}, 48},
		{"claude-sonnet-5-5", Usage{Input: m, Output: m, CacheRead: m}, 12.10},
		{"claude-haiku-4-5", Usage{Write1h: m}, 2},
		// Many short requests: OpenAI prices a prompt over 272K at its long rate.
		{"gpt-5.6-luna", Usage{Input: m, CacheRead: m, Output: m, Request: 50_000}, 0.20 + 0.02 + 1.20},
	} {
		got, _, ok := Cost(tc.model, tc.u)
		if !ok || !near(got, tc.want) {
			t.Errorf("Cost(%s, %+v) = %v, %v; want %v", tc.model, tc.u, got, ok, tc.want)
		}
	}
}

func TestCostAppliesFastLongAndUSPrices(t *testing.T) {
	const m = 1_000_000
	// Fast mode doubles Opus 5.5's input and output, and the cache rates
	// scale with input.
	if got, _, _ := Cost("claude-opus-5-5", Usage{Input: m, CacheRead: m, Output: m, Fast: true}); !near(got, 8+0.40+40) {
		t.Errorf("fast opus = %v, want 48.40", got)
	}
	// A model with no published fast price is charged twice its base.
	if got, _, _ := Cost("claude-sonnet-5-5", Usage{Input: m, Fast: true}); !near(got, 4) {
		t.Errorf("fast sonnet = %v, want 4", got)
	}
	// Haiku 5.5 is priced by prompt length: over 100K the whole request
	// moves to the long rates.
	if got, _, _ := Cost("claude-haiku-5-5", Usage{Input: 100_000}); !near(got, 0.01) {
		t.Errorf("haiku at the threshold = %v, want the short rate 0.01", got)
	}
	if got, _, _ := Cost("claude-haiku-5-5", Usage{Input: 150_000, Output: 1_000}); !near(got, 0.075+0.0025) {
		t.Errorf("long haiku = %v, want 0.0775", got)
	}
	// OpenAI's long rates start above 272K prompt tokens, and Request says
	// which request's prompt decides when a Usage sums several.
	if got, _, _ := Cost("gpt-6.2-astra", Usage{Input: 300_000}); !near(got, 300_000*16/1e6) {
		t.Errorf("long gpt-6.2-astra = %v, want 4.8", got)
	}
	if got, _, _ := Cost("gpt-6.2-astra", Usage{Input: 300_000, Request: 150_000}); !near(got, 300_000*8/1e6) {
		t.Errorf("two short requests summing past the threshold = %v, want the short rate 2.4", got)
	}
	// US-only inference is 1.1x everything.
	if got, _, _ := Cost("claude-opus-5-5", Usage{Input: m, Output: m, US: true}); !near(got, 24*1.1) {
		t.Errorf("us opus = %v, want 26.4", got)
	}
}

func TestCostNamesModelsTheWayTheCLIsWriteThem(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-opus-5-5-20261101", "claude-opus-5-5[1m]", "anthropic/claude-opus-5-5", " Claude-Opus-5-5 "} {
		if got, p, ok := Cost(model, Usage{Input: 1_000_000}); !ok || p != Anthropic || !near(got, 4) {
			t.Errorf("Cost(%q) = %v, %v, %v; want 4 on the Opus 5.5 rate", model, got, p, ok)
		}
	}
	if got, p, ok := Cost("openai/gpt-6.1-sol(high)", Usage{Input: 1_000_000, Request: 50_000}); !ok || p != OpenAI || !near(got, 2) {
		t.Errorf("gpt-6.1-sol(high) = %v, %v, %v; want 2 on OpenAI", got, p, ok)
	}
	// The longest id wins: claude-opus-5-5 is not priced as claude-opus-5.
	if got, _, _ := Cost("claude-opus-5-5-preview", Usage{Input: 1_000_000}); !near(got, 4) {
		t.Errorf("claude-opus-5-5-preview = %v, want 4", got)
	}
	for _, model := range []string{"gemini-3-pro", "codex-auto-review", "claude", "<synthetic>", ""} {
		if _, _, ok := Cost(model, Usage{Input: 1}); ok {
			t.Errorf("%q is priced; an unknown model must stay unpriced, never $0", model)
		}
	}
}

func TestSeatWeeksConvertDollarsFamilyByFamily(t *testing.T) {
	s := Spend{Known: true, Models: []ModelSpend{
		{Model: "claude-opus-5-5", Provider: Anthropic, Priced: true, USD: 295},
		{Model: "claude-fable-5-2", Provider: Anthropic, Priced: true, USD: 150},
		{Model: "claude-haiku-4-5", Provider: Anthropic, Priced: true, USD: 24},
		// Neither of these fills a Claude seat.
		{Model: "gpt-6.1-sol", Provider: OpenAI, Priced: true, USD: 1000},
		{Model: "gemini-3-pro", Priced: false},
	}}
	weeks, ok := s.SeatWeeks(DefaultSeatWeek)
	if !ok || !near(weeks, 0.1+0.1+0.01) {
		t.Fatalf("SeatWeeks = %v, %v; want 0.21", weeks, ok)
	}
	if !near(s.USD(), 295+150+24+1000) || !s.Unpriced() {
		t.Fatalf("USD = %v, Unpriced = %v; want 1469 and true", s.USD(), s.Unpriced())
	}
	if _, ok := (Spend{Known: true, Models: []ModelSpend{{Model: "gpt-6.1-sol", Provider: OpenAI, Priced: true, USD: 5}}}).SeatWeeks(DefaultSeatWeek); ok {
		t.Fatal("a Codex session reads as using a Claude seat")
	}
}

func TestSeatWeekOverridesReplaceNamedFamiliesOnly(t *testing.T) {
	seat := DefaultSeatWeek.WithOverrides(map[string]float64{"Opus": 3100, "sonnet": 0, "gemini": 9})
	if seat[Opus] != 3100 || seat[Fable] != DefaultSeatWeek[Fable] || seat[Sonnet] != DefaultSeatWeek[Sonnet] || seat[Other] != DefaultSeatWeek[Other] {
		t.Fatalf("overridden = %v, want opus alone moved", seat)
	}
	for model, want := range map[string]Family{"claude-opus-5-5": Opus, "claude-mythos-5-2": Fable, "claude-fable-5": Fable, "claude-sonnet-4-6": Sonnet, "claude-haiku-5-5": Haiku, "claude-next": Other} {
		if got := FamilyOf(model); got != want {
			t.Errorf("FamilyOf(%s) = %v, want %v", model, got, want)
		}
	}
}
