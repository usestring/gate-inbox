package dialog

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/convo"
)

// The questions of a pending dialog, every one of them, for a parent that has
// to decide which it can settle itself and which to put to its own user.
//
// The pane shows one question of a several-question dialog at a time. What
// was asked comes from the transcript when there is one, which spells out
// every header, question and option; the pane says which are answered and
// which is on the screen. Without a transcript only the question on the
// screen can be read in full, and the rest are known by their tab labels.

// Option is one choice a question offers.
type Option struct {
	Label       string `json:"label" jsonschema:"the choice's text; pass it as the answer to pick it"`
	Description string `json:"description,omitempty" jsonschema:"what the child said the choice means"`
	Checked     bool   `json:"checked,omitempty" jsonschema:"on a multi-select question on the screen, whether its box is ticked"`
	// Preview is the markdown the dialog draws beside the option, whole: the
	// pane clips it to a box.
	Preview string `json:"preview,omitempty" jsonschema:"the markdown the dialog shows beside this option when it is focused, read whole from the child's call"`
}

// Question is one question of the dialog a session is holding.
type Question struct {
	Index       int      `json:"index" jsonschema:"1-based position in the dialog; answer_session's answers accept it as question"`
	ID          string   `json:"id,omitempty" jsonschema:"the question's id in the child's own record, when its CLI gives one"`
	Header      string   `json:"header,omitempty" jsonschema:"the question's short header, drawn as its tab label; answer_session's answers accept it as question"`
	Question    string   `json:"question" jsonschema:"the full question; empty only for a question not on the screen when no transcript could be read"`
	Options     []Option `json:"options,omitempty" jsonschema:"the child's own choices in order, without the dialog's Type something and Chat about this rows"`
	MultiSelect bool     `json:"multi_select,omitempty" jsonschema:"true for a question answered by ticking several boxes; answer it with ticks, the labels to leave ticked"`
	Answered    bool     `json:"answered" jsonschema:"whether this question already has an answer in the dialog"`
	Answer      string   `json:"answer,omitempty" jsonschema:"the answer it has, when the pane shows it"`
	OnScreen    bool     `json:"on_screen,omitempty" jsonschema:"the question the dialog is showing now"`
}

// Questions reads every question of the dialog pane is holding. pane may be
// raw or stripped; raw is better, because only its colours say which tab is
// on the screen. asked is the pending call out of the transcript, or nil.
//
// Nil for a pane holding no question dialog.
func Questions(pane string, asked []convo.AskQuestion) []Question {
	plain := ansi.Strip(pane)
	held, isDialog := Inspect(plain)
	review, isReview := ParseReview(plain)
	if !isReview && (!isDialog || held.Guarded()) {
		return nil
	}
	if isDialog && held.Kind != KindAsk {
		question := screenQuestion(1, "", held)
		markTicked(&question, held)
		return []Question{question}
	}
	stepper, tabbed := ParseStepper(pane)
	count := 1
	switch {
	case tabbed:
		count = len(stepper.Steps)
	case isReview && !isDialog:
		// A review page taller than the pane has scrolled its tab row off, so
		// the call says how many questions there are, else the page itself.
		count = max(len(asked), len(review.Answers), 1)
	}
	if isDialog && !callShows(asked, held, stepper, tabbed) {
		asked = nil
	}
	var out []Question
	if len(asked) == count {
		for i, q := range asked {
			question := Question{Index: i + 1, ID: q.ID, Header: q.Header, Question: q.Question, MultiSelect: q.MultiSelect}
			for _, option := range q.Options {
				question.Options = append(question.Options, Option{Label: option.Label, Description: option.Description, Preview: option.Preview})
			}
			out = append(out, question)
		}
	} else {
		for i := range count {
			question := Question{Index: i + 1}
			if tabbed {
				question.Header = stepper.Steps[i].Label
			}
			out = append(out, question)
		}
	}
	// Only a clipped page's partial first answer placed among named questions
	// is matched to one: its visible end may be how several of them end.
	matched := review.Answers
	if texts := QuestionWords(out); !slices.Contains(texts, "") {
		matched = review.Placed(texts).Answers
	} else if review.Tail {
		matched = matched[1:]
	}
	for i := range out {
		if tabbed {
			out[i].Answered = stepper.Steps[i].Answered
		}
		for _, answer := range matched {
			// 2.1.339's Submit page lists an unanswered question too, as
			// "Not answered", which reads back as no answer.
			if answer.Answer == "" {
				continue
			}
			if (out[i].Question != "" && (SameText(answer.Question, out[i].Question) ||
				!tabbed && SameQuestion(answer.Question, out[i].Question))) ||
				(out[i].Header != "" && answer.Names("", out[i].Header)) {
				out[i].Answer, out[i].Answered = Readable(answer.Answer), true
			}
		}
	}
	if isReview && !tabbed && !isDialog {
		reviewOnly(out, review)
	}
	if !isDialog {
		return out
	}
	// Which question the options on the screen belong to: the highlighted tab
	// on a raw capture, else the one whose text is the prompt, else the only
	// question there is.
	on := -1
	switch {
	case !tabbed:
		on = 0
	case stepper.Active >= 0 && stepper.Active < len(out):
		on = stepper.Active
	default:
		for i := range out {
			if out[i].Question != "" && samePrompt(held.Prompt, out[i].Question) {
				on = i
			}
		}
	}
	if on < 0 {
		return out
	}
	shown := screenQuestion(on+1, out[on].Header, held)
	out[on].OnScreen = true
	if out[on].Question == "" {
		out[on].Question, out[on].Options, out[on].MultiSelect = shown.Question, shown.Options, shown.MultiSelect
	}
	if held.Picked > 0 && held.Picked <= len(held.Options) {
		out[on].Answer, out[on].Answered = held.Options[held.Picked-1], true
	}
	markTicked(&out[on], held)
	return out
}

// ReadSingleClaudeQuestion reads one live AskUserQuestion without a transcript.
func ReadSingleClaudeQuestion(pane string) (Question, bool) {
	plain := unwrapLegend(ansi.Strip(pane))
	kind, legend := dialogLegend(plain)
	// A legend followed by more output belongs to an old question.
	if kind != KindAsk || strings.TrimSpace(plain[legend[1]:]) != "" {
		return Question{}, false
	}
	questions := Questions(pane, nil)
	if len(questions) != 1 {
		return Question{}, false
	}
	q := questions[0]
	return q, q.OnScreen && q.Question != "" && len(q.Options) > 0
}

// callShows reports whether asked is the call behind the dialog on the
// screen: the question it puts where the screen's question is reads as the
// prompt, and offers every choice the screen draws. A call is read from the
// transcript or the ask-pending hook's file, and either can belong to another
// dialog -- an earlier one whose file nothing replaced, or another process
// resumed onto the same conversation -- and a call that is not this dialog's
// would be relayed and answered as if it were the one standing.
func callShows(asked []convo.AskQuestion, held Dialog, stepper Stepper, tabbed bool) bool {
	shows := func(q convo.AskQuestion) bool { return askShown(q, held) }
	switch {
	case len(asked) == 0:
		return false
	case !tabbed:
		return shows(asked[0])
	case stepper.Active == len(asked):
		// The Submit tab draws no question to hold the call against.
		return true
	case stepper.Active >= 0 && stepper.Active < len(asked):
		return shows(asked[stepper.Active])
	}
	return slices.ContainsFunc(asked, shows)
}

// askShown reports whether q is the question held draws.
func askShown(q convo.AskQuestion, held Dialog) bool {
	if strings.TrimSpace(held.Prompt) != "" && !SameQuestion(held.Prompt, q.Question) {
		return false
	}
	for _, choice := range held.Choices(len(held.Options)) {
		if !slices.ContainsFunc(q.Options, func(option convo.AskOption) bool { return sameLabel(choice, option.Label) }) {
			return false
		}
	}
	return true
}

// sameLabel reports whether a choice as the pane draws it is label, however
// the pane wrapped it or cut it short with "…".
func sameLabel(drawn, label string) bool {
	cut, truncated := strings.CutSuffix(strings.TrimSpace(drawn), "…")
	cut, label = solid(cut), solid(label)
	if truncated {
		return cut != "" && strings.HasPrefix(label, cut)
	}
	return cut == label
}

// markTicked copies a multi-select's checked boxes off the screen onto the
// question's options, matched by label.
func markTicked(question *Question, held Dialog) {
	for _, n := range held.Ticked {
		if n < 1 || n > len(held.Options) {
			continue
		}
		for i := range question.Options {
			if normalise(question.Options[i].Label) == normalise(held.Options[n-1]) {
				question.Options[i].Checked = true
			}
		}
	}
}

// screenQuestion is the question on the screen, read off the pane alone.
func screenQuestion(index int, header string, held Dialog) Question {
	question := Question{Index: index, Header: header, Question: joinLines(held.Prompt), MultiSelect: held.MultiSelect, OnScreen: true}
	for _, choice := range held.Choices(len(held.Options)) {
		question.Options = append(question.Options, Option{Label: choice})
	}
	return question
}

// samePrompt reports whether a prompt read off a pane, wrapped to its width,
// is the question text.
func samePrompt(prompt, question string) bool {
	return normalise(joinLines(prompt)) == normalise(question)
}

func joinLines(text string) string { return strings.Join(strings.Fields(text), " ") }

// Resolve finds which question ref names: its 1-based index, its header, or
// its text. A header matches a tab label cut short with "…" by its start, and
// a question's text by being contained in it; each only when exactly one
// question matches, because answering the wrong question is worse than
// asking which one was meant.
func Resolve(questions []Question, ref string) (int, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil {
		if n < 1 || n > len(questions) {
			return 0, fmt.Errorf("question %d does not exist; the dialog asks %d", n, len(questions))
		}
		return n - 1, nil
	}
	want := normalise(ref)
	if want == "" {
		return 0, fmt.Errorf("question is empty; name it by its index (1 to %d), header or text", len(questions))
	}
	for _, match := range []func(Question) bool{
		func(q Question) bool { return normalise(q.Header) == want },
		func(q Question) bool { return normalise(q.Question) == want },
		func(q Question) bool {
			header := normalise(strings.TrimSuffix(q.Header, "…"))
			return header != "" && (strings.HasPrefix(want, header) && strings.HasSuffix(q.Header, "…") ||
				strings.HasPrefix(header, want))
		},
		func(q Question) bool { return q.Question != "" && strings.Contains(normalise(q.Question), want) },
	} {
		found, count := 0, 0
		for i, q := range questions {
			if match(q) {
				found, count = i, count+1
			}
		}
		if count == 1 {
			return found, nil
		}
		if count > 1 {
			return 0, fmt.Errorf("%q matches more than one question; name it by its index", ref)
		}
	}
	return 0, fmt.Errorf("%q names none of the dialog's questions; name one by its index (1 to %d), header or text", ref, len(questions))
}

// Choose finds the option an answer names on a question, 1-based, or 0 for
// words that are none of them. The same rule as Dialog.Choose, over the
// question's own labels.
func (q Question) Choose(answer string) int {
	labels := make([]string, len(q.Options))
	for i, option := range q.Options {
		labels[i] = option.Label
	}
	return Dialog{Options: labels}.Choose(answer)
}

// RenderQuestions is the questions as text, for a message: each with its
// header, whether it is answered, and its choices with what the child said
// they mean, in the child's words.
func RenderQuestions(questions []Question) string {
	var out strings.Builder
	for i, q := range questions {
		if i > 0 {
			out.WriteString("\n")
		}
		fmt.Fprintf(&out, "Question %d of %d", q.Index, len(questions))
		if q.Header != "" {
			fmt.Fprintf(&out, " [%s]", q.Header)
		}
		switch {
		case q.Answered && q.Answer != "":
			fmt.Fprintf(&out, " -- already answered: %s", q.Answer)
		case q.Answered:
			out.WriteString(" -- already answered")
		}
		if q.MultiSelect {
			out.WriteString(" -- multi-select: answer with ticks")
		}
		out.WriteString("\n")
		if q.Question != "" {
			out.WriteString(q.Question + "\n")
		} else {
			out.WriteString("(not on the screen, and no transcript to read it from)\n")
		}
		for n, option := range q.Options {
			box := ""
			if q.MultiSelect && q.OnScreen {
				box = "[ ] "
				if option.Checked {
					box = "[x] "
				}
			}
			fmt.Fprintf(&out, "  %d. %s%s", n+1, box, option.Label)
			if option.Description != "" {
				fmt.Fprintf(&out, " -- %s", option.Description)
			}
			out.WriteString("\n")
			if option.Preview != "" {
				out.WriteString("     preview:\n")
				for _, line := range strings.Split(strings.TrimRight(option.Preview, "\n"), "\n") {
					out.WriteString("     | " + line + "\n")
				}
			}
		}
	}
	return out.String()
}

// reviewOnly fills in what a review page with no tab row says about out. With
// no call to name the questions, the page's own rows are the questions. On a
// clipped page every question above the first one it still shows scrolled
// off answered: the page lists only answered questions, in order, and its
// warning that one is missing is drawn above them, out of sight too.
func reviewOnly(out []Question, review Review) {
	if len(out) == len(review.Answers) {
		for i, answer := range review.Answers {
			if out[i].Question == "" {
				out[i].Question, out[i].Answer, out[i].Answered = answer.Question, Readable(answer.Answer), true
			}
		}
	}
	if !review.Clipped {
		return
	}
	first := slices.IndexFunc(out, func(q Question) bool { return q.Answered })
	for i := 0; i < first; i++ {
		out[i].Answered = true
	}
}

// OnReview reads the review page a several-question dialog ends on off pane,
// raw or stripped: ok only when that page is what the pane holds, with no
// question dialog drawn over it.
func OnReview(pane string) (Review, bool) {
	plain := ansi.Strip(pane)
	if _, isDialog := Inspect(plain); isDialog {
		return Review{}, false
	}
	return ParseReview(plain)
}

// Done reports whether the page is ready to send: it shows no warning, it
// lists at least one answer, and every one of questions -- what Questions
// read off the same pane -- has an answer.
func (r Review) Done(questions []Question) bool {
	if !r.Complete || len(r.Answers) == 0 {
		return false
	}
	if len(questions) == 0 {
		return true
	}
	for _, q := range questions {
		if !q.Answered {
			return false
		}
	}
	return true
}

// QuestionWords is each question's words, in order.
func QuestionWords(questions []Question) []string {
	texts := make([]string, len(questions))
	for i, q := range questions {
		texts[i] = q.Question
	}
	return texts
}
