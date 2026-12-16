package cli

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/sessioncmd"
)

// Every shape answer_session takes has a CLI spelling, so a stale MCP server
// can hand any of them to the installed manager.
func TestRunAnswerCarriesEveryShapeTheToolTakes(t *testing.T) {
	fake := &fakeSessions{}
	if err := runAnswer(&bytes.Buffer{}, fake, []string{"--json", "--relay", "--", "kid1", "Yes, reset Farnell"}, "cafe0001"); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if fake.callerID != "cafe0001" || fake.targetID != "kid1" || fake.answer != "Yes, reset Farnell" || !fake.relay {
		t.Errorf("one answer reached the layer as %+v", fake)
	}

	fake = &fakeSessions{}
	args := []string{"--answers-json", `[{"question":"1","answer":"Yes"},{"question":"Scope","ticks":["a, b","c"]}]`, "--submit=false", "--", "kid1"}
	if err := runAnswer(&bytes.Buffer{}, fake, args, "cafe0001"); err != nil {
		t.Fatalf("answers: %v", err)
	}
	want := []sessioncmd.QuestionAnswer{{Question: "1", Answer: "Yes"}, {Question: "Scope", Ticks: []string{"a, b", "c"}}}
	if !reflect.DeepEqual(fake.answers, want) || fake.submit || fake.relay {
		t.Errorf("answers reached the layer as %+v submit=%v relay=%v", fake.answers, fake.submit, fake.relay)
	}

	fake = &fakeSessions{}
	if err := runAnswer(&bytes.Buffer{}, fake, []string{"kid1", "--keys-json", `["Down","Enter"]`, "--relay"}, "cafe0001"); err != nil {
		t.Fatalf("keys: %v", err)
	}
	if !reflect.DeepEqual(fake.keys, []string{"Down", "Enter"}) || !fake.relay {
		t.Errorf("keys reached the layer as %v relay=%v", fake.keys, fake.relay)
	}
}

func TestRunAnswerTakesExactlyOneShape(t *testing.T) {
	for name, args := range map[string][]string{
		"none": {"kid1"},
		"two":  {"kid1", "Yes", "--keys-json", `["Enter"]`},
	} {
		fake := &fakeSessions{}
		if err := runAnswer(&bytes.Buffer{}, fake, args, "cafe0001"); err == nil || !strings.Contains(err.Error(), "give one of") {
			t.Errorf("%s: error = %v, want a refusal naming the shapes", name, err)
		}
		if fake.targetID != "" {
			t.Errorf("%s: the refused answer still reached the layer", name)
		}
	}
}

// The engine's error leaves the CLI as an AnswerRefused, so the process exits
// with the code a delegating server passes on instead of retrying; a usage
// error does not.
func TestRunAnswerMarksTheEnginesErrorsAsRefusals(t *testing.T) {
	refusal := errors.New("your user answered \"No\"")
	err := runAnswer(&bytes.Buffer{}, &fakeSessions{failWith: refusal}, []string{"kid1", "Yes"}, "cafe0001")
	var refused *sessioncmd.AnswerRefused
	if !errors.As(err, &refused) || err.Error() != refusal.Error() || !errors.Is(err, refusal) {
		t.Errorf("engine error = %#v, want it carried unchanged as an AnswerRefused", err)
	}
	err = runAnswer(&bytes.Buffer{}, &fakeSessions{}, []string{"kid1", "--answers-json", "not json"}, "cafe0001")
	if err == nil || errors.As(err, &refused) {
		t.Errorf("usage error = %#v, want an error that is not a refusal", err)
	}
}
