package ui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A manager that starts up to find its panes gone -- the tmux server was
// restarted, or the box rebooted -- already holds everything needed to bring
// the fleet back. It never holds the launch to ask about them: each session
// that stopped without the operator ending it is marked on its row, the
// attention filter (w) keeps it, and V revives rows that can launch without
// input. The operator can pick a conversation on any remaining row.
//
// The check runs once, on the first pass whose statuses are real. A session
// that dies while the manager is up is ordinary attrition; it reads dead like
// any other and is not marked.

// diedMark is the agent run the startup pass marked, so a row revived and
// lost again is not still wearing the mark.
type diedMark struct {
	launched time.Time
}

// classifyDeadRows sorts the dead rows into the ones that stopped without the
// operator ending them, which it returns in list order, and the rest. A row
// the operator ended on purpose is never returned; see endclass.go.
func (m *Model) classifyDeadRows(ev endEvidence) ([]store.Session, endLedger) {
	out := make([]store.Session, 0, len(m.sessions))
	ends := endLedger{}
	for _, sess := range m.sessions {
		if sess.Archived || sess.Status != status.Dead {
			continue
		}
		class := classifyEnd(sess, ev)
		if live, running := m.supersededBy(sess); running {
			class = endClass{endSuperseded, "its conversation is running in " + live.Name}
		}
		ends[sess.ID] = class
		if class.verdict == endByOperator || class.verdict == endSuperseded {
			continue
		}
		out = append(out, sess)
	}
	return out, ends
}

// isDiedWhileClosed reports a row the startup pass marked, for as long as it
// is still the same dead agent run.
func (m *Model) isDiedWhileClosed(sess store.Session) bool {
	mark, ok := m.diedWhileClosed[sess.ID]
	return ok && !sess.Archived && sess.Status == status.Dead && mark.launched.Equal(sess.LaunchTime())
}

func (m *Model) markDied(sessions []store.Session) {
	if len(sessions) == 0 {
		return
	}
	m.diedWhileClosed = make(map[string]diedMark, len(sessions))
	for _, sess := range sessions {
		m.diedWhileClosed[sess.ID] = diedMark{launched: sess.LaunchTime()}
	}
}

// noteAdopted says what an adopt scan took. Panes kept as they are get the
// toast that offers to bring them in (adoptoffer.go) when the board adopted
// them while running; the startup scan's batch, which may be every agent
// the operator has, is only counted, and a on a row brings one in.
func (m *Model) noteAdopted(msg adoptedMsg) {
	first := !m.adoptFirstDone
	m.adoptFirstDone = true
	if !m.restoreChecked {
		m.adoptFinishedAt = time.Now()
	}
	n := len(msg.ids)
	if n == 0 {
		return
	}
	mode := msg.outsideMode
	if mode == "" {
		mode = m.outsidePanesMode()
	}
	switch mode {
	case paneAdopt:
		if !first {
			m.offerAdopted(msg.ids, time.Now())
			return
		}
		m.reportDone(fmt.Sprintf("%d agent %s started outside the board added as-is; %s on one brings it in",
			n, plural(n, "pane", "panes"), m.keyFor(keymap.ContextList, keymap.BringIn)))
	case paneRelaunch:
		if m.restoreArmed {
			m.reportDone(fmt.Sprintf("%d agent %s started outside the board; taking %s over once idle",
				n, plural(n, "pane", "panes"), plural(n, "it", "them")))
		}
	}
}

// markDiedSessions runs once, on the first refresh that could see real
// statuses from a post-adoption poll. Before the first poll every row reads dead,
// and before adoption finishes a running conversation can look lost.
//
// It never changes the screen. "mark" flags the rows and says so in one line;
// "resume" brings back the ones that clearly died and marks the unclear ones;
// "never" leaves them unmarked with a line pointing at V. Panes started outside the board are the
// takeover's unless the settings say to ignore them, which is applied here.
// What it returns runs the resume, one session at a time (see
// bulkrelaunch.go).
func (m *Model) markDiedSessions(listedAt time.Time) (reopen tea.Cmd) {
	if !m.restoreArmed || m.restoreChecked || !m.adoptFirstDone || !listedAt.After(m.adoptFinishedAt) {
		return nil
	}
	m.restoreChecked = true
	evidence := m.loadEndEvidence()
	candidates, ends := m.classifyDeadRows(evidence)
	m.recordStartupRecovery(ends, evidence.parked)
	var notices []string
	reviveAll := m.keyOr(keymap.ContextList, keymap.ReviveAll, "revive all")

	switch m.reopenSessionsMode() {
	case reopenResume:
		var died, marked []store.Session
		unclear, pickers := 0, 0
		for _, sess := range candidates {
			switch {
			case m.usesResumePicker(sess):
				pickers++
				marked = append(marked, sess)
			case ends[sess.ID].verdict == endDied:
				died = append(died, sess)
			default:
				unclear++
				marked = append(marked, sess)
			}
		}
		m.markDied(marked)
		if len(died) > 0 {
			_, reopen = m.reviveMany(died, "", "", false)
			notices = append(notices, fmt.Sprintf("attempted to reopen %d %s that died (settings: on reopen)",
				len(died), plural(len(died), "session", "sessions")))
		}
		if unclear > 0 {
			notices = append(notices, fmt.Sprintf("%d with an unclear end marked %s, left for %s", unclear, diedGlyph(), reviveAll))
		}
		if pickers > 0 {
			notices = append(notices, individualResumeNotice(pickers))
		}
	case reopenNever:
		if len(candidates) > 0 {
			notices = append(notices, fmt.Sprintf("%d %s stopped without you ending them; %s revives (settings: on reopen)",
				len(candidates), plural(len(candidates), "session", "sessions"), reviveAll))
		}
	default:
		if len(candidates) > 0 {
			m.markDied(candidates)
			notices = append(notices, fmt.Sprintf("%d %s stopped without you ending them, marked %s; %s revives sessions in view",
				len(candidates), plural(len(candidates), "session", "sessions"), diedGlyph(), reviveAll))
		}
	}

	if m.outsidePanesMode() == paneIgnore {
		n, leave := m.leaveOutPanes(m.adoptedCandidates())
		reopen = tea.Batch(reopen, leave)
		if n > 0 {
			notices = append(notices, fmt.Sprintf("%d outside %s left off the board (settings: outside panes)",
				n, plural(n, "pane", "panes")))
		}
	}

	if len(notices) > 0 {
		if m.errBar.text != "" && !m.errBar.worked() {
			m.errBar.text += "; " + strings.Join(notices, "; ")
			return reopen
		}
		m.reportDone(strings.Join(notices, "; "))
	}
	return reopen
}
