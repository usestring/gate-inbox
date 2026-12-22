package tracing

import (
	"errors"
	"testing"
	"time"
)

func span(d time.Duration, err error) Span {
	start := time.Now()
	return Span{Name: "poll.pass", Start: start, End: start.Add(d), Err: err}
}

func reason(attrs []Attr) string {
	for _, attr := range attrs {
		if attr.Key == "sample.reason" {
			return attr.Value.(string)
		}
	}
	return ""
}

func rateOf(attrs []Attr) int {
	for _, attr := range attrs {
		if attr.Key == "sample.rate" {
			return attr.Value.(int)
		}
	}
	return 0
}

// freshBudget gives the test a budget nothing has spent from, so what another
// test offered cannot set the rate this one sees.
func freshBudget(t *testing.T) {
	t.Helper()
	was := spanBudget
	spanBudget = &budget{}
	t.Cleanup(func() { spanBudget = was })
}

// A failure is the whole reason anybody looks, so the sampler keeps every one
// a name has room for in its budget.
func TestAFailureIsAlwaysKept(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "1000000")
	for range 50 {
		kept, why := keep([]Span{span(time.Millisecond, errors.New("no server"))})
		if !kept {
			t.Fatal("a failed span was sampled away")
		}
		if reason(why) != "error" {
			t.Fatalf("kept for %q, want error", reason(why))
		}
	}
}

// Slow is what the operator felt, so it survives whatever the rate says.
func TestSomethingSlowIsAlwaysKept(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "1000000")
	for range 50 {
		kept, why := keep([]Span{span(slowEnough, nil)})
		if !kept {
			t.Fatal("a span over the slow threshold was sampled away")
		}
		if reason(why) != "slow" {
			t.Fatalf("kept for %q, want slow", reason(why))
		}
	}
}

// A child that failed counts, even when the root looks fine: the pass returned,
// but the tmux call under it did not.
func TestAFailedChildKeepsTheWholeTrace(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "1000000")
	kept, why := keep([]Span{span(time.Millisecond, nil), span(time.Millisecond, errors.New("boom"))})
	if !kept || reason(why) != "error" {
		t.Fatalf("kept=%v reason=%q; a failing child must keep its trace", kept, reason(why))
	}
}

// The ordinary majority is what makes this affordable to leave on.
func TestOrdinaryTrafficIsMostlyDropped(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "50")
	kept := 0
	for range 2000 {
		if ok, _ := keep([]Span{span(time.Millisecond, nil)}); ok {
			kept++
		}
	}
	if kept == 0 {
		t.Fatal("nothing ordinary was kept at all, so normal cannot be measured")
	}
	if kept > 200 {
		t.Fatalf("kept %d of 2000 at one-in-fifty; the sampler is not sampling", kept)
	}
}

// A dataset that dropped 98% of its traffic will be counted as if it were all
// of it unless the spans say otherwise, and every rate read off it will be
// wrong by the sample rate.
func TestAKeptSampleCarriesTheRateItStandsFor(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "50")
	for range 5000 {
		ok, why := keep([]Span{span(time.Millisecond, nil)})
		if !ok {
			continue
		}
		if reason(why) != "baseline" {
			continue
		}
		for _, attr := range why {
			if attr.Key == "sample.rate" && attr.Value == 50 {
				return
			}
		}
		t.Fatalf("a baseline sample carried %v, want sample.rate=50", why)
	}
	t.Fatal("no baseline sample was kept in 5000 tries")
}

// A deliberate soak needs everything, and has to be able to say so.
func TestSampleOneKeepsEverything(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "1")
	for range 100 {
		if ok, why := keep([]Span{span(time.Millisecond, nil)}); !ok {
			t.Fatalf("one-in-one dropped a span (reason %q)", reason(why))
		}
	}
}

// A pass that was quick overall keeps the one slow call inside it, and the
// pass comes along with it.
func TestASlowChildKeepsItsTrace(t *testing.T) {
	freshBudget(t)
	t.Setenv(SampleEnv, "1000000")
	kept, why := keep([]Span{span(time.Millisecond, nil), span(slowEnough, nil)})
	if !kept || reason(why) != "slow" {
		t.Fatalf("kept=%v reason=%q", kept, reason(why))
	}
}

// offer puts n spans named name through b at now, and returns how many were
// kept and every rate a kept one carried.
func offer(b *budget, name string, err error, n int, now time.Time) (int, map[int]bool) {
	kept, rates := 0, map[int]bool{}
	for range n {
		s := Span{Name: name, Start: now, End: now.Add(time.Millisecond), Err: err}
		if ok, why := b.keep([]Span{s}, now); ok {
			kept++
			rates[rateOf(why)] = true
		}
	}
	return kept, rates
}

// One path gone hot -- a board polling back to back -- must not put its
// every span on the wire. A window after it floods, the name is sampled down
// to its budget, and what is kept says the rate it stands for.
func TestOneHotNameIsSampledDownToItsBudget(t *testing.T) {
	t.Setenv(SampleEnv, "")
	b := &budget{}
	start := time.Now()
	offer(b, "hooks.read", nil, 50_000, start)

	kept, rates := offer(b, "hooks.read", nil, 50_000, start.Add(budgetWindow))
	want := 50_000 / keptPerWindow
	if len(rates) != 1 || !rates[want] {
		t.Fatalf("kept spans carried rates %v, want only %d", rates, want)
	}
	// About keptPerWindow are kept; the bounds are many deviations wide.
	if kept < 3 || kept > 5*keptPerWindow {
		t.Fatalf("kept %d of 50000 a window after the flood, want about %d", kept, keptPerWindow)
	}
}

// The budget is per name: one name flooding leaves every other at its own
// rate, and a name inside its budget keeps the baseline.
func TestAQuietNameKeepsTheBaselineRate(t *testing.T) {
	t.Setenv(SampleEnv, "")
	b := &budget{}
	start := time.Now()
	offer(b, "hooks.read", nil, 50_000, start)
	offer(b, "poll.pass", nil, baselineRate*keptPerWindow, start)

	next := start.Add(budgetWindow)
	if got := b.rate(budgetKey{"baseline", "poll.pass"}, baselineRate, next); got != baselineRate {
		t.Fatalf("a name inside its budget is sampled at one in %d, want the baseline %d", got, baselineRate)
	}
	if got := b.rate(budgetKey{"baseline", "ui.frame"}, baselineRate, next); got != baselineRate {
		t.Fatalf("a name never seen is sampled at one in %d, want the baseline %d", got, baselineRate)
	}
}

// A path that fails every time floods as surely as one that succeeds. Past the
// budget its failures are sampled too, and still say they are failures.
func TestAFloodOfFailuresIsSampledAndSaysSo(t *testing.T) {
	t.Setenv(SampleEnv, "")
	b := &budget{}
	start := time.Now()
	failure := errors.New("exit status 1")
	if kept, _ := offer(b, "tmux.has-session", failure, 500, start); kept != 500 {
		t.Fatalf("kept %d of 500 failures in a name's first window, want every one", kept)
	}
	s := Span{Name: "tmux.has-session", Start: start, End: start, Err: failure}
	_, rates := offer(b, "tmux.has-session", failure, 500, start.Add(budgetWindow))
	if want := 500 / keptPerWindow; len(rates) != 1 || !rates[want] {
		t.Fatalf("kept failures carried rates %v, want %d", rates, want)
	}
	for range 1000 {
		if ok, why := b.keep([]Span{s}, start.Add(budgetWindow)); ok {
			if reason(why) != "error" {
				t.Fatalf("a sampled failure was kept for %q, want error", reason(why))
			}
			return
		}
	}
	t.Fatal("no failure was kept in a thousand tries")
}

// A window that ended long ago says nothing about the traffic now.
func TestAnOldFloodSetsNoRate(t *testing.T) {
	t.Setenv(SampleEnv, "")
	b := &budget{}
	start := time.Now()
	offer(b, "hooks.read", nil, 50_000, start)
	if got := b.rate(budgetKey{"baseline", "hooks.read"}, baselineRate, start.Add(3*budgetWindow)); got != baselineRate {
		t.Fatalf("a flood two windows gone set one in %d, want the baseline %d", got, baselineRate)
	}
}

// The deliberate soak keeps everything, a flood included.
func TestTheSoakIsExemptFromTheBudget(t *testing.T) {
	t.Setenv(SampleEnv, "1")
	b := &budget{}
	start := time.Now()
	offer(b, "hooks.read", nil, 50_000, start)
	if kept, _ := offer(b, "hooks.read", nil, 1000, start.Add(budgetWindow)); kept != 1000 {
		t.Fatalf("the soak kept %d of 1000, want every one", kept)
	}
}
