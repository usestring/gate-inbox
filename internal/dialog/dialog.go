// Package dialog reads the question dialogs agent CLIs draw in a pane: what
// is asked, the choices, and which keystrokes answer it. answer_session,
// read_session and the child-question relay all read a dialog through it.
package dialog

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// The kinds are distinguishable on the screen, and the status rules already
// distinguish them: a permission prompt closes with "Enter to confirm",
// AskUserQuestion draws a keybinding legend naming Esc to cancel, and Codex
// closes its own three dialogs with three more. Those legends are the signal
// here too, so the readings cannot drift. Kind, in shape.go, is the set and
// why each is told apart.
//
// A permission or elicitation prompt stays the dialog guard. It asks whether
// this program may do something, which is the human's to answer. It is parsed
// rather than skipped, so that refusal can name it; Guarded is what keeps it
// unanswered.

// askLegend is the line AskUserQuestion draws under its options. Only its
// ends are spelled. The middle varies by dialog and by where the cursor is:
// "↑/↓ to navigate", "Tab/Arrow keys to navigate", and on the free-text row
// Claude Code 2.1.283 adds "ctrl+g to edit in nano" -- a legend that matched
// three segments exactly read that row as no dialog at all.
//
// Claude Code 2.1.339 leads with the navigation instead, and drops segments
// rather than wrapping as the pane narrows: "↑/↓ to navigate · ←/→ to switch ·
// Enter to select · Esc to cancel" at 80 columns is "Enter to select · Esc to
// cancel" at 50. Its free-text row says "Enter to submit · ctrl+g to edit in
// nano", and a multi-select "Space to toggle" -- or "Enter to confirm" on its
// free-text and Submit rows, which is a permission prompt's verb: Inspect
// tells those two apart by the checkboxes, see askConfirm.
//
// Claude Code 2.1.341 lowercases the key names: "↑/↓ to navigate · enter to
// select · esc to cancel". Read as no dialog, a child's question could not
// take a typed answer, so its parent was sent back to relay raw keys.
var askLegend = regexp.MustCompile(
	`(?m)^[ \x{A0}]*(?:[Ee]nter to select|\x{2191}/\x{2193} to navigate|[Ee]nter to submit|[Ss]pace to toggle)` +
		`(?: \x{B7} [^\x{B7}\n]+)*? \x{B7} [Ee]sc to cancel[ \x{A0}]*$`)

// askConfirm is a 2.1.339 multi-select's legend on its free-text and Submit
// rows at a width that drops the navigation segment: "Enter to confirm · Esc
// to cancel", the same words an older permission prompt closes with. Only
// the boxes in front of the choices say it is a question. Either case, as
// 2.1.358 lowercases it.
var askConfirm = regexp.MustCompile(`^[ \x{A0}]*[Ee]nter to confirm\b`)

// askEditsText is the legend segment Claude Code adds while the cursor is on
// a free-text row, which is how that row is found once words typed into it
// have replaced its label.
const askEditsText = "ctrl+g to edit in"

// askOption matches one numbered choice, with or without the cursor on it.
// Two marker glyphs, because two harnesses draw one: Claude Code's heavy
// angle and Codex's light one. A numbered line is only ever read under a
// legend, so a worker's own "1." in prose is not a choice here.
var askOption = regexp.MustCompile(`(?m)^[ \x{A0}]*([\x{276F}\x{203A}][ \x{A0}]+)?(\d+)\.[ \x{A0}]+(.+?)[ \x{A0}]*$`)

// askCheckbox is the box a multi-select draws in front of each of its
// choices. It is chrome, not part of the choice: left on, "[ ] Build" matches
// no answer any manager or operator would write, so the option could not be
// selected and the answer was typed at a pane that takes keystrokes.
var askCheckbox = regexp.MustCompile(`^\[([ xX*\x{2713}\x{2714}]?)\][ \x{A0}]+`)

// askPicked is the tick Claude Code draws after the choice already made on a
// question of a several-question dialog, when that question is visited
// again: "2. pnpm ✔". It is not part of the choice's text.
var askPicked = regexp.MustCompile(`[ \x{A0}]+\x{2714}$`)

// askSubmitRow is the row a multi-select draws under its free-text row:
// "Submit", unnumbered, with the marker in front of it when it is selected.
// Claude Code 2.1.339 labels it "Next" on a multi-select that is one tab of
// several, and "Submit" when it is the only question.
var askSubmitRow = regexp.MustCompile(`(?m)^[ \x{A0}]*([\x{276F}\x{203A}])?[ \x{A0}]*(?:Submit|Next)[ \x{A0}]*$`)

// askStepper is the row a multi-question dialog draws above its options: one
// box per question, ticked as each is answered, then Submit. Its presence is
// how this tells one question from several, and its boxes are how many are
// left.
var askStepper = regexp.MustCompile(`(?m)^[ \x{A0}]*\x{2190}[ \x{A0}]+(.*\x{2714}.*?)[ \x{A0}]*\x{2192}[ \x{A0}]*$`)

// Dialog is a question dialog as it stands on the screen.
type Dialog struct {
	// Kind is which harness drew it and which of that harness's dialogs it
	// is, read off the legend. It decides nothing about the options and
	// everything about whether they may be keyed: see Guarded and Refusal.
	Kind Kind
	// Prompt is what the worker asked, as the pane shows it.
	Prompt string
	// Options are the numbered choices in screen order.
	Options []string
	// Cursor is the 1-based option the marker sits on, or 0 when the pane does
	// not say which one that is: a dialog whose selection has scrolled off,
	// one drawn in a way this cannot read, or one showing the marker glyph on
	// more than one row. Nothing is keyed from 0, because moving from a
	// position this does not know would answer with whatever it landed on.
	Cursor int
	// MultiSelect marks a dialog whose choices are checkboxes. Enter toggles
	// one rather than answering, and the answer is only taken when Submit is
	// reached, so a single keystroke does not answer this dialog at all.
	MultiSelect bool
	// Steps is how many questions this one call is asking, and Answered how
	// many of them are ticked. 0 for a dialog with no stepper row, which is
	// the ordinary single question.
	Steps    int
	Answered int
	// Picked is the 1-based option already chosen on a question being
	// visited again, read off its tick; 0 when none is drawn.
	Picked int
	// Ticked are the 1-based options of a multi-select whose box is checked.
	Ticked []int
	// FreeText is the 1-based row that takes typed words, AskUserQuestion's
	// "Type something.", or 0 for a dialog that draws none. Words pasted
	// anywhere else are dropped by the dialog, and the Enter that follows
	// them then picks whatever option the cursor was on.
	FreeText int
	// SubmitRow is the unnumbered "Submit" row a multi-select draws under its
	// free-text row (Claude Code 2.1.286), and OnSubmit that the marker is on
	// it. Enter there records the ticked boxes as the question's answer.
	// Down from the free-text row lands on it, so the rows after it are one
	// further away than their numbers say.
	SubmitRow bool
	OnSubmit  bool
}

// Standing is how many of the dialog's questions are still unanswered: 1 for
// an ordinary dialog, and the rest of the ladder for a stepper part way
// through.
func (d Dialog) Standing() int {
	if d.Steps == 0 {
		return 1
	}
	return d.Steps - d.Answered
}

// Parse reads out of a pane a dialog a keystroke could answer. ok is false
// for a pane holding none, which includes every permission prompt and
// Codex's first-run trust dialog -- both are read, and both are the human's.
//
// This is the reading every caller that acts on a dialog wants: the poller
// marking a child's wait answerable, and the relay that hands a parent its
// child's question. A caller that has to
// explain a refusal wants Inspect instead, which keeps the guarded ones.
func Parse(pane string) (Dialog, bool) {
	dialog, ok := Inspect(pane)
	if !ok || dialog.Guarded() {
		return Dialog{}, false
	}
	return dialog, true
}

// Inspect reads whatever dialog a pane is holding, guarded kinds
// included. ok is false only where there is no dialog on the pane at all.
//
// The split exists because "this is not a dialog" and "this is a dialog you
// may not answer" are two different things to do -- send words, or put it to a
// person -- and one refusal covering both sent every caller down the path that
// does not work. Kind has what that cost.
func Inspect(pane string) (Dialog, bool) {
	pane = unwrapLegend(pane)
	kind, legend := dialogLegend(pane)
	if legend == nil {
		return Dialog{}, false
	}
	// Only what is above the legend: a pane can carry an input line and an
	// older dialog's text below it, and the choices being answered are the
	// ones this legend belongs to.
	head := unboxPreview(pane[:legend[0]])
	// The pane's width, read off its widest row, is what tells a row the
	// terminal folded from one the agent ended. An unboxed preview's rows are
	// cut at the box's column, not at the pane's edge, so they say nothing.
	margin := 0
	if head == pane[:legend[0]] {
		margin = widestRow(head)
	}
	matches, first := dialogOptions(head)
	if len(matches) < 2 {
		// One choice is not a choice, and none means the options scrolled
		// away. Either way there is nothing here to select.
		return Dialog{}, false
	}
	dialog := Dialog{Kind: kind, Options: make([]string, 0, len(matches))}
	// More than one row can carry the marker glyph: Claude Code leaves a dim
	// one behind on the row the selection came from, and only the colour it is
	// drawn in tells that from the live one. The colour is gone by the time a
	// pane reaches here -- the event carries the stripped capture -- so a
	// second marker makes the position unknown rather than whichever came
	// last. Taking the last one read the cursor as 3 on a pane whose selection
	// was on 1, and two Up presses from there answer a question with whatever
	// they land on. See Choose: guessing here would pick a choice nobody made.
	markers := 0
	for _, match := range matches {
		if match[1] != "" {
			markers++
			if n, err := strconv.Atoi(match[2]); err == nil {
				dialog.Cursor = n
			}
		}
		option := strings.TrimSpace(match[3])
		if box := askCheckbox.FindStringSubmatch(option); box != nil {
			if strings.TrimSpace(box[1]) != "" {
				dialog.Ticked = append(dialog.Ticked, len(dialog.Options)+1)
			}
		}
		if stripped := askCheckbox.ReplaceAllString(option, ""); stripped != option {
			dialog.MultiSelect = true
			option = strings.TrimSpace(stripped)
		}
		if unticked := askPicked.ReplaceAllString(option, ""); unticked != option {
			dialog.Picked = len(dialog.Options) + 1
			option = unticked
		}
		// Read under a permission legend too: a narrow multi-select's free-text
		// and Submit rows say "Enter to confirm", and askConfirm below settles
		// the kind once the boxes have been seen.
		if (kind == KindAsk || kind == KindApproval) && freeTextRows[normalise(option)] {
			dialog.FreeText = len(dialog.Options) + 1
		}
		dialog.Options = append(dialog.Options, option)
	}
	if markers > 1 {
		dialog.Cursor = 0
	}
	legendText := pane[legend[0]:legend[1]]
	if kind == KindApproval && dialog.MultiSelect && askConfirm.MatchString(legendText) {
		// A multi-select's own free-text or Submit row, not a permission
		// prompt: no permission prompt draws checkboxes.
		dialog.Kind, kind = KindAsk, KindAsk
	}
	if kind != KindAsk {
		dialog.FreeText = 0
	}
	if kind == KindAsk && dialog.FreeText == 0 && dialog.Cursor == len(dialog.Options) &&
		strings.Contains(legendText, askEditsText) {
		// Words typed into the free-text row stand in place of its label.
		dialog.FreeText = dialog.Cursor
	}
	if dialog.MultiSelect {
		if row := askSubmitRow.FindStringSubmatch(head[first[0]:]); row != nil {
			dialog.SubmitRow, dialog.OnSubmit = true, row[1] != ""
		}
		if dialog.SubmitRow && dialog.FreeText == 0 && kind == KindAsk {
			// Words typed into the free-text row replace its label, and the
			// row stays the last numbered one, right above Submit.
			dialog.FreeText = len(dialog.Options)
		}
	}
	if kind == KindAsk && onSubmitPage(head, dialog.Options) {
		// The Submit tab's page answers no question; ParseReview reads it.
		return Dialog{}, false
	}
	dialog.Steps, dialog.Answered = countSteps(head)
	dialog.Prompt = dialogPrompt(head, first, margin)
	return dialog, true
}

// onSubmitPage reports whether options are the two a Claude Code 2.1.339
// Submit tab draws, under its tab row.
func onSubmitPage(head string, options []string) bool {
	if len(options) != 2 || normalise(options[0]) != "submit answers" {
		return false
	}
	_, ok := parseSubmitPage(strings.Split(head, "\n"))
	return ok
}

// dialogOptions is the numbered rows the dialog itself draws above its
// legend, and where the first of them starts.
//
// A numbered row is the dialog's only when it continues a run counted from
// "1." down to the legend. The pane above a dialog is the turn that asked it,
// and a child that lays its choices out as a numbered list before asking puts
// "1. Hold for staged UI until the rework ships" on the screen over the
// dialog's own "1. Hold for staged UI". Read as options, those shifted every
// index: the cursor is the digit on the marker row, the option is a position
// in the list, and "Do both" at position 9 was keyed as eight Downs from row
// 1 of a five-row dialog. A new "1." starts the run again, and a number out of
// sequence is a description's text, not a row.
func dialogOptions(head string) ([][]string, []int) {
	var (
		run   [][]string
		first []int
	)
	for _, at := range askOption.FindAllStringSubmatchIndex(head, -1) {
		match := make([]string, 4)
		for i := range match {
			if at[2*i] >= 0 {
				match[i] = head[at[2*i]:at[2*i+1]]
			}
		}
		n, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		if n == 1 {
			run, first = run[:0], at[:2]
		}
		if n == len(run)+1 {
			run = append(run, match)
		}
	}
	return run, first
}

// countSteps reads the stepper row: how many questions this dialog is asking
// and how many are already ticked. Zeroes for a pane with no stepper row.
func countSteps(head string) (steps, answered int) {
	row := askStepper.FindStringSubmatch(head)
	if row == nil {
		if tabs, ok := parseTabRow(head); ok {
			for _, step := range tabs.Steps {
				if step.Answered {
					answered++
				}
			}
			return len(tabs.Steps), answered
		}
		return 0, 0
	}
	// Every box is a question; a ticked one has been answered. Submit is the
	// tick at the end of the row and is not a question, which is why the
	// boxes are counted rather than the segments.
	steps = strings.Count(row[1], "\u2610") + strings.Count(row[1], "\u2612")
	answered = strings.Count(row[1], "\u2612")
	return steps, answered
}

// dialogPrompt is the prose above the first option, which is the question
// itself. Bounded to the last few lines: the pane above it is the turn that
// led here, and the manager already has that as last_turn.
//
// A row that runs to the pane's margin and stops mid-word is one the
// terminal folded, and the row under it is the rest of that word: the two
// are joined with nothing between them, so the card does not read "th e PR".
// margin is the pane's width, or 0 when it is not known.
func dialogPrompt(head string, first []int, margin int) string {
	if first == nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(head[:first[0]], " \t\n"), "\n")
	// Claude Code 2.1.339's tab row, or the "Ask · Header" title a single
	// question draws in its place, is the top edge too.
	if _, to, ok := tabRowLines(lines); ok {
		lines = lines[to:]
	} else {
		for i := len(lines) - 1; i > 0; i-- {
			if isRule(lines[i-1]) && askTitle.MatchString(lines[i]) {
				lines = lines[i+1:]
				break
			}
		}
	}
	const keep = 6
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	kept := make([]string, 0, len(lines))
	folded := false
	for _, line := range lines {
		raw := line
		// A several-question dialog draws a bar down the left of the first
		// question's text; it is chrome, like the checkbox on a choice.
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "\u2502"))
		// The rule a dialog draws across the pane, and its row of tabs -- a
		// one-question dialog draws a single "☐ Header" -- are its top edge:
		// what is above them is the conversation, not the question.
		if askStepper.MatchString(line) || strings.HasPrefix(line, "\u2610 ") ||
			(line != "" && strings.Trim(line, "\u2500") == "") {
			kept, folded = kept[:0], false
			continue
		}
		if line != "" {
			if folded && len(kept) > 0 && startsWord(line) {
				kept[len(kept)-1] += line
			} else {
				kept = append(kept, line)
			}
		}
		folded = line != "" && foldedRow(raw, margin)
	}
	return strings.Join(kept, "\n")
}

// Question renders the dialog as the manager is asked about it: the question
// and the choices, in the words the worker put on the screen.
//
// It says how many questions are standing, because one call can ask several
// and answering the one on the screen only advances to the next. A manager
// told "the worker is holding a question" answers it and reports the ask
// dealt with; the worker is still waiting, on question two.
func (d Dialog) Question() string {
	var out strings.Builder
	if d.Prompt != "" {
		out.WriteString(d.Prompt)
		out.WriteString("\n")
	}
	switch {
	case d.MultiSelect:
		out.WriteString("\nIt is a multi-select dialog: the choices are checkboxes, and it is " +
			"answered by ticking any number of them and submitting, not by picking one. " +
			"The options are:\n")
	default:
		out.WriteString("\nIt is a multiple-choice dialog. The options are:\n")
	}
	for i, option := range d.Options {
		fmt.Fprintf(&out, "%d. %s\n", i+1, option)
	}
	if standing := d.Standing(); standing > 1 {
		fmt.Fprintf(&out, "\nThis is question %d of %d in one dialog: %d are still unanswered, and "+
			"answering this one moves to the next rather than ending the wait.\n",
			d.Answered+1, d.Steps, standing)
	}
	out.WriteString("\nAnswer with the text of the option to pick, or with your own words to type " +
		"an answer instead.")
	return out.String()
}

// harnessEscapes are the rows the harness appends to a dialog of its own
// accord: the free-text answer and the one that drops out of the dialog into
// the conversation. They are not the worker's choices, and relayed to the
// operator they are two rows that mean nothing -- AskUserQuestion already
// carries its own escape to typed words.
//
// Matched by their text, like the legend and the options above them: this
// package reads panes, and the strings are as much the harness's contract as
// the legend is.
var harnessEscapes = map[string]bool{
	"type something":      true,
	"type something.":     true,
	"type something else": true,
	"chat about this":     true,
}

// freeTextRows are the spellings of the row that takes typed words: with the
// full stop on a pick-one question, without it on a multi-select, and
// "Type something else" on both from Claude Code 2.1.339.
var freeTextRows = map[string]bool{
	"type something":      true,
	"type something.":     true,
	"type something else": true,
}

// askTitle is the line Claude Code 2.1.339 draws under the rule above a
// single question: "Ask · Tooling", the title and the question's header.
var askTitle = regexp.MustCompile(`^[ \x{A0}]*\S+ \x{B7} \S.*$`)

// unwrapLegend joins a dialog legend the pane wrapped back onto one line.
//
// A legend is one line only on a pane wide enough for it. At 50 columns
// Claude Code 2.1.283 draws "Enter to select · Tab/Arrow keys to navigate ·
// Esc" and puts "to cancel" on the next line, and on the free-text row it
// wraps at 80. The legend regexes anchor both ends of one line, so a wrapped
// legend read as no dialog at all -- which is how a child on an ordinary
// four-question AskUserQuestion was refused as "no numbered options under a
// legend it knows". A line is joined to the one or two after it only when the
// join is a legend, so prose that happens to begin "Enter to" is left alone.
func unwrapLegend(pane string) string {
	lines := strings.Split(pane, "\n")
	changed := false
	for i := 0; i < len(lines); i++ {
		head := strings.TrimSpace(lines[i])
		if !legendHead(head) {
			continue
		}
		if isLegend(head) {
			continue
		}
		joined := head
		for extra := 1; extra <= 2 && i+extra < len(lines); extra++ {
			next := strings.TrimSpace(lines[i+extra])
			if next == "" {
				break
			}
			joined += " " + next
			if isLegend(joined) {
				lines[i] = joined
				lines = append(lines[:i+1], lines[i+1+extra:]...)
				changed = true
				break
			}
		}
	}
	if !changed {
		return pane
	}
	return strings.Join(lines, "\n")
}

// legendHead reports whether a line opens a legend this package reads, so it
// is worth joining to the lines a narrow pane wrapped it onto.
func legendHead(line string) bool {
	for _, prefix := range []string{"enter to ", "\u2191/\u2193 to navigate", "space to toggle"} {
		if strings.HasPrefix(strings.ToLower(line), prefix) {
			return true
		}
	}
	return strings.HasPrefix(strings.ToLower(line), "press enter to")
}

// isLegend reports whether one line, on its own, is a closing legend of any
// dialog this package reads.
func isLegend(line string) bool {
	for _, legend := range []*regexp.Regexp{askLegend, codexAskLegend, codexTrustLegend, approvalLegend} {
		if legend.MatchString(line) {
			return true
		}
	}
	return false
}

// Choices is the worker's own choices, which are the only answers that answer
// the dialog, with the rows the harness appends of its own accord left out, and
// at most max of them. Nil for a dialog whose rows are all the harness's own.
func (d Dialog) Choices(max int) []string {
	var options []string
	for _, option := range d.Options {
		if harnessEscapes[normalise(option)] {
			continue
		}
		if len(options) == max {
			break
		}
		options = append(options, option)
	}
	return options
}

// Choose finds the option an answer names, 1-based, or 0 for an answer that
// is none of them and should be typed.
//
// Exact first, then prefix, then containment, and each only when exactly one
// option matches -- a manager that answered "Keep the vendor solver" picks
// that option, and one that answered with a sentence of its own gets typed
// rather than mapped onto whichever option shares the most words with it.
// Guessing here would pick a choice nobody made.
func (d Dialog) Choose(answer string) int {
	answer = normalise(answer)
	if answer == "" {
		return 0
	}
	for _, match := range []func(option string) bool{
		func(option string) bool { return option == answer },
		func(option string) bool { return strings.HasPrefix(option, answer) },
		func(option string) bool { return strings.Contains(answer, option) },
	} {
		found, count := 0, 0
		for i, option := range d.Options {
			if match(normalise(option)) {
				found, count = i+1, count+1
			}
		}
		if count == 1 {
			return found
		}
	}
	return 0
}

// ChooseLabel finds the option an answer names by its label alone, 1-based,
// or 0: the label itself, else the start of exactly one label, compared
// without spaces or case. Unlike Choose it never finds an option inside a
// longer answer, which is the reading wanted where an answer is a set of
// labels or a decision about permission rather than words that may be typed.
func (d Dialog) ChooseLabel(answer string) int {
	return chooseLabel(d.Options, answer)
}

func chooseLabel(labels []string, answer string) int {
	want := Compact(answer)
	if want == "" {
		return 0
	}
	for _, match := range []func(label string) bool{
		func(label string) bool { return label == want },
		func(label string) bool { return strings.HasPrefix(label, want) },
	} {
		found, count := 0, 0
		for i, label := range labels {
			if match(Compact(label)) {
				found, count = i+1, count+1
			}
		}
		if count == 1 {
			return found
		}
		if count > 1 {
			return 0
		}
	}
	return 0
}

func normalise(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// ErrNotKeyAnswerable is a dialog no keystroke this knows how to send will
// answer. The caller escalates rather than pretending it was answered.
var ErrNotKeyAnswerable = errors.New("dialog: this dialog cannot be answered by a keystroke")

// ErrNoDialog is a pane holding no dialog this can read: somebody answered it
// first, or the session is resting at its own input line.
var ErrNoDialog = errors.New("dialog: the pane is not holding a dialog")

// SelectKeys is the keys that move the cursor from at to want and choose it.
// An unknown cursor position returns nothing, because moving blind would
// answer a question with whatever it landed on.
func SelectKeys(at, want int) []string {
	if at <= 0 || want <= 0 {
		return nil
	}
	key, steps := "Down", want-at
	if steps < 0 {
		key, steps = "Up", -steps
	}
	keys := make([]string, 0, steps+1)
	for range steps {
		keys = append(keys, key)
	}
	return append(keys, "Enter")
}

// AnswerKeys is the keystrokes that put answer into dialog: the arrows and
// Enter that land on the option it names, or none for an answer that is
// nobody's option and has to be typed instead.
//
// It is the one reading of what a keystroke can answer, so every caller
// answering a dialog comes to the same conclusion about the same screen.
// ErrNotKeyAnswerable is a dialog none of them may touch, and Refusal is which of the four it is
// and why -- the sentinel says stop, and the phrase is what the caller tells
// whoever has to do something about it.
//
// One call answers one question, and a dialog asking several is answered by
// calling again rather than by taking a list. Two things settle it. The next
// question is not on the pane until this answer lands, so a second answer
// would be keyed against a screen this call has never read -- and the arrows
// it sends are counted from a cursor position, which is exactly the thing a
// stale reading gets wrong. And the steps of one dialog are not alike: a
// multi-select step is refused here whatever the steps around it are, so a
// batch would answer questions one and three, refuse two, and leave the dialog
// half-filled with no way to say which half. Standing, reported back as
// standing_questions, is how the caller knows to call again; the second call
// re-reads the pane, which is the correct-by-construction version of the same
// thing.
func AnswerKeys(dialog Dialog, answer string) ([]string, error) {
	if dialog.Refusal() != "" {
		return nil, ErrNotKeyAnswerable
	}
	return SelectKeys(dialog.Cursor, dialog.Choose(answer)), nil
}

// foldedRowMin is the narrowest pane the fold rule trusts: below it, a row
// that fills the width is as likely to be a short line as a folded one.
const foldedRowMin = 20

// widestRow is the display width of the widest row in text.
func widestRow(text string) int {
	widest := 0
	for _, row := range strings.Split(text, "\n") {
		widest = max(widest, ansi.StringWidth(row))
	}
	return widest
}

// foldedRow reports whether row runs to the margin and ends inside a word,
// which is how a row the terminal folded looks.
func foldedRow(row string, margin int) bool {
	if margin < foldedRowMin || ansi.StringWidth(row) < margin {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(row)
	return isWordRune(last)
}

// startsWord reports whether row starts with a letter or digit, so it can be
// the rest of a word folded off the row above.
func startsWord(row string) bool {
	first, _ := utf8.DecodeRuneInString(row)
	return isWordRune(first)
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
