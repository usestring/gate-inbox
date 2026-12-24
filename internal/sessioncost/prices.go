// Package sessioncost prices what a session has spent, from the token
// counts its own CLI writes into its transcript, at the provider's public
// API list price.
//
// A subscription seat is not billed per token, so for one the dollars are
// what the same tokens would have cost on the API. They are still the useful
// number: the seat's 7-day quota drains in proportion to them, model family
// by model family, which is what SeatWeek converts them into.
//
// This file is the one price table. Everything that turns tokens into
// dollars reads it through Cost.
package sessioncost

import (
	"regexp"
	"strings"
)

// PricesVersion is the date the table below was last checked against the
// providers' pricing pages; bump it with every edit.
const PricesVersion = "2026-12-24"

// Provider is whose list price a model is on. Only Anthropic models fill a
// Claude subscription seat, so only they count toward seat-weeks.
type Provider int

const (
	Anthropic Provider = iota
	OpenAI
)

// Rate is the list price of one million tokens of each kind, in USD. Long*
// apply instead when one request's prompt (uncached input, cache reads and
// cache writes together) exceeds LongThreshold tokens; Fast* replace Input
// and Output in fast mode.
type Rate struct {
	Provider Provider

	Input, Output, Write5m, Write1h, Read float64

	LongThreshold                                             float64
	LongInput, LongOutput, LongWrite5m, LongWrite1h, LongRead float64

	FastInput, FastOutput float64
}

// cached derives the prompt-cache rates Anthropic publishes as multipliers of
// the input rate: 1.25x for a 5 minute write, 2x for a 1 hour write.
func cached(in, out, read float64) Rate {
	return Rate{Provider: Anthropic, Input: in, Output: out, Write5m: in * 1.25, Write1h: in * 2, Read: read}
}

func (r Rate) fast(in, out float64) Rate { r.FastInput, r.FastOutput = in, out; return r }

// anthropicRates are Anthropic's published per-token prices
// (https://platform.claude.com/docs/en/about-claude/pricing: model pricing,
// prompt caching, fast mode, long context and data residency). Keys are model
// ids without a date suffix. Only Claude Haiku 5.5 is priced by prompt length.
var anthropicRates = map[string]Rate{
	"claude-fable-5-2":  cached(8, 40, 0.20).fast(16, 80),
	"claude-mythos-5-2": cached(8, 40, 0.20).fast(16, 80),
	"claude-opus-5-6":   cached(4, 20, 0.20),
	"claude-opus-5-5":   cached(4, 20, 0.20).fast(8, 40),
	"claude-sonnet-5-5": cached(2, 10, 0.10),
	"claude-haiku-5-5": func() Rate {
		r := cached(0.10, 0.50, 0.01)
		r.LongThreshold = 100_000
		r.LongInput, r.LongOutput, r.LongWrite5m, r.LongWrite1h, r.LongRead = 0.50, 2.50, 0.625, 1, 0.05
		return r
	}(),
	"claude-fable-5-1":  cached(10, 50, 0.25),
	"claude-mythos-5-1": cached(10, 50, 0.25),
	"claude-fable-5":    cached(10, 50, 1),
	"claude-mythos-5":   cached(10, 50, 1),
	"claude-opus-5":     cached(5, 25, 0.50).fast(10, 50),
	"claude-opus-4-8":   cached(5, 25, 0.50).fast(10, 50),
	"claude-opus-4-7":   cached(5, 25, 0.50),
	"claude-opus-4-6":   cached(5, 25, 0.50),
	"claude-opus-4-5":   cached(5, 25, 0.50),
	"claude-opus-4-1":   cached(15, 75, 1.50),
	"claude-opus-4":     cached(15, 75, 1.50),
	"claude-sonnet-5":   cached(2, 10, 0.20),
	"claude-sonnet-4-6": cached(3, 15, 0.30),
	"claude-sonnet-4-5": cached(3, 15, 0.30),
	"claude-sonnet-4":   cached(3, 15, 0.30),
	"claude-haiku-4-5":  cached(1, 5, 0.10),
}

// openAIRates are OpenAI's Standard-tier prices
// (https://developers.openai.com/api/docs/pricing), which is what a Codex
// session's tokens would cost on the API. A "30m write" is Write5m and a
// "12h write" Write1h; the long-context rates apply above 272K prompt tokens.
var openAIRates = map[string]Rate{
	"gpt-6.2-astra": long(row(8, 40, 0.40, 10, 20), 16, 60, 0.80, 20, 40),
	"gpt-6.2-sol":   long(row(2, 10, 0.10, 2.50, 5), 4, 15, 0.20, 5, 10),
	"gpt-6-astra":   long(row(10, 50, 1, 12.50, 25), 20, 75, 2, 25, 50),
	"gpt-6.1-sol":   long(row(2, 10, 0.10, 2.50, 5), 4, 15, 0.20, 5, 10),
	"gpt-6.1-terra": long(row(1, 5, 0.05, 1.25, 2.50), 2, 7.50, 0.10, 2.50, 5),
	"gpt-6-luna":    long(row(0.10, 0.50, 0.01, 0.125, 0.25), 0.20, 0.75, 0.02, 0.25, 0.50),
	"gpt-6-sol":     long(row(2, 10, 0.20, 2.50, 5), 4, 15, 0.40, 5, 10),
	"gpt-5.6-sol":   long(row(5, 30, 0.50, 6.25, 12.50), 10, 45, 1, 12.50, 25),
	"gpt-5.6-terra": long(row(2, 12, 0.20, 2.50, 5), 4, 18, 0.40, 5, 10),
	"gpt-5.6-luna":  long(row(0.20, 1.20, 0.02, 0.25, 0.50), 0.40, 1.80, 0.04, 0.50, 1),
	"gpt-5.5":       long(row(5, 30, 0.50, 0, 0), 10, 45, 1, 0, 0),
	"gpt-5.5-pro":   long(row(30, 180, 0, 0, 0), 60, 270, 0, 0, 0),
	"gpt-5.4":       long(row(2.50, 15, 0.25, 0, 0), 5, 22.50, 0.50, 0, 0),
	"gpt-5.4-pro":   long(row(30, 180, 0, 0, 0), 60, 270, 0, 0, 0),
	"gpt-5.4-mini":  row(0.75, 4.50, 0.075, 0, 0),
	"gpt-5.4-nano":  row(0.20, 1.25, 0.02, 0, 0),
	"gpt-5.3-codex": row(1.75, 14, 0.175, 0, 0),
	"gpt-5.2":       row(1.75, 14, 0.175, 0, 0),
	"gpt-5.2-pro":   row(21, 168, 0, 0, 0),
	"gpt-5.1":       row(1.25, 10, 0.125, 0, 0),
	"gpt-5":         row(1.25, 10, 0.125, 0, 0),
	"gpt-5-mini":    row(0.25, 2, 0.025, 0, 0),
	"gpt-5-nano":    row(0.05, 0.40, 0.005, 0, 0),
	"gpt-5-pro":     row(15, 120, 0, 0, 0),
}

// row builds an OpenAI rate from a price-list row. A price the list does not
// publish (0) is the input rate: no caching discount, no separate write
// charge.
func row(in, out, read, w5, w1 float64) Rate {
	return Rate{Provider: OpenAI, Input: in, Output: out, Read: orInput(read, in), Write5m: orInput(w5, in), Write1h: orInput(w1, in)}
}

func long(r Rate, in, out, read, w5, w1 float64) Rate {
	r.LongThreshold = 272_000
	r.LongInput, r.LongOutput = in, out
	r.LongRead, r.LongWrite5m, r.LongWrite1h = orInput(read, in), orInput(w5, in), orInput(w1, in)
	return r
}

func orInput(v, in float64) float64 {
	if v <= 0 {
		return in
	}
	return v
}

// rates is both tables under one lookup; their keys never collide.
var rates = func() map[string]Rate {
	all := make(map[string]Rate, len(anthropicRates)+len(openAIRates))
	for k, v := range anthropicRates {
		all[k] = v
	}
	for k, v := range openAIRates {
		all[k] = v
	}
	return all
}()

// Usage is one response's tokens in mutually exclusive buckets, and the
// options that raise their price.
type Usage struct {
	Input, CacheRead, Write5m, Write1h, Output int64
	// Fast is fast mode; US is US-only inference, which Anthropic prices at
	// 1.1x every category.
	Fast, US bool
	// Request is one request's prompt, for a Usage that sums several: a
	// long-context price is decided per request, not by the sum. Zero means
	// the Usage is one request.
	Request int64
}

// prompt is what the long-context threshold is measured against.
func (u Usage) prompt() int64 {
	if u.Request > 0 {
		return u.Request
	}
	return u.Input + u.CacheRead + u.Write5m + u.Write1h
}

const usInference = 1.1

var dateSuffix = regexp.MustCompile(`-\d{8}$`)

// normalize is the id a model is priced under: lower case, without a
// provider prefix ("openai/"), a reasoning suffix ("(high)"), a context
// suffix ("[1m]") or a date suffix ("-20261101").
func normalize(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	if i := strings.IndexAny(m, "(["); i > 0 {
		m = m[:i]
	}
	return dateSuffix.ReplaceAllString(strings.TrimSpace(m), "")
}

// lookup finds model's rate: an exact id, else the longest table id that
// prefixes it at a "-" boundary, which prices a dated or suffixed variant.
// An unknown model has no rate rather than a guessed one.
func lookup(model string) (Rate, bool) {
	m := normalize(model)
	if r, ok := rates[m]; ok {
		return r, true
	}
	best := ""
	for k := range rates {
		if len(k) > len(best) && strings.HasPrefix(m, k+"-") {
			best = k
		}
	}
	if best == "" {
		return Rate{}, false
	}
	return rates[best], true
}

// Cost is the list-price cost of u on model, in USD. ok is false when the
// table does not price model; its tokens are then counted but never as $0.
func Cost(model string, u Usage) (usd float64, provider Provider, ok bool) {
	r, ok := lookup(model)
	if !ok {
		return 0, 0, false
	}
	in, out, w5, w1, read := r.Input, r.Output, r.Write5m, r.Write1h, r.Read
	isLong := r.LongThreshold > 0 && float64(u.prompt()) > r.LongThreshold
	if isLong {
		in, out = max(orInput(r.LongInput, r.Input), in), max(orInput(r.LongOutput, r.Output), out)
		w5, w1, read = max(orInput(r.LongWrite5m, r.Write5m), w5), max(orInput(r.LongWrite1h, r.Write1h), w1), max(orInput(r.LongRead, r.Read), read)
	}
	if u.Fast {
		// Fast mode prices input and output higher and the cache rates scale
		// with input. A model with no published fast price is charged twice
		// its base, as every published one is.
		fin, fout := r.FastInput, r.FastOutput
		if fin <= 0 {
			fin = 2 * r.Input
		}
		if fout <= 0 {
			fout = 2 * r.Output
		}
		if isLong && r.Input > 0 {
			fin *= in / r.Input
		}
		if isLong && r.Output > 0 {
			fout *= out / r.Output
		}
		fin, fout = max(fin, in), max(fout, out)
		scale := 1.0
		if in > 0 {
			scale = fin / in
		}
		in, out, w5, w1, read = fin, fout, w5*scale, w1*scale, read*scale
	}
	const mtok = 1e6
	usd = (float64(max(u.Input, 0))*in + float64(max(u.CacheRead, 0))*read +
		float64(max(u.Write5m, 0))*w5 + float64(max(u.Write1h, 0))*w1 + float64(max(u.Output, 0))*out) / mtok
	if u.US {
		usd *= usInference
	}
	return usd, r.Provider, true
}
