package ui

import (
	"math"
	"runtime/metrics"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// tracePass records one poll pass as a span with its phases under it.
//
// It reads the same measurements the log line does, so a trace and a log of
// the same pass can never disagree, and it sits outside logPass's level gate
// on purpose: that gate keeps routine passes from burying a slow one in the
// log, while the whole value of a trace is having the routine ones to compare
// the slow one against.
//
// Beside the pass's own counts it carries what woke it (see requestRefresh)
// and, from meter, what the process spent since the pass before it: a board
// whose CPU has doubled says on the span whether it is running twice the
// passes, paying twice for each, or doing something between them.
func tracePass(started time.Time, msg tea.Msg, stat passStat, meter *passMeter) {
	if !tracing.Enabled() {
		return
	}
	ended := time.Now()
	attrs := []tracing.Attr{
		{Key: "sessions", Value: stat.sessions},
		{Key: "live", Value: stat.live},
		{Key: "captured", Value: stat.captured},
		// Mailbox reads get no span each, so their count and cost ride the pass.
		{Key: "mailbox.reads", Value: stat.mailboxes.Reads},
		{Key: "mailbox.found", Value: stat.mailboxes.Found},
		{Key: "mailbox.took", Value: stat.mailboxes.Took},
	}
	for socket, count := range stat.failures {
		attrs = append(attrs, tracing.Attr{Key: "capture.failed." + socket, Value: count})
	}
	if _, isErr := msg.(errMsg); isErr {
		attrs = append(attrs, tracing.Attr{Key: "failed", Value: true})
	}
	if stat.trigger != "" {
		attrs = append(attrs, tracing.Attr{Key: "trigger", Value: string(stat.trigger)})
	}
	if stat.causes != 0 {
		attrs = append(attrs, tracing.Attr{Key: "trigger.causes", Value: stat.causes.String()})
	}
	if stat.asks > 0 {
		attrs = append(attrs, tracing.Attr{Key: "trigger.asks", Value: stat.asks})
	}
	if meter != nil {
		attrs = meter.window(ended, attrs)
	}
	trace := tracing.NewTrace("poll.pass", started, ended, attrs...)

	// The phases are consecutive laps of one clock, so each begins where the
	// last ended and the waterfall is the pass as it actually ran. A dotted
	// part is accumulated out of disjoint stretches of the phase above it and
	// has no such position, so it rides that phase as an attribute: a child
	// span with a start invented for it would read as a measurement.
	at := started
	for _, phase := range groupPhases(stat.phases) {
		trace.Child(phase.name, at, at.Add(phase.d), phase.parts...)
		at = at.Add(phase.d)
	}
	trace.Emit()
}

// phaseSpan is one top-level phase with the accumulated parts that belong to
// it already attached.
type phaseSpan struct {
	name  string
	d     time.Duration
	parts []tracing.Attr
}

// groupPhases folds each dotted part onto the phase it names, keeping the
// order walk reports so the spans come out in the order the pass ran them.
func groupPhases(phases passPhases) []phaseSpan {
	var grouped []phaseSpan
	for _, step := range phases.walk() {
		if step.part {
			if len(grouped) == 0 {
				continue
			}
			last := &grouped[len(grouped)-1]
			last.parts = append(last.parts, tracing.Attr{Key: step.name, Value: step.d})
			continue
		}
		grouped = append(grouped, phaseSpan{name: step.name, d: step.d})
	}
	return grouped
}

// passTrigger is what started a pass.
type passTrigger string

const (
	// triggerStart is the board's first pass.
	triggerStart passTrigger = "start"
	// triggerTick is the poll interval coming round.
	triggerTick passTrigger = "tick"
	// triggerPoke is a requestRefresh: the pass's causes say whose.
	triggerPoke passTrigger = "poke"
	// triggerExplicit is a pass run on the update loop's behalf rather than
	// the poll goroutine's (refreshOnce).
	triggerExplicit passTrigger = "refresh"
)

// refreshCause is who asked for a pass ahead of the tick. They are bits, so
// the asks that fold into one pending pass are all reported by it.
type refreshCause uint32

const (
	// causeUI is the board's update loop: an operator's key, a confirmed
	// action, a command that finished.
	causeUI refreshCause = 1 << iota
	// causeSelection is the selected row or the archive filter changing.
	causeSelection
	// causeSend is a queued send settling, delivered or held.
	causeSend
	// causeCapture is the background capture of agent session ids finding
	// one, or failing.
	causeCapture
	// causeAdopt is panes adopted onto the board.
	causeAdopt
	// causeRename is a session renamed by the board.
	causeRename
	// causeOperator is the operator handing a session input from the board.
	causeOperator
	// causePin is an extension pinning or unpinning a session's status.
	causePin
	// causeNetwork is the outbox probe seeing the network come or go.
	causeNetwork
	// causeMail is a message queued since the last look, by this process or
	// another one (mailwake.go).
	causeMail
	// causeHook is a session's hook logging a rest or a dialog
	// (hookwake.go).
	causeHook
)

// causeNames is each cause's name on the span, in bit order.
var causeNames = []string{"ui", "selection", "send", "capture", "adopt", "rename", "operator", "pin", "network", "mail", "hook"}

// String names the causes in c, comma-separated in a fixed order so equal
// sets always read the same and a query can group by them.
func (c refreshCause) String() string {
	var names []string
	for i, name := range causeNames {
		if c&(1<<i) != 0 {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

// passMeter turns the process's running totals -- its CPU time and the Go
// runtime's allocation, GC and scheduler counters -- into what one window
// between two passes cost. Each pass's window runs from the
// end of the pass before it to its own end, so the windows tile the process's
// life and summing a measure over passes, weighted by sample.rate, estimates
// the process's total.
//
// It is read only while tracing is on, so a board nobody traces never pays
// for the runtime read.
type passMeter struct {
	mu      sync.Mutex
	started bool
	at      time.Time
	cpu     time.Duration
	cpuOK   bool
	reads   []metrics.Sample
	last    meterTotals
	sched   []uint64
}

// meterTotals are the runtime's cumulative counters at one read.
type meterTotals struct {
	allocBytes, allocObjects, gcCycles uint64
	gcCPU                              float64
}

// meterMetrics are the runtime metrics a window reads, in the order the
// reads slice holds them.
var meterMetrics = []string{
	"/gc/heap/allocs:bytes",
	"/gc/heap/allocs:objects",
	"/gc/cycles/total:gc-cycles",
	"/cpu/classes/gc/total:cpu-seconds",
	"/memory/classes/heap/objects:bytes",
	"/sched/goroutines:goroutines",
	"/sched/latencies:seconds",
}

// window closes the window ending at now, appending what it cost to attrs.
// The first window has no start, so it reports only the gauges and becomes
// the baseline for the next.
func (m *passMeter) window(now time.Time, attrs []tracing.Attr) []tracing.Attr {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reads == nil {
		m.reads = make([]metrics.Sample, len(meterMetrics))
		for i, name := range meterMetrics {
			m.reads[i].Name = name
		}
	}
	metrics.Read(m.reads)
	totals := meterTotals{
		allocBytes:   uint64Of(m.reads[0]),
		allocObjects: uint64Of(m.reads[1]),
		gcCycles:     uint64Of(m.reads[2]),
		gcCPU:        float64Of(m.reads[3]),
	}
	cpu, cpuOK := processCPU()
	var sched *metrics.Float64Histogram
	if m.reads[6].Value.Kind() == metrics.KindFloat64Histogram {
		sched = m.reads[6].Value.Float64Histogram()
	}

	attrs = append(attrs,
		tracing.Attr{Key: "go.heap.bytes", Value: int64(uint64Of(m.reads[4]))},
		tracing.Attr{Key: "go.goroutines", Value: int64(uint64Of(m.reads[5]))},
	)
	if m.started && now.After(m.at) {
		attrs = append(attrs,
			tracing.Attr{Key: "window", Value: now.Sub(m.at)},
			tracing.Attr{Key: "go.alloc.bytes", Value: int64(totals.allocBytes - m.last.allocBytes)},
			tracing.Attr{Key: "go.alloc.objects", Value: int64(totals.allocObjects - m.last.allocObjects)},
			tracing.Attr{Key: "go.gc.cycles", Value: int64(totals.gcCycles - m.last.gcCycles)},
			tracing.Attr{Key: "go.gc.cpu", Value: seconds(totals.gcCPU - m.last.gcCPU)},
		)
		if cpuOK && m.cpuOK {
			attrs = append(attrs, tracing.Attr{Key: "process.cpu", Value: max(0, cpu-m.cpu)})
		}
		if sched != nil {
			if p99, ok := windowQuantile(sched, m.sched, 0.99); ok {
				attrs = append(attrs, tracing.Attr{Key: "go.sched.p99", Value: p99})
			}
		}
	}
	m.started, m.at, m.last, m.cpu, m.cpuOK = true, now, totals, cpu, cpuOK
	if sched != nil {
		m.sched = append(m.sched[:0], sched.Counts...)
	}
	return attrs
}

// windowQuantile is the q-quantile of the observations a cumulative histogram
// gained since previous, its counts at the window's start, as the upper bound
// of the bucket it falls in. It reports false for a window with no
// observations, or a previous that does not match the histogram's shape.
func windowQuantile(h *metrics.Float64Histogram, previous []uint64, q float64) (time.Duration, bool) {
	if len(previous) != len(h.Counts) {
		return 0, false
	}
	var total uint64
	for i, count := range h.Counts {
		total += count - previous[i]
	}
	if total == 0 {
		return 0, false
	}
	want := uint64(math.Ceil(float64(total) * q))
	var seen uint64
	for i, count := range h.Counts {
		seen += count - previous[i]
		if seen >= want {
			upper := h.Buckets[i+1]
			if math.IsInf(upper, 1) {
				upper = h.Buckets[i]
			}
			return seconds(upper), true
		}
	}
	return 0, false
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// uint64Of and float64Of read a sample, or zero for a metric this runtime
// does not have: a Go that renamed one costs that attribute, not the pass.
func uint64Of(s metrics.Sample) uint64 {
	if s.Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s.Value.Uint64()
}

func float64Of(s metrics.Sample) float64 {
	if s.Value.Kind() != metrics.KindFloat64 {
		return 0
	}
	return s.Value.Float64()
}
