package ui

import (
	"math"
	"runtime/metrics"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/tracetest"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// The hook mailbox reads have no span each, so the pass that made them is
// where their count and cost are read from.
func TestAPassSpanCarriesItsMailboxReads(t *testing.T) {
	spans := tracetest.Capture(t)
	started := time.Now()
	tracePass(started, nil, passStat{
		sessions:  2,
		mailboxes: hooks.ReadTally{Reads: 7, Found: 3, Took: 4 * time.Millisecond},
	}, nil)
	pass := tracetest.One(t, spans(), "poll.pass")
	if pass.Attr("mailbox.reads") != int64(7) || pass.Attr("mailbox.found") != int64(3) {
		t.Errorf("mailbox reads = %v found = %v, want 7 and 3", pass.Attr("mailbox.reads"), pass.Attr("mailbox.found"))
	}
	if pass.Attr("mailbox.took") != 4.0 {
		t.Errorf("mailbox.took = %v, want 4 (ms)", pass.Attr("mailbox.took"))
	}
}

// A dotted phase is a stretch accumulated inside the phase above it. Laying
// it out as a span of its own would put derive.status beside derive in the
// waterfall and double the pass's apparent cost; it has to ride its parent.
func TestAccumulatedPartsRideThePhaseTheyBelongTo(t *testing.T) {
	grouped := groupPhases(passPhases{
		lock:   time.Millisecond,
		derive: 30 * time.Millisecond,
		status: 28 * time.Millisecond,
		inbox:  time.Millisecond,
		admin:  2 * time.Millisecond,
		mu:     time.Millisecond,
	})

	var names []string
	for _, phase := range grouped {
		names = append(names, phase.name)
		for _, part := range phase.parts {
			if part.Key == "derive.status" && phase.name != "derive" {
				t.Fatalf("derive.status was attached to %q", phase.name)
			}
			if part.Key == "admin.mu" && phase.name != "admin" {
				t.Fatalf("admin.mu was attached to %q", phase.name)
			}
		}
	}
	for _, dotted := range names {
		if dotted == "derive.status" || dotted == "admin.mu" {
			t.Fatalf("%q was laid out as a phase of its own, which double-counts it", dotted)
		}
	}

	var derive phaseSpan
	for _, phase := range grouped {
		if phase.name == "derive" {
			derive = phase
		}
	}
	if len(derive.parts) == 0 {
		t.Fatal("derive carries none of its parts, so a slow status is invisible on the span")
	}
	var found bool
	for _, part := range derive.parts {
		if part.Key == "derive.status" && part.Value == 28*time.Millisecond {
			found = true
		}
	}
	if !found {
		t.Fatalf("derive.status is not on the derive span: %v", derive.parts)
	}
}

// The phases are consecutive laps of one clock, so the spans have to tile the
// pass without overlapping -- a waterfall that overlaps is reporting work that
// ran twice.
func TestPhaseSpansTileThePassInOrder(t *testing.T) {
	phases := passPhases{
		lock: time.Millisecond, admin: 2 * time.Millisecond, list: 3 * time.Millisecond,
		scan: 4 * time.Millisecond, capture: 5 * time.Millisecond,
	}
	var total time.Duration
	for _, phase := range groupPhases(phases) {
		total += phase.d
	}
	if want := 15 * time.Millisecond; total != want {
		t.Fatalf("the phases sum to %v, want %v: a part is being counted beside its parent", total, want)
	}
}

// What a pass span says today, pinned before anything is added to it: the
// counts a query of poll.pass groups by, a capture failure keyed by its socket
// rather than named, and the phases laid out under it as children.
func TestAPassSpanCarriesItsCountsAndItsPhases(t *testing.T) {
	read := tracetest.Capture(t)
	started := time.Now().Add(-20 * time.Millisecond)
	tracePass(started, nil, passStat{
		sessions: 7, live: 3, captured: 2,
		failures: map[string]int{"board-sock": 1},
		phases:   passPhases{list: 4 * time.Millisecond, derive: 6 * time.Millisecond, status: 5 * time.Millisecond},
	}, new(passMeter))
	recorded := read()

	pass := tracetest.One(t, recorded, "poll.pass")
	for key, want := range map[string]any{"sessions": int64(7), "live": int64(3), "captured": int64(2)} {
		if got := pass.Attr(key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	if got := pass.Attr("capture.failed." + tracing.KeyedID("tmux_socket", "board-sock")); got != int64(1) {
		t.Errorf("the failed capture is not counted under its keyed socket: %v", pass.Attrs)
	}
	if pass.Failed || pass.Attr("failed") != nil {
		t.Error("a pass that returned no error must not read as failed")
	}
	derive := tracetest.One(t, recorded, "derive")
	if derive.Parent != pass.ID {
		t.Errorf("derive's parent is %q, want the pass %q", derive.Parent, pass.ID)
	}
	if got := derive.Attr("derive.status"); got != 5.0 {
		t.Errorf("derive.status = %v, want 5 (ms)", got)
	}
}

// The Nov 30 regression was a send that kept asking for a pass, and the spans
// could not say so: passes ran back to back with nothing on them naming why.
// A pass says what woke it, and a poked one says who asked and how often.
func TestAPassSaysWhatWokeIt(t *testing.T) {
	read := tracetest.Capture(t)
	tracePass(time.Now(), nil, passStat{trigger: triggerPoke, causes: causeSend | causeUI, asks: 3}, nil)
	tracePass(time.Now(), nil, passStat{trigger: triggerTick}, nil)
	passes := tracetest.Named(read(), "poll.pass")
	if len(passes) != 2 {
		t.Fatalf("recorded %d passes, want 2", len(passes))
	}
	poked, ticked := passes[0], passes[1]
	for key, want := range map[string]any{"trigger": "poke", "trigger.causes": "ui,send", "trigger.asks": int64(3)} {
		if got := poked.Attr(key); got != want {
			t.Errorf("poked pass %s = %v, want %v", key, got, want)
		}
	}
	if ticked.Attr("trigger") != "tick" || ticked.Attr("trigger.causes") != nil || ticked.Attr("trigger.asks") != nil {
		t.Errorf("a ticked pass answered no asks, so it names no causes: %v", ticked.Attrs)
	}
}

// Asks made while a pass is pending fold into it: one wake-up, every cause,
// and the count of asks behind it.
func TestRefreshAsksFoldIntoOnePendingPass(t *testing.T) {
	p := &poller{poke: make(chan struct{}, 1)}
	p.requestRefresh(causeSend)
	p.requestRefresh(causeSend)
	p.requestRefresh(causeSelection)
	if len(p.poke) != 1 {
		t.Fatalf("%d wake-ups pending, want the asks folded into one", len(p.poke))
	}
	if got := refreshCause(p.pokedBy.Load()); got != causeSend|causeSelection {
		t.Errorf("causes = %q, want selection,send", got)
	}
	if got := p.pokes.Load(); got != 3 {
		t.Errorf("asks = %d, want 3", got)
	}
}

// A poked pass reports the asks made before it ran and clears them, so the
// next pass reports only its own; a pass the tick started leaves pending
// asks for the poked pass that is coming to answer them.
func TestAPokedPassAnswersTheAsksMadeBeforeIt(t *testing.T) {
	m := buildModel(t)
	read := tracetest.Capture(t)
	m.poller.requestRefresh(causeSend)
	m.poller.requestRefresh(causeSend)
	m.poller.refresh(false, triggerPoke)
	m.poller.requestRefresh(causeCapture)
	m.poller.refresh(false, triggerTick)
	pending := refreshCause(m.poller.pokedBy.Load())
	m.poller.refresh(false, triggerPoke)
	passes := tracetest.Named(read(), "poll.pass")

	if len(passes) != 3 {
		t.Fatalf("recorded %d passes, want 3", len(passes))
	}
	if passes[0].Attr("trigger.causes") != "send" || passes[0].Attr("trigger.asks") != int64(2) {
		t.Errorf("first pass = %v, want the two sends it answered", passes[0].Attrs)
	}
	if passes[1].Attr("trigger") != "tick" || passes[1].Attr("trigger.causes") != nil {
		t.Errorf("the ticked pass = %v, want no causes of its own", passes[1].Attrs)
	}
	if pending != causeCapture {
		t.Errorf("after the tick %q was pending, want the capture still waiting", pending)
	}
	if passes[2].Attr("trigger.causes") != "capture" || passes[2].Attr("trigger.asks") != int64(1) {
		t.Errorf("third pass = %v, want the capture ask only", passes[2].Attrs)
	}
}

// Each window between passes reports what the process spent in it -- CPU,
// allocation and GC -- so summing over passes, weighted by sample.rate, gives
// the process's totals. The first has no start, so it reports only what is
// true at an instant.
func TestThePassMeterReportsWhatEachWindowCost(t *testing.T) {
	read := tracetest.Capture(t)
	defer read()
	meter := new(passMeter)
	start := time.Now()
	first := attrMap(meter.window(start, nil))
	if _, ok := first["go.heap.bytes"]; !ok {
		t.Errorf("first window carries no heap: %v", first)
	}
	if _, ok := first["window"]; ok {
		t.Errorf("first window claims a length with no start: %v", first)
	}

	sink = make([]byte, 1<<20)
	for spin := time.Now(); time.Since(spin) < 20*time.Millisecond; {
	}
	end := start.Add(time.Second)
	second := attrMap(meter.window(end, nil))

	if second["window"] != time.Second {
		t.Errorf("window = %v, want the second since the last pass", second["window"])
	}
	if got, _ := second["go.alloc.bytes"].(int64); got < 1<<20 {
		t.Errorf("go.alloc.bytes = %v, want at least the 1 MiB allocated", second["go.alloc.bytes"])
	}
	if got, _ := second["go.alloc.objects"].(int64); got < 1 {
		t.Errorf("go.alloc.objects = %v, want at least one", second["go.alloc.objects"])
	}
	if _, ok := processCPU(); ok {
		if got, _ := second["process.cpu"].(time.Duration); got <= 0 {
			t.Errorf("process.cpu = %v, want the CPU the spin used", second["process.cpu"])
		}
	}
}

// sink keeps the test's allocation from being optimised away.
var sink []byte

func attrMap(attrs []tracing.Attr) map[string]any {
	out := make(map[string]any, len(attrs))
	for _, a := range attrs {
		out[a.Key] = a.Value
	}
	return out
}

// The scheduler's p99 is read off the observations a window added, not off
// the process's whole life, and a window that added none reports nothing.
func TestWindowQuantileReadsOnlyTheWindowsObservations(t *testing.T) {
	h := &metrics.Float64Histogram{
		Buckets: []float64{0, 1, 2, 3, math.Inf(1)},
		Counts:  []uint64{1000, 9, 1, 0},
	}
	if got, ok := windowQuantile(h, []uint64{910, 0, 0, 0}, 0.99); !ok || got != 2*time.Second {
		t.Fatalf("p99 = %v, %v; want 2s, the bound of the bucket the 99th of 100 falls in", got, ok)
	}
	if _, ok := windowQuantile(h, h.Counts, 0.99); ok {
		t.Error("a window with no observations must report no quantile")
	}
	if _, ok := windowQuantile(h, []uint64{1}, 0.99); ok {
		t.Error("a previous of another shape must report no quantile")
	}
}
