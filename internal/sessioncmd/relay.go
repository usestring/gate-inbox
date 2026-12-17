package sessioncmd

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// Whose answer an answer is.
//
// Claude Code gives its auto-mode classifier an AskUserQuestion answer as the
// user's own input, so an answer a parent keys into its child reads there as
// the child's user approving whatever the question asked. Nothing here asks
// the child to trust Gate Inbox; it only narrows what a parent can key and
// records what it did key:
//
//   - every answer a parent keys is written to the dialog_answers ledger
//     before the first keystroke, as the parent's own (agent) or as the
//     user's, relayed;
//   - relayed means the parent's own transcript holds an AskUserQuestion with
//     the child's question and options word for word, answered after the child
//     asked, with this same answer; that answer is spent once, and one Gate
//     Inbox typed into the parent is not its user's;
//   - a child question headed Approval is the child asking for its user's
//     approval, so only a relayed answer is keyed into it.
//
// The child's PostToolUse hook reads the ledger back (see HookAskAnswered).
// docs/dialog-relay-threat-model.md has what each dialog kind admits and why.
// The same ledger spends an answer relayed by message (attest.go), and
// docs/parent-channel.md holds that channel's threat model.

var (
	errApprovalNeedsRelay = errors.New("this is the child asking for your user's approval; put it to your " +
		"user verbatim with your own question tool (same header, question and options) and answer with " +
		"relay: true")
	errRelayRefused = errors.New("relay refused")
)

// answerGuard is what a parent's answer is checked against and recorded in,
// before any key reaches the child.
type answerGuard struct {
	sessions *Sessions
	store    *store.Store
	caller   store.Session
	target   store.Session
	relay    bool
	call     convo.AskCall
	haveCall bool
	rows     []int64
	// watching is set once the keys go through watch, and sent once any of
	// them reaches the child.
	watching, sent bool
}

func (s *Sessions) guard(st *store.Store, caller, target store.Session, relay bool) *answerGuard {
	g := &answerGuard{sessions: s, store: st, caller: caller, target: target, relay: relay}
	if call, ok := asks.Pending(s.askTarget(target)); ok {
		g.call = convo.AskCall{ToolUseID: call.ID, Questions: call.Questions, AskedAt: call.AskedAt}
		g.haveCall = len(call.Questions) > 0
	}
	return g
}

// pendingStrings is what the child's one unresolved tool call was given, from
// its transcript, for reading a permission prompt's wrapped block back
// exactly (dialog.Screen.WithExact).
func (g *answerGuard) pendingStrings() []string {
	if g == nil {
		return nil
	}
	return g.sessions.pendingToolStrings(g.target)
}

// pendingToolStrings is what target's one unresolved tool call was given:
// from its transcript, and from the call its pi extension's permission dialog
// is asking about.
func (s *Sessions) pendingToolStrings(target store.Session) []string {
	var out []string
	if path := s.transcriptOf(target); path != "" {
		out = convo.PendingToolStrings(path)
	}
	if pending, ok := hooks.NewManager(s.configDir).ReadPiPermission(target.ID); ok {
		out = append(out, pending.Block)
	}
	return out
}

// recorder reads the child's own record of the answers its pending call
// returned, or is nil when there is no call to read one for.
func (g *answerGuard) recorder() func() (map[string]string, bool) {
	if g == nil || !g.haveCall || g.call.ToolUseID == "" {
		return nil
	}
	path, id := g.sessions.transcriptOf(g.target), g.call.ToolUseID
	if path == "" {
		return nil
	}
	return func() (map[string]string, bool) { return convo.AnswersTo(path, id) }
}

// pendingCall is the AskUserQuestion call target's dialog is showing, from
// its transcript or, while the transcript does not hold it yet, from what
// its ask-pending hook saved.
func (s *Sessions) pendingCall(target store.Session) (convo.AskCall, bool) {
	return convo.PendingAskFile(s.transcriptOf(target), hooks.NewManager(s.configDir).PendingAskFile(target.ID))
}

func (s *Sessions) transcriptOf(sess store.Session) string {
	if sess.AgentSessionID == "" {
		return ""
	}
	return convo.TranscriptFor(s.claudeHome, sess.AgentSessionID, sess.Cwd)
}

// plannedAnswer is one answer about to be keyed: the 0-based index of the
// question it answers, or -1 when that cannot be told, and the answer.
type plannedAnswer struct {
	index  int
	answer string
}

// admit checks every planned answer and writes its ledger row, pending. It
// runs before the first keystroke; an error keys nothing. screen is the
// dialog's questions as read off the pane, used for headers when the
// child's transcript cannot be read.
func (g *answerGuard) admit(planned []plannedAnswer, screen []dialog.Question) error {
	type row struct {
		question convo.AskQuestion
		answer   string
		evidence string
	}
	rows := make([]row, 0, len(planned))
	for _, p := range planned {
		question, known := g.question(p.index, screen)
		if dialog.IsApproval(question.Header) && !g.relay {
			return errApprovalNeedsRelay
		}
		if err := checkFreeForm(question, p.answer); err != nil {
			return err
		}
		r := row{question: question, answer: p.answer}
		if g.relay {
			var (
				evidence string
				err      error
			)
			switch {
			case known && g.haveCall:
				evidence, err = g.verify(question, p.answer)
			case question.Question != "" && len(question.Options) > 0:
				// No transcript to read the child's call from (a Codex child, or
				// one whose transcript moved): its screen spells the question and
				// the options, and the time it stopped stands in for when it asked.
				evidence, err = g.evidence(g.since(), questionHash(question),
					func(q convo.AskQuestion) bool { return sameAsk(q, question) },
					func(given string) bool { return sameAnswer(given, p.answer, question.MultiSelect) },
					p.answer,
					"no dialog of yours asks the child's question with its options word for word; put it to "+
						"your user verbatim (same question and options) and relay what they choose")
			default:
				return fmt.Errorf("%w: neither session %s's transcript nor its screen shows the question in full, "+
					"so there is nothing to match your user's answer against; call read_session on it and answer "+
					"again once the question is on its screen", errRelayRefused, g.target.ID)
			}
			if err != nil {
				return err
			}
			r.evidence = evidence
		}
		rows = append(rows, r)
	}
	mode := store.AnswerByAgent
	if g.relay {
		mode = store.AnswerRelayedUser
	}
	for _, r := range rows {
		id, err := g.store.RecordAnswer(store.DialogAnswer{
			TargetSession:     g.target.ID,
			TargetToolUseID:   g.call.ToolUseID,
			QuestionHash:      questionHash(r.question),
			Answer:            r.answer,
			BySession:         g.caller.ID,
			Mode:              mode,
			EvidenceToolUseID: r.evidence,
		})
		if errors.Is(err, store.ErrEvidenceUsed) {
			g.finish(errRelayRefused)
			return fmt.Errorf("%w: your user's answer to that question has already been relayed once; "+
				"ask them again", errRelayRefused)
		}
		if err != nil {
			g.finish(err)
			return fmt.Errorf("cannot record the answer before keying it, so nothing was keyed: %w", err)
		}
		g.rows = append(g.rows, id)
	}
	return nil
}

// finish marks the rows admit wrote as keyed, or failed when err is set.
func (g *answerGuard) finish(err error) {
	if g == nil {
		return
	}
	state := store.AnswerKeyed
	if err != nil {
		state = store.AnswerFailed
	}
	for _, id := range g.rows {
		if g.nothingSent(err) || isNotSubmitted(err) {
			if releaseErr := g.store.ReleaseAnswer(id); releaseErr != nil {
				logging.Warn("could not release an unkeyed dialog answer", "id", id, "err", releaseErr)
			}
			continue
		}
		if markErr := g.store.MarkAnswer(id, state); markErr != nil {
			logging.Warn("could not mark a dialog answer", "id", id, "err", markErr)
		}
	}
	g.rows = nil
}

// A failed answer keeps the user's answer spent, because some of its keys may
// have reached the child. The check is whether any key did, not whether the
// error says none did -- except a several-question answer refused at the
// Submit page, whose keys reached only tabs that Submit never sent
// (notSubmitted). Marking each refusal by hand missed the ones that
// refuse a typed answer before the first key: no free-text row to type into,
// a multi-select given text, a tick naming no option. Each left the answer
// spent with nothing typed, so the parent's corrected relay was refused as
// already relayed and the user was asked the same question again.

// watch returns pane with every key sent through it noted on g, so finish can
// tell an answer that never reached the child from one that partly did.
func (g *answerGuard) watch(pane dialogPane) dialogPane {
	if g == nil {
		return pane
	}
	g.watching = true
	return sentPane{pane, &g.sent}
}

// nothingSent reports whether err ended an answer before any of its keys
// reached the child.
func (g *answerGuard) nothingSent(err error) bool {
	return errors.Is(err, errNothingKeyed) || (err != nil && g.watching && !g.sent)
}

// sentPane is a dialogPane that notes when a key or text is sent through it.
type sentPane struct {
	pane dialogPane
	sent *bool
}

func (p sentPane) Capture() (string, error) { return p.pane.Capture() }

func (p sentPane) Keys(keys ...string) error {
	*p.sent = true
	return p.pane.Keys(keys...)
}

func (p sentPane) Type(text string) error {
	*p.sent = true
	return p.pane.Type(text)
}

// Recorded passes the child's own record through, so confirmEcho still reads
// it on a watched pane.
func (p sentPane) Recorded() (map[string]string, bool) {
	if recorded, ok := p.pane.(recordedPane); ok {
		return recorded.Recorded()
	}
	return nil, false
}

// question is the child's question at index, from its transcript when that
// can be read and from the screen otherwise. known says it came from the
// transcript.
func (g *answerGuard) question(index int, screen []dialog.Question) (convo.AskQuestion, bool) {
	if index >= 0 && g.haveCall && index < len(g.call.Questions) {
		return g.call.Questions[index], true
	}
	if index >= 0 && index < len(screen) {
		asked := convo.AskQuestion{Header: screen[index].Header, Question: screen[index].Question,
			MultiSelect: screen[index].MultiSelect}
		for _, option := range screen[index].Options {
			asked.Options = append(asked.Options, convo.AskOption{Label: option.Label})
		}
		return asked, false
	}
	if index < 0 && g.haveCall && len(g.call.Questions) == 1 {
		return g.call.Questions[0], true
	}
	return convo.AskQuestion{}, false
}

// verify finds the parent's own dialog that settles the child's question
// with answer, and returns its tool_use id.
func (g *answerGuard) verify(child convo.AskQuestion, answer string) (string, error) {
	if g.call.AskedAt.IsZero() {
		return "", fmt.Errorf("%w: the child's question carries no time, so your user's answer cannot be shown "+
			"to come after it", errRelayRefused)
	}
	return g.evidence(g.call.AskedAt, questionHash(child),
		func(q convo.AskQuestion) bool { return sameAsk(q, child) },
		func(given string) bool { return sameAnswer(given, answer, child.MultiSelect) },
		answer,
		"no dialog of yours asks the child's question with its options word for word; put it to "+
			"your user verbatim (same question and options) and relay what they choose")
}

// evidence finds, newest first, the parent's own answered dialog asking a
// question matches accepts whose answer accepts takes, answered after since,
// not already relayed for hash, and not typed into the parent by an agent.
// It returns that dialog's tool_use id, or the most telling reason none
// qualifies; missing is the reason when no question matches at all.
func (g *answerGuard) evidence(since time.Time, hash string, matches func(convo.AskQuestion) bool,
	accepts func(given string) bool, answer, missing string) (string, error) {
	refuse := func(format string, args ...any) (string, error) {
		return "", fmt.Errorf("%w: "+format, append([]any{errRelayRefused}, args...)...)
	}
	if !asks.Located(g.sessions.askTarget(g.caller)) {
		return refuse("this session's own transcript cannot be found, so there is no dialog of your user's to match")
	}
	answered, err := asks.AnsweredSince(g.sessions.askTarget(g.caller), time.Time{})
	if err != nil {
		return refuse("cannot read this session's own transcript: %v", err)
	}
	var reason string
	note := func(r string) {
		if reason == "" {
			reason = r
		}
	}
	for i := len(answered) - 1; i >= 0; i-- {
		ask := answered[i]
		for _, q := range ask.Questions {
			if !matches(q) {
				continue
			}
			given, ok := answerFor(ask.Answers, q.Question)
			switch {
			case !ok:
				note("your dialog asking it holds no answer to it")
			case !ask.AnsweredAt.After(since):
				note("your user answered that question before the child asked it; ask them again")
			case !accepts(given):
				note(fmt.Sprintf("your user answered %q, not %q", given, answer))
			default:
				used, err := g.store.EvidenceUsed(ask.ToolUseID, hash)
				if err != nil {
					return refuse("cannot read the answer ledger: %v", err)
				}
				if used {
					note("your user's answer to that question has already been relayed once; ask them again")
					continue
				}
				typed, err := g.store.AgentAnswered(g.caller.ID, ask.ToolUseID)
				if err != nil {
					return refuse("cannot read the answer ledger: %v", err)
				}
				if typed {
					note("that answer in your own dialog was typed by the session that spawned you, " +
						"not by your user")
					continue
				}
				return ask.ToolUseID, nil
			}
		}
	}
	if reason == "" {
		reason = missing
	}
	return refuse("%s", reason)
}

// sameAnswer is the user's answer and the one being keyed matching: as
// words, or for a multi-select as the same set of labels in any order.
func sameAnswer(given, answer string, multi bool) bool {
	if normalise(given) == normalise(answer) {
		return true
	}
	if !multi {
		return false
	}
	split := func(text string) []string {
		var out []string
		for _, part := range strings.Split(text, ",") {
			if part = normalise(part); part != "" {
				out = append(out, strings.ToLower(part))
			}
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(split(given), split(answer))
}

func answerFor(answers map[string]string, question string) (string, bool) {
	if given, ok := answers[question]; ok {
		return given, true
	}
	for key, given := range answers {
		if normalise(key) == normalise(question) {
			return given, true
		}
	}
	return "", false
}

// checkFreeForm refuses an answer a text or number question cannot take,
// before any key is sent: a number outside its range or between its steps,
// or one of the rows a relayed text question stands in for the answer with.
func checkFreeForm(question convo.AskQuestion, answer string) error {
	if !question.FreeForm() {
		return nil
	}
	if question.AnswerKind() == convo.KindText && convo.IsTypingRow(answer) {
		return fmt.Errorf("%q asks for text, and %q is the row that points at the free-text box, not an answer: "+
			"give the words your user typed", question.Question, strings.TrimSpace(answer))
	}
	return question.CheckAnswer(answer)
}

// sameAsk is the parent's question and the child's matching word for word,
// ignoring only how whitespace runs: text, options in order, multi-select.
// A text or number question matches the same question of its kind and
// range, or the choice question relayask puts it as (convo.AsChoice), which
// is what a parent's AskUserQuestion on either schema can ask.
func sameAsk(a, b convo.AskQuestion) bool {
	if a.FreeForm() || b.FreeForm() {
		if a.AnswerKind() == b.AnswerKind() {
			return normalise(a.Question) == normalise(b.Question) && sameRange(a, b)
		}
		if choice, ok := a.AsChoice(); ok {
			a = choice
		}
		if choice, ok := b.AsChoice(); ok {
			b = choice
		}
	}
	if normalise(a.Question) != normalise(b.Question) || a.MultiSelect != b.MultiSelect ||
		len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		if normalise(a.Options[i].Label) != normalise(b.Options[i].Label) {
			return false
		}
	}
	return true
}

// sameRange is two number questions' Min, Max and Step agreeing; text and
// choice questions have none, so they agree.
func sameRange(a, b convo.AskQuestion) bool {
	same := func(x, y *float64) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return same(a.Min, b.Min) && same(a.Max, b.Max) && same(a.Step, b.Step)
}

func normalise(text string) string { return strings.Join(strings.Fields(text), " ") }

func questionHash(q convo.AskQuestion) string {
	sum := sha256.New()
	sum.Write([]byte(normalise(q.Question)))
	for _, option := range q.Options {
		sum.Write([]byte{0})
		sum.Write([]byte(normalise(option.Label)))
	}
	return hex.EncodeToString(sum.Sum(nil))
}
