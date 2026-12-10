package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/store"
)

// Reopening the board after a while away can find two things: the board's own
// sessions stopped, and agent panes somebody started by hand in the meantime.
// The first are marked on the list (diedwhileclosed.go), never asked about.
// The second needs no question: the adopt scan puts such a pane on the board
// as it is, where the global hooks and the MCP relay give a Claude Code pane
// the board's status, tools and steering with nothing restarted. Ending the
// operator's process to relaunch it as a board session (takeover.go) is
// theirs to ask for: a on its row or on the toast that names it
// (adoptoffer.go), or the "take them over once idle" setting.

// Settings keys and their values. "mark" is the default for reopen_sessions;
// outside_panes defaults to keeping panes as they are.
const (
	reopenSessionsSetting = "reopen_sessions"
	outsidePanesSetting   = "outside_panes"
	// outsidePanesDecidedSetting remembers the panes left off the board, so
	// the scan does not take them again. See paneDecisions.
	outsidePanesDecidedSetting = "outside_panes_decided"

	reopenMark   = "mark"
	reopenResume = "resume"
	reopenNever  = "never"

	paneAdopt    = "adopt"
	paneRelaunch = "relaunch"
	paneIgnore   = "ignore"
)

var (
	reopenSessionsModes = []string{reopenMark, reopenResume, reopenNever}
	outsidePanesModes   = []string{paneAdopt, paneRelaunch, paneIgnore}
)

// normalizeReopenSessions reads a stored "ask", from before the board stopped
// asking at startup, as the default.
func normalizeReopenSessions(mode string) string {
	for _, known := range reopenSessionsModes {
		if mode == known {
			return mode
		}
	}
	return reopenMark
}

// normalizeOutsidePanes reads a stored "ask", from before the card stopped
// asking about panes, as the default.
func normalizeOutsidePanes(mode string) string {
	for _, known := range outsidePanesModes {
		if mode == known {
			return mode
		}
	}
	return paneAdopt
}

// reopenSessionsLabel and outsidePanesLabel are the settings rows' words.
func reopenSessionsLabel(mode string) string {
	switch normalizeReopenSessions(mode) {
	case reopenResume:
		return "always resume the ones that died"
	case reopenNever:
		return "leave them unmarked"
	}
	return "mark them in the list"
}

func outsidePanesLabel(mode string) string {
	switch normalizeOutsidePanes(mode) {
	case paneRelaunch:
		return "take them over once idle"
	case paneIgnore:
		return "ignore them"
	}
	return "keep them as-is"
}

func (m *Model) storedMode(key string, normalize func(string) string) string {
	return storedSetting(m.store, key, normalize)
}

// storedSetting is storedMode for code that holds the store but not the
// model: a command reading a setting off the event loop.
func storedSetting(st *store.Store, key string, normalize func(string) string) string {
	if st == nil {
		return normalize("")
	}
	value, err := st.Setting(key)
	if err != nil {
		logging.Info("setting unreadable", "key", key, logging.Err(err))
	}
	return normalize(value)
}

func (m *Model) reopenSessionsMode() string {
	return m.storedMode(reopenSessionsSetting, normalizeReopenSessions)
}

func (m *Model) outsidePanesMode() string {
	return m.storedMode(outsidePanesSetting, normalizeOutsidePanes)
}

// paneDecisions is the ledger of panes left off the board. Such a pane has no
// row, so its answer is keyed by where it is and the process it runs
// (paneDecisionKey). The process is in the key because tmux numbers panes
// afresh when its server restarts, and a pane id alone would carry a "leave
// this out" onto a stranger. Keys without a "|" are per-row answers from when
// the reopen card asked about panes; nothing reads them any more.
type paneDecisions map[string]string

func paneDecisionKey(socket, paneID string, pid int) string {
	return fmt.Sprintf("%s|%s|%d", socket, paneID, pid)
}

func loadPaneDecisions(st *store.Store) paneDecisions {
	decided := paneDecisions{}
	if st == nil {
		return decided
	}
	raw, err := st.Setting(outsidePanesDecidedSetting)
	if err != nil || raw == "" {
		return decided
	}
	if err := json.Unmarshal([]byte(raw), &decided); err != nil {
		logging.Info("outside pane decisions unreadable", logging.Err(err))
		return paneDecisions{}
	}
	return decided
}

func savePaneDecisions(st *store.Store, decided paneDecisions) error {
	if st == nil {
		return nil
	}
	if len(decided) == 0 {
		return st.SetSetting(outsidePanesDecidedSetting, "")
	}
	raw, err := json.Marshal(decided)
	if err != nil {
		return err
	}
	return st.SetSetting(outsidePanesDecidedSetting, string(raw))
}

// ignoredPaneKeys is the part of the ledger the adopt scan reads: panes it
// must not take again.
func (d paneDecisions) ignoredPaneKeys() map[string]bool {
	keys := map[string]bool{}
	for key, choice := range d {
		if choice == paneIgnore && strings.Contains(key, "|") {
			keys[key] = true
		}
	}
	return keys
}

type panesLeftOutMsg struct {
	panes []store.Session
	pids  []int
}

// leaveOutPanes takes panes off the board without touching them and keeps
// the scan from taking them again, which is what "ignore them" means for a
// pane that was already adopted. It reports how many it is leaving out. The
// ledger keys a pane by its PID, a tmux fork per pane, so those are read off
// the loop and panesLeftOut finishes the job; until then the rows stay.
func (m *Model) leaveOutPanes(panes []store.Session) (int, tea.Cmd) {
	var leaving []store.Session
	for _, sess := range panes {
		if !m.leavingOut[sess.ID] {
			leaving = append(leaving, sess)
		}
	}
	if len(leaving) == 0 {
		return 0, nil
	}
	if m.leavingOut == nil {
		m.leavingOut = map[string]bool{}
	}
	if m.takeover.tried == nil {
		m.takeover.tried = map[string]bool{}
	}
	for _, sess := range leaving {
		m.leavingOut[sess.ID] = true
		// The row stays up until its PID is read, and a takeover pass in
		// between would end the process the operator asked to leave alone.
		// Counting it tried keeps "take them over once idle" from owing it
		// again.
		delete(m.takeover.pending, sess.ID)
		m.takeover.tried[sess.ID] = true
	}
	driver := m.tmux
	return len(leaving), func() tea.Msg {
		pids := make([]int, len(leaving))
		if driver != nil {
			for i, sess := range leaving {
				pids[i], _ = driver.PanePID(sess.ID)
			}
		}
		return panesLeftOutMsg{panes: leaving, pids: pids}
	}
}

// panesLeftOut records the panes in the ledger before it takes their rows
// away, so a scan between the two still finds them decided. A row whose pane
// changed while the PIDs were read is left alone.
func (m *Model) panesLeftOut(msg panesLeftOutMsg) {
	current := make(map[string]store.Session, len(m.sessions))
	for _, sess := range m.sessions {
		current[sess.ID] = sess
	}
	var panes []store.Session
	decided := loadPaneDecisions(m.store)
	for i, sess := range msg.panes {
		delete(m.leavingOut, sess.ID)
		now, ok := current[sess.ID]
		if !ok || now.TmuxSocket != sess.TmuxSocket || now.TmuxPaneID != sess.TmuxPaneID {
			continue
		}
		decided[paneDecisionKey(sess.TmuxSocket, sess.TmuxPaneID, msg.pids[i])] = paneIgnore
		delete(decided, sess.ID)
		panes = append(panes, sess)
	}
	if len(panes) == 0 {
		return
	}
	if err := savePaneDecisions(m.store, decided); err != nil {
		m.errBar.text = "saving the panes left out: " + err.Error()
	}
	m.forgetOutsidePanes(panes)
}

// forgetOutsidePanes takes rows off the board and leaves their panes running,
// the way the poller forgets a pane that closed.
func (m *Model) forgetOutsidePanes(panes []store.Session) {
	if len(panes) == 0 {
		return
	}
	ids := make(map[string]bool, len(panes))
	for _, sess := range panes {
		ids[sess.ID] = true
		if m.poller != nil {
			if err := m.poller.forgetAdopted(sess.ID); err != nil {
				m.errBar.text = "leaving out " + sess.Name + ": " + err.Error()
			}
		} else if m.store != nil {
			if err := ignoreDeletedSession(m.store.Delete(sess.ID)); err != nil {
				m.errBar.text = "leaving out " + sess.Name + ": " + err.Error()
			}
		}
	}
	kept := m.sessions[:0]
	for _, sess := range m.sessions {
		if !ids[sess.ID] {
			kept = append(kept, sess)
		}
	}
	m.sessions = kept
	m.rebuildRows()
}
