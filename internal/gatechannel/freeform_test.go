package gatechannel

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/convo"
)

// A text or number question (Claude Code 2.1.339's extended questions) has
// no options, so its answer is checked against what it asks for.
func TestAFreeFormQuestionTakesWhatItAsksFor(t *testing.T) {
	low, high := 1.0, 10.0
	qs := []convo.AskQuestion{
		{Question: "Name?", Kind: convo.KindText},
		{Question: "How many?", Kind: convo.KindNumber, Min: &low, Max: &high},
	}
	hold := Hold{Session: "first", ToolUseID: "toolu_1", Questions: qs, Revision: Revision(qs)}
	answer := func(name, count string) Answer {
		return Answer{Session: "first", ToolUseID: "toolu_1", Revision: hold.Revision,
			Answers: map[string]string{"Name?": name, "How many?": count}}
	}
	if err := validate(hold, answer("atlas", "4")); err != nil {
		t.Fatalf("refused: %v", err)
	}
	if err := validate(hold, answer("atlas", "40")); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("out of range = %v", err)
	}
	if err := validate(hold, answer(" ", "4")); err == nil {
		t.Error("an empty text answer was taken")
	}
}
