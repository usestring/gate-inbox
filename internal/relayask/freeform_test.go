package relayask

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
)

// A child's text or number question is relayed as a choice question with no
// kind: the one form both a host on the older schema (which strips kind and
// refuses fewer than two options) and an extended host (which refuses options
// beside a kind) take.
func TestAFreeFormQuestionIsRelayedAsAChoiceEveryHostTakes(t *testing.T) {
	low, high, start := 1.0, 10.0, 3.0
	asked := []convo.AskQuestion{
		{Header: "Name", Question: "What should I call the project?", Kind: "text"},
		{Header: "Count", Question: "How many workers should run?", Kind: "number", Min: &low, Max: &high, DefaultValue: &start, Unit: "workers"},
	}
	in := For(asked, []dialog.Question{{Question: asked[0].Question}, {Question: asked[1].Question}})
	if in == nil || len(in.Questions) != 2 {
		t.Fatalf("input = %+v", in)
	}
	raw := in.JSON()
	for _, field := range []string{`"kind"`, `"min"`, `"max"`, `"defaultValue"`, `"unit"`, `"options":null`, `"options":[]`} {
		if strings.Contains(raw, field) {
			t.Errorf("relay input carries %s: %s", field, raw)
		}
	}
	for _, q := range in.Questions {
		if len(q.Options) < 2 || len(q.Options) > OptionLimit {
			t.Errorf("%q has %d options", q.Question, len(q.Options))
		}
		for _, option := range q.Options {
			if strings.TrimSpace(option.Description) == "" {
				t.Errorf("option %q has no description, which the older schema requires", option.Label)
			}
		}
	}
	if in.Questions[1].Options[0].Label != "1" || in.Questions[1].Options[2].Label != "10" {
		t.Errorf("number options = %+v", in.Questions[1].Options)
	}
}
