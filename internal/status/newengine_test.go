package status

import (
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// The board's reads build an engine per call -- every BoardRead, every
// resting-status check -- and board extensions make those calls for every
// session they watch on every pass.
func BenchmarkNewEngine(b *testing.B) {
	cfg, err := config.Default()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewEngine(cfg); err != nil {
			b.Fatal(err)
		}
	}
}

// Engines built from one config share their compiled patterns, and a
// pattern that does not compile is still refused every time it is asked for.
func TestEnginesShareCompiledPatterns(t *testing.T) {
	a, b := defaultEngine(t), defaultEngine(t)
	for name, tr := range a.tools {
		other := b.tools[name]
		for i := range tr.rules {
			if tr.rules[i].re != other.rules[i].re {
				t.Fatalf("tool %s rule %d compiled twice", name, i)
			}
		}
	}
	for range 2 {
		if _, err := newMatcher("(unclosed"); err == nil {
			t.Fatalf("a pattern that does not compile was accepted")
		}
	}
}
