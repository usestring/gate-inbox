package ui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/replygen"
	"github.com/usestring/gate-inbox/internal/search"
	"github.com/usestring/gate-inbox/internal/snippets"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const (
	replyMenuLimit     = 20 * time.Second
	replyPrefetchLimit = 6 * time.Second
	// replyPrefetchAhead is how many upcoming handoffs a prefetch may reach.
	replyPrefetchAhead = 4
	replyHoldLimit     = 350 * time.Millisecond
	replyWorkers       = 2
	replyGenerating    = "Generating replies…"
)

type replyTurn struct {
	conversation string
	finished     time.Time
}

type replyEntry struct {
	turn                    replyTurn
	started, deadline, hold time.Time
	cancel                  context.CancelFunc
	options                 [2]string
}

type replyState struct {
	entries      map[string]*replyEntry
	running      int
	hold         *replyHold
	lastHandover time.Time
	pace         time.Duration
	latency      time.Duration
}

type replyHold struct {
	leftID string
}

type repliesReadyMsg struct {
	id       string
	entry    *replyEntry
	options  [2]string
	elapsed  time.Duration
	timedOut bool
}

type replyHoldExpiredMsg struct{ hold *replyHold }

func (m *Model) replyTurn(sess store.Session) (replyTurn, bool) {
	if !m.replyAlternatives || m.conversation == nil || sess.Archived ||
		sess.LastStatusAt.IsZero() || m.isShell(sess.Tool) {
		return replyTurn{}, false
	}
	// Opening a finished session outside triage acknowledges its alert and
	// stores it as idle with the same turn timestamp.
	state := m.shownStatus(sess)
	if state != status.Finished && (state != status.Idle || !sess.Acked) {
		return replyTurn{}, false
	}
	return replyTurn{m.conversationIdentity(sess), sess.LastStatusAt}, true
}

func (m *Model) repliesFor(sess store.Session) *replyEntry {
	turn, ok := m.replyTurn(sess)
	entry := m.replies.entries[sess.ID]
	if ok && entry != nil && entry.turn.conversation == turn.conversation && entry.turn.finished.Equal(turn.finished) {
		return entry
	}
	return nil
}

func (m *Model) reconcileReplies() {
	for id, entry := range m.replies.entries {
		sess, found := m.sessionByID(id)
		if found && m.repliesFor(sess) == entry {
			continue
		}
		if entry.cancel != nil {
			entry.cancel()
		}
		delete(m.replies.entries, id)
	}
}

func replyContext(messages []search.Message) []replygen.Message {
	var context []replygen.Message
	for i := len(messages) - 1; i >= 0 && len(context) < 6; i-- {
		msg := messages[i]
		if msg.Role != "assistant" && msg.Role != "user" {
			continue
		}
		if len(context) == 0 && msg.Role != "assistant" {
			return nil
		}
		text := boundedText(msg.Text, 1200)
		if len(context) == 0 && text != "" {
			// Preserve the question or next step at the end of a long turn.
			runes := []rune(strings.TrimSpace(msg.Text))
			if len(runes) > 1200 {
				text = string(runes[:200]) + " … " + string(runes[len(runes)-997:])
			}
		}
		if text != "" {
			context = append(context, replygen.Message{Role: msg.Role, Text: text})
		}
	}
	slices.Reverse(context)
	return context
}

func (m *Model) startReplies(sess store.Session, limit time.Duration) tea.Cmd {
	turn, ok := m.replyTurn(sess)
	if !ok || m.repliesFor(sess) != nil || m.replies.running >= replyWorkers {
		return nil
	}
	if old := m.replies.entries[sess.ID]; old != nil && old.cancel != nil {
		old.cancel()
	}
	// A reply worker may overlap the conversation reader or another
	// reply worker, so its mutable transcript lookup cache is private.
	locate := m.conversationTarget(sess, newHistoryLocator())
	database := opencodeDBPath()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	entry := &replyEntry{turn: turn, started: m.now(), cancel: cancel}
	entry.deadline = entry.started.Add(limit)
	if m.replies.entries == nil {
		m.replies.entries = make(map[string]*replyEntry)
	}
	m.replies.entries[sess.ID] = entry
	m.replies.running++
	return func() tea.Msg {
		defer cancel()
		started := time.Now()
		result := repliesReadyMsg{id: sess.ID, entry: entry}
		target, found := locate()
		if !found || ctx.Err() != nil {
			return result
		}
		messages, err := search.ReadMessages(target, database)
		if err == nil {
			result.options = replygen.Generate(ctx, replyContext(messages))
		}
		result.elapsed = time.Since(started)
		if ctx.Err() != nil {
			result.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
			result.options = [2]string{}
		}
		return result
	}
}

func (m *Model) scheduleReplies() tea.Cmd {
	if !m.replyAlternatives || m.replies.running >= replyWorkers {
		return nil
	}
	var leftID string
	sess, selected := m.selected()
	if selected {
		leftID = sess.ID
		if m.quick.active && !m.quick.launch {
			if cmd := m.startReplies(sess, replyMenuLimit); cmd != nil {
				return cmd
			}
		}
	}
	if m.replies.running > 0 || !m.triage || (!m.ringed() && !m.reviewPageOpen()) {
		return nil
	}
	for i, step := range m.triageUpcoming(leftID, replyPrefetchAhead) {
		if step.isReview() {
			continue
		}
		distance, index := i+1, step.row
		sess := m.rows[index].sess
		window := min(time.Duration(distance)*m.replyPace(), replyPrefetchLimit)
		if m.replyEstimate() >= window || m.shownStatus(sess) != status.Finished || m.triageHasHeadPane(index) {
			continue
		}
		if cmd := m.startReplies(sess, window); cmd != nil {
			return cmd
		}
	}
	return nil
}

func (m *Model) applyReplies(msg repliesReadyMsg) tea.Cmd {
	m.replies.running--
	msg.entry.cancel = nil
	if sess, ok := m.sessionByID(msg.id); ok && m.repliesFor(sess) == msg.entry {
		msg.entry.options = msg.options
		if msg.options[0] != "" && msg.elapsed > 0 {
			m.replies.latency = (3*m.replyEstimate() + msg.elapsed) / 4
		} else if msg.timedOut {
			m.replies.latency = max(m.replyEstimate(), msg.entry.deadline.Sub(msg.entry.started))
		}
		if !msg.entry.hold.IsZero() {
			return tea.Batch(m.resumeReplyTriage(), m.scheduleReplies())
		}
	}
	return m.scheduleReplies()
}

func (m *Model) replyPace() time.Duration {
	if m.replies.pace == 0 {
		return 2 * time.Second
	}
	return m.replies.pace
}

func (m *Model) replyEstimate() time.Duration {
	if m.replies.latency == 0 {
		return 3 * time.Second
	}
	return m.replies.latency
}

func (m *Model) noteReplyHandover() {
	if !m.triage || !m.replyAlternatives {
		return
	}
	now := m.now()
	if last := m.replies.lastHandover; !last.IsZero() {
		gap := now.Sub(last)
		if gap > 0 && gap <= replyPrefetchLimit {
			m.replies.pace = (3*m.replyPace() + gap) / 4
		}
	}
	m.replies.lastHandover = now
}

func (m *Model) replyHoldUntil(sess store.Session, now time.Time) time.Time {
	entry := m.repliesFor(sess)
	if !m.triage || !m.waitForReplies || m.shownStatus(sess) != status.Finished || entry == nil || entry.cancel == nil || !now.Before(entry.deadline) {
		return time.Time{}
	}
	if entry.hold.IsZero() {
		// A request started at handoff would spend the whole generation on
		// the operator's critical path. Wait only on work already near its end.
		if entry.started.Add(m.replyEstimate()).After(now.Add(replyHoldLimit)) {
			return time.Time{}
		}
		entry.hold = now.Add(min(entry.deadline.Sub(now), replyHoldLimit))
	}
	if now.Before(entry.hold) {
		return entry.hold
	}
	return time.Time{}
}

// waitForReplyHandoff parks the drain on the list until the earliest hold
// ends: a reply generation's or a finish check's (see finishwindow.go). Either
// result landing resumes it sooner through resumeReplyTriage.
func (m *Model) waitForReplyHandoff(leftID string, until time.Time) tea.Cmd {
	if m.mode == modeCleared {
		m.dismissCleared()
	}
	hold := &replyHold{leftID: leftID}
	m.replies.hold = hold
	return tea.Tick(max(0, until.Sub(m.now())), func(time.Time) tea.Msg {
		return replyHoldExpiredMsg{hold}
	})
}

func (m *Model) resumeReplyTriage() tea.Cmd {
	hold := m.replies.hold
	if hold == nil {
		return nil
	}
	m.replies.hold = nil
	if !m.triage || !m.clearedYields() || m.quick.active || m.reviewPageOpen() {
		return nil
	}
	return m.advanceTriage(hold.leftID)
}

func (m *Model) replyMenuEntry() *replyEntry {
	if !m.quick.active || m.quick.launch {
		return nil
	}
	if sess, ok := m.selected(); ok {
		return m.repliesFor(sess)
	}
	return nil
}

func (m *Model) replyKeys() [2]string {
	var keys [2]string
	i := 0
	for _, key := range []string{"alt+1", "alt+2", "alt+3", "alt+4", "alt+5", "alt+6"} {
		if m.chordTaken(key) || slices.ContainsFunc(m.snips.Snippets, func(snip snippets.Snippet) bool {
			return snip.Key == key || snip.ChordKey() == key
		}) {
			continue
		}
		keys[i] = key
		i++
		if i == len(keys) {
			return keys
		}
	}
	return [2]string{}
}
