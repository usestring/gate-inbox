// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension/textfmt"
	"github.com/usestring/gate-inbox/internal/asks"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/dialog"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

type recoveryObservation struct {
	launch, progressAt time.Time
	tool, conversation string
	state, approval    string
}

func (o recoveryObservation) matches(sess store.Session) bool {
	return o.state != "" && o.tool == sess.Tool && o.conversation == sess.AgentSessionID && o.launch.Equal(sess.LaunchTime())
}

func (p *poller) observeRecovery(o *recoveryObservation, sess store.Session, state, pane string, asked []convo.AskQuestion, at time.Time) {
	if !o.matches(sess) {
		*o = recoveryObservation{launch: sess.LaunchTime(), tool: sess.Tool, conversation: sess.AgentSessionID}
	}
	if recoveryProgress(state) && (state != o.state || o.progressAt.IsZero()) {
		o.progressAt = at
		if sess.Status == state && sess.LastStatusAt.After(sess.LaunchTime()) {
			o.progressAt = sess.LastStatusAt
		}
	}
	o.state, o.approval = state, ""
	if state != status.Waiting {
		return
	}
	if screen, ok := dialog.ReadScreenFor(sess.Tool, pane); ok {
		switch screen.Kind {
		case dialog.ScreenPermission, dialog.ScreenWorkspaceTrust, dialog.ScreenMCPTrust:
			o.approval = string(screen.Kind)
			return
		}
	}
	if len(asked) == 0 {
		if _, ok := dialog.ReadQuestions(sess.Tool, pane, nil); ok {
			target := childAskTarget(sess)
			target.PendingAskFile = p.pendingAskFile(sess)
			asked = asks.PendingQuestions(target)
		}
	}
	if asksForApproval(sess.Tool, pane, asked) {
		o.approval = "Approval question"
	}
}

func recoveryProgress(state string) bool {
	switch state {
	case status.Working, status.Finished, status.Background:
		return true
	}
	return false
}

type recoveryPoll struct {
	startup map[string]store.Session
	live    map[string]recoveryObservation
	source  store.Session
}

func (p *poller) recoveryPoll(sessions []store.Session, selectedID string, live map[string]recoveryObservation) recoveryPoll {
	out := recoveryPoll{startup: p.startupRows, live: live}
	for _, sess := range sessions {
		if sess.ID != selectedID || sess.MigrationID == "" || sess.MigrationID == sess.ID {
			continue
		}
		// Normal view omits filed rows. Read just this selected migration's
		// source so the summary can still identify the archived record.
		if !slices.ContainsFunc(sessions, func(row store.Session) bool { return row.ID == sess.MigrationID }) {
			out.source, _ = p.store.Get(sess.MigrationID)
		}
		break
	}
	return out
}

type recoveryView struct {
	poll    recoveryPoll
	startup map[string]store.Session
	parked  map[string]bool
}

func (m *Model) recordStartupRecovery(ends endLedger, parked map[string]bool) {
	m.recovery.startup = make(map[string]store.Session)
	m.recovery.parked = parked
	for _, sess := range m.sessions {
		before, ok := m.recovery.poll.startup[sess.ID]
		if !ok || sess.Archived {
			continue
		}
		if ends[sess.ID].verdict == endByOperator && !parked[sess.ID] && !slices.Contains(m.hibernated, sess.ID) {
			continue
		}
		m.recovery.startup[sess.ID] = before
	}
}

func (m *Model) recoveryLive(sess store.Session) recoveryObservation {
	obs := m.recovery.poll.live[sess.ID]
	if sess.Archived || sess.Status == status.Dead || !obs.matches(sess) {
		return recoveryObservation{}
	}
	return obs
}

type recoverySummary struct {
	kind, state, next string
	source, owner     store.Session
	progress          store.Session
	progressAt        time.Time
	approval          string
	extraWork         string
}

func (m *Model) recoveryFor(sess store.Session) recoverySummary {
	if sess.MigrationID != "" {
		return m.migrationRecovery(sess)
	}
	before, startup := m.recovery.startup[sess.ID]
	if !startup && !sess.Archived {
		return recoverySummary{}
	}
	for _, row := range m.sessions {
		if row.ID == sess.ID || row.Tool != sess.Tool || row.AgentSessionID == "" || row.AgentSessionID != sess.AgentSessionID {
			continue
		}
		obs := m.recoveryLive(row)
		if obs.state != "" && (sess.Archived || sess.Status == status.Dead) {
			summary := recoverySummary{kind: "Board restart", state: "Recovered in " + row.Name,
				next: "Open " + row.Name, source: sess, owner: row, progress: m.savedRecoveryProgress(sess), extraWork: sess.ID}
			summary.useObservation(row, obs)
			return summary
		}
	}
	if !startup || sess.Archived {
		return recoverySummary{}
	}

	summary := recoverySummary{kind: "Board restart", owner: sess, progress: before}
	obs := m.recoveryLive(sess)
	switch {
	case obs.approval != "":
		summary.state, summary.next = "Live · waiting for approval", "Review approval in "+sess.Name
	case m.recovery.parked[sess.ID] && sess.Status == status.Dead && before.LaunchTime().Equal(sess.LaunchTime()):
		summary.state, summary.next = "Parked", "Unpark to continue"
	case slices.Contains(m.hibernated, sess.ID):
		summary.state, summary.next = "Hibernating", "Open the session to wake it"
	case sess.Status == status.Dead:
		summary.state, summary.next = "Paused · no live session", m.keyOr(keymap.ContextList, keymap.Revive, "Revive")+" to reopen"
	case obs.state == "":
		summary.state, summary.next = "Live session unverified", "Check the session"
	case obs.state == status.Errored:
		summary.state, summary.next = "Live · needs attention", "Inspect the session"
	case before.AgentSessionID == "" || obs.conversation != before.AgentSessionID || obs.tool != before.Tool:
		summary.state, summary.next = "Live · continuation unverified", "Check the conversation"
	case obs.launch.Equal(before.LaunchTime()):
		summary.state, summary.next = "Still running", "Open the session"
	case !obs.progressAt.IsZero():
		summary.state, summary.next = "Resumed", "Open the session"
	default:
		summary.state, summary.next = "Live · resume unconfirmed", "Check for activity"
	}
	summary.useObservation(sess, obs)
	return summary
}

func (s *recoverySummary) useObservation(row store.Session, obs recoveryObservation) {
	if !obs.progressAt.IsZero() {
		s.progress, s.progressAt = row, obs.progressAt
	}
	if obs.approval != "" {
		s.approval = obs.approval + " in " + row.Name
	}
}

func (m *Model) migrationRecovery(sess store.Session) recoverySummary {
	source, dest := sess, store.Session{}
	if sess.ID != sess.MigrationID && sess.ReplacedBy == "" {
		dest = sess
		source, _ = m.sessionByID(sess.MigrationID)
		if source.ID == "" && m.recovery.poll.source.ID == sess.MigrationID {
			source = m.recovery.poll.source
		}
		for _, row := range m.sessions {
			if row.ReplacedBy == sess.ID && row.MigrationID == sess.MigrationID {
				source = row
				break
			}
		}
	} else if sess.ReplacedBy != "" {
		dest, _ = m.sessionByID(sess.ReplacedBy)
	} else {
		for _, row := range m.sessions {
			if row.ID == sess.ID || row.Archived || row.MigrationID != sess.MigrationID {
				continue
			}
			if dest.ID != "" {
				return recoverySummary{kind: "Migration", state: "Multiple destinations",
					next: "Select a destination", source: source, owner: source, progress: m.savedRecoveryProgress(source)}
			}
			dest = row
		}
		// A migration ID is never cleared, so a source whose destination
		// was filed away is just a live session again: the work stayed
		// here, and there is nothing to recover.
		if dest.ID == "" && !sess.Archived && sess.Status != status.Dead {
			return recoverySummary{}
		}
	}

	summary := recoverySummary{kind: "Migration", source: source, owner: source, progress: m.savedRecoveryProgress(source), extraWork: dest.ID}
	obs := m.recoveryLive(dest)
	sourceObs := m.recoveryLive(source)
	summary.useObservation(source, sourceObs)
	proven := obs.conversation != "" && !obs.progressAt.IsZero()
	if dest.ID != "" && !dest.Archived && (source.ReplacedBy == dest.ID || proven && (source.ID == "" || source.Archived)) {
		summary.owner, summary.extraWork = dest, source.ID
	}
	summary.useObservation(dest, obs)

	switch {
	case obs.approval != "":
		summary.state, summary.next = "Live destination · waiting for approval", "Review approval in "+dest.Name
	case dest.ID == "" || dest.Status == status.Dead || dest.Archived:
		summary.state, summary.next = "Destination missing", "Check the destination or the saved source"
	case obs.state == status.Errored:
		summary.state, summary.next = "Live destination · needs attention", "Inspect "+dest.Name
	case obs.state == status.Waiting:
		summary.state, summary.next = "Live destination · waiting for input", "Open "+dest.Name
	case proven:
		summary.state, summary.next = "Resumed in "+dest.Name, "Open "+dest.Name
	case obs.state != "":
		summary.state, summary.next = "Destination live · awaiting progress", "Check progress in "+dest.Name
	default:
		summary.state, summary.next = "Destination unverified", "Check the destination"
	}
	if sourceObs.approval != "" && obs.approval == "" {
		summary.next = "Review approval in " + source.Name
	}
	return summary
}

func (m *Model) savedRecoveryProgress(sess store.Session) store.Session {
	if before, ok := m.recovery.startup[sess.ID]; ok && sess.Status == status.Dead {
		return before
	}
	return sess
}

func (m *Model) recoveryProgressText(sess store.Session, summary recoverySummary) string {
	row := summary.progress
	if row.ID == sess.ID && m.conversation != nil && m.conversation.key == m.conversationIdentity(sess) {
		for _, message := range slices.Backward(m.conversation.messages) {
			if message.Role == "assistant" && strings.TrimSpace(message.Text) != "" {
				return recoveryLastReply + message.Text
			}
		}
	}
	at := summary.progressAt
	if at.IsZero() && recoveryProgress(row.Status) {
		at = row.LastStatusAt
	}
	if !at.IsZero() {
		return row.Name + " · activity " + relSince(at)
	}
	if !row.OperatorAt.IsZero() {
		return row.Name + " · last operator input " + relSince(row.OperatorAt)
	}
	return "No recorded activity"
}

func (m *Model) recoveryLines(sess store.Session, width int) []string {
	summary := m.recoveryFor(sess)
	if summary.kind == "" || width < 12 {
		return nil
	}
	value := func(text string, room int) string {
		plain := cleanText(ansi.Strip(strings.Join(strings.Fields(text), " ")))
		return textfmt.TruncateWidth(plain, room, "…")
	}
	fact := func(label, text string) string {
		return railFact("", label, "  "+valueStyle.Render(value(text, width-railFactLabelWidth-2)))
	}
	context := keymap.ContextList
	if m.mode == modeFocus {
		context = keymap.ContextFocus
	}
	key := m.cap(context, keymap.ExpandRecovery)
	head := value("Recovery · "+summary.kind+" · "+summary.state, width)
	title := sectionStyle.Render(head)
	// The work joins the title rather than taking its own row, and keeps
	// the link the row had.
	if room := width - textfmt.Width(head) - 3; m.work != nil && room > 4 {
		for _, id := range []string{summary.owner.ID, summary.extraWork} {
			if id == "" {
				continue
			}
			if rows := m.ownWorkRows(id); len(rows) > 0 {
				label := value(rows[0].label+" · "+rows[0].detail, room)
				title += sectionStyle.Render(" · ") + hyperlink(rows[0].url, valueStyle.Render(label))
				break
			}
		}
	}

	// The card sits over the transcript, so by default it is the two rows
	// that say what is wrong and what to do; the facts behind it are a key
	// away. A phone-width pane has no rows to give, so it never expands.
	if !m.recoveryExpanded || width < recoveryCardMinWidth {
		next := "→ " + summary.next
		hint := ""
		if key != "" && width >= recoveryCardMinWidth {
			hint = key + " more"
		}
		room := width - 2
		if hint != "" {
			room -= ansi.StringWidth(hint) + 2
		}
		line := "  " + valueStyle.Render(value(next, max(room, 1)))
		if hint != "" {
			line = rowColumns(line, subtleStyle.Render(hint), width)
		}
		return []string{title, line, ""}
	}

	lines := []string{title}
	// The owner is worth a row only when it is not the pane under the card,
	// or when someone else tracks it.
	owner := summary.owner.Name
	tracked := false
	if tracker := store.TrackerOf(summary.owner); tracker != "" {
		if row, ok := m.sessionByID(tracker); ok {
			owner += " · tracked by " + row.Name
			tracked = true
		}
	}
	if owner == "" {
		lines = append(lines, fact("Owner", "Unconfirmed"))
	} else if summary.owner.ID != sess.ID || tracked {
		lines = append(lines, fact("Owner", owner))
	}
	if summary.source.Archived {
		lines = append(lines, fact("Source", summary.source.Name+" · archived"))
	} else if summary.source.ID != "" && (summary.source.ReplacedBy != "" || summary.kind == "Board restart") {
		lines = append(lines, fact("Source", summary.source.Name+" · superseded"))
	}
	// The pane's own last reply is the transcript's bottom line, right under
	// the card: repeating it here only pushes it off a short screen.
	if progress := m.recoveryProgressText(sess, summary); !strings.HasPrefix(progress, recoveryLastReply) {
		lines = append(lines, fact("Progress", progress))
	}
	if summary.approval != "" {
		lines = append(lines, fact("Approval", summary.approval))
	}
	next := fact("Next", summary.next)
	if key != "" {
		next = rowColumns(next, subtleStyle.Render(key+" less"), width)
	}
	lines = append(lines, next)
	return append(lines, "")
}

// recoveryCardMinWidth is the narrowest pane the full recovery card is drawn
// in; anything narrower, a phone's terminal included, gets the one-line card.
const recoveryCardMinWidth = 60

const recoveryLastReply = "Last reply · "

const recoveryExpandedSetting = "recovery_card_expanded"

func storedRecoveryExpanded(st *store.Store) bool {
	if st == nil {
		return false
	}
	v, err := st.Setting(recoveryExpandedSetting)
	return err == nil && v == "1"
}

// toggleRecoveryExpanded opens or folds the recovery card and remembers it.
func (m *Model) toggleRecoveryExpanded() {
	m.recoveryExpanded = !m.recoveryExpanded
	value := ""
	if m.recoveryExpanded {
		value = "1"
	}
	if m.store != nil {
		if err := m.queueSetting(recoveryExpandedSetting, value); err != nil {
			m.errBar.text = err.Error()
		}
	}
}
