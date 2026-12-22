package ui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/relayask"
)

func (m *Model) openNativeApproval(ref string) (tea.Model, tea.Cmd) {
	m.mode = modeList
	sessionID, _, ok := relayask.ParseNativeRef(ref)
	if !ok {
		m.errBar.text = "paste the full open approval action from the relay"
		return m, nil
	}
	sess, err := m.store.Get(sessionID)
	if err != nil || sess.Tool != "codex" {
		m.errBar.text = "approval unknown: its Codex session is unavailable"
		return m, nil
	}
	target, adopted := m.tmux.AdoptedTarget(sess.ID)
	if adopted != (sess.TmuxPaneID != "") || adopted && (target.Socket != sess.TmuxSocket || target.Name != sess.TmuxPaneID) {
		m.errBar.text = "approval unknown: the board is still updating its pane binding"
		return m, nil
	}
	var raw string
	var live *relayask.NativeApproval
	at := time.Now()
	if !sess.Archived {
		if raw, err = m.tmux.CapturePane(sess.ID); err == nil {
			live, err = relayask.ObserveNative(m.store, sess, m.engine, raw, at)
			if err != nil {
				m.errBar.text = "approval unknown: could not record its live pane"
				return m, nil
			}
		}
	}
	if live == nil || live.Ref != ref {
		outcome, err := relayask.NativeResult(m.store, sess, ref, live)
		if err != nil {
			m.errBar.text = "approval unknown: could not read its outcome"
			return m, nil
		}
		m.errBar.text = fmt.Sprintf("approval %s: %s", outcome.State, outcome.Evidence)
		return m, nil
	}

	m.leaveReviewsTab(false)
	m.openFoldsOver(sess)
	m.rebuildRows()
	if !m.focusSession(sess.ID) {
		m.errBar.text = "the live approval's session is outside this board view"
		return m, nil
	}
	m.clearPreviewState()
	m.previewGen++
	model, cmd := m.focusSelected()
	if m.mode != modeFocus {
		// The approval is live but the board could not hand its pane over;
		// saying nothing would look like the action had worked.
		if m.errBar.text == "" {
			m.errBar.text = "approval live, but its session could not be focused: open " + sess.Name + " from the list"
		}
		return model, cmd
	}
	m.preview = raw
	return model, tea.Batch(cmd, m.schedulePreview())
}

func (m *Model) displayPreview() string {
	sess, ok := m.selected()
	if ok && sess.Tool == "codex" {
		if _, approval := relayask.ApprovalScreen(sess.Tool, m.preview); approval {
			return logging.ScrubWrapped(ansi.Strip(m.preview))
		}
	}
	return m.preview
}
