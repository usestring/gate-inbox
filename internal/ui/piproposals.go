package ui

import (
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/piproposals"
	"github.com/usestring/gate-inbox/internal/store"
)

// piProposalsState is the Classifier card's list of the Pi gate's
// proposals (package piproposals): the waiting ones, to approve or reject,
// then those the gate's check refused or whose model call failed, to read.
type piProposalsState struct {
	open   bool
	cursor int
	rows   []store.PiGateProposal
	// waiting is how many rows wait on the user, for the card's summary.
	waiting int
}

// loadPiProposals reads the proposals the card shows.
func (m *Model) loadPiProposals() {
	rows, err := m.store.PiGateProposals(store.PiProposalWaiting, store.PiProposalRefused, store.PiProposalFailed)
	if err != nil {
		m.errBar.text = "reading the Pi gate's proposals: " + err.Error()
		return
	}
	// Waiting first, newest first within each status, as the store lists
	// them.
	var waiting, rest []store.PiGateProposal
	for _, p := range rows {
		if p.Status == store.PiProposalWaiting {
			waiting = append(waiting, p)
		} else {
			rest = append(rest, p)
		}
	}
	m.settings.piProposals.rows = append(waiting, rest...)
	m.settings.piProposals.waiting = len(waiting)
	m.settings.piProposals.cursor = min(m.settings.piProposals.cursor, max(len(m.settings.piProposals.rows)-1, 0))
}

// piProposalsSummary is the Classifier card's row for the proposals.
func (m *Model) piProposalsSummary() string {
	s := &m.settings.piProposals
	switch {
	case s.waiting > 0:
		return fmt.Sprintf("%d waiting", s.waiting)
	case len(s.rows) > 0:
		return "none waiting"
	case !m.cfg.PiGateProposals.Enabled:
		return "trial off"
	}
	return "none yet"
}

func (m *Model) handlePiProposalsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.settings.piProposals
	switch msg.String() {
	case "up", "k":
		if len(s.rows) > 0 {
			s.cursor = (s.cursor + len(s.rows) - 1) % len(s.rows)
		}
	case "down", "j":
		if len(s.rows) > 0 {
			s.cursor = (s.cursor + 1) % len(s.rows)
		}
	case "a":
		return m, m.decidePiProposal(true)
	case "r":
		return m, m.decidePiProposal(false)
	case "esc":
		s.open = false
	}
	return m, nil
}

// piProposalDecidedMsg is how deciding one proposal came out.
type piProposalDecidedMsg struct {
	id  int64
	err error
}

// decidePiProposal approves or rejects the waiting proposal under the
// cursor. An approval runs the gate's check again first (Engine.Approve),
// with the fixes approved since, and a proposal it no longer passes is
// marked refused rather than approved.
//
// The decision runs off the event loop, after the writes the loop queued
// before it, and the card is read again only once it has landed: a card
// reloaded while the write still waited on the store would show the
// proposal as undecided.
func (m *Model) decidePiProposal(approve bool) tea.Cmd {
	s := &m.settings.piProposals
	if s.cursor >= len(s.rows) || s.rows[s.cursor].Status != store.PiProposalWaiting {
		return nil
	}
	st, id, board, now := m.store, s.rows[s.cursor].ID, piproposals.ForBoard(m.configDir()), m.now()
	return func() tea.Msg {
		st.FlushWrites()
		var err error
		if approve {
			err = board.Approve(st, id, now)
		} else {
			err = st.DecidePiGateProposal(id, false, now)
		}
		return piProposalDecidedMsg{id: id, err: err}
	}
}

func (m *Model) applyPiProposalDecided(msg piProposalDecidedMsg) {
	switch err, id := msg.err, msg.id; {
	case errors.Is(err, piproposals.ErrNoLongerSafe):
		m.errBar.text = fmt.Sprintf("proposal #%d not approved: the gate's check no longer passes it; see its note", id)
	case errors.Is(err, store.ErrPiProposalNotOpen):
		m.errBar.text = fmt.Sprintf("proposal #%d was already decided", id)
	case err != nil:
		m.errBar.text = fmt.Sprintf("deciding proposal #%d: %v", id, err)
	default:
		m.errBar.text = ""
	}
	m.loadPiProposals()
}

func (m *Model) viewPiProposals() string {
	s := &m.settings.piProposals
	width := max(m.cardWidth(), 76)
	if m.width >= 28 {
		width = min(width, m.cardMaxWidth())
	}
	inner := max(cardInnerWidth(width)-4, 20)
	wrap := func(label, text string, style fastStyle) string {
		var out strings.Builder
		for i, line := range strings.Split(ansi.Wordwrap(text, inner-len(label), "-"), "\n") {
			prefix := strings.Repeat(" ", len(label))
			if i == 0 {
				prefix = label
			}
			out.WriteString("    " + mutedStyle.Render(prefix) + style.Render(line) + "\n")
		}
		return out.String()
	}
	var body strings.Builder
	if len(s.rows) == 0 {
		body.WriteString(mutedStyle.Render("No proposals.") + "\n")
	}
	for i, p := range s.rows {
		marker := "  "
		if i == s.cursor {
			marker = lipgloss.NewStyle().Foreground(colorAccent).Render("❯ ")
		}
		status := p.Status
		if status == store.PiProposalWaiting {
			status = "waiting on you"
		}
		body.WriteString(marker + valueStyle.Render(fmt.Sprintf("#%d ", p.ID)) + mutedStyle.Render(fmt.Sprintf("%s · blocked %d× · %s", status, p.Blocks, p.At.Local().Format("Jan 2 15:04"))) + "\n")
		body.WriteString(wrap("calls  ", p.Shape, mutedStyle))
		body.WriteString(wrap("fix    ", piproposals.Summary(p), valueStyle))
		for _, rule := range p.Rules {
			body.WriteString(wrap("rule   ", rule, valueStyle))
		}
		if p.Reason != "" {
			body.WriteString(wrap("why    ", p.Reason, mutedStyle))
		}
		if p.CheckNote != "" {
			body.WriteString(wrap("gate   ", p.CheckNote, mutedStyle))
		}
		body.WriteString(wrap("cost   ", fmt.Sprintf("$%.6f, %s, %d in / %d out tokens", p.CostUSD, p.Model, p.InputTokens, p.OutputTokens), mutedStyle))
	}
	body.WriteString("\n" + mutedStyle.Render(
		"Approving applies the exact rules above to every pi session's\n"+
			"next call, and only those: the gate checks the fix again first.\n"+
			"Nothing is applied without you. Rejecting keeps the gate as is."))
	hint := [][2]string{{"↑↓", "proposal"}, {"esc", "back"}}
	if s.cursor < len(s.rows) && s.rows[s.cursor].Status == store.PiProposalWaiting {
		hint = [][2]string{{"↑↓", "proposal"}, {"a", "approve"}, {"r", "reject"}, {"esc", "back"}}
	}
	return m.cardSized(width, "▣ Pi gate proposals", body.String(), hint)
}
