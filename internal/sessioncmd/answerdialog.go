package sessioncmd

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// Answering a several-question dialog.
//
// Claude Code asks several questions in one AskUserQuestion call as tabs, one
// question on the screen at a time (dialog.Stepper has the layout). A parent
// that had settled all four had to answer one, wait for the pane to move on,
// read it again and answer the next -- and nothing could answer the Submit
// page at the end, so the child went on waiting after its last question was
// answered. This fills them in one call: visit each question's tab, check the
// question on the screen is the one meant, pick or type the answer, check the
// tab ticked, and at the end check the review page holds what was sent and
// press Submit.
//
// Every keystroke is followed by a fresh capture before the next one. The
// arrows are counted from a cursor position, and a position read before the
// pane moved is exactly the stale reading that answers with the wrong choice.

// QuestionAnswer is one answer in a call answering several questions.
type QuestionAnswer struct {
	Question string `json:"question" jsonschema:"1-based index, header or text; empty for the one on screen"`
	Answer   string `json:"answer,omitempty" jsonschema:"option text or your own words; or ticks"`
	// Ticks answers a multi-select: the boxes to leave ticked, every other
	// box unticked.
	Ticks []string `json:"ticks,omitempty" jsonschema:"multi-select: labels to leave ticked"`
	// typed puts Answer in the free-text row even when it reads as one of the
	// options: the board's own snippets, whose words are never a pick.
	typed bool
}

// reply is the answer as one string: the words, or a multi-select's ticks
// joined the way Claude Code records them.
func (a QuestionAnswer) reply() string {
	if len(a.Ticks) > 0 {
		return strings.Join(a.Ticks, ", ")
	}
	return strings.TrimSpace(a.Answer)
}

// FilledAnswer is what one answer did.
type FilledAnswer struct {
	Index    int    `json:"index" jsonschema:"1-based question answered"`
	Header   string `json:"header,omitempty" jsonschema:"that question's header"`
	Answer   string `json:"answer" jsonschema:"the answer given"`
	Selected string `json:"selected,omitempty" jsonschema:"option it picked; empty when the answer was typed"`
	// question is the question's text as its tab drew it, which is what the
	// readback finds the answer under.
	question string
}

// want is the text the child should show for this answer: the option's
// label, or the words typed.
func (f FilledAnswer) want() string {
	if f.Selected != "" {
		return f.Selected
	}
	return f.Answer
}

// dialogPane is the three things answering needs from a pane, so the
// sequence can be driven against a real tmux pane or a model of one.
type dialogPane interface {
	// Capture is the pane with its escapes, which carry the active tab.
	Capture() (string, error)
	Keys(keys ...string) error
	// Type pastes words and presses Enter.
	Type(text string) error
}

type tmuxPane struct {
	driver *tmux.Driver
	id     string
	// record is the child's own record of the answers its pending call
	// returned, or nil where there is no call to read one for.
	record func() (map[string]string, bool)
}

// recordedPane is a pane whose child keeps a record of the answers its
// dialog returned, read from its transcript.
type recordedPane interface {
	Recorded() (map[string]string, bool)
}

func (p tmuxPane) Recorded() (map[string]string, bool) {
	if p.record == nil {
		return nil, false
	}
	return p.record()
}

func (p tmuxPane) Capture() (string, error)  { return p.driver.CapturePane(p.id) }
func (p tmuxPane) Keys(keys ...string) error { return p.driver.SendKeys(p.id, keys...) }
func (p tmuxPane) Type(text string) error    { return p.driver.SendText(p.id, text) }

// How long a pane is given to redraw after a keystroke, and how often it is
// looked at meanwhile. A test's model redraws at once.
var (
	settleTimeout = 3 * time.Second
	settlePoll    = 40 * time.Millisecond
)

// errDialogMoved is a pane that stopped showing what the sequence expected:
// somebody else answered, typed or cancelled while it ran.
var errDialogMoved = errors.New("the dialog changed under the answer")

// answerAll answers several questions of the dialog targetID is holding, and
// submits it when every question then has an answer and submit is set.
// relay keys the answers as the caller's user's own: see relay.go.
func (s *Sessions) answerAll(sessionID, targetID string, answers []QuestionAnswer, submit, relay bool) (AnsweredQuestion, error) {
	if len(answers) == 0 {
		return AnsweredQuestion{}, errors.New("answers is empty; give one entry per question to answer")
	}
	for _, answer := range answers {
		switch {
		case len(answer.Ticks) > 0 && strings.TrimSpace(answer.Answer) != "":
			return AnsweredQuestion{}, fmt.Errorf("question %q has both an answer and ticks; give ticks for a multi-select and an answer otherwise", answer.Question)
		case len(answer.Ticks) == 0 && strings.TrimSpace(answer.Answer) == "":
			return AnsweredQuestion{}, fmt.Errorf("the answer for question %q is empty", answer.Question)
		}
	}
	runtime, err := s.open()
	if err != nil {
		return AnsweredQuestion{}, err
	}
	defer runtime.store.Close()
	caller, err := runtime.caller(sessionID)
	if err != nil {
		return AnsweredQuestion{}, err
	}
	target, err := runtime.child(caller, targetID)
	if err != nil {
		return AnsweredQuestion{}, err
	}
	guard := s.guard(runtime.store, caller, target, relay)
	pane := tmuxPane{runtime.driver, target.ID, guard.recorder()}
	raw, err := pane.Capture()
	if err != nil {
		return AnsweredQuestion{}, err
	}
	if driver, ok := answerDriverFor(target.Tool); ok {
		answered, err := driver.answer(runtime, s, target, raw, answers, submit, guard, "parent", caller.ID)
		if !errors.Is(err, errAskShaped) {
			return answered, err
		}
	}
	questions := dialog.Questions(raw, s.asked(target))
	if len(questions) == 0 {
		// The single-answer path has the words for every shape that is not a
		// question dialog; one answer there gets the same refusal.
		return runtime.answer(target, answers[0].reply(), "parent", caller.ID, guard)
	}
	// A review page whose tab row still shows and that lacks an answer goes
	// to fillDialog below, which navigates to the missing question's tab.
	_, tabbed := dialog.ParseStepper(raw)
	if review, onReview := dialog.OnReview(raw); onReview && (!tabbed || review.Done(questions)) {
		// Every question is behind the dialog: its answers were keyed, and
		// relayed, by an earlier call. What is left is Submit, and nothing new
		// of the user's is keyed, so no new answer of theirs is wanted.
		answered, err := answersOnReview(pane, questions, answers, review, submit)
		answered.SessionID, answered.Name = target.ID, target.Name
		if err != nil {
			return answered, fmt.Errorf("session %s: %w", target.ID, err)
		}
		logging.Info("parent submitted a child's review page",
			"parent", caller.ID, "session", target.ID, "submitted", answered.Submitted)
		return answered, nil
	}
	answers = onScreen(questions, answers)
	planned := make([]plannedAnswer, 0, len(answers))
	for _, answer := range answers {
		index, err := dialog.Resolve(questions, answer.Question)
		if err != nil {
			return AnsweredQuestion{}, err
		}
		reply := answer.reply()
		if len(answer.Ticks) > 0 {
			reply = strings.Join(inOptionOrder(questions[index], answer.Ticks), ", ")
		}
		planned = append(planned, plannedAnswer{index, reply})
	}
	if err := guard.admit(planned, questions); err != nil {
		return AnsweredQuestion{}, fmt.Errorf("session %s: %w", target.ID, err)
	}
	answered, err := fillGuarded(pane, questions, answers, submit, guard)
	answered.SessionID, answered.Name = target.ID, target.Name
	if err != nil {
		return answered, err
	}
	logging.Info("parent answered a child's dialog",
		"parent", caller.ID, "session", target.ID, "answers", len(answered.Answers), "submitted", answered.Submitted)
	return answered, nil
}

func (s *Sessions) asked(target store.Session) []convo.AskQuestion {
	if target.Tool == "" {
		return nil
	}
	return asks.PendingQuestions(s.askTarget(target))
}

func (s *Sessions) askTarget(sess store.Session) asks.Target {
	tool := sess.Tool
	if _, ok := asks.For(tool); !ok {
		tool = "claude"
	}
	return asks.Target{Tool: tool, AgentSessionID: sess.AgentSessionID, Cwd: sess.Cwd, ClaudeHome: s.claudeHome, PendingAskFile: hooks.NewManager(s.configDir).PendingAskFile(sess.ID)}
}

// onScreen names the question on the screen in every answer that names no
// question.
func onScreen(questions []dialog.Question, answers []QuestionAnswer) []QuestionAnswer {
	on := slices.IndexFunc(questions, func(q dialog.Question) bool { return q.OnScreen })
	out := slices.Clone(answers)
	for i := range out {
		if strings.TrimSpace(out[i].Question) == "" && on >= 0 {
			out[i].Question = strconv.Itoa(on + 1)
		}
	}
	return out
}

// inOptionOrder is ticks as the option labels they name, in the question's
// own order, which is how Claude Code lists a multi-select's answer. A tick
// naming no option is kept as given, at the end, for the screen to refuse.
func inOptionOrder(question dialog.Question, ticks []string) []string {
	labels := make([]string, len(question.Options))
	for i, option := range question.Options {
		labels[i] = option.Label
	}
	picked := map[int]bool{}
	var unknown []string
	for _, tick := range ticks {
		if n := (dialog.Dialog{Options: labels}).ChooseLabel(tick); n > 0 {
			picked[n] = true
		} else {
			unknown = append(unknown, tick)
		}
	}
	var out []string
	for i, label := range labels {
		if picked[i+1] {
			out = append(out, label)
		}
	}
	return append(out, unknown...)
}

// planned is one answer resolved to the question it answers.
type planned struct {
	index  int
	answer string
	ticks  []string
	typed  bool
}

// fillGuarded is fillDialog behind guard, whose rows admit has written: one
// second look at a handoff that failed, then the rows settled.
func fillGuarded(pane dialogPane, questions []dialog.Question, answers []QuestionAnswer, submit bool, guard *answerGuard) (AnsweredQuestion, error) {
	pane = guard.watch(pane)
	answered, err := fillDialog(pane, questions, answers, submit)
	err = guard.settle(pane, &answered, err, func() (AnsweredQuestion, error) { return fillDialog(pane, questions, answers, submit) })
	guard.finish(err)
	return answered, err
}

// fillDialog is the sequence, over any pane. It validates every answer before
// the first keystroke, so a batch with one bad entry changes nothing.
func fillDialog(pane dialogPane, questions []dialog.Question, answers []QuestionAnswer, submit bool) (AnsweredQuestion, error) {
	result := AnsweredQuestion{Questions: questions}
	plan := make([]planned, 0, len(answers))
	seen := map[int]bool{}
	for _, answer := range answers {
		index, err := dialog.Resolve(questions, answer.Question)
		if err != nil {
			return result, err
		}
		if seen[index] {
			return result, fmt.Errorf("question %d is answered twice in answers", index+1)
		}
		seen[index] = true
		question := questions[index]
		switch {
		case question.MultiSelect && len(answer.Ticks) == 0:
			return result, fmt.Errorf("question %d (%s) is a multi-select -- Enter ticks a box rather than "+
				"answering -- so give it ticks: the labels of every option to leave ticked", index+1, question.Header)
		case !question.MultiSelect && len(answer.Ticks) > 0:
			return result, fmt.Errorf("question %d (%s) is not a multi-select; give it an answer, not ticks",
				index+1, question.Header)
		}
		plan = append(plan, planned{index, strings.TrimSpace(answer.Answer), answer.Ticks, answer.typed})
	}
	slices.SortFunc(plan, func(a, b planned) int { return a.index - b.index })

	raw, err := pane.Capture()
	if err != nil {
		return result, err
	}
	initial, tabbed := dialog.ParseStepper(raw)
	for _, step := range plan {
		if tabbed {
			if raw, err = navigateTo(pane, step.index); err != nil {
				return finish(pane, result, err)
			}
		}
		before := len(dialog.ParseAnswered(ansi.Strip(raw)))
		var filled FilledAnswer
		if len(step.ticks) > 0 {
			filled, err = tickOnScreen(pane, raw, questions[step.index], step.ticks)
		} else {
			filled, err = answerOnScreen(pane, raw, questions[step.index], step.answer, tabbed, step.typed)
		}
		if err != nil {
			if errors.Is(err, errUnkeyedHere) && len(result.Answers) == 0 {
				err = fmt.Errorf("%w: %w", errNothingKeyed, err)
			}
			return finish(pane, result, err)
		}
		if !tabbed {
			if err := confirmEcho(pane, before, []FilledAnswer{filled}, questions); err != nil {
				return finish(pane, result, err)
			}
			result.Answers = append(result.Answers, filled)
			result.Verified = true
			return finish(pane, result, nil)
		}
		// Recorded only once its tab ticks, so a batch that stops here does not
		// report an answer the dialog never took. The last answer moves the
		// dialog to its review page, and a page taller than the pane scrolls
		// the tab row off: there the page listing this answer is the proof.
		if raw, err = waitFor(pane, func(raw string) bool {
			stepper, ok := dialog.ParseStepper(raw)
			if ok {
				return step.index < len(stepper.Steps) && stepper.Steps[step.index].Answered
			}
			review, onReview := dialog.OnReview(raw)
			_, listed := registered(review.Placed(dialog.QuestionWords(questions)).Answers, filled, questions)
			return onReview && listed
		}); err != nil {
			return finish(pane, result, fmt.Errorf("question %d was keyed but its tab never ticked: %w", step.index+1, err))
		}
		result.Answers = append(result.Answers, filled)
	}
	stepper, stillTabbed := dialog.ParseStepper(raw)
	if _, onReview := dialog.OnReview(raw); !stillTabbed && onReview {
		return fromReview(pane, result, initial, submit)
	}
	switch {
	case submit && stepper.AllAnswered():
		if err := submitDialog(pane, len(stepper.Steps), result.Answers, questions); err != nil {
			return finish(pane, result, err)
		}
		result.Submitted = true
	default:
		if _, err := checkReview(pane, len(stepper.Steps), result.Answers, questions); err != nil {
			return finish(pane, result, err)
		}
		// Back to the first question still standing, where the dialog would
		// have gone by itself had the review page not been looked at.
		if next := slices.IndexFunc(stepper.Steps, func(s dialog.Step) bool { return !s.Answered }); next >= 0 {
			if _, err := navigateTo(pane, next); err != nil {
				return finish(pane, result, err)
			}
		}
	}
	result.Verified = true
	return finish(pane, result, nil)
}

// fromReview ends a batch whose last answer left the dialog on a review page
// taller than the pane, its tab row scrolled off. Which questions have
// answers is what the tab row said before the first key plus what this batch
// keyed; with all of them answered and submit set, the page is checked and
// Submit pressed, and otherwise the page is checked and left standing.
func fromReview(pane dialogPane, result AnsweredQuestion, initial dialog.Stepper, submit bool) (AnsweredQuestion, error) {
	answered := make([]bool, len(result.Questions))
	for i, step := range initial.Steps {
		if i < len(answered) {
			answered[i] = step.Answered
		}
	}
	for _, filled := range result.Answers {
		answered[filled.Index-1] = true
	}
	all := !slices.Contains(answered, false)
	var err error
	if submit && all {
		if err = submitDialog(pane, len(result.Questions), result.Answers, result.Questions); err == nil {
			result.Submitted = true
		}
	} else {
		_, err = checkReview(pane, len(result.Questions), result.Answers, result.Questions)
	}
	if err != nil {
		return finish(pane, result, err)
	}
	result.Verified = true
	return finish(pane, result, nil)
}

// answersOnReview settles a call made while the dialog stands on its review
// page: typically the same answers sent again after a call whose last answer
// brought the page up but could not see it. An answer the page already lists
// is checked against it and not keyed again; "Submit answers" on its own just
// submits. An answer the page lists differently is refused with nothing
// keyed: the page holds no question to change. With submit set and every
// question answered, Submit is pressed and the answers read back.
func answersOnReview(pane dialogPane, questions []dialog.Question, answers []QuestionAnswer, review dialog.Review, submit bool) (AnsweredQuestion, error) {
	result := AnsweredQuestion{Questions: questions, Question: "Review your answers"}
	var filled []FilledAnswer
	if !(len(answers) == 1 && strings.TrimSpace(answers[0].Question) == "" && submitWord(answers[0].reply())) {
		for _, answer := range answers {
			index, err := dialog.Resolve(questions, answer.Question)
			if err != nil {
				return result, fmt.Errorf("the dialog is on its review page, past its questions: %w", err)
			}
			question := questions[index]
			want := answer.reply()
			if len(answer.Ticks) > 0 {
				want = strings.Join(inOptionOrder(question, answer.Ticks), ", ")
			}
			entry := FilledAnswer{Index: index + 1, Header: question.Header, Answer: want, question: question.Question}
			got, found := registered(review.Placed(dialog.QuestionWords(questions)).Answers, entry, questions)
			switch {
			case !found && review.Clipped && question.Answered:
				// Scrolled off above the part of the page still showing.
				continue
			case !found:
				return result, fmt.Errorf("the dialog is on its review page and lists no answer for question %d, "+
					"so nothing was keyed; read_session shows the page", index+1)
			case !dialog.SameText(got, want):
				return result, fmt.Errorf("the dialog is on its review page with question %d answered %q, not %q, "+
					"so nothing was keyed or submitted", index+1, dialog.Readable(got), want)
			}
			filled = append(filled, entry)
		}
	}
	result.Answers = filled
	if !submit {
		result.Verified = true
		return finish(pane, result, nil)
	}
	if !review.Done(questions) {
		return finish(pane, result, errors.New("the review page shows a question with no answer yet, so it was not "+
			"submitted; read_session shows which"))
	}
	if err := submitDialog(pane, len(questions), filled, questions); err != nil {
		return finish(pane, result, err)
	}
	result.Submitted, result.Verified = true, true
	result.Answer, result.Selected = "Submit answers", "Submit answers"
	return finish(pane, result, nil)
}

// submitWord is an answer naming the review page's Submit choice.
func submitWord(reply string) bool {
	switch strings.ToLower(strings.Join(strings.Fields(reply), " ")) {
	case "submit", "submit answers":
		return true
	}
	return false
}

// finish fills in what the dialog looks like now, so a caller whose batch
// stopped part way can see which answers landed.
func finish(pane dialogPane, result AnsweredQuestion, err error) (AnsweredQuestion, error) {
	if len(result.Answers) > 0 {
		last := result.Answers[len(result.Answers)-1]
		result.Answer, result.Selected = last.Answer, last.Selected
		result.Question = result.Questions[last.Index-1].Question
	}
	if raw, captureErr := pane.Capture(); captureErr == nil {
		if stepper, ok := dialog.ParseStepper(raw); ok && !result.Submitted {
			result.Standing = stepper.Unanswered()
			for i := range result.Questions {
				if i < len(stepper.Steps) {
					result.Questions[i].Answered = stepper.Steps[i].Answered
				}
			}
		}
	}
	for _, filled := range result.Answers {
		result.Questions[filled.Index-1].Answered = true
		result.Questions[filled.Index-1].Answer = filled.Answer
	}
	return result, err
}

// navigateTo moves the dialog to the tab at index, one arrow at a time, and
// returns the capture showing it. Right and Left move between tabs without
// touching an answer (measured on 2.1.283). They do nothing while the cursor
// is on a free-text row holding words, and that is reported rather than
// pressed through: somebody is typing an answer there.
func navigateTo(pane dialogPane, index int) (string, error) {
	for range 16 {
		raw, err := pane.Capture()
		if err != nil {
			return "", err
		}
		stepper, ok := dialog.ParseStepper(raw)
		if !ok {
			return "", fmt.Errorf("%w: its row of question tabs is gone -- it was answered or cancelled", errDialogMoved)
		}
		if stepper.Active < 0 {
			return "", errors.New("cannot tell which question the dialog is showing: the pane was captured without its colours")
		}
		if stepper.Active == index {
			return raw, nil
		}
		key := "Right"
		if index < stepper.Active {
			key = "Left"
		}
		from := stepper.Active
		if err := pane.Keys(key); err != nil {
			return "", err
		}
		if _, err := waitFor(pane, func(raw string) bool {
			moved, ok := dialog.ParseStepper(raw)
			return !ok || moved.Active != from
		}); err != nil {
			return "", fmt.Errorf("the dialog did not move off question %d; its free-text row may hold words "+
				"somebody is typing, so it was left alone", from+1)
		}
	}
	return "", fmt.Errorf("could not reach question %d", index+1)
}

// answerOnScreen keys one answer into the question the pane is showing. typed
// skips reading answer as an option and types it into the free-text row.
func answerOnScreen(pane dialogPane, raw string, question dialog.Question, answer string, tabbed, typed bool) (FilledAnswer, error) {
	filled := FilledAnswer{Index: question.Index, Header: question.Header, Answer: answer, question: question.Question}
	held, ok := dialog.Inspect(ansi.Strip(raw))
	if !ok {
		return filled, fmt.Errorf("%w: question %d is not on the screen", unkeyed(errDialogMoved), question.Index)
	}
	if held.Prompt != "" {
		filled.question = strings.Join(strings.Fields(held.Prompt), " ")
	}
	if question.Question != "" && tabbed {
		if !tabShows(held.Prompt, question.Question) {
			return filled, fmt.Errorf("%w: the tab for question %d shows %q, not %q",
				unkeyed(errDialogMoved), question.Index, held.Prompt, question.Question)
		}
		filled.question = question.Question
	}
	if refusal := held.Refusal(); refusal != "" {
		return filled, fmt.Errorf("question %d is %s", question.Index, refusal)
	}
	if typed {
		return filled, typeAnswer(pane, held, answer, question.Index)
	}
	chosen := held.Choose(answer)
	if chosen > 0 && harnessEscape(held.Options[chosen-1]) {
		if strings.EqualFold(strings.TrimSpace(held.Options[chosen-1]), "chat about this") {
			return filled, fmt.Errorf("question %d: %q would leave the dialog for the conversation rather "+
				"than answer it; to talk it over, send the words as the answer and they are typed into "+
				"the question's free-text row", question.Index, held.Options[chosen-1])
		}
		chosen = 0
	}
	if chosen > 0 {
		filled.Selected = held.Options[chosen-1]
		keys := dialog.SelectKeys(held.Cursor, chosen)
		if keys == nil {
			return filled, fmt.Errorf("question %d is %s", question.Index, held.Refusal())
		}
		return filled, pane.Keys(keys...)
	}
	return filled, typeAnswer(pane, held, answer, question.Index)
}

// typeAnswer puts words into the dialog's free-text row and submits them.
// Words pasted with the cursor anywhere else are dropped by the dialog, and
// the Enter after them picks whichever option the cursor was on -- so the
// cursor is moved first and seen to arrive.
func typeAnswer(pane dialogPane, held dialog.Dialog, answer string, index int) error {
	if held.FreeText == 0 {
		return fmt.Errorf("question %d has no free-text row to type %q into; answer with one of its options", index, answer)
	}
	if held.Cursor == 0 {
		return fmt.Errorf("question %d is %s", index, held.Refusal())
	}
	if held.Cursor != held.FreeText {
		keys := dialog.SelectKeys(held.Cursor, held.FreeText)
		if err := pane.Keys(keys[:len(keys)-1]...); err != nil {
			return err
		}
		if _, err := waitFor(pane, func(raw string) bool {
			moved, ok := dialog.Inspect(ansi.Strip(raw))
			return ok && moved.Cursor == held.FreeText
		}); err != nil {
			return fmt.Errorf("%w: the cursor never reached question %d's free-text row", errDialogMoved, index)
		}
	}
	return pane.Type(answer)
}

func harnessEscape(option string) bool {
	switch strings.ToLower(strings.TrimSpace(option)) {
	case "type something", "type something.", "type something else", "chat about this":
		return true
	}
	return false
}

// How long a child is given to print its record of an answer once the dialog
// has taken it.
var readbackTimeout = 10 * time.Second

// checkReview goes to the Submit tab and checks its review page shows every
// answer in filled under its own question, word for word. This is the
// readback for a several-question dialog: what the page lists is what Submit
// sends.
func checkReview(pane dialogPane, submitTab int, filled []FilledAnswer, questions []dialog.Question) (dialog.Review, error) {
	raw, err := pane.Capture()
	if err != nil {
		return dialog.Review{}, err
	}
	// Already on a review page whose tab row scrolled off: there is no row to
	// navigate by, and no need to.
	_, tabbed := dialog.ParseStepper(raw)
	if _, onReview := dialog.OnReview(raw); tabbed || !onReview {
		if raw, err = navigateTo(pane, submitTab); err != nil {
			return dialog.Review{}, err
		}
	}
	review, ok := dialog.ParseReview(ansi.Strip(raw))
	if !ok {
		return review, fmt.Errorf("%w: the Submit tab is not showing its review page, so the answers "+
			"could not be read back", errDialogMoved)
	}
	review = review.Placed(dialog.QuestionWords(questions))
	for i, answer := range filled {
		got, found := registered(review.Answers, answer, questions)
		if !found && review.Clipped && i < len(filled)-1 {
			// Scrolled off the top of a page taller than the pane. Its tab
			// ticked before the next question was keyed, which is the proof
			// it took; the last answer, the one that brought this page up,
			// is drawn at its foot and is always checked.
			continue
		}
		if !found {
			return review, notSubmitted(fmt.Errorf("question %d was answered %q, but the review page lists no answer "+
				"for it, so it cannot be confirmed and nothing was submitted", answer.Index, answer.want()))
		}
		if !dialog.SameText(got, answer.want()) {
			return review, notSubmitted(mismatch(answer, got, "nothing was submitted"))
		}
	}
	return review, nil
}

// submitDialog checks the review page, presses Submit, and reads the
// answers back once more out of what the child prints on taking them.
func submitDialog(pane dialogPane, submitTab int, filled []FilledAnswer, questions []dialog.Question) error {
	review, err := checkReview(pane, submitTab, filled, questions)
	if err != nil {
		return err
	}
	if !review.Complete {
		return notSubmitted(errors.New("the review page says not every question is answered, so it was not submitted"))
	}
	raw, err := pane.Capture()
	if err != nil {
		return err
	}
	before := len(dialog.ParseAnswered(ansi.Strip(raw)))
	keys := dialog.SelectKeys(review.Cursor, review.Submit)
	if keys == nil {
		return notSubmitted(errors.New("cannot locate the cursor on the review page, so it was not submitted"))
	}
	if err := pane.Keys(keys...); err != nil {
		return err
	}
	if _, err := waitFor(pane, func(raw string) bool {
		_, tabbed := dialog.ParseStepper(raw)
		_, onReview := dialog.OnReview(raw)
		return !tabbed && !onReview
	}); err != nil {
		return errors.New("Submit was pressed but the dialog is still standing")
	}
	return confirmEcho(pane, before, filled, questions)
}

// confirmEcho waits for the child's record of the answers it took and checks
// every answer in filled is in it as given.
//
// The record is read from the child's transcript where there is one: Claude
// Code writes the dialog's result there, keyed by each question's full text.
// The pane is the fallback, for a child with no transcript to read: the
// block Claude Code prints, more than the before the pane held. The pane
// alone failed live on Claude Code 2.1.286 -- a record taller than the
// screen is redrawn without its header, and none of it reaches scrollback --
// so an answer the child had taken was reported unconfirmed.
func confirmEcho(pane dialogPane, before int, filled []FilledAnswer, questions []dialog.Question) error {
	deadline := time.Now().Add(readbackTimeout)
	recorded, haveRecord := pane.(recordedPane)
	var blocks [][]dialog.ReviewAnswer
	for {
		if haveRecord {
			if answers, ok := recorded.Recorded(); ok {
				return checkRecorded(answers, filled, questions)
			}
		}
		raw, err := pane.Capture()
		if err != nil {
			return err
		}
		if blocks = dialog.ParseAnswered(ansi.Strip(raw)); len(blocks) > before {
			break
		}
		if time.Now().After(deadline) {
			if len(filled) == 0 {
				return nil
			}
			return fmt.Errorf("the child never printed which answer it took, so %s cannot be confirmed; "+
				"read_session shows where it stands", describe(filled))
		}
		time.Sleep(settlePoll)
	}
	last := blocks[len(blocks)-1]
	for _, answer := range filled {
		got, found := registered(last, answer, questions)
		if !found {
			return fmt.Errorf("the child's record of its answers does not list question %d, so %q cannot be "+
				"confirmed; read_session shows what it took", answer.Index, answer.want())
		}
		if !dialog.SameText(got, answer.want()) {
			return mismatch(answer, got, "the child has already taken it; send it a correction")
		}
	}
	return nil
}

// checkRecorded checks filled against the answers the child's transcript
// records, keyed by question text.
func checkRecorded(answers map[string]string, filled []FilledAnswer, questions []dialog.Question) error {
	listed := make([]dialog.ReviewAnswer, 0, len(answers))
	for question, answer := range answers {
		listed = append(listed, dialog.ReviewAnswer{Question: question, Answer: answer})
	}
	for _, answer := range filled {
		got, found := registered(listed, answer, questions)
		if !found && len(listed) == 1 && len(filled) == 1 {
			got, found = listed[0].Answer, true
		}
		if !found {
			return fmt.Errorf("the child's transcript records no answer to question %d, so %q cannot be "+
				"confirmed; read_session shows what it took", answer.Index, answer.want())
		}
		if !dialog.SameText(got, answer.want()) {
			return mismatch(answer, got, "the child has already taken it; send it a correction")
		}
	}
	return nil
}

// registered finds the answer listed for filled's question among the
// dialog's questions: by its place among those sharing its header when the
// list names questions by header, so repeated headers each read their own
// row. questions may be nil for a one-question dialog.
func registered(listed []dialog.ReviewAnswer, filled FilledAnswer, questions []dialog.Question) (string, bool) {
	index := filled.Index - 1
	if index < 0 || index >= len(questions) {
		questions, index = []dialog.Question{{Index: 1, Header: filled.Header, Question: filled.question}}, 0
	}
	if entry, ok := dialog.AnswerFor(listed, questions, index, filled.question); ok {
		return entry.Answer, true
	}
	if filled.question == "" && len(listed) == 1 {
		return listed[0].Answer, true
	}
	return "", false
}

func mismatch(answer FilledAnswer, got, then string) error {
	return fmt.Errorf("%w: question %d was answered %q, but the child registered %q; %s",
		errWrongAnswer, answer.Index, answer.want(), dialog.Readable(got), then)
}

// errWrongAnswer is a readback showing the child took something other than
// what was answered.
var errWrongAnswer = errors.New("the answer did not land as given")

func describe(filled []FilledAnswer) string {
	parts := make([]string, 0, len(filled))
	for _, answer := range filled {
		parts = append(parts, fmt.Sprintf("question %d's answer %q", answer.Index, answer.want()))
	}
	return strings.Join(parts, " and ")
}

// waitFor captures the pane until done holds, and returns that capture.
func waitFor(pane dialogPane, done func(raw string) bool) (string, error) {
	deadline := time.Now().Add(settleTimeout)
	for {
		raw, err := pane.Capture()
		if err != nil {
			return "", err
		}
		if done(raw) {
			return raw, nil
		}
		if time.Now().After(deadline) {
			return raw, errors.New("timed out waiting for the pane to redraw")
		}
		time.Sleep(settlePoll)
	}
}

// A handoff that fails before its first answer key reaches the child spent
// nothing: the user's answer was never typed anywhere. errUnkeyedHere marks
// such a refusal on one question; fillDialog turns it into errNothingKeyed
// when no earlier question took an answer either, and finish then releases
// the ledger rows, so the same answer of the user's can be passed on again.
// Before this, a long question whose tab showed only its last lines failed
// that way and still used up the answer, and the user was asked twice.
var (
	errUnkeyedHere  = errors.New("no answer key was sent")
	errNothingKeyed = errors.New("nothing was keyed into the child")
)

func unkeyed(err error) error { return fmt.Errorf("%w%w", err, errUnkeyedHere) }

// A several-question dialog hands the child nothing until Submit: the answers
// keyed into its tabs only sit there. A Submit page readback that refuses
// before Submit is pressed has therefore spent none of the user's answers,
// and the parent's corrected relay of them must not be refused as already
// relayed. Before this, a misread Submit page refused the handoff and then
// the second relay too, and the user was asked the same questions again.
type unsubmittedError struct{ error }

func (e unsubmittedError) Unwrap() error { return e.error }

// notSubmitted marks err as ending a several-question answer before Submit.
func notSubmitted(err error) error { return unsubmittedError{err} }

// isNotSubmitted reports whether err ended the answer before Submit.
func isNotSubmitted(err error) bool {
	var marked unsubmittedError
	return errors.As(err, &marked)
}

// tabShows reports whether a question tab's prompt is question: the tab
// draws only its last few wrapped lines of a long one.
func tabShows(prompt, question string) bool {
	trimmed := strings.TrimLeft(strings.TrimSpace(prompt), "…. ")
	return dialog.SameQuestion(prompt, question) || (trimmed != "" && dialog.SameQuestion(trimmed, question))
}
