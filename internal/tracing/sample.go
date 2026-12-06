package tracing

import (
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Tracing is on by default, which is only defensible because almost nothing is
// sent. A board that traced every pass and every tmux call would put roughly
// seven spans a second on the wire from every operator's machine, all day, to
// answer questions nobody is asking about the passes that went fine.
//
// So the decision is made at the end, when the outcome is known -- tail
// sampling. What survives is what somebody would actually go looking for: a
// failure, or something slow enough to have been felt. Everything else is kept
// at a low fixed rate, because a dataset holding only the bad ones cannot say
// what normal is, and "slow" has no meaning without it.
const (
	// SampleEnv overrides how much of the ordinary traffic is kept, as
	// one-in-N. Setting it to 1 keeps everything, which is what a deliberate
	// soak wants and what a shared board should never be left on.
	SampleEnv = "GATE_INBOX_TRACE_SAMPLE"

	// baselineRate is that N. A pass happens about twice a second, so ten
	// keeps one ordinary pass about every five seconds from every board:
	// enough that rates and percentiles hold up for a single board over a
	// short window, while still dropping 90% of the spans that would only
	// have confirmed things were fine.
	baselineRate = 10

	// slowEnough is the line above which a span is kept whatever the sampler
	// says. A quarter of a second is about where a person stops experiencing
	// a keystroke as instant, which is the thing this exists to catch.
	slowEnough = 250 * time.Millisecond
)

// Every rate above is a share of whatever is offered, so a path that runs a
// hundred times as often sends a hundred times as much: a board stuck polling
// back to back sent hundreds of spans a second under one name. The budget is
// the backstop. Each span name gets about keptPerWindow spans a window for
// each reason it is kept for, and a name that offered more than that in the
// last window is sampled harder in this one -- failures and slow spans too,
// past the budget, since a path failing a thousand times a second is a flood
// however it is labelled. The rate a span was kept at still goes on it, so
// sums still come out. Only the deliberate keep-everything soak is exempt.
const (
	// budgetWindow is how long a name's count runs before it sets the next
	// window's rate.
	budgetWindow = 10 * time.Second
	// keptPerWindow is two spans a second per name and reason: about what an
	// ordinary board keeps of its busiest names, far below a path gone hot.
	keptPerWindow = 20
)

// budget is what each span name offered this window, and the one-in-N the
// last window's counts set for it.
type budget struct {
	mu    sync.Mutex
	start time.Time
	seen  map[budgetKey]int
	rates map[budgetKey]int
}

// budgetKey is a span name and the reason it would be kept for. A struct
// rather than the two joined, which would allocate on every span offered.
type budgetKey struct{ reason, name string }

// spanBudget is the process's budget; keep spends from it.
var spanBudget = &budget{}

// rate counts one span offered under key and returns the one-in-N it is kept
// at: floor, or more for a key that offered over the budget last window. A
// window that ended long ago says nothing about now and sets no rate.
func (b *budget) rate(key budgetKey, floor int, now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if elapsed := now.Sub(b.start); b.seen == nil || elapsed >= budgetWindow {
		var rates map[budgetKey]int
		if b.seen != nil && elapsed < 2*budgetWindow {
			for k, n := range b.seen {
				if r := (n + keptPerWindow - 1) / keptPerWindow; r > 1 {
					if rates == nil {
						rates = map[budgetKey]int{}
					}
					rates[k] = r
				}
			}
		}
		b.start, b.seen, b.rates = now, map[budgetKey]int{}, rates
	}
	b.seen[key]++
	return max(floor, b.rates[key])
}

// keep decides whether these spans are worth the wire, and says why.
//
// The reason travels with them: a dataset that has dropped 90% of its ordinary
// traffic will otherwise be counted as if it were all of it, and every rate
// read off it will be wrong by a factor of ten. Summing sample.rate rather
// than counting rows is what makes the arithmetic come out.
//
// Every span is looked at, not only the root: a pass that was quick overall
// can hold the one slow tmux call somebody is looking for, and keeping the
// whole trace brings its context along.
func keep(spans []Span) (bool, []Attr) {
	return spanBudget.keep(spans, time.Now())
}

func (b *budget) keep(spans []Span, now time.Time) (bool, []Attr) {
	if len(spans) == 0 {
		return false, nil
	}
	if strings.HasPrefix(spans[0].Name, "account.") {
		return true, []Attr{{Key: "sample.reason", Value: "accounting"}, {Key: "sample.rate", Value: 1}}
	}
	baseline := baselineSample()
	reason, floor := "baseline", baseline
	switch {
	case slices.ContainsFunc(spans, func(span Span) bool { return span.Err != nil }):
		reason, floor = "error", 1
	case slices.ContainsFunc(spans, func(span Span) bool { return span.End.Sub(span.Start) >= slowEnough }):
		reason, floor = "slow", 1
	}
	if baseline <= 1 {
		if reason == "baseline" {
			reason = "all"
		}
		return true, []Attr{{Key: "sample.reason", Value: reason}, {Key: "sample.rate", Value: 1}}
	}
	rate := b.rate(budgetKey{reason, spans[0].Name}, floor, now)
	if rate > 1 && rand.IntN(rate) != 0 {
		return false, nil
	}
	return true, []Attr{{Key: "sample.reason", Value: reason}, {Key: "sample.rate", Value: rate}}
}

// baselineSample reads the override once per call rather than caching it, which
// costs one map lookup on a path that is already about to marshal JSON, and
// means an operator can change it without arguing with a running board.
func baselineSample() int {
	raw := os.Getenv(SampleEnv)
	if raw == "" {
		return baselineRate
	}
	rate, err := strconv.Atoi(raw)
	if err != nil || rate < 1 {
		return baselineRate
	}
	return rate
}
