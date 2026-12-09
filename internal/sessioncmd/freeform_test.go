package sessioncmd

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/relayask"
)

// The relay check takes the parent's question as the child's when it is the
// choice form relayask hands the parent, or the same free-form question.
func TestSameAskMatchesTheRelayedFormOfAFreeFormQuestion(t *testing.T) {
	low, high := 1.0, 10.0
	number := convo.AskQuestion{Header: "Count", Question: "How many workers?", Kind: "number", Min: &low, Max: &high}
	text := convo.AskQuestion{Header: "Name", Question: "Name it?", Kind: "text"}
	in := relayask.For([]convo.AskQuestion{number, text}, []dialog.Question{{Question: number.Question}, {Question: text.Question}})
	relayed := parentAsked(*in)
	if !sameAsk(relayed[0], number) || !sameAsk(relayed[1], text) {
		t.Errorf("the relayed form does not match the child's question: %+v", in.Questions)
	}
	if !sameAsk(number, number) || !sameAsk(text, text) {
		t.Error("a free-form question does not match itself")
	}
	other := 20.0
	wider := number
	wider.Max = &other
	if sameAsk(wider, number) {
		t.Error("a number question with another range matched")
	}
	if sameAsk(relayed[1], number) || sameAsk(convo.AskQuestion{Question: "Name it?", Options: []convo.AskOption{{Label: "A"}, {Label: "B"}}}, text) {
		t.Error("a different choice question matched")
	}
}

func TestCheckFreeFormRefusesTheTypingRowsAndOutOfRangeNumbers(t *testing.T) {
	low, high := 1.0, 10.0
	number := convo.AskQuestion{Question: "How many?", Kind: "number", Min: &low, Max: &high}
	text := convo.AskQuestion{Question: "Name it?", Kind: "text"}
	if err := checkFreeForm(text, convo.TypeAnswerLabel); err == nil || !strings.Contains(err.Error(), "free-text box") {
		t.Errorf("typing row = %v", err)
	}
	if err := checkFreeForm(text, "atlas"); err != nil {
		t.Errorf("typed words refused: %v", err)
	}
	if checkFreeForm(number, "11") == nil || checkFreeForm(number, "7") != nil {
		t.Error("number range is not checked")
	}
	if checkFreeForm(convo.AskQuestion{Question: "Pick?", Options: []convo.AskOption{{Label: convo.TypeAnswerLabel}}}, convo.TypeAnswerLabel) != nil {
		t.Error("a choice question's own option was refused")
	}
}

// testdata/claude-2.1.339-relay-parent.jsonl is a real 2.1.339 parent's
// record of the relay input relayask makes for a text and a number
// question, asked with that input verbatim and answered by typing "atlas"
// and "7" into its free-text rows. (2.1.337 drew the same input too.) The
// relay check reads that record as asking the child's questions, and takes
// those answers.
func TestARealParentsRecordOfARelayedFreeFormQuestionSettlesIt(t *testing.T) {
	asked, err := convo.AnsweredAsks(filepath.Join("testdata", "claude-2.1.339-relay-parent.jsonl"), time.Time{})
	if err != nil || len(asked) != 1 {
		t.Fatalf("asked = %+v, %v", asked, err)
	}
	low, high, start := 1.0, 10.0, 3.0
	children := []convo.AskQuestion{
		{Header: "Name", Question: "What should I call the project?", Kind: "text"},
		{Header: "Count", Question: "How many workers should run?", Kind: "number", Min: &low, Max: &high, DefaultValue: &start, Unit: "workers"},
	}
	for i, child := range children {
		parent := asked[0].Questions[i]
		if !sameAsk(parent, child) {
			t.Errorf("parent %+v does not match child %+v", parent, child)
		}
		given, ok := answerFor(asked[0].Answers, child.Question)
		if !ok || checkFreeForm(child, given) != nil || !sameAnswer(given, given, child.MultiSelect) {
			t.Errorf("answer to %q = %q, %v", child.Question, given, checkFreeForm(child, given))
		}
	}
}
