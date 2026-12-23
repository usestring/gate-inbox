package ui

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/launchpace"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/sessionhooks"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// A relaunch from a key (revive, or entering a hibernated row) creates a tmux
// window, labels it and writes the row back, and each of those can wait
// behind a poll pass. The key settles what to launch on the loop and hands
// the launch to a command, so the board keeps taking keys; the row comes back
// when the command lands (landRelaunch).

// relaunchThen is what the board does once a relaunch from a key has its
// pane up, when the operator is still on the row.
type relaunchThen int

const (
	relaunchThenNothing relaunchThen = iota
	relaunchThenFocus
	relaunchThenAttach
)

// relaunchRun is a relaunch decided on the loop. It carries everything the
// launch needs, so the command reads nothing of the Model's.
type relaunchRun struct {
	sess    store.Session
	command string
	env     map[string]string
	width   int
	height  int
	label   string
	wake    bool
	then    relaunchThen
	// landed is a relaunch that already ran on the loop (an adopted row, see
	// relaunchOffLoop): the landing only does what comes after it.
	landed bool
	// warm is triage's pre-warm (triagewarm.go), launching in slot, a turn
	// it already took in the relaunch queue. Its landing goes to
	// landTriageWarm: no notice, no focus, and the next look.
	warm bool
	slot launchpace.Slot
}

// relaunchedMsg is a relaunch's command, back with what it did.
type relaunchedMsg struct {
	run        relaunchRun
	launchedAt time.Time
	err        error
}

// relaunchOffLoop is reviveSession, or with wake set wakeHibernatedSession,
// with the launch itself in the returned command. Everything that reads or
// writes the Model's state is settled here: the account (prepareRelaunch),
// the command and its environment. The tmux work and the store writes run
// in the command, and the row and then's step come back in landRelaunch.
//
// The caller has seen the row dead. The command checks again before it
// launches, since a key or a sweep may have brought it back meanwhile.
func (m *Model) relaunchOffLoop(sess store.Session, wake bool, then relaunchThen) (tea.Cmd, error) {
	return m.relaunchRunOffLoop(relaunchRun{sess: sess, wake: wake, then: then})
}

// relaunchRunOffLoop is relaunchOffLoop for a run the caller has started to
// fill in: its sess, wake and then, and a warm's slot.
func (m *Model) relaunchRunOffLoop(base relaunchRun) (tea.Cmd, error) {
	sess, wake := base.sess, base.wake
	if m.relaunching[sess.ID] {
		return nil, fmt.Errorf("%s is already coming back", m.displayName(sess))
	}
	if sess.TmuxPaneID != "" {
		// An adopted row is first promoted to a managed one, which rewrites
		// rows the loop holds (promoteDeadAdopted), so it keeps the launch on
		// the loop. Reviving one is rare next to the board's own sessions.
		var err error
		if wake {
			err = m.wakeHibernatedSession(sess)
		} else {
			err = m.reviveSession(sess)
		}
		if err != nil {
			return nil, err
		}
		m.markRelaunching(sess.ID)
		run := base
		run.landed = true
		return func() tea.Msg { return relaunchedMsg{run: run} }, nil
	}
	if live, running := m.supersededBy(sess); running {
		return nil, fmt.Errorf("%s's conversation is already running in %s; a revive would start a second agent on it", sess.Name, live.Name)
	}
	planned, tool, err := m.prepareRelaunch(sess)
	if err != nil {
		return nil, err
	}
	revive, err := launch.ReviveCommand(planned.Tool, tool, planned.AgentSessionID, planned.Model)
	if err != nil {
		return nil, err
	}
	sessionHooks, err := sessionhooks.Current()
	if err != nil {
		return nil, err
	}
	contributed, err := sessionhooks.Env(sessionHooks, planned, extension.LaunchRelaunch, "", nil)
	if err != nil {
		return nil, err
	}
	command, env, err := m.buildLaunch(planned.Tool, tool, revive, planned.Cwd, planned.ID, planned.Model, planned.Effort, planned.Account, planned.Provider, planned.SkipPermissions, contributed)
	if err != nil {
		return nil, err
	}
	run := base
	run.sess = planned
	run.command = command
	run.env = env
	run.width = m.previewPaneWidth()
	run.height = m.previewPaneHeight()
	run.label = sessionLabel(planned.Group, planned.Name)
	m.markRelaunching(sess.ID)
	driver, st := m.tmux, m.store
	return func() tea.Msg { return run.do(driver, st) }, nil
}

// markRelaunching holds id as mid-relaunch until its landing.
func (m *Model) markRelaunching(id string) {
	if m.relaunching == nil {
		m.relaunching = map[string]bool{}
	}
	m.relaunching[id] = true
}

// do is relaunchSession's launch, off the loop, for a row relaunchOffLoop
// settled. A row deleted, archived or restored, or back up since then is
// left as it is: the operator or a sweep has moved on from what the key
// asked for.
func (r relaunchRun) do(driver *tmux.Driver, st *store.Store) relaunchedMsg {
	sess := r.sess
	done := relaunchedMsg{run: r}
	// The loop queues some row writes without waiting for them to land (a
	// restore, a failed launch's delete). The checks below must see them.
	st.FlushWrites()
	now, err := st.Get(sess.ID)
	if errors.Is(err, sql.ErrNoRows) {
		done.err = fmt.Errorf("%s is no longer on the board; nothing relaunched", sess.Name)
		return done
	}
	if err != nil {
		done.err = err
		return done
	}
	if now.Archived != sess.Archived {
		done.err = fmt.Errorf("%s was filed or restored while it was coming back; nothing relaunched", sess.Name)
		return done
	}
	if driver.Exists(sess.ID) {
		done.err = fmt.Errorf("session %s is still running; revive only applies to dead sessions", sess.Name)
		return done
	}
	if err := driver.Create(sess.ID, sess.Cwd, r.command, r.env, r.width, r.height); err != nil {
		done.err = err
		return done
	}
	launchedAt := time.Now()
	if err := st.SetAgentLaunchedAt(sess.ID, launchedAt); err != nil {
		_ = driver.Kill(sess.ID)
		done.err = err
		return done
	}
	done.launchedAt = launchedAt
	if err := driver.SetLabel(sess.ID, r.label); err != nil {
		done.err = err
		return done
	}
	if err := st.UpdateStatus(sess.ID, status.Starting); err != nil {
		done.err = err
		return done
	}
	// A live agent under an archived row runs where no sweep looks.
	if sess.Archived {
		if err := st.SetArchived(sess.ID, false); err != nil {
			done.err = err
			return done
		}
	}
	accounts.RecordLaunch(sess.ID, sess.Tool, sess.Account)
	// A leftover ack from the previous life must not swallow the relaunched
	// agent's first finished alert.
	if err := st.SetAcked(sess.ID, false); err != nil {
		done.err = err
		return done
	}
	if r.wake {
		if err := st.RemoveHibernated([]string{sess.ID}); err != nil {
			logging.Warn("woken session still on the hibernated set", "session", sess.ID, logging.Err(err))
		}
	}
	return done
}

// landRelaunch is a relaunch's command back on the loop. The loaded rows
// take what the command wrote, the status line says what happened as the
// key did when it launched in place, and then's step runs if the operator
// is still on the row in the list. One who moved on is left where they are.
func (m *Model) landRelaunch(msg relaunchedMsg) tea.Cmd {
	r := msg.run
	id := r.sess.ID
	delete(m.relaunching, id)
	if r.warm {
		return m.landTriageWarm(msg)
	}
	if !r.landed {
		// A pane that came up stays up when a write after it failed, as
		// relaunchSession leaves it, so the row and the queue take it either way.
		if !msg.launchedAt.IsZero() {
			// Entered in the relaunch queue so the automatic relaunches behind
			// it wait on it, as relaunchSession enters one.
			if dir := m.configDir(); dir != "" && m.slotHeld != id {
				pacer := launchpace.FromConfig(dir, m.cfg.Relaunch, nil, false)
				m.writePaceOffLoop(func() { pacer.Record(id) })
			}
			if msg.err == nil && r.wake {
				m.hibernated = slices.DeleteFunc(slices.Clone(m.hibernated), func(h string) bool { return h == id })
			}
			m.bindReviveLocally(id, msg.launchedAt)
			m.rebuildRows()
		}
		if msg.err != nil {
			m.reportLaunchError(msg.err)
			return nil
		}
	}
	if r.wake {
		m.reportDone("woke " + m.displayName(r.sess) + " from hibernation on its conversation")
	} else {
		m.errBar.text = joinNotices(m.relaunchNotice(r.sess), m.degradedResumeNotice(r.sess))
	}
	m.requestRefresh()
	return m.enterWokenRow(id, r.then)
}

// enterWokenRow runs then's step for id, whose pane a relaunch just brought
// up, if the operator is still on its row in the list. One who moved on is
// left where they are.
func (m *Model) enterWokenRow(id string, then relaunchThen) tea.Cmd {
	sel, ok := m.selected()
	if !ok || sel.ID != id || m.mode != modeList {
		return nil
	}
	// The pane just came up and is reprinting its conversation, so focus
	// goes in on a placeholder and an attach waits until the pane settles
	// (wakehold.go).
	switch then {
	case relaunchThenFocus:
		hold := m.startWakeHold(sel, false)
		_, cmd := m.enterFocus(sel)
		return tea.Batch(hold, cmd)
	case relaunchThenAttach:
		return m.startWakeHold(sel, true)
	}
	return nil
}
