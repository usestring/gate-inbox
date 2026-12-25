package ui

// The Review tab: the screen a pull request opens on, by triage or by hand.
// It reads top to bottom the way a review goes: why the change exists, what
// the briefing found, the checks, the answers to the operator's questions,
// then the diff itself, all in one scroll. Nothing on it waits for an agent:
// the intent comes from the pull request's own description until a brief
// says it better, and a briefing still being written is one line.

import (
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/forge"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const reviewAutoOpenSetting = "review_auto_open_github"

func storedReviewAutoOpen(st *store.Store) bool {
	value, err := st.Setting(reviewAutoOpenSetting)
	return err == nil && value == "on"
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// landingIntentLines caps the Why box so the diff still starts on the first
// screen; the whole description stays on the Conversation tab.
const landingIntentLines = 5

// prIntent is why a pull request exists in its author's words: its Why
// section, else its opening paragraph. Headings, code, HTML comments and
// task lists are not an opening paragraph.
func prIntent(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	fence, comment := "", false
	var why, opening []string
	inWhy, whyLevel, openingDone := false, 0, false
	for _, line := range lines {
		var code bool
		fence, code = markdownFence(line, fence)
		trimmed := strings.TrimSpace(line)
		if comment || strings.HasPrefix(trimmed, "<!--") {
			comment = !strings.Contains(trimmed, "-->")
			continue
		}
		if !code {
			if heading := mdHeadingRe.FindStringSubmatch(line); heading != nil {
				level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
				if inWhy && level <= whyLevel {
					break
				}
				if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(heading[1]), ":"), "why") {
					inWhy, whyLevel = true, level
					continue
				}
				if !inWhy && len(opening) > 0 {
					openingDone = true
				}
				continue
			}
		}
		if inWhy {
			why = append(why, line)
			continue
		}
		if openingDone || code || strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			if len(opening) > 0 {
				openingDone = true
			}
			continue
		}
		switch {
		case trimmed == "":
			if len(opening) > 0 {
				openingDone = true
			}
		case mdTaskRe.MatchString(strings.TrimLeft(trimmed, "-*+ ")):
		default:
			opening = append(opening, trimmed)
		}
	}
	if text := strings.TrimSpace(strings.Join(why, "\n")); text != "" {
		return text
	}
	return strings.Join(opening, " ")
}

// reviewIntent is why r's change exists: the brief's account once the
// review session gave one, else the description's. from says which.
func (m *Model) reviewIntent(r store.ReviewRequest, detail *forge.PRDetail) (intent, from string) {
	if b := m.reviewBrief(r); b != nil && strings.TrimSpace(b.Intent) != "" {
		return strings.TrimSpace(b.Intent), "from the briefing"
	}
	if detail != nil {
		return prIntent(detail.Body), "from the description"
	}
	return "", ""
}

// reviewFilesURL is where GitHub shows r's diff.
func reviewFilesURL(r store.ReviewRequest) string {
	if r.URL == "" {
		return ""
	}
	return strings.TrimSuffix(r.URL, "/") + "/files"
}

// landingBody is the Review tab. Its diff part keeps the Files changed
// tab's file starts, draft lines and comment targets, moved down by what sits
// above it, so the file, draft and comment keys work here too.
func (v *reviewsView) landingBody(width int) filesBody {
	m, page := v.m, v.page
	r := m.queuedReview(page.review)
	key := page.key()
	detail := v.cache.details[key]
	var out [][]Span
	wrap := func(text string, tone Tone, bold bool) {
		for _, part := range textfmt.Wrap(text, max(width, 1)) {
			out = append(out, []Span{{Text: part, Tone: tone, Bold: bold}})
		}
	}

	intent, from := m.reviewIntent(r, detail)
	switch {
	case intent != "":
		box := min(width, 80) - 4
		lines := textfmt.Wrap(cleanText(intent), max(box, 10))
		cut := len(lines) > landingIntentLines
		if cut {
			lines = lines[:landingIntentLines]
			lines[len(lines)-1] += " …"
		}
		out = append(out, descriptionBox("Why", strings.Join(lines, "\n"), width)...)
		out = out[:len(out)-1]
		note := from
		if cut {
			note += " · the whole of it on Conversation (" + m.tightCap(keymap.ContextReviewPage, keymap.ReviewConversation) + ")"
		}
		out = append(out, []Span{{Text: "  " + note, Tone: ToneMuted}})
	case detail != nil:
		wrap("Why: the description does not say, and no brief has yet.", ToneWarn, false)
	}
	out = append(out, nil)

	state, why, tone := m.briefing(r)
	if state != briefingReady {
		wrap("Briefing "+string(state)+": "+why, tone, false)
	}
	if b := m.reviewBrief(r); b != nil {
		for _, e := range briefEntries(b) {
			wrap(e.text, e.tone, e.bold)
		}
	}
	if flagged := m.reviewFlagged(r); flagged != "" {
		wrap("GitHub now reads this pull request as "+flagged+"; it leaves the review batch when this page closes", ToneWarn, false)
	}
	if detail != nil {
		out = append(out, landingChecks(detail))
	}
	if url := reviewFilesURL(r); url != "" {
		out = append(out, []Span{
			{Text: "Open on GitHub: ", Tone: ToneMuted},
			{Text: url, Tone: ToneAccent, link: url},
			{Text: "  " + m.tightCap(keymap.ContextReviewPage, keymap.ReviewOpen), Tone: ToneMuted},
		})
	}
	out = append(out, v.askLines(width)...)
	out = append(out, nil)

	switch {
	case detail != nil:
		rule := "── Files changed " + strconv.Itoa(len(detail.Files)) + " "
		out = append(out, []Span{{Text: rule + strings.Repeat("─", max(min(width, 80)-textfmt.Width(rule), 0)), Tone: ToneMuted, Bold: true}})
		files := filesLines(detail, page.drafts, page.selected, width)
		offset := len(out)
		body := filesBody{lines: append(out, files.lines...), drafts: map[int64]int{}, targets: map[int]store.ReviewDraft{}}
		for _, start := range files.starts {
			body.starts = append(body.starts, start+offset)
		}
		for id, at := range files.drafts {
			body.drafts[id] = at + offset
		}
		for at, target := range files.targets {
			body.targets[at+offset] = target
		}
		return body
	case v.cache.failed[key] != "" && !v.cache.fetching[key]:
		wrap("Could not load the pull request: "+v.cache.failed[key], ToneBad, false)
		wrap(m.pressTo(keymap.ContextReviewPage, keymap.Refresh, "try again"), ToneMuted, false)
	default:
		wrap("Fetching the diff from GitHub…", ToneMuted, false)
	}
	return filesBody{lines: out}
}

// landingChecks is the checks in one line, naming what fails.
func landingChecks(detail *forge.PRDetail) []Span {
	if len(detail.CheckRuns) == 0 {
		return []Span{{Text: "Checks: none ran on the head commit", Tone: ToneMuted}}
	}
	counts := map[forge.ChecksState]int{}
	var failing []string
	for _, c := range detail.CheckRuns {
		counts[c.State]++
		if c.State == forge.ChecksFailing {
			failing = append(failing, c.Name)
		}
	}
	line := []Span{{Text: "Checks: ", Tone: ToneMuted}}
	if len(failing) > 0 {
		line = append(line, Span{Text: checksGlyph(forge.ChecksFailing) + " failing " + strings.Join(failing, ", ") + " · ", Tone: ToneBad})
	}
	if counts[forge.ChecksPending] > 0 {
		line = append(line, Span{Text: strconv.Itoa(counts[forge.ChecksPending]) + " pending · ", Tone: ToneWarn})
	}
	return append(line, Span{Text: strconv.Itoa(counts[forge.ChecksPassing]) + " passing", Tone: ToneGood})
}

// diffBody is the current tab's diff as drawn, on the two tabs that have one.
func (v *reviewsView) diffBody() (filesBody, bool) {
	page := v.page
	detail := v.cache.details[page.key()]
	if detail == nil {
		return filesBody{}, false
	}
	switch page.tab {
	case tabBrief:
		return v.landingBody(page.width), true
	case tabFiles:
		return filesLines(detail, page.drafts, page.selected, page.width), true
	}
	return filesBody{}, false
}

// diffTab is the tab the file and draft keys move on: the one shown when it
// has a diff, else Files changed.
func (v *reviewsView) diffTab() prTab {
	if v.page.tab == tabBrief {
		return tabBrief
	}
	return tabFiles
}

// reviewQA is one question the operator asked from the review page.
type reviewQA struct {
	question  string
	sessionID string
	asked     time.Time
	answer    string
	failed    string
	// elsewhere is set when the session's CLI keeps no transcript the board
	// reads, so the answer is only in its chat.
	elsewhere bool
}

// reviewAnswerPatience is how long the page waits for an answer before it
// says to look in the chat instead.
const reviewAnswerPatience = 10 * time.Minute

const reviewAnswerPoll = 2 * time.Second

type reviewAnswerTickMsg struct{}

type reviewAnswerMsg struct {
	pr       string
	question string
	answer   string
}

func reviewPRName(r store.ReviewRequest) string {
	return r.Repo + "#" + strconv.Itoa(r.Number)
}

// openAsk opens the ask box on the page.
func (m *Model) openAsk() {
	if page := m.reviewPage(); page != nil {
		page.compose = &draftCompose{ask: true}
	}
}

// askReviewSession sends question to r's review session, warm or started
// for it, without leaving the page. The answer is read back from the
// session's transcript and shown under the briefing.
func (m *Model) askReviewSession(page *prPage, question string) tea.Cmd {
	if question == "" {
		m.errBar.text = "an empty question was not asked"
		return nil
	}
	r := m.queuedReview(page.review)
	text := "Question from the review page about " + r.URL + ", answered in plain prose in your reply, briefly, changing nothing: " + question
	qa := &reviewQA{question: question, asked: time.Now()}
	var cmd tea.Cmd
	if sess, _ := m.reviewSession(r); sess != nil && m.askable(*sess) {
		qa.sessionID = sess.ID
		cmd = m.sendSentence(*sess, text, "a question", true, false)
		if cmd == nil {
			qa.failed = m.errBar.text
		}
	} else if tool, model, err := m.reviewTool(); err != nil {
		qa.failed = err.Error()
	} else {
		r.HeadSHA = m.reviewHead(r)
		id, err := m.launchReviewWith(r, tool, model, text)
		if err != nil {
			logging.Warn("review session not started for a question", "repo", r.Repo, "number", r.Number, logging.Err(err))
			qa.failed = err.Error()
		} else {
			qa.sessionID = id
			_, cmd = m.setReviewState(r, store.ReviewStarted, id)
		}
	}
	cache := &m.reviewsPR().cache
	if cache.asks == nil {
		cache.asks = map[string][]*reviewQA{}
	}
	name := reviewPRName(r)
	cache.asks[name] = append(cache.asks[name], qa)
	if qa.failed != "" {
		return cmd
	}
	return tea.Batch(cmd, m.armAnswerPoll())
}

func (m *Model) armAnswerPoll() tea.Cmd {
	cache := &m.reviewsPR().cache
	if cache.polling {
		return nil
	}
	cache.polling = true
	return tea.Tick(reviewAnswerPoll, func(time.Time) tea.Msg { return reviewAnswerTickMsg{} })
}

// pollReviewAnswers reads, off the loop, the transcript of each session
// with a question waiting whose turn has ended.
func (m *Model) pollReviewAnswers() tea.Cmd {
	cache := &m.reviewsPR().cache
	cache.polling = false
	var cmds []tea.Cmd
	waiting := false
	for name, asks := range cache.asks {
		for _, qa := range asks {
			if qa.answer != "" || qa.failed != "" || qa.elsewhere {
				continue
			}
			if time.Since(qa.asked) > reviewAnswerPatience {
				qa.failed = "no answer read back in " + reviewAge(reviewAnswerPatience)
				continue
			}
			waiting = true
			sess, ok := m.sessionByID(qa.sessionID)
			if !ok || reviewSessionBusy(sess) {
				continue
			}
			if !reviewAnswerReadable(sess) {
				qa.elsewhere = true
				continue
			}
			session, question, pr := sess, qa.question, name
			cmds = append(cmds, func() tea.Msg {
				return reviewAnswerMsg{pr: pr, question: question, answer: reviewSessionAnswer(session, question)}
			})
		}
	}
	if waiting {
		cmds = append(cmds, m.armAnswerPoll())
	}
	return tea.Batch(cmds...)
}

func (m *Model) finishReviewAnswer(msg reviewAnswerMsg) {
	if msg.answer == "" {
		return
	}
	for _, qa := range m.reviewsPR().cache.asks[msg.pr] {
		if qa.question == msg.question && qa.answer == "" {
			qa.answer = msg.answer
			return
		}
	}
}

func reviewSessionBusy(sess store.Session) bool {
	switch sess.Status {
	case status.Starting, status.Working, status.Background, status.Delegating:
		return true
	}
	return false
}

// reviewAnswerReadable is whether the board reads sess's replies from a
// transcript. A seam, like reviewSessionAnswer, so tests need no transcript.
var reviewAnswerReadable = func(sess store.Session) bool {
	return sess.Tool == "claude" && sess.AgentSessionID != ""
}

// reviewSessionAnswer is sess's reply to question: its last prose turn, once
// the last prompt it read is the one that asked it.
var reviewSessionAnswer = defaultReviewSessionAnswer

func defaultReviewSessionAnswer(sess store.Session, question string) string {
	path := convo.TranscriptFor(convo.ClaudeHome(), sess.AgentSessionID, sess.Cwd)
	if path == "" {
		return ""
	}
	delta, err := convo.Since(path, 0)
	if err != nil {
		return ""
	}
	return answerTo(delta, question)
}

// answerTo is the reply that followed the latest prompt carrying question, so
// a second question asked before the first is answered cannot take its reply.
func answerTo(delta convo.Delta, question string) string {
	for i := len(delta.Prompts) - 1; i >= 0; i-- {
		if strings.Contains(delta.Prompts[i], question) {
			return delta.ReplyTo(i)
		}
	}
	return ""
}

// askLines is the questions asked from this page and their answers.
func (v *reviewsView) askLines(width int) [][]Span {
	m := v.m
	asks := v.cache.asks[reviewPRName(v.page.review)]
	hint := m.pressTo(keymap.ContextReviewPage, keymap.ReviewAsk, "ask the review session a question")
	if len(asks) == 0 {
		return [][]Span{{{Text: hint, Tone: ToneMuted}}}
	}
	var out [][]Span
	for _, qa := range asks {
		out = append(out, nil)
		for _, part := range textfmt.Wrap("You asked: "+cleanText(qa.question), max(width, 1)) {
			out = append(out, []Span{{Text: part, Tone: ToneAccent, Bold: true}})
		}
		chat := m.tightCap(keymap.ContextReviewPage, keymap.ReviewStart)
		switch {
		case qa.answer != "":
			out = append(out, bodyLines(cleanText(qa.answer), "  ", width)...)
		case qa.failed != "":
			for _, part := range textfmt.Wrap("Not answered here: "+qa.failed+" · its chat ("+chat+") may say more", max(width, 1)) {
				out = append(out, []Span{{Text: part, Tone: ToneBad}})
			}
		case qa.elsewhere:
			out = append(out, []Span{{Text: "The answer is in the review chat (" + chat + "); this CLI's replies are not read back here", Tone: ToneMuted}})
		default:
			out = append(out, []Span{{Text: "The review session is answering…", Tone: ToneMuted}})
		}
	}
	return append(out, []Span{{Text: hint, Tone: ToneMuted}})
}
