package sessioncmd

import (
	"reflect"
	"testing"

	"github.com/usestring/gate-inbox/internal/convo"
)

// The operator's fill reads the questions off the pane itself and answers a
// tabbed dialog with a multi-select among its questions in one call.
func TestTheOperatorFillsEveryQuestionAndSubmits(t *testing.T) {
	fastSettle(t)
	questions := append([]convo.AskQuestion(nil), fourQuestions...)
	questions[1] = toppings
	sim := newTabbedDialog(questions)
	answered, err := fillAsOperator(sim, questions, []QuestionAnswer{
		{Question: "1", Answer: "pnpm"},
		{Question: "2", Ticks: []string{"Olives", "Cheese"}},
		{Question: "3", Answer: "GitHub Packages"},
		{Question: "4", Answer: "Nightly"},
	})
	if err != nil {
		t.Fatalf("fill: %v (keys %v)", err, sim.keys)
	}
	if want := []string{"pnpm", "Cheese, Olives", "GitHub Packages", "Nightly"}; !reflect.DeepEqual(sim.answers, want) {
		t.Errorf("dialog holds %q, want %q", sim.answers, want)
	}
	if !sim.closed || !answered.Submitted {
		t.Errorf("closed %v, submitted %v", sim.closed, answered.Submitted)
	}
}

// A pane that has stopped asking takes no keys.
func TestTheOperatorFillRefusesAPaneWithNoDialog(t *testing.T) {
	sim := newTabbedDialog(fourQuestions)
	sim.closed = true
	if _, err := fillAsOperator(sim, fourQuestions, []QuestionAnswer{{Question: "1", Answer: "pnpm"}}); err == nil {
		t.Fatal("a closed dialog was filled")
	}
	if len(sim.keys) != 0 {
		t.Errorf("keyed %v into a pane with no dialog", sim.keys)
	}
}

func TestOperatorFillableLeavesDriverToolsToTheirDrivers(t *testing.T) {
	if !OperatorFillable("claude") || OperatorFillable("codex") || OperatorFillable("pi") {
		t.Error("OperatorFillable claimed a driver tool or refused claude")
	}
}
