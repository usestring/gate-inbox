package convo

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The kinds of question Claude Code 2.1.339's extended AskUserQuestion takes.
const (
	KindChoice = "choice"
	KindText   = "text"
	KindNumber = "number"
)

// AnswerKind is how q is answered: KindChoice for a question with no kind
// (every question an older host asks), else its own kind. An unknown kind is
// returned as written, so a later one is not mistaken for a choice.
func (q AskQuestion) AnswerKind() string {
	kind := strings.ToLower(strings.TrimSpace(q.Kind))
	if kind == "" {
		return KindChoice
	}
	return kind
}

// FreeForm reports whether q is answered by writing rather than picking:
// a text or number question, which has no options of its own.
func (q AskQuestion) FreeForm() bool {
	return q.AnswerKind() == KindText || q.AnswerKind() == KindNumber
}

// CheckAnswer is nil when answer is one q can take: any words for a text
// question, a number within Min..Max on its Step for a number question.
// A choice question is checked against its options elsewhere, so it is nil.
func (q AskQuestion) CheckAnswer(answer string) error {
	answer = strings.TrimSpace(answer)
	switch q.AnswerKind() {
	case KindText:
		if answer == "" {
			return fmt.Errorf("%q asks for text and the answer is empty", q.Question)
		}
	case KindNumber:
		value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(answer, q.Unit)), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return fmt.Errorf("%q asks for a number%s and %q is not one", q.Question, q.RangeText(), answer)
		}
		if q.Min != nil && value < *q.Min || q.Max != nil && value > *q.Max {
			return fmt.Errorf("%q takes a number%s and %s is outside it", q.Question, q.RangeText(), answer)
		}
		if q.Step != nil && *q.Step > 0 {
			base := 0.0
			if q.Min != nil {
				base = *q.Min
			}
			steps := (value - base) / *q.Step
			if math.Abs(steps-math.Round(steps)) > 1e-9 {
				return fmt.Errorf("%q moves in steps of %s from %s, and %s is between steps",
					q.Question, Number(*q.Step), Number(base), answer)
			}
		}
	}
	return nil
}

// RangeText is a number question's range as " from 1 to 10 workers", or ""
// when it has none.
func (q AskQuestion) RangeText() string {
	if q.Min == nil || q.Max == nil {
		return ""
	}
	text := " from " + Number(*q.Min) + " to " + Number(*q.Max)
	if q.Unit != "" {
		text += " " + q.Unit
	}
	return text
}

// Number writes a float the way a person types it: 3, not 3.000000.
func Number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// The two rows a text question is relayed with. Neither is an answer: the
// person writes theirs in the dialog's own free-text row.
const (
	TypeAnswerLabel = "Type the answer"
	NoAnswerLabel   = "Leave it unanswered"
)

// AsChoice is q as a choice question any host's AskUserQuestion takes: with
// no kind (an older host strips kind and refuses a question with fewer than
// two options; an extended host refuses options on a text or number question
// but takes kind-less choices) and two to four options. A number question
// offers the values its range names (min, its default, max), and its
// description says any other value in range may be typed. A text question
// offers two rows that point at the free-text row, since it has no choices
// to offer; a relay that picks either is refused (IsTypingRow). A choice
// question comes back as it is, false.
func (q AskQuestion) AsChoice() (AskQuestion, bool) {
	if !q.FreeForm() {
		return q, false
	}
	out := AskQuestion{ID: q.ID, Header: q.Header, Question: q.Question}
	switch q.AnswerKind() {
	case KindNumber:
		hint := "Or type any number" + q.RangeText()
		if q.Step != nil && *q.Step > 0 {
			hint += " in steps of " + Number(*q.Step)
		}
		for _, v := range rangeValues(q) {
			out.Options = append(out.Options, AskOption{Label: Number(v), Description: hint})
		}
		if len(out.Options) >= 2 {
			return out, true
		}
		// A number question with no usable range: ask for it as text.
		fallthrough
	default:
		out.Options = []AskOption{
			{Label: TypeAnswerLabel, Description: "Not an answer by itself: choose the free-text row below and write the answer there"},
			{Label: NoAnswerLabel, Description: "Not an answer: the child's question stays open"},
		}
		return out, true
	}
}

// IsTypingRow reports whether answer is one of the rows AsChoice gives a
// text question, which stand for the answer rather than being one.
func IsTypingRow(answer string) bool {
	answer = strings.Join(strings.Fields(answer), " ")
	return strings.EqualFold(answer, TypeAnswerLabel) || strings.EqualFold(answer, NoAnswerLabel)
}

// rangeValues is min, the default and max of a number question, distinct and
// in order, or nil when it has no min below its max.
func rangeValues(q AskQuestion) []float64 {
	if q.Min == nil || q.Max == nil || !(*q.Min < *q.Max) {
		return nil
	}
	values := []float64{*q.Min}
	if q.DefaultValue != nil && *q.DefaultValue > *q.Min && *q.DefaultValue < *q.Max {
		values = append(values, *q.DefaultValue)
	}
	return append(values, *q.Max)
}
