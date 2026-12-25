package ui

import (
	"os"
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/codexq"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tracing"
)

// A key that might answer a session only arms a pending landing. The session
// is handed over once the agent is seen to have taken the answer, never on
// the strength of the key alone.
//
// Reading "done with this one" out of the keystroke was a guess, and every
// wrong guess cost the operator a session: Enter on /model opened a picker on
// a pane the drain had already walked away from, Enter on a stepper question
// moved the stepper along, and a declined permission left the agent stopped
// with nobody watching it. What the agent does next is not a guess. Claude's
// hooks log UserPromptSubmit for a prompt it took, its transcript and
// Codex's rollout identify the call whose answer arrived or record the typed
// message, and a pane that had a dialog up and now shows the agent working has
// had the dialog answered. So the key snapshots where each of those stood, and
// a short run of looks decides.
//
// No evidence inside the window means the operator stays where they are,
// which is the cheap mistake: they press § themselves. Evidence that the
// answer was turned down, or that a fresh dialog came up, keeps them there
// too.
//
// Enter in a composer is the exception: it moves the drain on immediately,
// and a refused or unseen submission returns to the queue. Dialog answers
// always wait for evidence, because Enter can open another input step.

// landingWindow is how long an answer has to show up. The hooks land within
// a few hundred milliseconds of the key; the rest is room for a transcript
// write or a pane repaint on a loaded machine.
const landingWindow = 2500 * time.Millisecond

// landingTick paces the looks. Each is a stat and a short read per source,
// plus one capture when the pane is a source.
var landingTick = 150 * time.Millisecond

type landingVerdict int

const (
	landingPending landingVerdict = iota
	// landingSeen is evidence the agent took the answer.
	landingSeen
	// landingRefused is evidence it did not: the call was declined, the turn
	// interrupted, or another dialog came up.
	landingRefused
)

// pendingLanding is an answer the board is waiting to see land. There is at
// most one per session: a later answer to the same session replaces it. Other
// sessions keep theirs, since a snippet or a prompt sent from the list to one
// row is followed by the next row well inside the window.
type pendingLanding struct {
	inboxID int64
	// gen tells this pending from the ones it replaced, so a look still in
	// flight for an older key cannot decide the newer one.
	gen      int
	sess     store.Session
	via      extension.OperatorVia
	text     string
	armed    time.Time
	deadline time.Time
	// handOver is whether landing should also move the drain on. It is read
	// when the key is pressed and cleared by anything that says the operator
	// is not done: another key into the pane, or leaving.
	handOver bool
	// early is set when the drain already moved on at the key itself; see
	// handOverOnEnter.
	early bool
	probe *landingProbe
	// The next look may still be mutating probe when a poll records the answer.
	observed landingProbe
	// probing is a held snippet's new baseline, still being taken.
	probing *heldProbe
}

// landingCheckMsg is one look's verdict.
type landingCheckMsg struct {
	id      string
	gen     int
	verdict landingVerdict
	probe   *landingProbe
}

// landingProbe holds where each source stood when the key was pressed. Only
// the chain of looks for one pending touches it, one look at a time, so it
// needs no lock.
type landingProbe struct {
	// dialog is whether the key answered a dialog rather than a composer
	// line. The two land differently: a prompt as UserPromptSubmit and a
	// typed message, a dialog as a tool result or the agent going back to
	// work.
	dialog bool
	toolID string

	hooks      *hooks.Manager
	hookID     string
	hookOffset int64

	transcript       string
	transcriptOffset int64
	transcriptFile   os.FileInfo

	rollout          string
	rolloutOffset    int64
	rolloutFile      os.FileInfo
	rolloutQuestions *codexq.Tracker

	// paneWorking reports the pane showing the agent at work. It is nil
	// where the pane cannot confirm: a composer with live hooks, or a pane
	// that already read working before the key.
	paneWorking func() bool

	// What the looks cost and which source decided, for recordLanding.
	looks    int
	lookTime time.Duration
	lookMax  time.Duration
	decided  string
}

// sources names the evidence this probe watches, so a landing that timed out
// can be told apart by what it was waiting on.
func (p *landingProbe) sources() string {
	var names []string
	if p.hooks != nil {
		names = append(names, "hooks")
	}
	if p.transcript != "" {
		names = append(names, "transcript")
	}
	if p.rollout != "" {
		names = append(names, "rollout")
	}
	if p.paneWorking != nil {
		names = append(names, "pane")
	}
	return strings.Join(names, ",")
}

// look reads each source once. A matched refusal wins over completion; an
// anonymous hook boundary only rules out the pane fallback. A matched result
// can precede the next question's waiting hook in the same look.
func (p *landingProbe) look() landingVerdict {
	started := time.Now()
	verdict, by := p.lookOnce()
	took := time.Since(started)
	p.looks++
	p.lookTime += took
	p.lookMax = max(p.lookMax, took)
	if verdict != landingPending {
		p.decided = by
	}
	return verdict
}

// lookOnce is one look, naming the source behind a verdict.
func (p *landingProbe) lookOnce() (landingVerdict, string) {
	if landingSourceChanged(p.transcript, p.transcriptFile, p.transcriptOffset) ||
		landingSourceChanged(p.rollout, p.rolloutFile, p.rolloutOffset) {
		return landingRefused, "source-replaced"
	}
	seen, refused, boundary := false, false, false
	seenBy, refusedBy := "", ""
	mark := func(by *string, hit bool, name string) {
		if hit && *by == "" {
			*by = name
		}
	}
	if p.hooks != nil {
		if events, next, ok := p.hooks.Events(p.hookID, p.hookOffset); ok {
			p.hookOffset = next
			s, r := p.hookVerdict(events)
			seen, boundary = seen || s, boundary || r
			mark(&seenBy, s, "hooks")
		}
	}
	if p.transcript != "" {
		if delta, err := convo.Since(p.transcript, p.transcriptOffset); err == nil {
			if delta.Rewound {
				return landingRefused, "transcript-rewound"
			}
			p.transcriptOffset = delta.Next
			s, r := p.transcriptVerdict(delta)
			seen, refused = seen || s, refused || r
			mark(&seenBy, s, "transcript")
			mark(&refusedBy, r, "transcript")
		}
	}
	if p.rollout != "" {
		if p.rolloutQuestions != nil {
			if questions, err := p.rolloutQuestions.Update(p.rollout); err == nil {
				for _, q := range questions {
					if p.toolID != "" && q.CallID == p.toolID {
						answered := q.State == codexq.Answered
						lapsed := q.State == codexq.Expired || q.State == codexq.Superseded
						seen, refused = seen || answered, refused || lapsed
						mark(&seenBy, answered, "rollout")
						mark(&refusedBy, lapsed, "rollout")
					}
				}
				p.rolloutOffset = fileSize(p.rollout)
			}
		} else if !p.dialog {
			if act, err := codexq.Since(p.rollout, p.rolloutOffset); err == nil {
				p.rolloutOffset = act.Next
				seen = seen || act.UserMessage
				mark(&seenBy, act.UserMessage, "rollout")
			}
		}
	}
	switch {
	case refused:
		return landingRefused, refusedBy
	case seen:
		return landingSeen, seenBy
	case boundary:
		return landingRefused, "hooks-boundary"
	case p.paneWorking != nil && p.paneWorking():
		return landingSeen, "pane"
	}
	return landingPending, ""
}

// A composer key lands only on UserPromptSubmit. A built-in command such as
// /model is not a prompt to the agent, so it never lands and the drain stays
// on the picker it opens. Hooks carry no tool ID, so background calls cannot
// confirm a dialog answer; a wait or stop only closes its fallback window.
func (p *landingProbe) hookVerdict(events []hooks.Event) (seen, refused bool) {
	for _, ev := range events {
		if !p.dialog {
			if ev.Name == "UserPromptSubmit" {
				return true, false
			}
			continue
		}
		switch {
		case ev.State == status.Waiting, ev.State == status.Finished, ev.State == status.Errored:
			return false, true
		}
	}
	return false, false
}

// interruptedMark opens the user record Claude Code writes when a turn or a
// tool call is interrupted from its pane.
const interruptedMark = "[Request interrupted by user"

func (p *landingProbe) transcriptVerdict(delta convo.Delta) (seen, refused bool) {
	for _, prompt := range delta.Prompts {
		if strings.HasPrefix(prompt, interruptedMark) {
			return false, true
		}
	}
	for _, result := range delta.Results {
		if !p.dialog || p.toolID == "" || result.ToolUseID != p.toolID {
			continue
		}
		if result.Rejected {
			return false, true
		}
		seen = true
	}
	if p.dialog {
		return seen, false
	}
	return len(delta.Prompts) > 0, false
}

// armLanding starts waiting on an answer about to be sent to sess. dialog is
// whether a dialog was up for it to answer, read before the key moved
// anything, and it must be called before the send so every offset it takes
// is from before anything the answer caused.
func (m *Model) armLanding(sess store.Session, started time.Time, via extension.OperatorVia, text string, dialog, handOver bool, pane string) tea.Cmd {
	m.landingGen++
	if m.landings == nil {
		m.landings = map[string]*pendingLanding{}
	}
	now := time.Now()
	pending := &pendingLanding{
		gen:      m.landingGen,
		sess:     sess,
		via:      via,
		text:     text,
		armed:    started,
		deadline: now.Add(landingWindow),
		handOver: handOver,
		probe:    m.landingProbeFor(sess, dialog, pane),
	}
	pending.observed = *pending.probe
	if previous := m.landings[sess.ID]; previous != nil {
		recordLanding(previous, "replaced")
		m.dropLanding(sess.ID)
	}
	m.landings[sess.ID] = pending
	delete(m.unseenAnswers, sess.ID)
	return landingLook(sess.ID, pending)
}

// dropLanding forgets the answer pending for a session: the send it was
// armed for failed, or it has been decided.
func (m *Model) dropLanding(id string) {
	if pending := m.landings[id]; pending != nil && pending.inboxID != 0 {
		inboxID := pending.inboxID
		if err := m.queueWrite(func(st *store.Store) error { return st.ForgetHeldSnippet(inboxID) }); err != nil {
			m.errBar.text = err.Error()
		}
	}
	delete(m.landings, id)
	delete(m.unseenAnswers, id)
}

// landingProbeFor snapshots the sources sess's tool offers.
//
// A hookless session is one the poller has found reading its pane because
// nothing is writing its hook file -- an adopted pane whose agent never
// carried the manager's hook flag, most often. Its tool may still be
// configured for claude-hooks, but arming that source would take the pane
// fallback off a submit nothing will ever write an event for, and a composer
// key into it would never be seen to land. So the dead source is left out and
// the pane answers, exactly as it does for a tool whose rules carry no hooks.
func (m *Model) landingProbeFor(sess store.Session, dialog bool, pane string) *landingProbe {
	return m.landingSourcesFor(sess, m.landingLocator).probe(dialog, pane)
}

// landingSources is what building a landing probe reads off the model. It is
// taken on the loop, so the probe's own file reads, and the capture it is
// built from, can run where they do not hold the board.
type landingSources struct {
	sess   store.Session
	engine *status.Engine
	driver *tmux.Driver
	// hooks is nil when the session's hook file is not a source.
	hooks  *hooks.Manager
	format string
	// locator caches what it finds without a lock, so a probe built off the
	// loop needs one no other goroutine uses.
	locator *search.Locator
}

// ownLocator is a locator with shared's roots and none of its cache, for a
// probe built off the loop.
func ownLocator(shared *search.Locator) *search.Locator {
	if shared == nil {
		return nil
	}
	own := search.NewLocator(shared.ClaudeHome, shared.CodexRoot)
	own.Pi, own.Omp = shared.Pi, shared.Omp
	return own
}

func (m *Model) landingSourcesFor(sess store.Session, locator *search.Locator) landingSources {
	sources := landingSources{
		sess:    sess,
		engine:  m.engine,
		driver:  m.tmux,
		format:  historyToolFormats(m.cfg)[sess.Tool],
		locator: locator,
	}
	if m.hooks != nil && m.poller != nil && hooks.FileStatus(m.poller.statusSources[sess.Tool]) && !m.isHookless(sess) {
		sources.hooks = m.hooks
	}
	return sources
}

func (s landingSources) probe(dialog bool, pane string) *landingProbe {
	sess := s.sess
	p := &landingProbe{dialog: dialog}
	tool := sess.Tool
	// An adopted pane can switch CLIs between discovery scans. Its saved
	// hooks and conversation still belong to the previous CLI.
	if sess.TmuxSocket != "" && tool != "opencode" && s.engine != nil && openCodeComposerVisible(s.engine, pane) {
		tool = "opencode"
	}
	sameTool := tool == sess.Tool
	if sameTool && s.hooks != nil {
		p.hooks, p.hookID = s.hooks, sess.ID
		p.hookOffset = fileSize(s.hooks.StatusFile(sess.ID))
	}
	format := s.format
	// Older adopted Codex rows can carry a directory-and-time guess. Such a
	// rollout cannot confirm this pane's answer, even if it receives a message.
	boundSource := sameTool && (format == search.ToolClaude || (format == search.ToolCodex && sess.TmuxSocket == ""))
	if s.locator != nil && boundSource {
		if target, ok := s.locator.Target(sess.ID, format, sess.Cwd, sess.AgentSessionID); ok {
			if format == search.ToolClaude {
				p.transcript, p.transcriptOffset = target.Path, fileSize(target.Path)
				if dialog {
					if name, ok := landingToolName(pane); ok {
						if id, next, err := convo.PendingTool(target.Path, name); err == nil {
							p.toolID, p.transcriptOffset = id, next
						}
					}
				}
				p.transcriptFile, _ = os.Stat(target.Path)
			} else {
				p.rollout, p.rolloutOffset = target.Path, fileSize(target.Path)
				if dialog && landingCodexQuestion(pane) {
					p.rolloutQuestions = &codexq.Tracker{}
					if questions, err := p.rolloutQuestions.Update(target.Path); err == nil {
						for _, q := range questions {
							if q.CallID == "" || q.State != codexq.Outstanding || q.Async {
								continue
							}
							if p.toolID != "" {
								p.toolID = ""
								break
							}
							p.toolID = q.CallID
						}
					}
				}
				p.rolloutFile, _ = os.Stat(target.Path)
			}
		}
	}
	// The pane is the fallback source. A dialog that gives way to the agent
	// working has been answered however long the call it allowed then runs,
	// which the transcript and rollout only report once the call ends. On
	// a composer without live hooks it also covers a stale conversation
	// binding. Only a change from a fresh pre-send capture counts: an older
	// preview may predate work that had already started before this key.
	if (dialog || p.hooks == nil) && pane != "" && s.driver != nil && s.engine != nil && !paneAnswered(s.engine, tool, pane, dialog) {
		driver, engine, id := s.driver, s.engine, sess.ID
		p.paneWorking = func() bool {
			pane, err := driver.CapturePane(id)
			if err != nil || (!sameTool && !openCodeComposerVisible(engine, pane)) {
				return false
			}
			return paneAnswered(engine, tool, pane, dialog)
		}
	}
	return p
}

var openCodeHomeVersion = regexp.MustCompile(`^ {2,}\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.+-]+)?$`)

func openCodeComposerVisible(engine *status.Engine, pane string) bool {
	screen := strings.TrimSpace(ansi.Strip(pane))
	if lastRow := strings.LastIndexByte(screen, '\n'); lastRow >= 0 && openCodeHomeVersion.MatchString(screen[lastRow+1:]) {
		screen = strings.TrimSpace(screen[:lastRow])
	}
	rows := strings.Split(screen, "\n")
	if len(rows) < 3 {
		return false
	}
	composer, divider, footer := rows[len(rows)-3], rows[len(rows)-2], rows[len(rows)-1]
	_, input := engine.InputPrefix("opencode", composer)
	beforeDivider, cutoff := engine.ActivityRegion("opencode", divider)
	return input && cutoff && beforeDivider == "" && strings.Contains(footer, "ctrl+p commands")
}

// paneAnswered reports the pane showing the agent at work after an answer --
// or, for an opencode dialog, already at rest from the turn the answer
// started. opencode can answer a question and finish its next turn inside
// one look: the dialog is gone and the finished-turn row is drawn by the
// time the next capture lands. Reading only Working missed that, so the
// answer timed out on a session that had plainly taken it, and the drain
// stayed put. A key that did nothing leaves the dialog up, and a form step
// (a toggle, a saved custom answer, the next field) leaves it up too, so
// neither reads as answered.
func paneAnswered(engine *status.Engine, tool, pane string, dialog bool) bool {
	text := ansi.Strip(pane)
	if paneHasDialog(tool, text) {
		return false
	}
	if engine.ViewportDisplaced(tool, text) {
		return false
	}
	state, matched := engine.Match(tool, text)
	if !matched {
		return false
	}
	if state == status.Working {
		return true
	}
	return dialog && tool == "opencode" && state == status.Finished
}

func paneHasDialog(tool, pane string) bool {
	if _, up := dialog.ReadQuestions(tool, pane, nil); up {
		return true
	}
	if _, up := dialog.ReadScreenFor(tool, pane); up {
		return true
	}
	return dialog.Standing(ansi.Strip(pane))
}

func landingToolName(pane string) (string, bool) {
	held, ok := dialog.Inspect(ansi.Strip(pane))
	if ok && held.Kind == dialog.KindAsk {
		return "AskUserQuestion", true
	}
	return "", ok && held.Kind == dialog.KindApproval
}

func landingCodexQuestion(pane string) bool {
	held, ok := dialog.Inspect(ansi.Strip(pane))
	return ok && held.Kind == dialog.KindCodexAsk
}

func landingSourceChanged(path string, before os.FileInfo, offset int64) bool {
	if path == "" || before == nil {
		return false
	}
	now, err := os.Stat(path)
	return err != nil || !os.SameFile(before, now) || now.Size() < offset
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// landingLook runs the first look immediately after the send, in the command's
// goroutine, off the event loop; the probe is the pending's own, and only
// this chain of looks touches it.
func landingLook(id string, pending *pendingLanding) tea.Cmd {
	probe, gen := pending.probe, pending.gen
	return func() tea.Msg {
		verdict := probe.look()
		observed := *probe
		return landingCheckMsg{id: id, gen: gen, verdict: verdict, probe: &observed}
	}
}

func landingCheck(id string, pending *pendingLanding) tea.Cmd {
	look := landingLook(id, pending)
	return tea.Tick(landingTick, func(time.Time) tea.Msg {
		return look()
	})
}

// keepLandingHere takes the handover off every pending answer: the operator
// has gone on typing into the session, or left it, so it is no longer the
// board's to move them off. The answers still count as sent once they land.
func (m *Model) keepLandingHere() {
	if err := m.queueWrite((*store.Store).KeepHeldSnippetsHere); err != nil {
		m.errBar.text = err.Error()
	}
	for _, pending := range m.heldSnippets {
		pending.handOver = false
	}
	for _, pending := range m.landings {
		pending.handOver = false
	}
	clear(m.unseenAnswers)
	clear(m.questionHandOvers)
}

// applyLandingCheck acts on one look.
func (m *Model) applyLandingCheck(msg landingCheckMsg) tea.Cmd {
	pending, ok := m.landings[msg.id]
	if !ok || msg.gen != pending.gen {
		return nil
	}
	if msg.probe != nil {
		pending.observed = *msg.probe
	}
	switch {
	case msg.verdict == landingSeen:
		m.dropLanding(msg.id)
		m.noteSettling(pending.sess, time.Now())
		recordLanding(pending, "seen")
		return m.answerLanded(*pending)
	case msg.verdict == landingRefused, !time.Now().Before(pending.deadline):
		m.dropLanding(msg.id)
		outcome := "timeout"
		if msg.verdict == landingRefused {
			outcome = "refused"
		}
		recordLanding(pending, outcome)
		if pending.early {
			// The drain left on the strength of the key; with no answer seen,
			// the session goes back in the queue now rather than a poll later.
			m.unmute(msg.id)
			return m.triagePickupCmd()
		}
		if pending.handOver {
			if m.unseenAnswers == nil {
				m.unseenAnswers = map[string]bool{}
			}
			m.unseenAnswers[msg.id] = true
		}
		return nil
	}
	return landingCheck(msg.id, pending)
}

// recordLanding records how an answer turned out, how long after the key
// the board could tell, which source told it and what the looks cost. Every
// answer is recorded, not only those the drain left early on: an operator
// held on a session until its answer lands waits exactly this long, and
// without it there is no saying whether that wait is the agent, the source
// the board read or the board's own looks.
func recordLanding(pending *pendingLanding, outcome string) {
	probe, ended := &pending.observed, time.Now()
	took := ended.Sub(pending.armed)
	logging.Info("triage answer", "id", pending.sess.ID, "tool", pending.sess.Tool,
		"outcome", outcome, "by", probe.decided, "sources", probe.sources(),
		"dialog", probe.dialog, "early", pending.early, "handover", pending.handOver,
		"via", string(pending.via), "looks", probe.looks,
		"look_total", probe.lookTime.Round(time.Microsecond).String(),
		"look_max", probe.lookMax.Round(time.Microsecond).String(),
		"took", took.Round(time.Millisecond).String())
	if !tracing.Enabled() {
		return
	}
	tracing.Record("ui.landing", pending.armed, ended, nil,
		tracing.Attr{Key: "outcome", Value: outcome},
		tracing.Attr{Key: "by", Value: probe.decided},
		tracing.Attr{Key: "sources", Value: probe.sources()},
		tracing.Attr{Key: "tool", Value: pending.sess.Tool},
		tracing.Attr{Key: "dialog", Value: probe.dialog},
		tracing.Attr{Key: "early", Value: pending.early},
		tracing.Attr{Key: "handover", Value: pending.handOver},
		tracing.Attr{Key: "via", Value: string(pending.via)},
		tracing.Attr{Key: "looks", Value: probe.looks},
		tracing.Attr{Key: "look_total_ms", Value: probe.lookTime.Milliseconds()},
		tracing.Attr{Key: "look_max_ms", Value: probe.lookMax.Milliseconds()},
		tracing.Attr{Key: "took_ms", Value: took.Milliseconds()})
}

// settleMark is an answer seen landing at at. status and since are the state
// the session was answered in and when it entered it, which a poll has to
// show it moving on from before the mark lapses.
type settleMark struct {
	at, since time.Time
	status    string
}

// noteSettling marks an answer seen landing on sess at at, sess being the
// session as it stood when answered. The row keeps the state the answer moved
// it on from until the board sees the new turn, so the drain walks past it
// until then, the way it walked past the landing.
func (m *Model) noteSettling(sess store.Session, at time.Time) {
	if m.settling == nil {
		m.settling = map[string]settleMark{}
	}
	m.settling[sess.ID] = settleMark{at: at, since: sess.LastStatusAt, status: sess.Status}
}

// settleLandings drops the marks a poll listed at listedAt has overtaken:
// whatever it reports for those sessions is their own news. A session the
// poll could not capture keeps its mark, since the poll carried its old
// status forward rather than reading a new one, and so does one the poll
// still reads in the state it was answered in (see answerSettled). The
// poll's own listing time is the one that counts, not the newest applied:
// passes can arrive out of order, and an older one's captures predate the
// answer.
func (m *Model) settleLandings(listedAt time.Time, unseen map[string]bool) {
	for id, mark := range m.settling {
		if unseen[id] {
			continue
		}
		sess, ok := m.sessionByID(id)
		if !ok || answerSettled(sess, mark.status, mark.since, mark.at, listedAt) {
			delete(m.settling, id)
		}
	}
}

// answerLanded records the answer as sent and, when the operator is still on
// the session and the drain proceeds by itself, hands it over.
//
// A held acknowledgement for the session is let go of first. The operator
// has given the agent a new turn, and leaving -- which the handover does --
// would otherwise spend the hold on the turn they answered, before any poll
// has seen the new one start. The new turn raises its own alert when it ends.
func (m *Model) answerLanded(pending pendingLanding) tea.Cmd {
	m.noteSubmission(pending.sess)
	m.noteOperator(pending.sess, pending.via, pending.text, pending.probe.dialog, pending.armed)
	m.retireAnsweredReview(pending.sess)
	if m.heldAckID == pending.sess.ID {
		m.heldAckID = ""
	}
	if !pending.handOver || !m.autoProceeds() {
		return nil
	}
	sess, ok := m.selected()
	if !ok || sess.ID != pending.sess.ID {
		return nil
	}
	return m.handOverLanded(sess, time.Now())
}
