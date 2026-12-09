package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testdata/claude-2.1.339-ask.jsonl is a real 2.1.339 session (haiku, a host
// on the older schema), trimmed to its AskUserQuestion records: four
// questions answered with a typed "Type something else" answer, two ticks and
// two picks; a call refused for its option count; a call answered with one of
// its two questions left unanswered; and a call cancelled with Esc.
func TestAnsweredAsksReadsClaude2339(t *testing.T) {
	path := filepath.Join("testdata", "claude-2.1.339-ask.jsonl")
	asks, err := AnsweredAsks(path, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(asks) != 2 {
		t.Fatalf("answered = %+v; want the full answer and the partial one", asks)
	}
	full := asks[0]
	want := map[string]string{"Which color do you prefer?": "Purple", "Which pets do you have?": "Cat, Fish",
		"What should I call the project?": "Default name", "How many workers should run?": "5"}
	if len(full.Answers) != len(want) || full.MoreAsked {
		t.Fatalf("full = %+v", full)
	}
	for question, answer := range want {
		if full.Answers[question] != answer {
			t.Errorf("answer to %q = %q, want %q", question, full.Answers[question], answer)
		}
	}
	if !full.Questions[1].MultiSelect || full.Questions[0].AnswerKind() != KindChoice {
		t.Errorf("questions = %+v", full.Questions)
	}
	// The model wrote "type" (not the schema's "kind") and min into this
	// call; the host served the older schema and drew it as two choices. The
	// transcript keeps what the model wrote, and "type" is not read as a
	// kind: the question is the choice the screen showed.
	partial := asks[1]
	if len(partial.Answers) != 1 || partial.Answers["What should I call the project?"] != "alpha" {
		t.Errorf("partial = %+v", partial.Answers)
	}
	if partial.Questions[0].FreeForm() || partial.Questions[1].Min == nil || *partial.Questions[1].Min != 1 {
		t.Errorf("partial questions = %+v", partial.Questions)
	}
	if got, ok := AnswersTo(path, "toolu_015FyFASU9KHnPMead1Fi67g"); ok {
		t.Errorf("the Esc-cancelled call read as answered: %v", got)
	}
	if _, ok := PendingAskCall(path); ok {
		t.Error("a transcript whose every call has a result read as pending")
	}
}

// The hook payloads are what 2.1.339 hands PreToolUse: its parsed input,
// from which a host on the older schema has stripped the fields its schema
// lacks (type, placeholder, min) (the -stripped payload is the call whose transcript record kept them).
func TestHookPayloadsOfClaude2339Decode(t *testing.T) {
	for _, name := range []string{"claude-2.1.339-hook-pretooluse.json", "claude-2.1.339-hook-pretooluse-stripped.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			ToolUseID string `json:"tool_use_id"`
			ToolInput struct {
				Questions []AskQuestion `json:"questions"`
			} `json:"tool_input"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ToolUseID == "" || len(event.ToolInput.Questions) < 2 {
			t.Fatalf("%s: %v %+v", name, err, event)
		}
		for _, q := range event.ToolInput.Questions {
			if q.FreeForm() || len(q.Options) < 2 {
				t.Errorf("%s: %+v", name, q)
			}
		}
	}
}

// An extended host's call and result, as the 2.1.339 binary's schema text
// describes them (kind, min, max, step, defaultValue, unit; options omitted
// for text and number; user_skipped_questions set on a request for another
// round). No host on this box serves that schema, so these records are
// built from it, not captured.
func TestAnsweredAsksReadsExtendedQuestions(t *testing.T) {
	call := `{"type":"assistant","timestamp":"2026-12-08T21:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_x","name":"AskUserQuestion","input":{"title":"Before I build","questions":[` +
		`{"header":"Name","question":"What should I call it?","kind":"text","description":"One line","multiSelect":false},` +
		`{"header":"Count","question":"How many workers?","kind":"number","min":1,"max":10,"step":1,"defaultValue":3,"unit":"workers","multiSelect":false}]}}]}}`
	result := func(id, at, body string) string {
		return `{"type":"user","timestamp":"` + at + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]},"toolUseResult":` + body + `}`
	}
	path := writeTranscript(t, call,
		result("toolu_x", "2026-12-08T21:01:00Z", `{"answers":{"What should I call it?":"atlas","How many workers?":4},"annotations":{}}`),
		strings.ReplaceAll(call, "toolu_x", "toolu_y"),
		result("toolu_y", "2026-12-08T21:02:00Z", `{"answers":{},"user_skipped_questions":true}`),
	)
	asks, err := AnsweredAsks(path, time.Time{})
	if err != nil || len(asks) != 2 {
		t.Fatalf("asks = %+v, %v", asks, err)
	}
	q := asks[0].Questions
	if q[0].AnswerKind() != KindText || len(q[0].Options) != 0 || q[0].Description != "One line" {
		t.Errorf("text question = %+v", q[0])
	}
	if q[1].AnswerKind() != KindNumber || *q[1].Min != 1 || *q[1].Max != 10 || *q[1].DefaultValue != 3 || q[1].Unit != "workers" {
		t.Errorf("number question = %+v", q[1])
	}
	if asks[0].Answers["How many workers?"] != "4" || asks[0].Answers["What should I call it?"] != "atlas" {
		t.Errorf("a number answer written as a JSON number lost the result: %v", asks[0].Answers)
	}
	if !asks[1].MoreAsked || len(asks[1].Answers) != 0 {
		t.Errorf("another round = %+v", asks[1])
	}
	if answers, ok := AnswersTo(path, "toolu_y"); !ok || len(answers) != 0 {
		t.Errorf("AnswersTo the skipped call = %v, %v; want recorded with no answers", answers, ok)
	}
}

func TestExtendedFieldsLeaveAChoiceQuestionsJSONAsItWas(t *testing.T) {
	q := AskQuestion{Header: "H", Question: "Q?", Options: []AskOption{{Label: "A"}, {Label: "B"}}}
	raw, _ := json.Marshal(q)
	if string(raw) != `{"header":"H","question":"Q?","multiSelect":false,"options":[{"label":"A"},{"label":"B"}]}` {
		t.Errorf("choice question marshals as %s", raw)
	}
}

func float(v float64) *float64 { return &v }

func TestCheckAnswer(t *testing.T) {
	number := AskQuestion{Question: "How many?", Kind: "number", Min: float(1), Max: float(10), Step: float(1), Unit: "workers"}
	for answer, ok := range map[string]bool{"1": true, "10": true, "4": true, "4 workers": true, " 7 ": true,
		"0": false, "11": false, "4.5": false, "four": false, "": false, "NaN": false} {
		if err := number.CheckAnswer(answer); (err == nil) != ok {
			t.Errorf("number %q: err = %v, want ok %v", answer, err, ok)
		}
	}
	half := AskQuestion{Question: "Scale?", Kind: "number", Min: float(0), Max: float(1), Step: float(0.25)}
	if half.CheckAnswer("0.75") != nil || half.CheckAnswer("0.3") == nil {
		t.Error("a fractional step is not checked")
	}
	text := AskQuestion{Question: "Name?", Kind: "Text"}
	if text.CheckAnswer("atlas") != nil || text.CheckAnswer("  ") == nil {
		t.Error("text answers are not checked")
	}
	if (AskQuestion{Question: "Pick?"}).CheckAnswer("anything") != nil {
		t.Error("a choice question's answer is checked against its options elsewhere")
	}
}

func TestAsChoiceIsAQuestionEveryHostTakes(t *testing.T) {
	number := AskQuestion{Header: "Count", Question: "How many?", Kind: "number", Min: float(1), Max: float(10), DefaultValue: float(3), Unit: "workers"}
	choice, ok := number.AsChoice()
	if !ok || choice.Kind != "" || choice.Min != nil || len(choice.Options) != 3 {
		t.Fatalf("number as choice = %+v", choice)
	}
	if choice.Options[0].Label != "1" || choice.Options[1].Label != "3" || choice.Options[2].Label != "10" ||
		!strings.Contains(choice.Options[0].Description, "from 1 to 10 workers") {
		t.Errorf("number options = %+v", choice.Options)
	}
	if c, _ := (AskQuestion{Question: "Q", Kind: "number", Min: float(1), Max: float(2), DefaultValue: float(1)}).AsChoice(); len(c.Options) != 2 {
		t.Errorf("a default at an end is offered twice: %+v", c.Options)
	}
	text, ok := AskQuestion{Header: "Name", Question: "Name?", Kind: "text"}.AsChoice()
	if !ok || len(text.Options) != 2 || !IsTypingRow(text.Options[0].Label) || !IsTypingRow(text.Options[1].Label) {
		t.Errorf("text as choice = %+v", text)
	}
	if noRange, ok := (AskQuestion{Question: "Q", Kind: "number"}).AsChoice(); !ok || noRange.Options[0].Label != TypeAnswerLabel {
		t.Errorf("a number with no range = %+v", noRange)
	}
	if _, ok := (AskQuestion{Question: "Q", Options: []AskOption{{Label: "A"}, {Label: "B"}}}).AsChoice(); ok {
		t.Error("a choice question was rewritten")
	}
}

// PostToolUse carries the same answers the transcript's toolUseResult does.
func TestPostToolUsePayloadOfClaude2339CarriesTheAnswers(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "claude-2.1.339-hook-posttooluse.json"))
	if err != nil {
		t.Fatal(err)
	}
	var event struct {
		ToolResponse struct {
			Answers map[string]json.RawMessage `json:"answers"`
		} `json:"tool_response"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if got := answerTexts(event.ToolResponse.Answers); got["Which pets do you have?"] != "Cat, Fish" || got["Which color do you prefer?"] != "Purple" {
		t.Errorf("answers = %v", got)
	}
}
