package ui

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/tracetest"
	"github.com/usestring/gate-inbox/internal/tracing"
)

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
	})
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
