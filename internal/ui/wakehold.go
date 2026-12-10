package ui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
)

// A woken session comes back through its CLI's resume, and claude --resume
// reprints the whole conversation into the new pane before it draws its
// prompt. Focus went in the moment the pane was up, so the operator watched
// every frame of that reprint scroll past at the streaming cadence, and an
// attach put them in front of it full screen.
//
// The board holds the pane instead. Until the agent is at its prompt on a
// screen that has stopped changing, a placeholder stands where its preview
// would be, no preview capture is taken or painted for it, and an attach
// waits. One slow check looks meanwhile, and wakeHoldLimit bounds the wait
// for an agent that never settles.

const (
	wakeHoldEvery = 250 * time.Millisecond
	wakeHoldLimit = 10 * time.Second
)

// wakeHold is one woken pane held off screen. The zero value holds nothing.
type wakeHold struct {
	id    string
	name  string
	tool  string
	until time.Time
	// attach is an attach asked for on the row, which goes in at the release.
	attach bool
	// last is the screen the previous check read, which the next must match.
	last string
	gen  uint64
}

// wakeHoldCheckMsg is one check's look at a held pane.
type wakeHoldCheckMsg struct {
	id      string
	gen     uint64
	screen  string
	at      time.Time
	settled bool
	// gone is a pane the check could not read: there is nothing to wait for.
	gone bool
}

// heldForWake reports whether id's pane is held off screen.
func (m *Model) heldForWake(id string) bool {
	return id != "" && m.wakeHold.id == id
}

// selectedHeldForWake is heldForWake for the row under the cursor. It runs
// on every frame and tick, so the common case -- nothing held -- returns
// before looking up the selection.
func (m *Model) selectedHeldForWake() bool {
	if m.wakeHold.id == "" {
		return false
	}
	sess, ok := m.selected()
	return ok && m.heldForWake(sess.ID)
}

// startWakeHold holds sess's freshly woken pane, with attach to follow at
// the release when the operator asked for one.
func (m *Model) startWakeHold(sess store.Session, attach bool) tea.Cmd {
	m.wakeHoldGen++
	m.wakeHold = wakeHold{
		id:     sess.ID,
		name:   m.displayName(sess),
		tool:   sess.Tool,
		until:  time.Now().Add(wakeHoldLimit),
		attach: attach,
		gen:    m.wakeHoldGen,
	}
	return tea.Batch(m.wakeHoldCheck(), m.startStartupTick())
}

// wakeHoldCheck reads the held pane once, a beat from now, off the loop.
func (m *Model) wakeHoldCheck() tea.Cmd {
	h := m.wakeHold
	driver, engine := m.tmux, m.engine
	composer := m.cfg.Tools[h.tool].ActivityCutoff != ""
	return tea.Tick(wakeHoldEvery, func(time.Time) tea.Msg {
		msg := wakeHoldCheckMsg{id: h.id, gen: h.gen}
		if driver == nil {
			msg.gone = true
			return msg
		}
		screen, err := driver.CapturePane(h.id)
		if err != nil {
			msg.gone = true
			return msg
		}
		msg.screen, msg.at = screen, time.Now()
		msg.settled = wakeSettled(engine, h.tool, composer, h.last, screen)
		return msg
	})
}

// wakeSettled is the readiness the relaunch queue waits on
// (sessioncmd.RelaunchRested): something drawn, the composer up for a tool
// that names one, and the agent neither starting nor working. A reprint can
// pass that mid-stream -- a replayed prompt reads like the composer -- so
// the screen must also be the one the previous check saw.
func wakeSettled(engine *status.Engine, tool string, composer bool, last, screen string) bool {
	clean := ansi.Strip(screen)
	if strings.TrimSpace(clean) == "" || screen != last {
		return false
	}
	if engine == nil {
		return true
	}
	if composer {
		if _, drawn := engine.ActivityRegion(tool, clean); !drawn {
			return false
		}
	}
	state, _ := engine.Match(tool, clean)
	return state != status.Working && state != status.Starting
}

// applyWakeHoldCheck carries the hold on another beat, or ends it once the
// pane settled, went away or ran out of time.
func (m *Model) applyWakeHoldCheck(msg wakeHoldCheckMsg) tea.Cmd {
	if msg.gen != m.wakeHold.gen || !m.heldForWake(msg.id) {
		return nil
	}
	if msg.gone {
		m.wakeHold = wakeHold{}
		return nil
	}
	if !msg.settled && time.Now().Before(m.wakeHold.until) {
		m.wakeHold.last = msg.screen
		return m.wakeHoldCheck()
	}
	return m.releaseWakeHold(msg.screen, msg.at)
}

// releaseWakeHold puts the held pane back on screen with the screen its last
// check read, and sends in the attach that waited on it if the operator is
// still on the row in the list.
func (m *Model) releaseWakeHold(screen string, at time.Time) tea.Cmd {
	h := m.wakeHold
	m.wakeHold = wakeHold{}
	// The focused tick skipped the pane throughout; the next takes its look
	// whatever the activity stamp says.
	m.focusCaptureFor = ""
	sel, ok := m.selected()
	if !ok || sel.ID != h.id {
		return nil
	}
	if screen != "" {
		m.setPreviewAt(screen, at)
	}
	if h.attach && m.mode == modeList && m.attachedID == "" {
		_, cmd := m.enterAttach(sel)
		return cmd
	}
	return m.paneStateCmd(h.id)
}

// endWakeHold ends the hold on a pane the operator has typed into: what they
// typed is theirs to see, reprint or not. The next focused tick paints it.
func (m *Model) endWakeHold(id string) {
	if m.heldForWake(id) {
		m.wakeHold = wakeHold{}
		m.focusCaptureFor = ""
	}
}

// wakeHoldLines is the placeholder drawn where the held pane would be.
func (m *Model) wakeHoldLines(width, height int) []contentLine {
	m.pane.box = paneBox{}
	label := "waking " + m.wakeHold.name + " on its conversation…"
	var lines []contentLine
	for _, line := range ringLoader(width, height, label, m.startupPhase) {
		lines = append(lines, contentLine{text: previewLine(line, width), raw: true})
	}
	return lines
}
