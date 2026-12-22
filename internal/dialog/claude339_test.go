package dialog

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/convo"
)

// Claude Code 2.1.339 redrew AskUserQuestion: a tab row with no glyphs
// ("Ask  Tooling ✔   Compliance   Publish   Submit") whose shown tab is in
// reverse video, a legend that leads with "↑/↓ to navigate" and drops
// segments as the pane narrows, "Type something else" for the free-text row,
// a multi-select's "Next" row, and a Submit page that lists answers by header.
// Every frame here was captured off a live 2.1.339 at the width in its name.

func read339(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/claude-2.1.339-" + name + ".ansi")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestClaude339TabRow(t *testing.T) {
	for _, tc := range []struct {
		frame    string
		active   int
		answered []bool
	}{
		{"w80-q3-first", 0, []bool{false, false, false}},
		{"w80-q3-second", 1, []bool{false, false, false}},
		{"w80-q3-after-first-answer", 1, []bool{true, false, false}},
		{"w80-q3-revisit-answered", 0, []bool{true, false, false}},
		{"w80-q3-submit-unanswered", 3, []bool{false, false, false}},
		{"w80-q3-submit-complete", 3, []bool{true, true, true}},
		{"w80-nonfullscreen-q3-first", 0, []bool{false, false, false}},
		{"w160-q3-third", 2, []bool{false, false, false}},
		// The row wraps at these widths.
		{"w40-q3-second", 1, []bool{false, false, false}},
		{"w40-q3-submit-complete", 3, []bool{true, true, true}},
		{"w50-q3-on-free-text", 1, []bool{true, false, false}},
		{"w80-mix-after-multiselect-submit", 2, []bool{false, true, false}},
	} {
		t.Run(tc.frame, func(t *testing.T) {
			stepper, ok := ParseStepper(read339(t, tc.frame))
			if !ok {
				t.Fatal("no tab row read")
			}
			var answered []bool
			for _, step := range stepper.Steps {
				answered = append(answered, step.Answered)
			}
			if stepper.Active != tc.active || !slices.Equal(answered, tc.answered) {
				t.Fatalf("read active %d answered %v, want %d %v (%+v)", stepper.Active, answered, tc.active, tc.answered, stepper)
			}
			if stepper.Steps[0].Label != "Tooling" {
				t.Fatalf("first label %q", stepper.Steps[0].Label)
			}
		})
	}
	// A single question draws "Ask · Tooling", no tab row.
	for _, frame := range []string{"w80-single", "w40-single", "w80-multiselect"} {
		if _, ok := ParseStepper(read339(t, frame)); ok {
			t.Fatalf("%s: a single question read as tabs", frame)
		}
	}
}

func TestClaude339Inspect(t *testing.T) {
	for _, tc := range []struct {
		frame                   string
		options, cursor, free   int
		multi, onSubmit         bool
		steps, answered, picked int
		prompt                  string
	}{
		{frame: "w80-q3-first", options: 4, cursor: 1, free: 4, steps: 3,
			prompt: "Which package manager should the new workspace standardise on?"},
		{frame: "w40-q3-first", options: 4, cursor: 1, free: 4, steps: 3,
			prompt: "Which package manager should the\nnew workspace standardise on?"},
		{frame: "w80-q3-on-free-text", options: 3, cursor: 3, free: 3, steps: 3, answered: 1},
		{frame: "w40-q3-on-free-text", options: 3, cursor: 3, free: 3, steps: 3, answered: 1},
		// Typed words stand in place of the row's label.
		{frame: "w80-q3-free-text-typed", options: 3, cursor: 3, free: 3, steps: 3, answered: 1},
		{frame: "w80-q3-revisit-answered", options: 4, cursor: 1, free: 4, steps: 3, answered: 1, picked: 1},
		{frame: "w80-single", options: 4, cursor: 1, free: 4,
			prompt: "Which package manager should the new workspace standardise on?"},
		{frame: "w80-multiselect", options: 4, cursor: 1, free: 4, multi: true},
		{frame: "w80-multiselect-on-submit", options: 4, free: 4, multi: true, onSubmit: true},
		// "Enter to confirm · Esc to cancel" at these widths is a permission
		// prompt's legend; the boxes make it a question.
		{frame: "w40-ms-on-free-text", options: 4, cursor: 4, free: 4, multi: true},
		{frame: "w50-ms-on-submit", options: 4, free: 4, multi: true, onSubmit: true},
		// A ticked box already marks the tab answered.
		{frame: "w80-mix-multiselect-tab-on-submit-row", options: 4, free: 4, multi: true, onSubmit: true, steps: 3, answered: 1},
	} {
		t.Run(tc.frame, func(t *testing.T) {
			held, ok := Inspect(ansi.Strip(read339(t, tc.frame)))
			if !ok || held.Kind != KindAsk {
				t.Fatalf("read %+v (%v), want an AskUserQuestion", held, ok)
			}
			if len(held.Options) != tc.options || held.Cursor != tc.cursor || held.FreeText != tc.free ||
				held.MultiSelect != tc.multi || held.OnSubmit != tc.onSubmit || held.Steps != tc.steps ||
				held.Answered != tc.answered || held.Picked != tc.picked {
				t.Fatalf("read %+v", held)
			}
			if tc.prompt != "" && held.Prompt != tc.prompt {
				t.Fatalf("prompt %q, want %q", held.Prompt, tc.prompt)
			}
			if tc.multi && !held.SubmitRow {
				t.Fatalf("no Submit/Next row read: %+v", held)
			}
			if got := held.Choices(10); slices.Contains(got, "Type something else") {
				t.Fatalf("the free-text row was offered as a choice: %v", got)
			}
		})
	}
}

// The Submit tab is read by ParseReview, as the old review page was, and is
// not a question Inspect hands out.
func TestClaude339SubmitPage(t *testing.T) {
	for _, tc := range []struct {
		frame    string
		complete bool
		answers  map[string]string
	}{
		{"w80-q3-submit-unanswered", false, map[string]string{"Tooling": "", "Compliance": "", "Publish": ""}},
		{"w80-q3-submit-complete", true, map[string]string{"Tooling": "pnpm", "Compliance": "Warn for a month, then block", "Publish": "GitHub Packages"}},
		// The typed answer wraps under itself at 40 columns.
		{"w40-q3-submit-complete", true, map[string]string{"Tooling": "pnpm", "Compliance": "Warn for a month, then block", "Publish": "GitHub Packages"}},
	} {
		t.Run(tc.frame, func(t *testing.T) {
			plain := ansi.Strip(read339(t, tc.frame))
			if held, ok := Inspect(plain); ok {
				t.Fatalf("the Submit page read as a question: %+v", held)
			}
			review, ok := ParseReview(plain)
			if !ok || review.Complete != tc.complete || review.Cursor != 1 || review.Submit != 1 {
				t.Fatalf("read %+v (%v)", review, ok)
			}
			got := map[string]string{}
			for _, answer := range review.Answers {
				got[answer.Question] = answer.Answer
			}
			if len(got) != len(tc.answers) {
				t.Fatalf("read %v, want %v", got, tc.answers)
			}
			for header, want := range tc.answers {
				if got[header] != want {
					t.Fatalf("%s: read %q, want %q", header, got[header], want)
				}
			}
		})
	}
}

// A permission prompt on 2.1.339 is still refused, never read as a question.
func TestClaude339PermissionPromptIsNotAQuestion(t *testing.T) {
	if held, ok := Parse(ansi.Strip(read339(t, "w80-permission-bash"))); ok {
		t.Fatalf("a permission prompt read as answerable: %+v", held)
	}
}

// The record Claude Code prints once the dialog is answered dropped "User".
func TestClaude339AnsweredRecord(t *testing.T) {
	blocks := ParseAnswered(ansi.Strip(read339(t, "w80-q3-after-submit")))
	if len(blocks) == 0 || len(blocks[len(blocks)-1]) != 3 {
		t.Fatalf("read %+v", blocks)
	}
	if got := blocks[len(blocks)-1][1].Answer; !SameText(got, "Warn for a month, then block") {
		t.Fatalf("second answer %q", got)
	}
}

// The relay reads every frame of the dialog as a question, the free-text row
// and a multi-select included, and the permission prompt as one.
func TestClaude339ScreenKind(t *testing.T) {
	for _, frame := range []string{"w80-q3-first", "w80-q3-on-free-text", "w40-q3-on-free-text", "w80-q3-free-text-typed",
		"w80-multiselect", "w40-ms-on-submit", "w80-multiselect-free-text-typed", "w80-q3-submit-complete"} {
		screen, ok := ReadScreen(read339(t, frame))
		if !ok || screen.Kind != ScreenQuestion {
			t.Errorf("%s: read %q (%v), want a question dialog", frame, screen.Kind, ok)
		}
	}
	if screen, ok := ReadScreen(read339(t, "w80-permission-bash")); !ok || screen.Kind != ScreenPermission {
		t.Errorf("permission prompt read %q (%v)", screen.Kind, ok)
	}
}

// An unanswered question on the Submit page is not reported answered.
func TestClaude339SubmitPageQuestions(t *testing.T) {
	for frame, answered := range map[string][]bool{
		"w80-q3-submit-unanswered": {false, false, false},
		"w80-q3-submit-complete":   {true, true, true},
	} {
		questions := Questions(read339(t, frame), nil)
		var got []bool
		for _, q := range questions {
			got = append(got, q.Answered)
		}
		if !slices.Equal(got, answered) {
			t.Errorf("%s: answered %v, want %v (%+v)", frame, got, answered, questions)
		}
	}
}

// Claude Code 2.1.341 lowercases the legend's key names ("↑/↓ to navigate ·
// enter to select · esc to cancel"). The frame is a live 2.1.341 capture with
// its words replaced.
func TestClaude341LowercaseLegend(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-2.1.341-w177-single.ansi")
	if err != nil {
		t.Fatal(err)
	}
	held, ok := Inspect(ansi.Strip(string(raw)))
	if !ok || held.Kind != KindAsk {
		t.Fatalf("read %+v (%v), want an AskUserQuestion", held, ok)
	}
	if len(held.Options) != 4 || held.Cursor != 1 || held.FreeText != 4 {
		t.Fatalf("read %+v", held)
	}
	if got, want := held.Choices(10), []string{"Ask the lead (Recommended)", "Use next free", "Stop"}; !slices.Equal(got, want) {
		t.Fatalf("choices %q, want %q", got, want)
	}
	if !strings.HasSuffix(held.Prompt, "Which position should the PR use?") {
		t.Fatalf("prompt %q", held.Prompt)
	}
}

// Three questions all headed "Approval": the Submit page lists three
// "Approval:" rows, and each question reads back its own row in order, not
// the last (or first) to name the header. The frame is
// w80-q3-submit-complete with its headers and answers replaced.
func TestClaude339SubmitPageRepeatedHeaders(t *testing.T) {
	want := []string{"Approve merge", "Approve helm upgrade", "Approve deploy"}
	raw := read339(t, "w80-approval3-submit-complete")
	review, ok := ParseReview(ansi.Strip(raw))
	if !ok || len(review.Answers) != 3 {
		t.Fatalf("read %+v (%v)", review, ok)
	}
	for _, asked := range [][]convo.AskQuestion{nil, {
		{Header: "Approval", Question: "May I merge?", Options: []convo.AskOption{{Label: "Approve merge"}}},
		{Header: "Approval", Question: "May I upgrade?", Options: []convo.AskOption{{Label: "Approve helm upgrade"}}},
		{Header: "Approval", Question: "May I deploy?", Options: []convo.AskOption{{Label: "Approve deploy"}}},
	}} {
		questions := Questions(raw, asked)
		if len(questions) != 3 {
			t.Fatalf("read %d questions: %+v", len(questions), questions)
		}
		for i, q := range questions {
			if q.Answer != want[i] {
				t.Errorf("transcript=%v: question %d read back %q, want %q", asked != nil, i+1, q.Answer, want[i])
			}
			if got, ok := AnswerFor(review.Answers, questions, i, ""); !ok || got.Answer != want[i] {
				t.Errorf("AnswerFor(%d) = %q, %v; want %q", i+1, got.Answer, ok, want[i])
			}
		}
	}
}

// Rows naming a repeated header that do not pair one to one with its
// questions -- a page that left one out -- match none of them rather than
// guess.
func TestAnswerForRefusesAnUnpairedRepeatedHeader(t *testing.T) {
	questions := []Question{{Header: "Approval"}, {Header: "Approval"}, {Header: "Other"}}
	listed := []ReviewAnswer{{Question: "Approval", Answer: "Approve merge"}, {Question: "Other", Answer: "x"}}
	if got, ok := AnswerFor(listed, questions, 1, ""); ok {
		t.Fatalf("matched %q for the second Approval out of one row", got.Answer)
	}
	if got, ok := AnswerFor(listed, questions, 2, ""); !ok || got.Answer != "x" {
		t.Fatalf("unique header read %q, %v", got.Answer, ok)
	}
}
