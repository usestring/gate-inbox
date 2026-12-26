package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

func spanText(spans []Span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Text)
	}
	return b.String()
}

// A briefed ask's row carries the relevance and the next step, and says when the brief read an
// earlier commit; the detail column carries the brief in full.
func TestReviewRowAndDetailShowTheBrief(t *testing.T) {
	r := reviewAsk(1, time.Hour)
	r.HeadSHA = "new"
	r.Brief = &store.PRBrief{HeadSHA: "new", Summary: "Adds a cache.", Relevance: store.RelevanceSuperseded,
		Evidence: "#9 does this", Risks: "cold start", NextStep: "close it"}
	_, meta := reviewSpans(r, false)
	if got := spanText(meta); !strings.Contains(got, "superseded") || !strings.Contains(got, "→ close it") || strings.Contains(got, outdatedBriefLabel) {
		t.Fatalf("row = %q; want relevance and next step, not outdated", got)
	}
	r.Brief.HeadSHA = "old"
	if _, meta = reviewSpans(r, false); !strings.Contains(spanText(meta), outdatedBriefLabel) {
		t.Fatalf("row = %q; want the brief marked outdated", spanText(meta))
	}
	plain := func(text string, _ Tone, _ bool) string { return text }
	got := strings.Join(briefLines(r, 80, plain), "\n")
	for _, want := range []string{"Brief (brief outdated)", "Adds a cache.", "Relevance: superseded (#9 does this)", "Reviewer's risks: cold start", "Next: close it"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Split:") {
		t.Errorf("detail shows an empty field:\n%s", got)
	}
}
