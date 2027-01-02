package ui

import (
	"errors"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessioncmd"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

const hibernateSweepEvery = 10 * time.Minute

// hibernateSweepFollowUp is how soon the board sweeps again after a sweep
// that stopped a full batch (sessioncmd.HibernateSweepMax) while the
// pressure holds: long enough for the memory freed to show in the next
// reading, short enough that a large excess clears in minutes rather than a
// batch per ten-minute backstop.
const hibernateSweepFollowUp = 30 * time.Second

const hibernateSensitivitySetting = "hibernate_sensitivity"

func (m *Model) hibernateSensitivity() string {
	value, err := m.store.Setting(hibernateSensitivitySetting)
	if err != nil {
		m.errBar.text = "reading hibernation sensitivity: " + err.Error()
		return "off"
	}
	if value == "" {
		value = m.cfg.HibernateSensitivity
	}
	return sessioncmd.NormalizeHibernateSensitivity(value)
}

// settleHibernated is the board's half of hibernation, run on the poll
// clock. On every pass it wakes the hibernated rows that mail has reached:
// a child's question or finish report is written straight to its parent's
// queue, never through a send, so without this a hibernated parent would
// hold the message and never wake for it. It also frees memory when the
// live session count exceeds the memory-sensitive budget, leaving up the
// session the operator is in and the handoffs triage is about to make.
//
// Both run on a command goroutine: a wake relaunches a CLI and a sweep asks
// tmux about every candidate, and neither belongs on the event loop.
func (m *Model) settleHibernated() tea.Cmd {
	if m.store == nil || m.hibernating {
		return nil
	}
	sensitivity := m.hibernateSensitivity()
	m.triageWarm.sensitivity = sensitivity
	memory := m.snap
	sweep := m.hibernateSweepDue(sensitivity, time.Now())
	var hold sessioncmd.HibernateHold
	if sweep {
		// Read on the loop, where the rows are; the sweep runs off it.
		hold = m.sweepHold()
	}
	m.hibernating = true
	st := m.store
	return func() tea.Msg {
		var msg hibernateSettledMsg
		settle, err := st.HibernatedToSettle()
		if err != nil || (len(settle) == 0 && !sweep) {
			msg.err = err
			return msg
		}
		dir, err := config.Dir()
		if err != nil {
			msg.err = err
			return msg
		}
		sessions := sessioncmd.NewSessions(dir, sessioncmd.CLIVocabulary())
		var errs []error
		if len(settle) > 0 {
			msg.woken, err = sessions.WakeHibernated()
			errs = append(errs, err)
		}
		if sweep {
			result, err := sessions.HibernateAdaptive(sensitivity, memory, hold, false)
			msg.swept = true
			msg.hibernated = len(result.Hibernated)
			errs = append(errs, err)
			for _, failure := range result.Errors {
				errs = append(errs, errors.New(failure))
			}
		}
		msg.err = errors.Join(errs...)
		return msg
	}
}

// sweepHold is what the sweep must leave running for the operator: the
// session they are in, triage or not, and in triage the handoffs after it.
func (m *Model) sweepHold() sessioncmd.HibernateHold {
	hold := sessioncmd.HibernateHold{Triage: m.triageSweepHold()}
	if sess, ok := m.inSession(); ok {
		hold.Focused = sess.ID
	}
	return hold
}

// inSession is the session the operator is in: the one open in focus mode,
// or the one under the header page a triage walk landed on. Help or the
// palette opened over it still counts, since closing either puts them back
// on that pane. A row the cursor merely rests on in the list is not: nobody
// is reading it there.
func (m *Model) inSession() (store.Session, bool) {
	under := m.mode
	switch m.mode {
	case modeHelp:
		under = m.help.returnMode
	case modeQuickActions:
		under = m.actions.returnMode
	}
	if under != modeFocus && under != modeHeadPane {
		return store.Session{}, false
	}
	return m.selected()
}

func (m *Model) hibernateSweepDue(sensitivity string, now time.Time) bool {
	// The poller already tracks live statuses; the full sweep verifies processes before stopping any.
	active := 0
	for _, sess := range m.sessions {
		if !sess.Archived && !m.isShell(sess.Tool) && sess.Status != status.Dead {
			active++
		}
	}
	pressure := sessioncmd.HibernateNeeded(sensitivity, m.snap, active)
	crossed := pressure && !m.hibernatePressure
	m.hibernatePressure = pressure
	if sensitivity == "off" || !m.snap.MemOK || m.snap.MemTotal == 0 {
		return false
	}
	followUp := pressure && m.hibernateFullBatch && now.Sub(m.hibernateSweptAt) >= hibernateSweepFollowUp
	if !crossed && !followUp && now.Sub(m.hibernateSweptAt) < hibernateSweepEvery {
		return false
	}
	m.hibernateSweptAt = now
	m.hibernateFullBatch = false
	return true
}

// hibernateSettledMsg is what one settleHibernated pass did.
type hibernateSettledMsg struct {
	woken []string
	// swept is set when the pass ran a sweep; most passes only settle mail.
	swept      bool
	hibernated int
	err        error
}

func (m *Model) applyHibernateSettled(msg hibernateSettledMsg) {
	m.hibernating = false
	if msg.swept {
		m.hibernateFullBatch = msg.hibernated >= sessioncmd.HibernateSweepMax
	}
	if len(msg.woken) > 0 {
		logging.Info("woke hibernated sessions for their mail", "sessions", msg.woken)
	}
	if msg.hibernated > 0 {
		logging.Info("hibernated idle sessions", "count", msg.hibernated, "sensitivity", m.hibernateSensitivity())
		m.noteDefault(noticeHibernate, m.settingSet(hibernateSensitivitySetting) || m.cfg.HibernateSensitivity != "",
			fmt.Sprintf("Hibernated %d idle %s to free memory; each wakes on its next message or when you open it · %s → hibernation changes this",
				msg.hibernated, plural(msg.hibernated, "session", "sessions"), m.settingsKey()))
	}
	if msg.err != nil {
		logging.Warn("hibernate", "err", msg.err)
	}
}

// shownStatus is sess's status as the board draws and ranks it: a row
// hibernate stopped reads hibernating, never dead. It is resting until its
// next message or until the operator enters it, and a dead mark sent people
// to revive by hand what would have come back on its own.
func (m *Model) shownStatus(sess store.Session) string {
	return store.Shown(sess, m.hibernated)
}

// isHibernated reports whether sess is a row hibernate stopped and nothing
// has woken yet. It asks the store rather than the last refresh: a send or
// a sweep may have changed the set since the board last drew.
func (m *Model) isHibernated(sess store.Session) bool {
	if m.store == nil || sess.Archived {
		return false
	}
	hibernated, err := m.store.IsHibernated(sess.ID)
	return err == nil && hibernated
}

// wakeForFocus relaunches a hibernated session the operator is entering, on
// its own conversation, so entering it is all it takes to have it back. The
// relaunch runs in the returned command, and then's step goes ahead when it
// lands (landRelaunch); nil is a wake refused, with why on the error bar.
// The caller checks isHibernated first. Mail held for the row stays queued
// and goes in once the agent is at its prompt, the same path as a wake for
// a send.
func (m *Model) wakeForFocus(sess store.Session, then relaunchThen) tea.Cmd {
	// Triage's warm is already bringing the row up, so its landing takes
	// then's step instead (landTriageWarm). That is a wake under way, not
	// one refused, so the command is a no-op rather than nil: a triage
	// handoff reads nil as its scope exhausted and widens past the row.
	if _, warming := m.triageWarm.pending[sess.ID]; warming {
		m.triageWarm.pending[sess.ID] = then
		m.reportDone("waking " + m.displayName(sess) + " from hibernation on its conversation")
		return func() tea.Msg { return nil }
	}
	cmd, err := m.relaunchOffLoop(sess, true, then)
	if err != nil {
		m.reportLaunchError(err)
		return nil
	}
	m.reportDone("waking " + m.displayName(sess) + " from hibernation on its conversation")
	return cmd
}

func (m *Model) wakeHibernatedSession(sess store.Session) error {
	if err := m.reviveSession(sess); err != nil {
		return err
	}
	if err := m.store.RemoveHibernated([]string{sess.ID}); err != nil {
		logging.Warn("woken session still on the hibernated set", "session", sess.ID, logging.Err(err))
	}
	m.hibernated = slices.DeleteFunc(slices.Clone(m.hibernated), func(id string) bool { return id == sess.ID })
	return nil
}

// wakeAllHibernated wakes every hibernated session in the current view, each
// on its own conversation, the way entering one does. A row that really died
// is left alone: revive-all is for those. They come back in turn through
// the relaunch queue, asking first when there are many (see
// bulkrelaunch.go), and like reviveMany it carries on past a failure and
// names the ones that failed.
func (m *Model) wakeAllHibernated() (tea.Model, tea.Cmd) {
	// The store's set rather than the last refresh, as isHibernated reads
	// it, but once for the whole view instead of once per row.
	hibernated, err := m.store.Hibernated()
	if err != nil {
		m.errBar.text = err.Error()
		return m, nil
	}
	req := bulkRequest{kind: bulkWake, emptyNotice: "no hibernated sessions to wake"}
	for _, sess := range m.searchedListedSessions() {
		if !sess.Archived && slices.Contains(hibernated, sess.ID) {
			req.sessions = append(req.sessions, sess)
		}
	}
	return m, m.relaunchMany(req, true)
}
