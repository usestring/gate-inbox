package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// On a phone the board is one panel: the preview that shows a waiting
// session's question on a desk is not drawn, so the most common reason to
// open the board from a phone -- something is asking -- is the one thing the
// list does not say. The ask card is that question, under the list where the
// machine panels sit, with its choices lettered the way the hotkey menu
// letters them (a is 1 through e is 5) and each one a tap target.
//
// A tap arms a choice and a second tap on the same choice answers it. A
// phone tap is coarse, and the choices a dialog lines up are often the
// difference between "yes" and "yes, and don't ask again": one tap that
// lands a row off must not answer for the operator.
//
// A multi-select, or a dialog asking several questions, is a form rather
// than a pick: the card keeps the operator's ticks and answers itself, one
// question at a time, and nothing reaches the pane until Submit. So a tap on
// a box or an answer only changes the card, and only Submit takes two taps.
// Submit re-reads the live pane and hands every answer to the same sequence
// a parent's answer_session runs, which checks each tab shows the question
// meant before keying it.

// askArmWindow is how long an armed choice waits for its second tap.
const askArmWindow = 4 * time.Second

// askCardPromptRows caps the question's own rows, so a long prompt leaves
// the choices, which are what gets tapped, on screen.
const askCardPromptRows = 3

// The form card's action rows, numbered past any choice so a contentLine's
// choice can name them.
const (
	askRowNext   = 100
	askRowSubmit = 101
	askRowBack   = 102
)

// askCardFill answers a form card's dialog; a test swaps it for a recorder,
// since a painted pane does not redraw as a dialog does.
var askCardFill = sessioncmd.FillAsOperator

// askArm is a choice tapped once, waiting for the tap that answers it.
type askArm struct {
	sessionID string
	choice    int
	option    string
	until     time.Time
}

// askForm is a dialog the card answers as a form: a multi-select, or a
// stepper of several questions, read whole.
type askForm struct {
	sess      store.Session
	asked     []convo.AskQuestion
	questions []dialog.Question
	// key is the dialog's identity, which a draft and an armed Submit hold
	// so a card drawn for one dialog never answers another.
	key string
}

// askDraft is the operator's answers on a form card, not yet sent.
type askDraft struct {
	sessionID string
	key       string
	// pending are the 0-based questions the card answers, in order: those
	// the dialog does not already hold an answer for.
	pending []int
	// step is the position in pending on the screen; len(pending) is the
	// review page that holds Submit.
	step int
	// picks is each question's answer by index: the one label picked, or a
	// multi-select's ticked labels.
	picks   map[int][]string
	sending bool
}

// askCardSession is the selected session when the card may show its dialog,
// with that dialog read off the preview.
func (m *Model) askCardSession() (store.Session, dialog.Dialog, bool) {
	if m.mode != modeList || !m.phoneKeys() {
		return store.Session{}, dialog.Dialog{}, false
	}
	sess, ok := m.selected()
	if !ok || sess.Archived || sess.Status != status.Waiting || m.isShell(sess.Tool) {
		return store.Session{}, dialog.Dialog{}, false
	}
	held, ok := dialog.Inspect(ansi.Strip(m.preview))
	if !ok || len(held.Options) == 0 {
		return store.Session{}, dialog.Dialog{}, false
	}
	return sess, held, true
}

// askCardDialog is the selected session's held dialog when the ask card may
// answer it with one pick: one question, single-choice, with the selection
// marker read. A multi-select or a stepper is askCardForm's.
func (m *Model) askCardDialog() (dialog.Dialog, bool) {
	_, held, ok := m.askCardSession()
	if !ok || held.MultiSelect || held.Steps > 1 || held.Cursor == 0 {
		return dialog.Dialog{}, false
	}
	return held, true
}

// askCardForm is the selected session's dialog when the card answers it as
// a form. It needs every question whole -- its text and at most five
// choices, which a stepper's off-screen tabs only have from the transcript --
// and at least one still unanswered. A dialog drawn by a tool with its own
// answer driver, or one on its review page, is answered in its pane.
func (m *Model) askCardForm() (askForm, bool) {
	sess, held, ok := m.askCardSession()
	if !ok || held.Kind != dialog.KindAsk || !held.MultiSelect && held.Steps < 2 || !sessioncmd.OperatorFillable(sess.Tool) {
		return askForm{}, false
	}
	if _, onReview := dialog.OnReview(ansi.Strip(m.preview)); onReview {
		return askForm{}, false
	}
	asked := m.askQuestions[sess.ID]
	questions := dialog.Questions(m.preview, asked)
	// The review page letters each question, as a question letters its
	// choices, so neither may run past e.
	if len(questions) == 0 || len(questions) > len(choiceKeys) || held.Steps > 1 && len(questions) != held.Steps {
		return askForm{}, false
	}
	open := false
	for _, q := range questions {
		if q.Question == "" || len(q.Options) == 0 || len(q.Options) > len(choiceKeys) {
			return askForm{}, false
		}
		open = open || !q.Answered
	}
	if !open {
		return askForm{}, false
	}
	return askForm{sess: sess, asked: asked, questions: questions, key: askFormKey(sess.ID, questions)}, true
}

// askFormKey names a dialog by what it asks and which of its questions are
// answered, so an answer given in the pane meanwhile starts the card over.
func askFormKey(sessionID string, questions []dialog.Question) string {
	var b strings.Builder
	b.WriteString(sessionID)
	for _, q := range questions {
		fmt.Fprintf(&b, "\x00%s\x01%v\x01%v", dialog.Compact(q.Question), q.MultiSelect, q.Answered)
		for _, option := range q.Options {
			b.WriteString("\x02" + dialog.Compact(option.Label))
		}
	}
	return b.String()
}

// draft is the operator's answers for form: the ones held for this dialog,
// or a fresh set starting at its first unanswered question with a
// multi-select's ticks as its pane shows them.
func (m *Model) draft(form askForm) askDraft {
	if m.askDraft.sessionID == form.sess.ID && m.askDraft.key == form.key {
		return m.askDraft
	}
	d := askDraft{sessionID: form.sess.ID, key: form.key, picks: map[int][]string{}}
	for i, q := range form.questions {
		if q.Answered {
			continue
		}
		d.pending = append(d.pending, i)
		for _, option := range q.Options {
			if q.MultiSelect && option.Checked {
				d.picks[i] = append(d.picks[i], option.Label)
			}
		}
	}
	return d
}

// single is a form of one question with no tabs: a lone multi-select, whose
// Submit sits under its boxes rather than on a review page.
func (form askForm) single() bool { return len(form.questions) == 1 }

// askCardLines is the card's rows at width: the question, then a row per
// choice that a tap can reach, then how to answer. nil when there is no
// question to show.
func (m *Model) askCardLines(width int) []contentLine {
	if form, ok := m.askCardForm(); ok {
		return m.askFormLines(form, width)
	}
	held, ok := m.askCardDialog()
	if !ok {
		return nil
	}
	sess, _ := m.selected()
	pad := spaces(railInset)
	room := width - railInset - 1
	if room < 12 {
		return nil
	}
	lines := []contentLine{askHeading(m.displayName(sess)+" asks", room)}
	lines = append(lines, askPromptRows(held.Prompt, room, true)...)
	armed := m.askArmed()
	for i, option := range held.Options {
		if i >= len(choiceKeys) {
			break
		}
		n := i + 1
		label := strings.Join(strings.Fields(option), " ")
		style := legendLabelStyle
		if armed.choice == n && armed.sessionID == sess.ID {
			label = "tap again: " + label
			style = selectedTextStyle
		}
		lines = append(lines, askChoiceRow(n, style.Render(textfmt.TruncateWidth(label, room-3, "…"))))
	}
	how := "tap twice to answer"
	if menu := m.tightCap(keymap.ContextList, keymap.QuickInput); menu != "" {
		how += " · " + menu + " then a–" + string(choiceKeys[min(len(held.Options), len(choiceKeys))-1])
	}
	lines = append(lines, contentLine{text: pad + subtleStyle.Render(textfmt.TruncateWidth(how, room, "…"))})
	return lines
}

func askHeading(text string, room int) contentLine {
	return contentLine{text: spaces(railInset) + keyStyle.Render("◆ ") + valueStyle.Render(textfmt.TruncateWidth(text, room-2, "…"))}
}

// askPromptRows wraps a question into at most askCardPromptRows rows.
// keepTail keeps the last rows: a dialog's prompt is everything the pane
// shows over the choices, which for an edit or a command is the diff or the
// command before the question, and the question is last. A form's question
// is only the question, so it keeps its head.
func askPromptRows(text string, room int, keepTail bool) []contentLine {
	prompt := textfmt.Wrap(strings.Join(strings.Fields(text), " "), room)
	if len(prompt) > askCardPromptRows {
		if keepTail {
			prompt = prompt[len(prompt)-askCardPromptRows:]
			prompt[0] = textfmt.TruncateWidth("… "+prompt[0], room, "…")
		} else {
			prompt = prompt[:askCardPromptRows]
			prompt[len(prompt)-1] = textfmt.TruncateWidth(prompt[len(prompt)-1]+" …", room, "…")
		}
	}
	lines := make([]contentLine, 0, len(prompt))
	for _, line := range prompt {
		lines = append(lines, contentLine{text: spaces(railInset) + valueStyle.Render(line)})
	}
	return lines
}

// askChoiceRow is a lettered row a tap on reaches choice n.
func askChoiceRow(n int, label string) contentLine {
	return contentLine{text: spaces(railInset) + keyStyle.Render(string(choiceKeys[n-1])) + "  " + label, choice: n}
}

// askFormLines draws a form card: the question on the screen with its
// progress, its choices as boxes or answers, and the row that moves on; or,
// once every question has an answer, the review page with Submit.
func (m *Model) askFormLines(form askForm, width int) []contentLine {
	pad := spaces(railInset)
	room := width - railInset - 1
	if room < 16 {
		return nil
	}
	d := m.draft(form)
	name := m.displayName(form.sess)
	armed := m.askArmed()
	submitArmed := armed.sessionID == form.sess.ID && armed.choice == askRowSubmit && armed.option == form.key
	action := func(n int, text string, hot bool) contentLine {
		style := legendLabelStyle
		if hot {
			style = selectedTextStyle
		}
		return contentLine{text: pad + keyStyle.Render("↵") + "  " + style.Render(textfmt.TruncateWidth(text, room-3, "…")), choice: n}
	}
	submitRow := func(count int) contentLine {
		text := "submit"
		if count > 1 {
			text = fmt.Sprintf("submit %d answers", count)
		}
		switch {
		case d.sending:
			text = "sending…"
		case submitArmed:
			text = "tap again: " + text
		}
		return action(askRowSubmit, text, submitArmed || d.sending)
	}
	menu := m.tightCap(keymap.ContextList, keymap.QuickInput)
	howRow := func(how string, letters int) contentLine {
		if menu != "" && letters > 0 {
			how += " · " + menu + " then a–" + string(choiceKeys[letters-1]) + ", enter"
		}
		return contentLine{text: pad + subtleStyle.Render(textfmt.TruncateWidth(how, room, "…"))}
	}

	if d.step >= len(d.pending) {
		lines := []contentLine{askHeading(fmt.Sprintf("%s asks · review", name), room)}
		for pos, i := range d.pending {
			q := form.questions[i]
			label := q.Header
			if label == "" {
				label = strconv.Itoa(i + 1)
			}
			text := label + ": " + strings.Join(d.picks[i], ", ")
			lines = append(lines, askChoiceRow(pos+1, legendLabelStyle.Render(textfmt.TruncateWidth(text, room-3, "…"))))
		}
		lines = append(lines, submitRow(len(d.pending)), action(askRowBack, "← back", false))
		return append(lines, howRow("tap an answer to change it · submit takes two taps", len(d.pending)))
	}

	i := d.pending[d.step]
	q := form.questions[i]
	heading := name + " asks"
	if !form.single() {
		heading = fmt.Sprintf("%s asks · %d/%d", name, d.step+1, len(d.pending))
		if q.Header != "" {
			heading += " " + q.Header
		}
	}
	lines := []contentLine{askHeading(heading, room)}
	lines = append(lines, askPromptRows(q.Question, room, false)...)
	picked := d.picks[i]
	for n, option := range q.Options {
		label := strings.Join(strings.Fields(option.Label), " ")
		on := slices.Contains(picked, option.Label)
		style := legendLabelStyle
		switch {
		case q.MultiSelect && on:
			label = "[x] " + label
		case q.MultiSelect:
			label = "[ ] " + label
		case on:
			label = "✓ " + label
			style = selectedTextStyle
		}
		lines = append(lines, askChoiceRow(n+1, style.Render(textfmt.TruncateWidth(label, room-3, "…"))))
	}
	how := "tap to answer"
	switch {
	case form.single():
		lines = append(lines, submitRow(1))
		how = "tap to tick · submit takes two taps"
	case q.MultiSelect:
		next := "next →"
		if d.step == len(d.pending)-1 {
			next = "review →"
		}
		lines = append(lines, action(askRowNext, next, false))
		how = "tap to tick"
	}
	if d.step > 0 {
		lines = append(lines, action(askRowBack, "← back", false))
	}
	return append(lines, howRow(how, len(q.Options)))
}

// askArmed is the choice waiting for its second tap, or the zero arm once
// its window has passed.
func (m *Model) askArmed() askArm {
	if m.askArm.until.IsZero() || m.now().After(m.askArm.until) {
		return askArm{}
	}
	return m.askArm
}

// tapAskChoice answers a tap on the card's n-th row. On a one-pick card the
// first tap arms the choice and a second on it within the window answers
// it; a form card takes the tap as askTapForm says.
func (m *Model) tapAskChoice(n int) tea.Cmd {
	if form, ok := m.askCardForm(); ok {
		return m.askTapForm(form, n)
	}
	held, ok := m.askCardDialog()
	if !ok || n < 1 || n > len(held.Options) {
		m.askArm = askArm{}
		return nil
	}
	sess, _ := m.selected()
	option := held.Options[n-1]
	armed := m.askArmed()
	if armed.sessionID != sess.ID || armed.choice != n || armed.option != option {
		m.askArm = askArm{sessionID: sess.ID, choice: n, option: option, until: m.now().Add(askArmWindow)}
		return m.armAskExpiry()
	}
	if m.tapBounced(armed.until) {
		return nil
	}
	m.askArm = askArm{}
	// The answer is keyed against the pane as it is now, not the frame the
	// card was drawn from: a dialog that moved on since must not take the
	// keys meant for the old one.
	_, pane := m.dialogHold(sess)
	now, ok := dialog.Inspect(pane)
	if !ok || n > len(now.Options) || dialog.Compact(now.Options[n-1]) != dialog.Compact(option) {
		m.errBar.text = m.displayName(sess) + " is asking something else now — tap again to answer it"
		return nil
	}
	cmd, picked := m.pickChoice(sess, n)
	if !picked {
		m.errBar.text = m.displayName(sess) + "'s question has gone"
	}
	return cmd
}

// askTapForm takes a tap on a form card's row n. A box toggles; an answer
// to a single-choice question is recorded and the card moves to the next
// question, or to the review page after the last; on the review page an
// answer goes back to its question. None of that reaches the pane, so none
// of it is armed. Submit is: the first tap arms it, the second sends.
func (m *Model) askTapForm(form askForm, n int) tea.Cmd {
	d := m.draft(form)
	if d.sending {
		return nil
	}
	if n != askRowSubmit {
		m.askArm = askArm{}
	}
	defer func() { m.askDraft = d }()
	switch {
	case n == askRowBack:
		d.step = max(d.step-1, 0)
	case n == askRowNext:
		if d.step < len(d.pending) && len(d.picks[d.pending[d.step]]) == 0 {
			m.errBar.text = "tick at least one"
			return nil
		}
		d.step++
	case n == askRowSubmit:
		if d.step < len(d.pending) && !form.single() {
			return nil
		}
		armed := m.askArmed()
		if armed.sessionID != form.sess.ID || armed.choice != askRowSubmit || armed.option != form.key {
			m.askArm = askArm{sessionID: form.sess.ID, choice: askRowSubmit, option: form.key, until: m.now().Add(askArmWindow)}
			return m.armAskExpiry()
		}
		if m.tapBounced(armed.until) {
			return nil
		}
		m.askArm = askArm{}
		return m.submitAskForm(form, &d)
	case d.step >= len(d.pending):
		if n >= 1 && n <= len(d.pending) {
			d.step = n - 1
		}
	default:
		i := d.pending[d.step]
		q := form.questions[i]
		if n < 1 || n > len(q.Options) {
			return nil
		}
		label := q.Options[n-1].Label
		if !q.MultiSelect {
			d.picks[i] = []string{label}
			d.step++
			return nil
		}
		picks := slices.DeleteFunc(slices.Clone(d.picks[i]), func(s string) bool { return s == label })
		if len(picks) == len(d.picks[i]) {
			picks = append(picks, label)
		}
		d.picks[i] = picks
	}
	return nil
}

// askCardKey takes a key pressed in the hotkey menu while a form card is
// up: a letter is a tap on that row, enter a tap on the row that moves on --
// next, or Submit, which still takes two presses. ok is false when no form
// card is up, so the menu goes on to the pane's own choices.
func (m *Model) askCardKey(name string) (tea.Cmd, bool) {
	form, ok := m.askCardForm()
	if !ok {
		return nil, false
	}
	if n := choiceFor(name); n > 0 {
		return m.askTapForm(form, n), true
	}
	if name != "enter" {
		return nil, false
	}
	d := m.draft(form)
	switch {
	case d.step >= len(d.pending) || form.single():
		return m.askTapForm(form, askRowSubmit), true
	case form.questions[d.pending[d.step]].MultiSelect:
		return m.askTapForm(form, askRowNext), true
	}
	return nil, true
}

// submitAskForm sends every answer on the card. The pane is read again
// first: a dialog that has moved on since the card was drawn -- answered in
// the pane, cancelled, or replaced by another -- takes none of them.
func (m *Model) submitAskForm(form askForm, d *askDraft) tea.Cmd {
	name := m.displayName(form.sess)
	for pos, i := range d.pending {
		if len(d.picks[i]) == 0 {
			d.step = pos
			m.errBar.text = fmt.Sprintf("question %d has no answer yet", i+1)
			return nil
		}
	}
	if hold, _ := m.dialogHold(form.sess); hold == "" {
		m.errBar.text = name + "'s question has gone"
		return nil
	}
	raw, err := m.tmux.CapturePane(form.sess.ID)
	if err != nil {
		m.errBar.text = err.Error()
		return nil
	}
	if askFormKey(form.sess.ID, dialog.Questions(raw, form.asked)) != form.key {
		*d = askDraft{}
		m.errBar.text = name + " is asking something else now — check the card again"
		return nil
	}
	answers := make([]sessioncmd.QuestionAnswer, 0, len(d.pending))
	for _, i := range d.pending {
		answer := sessioncmd.QuestionAnswer{Question: strconv.Itoa(i + 1)}
		if form.questions[i].MultiSelect {
			answer.Ticks = slices.Clone(d.picks[i])
		} else {
			answer.Answer = d.picks[i][0]
		}
		answers = append(answers, answer)
	}
	d.sending = true
	driver, id, asked := m.tmux, form.sess.ID, form.asked
	m.errBar.text = "sending " + name + " its answers…"
	return func() tea.Msg {
		answered, err := askCardFill(driver, id, asked, answers)
		return askFilledMsg{sessionID: id, name: name, answered: answered, err: err}
	}
}

// askFilledMsg is a form card's answers keyed into the pane, or why not.
type askFilledMsg struct {
	sessionID string
	name      string
	answered  sessioncmd.AnsweredQuestion
	err       error
}

// askFilled reports a form card's answers. A failure keeps the answers on
// the card for another try; the pane may have moved on, which starts it
// over by itself.
func (m *Model) askFilled(msg askFilledMsg) {
	if m.askDraft.sessionID == msg.sessionID {
		m.askDraft.sending = false
		if msg.err == nil {
			m.askDraft = askDraft{}
		}
	}
	switch {
	case msg.err != nil:
		m.errBar.text = msg.name + ": " + msg.err.Error()
	case msg.answered.Submitted || msg.answered.Standing == 0:
		m.errBar.text = "answered " + msg.name
	default:
		m.errBar.text = fmt.Sprintf("answered %d in %s; %d still open", len(msg.answered.Answers), msg.name, msg.answered.Standing)
	}
	m.requestRefresh()
}

// askArmExpiredMsg repaints the card once an armed choice's window ends, so
// "tap again" does not stay on screen promising an answer it will not give.
type askArmExpiredMsg struct{}

func (m *Model) armAskExpiry() tea.Cmd {
	return tea.Tick(askArmWindow, func(time.Time) tea.Msg { return askArmExpiredMsg{} })
}

// dropAskPromptRow takes one row off a card too tall for the rail: the
// question's last row, then the how-to row, then a form's back row, and
// once only the heading, the choices and the row that moves on are left,
// the choices from the bottom. Without its choices the card has nothing to
// tap, so it goes whole.
func dropAskPromptRow(card []contentLine) []contentLine {
	for i := len(card) - 1; i > 0; i-- {
		if card[i].choice == 0 && i+1 < len(card) && card[i+1].choice > 0 {
			return append(card[:i:i], card[i+1:]...)
		}
	}
	if last := card[len(card)-1]; last.choice == 0 && len(card) > 1 {
		return card[:len(card)-1]
	}
	if i := slices.IndexFunc(card, func(line contentLine) bool { return line.choice == askRowBack }); i >= 0 {
		return slices.Delete(card, i, i+1)
	}
	last, count := -1, 0
	for i, line := range card {
		if line.choice > 0 && line.choice < askRowNext {
			last, count = i, count+1
		}
	}
	if count > 1 {
		return slices.Delete(card, last, last+1)
	}
	return nil
}
