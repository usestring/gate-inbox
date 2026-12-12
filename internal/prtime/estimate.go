// Package prtime estimates how long a pull request takes to brief and to review, from the
// timings the review queue records, and sizes how far ahead the board briefs.
package prtime

import (
	"slices"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// Window bounds. Pinned is the look-ahead while too few timings exist to trust the estimate.
const (
	MinWindow = 2
	MaxWindow = 10
	Pinned    = 5
)

// MinSamples is how many timings of a kind an estimate needs before it replaces the formula,
// for the whole board or for one repository.
const MinSamples = 8

// Features is what the estimate reads off a pull request.
type Features struct {
	Repo  string
	Lines int // additions plus deletions
}

// Estimator holds the recorded timings, as each one's ratio to the formula, so a refinement
// keeps the formula's sense of size.
type Estimator struct {
	ratios map[string]map[string][]float64 // kind, then repository; "" is every repository
}

// New reads the estimate from recorded timings.
func New(timings []store.PRTiming) Estimator {
	e := Estimator{ratios: map[string]map[string][]float64{}}
	for _, t := range timings {
		if t.Seconds <= 0 {
			continue
		}
		base := formula(t.Kind, t.Lines).Seconds()
		if base <= 0 {
			continue
		}
		byRepo := e.ratios[t.Kind]
		if byRepo == nil {
			byRepo = map[string][]float64{}
			e.ratios[t.Kind] = byRepo
		}
		r := t.Seconds / base
		byRepo[""] = append(byRepo[""], r)
		byRepo[t.Repo] = append(byRepo[t.Repo], r)
	}
	return e
}

// formula is the starting estimate, before any timing is recorded: briefing about a minute plus
// a twentieth of a second per changed line, review about 45 seconds plus a tenth of one.
func formula(kind string, lines int) time.Duration {
	switch kind {
	case store.TimingPrep:
		return 60*time.Second + time.Duration(lines)*50*time.Millisecond
	case store.TimingOperator:
		return 45*time.Second + time.Duration(lines)*100*time.Millisecond
	}
	return 0
}

// Prep is how long briefing f is expected to take.
func (e Estimator) Prep(f Features) time.Duration { return e.estimate(store.TimingPrep, f) }

// Operator is how long the operator is expected to spend on f.
func (e Estimator) Operator(f Features) time.Duration {
	return e.estimate(store.TimingOperator, f)
}

// estimate scales the formula by the median recorded ratio: the repository's once it has
// enough timings, else the whole board's once that has, else not at all.
func (e Estimator) estimate(kind string, f Features) time.Duration {
	base := formula(kind, f.Lines)
	for _, repo := range []string{f.Repo, ""} {
		if rs := e.ratios[kind][repo]; len(rs) >= MinSamples {
			return time.Duration(float64(base) * median(rs))
		}
	}
	return base
}

// Proven reports whether enough of both kinds are recorded for the window to follow them.
func (e Estimator) Proven() bool {
	return len(e.ratios[store.TimingPrep][""]) >= MinSamples &&
		len(e.ratios[store.TimingOperator][""]) >= MinSamples
}

// Window is how many pull requests from the head of the queue to keep briefed: the smallest
// number at which each pull request joining the window, as the head leaves it, finishes its
// briefing before the operator reaches it. It stays within MinWindow and MaxWindow, and is
// Pinned until the estimate is Proven.
func (e Estimator) Window(queue []Features) int {
	if !e.Proven() {
		return Pinned
	}
	queue = queue[:min(len(queue), 2*MaxWindow)]
	for w := MinWindow; w < MaxWindow; w++ {
		if e.covers(queue, w) {
			return w
		}
	}
	return MaxWindow
}

// covers reports whether a window of w briefs each pull request in time. One joins when the
// head leaves, so only the operator's time on the w-1 still ahead of it covers its briefing.
func (e Estimator) covers(queue []Features, w int) bool {
	for k := w; k < len(queue); k++ {
		var ahead time.Duration
		for _, f := range queue[k-w+1 : k] {
			ahead += e.Operator(f)
		}
		if ahead < e.Prep(queue[k]) {
			return false
		}
	}
	return true
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
