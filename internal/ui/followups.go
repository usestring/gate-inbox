package ui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/followup"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// Scheduled follow-ups (package followup) run on their own tick rather than
// the poll pass: a condition is checked at most once a minute, a pass
// shells out to gh only for the follow-ups that are due, and the board-wide
// pass costs one query when nothing is pending. The pass fires what is due
// (queueing each session's note in its inbox, which settleHibernated wakes
// it for through the relaunch pacing) and hibernates the sessions that have
// a follow-up pending and have come to rest.
//
// It runs whatever the experiment switch says: turning Scheduled follow-ups
// off stops new ones being scheduled, never one a session already went to
// sleep on.

// followUpTickInterval is how often the board looks at follow-ups.
const followUpTickInterval = 30 * time.Second

type followUpTickMsg struct{}

// followUpPassMsg is what one pass did, and every pending follow-up after
// it, for the rows.
type followUpPassMsg struct {
	pending    map[string]store.FollowUp
	fired      []store.FollowUp
	cancelled  []store.FollowUp
	hibernated int
	held       []string
	// slept is whether this pass held m.hibernating to hibernate waiters.
	slept bool
	err   error
}

func followUpTick() tea.Cmd {
	return tea.Tick(followUpTickInterval, func(time.Time) tea.Msg { return followUpTickMsg{} })
}

// firstFollowUpTick starts the tick loop at once, so a follow-up that came
// due while the board was closed fires on startup rather than 30 seconds in.
func firstFollowUpTick() tea.Msg { return followUpTickMsg{} }

// runFollowUps starts one pass, unless one is in flight.
func (m *Model) runFollowUps() tea.Cmd {
	if m.store == nil || m.followUpsRunning {
		return nil
	}
	m.followUpsRunning = true
	st := m.store
	hold := m.sweepHold()
	// WHY: settleHibernated forgets a hibernated id whose row is not dead
	// yet, so a settle running between this pass recording a session and
	// stopping it would drop the record and the follow-up would never wake it.
	// The two take turns on m.hibernating, as the adaptive sweep does.
	sleep := !m.hibernating
	m.hibernating = m.hibernating || sleep
	var source followup.Source
	if m.cfg.Integrations.GitHub.On() {
		source = followup.NewGitHubSource()
	}
	return func() tea.Msg {
		msg := followUpPassMsg{slept: sleep}
		ev := followup.Evaluator{Store: st, Source: source}
		result, err := ev.Pass()
		msg.fired, msg.cancelled, msg.err = result.Fired, result.Cancelled, err
		pending, err := st.PendingFollowUps()
		if err != nil {
			msg.err = err
			return msg
		}
		msg.pending = make(map[string]store.FollowUp, len(pending))
		for _, f := range pending {
			msg.pending[f.SessionID] = f
		}
		if len(pending) == 0 || !sleep {
			return msg
		}
		dir, err := config.Dir()
		if err != nil {
			msg.err = err
			return msg
		}
		slept, err := sessioncmd.NewSessions(dir, sessioncmd.CLIVocabulary()).HibernateForFollowUps(hold)
		msg.hibernated = len(slept.Hibernated)
		msg.held = slept.Held
		if err != nil && msg.err == nil {
			msg.err = err
		}
		return msg
	}
}

func (m *Model) applyFollowUpPass(msg followUpPassMsg) {
	m.followUpsRunning = false
	if msg.slept {
		m.hibernating = false
	}
	if msg.pending != nil || msg.err == nil {
		m.followUps = msg.pending
	}
	for _, f := range msg.fired {
		logging.Info("follow-up fired", "session", f.SessionID, "follow_up", f.ID, "outcome", f.Outcome)
	}
	for _, f := range msg.cancelled {
		logging.Info("follow-up cancelled", "session", f.SessionID, "follow_up", f.ID, "reason", f.Outcome)
	}
	if msg.hibernated > 0 {
		logging.Info("hibernated sessions waiting on follow-ups", "count", msg.hibernated)
	}
	if held := strings.Join(msg.held, "; "); held != m.followUpHeld {
		m.followUpHeld = held
		if held != "" {
			logging.Info("kept sessions waiting on follow-ups up", "why", held)
		}
	}
	if msg.err != nil {
		logging.Warn("follow-ups", logging.Err(msg.err))
	}
	if len(msg.fired)+len(msg.cancelled)+msg.hibernated > 0 {
		m.rebuildRows()
		m.requestRefresh()
	}
}

// followUpLabel is what a resting row with a pending follow-up reads in
// place of its status: "follow-up 14:30", "waiting on PR checks". A row
// that is working (woken early by the user or a child) reads as what it
// is doing; its follow-up still stands.
func (m *Model) followUpLabel(sess store.Session) string {
	f, ok := m.followUps[sess.ID]
	if !ok || sess.Archived {
		return ""
	}
	switch m.shownStatus(sess) {
	case status.Working, status.Starting, status.Waiting, status.Errored:
		return ""
	}
	return followup.Waiting(f, m.drawNow())
}

// runFollowUpSelected fires the selected session's follow-up on a pass
// started straight away.
func (m *Model) runFollowUpSelected() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok || sess.Archived || !m.followUpsOn {
		return m, nil
	}
	if _, pending := m.followUps[sess.ID]; !pending {
		m.errBar.text = "no follow-up scheduled for " + m.displayName(sess)
		return m, nil
	}
	now := time.Now()
	id := sess.ID
	if err := m.queueWrite(func(st *store.Store) error {
		_, err := st.RunFollowUpNow(id, "the user ran it early", now)
		return err
	}); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	m.reportDone("running the follow-up for " + m.displayName(sess))
	return m, m.runFollowUps()
}

// cancelFollowUpSelected cancels the selected session's follow-up.
func (m *Model) cancelFollowUpSelected() (tea.Model, tea.Cmd) {
	sess, ok := m.selected()
	if !ok || sess.Archived || !m.followUpsOn {
		return m, nil
	}
	if _, pending := m.followUps[sess.ID]; !pending {
		m.errBar.text = "no follow-up scheduled for " + m.displayName(sess)
		return m, nil
	}
	now := time.Now()
	id := sess.ID
	if err := m.queueWrite(func(st *store.Store) error {
		_, _, err := st.CancelFollowUp(id, "the user cancelled it", now)
		return err
	}); err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	delete(m.followUps, sess.ID)
	m.rebuildRows()
	m.reportDone("cancelled the follow-up for " + m.displayName(sess))
	return m, nil
}
