package prtime

import (
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

func timings(kind, repo string, n int, ratio float64) []store.PRTiming {
	var out []store.PRTiming
	for range n {
		out = append(out, store.PRTiming{Kind: kind, Repo: repo, Lines: 200,
			Seconds: ratio * formula(kind, 200).Seconds()})
	}
	return out
}

// With too few timings the formula stands and the window holds at Pinned.
func TestEstimateStartsFromTheFormula(t *testing.T) {
	e := New(timings(store.TimingPrep, "o/a", MinSamples-1, 3))
	if got, want := e.Prep(Features{Repo: "o/a", Lines: 400}), 80*time.Second; got != want {
		t.Errorf("prep = %v, want %v", got, want)
	}
	if got, want := e.Operator(Features{Lines: 100}), 55*time.Second; got != want {
		t.Errorf("operator = %v, want %v", got, want)
	}
	if e.Proven() || e.Window(nil) != Pinned {
		t.Errorf("proven = %v, window = %d; want unproven and pinned", e.Proven(), e.Window(nil))
	}
}

// A repository with enough timings uses its own median ratio; another falls back to the board's.
func TestEstimateRefinesPerRepository(t *testing.T) {
	var all []store.PRTiming
	all = append(all, timings(store.TimingPrep, "o/slow", MinSamples, 4)...)
	all = append(all, timings(store.TimingPrep, "o/b", 1, 0.5)...)
	e := New(all)
	f := Features{Repo: "o/slow", Lines: 0}
	if got, want := e.Prep(f), 240*time.Second; got != want {
		t.Errorf("slow repo prep = %v, want %v", got, want)
	}
	// The board's median over nine ratios, eight of them 4, is 4.
	if got, want := e.Prep(Features{Repo: "o/b"}), 240*time.Second; got != want {
		t.Errorf("thin repo prep = %v, want the board's %v", got, want)
	}
}

// The window is the smallest that briefs each pull request joining it, as the head leaves, within
// the operator's time on the ones still ahead of it, bounded by MinWindow and MaxWindow.
func TestWindowCoversPrepWithOperatorTime(t *testing.T) {
	var all []store.PRTiming
	all = append(all, timings(store.TimingPrep, "o/r", MinSamples, 1)...)
	all = append(all, timings(store.TimingOperator, "o/r", MinSamples, 1)...)
	e := New(all)
	queue := func(lines ...int) []Features {
		var q []Features
		for _, l := range lines {
			q = append(q, Features{Repo: "o/r", Lines: l})
		}
		return q
	}
	// Prep is 60s, operator 45s, on an empty diff. With two briefed, the third starts once the
	// first is dismissed and has only the second's 45s; with three it has 90s.
	if got := e.Window(queue(0, 0, 0, 0)); got != 3 {
		t.Errorf("window = %d, want 3", got)
	}
	// A short queue whose tail is already inside the smallest window needs no more.
	if got := e.Window(queue(0, 0)); got != MinWindow {
		t.Errorf("window = %d, want %d", got, MinWindow)
	}
	// A big diff takes 60+100 = 160s to brief, longer than the two small reviews (90s) left
	// ahead of it when it would join a window of three, so it is briefed now.
	if got := e.Window(queue(0, 0, 0, 2000, 0)); got != 4 {
		t.Errorf("window = %d, want 4", got)
	}
	huge := make([]int, 20)
	for i := range huge {
		huge[i] = 20000
	}
	if got := e.Window(queue(huge...)); got > MaxWindow {
		t.Errorf("window = %d, want at most %d", got, MaxWindow)
	}
}
