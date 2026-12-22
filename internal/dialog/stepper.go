package dialog

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Reading the tabs of a several-question AskUserQuestion.
//
// Claude Code draws a call asking several questions as one dialog with a row
// of tabs above the question on the screen, captured from 2.1.283:
//
//	←  ☒ Tooling  ☐ Compliance  ☐ npm publish  ☐ Run tests  ✔ Submit  →
//
// One entry per question, ☐ until it is answered and ☒ after, then the Submit
// tab, whose page reviews the answers and sends them. Right and Left (or Tab)
// move between tabs without touching an answer; picking a choice answers the
// question and moves on to the next tab by itself. The labels are the
// questions' headers cut to fit: at 50 columns the row above reads
// "☐ Tooling  ☐ Com…  ☐ npm…  ☐ Run…", the tab being shown is drawn with its
// label as whole as the width allows and the others shrink around it, and at
// 44 columns the row itself can wrap onto a second line. So the labels are a
// hint and nothing is keyed off them; the glyphs are what is counted.
//
// Which tab is being shown is marked only by the background colour it is
// drawn on, so that needs the raw capture. A stripped one still says how many
// questions there are and which are answered.

// Step is one question's tab.
type Step struct {
	// Label is the tab's text as drawn, which may be cut short with "…" or
	// be empty on a pane narrow enough to wrap the row.
	Label string
	// Answered is a tab drawn ☒.
	Answered bool
}

// Stepper is the row of tabs a several-question dialog draws.
type Stepper struct {
	// Steps are the question tabs in order, Submit not included.
	Steps []Step
	// Active is the 0-based tab being shown: len(Steps) is the Submit tab,
	// and -1 is a capture that does not say (a stripped one).
	Active int
}

// OnSubmit reports whether the Submit tab is the one being shown.
func (s Stepper) OnSubmit() bool { return s.Active == len(s.Steps) }

// AllAnswered reports whether every question tab is ticked.
func (s Stepper) AllAnswered() bool {
	for _, step := range s.Steps {
		if !step.Answered {
			return false
		}
	}
	return len(s.Steps) > 0
}

// Unanswered is how many question tabs are not ticked.
func (s Stepper) Unanswered() int {
	n := 0
	for _, step := range s.Steps {
		if !step.Answered {
			n++
		}
	}
	return n
}

const (
	glyphPending  = '☐' // ☐
	glyphChecked  = '☑' // ☑, drawn by older releases for an answered tab
	glyphAnswered = '☒' // ☒
	glyphSubmit   = '✔' // ✔
)

// stepperStart is the stripped row's opening: the left arrow, then an entry.
var stepperStart = regexp.MustCompile(`^[ \x{A0}]*\x{2190}[ \x{A0}]+[\x{2610}-\x{2612}\x{2714}]`)

// ParseStepper reads the tab row out of a pane, raw or stripped. ok is false
// for a pane with no such row, which is every single-question dialog.
func ParseStepper(pane string) (Stepper, bool) {
	for _, raw := range strings.Split(pane, "\n") {
		plain := ansi.Strip(raw)
		if !stepperStart.MatchString(plain) || !strings.ContainsRune(plain, glyphSubmit) {
			continue
		}
		return readStepperRow(raw)
	}
	return parseTabRow(pane)
}

// The tab row Claude Code 2.1.339 draws instead, captured at 40, 50, 80 and
// 160 columns:
//
//	Ask  Tooling ✔   Compliance   Publish   Submit
//
// A title, one tab per question and the Submit tab, each drawn as its label
// padded by a space and separated by one more, so two or more spaces stand
// between tabs and one between the words of a label. There are no arrows or
// boxes: an answered question's label is followed by "✔", and the tab being
// shown is drawn in reverse video, which only the raw capture carries. A
// pane too narrow for the row wraps it onto further rows indented under the
// title. A single question draws "Ask · Tooling" there and no Submit tab, so
// it has no tab row, as before.
//
// The row is the first thing under the rule that is the dialog's top edge,
// which is what tells it from a line of the conversation that happens to end
// in "Submit".

// tabGap splits a tab row into its cells.
var tabGap = regexp.MustCompile(`[ \x{A0}]{2,}`)

// tabRowLines finds the 2.1.339 tab row: the rows it spans, [from, to), the
// last such row on the pane. ok is false for a pane with none.
func tabRowLines(lines []string) (from, to int, ok bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if !isRule(ansi.Strip(lines[i])) {
			continue
		}
		top := i + 1
		for top < len(lines) && strings.TrimSpace(ansi.Strip(lines[top])) == "" {
			top++
		}
		if top >= len(lines) {
			continue
		}
		joined := ""
		for end := top; end < len(lines) && end < top+4; end++ {
			row := strings.TrimRight(ansi.Strip(lines[end]), " \t\u00a0")
			if strings.TrimSpace(row) == "" {
				break
			}
			if end > top && !strings.HasPrefix(row, "   ") {
				break
			}
			joined += "  " + strings.TrimSpace(row)
			cells := tabGap.Split(strings.TrimSpace(joined), -1)
			if len(cells) >= 3 && cells[len(cells)-1] == "Submit" {
				return top, end + 1, true
			}
		}
	}
	return 0, 0, false
}

// parseTabRow reads the 2.1.339 tab row.
func parseTabRow(pane string) (Stepper, bool) {
	lines := strings.Split(strings.ReplaceAll(pane, "\r", ""), "\n")
	from, to, ok := tabRowLines(lines)
	if !ok {
		return Stepper{}, false
	}
	// The rows joined into one, with the plain offset at which the reverse
	// (or background) run marking the active tab starts.
	var plain strings.Builder
	highlight := -1
	for i, raw := range lines[from:to] {
		if i > 0 {
			plain.WriteString("  ")
		}
		rest := raw
		for len(rest) > 0 {
			loc := sgrRun.FindStringSubmatchIndex(rest)
			if loc == nil {
				plain.WriteString(ansi.Strip(rest))
				break
			}
			plain.WriteString(ansi.Strip(rest[:loc[0]]))
			if highlight < 0 && (setsBackground(rest[loc[2]:loc[3]]) || setsReverse(rest[loc[2]:loc[3]])) {
				highlight = plain.Len()
			}
			rest = rest[loc[1]:]
		}
	}
	row := plain.String()
	stepper := Stepper{Active: -1}
	type cell struct {
		at   int
		text string
	}
	var cells []cell
	at := 0
	for _, gap := range append(tabGap.FindAllStringIndex(row, -1), []int{len(row), len(row)}) {
		if text := strings.TrimSpace(row[at:gap[0]]); text != "" {
			cells = append(cells, cell{at, text})
		}
		at = gap[1]
	}
	if len(cells) < 3 || cells[len(cells)-1].text != "Submit" {
		return Stepper{}, false
	}
	for i, c := range cells[1:] {
		// The reverse run opens on the space padding the active label, so
		// the first cell starting at or after it is the active one.
		if highlight >= 0 && stepper.Active < 0 && highlight <= c.at {
			stepper.Active = i
		}
		if i == len(cells)-2 {
			break
		}
		label, answered := strings.CutSuffix(c.text, " \u2714")
		stepper.Steps = append(stepper.Steps, Step{Label: strings.TrimSpace(label), Answered: answered})
	}
	return stepper, true
}

// setsReverse reports whether one SGR's parameters turn on reverse video,
// which is how Claude Code 2.1.339 marks the tab being shown.
func setsReverse(params string) bool {
	for _, code := range sgrCodes(params) {
		if code == 7 {
			return true
		}
	}
	return false
}

// sgrCodes is an SGR's attribute codes without the colour operands after a
// 38, 48 or 58: in "38;5;7" the 7 is a colour, not reverse video, and in
// "38;5;44" the 44 is not a background.
func sgrCodes(params string) []int {
	fields := strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' })
	var codes []int
	for i := 0; i < len(fields); i++ {
		code, err := strconv.Atoi(fields[i])
		if err != nil {
			continue
		}
		codes = append(codes, code)
		if (code == 38 || code == 48 || code == 58) && i+1 < len(fields) {
			switch fields[i+1] {
			case "5":
				i += 2
			case "2":
				i += 4
			}
		}
	}
	return codes
}

var sgrRun = regexp.MustCompile(`\x1b\[([0-9;:]*)m`)

// readStepperRow walks one row of the capture, glyph by glyph, noting where
// the first background colour starts: the entry after it is the active one.
func readStepperRow(raw string) (Stepper, bool) {
	highlight := -1 // byte offset into the stripped row
	var plain strings.Builder
	rest := raw
	for len(rest) > 0 {
		loc := sgrRun.FindStringSubmatchIndex(rest)
		if loc == nil {
			plain.WriteString(ansi.Strip(rest))
			break
		}
		plain.WriteString(ansi.Strip(rest[:loc[0]]))
		if highlight < 0 && setsBackground(rest[loc[2]:loc[3]]) {
			highlight = plain.Len()
		}
		rest = rest[loc[1]:]
	}
	row := plain.String()
	stepper := Stepper{Active: -1}
	type entry struct {
		at    int
		glyph rune
	}
	var entries []entry
	for at, r := range row {
		switch r {
		case glyphPending, glyphChecked, glyphAnswered, glyphSubmit:
			entries = append(entries, entry{at, r})
		}
	}
	if len(entries) < 2 || entries[len(entries)-1].glyph != glyphSubmit {
		return Stepper{}, false
	}
	for i, e := range entries {
		end := len(row)
		if i+1 < len(entries) {
			end = entries[i+1].at
		}
		label := row[e.at+len(string(e.glyph)) : end]
		label = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(label), "→"))
		if highlight >= 0 && stepper.Active < 0 && highlight <= e.at {
			stepper.Active = i
		}
		if e.glyph == glyphSubmit {
			continue
		}
		stepper.Steps = append(stepper.Steps, Step{
			Label:    label,
			Answered: e.glyph != glyphPending,
		})
	}
	return stepper, true
}

// setsBackground reports whether one SGR's parameters set a background
// colour: 40-47, 100-107, or the 48 that introduces an indexed or truecolour
// one. Which colour is not read, only that there is one.
func setsBackground(params string) bool {
	for _, code := range sgrCodes(params) {
		if code == 48 || (code >= 40 && code <= 47) || (code >= 100 && code <= 107) {
			return true
		}
	}
	return false
}

// Review is the Submit tab's page: each question with the answer it will
// send, and the two choices under them.
//
//	Review your answers
//	 │ ● Which package manager should the new workspace standardise on for every
//	 │   JavaScript package?
//	   → pnpm
//	 ● Should the release pipeline block on the licence compliance scan?
//	   → Warn for a month, then block
//	Ready to submit your answers?
//	❯ 1. Submit answers
//	  2. Cancel
//
// It draws no legend, so Inspect does not read it as a dialog; this is its
// reader.
//
// A page taller than the pane scrolls its top off: the tab row first, then
// "Review your answers" and the first questions, so all that is left is the
// tail of one question, the rest, and the choices. Seen live on Claude Code
// 2.1.321-322 with three long Approval questions. Such a
// page is still read, from the top of the pane, when it ends on "Ready to
// submit your answers?" and its choices; Clipped says so.
type Review struct {
	// Answers are the questions answered so far, in order. On a clipped page
	// the first may hold only the end of its question.
	Answers []ReviewAnswer
	// Complete is false while the page warns that not every question has an
	// answer. The warning is drawn under the heading, so a clipped page
	// cannot show it: there Complete is only what the visible rows say.
	Complete bool
	// Clipped is a page whose heading has scrolled off the top of the pane:
	// it may list answers it no longer shows.
	Clipped bool
	// Tail is a clipped page whose first answer holds only the end of its
	// question, which may end the same way as others do. Placed says which
	// question it is.
	Tail bool
	// Cursor is the 1-based choice the marker is on: 1 is "Submit answers".
	Cursor int
	// Submit is the 1-based row of "Submit answers", 0 when it is not drawn.
	Submit int
}

// ReviewAnswer is one question on the review page and its answer.
//
// Claude Code 2.1.339's Submit page names a question by its header alone, so
// there Question is the header; AnswerFor reads either.
type ReviewAnswer struct {
	Question string
	Answer   string
}

// reviewPrompt is the line above the review page's choices.
const reviewPrompt = "Ready to submit your answers?"

// AnswerFor finds the entry listed for questions[index], whose text is text
// (the question's own when text is empty). An entry naming the question by its
// text is taken first; one naming it by its header, as 2.1.339's Submit page
// does, otherwise.
//
// Headers repeat: a dialog asking three approvals heads each "Approval", and
// 2.1.339's Submit page then lists three "Approval:" rows. Each such row is
// the question at the same place among the questions sharing that header --
// the page lists every question in the dialog's order -- so the second
// "Approval" question's answer is the second "Approval:" row. Taking the first
// row that named the header verified every approval against the first
// answer, and taking the last read every one back as the last.
func AnswerFor(listed []ReviewAnswer, questions []Question, index int, text string) (ReviewAnswer, bool) {
	var header string
	if index >= 0 && index < len(questions) {
		header = questions[index].Header
		if text == "" {
			text = questions[index].Question
		}
	}
	if text != "" {
		matches := matching(listed, func(a ReviewAnswer) bool { return SameQuestion(a.Question, text) })
		peers := peerIndexes(questions, index, func(q Question) bool { return q.Question != "" && SameQuestion(q.Question, text) })
		if entry, ok := nth(listed, matches, peers, index); ok {
			return entry, true
		}
	}
	if normalise(header) == "" {
		return ReviewAnswer{}, false
	}
	matches := matching(listed, func(a ReviewAnswer) bool { return normalise(a.Question) == normalise(header) })
	peers := peerIndexes(questions, index, func(q Question) bool { return normalise(q.Header) == normalise(header) })
	return nth(listed, matches, peers, index)
}

// matching is the positions in listed whose entry match holds for.
func matching(listed []ReviewAnswer, match func(ReviewAnswer) bool) []int {
	var out []int
	for i, entry := range listed {
		if match(entry) {
			out = append(out, i)
		}
	}
	return out
}

// peerIndexes is the positions of the questions match holds for, index
// always among them.
func peerIndexes(questions []Question, index int, match func(Question) bool) []int {
	var out []int
	for i, q := range questions {
		if i == index || match(q) {
			out = append(out, i)
		}
	}
	if !slices.Contains(out, index) {
		out = append(out, index)
	}
	return out
}

// nth is the entry for the question at index when the entries naming it and
// the questions they could belong to pair one to one, in order. Counts that
// differ -- a page that left out an unanswered one of them -- cannot say
// which is which, and nothing is returned.
func nth(listed []ReviewAnswer, matches, peers []int, index int) (ReviewAnswer, bool) {
	if len(matches) == 0 || len(matches) != len(peers) {
		return ReviewAnswer{}, false
	}
	return listed[matches[slices.Index(peers, index)]], true
}

// ParseReview reads the Submit tab's page off a stripped pane.
func ParseReview(pane string) (Review, bool) {
	lines := strings.Split(pane, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "Review your answers" {
			start = i
		}
	}
	clipped := false
	if start < 0 {
		// 2.1.339's Submit page draws no heading: questions by header under
		// the tab row.
		if review, ok := parseSubmitPage(lines); ok {
			return review, true
		}
		if !endsOnReviewChoices(lines) {
			return Review{}, false
		}
		// The heading scrolled off: read from the top, and take the rows
		// above the first question's bullet as the end of a question.
		lines = append([]string{""}, lines...)
		start, clipped = 0, true
	}
	review := Review{Complete: true, Clipped: clipped}
	var current *ReviewAnswer
	var tail string // a clipped question's visible end, before its arrow
	inAnswer := false
	width := paneWidth(lines)
	for i, line := range lines[start+1:] {
		joined := continuation(lines[start+i], line, width)
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "│"))
		switch {
		case text == "":
			continue
		case strings.HasPrefix(text, "⚠"):
			review.Complete = false
		case strings.HasPrefix(text, "● "):
			review.Answers = append(review.Answers, ReviewAnswer{Question: strings.TrimSpace(text[len("● "):])})
			current, inAnswer, tail = &review.Answers[len(review.Answers)-1], false, ""
		case strings.HasPrefix(text, "→ ") && current == nil && clipped && len(review.Answers) == 0 && tail != "":
			review.Answers = append(review.Answers, ReviewAnswer{Question: tail, Answer: strings.TrimSpace(text[len("→ "):])})
			review.Tail = true
			current, inAnswer, tail = &review.Answers[0], true, ""
		case strings.HasPrefix(text, "→ ") && current != nil && !inAnswer:
			current.Answer = strings.TrimSpace(text[len("→ "):])
			inAnswer = true
		case strings.HasPrefix(text, "Ready to submit your"), reviewScroll.MatchString(text):
			// Whole, or the first row of it wrapped on a narrow pane; or the
			// marker of a page scrolled inside its own box.
			current, inAnswer = nil, false
		case inAnswer && current != nil && !askOption.MatchString(line):
			// An answer longer than the pane is wide wraps under its arrow.
			current.Answer += joined + text
		case askOption.MatchString(line):
			match := askOption.FindStringSubmatch(line)
			n, _ := strconv.Atoi(match[2])
			if match[1] != "" {
				review.Cursor = n
			}
			if normalise(match[3]) == "submit answers" {
				review.Submit = n
			}
		case current != nil && current.Answer == "":
			current.Question += joined + text
		case clipped && current == nil && len(review.Answers) == 0:
			if tail != "" {
				tail += joined
			}
			tail += text
		}
	}
	if review.Submit == 0 || (clipped && len(review.Answers) == 0) {
		return Review{}, false
	}
	return review, true
}

// Placed names the question a clipped page's partial first answer belongs
// to, given the dialog's questions in order. The page lists answers in
// question order, so that row is the question just before the one the next
// row shows whole. Its visible end alone cannot say: questions often end
// alike, and one ending the same way may have scrolled off whole. A partial
// answer that cannot be placed, or any with no questions known, is dropped,
// so it reads as scrolled off rather than as another question's answer.
func (r Review) Placed(questions []string) Review {
	if !r.Tail || len(r.Answers) == 0 {
		return r
	}
	r.Answers, r.Tail = slices.Clone(r.Answers), false
	owner := -1
	if len(r.Answers) > 1 {
		if next := questionIndex(questions, r.Answers[1].Question); next > 0 &&
			SameQuestion(r.Answers[0].Question, questions[next-1]) {
			owner = next - 1
		}
	}
	if owner < 0 {
		r.Answers = r.Answers[1:]
		return r
	}
	r.Answers[0].Question = questions[owner]
	return r
}

// questionIndex is the index of the one question drawn is, or -1 when none
// or several are.
func questionIndex(questions []string, drawn string) int {
	for _, same := range []func(a, b string) bool{SameText, SameQuestion} {
		found := -1
		for i, question := range questions {
			if same(drawn, question) {
				if found >= 0 {
					found = -2
					break
				}
				found = i
			}
		}
		if found >= 0 {
			return found
		}
	}
	return -1
}

// reviewScroll is the marker Claude Code draws over the review page's choices
// when it scrolls the page inside its own box: on 2.1.328 the page then ends
// "↑ 6 more lines" with "Ready to submit your answers?" out of sight.
var reviewScroll = regexp.MustCompile(`^[\x{2191}\x{2193}] \d+ more lines?$`)

// endsOnReviewChoices reports whether the pane ends the way the review page
// does: "Ready to submit your answers?" (whole or wrapped), or the page's
// scroll marker over a first choice of "Submit answers", then nothing but its
// numbered choices.
func endsOnReviewChoices(lines []string) bool {
	end := len(lines) - 1
	choices := 0
	first := ""
	for ; end >= 0; end-- {
		text := strings.TrimSpace(lines[end])
		switch {
		case text == "":
			continue
		case askOption.MatchString(lines[end]):
			choices++
			first = askOption.FindStringSubmatch(lines[end])[3]
			continue
		}
		break
	}
	if end < 0 || choices < 2 {
		return false
	}
	text := strings.TrimSpace(lines[end])
	if text == reviewPrompt {
		return true
	}
	if reviewScroll.MatchString(text) {
		return normalise(first) == "submit answers"
	}
	return text == "answers?" && end > 0 && strings.TrimSpace(lines[end-1]) == "Ready to submit your"
}

// Claude Code 2.1.339's Submit tab, under its tab row:
//
//	Tooling:     pnpm
//	Compliance:  Warn for a month, then
//	             block
//	Publish:     Not answered
//
//	❯ 1. Submit answers
//	  2. Cancel
//
// Each question by its header, and its answer or "Not answered"; an answer
// too long for the pane wraps under itself. Submitting with a question not
// answered is allowed and sends the rest, so Complete is what says whether
// every question has one.
var submitPageRow = regexp.MustCompile(`^[ \x{A0}]{0,4}(\S[^:\n]*?):[ \x{A0}]+(\S.*?)[ \x{A0}]*$`)

const notAnswered = "Not answered"

// parseSubmitPage reads the 2.1.339 Submit page off stripped lines.
func parseSubmitPage(lines []string) (Review, bool) {
	_, end, ok := tabRowLines(lines)
	if !ok {
		return Review{}, false
	}
	review := Review{Complete: true}
	var current *ReviewAnswer
	answerColumn := 0
	for _, line := range lines[end:] {
		text := strings.TrimSpace(line)
		switch {
		case text == "":
			current = nil
		case askOption.MatchString(line):
			match := askOption.FindStringSubmatch(line)
			n, _ := strconv.Atoi(match[2])
			if match[1] != "" {
				review.Cursor = n
			}
			if normalise(match[3]) == "submit answers" {
				review.Submit = n
			}
			current = nil
		case review.Submit == 0 && review.Cursor == 0 && submitPageRow.MatchString(line):
			match := submitPageRow.FindStringSubmatch(line)
			answer := match[2]
			if answer == notAnswered {
				answer, review.Complete = "", false
			}
			review.Answers = append(review.Answers, ReviewAnswer{Question: match[1], Answer: answer})
			current = &review.Answers[len(review.Answers)-1]
			answerColumn = len([]rune(line[:strings.Index(line, match[2])]))
		case current != nil && current.Answer != "" && indentOf(line) >= answerColumn && answerColumn > 0:
			current.Answer += " " + text
		}
	}
	if review.Submit == 0 || len(review.Answers) == 0 {
		return Review{}, false
	}
	return review, true
}
