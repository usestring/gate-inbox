// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package ui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/logging"
)

// The holding box: what a box or auto launch waits in while placement is
// being asked. Placement is an SSH round trip to each worker (see
// pickhost.go), and until it answers the launch has nowhere to go: the
// operator was left on the list, where the keys they typed for the new
// session did list things instead. Here those keys type the session's
// first prompt instead, and the prompt rides the launch once placement
// answers — into the launch command on this machine, or in the launch
// request to a worker — so it reaches the agent as its first message
// rather than as a send raced against a booting pane.
//
// Enter in the box means "start with this prompt": pressed before
// placement answers, it is remembered and the launch carries the text
// when it fires; pressed after, it fires at once. Placement answering
// while the box is still being typed into does not fire either: the
// decision is kept and the box says where the session will start, so
// finishing the sentence costs nothing but the typing. Esc cancels the
// launch outright — nothing has started yet, so cancelling is free, and
// the late placement answer is dropped by generation. A box nobody types
// in fires the moment placement answers, exactly as the launch did
// before the box existed.

// placingState is one holding box: the launch it is waiting on, the
// prompt being typed into it, and — once placement has answered — the
// launch itself, kept until Enter fires it or the box was never typed
// into and it fires at once.
type placingState struct {
	gen    uint64
	tool   string
	prompt composer
	// ready is Enter pressed before placement answered: the launch
	// carries whatever the box then says when it fires.
	ready bool
	// status is the line above the prompt: what is being asked, and once
	// placement answers, where the session will start.
	status string
	// remote marks a decided launch whose destination is a worker, whose
	// prompt cannot carry a pasted image's path.
	remote bool
	// fire starts the decided launch with the box's prompt. Nil until
	// placement answers, and once the launch has started.
	fire func(prompt string) (tea.Model, tea.Cmd)
	// starting marks the launch itself running in the background
	// (instant launches run off the loop, see instantasync.go): the
	// prompt snapshot is taken, the box stays up, and its prompt now
	// collects follow-up text to push when the pane lands.
	starting bool
	// startedID is the session a finished start landed while follow-up
	// text was still in the box: Enter pushes it, esc opens the
	// session discarding it.
	startedID string
}

// typing reports whether the box holds anything to send: text, or a
// pasted image still taking its chip's place.
func (p *placingState) typing() bool {
	return p.prompt.message() != "" || len(p.prompt.attachments) > 0
}

// openPlacing puts the holding box up for tool ("" while auto is still
// deciding which CLI starts) with status as its opening line.
func (m *Model) openPlacing(tool, status string) {
	m.placingSeq++
	prompt := promptField()
	prompt.gen = m.nextComposerGen()
	prompt.input.Focus()
	m.placing = placingState{gen: m.placingSeq, tool: tool, prompt: prompt, status: status}
	m.errBar.text = ""
	m.mode = modePlacing
}

// clearPlacing takes the holding box down. Its generation goes with it,
// so a placement answer still in flight for it no longer matches and is
// dropped when it lands.
func (m *Model) clearPlacing() {
	m.placing.prompt.release()
	m.placing = placingState{}
	if m.mode == modePlacing {
		m.mode = modeList
	}
}

// placingLive reports whether gen is the holding box now on screen.
func (m *Model) placingLive(gen uint64) bool {
	return gen != 0 && m.mode == modePlacing && m.placing.gen == gen
}

// beginPlacingStart marks the holding box's launch as started: the
// prompt snapshot is taken (by the caller), the box stays up showing
// the start, and its prompt starts empty as the follow-up buffer for
// text typed while the launch runs. A zero gen opens a box for the
// start and returns its generation, so a choice that never waited on
// placement is typeable from the moment it is chosen too.
func (m *Model) beginPlacingStart(gen uint64, tool string) uint64 {
	if gen == 0 {
		m.openPlacing(tool, "starting…")
		gen = m.placing.gen
	}
	if m.placingLive(gen) {
		m.placing.starting = true
		m.placing.fire = nil
		m.placing.ready = false
		m.placing.status = "starting…"
		m.placing.prompt.release()
		m.placing.prompt.input.SetValue("")
	}
	return gen
}

// decidePlacing is placement's answer landing in the holding box: it
// keeps the launch placement settled on, and fires it now unless the
// operator is mid-sentence in the box. remote says the launch goes to a
// worker. A box already marked ready fires with the prompt it holds, the
// same checks Enter applies. The caller has checked the box is live.
func (m *Model) decidePlacing(status string, remote bool, fire func(prompt string) (tea.Model, tea.Cmd)) (tea.Model, tea.Cmd) {
	m.placing.fire = fire
	m.placing.remote = remote
	m.placing.status = status
	if m.placing.ready || !m.placing.typing() {
		return m.firePlacing()
	}
	return m, nil
}

// firePlacing starts the decided launch with the holding box's prompt.
// The refusals it can still make — a prompt opening with the "-" every
// CLI would read as a flag, an image still being read, an image a worker
// could not open — leave the box up with the reason in the error bar,
// because the text is the operator's and dropping it silently is worse
// than making them fix it.
func (m *Model) firePlacing() (tea.Model, tea.Cmd) {
	if m.placing.prompt.pasting() {
		m.errBar.text = "still reading the pasted image - try again in a moment"
		return m, nil
	}
	text := m.placing.prompt.message()
	if strings.HasPrefix(text, "-") {
		m.errBar.text = `prompt cannot start with "-": the tool would read it as a flag`
		return m, nil
	}
	if m.placing.remote && len(m.placing.prompt.attachments) > 0 {
		m.errBar.text = "a worker cannot read an image pasted here: remove it (backspace over its chip) or esc to cancel"
		return m, nil
	}
	fire := m.placing.fire
	if fire == nil {
		m.clearPlacing()
		return m, nil
	}
	// The fire decides the box's fate: an async instant launch keeps it
	// up in its starting state (beginPlacingStart), a worker launch
	// keeps it until its landing takes it down, and a synchronous one
	// clears it itself.
	return fire(text)
}

func (m *Model) handlePlacingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch keyName(msg) {
	case "esc":
		if m.placing.startedID != "" {
			// The session is up and the box only holds unsent
			// follow-up text: esc opens the session, discarding it.
			id := m.placing.startedID
			m.clearPlacing()
			return m.landInNewSession(id)
		}
		gen, tool := m.placing.gen, m.placing.tool
		m.clearPlacing()
		logging.Info("box launch cancelled in the holding box", "tool", tool, "generation", gen)
		return m, nil
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		if m.placing.startedID != "" {
			// Push the follow-up text typed during the start into
			// the session that landed, then go to it.
			id := m.placing.startedID
			text := strings.TrimSpace(m.placing.prompt.message())
			sess, ok := m.sessionByID(id)
			m.clearPlacing()
			if ok {
				m.pushFollowUp(sess, text)
			}
			return m.landInNewSession(id)
		}
		if m.placing.starting {
			// The launch is already running with its prompt
			// snapshot taken: whatever is typed now is follow-up
			// text, pushed when the pane lands.
			m.placing.ready = true
			m.placing.status = "starting… your text pushes when it is up"
			m.errBar.text = ""
			return m, nil
		}
		text := m.placing.prompt.message()
		if strings.HasPrefix(text, "-") {
			m.errBar.text = `prompt cannot start with "-": the tool would read it as a flag`
			return m, nil
		}
		if m.placing.fire != nil {
			return m.firePlacing()
		}
		// Placement has not answered yet: remember that Enter was
		// pressed, and the launch carries the prompt when it fires.
		// Typing may continue and amend it until then.
		m.placing.ready = true
		m.errBar.text = ""
		return m, nil
	case "up", "down":
		if cmd, stepped := m.placing.prompt.stepRow(msg); stepped {
			return m, cmd
		}
		return m, m.placing.prompt.typeKey(msg)
	}
	if cmd, handled := m.composerKey(composerPlacing, msg); handled {
		return m, cmd
	}
	if msg.Text != "" || unicode.IsPrint(msg.Code) {
		return m, m.placing.prompt.typeKey(msg)
	}
	return m, m.placing.prompt.typeKey(msg)
}

func (m *Model) viewPlacing() string {
	inner := m.formValueWidth()
	m.placing.prompt.input.SetWidth(inner)

	title := "◆ Starting"
	if m.placing.tool != "" {
		title += " " + m.placing.tool
	}
	var b strings.Builder
	if m.placing.status != "" {
		b.WriteString(spaces(formLabelColumn) + subtleStyle.Render(m.placing.status) + "\n")
	}
	b.WriteString(formField("prompt", m.placing.prompt.renderChips(m.placing.prompt.input.View()), true))

	enter := "start when ready"
	esc := "cancel"
	switch {
	case m.placing.startedID != "":
		enter = "push into session"
		esc = "open session"
	case m.placing.starting && m.placing.ready:
		enter = "text will push when up"
	case m.placing.starting:
		enter = "push text when ready"
	case m.placing.fire != nil:
		enter = "start now"
	case m.placing.ready:
		enter = "will start with your prompt"
	}
	hint := [][2]string{{"enter", enter}, {"esc", esc}}
	return m.card(title, strings.TrimRight(b.String(), "\n"), hint)
}
