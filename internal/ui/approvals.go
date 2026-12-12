package ui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// The Approvals view: every session waiting on an unanswered question headed
// Approval, on one screen, so a run of them is answered together rather than
// one interruption at a time.
//
// It adds no authority. Each answer is the one the operator would give by
// picking the option in the session's own dialog from the list (see
// pickChoice): the keys go into that session's pane, nothing is written to
// the dialog_answers ledger, and the child's hook reads the answer as a
// person's at its own dialog, which it is. A batch is a loop over single
// answers, and every answer re-reads the pane first and keys nothing unless
// the same Approval question, from the same call, is still the one on it.
//
// What it never answers: a dialog asking several questions or a
// multi-select, which a single keystroke does not settle, and any question
// that mentions the typed email go-ahead. Those are left out of the view
// entirely; the session's own pane is where they are answered.

// approvalsRefreshDelay is how long after keying answers the view reads the
// panes again, so a dialog that cleared has had time to leave its pane.
const approvalsRefreshDelay = time.Second

// approvalItem is one session's unanswered Approval question.
type approvalItem struct {
	sessionID string
	name      string
	// callID is the pending call the question came from, when the session's
	// CLI records one; an answer is keyed only while it is the same call.
	callID   string
	header   string
	question string
	options  []string
	since    time.Time
	kind     string
}

// key names the question rather than the session, so a session that moved
// on to a new Approval question is a new item, unselected and unskipped.
func (it approvalItem) key() string {
	return it.sessionID + "\x00" + it.callID + "\x00" + sameText(it.question)
}

// approve is the item's own approve option, or "" when its options do not
// name exactly one.
func (it approvalItem) approve() string {
	return approveOption(it.options)
}

type approvalsState struct {
	items    []approvalItem
	cursor   int
	scroll   int
	loading  bool
	selected map[string]bool
	// skipped outlives the view, so a question skipped once stays out of it
	// until the session asks a different one.
	skipped map[string]bool
	// armed are the items one press of the approve key asked to approve; the
	// confirming press answers them.
	armed []approvalItem
}

type approvalsLoadedMsg struct {
	items []approvalItem
}

type approvalsReloadMsg struct{}

// approvalSnapshot is what reading one session's pane needs, copied on the
// event loop so the read can run off it.
type approvalSnapshot struct {
	sess        store.Session
	name        string
	pendingFile string
}

// openApprovals opens the view and reads every waiting session's pane.
func (m *Model) openApprovals() tea.Cmd {
	if m.tmux == nil {
		return nil
	}
	skipped := m.approvals.skipped
	m.approvals = approvalsState{skipped: skipped, selected: map[string]bool{}}
	m.mode = modeApprovals
	m.errBar.text = ""
	return m.loadApprovals()
}

// loadApprovals reads the panes on the command goroutine. Everything read off
// the model is read here first: commands run while Update writes.
func (m *Model) loadApprovals() tea.Cmd {
	if m.tmux == nil {
		return nil
	}
	m.approvals.loading = true
	var snaps []approvalSnapshot
	for _, sess := range m.sessions {
		if sess.Archived || sess.Status != status.Waiting || m.isShell(sess.Tool) {
			continue
		}
		snaps = append(snaps, approvalSnapshot{sess: sess, name: m.displayName(sess), pendingFile: pendingAskFileOf(m.hooks, sess)})
	}
	driver := m.tmux
	return func() tea.Msg {
		return approvalsLoadedMsg{items: readApprovals(snaps, driver.CapturePane, time.Now())}
	}
}

func pendingAskFileOf(h *hooks.Manager, sess store.Session) string {
	if h == nil {
		return ""
	}
	return h.PendingAskFile(sess.ID)
}

// readApprovals is every unanswered Approval question the snapshots' panes
// hold that this view may answer.
func readApprovals(snaps []approvalSnapshot, capture func(string) (string, error), now time.Time) []approvalItem {
	var items []approvalItem
	for _, snap := range snaps {
		raw, err := capture(snap.sess.ID)
		if err != nil {
			continue
		}
		target := childAskTarget(snap.sess)
		target.PendingAskFile = snap.pendingFile
		call, _ := asks.Pending(target)
		item, ok := approvalOn(snap.sess, raw, call)
		if !ok {
			continue
		}
		item.name = snap.name
		if item.since.IsZero() || item.since.After(now) {
			item.since = now
		}
		items = append(items, item)
	}
	sortApprovals(items)
	return items
}

// approvalOn is the Approval question sess's pane holds, when it is one this
// view may answer: the dialog's only question, unanswered, single-select,
// with options to pick, and not about email.
func approvalOn(sess store.Session, raw string, call asks.Call) (approvalItem, bool) {
	reading, ok := dialog.ReadQuestions(sess.Tool, raw, call.Questions)
	if !ok || len(reading.Questions) != 1 {
		return approvalItem{}, false
	}
	q := reading.Questions[0]
	if q.Answered || q.MultiSelect || !dialog.IsApproval(q.Header) || len(q.Options) == 0 {
		return approvalItem{}, false
	}
	item := approvalItem{
		sessionID: sess.ID,
		name:      sess.Name,
		callID:    call.ID,
		header:    q.Header,
		question:  q.Question,
		since:     call.AskedAt,
	}
	for _, option := range q.Options {
		item.options = append(item.options, option.Label)
	}
	if strings.TrimSpace(item.question) == "" || mentionsEmailGo(q) {
		return approvalItem{}, false
	}
	if item.since.IsZero() {
		item.since = sess.LastStatusAt
	}
	item.kind = approvalKind(item.question)
	return item, true
}

// mentionsEmailGo reports whether q has anything to do with the typed
// go-ahead that sends an email. That go-ahead is typed in the session
// itself and nothing here may stand in for it, so such a question is never
// listed, whatever else it asks.
func mentionsEmailGo(q dialog.Question) bool {
	text := q.Header + "\n" + q.Question
	for _, option := range q.Options {
		text += "\n" + option.Label + "\n" + option.Description
	}
	return strings.Contains(strings.ToLower(text), "ysend")
}

var (
	deployWords = regexp.MustCompile(`(?i)\bdeploy`)
	mergeWords  = regexp.MustCompile(`(?i)\bmerg(e|es|ed|ing)\b`)
)

// approvalKinds is the order the groups are drawn in.
var approvalKinds = []string{"deploy", "merge", "other"}

// approvalKind groups a question by what its text plainly asks for. Deploy
// wins over merge: a question asking to merge and deploy is a deploy.
func approvalKind(question string) string {
	switch {
	case deployWords.MatchString(question):
		return "deploy"
	case mergeWords.MatchString(question):
		return "merge"
	}
	return "other"
}

func sortApprovals(items []approvalItem) {
	slices.SortStableFunc(items, func(a, b approvalItem) int {
		if d := slices.Index(approvalKinds, a.kind) - slices.Index(approvalKinds, b.kind); d != 0 {
			return d
		}
		return a.since.Compare(b.since)
	})
}

// approveWords are the first words of an option that approves.
var approveWords = map[string]bool{"approve": true, "approved": true, "yes": true, "allow": true}

// approveOption is the one option among options that approves, or "" when
// none does or more than one might: then the operator picks by letter.
func approveOption(options []string) string {
	found := ""
	for _, option := range options {
		first := strings.ToLower(strings.TrimFunc(firstWord(option), func(r rune) bool {
			return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z')
		}))
		if !approveWords[first] {
			continue
		}
		if found != "" {
			return ""
		}
		found = option
	}
	return found
}

func firstWord(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// sameText is text with case and runs of space folded, for telling whether
// two readings of a question are the same question.
func sameText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func (m *Model) applyApprovals(msg approvalsLoadedMsg) {
	if m.mode != modeApprovals {
		return
	}
	state := &m.approvals
	state.loading = false
	var current approvalItem
	if state.cursor < len(state.items) {
		current = state.items[state.cursor]
	}
	state.items = state.items[:0]
	live := map[string]bool{}
	for _, item := range msg.items {
		if state.skipped[item.key()] {
			continue
		}
		live[item.key()] = true
		state.items = append(state.items, item)
	}
	for key := range state.selected {
		if !live[key] {
			delete(state.selected, key)
		}
	}
	state.cursor = 0
	for i, item := range state.items {
		if item.key() == current.key() {
			state.cursor = i
		}
	}
	m.keepApprovalCursorVisible()
}

// answerApproval keys option into the dialog item came from, the way
// pickChoice picks a held dialog's choice from the list, after reading the
// pane again and finding the same question from the same call still on it.
// It keys nothing on any doubt.
func (m *Model) answerApproval(item approvalItem, option string) error {
	sess, ok := m.sessionByID(item.sessionID)
	if !ok || sess.Archived {
		return fmt.Errorf("%s is gone", item.name)
	}
	hold, pane := m.dialogHold(sess)
	if hold == "" {
		return fmt.Errorf("%s is no longer on a dialog", item.name)
	}
	target := childAskTarget(sess)
	target.PendingAskFile = pendingAskFileOf(m.hooks, sess)
	call, _ := asks.Pending(target)
	now, ok := approvalOn(sess, pane, call)
	if !ok || now.callID != item.callID || sameText(now.question) != sameText(item.question) {
		return fmt.Errorf("%s is asking something else now", item.name)
	}
	if !slices.Contains(now.options, option) {
		return fmt.Errorf("%s's dialog has no option %q", item.name, option)
	}
	held, ok := dialog.Inspect(pane)
	if !ok || held.MultiSelect {
		return fmt.Errorf("%s's dialog could not be read", item.name)
	}
	n := held.Choose(option)
	if n == 0 || dialog.Compact(held.Options[n-1]) != dialog.Compact(option) {
		return fmt.Errorf("%s's dialog does not show %q as one option", item.name, option)
	}
	keys, err := dialog.AnswerKeys(held, option)
	if err != nil || len(keys) == 0 {
		return fmt.Errorf("%s's dialog shows no selection to count from — answer it in its pane", item.name)
	}
	if err := m.tmux.SendKeys(sess.ID, keys...); err != nil {
		return err
	}
	logging.Info("answered an Approval question from the Approvals view",
		"session", sess.ID, "option", option)
	return nil
}

// answerApprovals answers each of items with the option pick gives it, one
// at a time, and says what happened.
func (m *Model) answerApprovals(items []approvalItem, pick func(approvalItem) string) tea.Cmd {
	var done, failed []string
	for _, item := range items {
		option := pick(item)
		if option == "" {
			failed = append(failed, item.name+": no single approve option; pick one by letter")
			continue
		}
		if err := m.answerApproval(item, option); err != nil {
			failed = append(failed, err.Error())
			continue
		}
		done = append(done, item.name+" → "+option)
		delete(m.approvals.selected, item.key())
	}
	var parts []string
	if len(done) > 0 {
		parts = append(parts, "answered "+strings.Join(done, ", "))
	}
	if len(failed) > 0 {
		parts = append(parts, "not answered: "+strings.Join(failed, "; "))
	}
	m.errBar.text = strings.Join(parts, " · ")
	m.requestRefresh()
	if len(done) == 0 {
		return nil
	}
	return tea.Tick(approvalsRefreshDelay, func(time.Time) tea.Msg { return approvalsReloadMsg{} })
}

func (m *Model) currentApproval() (approvalItem, bool) {
	if m.approvals.cursor < 0 || m.approvals.cursor >= len(m.approvals.items) {
		return approvalItem{}, false
	}
	return m.approvals.items[m.approvals.cursor], true
}

// approvalTargets are the items an approve press acts on: the selected
// ones, or the one under the cursor when none is.
func (m *Model) approvalTargets() []approvalItem {
	var out []approvalItem
	for _, item := range m.approvals.items {
		if m.approvals.selected[item.key()] {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		if item, ok := m.currentApproval(); ok {
			out = append(out, item)
		}
	}
	return out
}

func (m *Model) closeApprovals() {
	skipped := m.approvals.skipped
	m.approvals = approvalsState{skipped: skipped}
	m.mode = modeList
}

func (m *Model) handleApprovalsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	state := &m.approvals
	action, bound := m.action(keymap.ContextApprovals, msg)
	if state.armed != nil {
		// One press asked; only the confirming one answers. Anything else
		// leaves every question as it was.
		armed := state.armed
		state.armed = nil
		if bound && (action == keymap.ApprovalApprove || action == keymap.Confirm) {
			return m, m.answerApprovals(armed, approvalItem.approve)
		}
		m.errBar.text = "nothing approved"
		return m, nil
	}
	if !bound {
		if n := choiceFor(msg.String()); n > 0 {
			item, ok := m.currentApproval()
			if !ok || n > len(item.options) {
				return m, nil
			}
			return m, m.answerApprovals([]approvalItem{item}, func(approvalItem) string { return item.options[n-1] })
		}
		return m, nil
	}
	switch action {
	case keymap.Close:
		m.closeApprovals()
	case keymap.CursorUp:
		state.cursor = max(state.cursor-1, 0)
		m.keepApprovalCursorVisible()
	case keymap.CursorDown:
		state.cursor = max(min(state.cursor+1, len(state.items)-1), 0)
		m.keepApprovalCursorVisible()
	case keymap.Toggle:
		if item, ok := m.currentApproval(); ok {
			if state.selected == nil {
				state.selected = map[string]bool{}
			}
			if state.selected[item.key()] {
				delete(state.selected, item.key())
			} else {
				state.selected[item.key()] = true
			}
		}
	case keymap.ApprovalApprove:
		targets := m.approvalTargets()
		if len(targets) == 0 {
			return m, nil
		}
		var names []string
		for _, item := range targets {
			if item.approve() == "" {
				m.errBar.text = item.name + " has no single approve option: pick its answer by letter"
				return m, nil
			}
			names = append(names, item.name)
		}
		state.armed = targets
		m.errBar.text = fmt.Sprintf("approve %s? %s to go ahead, any other key to cancel",
			strings.Join(names, ", "), m.keysCap(keymap.ContextApprovals, keymap.ApprovalApprove))
	case keymap.ApprovalSkip:
		if item, ok := m.currentApproval(); ok {
			if state.skipped == nil {
				state.skipped = map[string]bool{}
			}
			state.skipped[item.key()] = true
			delete(state.selected, item.key())
			state.items = slices.Delete(state.items, state.cursor, state.cursor+1)
			state.cursor = max(min(state.cursor, len(state.items)-1), 0)
			m.keepApprovalCursorVisible()
		}
	case keymap.Refresh:
		return m, m.loadApprovals()
	case keymap.Open:
		item, ok := m.currentApproval()
		if !ok {
			return m, nil
		}
		sess, ok := m.sessionByID(item.sessionID)
		if !ok {
			return m, nil
		}
		m.closeApprovals()
		m.focusSession(sess.ID)
		return m.enterFocus(sess)
	}
	return m, nil
}

// approvalsBodyRoom is the rows of items the card can show.
func (m *Model) approvalsBodyRoom() int {
	inner := cardInnerWidth(helpCardWidth(m.width))
	room := m.height - 5 - lipgloss.Height(legendInline(m.approvalsHint(), inner))
	if m.errBar.text != "" {
		room -= 2
	}
	return max(room, 1)
}

// keepApprovalCursorVisible scrolls so the whole item under the cursor is on
// the card.
func (m *Model) keepApprovalCursorVisible() {
	inner := cardInnerWidth(helpCardWidth(m.width))
	_, spans := m.approvalsBody(inner)
	if m.approvals.cursor >= len(spans) {
		m.approvals.scroll = 0
		return
	}
	span, room := spans[m.approvals.cursor], m.approvalsBodyRoom()
	if span[0] < m.approvals.scroll {
		m.approvals.scroll = span[0]
	} else if span[1] > m.approvals.scroll+room {
		m.approvals.scroll = max(span[1]-room, span[0])
	}
}

func (m *Model) approvalsHint() [][2]string {
	ctx := keymap.ContextApprovals
	closeKey := m.keysCap(ctx, keymap.Close)
	if len(m.approvals.items) == 0 {
		return [][2]string{{m.keysCap(ctx, keymap.Refresh), "refresh"}, {closeKey, "close"}}
	}
	return [][2]string{
		{m.navCap(ctx), "move"},
		{m.keysCap(ctx, keymap.Toggle), "select"},
		{m.keysCap(ctx, keymap.ApprovalApprove), "approve"},
		{"a–e", "pick that option"},
		{m.keysCap(ctx, keymap.ApprovalSkip), "skip"},
		{m.keysCap(ctx, keymap.Open), "open"},
		{m.keysCap(ctx, keymap.Refresh), "refresh"},
		{closeKey, "close"},
	}
}

func (m *Model) viewApprovals() string {
	width := helpCardWidth(m.width)
	inner := cardInnerWidth(width)
	body, _ := m.approvalsBody(inner)
	title := "✓ Approvals"
	if n := len(m.approvals.items); n > 0 {
		title += fmt.Sprintf(" — %d waiting", n)
	}
	return m.cardSized(width, title, strings.Join(fitBody(body, m.approvalsBodyRoom(), m.approvals.scroll), "\n"), m.approvalsHint())
}

// approvalsBody renders the items grouped by kind, and the first and last
// line of each item, for scrolling.
func (m *Model) approvalsBody(inner int) ([]string, [][2]int) {
	state := m.approvals
	if state.loading && len(state.items) == 0 {
		return []string{subtleStyle.Render("reading panes…")}, nil
	}
	if len(state.items) == 0 {
		return []string{subtleStyle.Render("no session is waiting on an Approval question")}, nil
	}
	now := time.Now()
	var (
		lines []string
		spans [][2]int
		kind  string
	)
	for i, item := range state.items {
		if item.kind != kind {
			kind = item.kind
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			count := 0
			for _, other := range state.items {
				if other.kind == kind {
					count++
				}
			}
			lines = append(lines, sectionHead(kind, count, colorWaiting))
		}
		start := len(lines)
		cursor, box := "  ", "[ ]"
		if i == state.cursor {
			cursor = lipgloss.NewStyle().Foreground(colorAccent).Bold(true).Render("▸ ")
		}
		if state.selected[item.key()] {
			box = lipgloss.NewStyle().Foreground(colorAccent).Render("[x]")
		}
		name := valueStyle.Render(textfmt.TruncateWidth(item.name, max(inner-24, 8), "…"))
		lines = append(lines, cursor+box+" "+name+subtleStyle.Render(" · waiting "+reviewAge(now.Sub(item.since))))
		for _, line := range strings.Split(ansi.Wordwrap(logging.ScrubWrapped(item.question), max(inner-6, 10), "-"), "\n") {
			lines = append(lines, "      "+line)
		}
		// One line per option, cut to the card, so every item is exactly the
		// lines spans counts and scrolling lands where it should.
		approve := item.approve()
		for j, option := range item.options {
			label := logging.ScrubWrapped(option)
			if j < len(choiceKeys) {
				label = string(choiceKeys[j]) + ". " + label
			}
			label = textfmt.TruncateWidth(label, max(inner-6, 10), "…")
			if option == approve {
				label = lipgloss.NewStyle().Foreground(colorAccent).Render(label)
			} else {
				label = mutedStyle.Render(label)
			}
			lines = append(lines, "      "+label)
		}
		spans = append(spans, [2]int{start, len(lines)})
	}
	return lines, spans
}
