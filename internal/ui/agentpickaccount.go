package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/accounts"
)

// The new-session box's account row pins a launch to one named account, as
// the switch-account card and the inbox-cleared pane can. Auto, the first
// value, names none and leaves the launch to the operator's account routing.
// The named accounts follow ranked by the quota the build's advisor reports
// left, so the account with the most headroom is one step from auto.

// pickAccountsMsg is a CLI's accounts listing and the advisor's reading of
// each, for the box's account row.
type pickAccountsMsg struct {
	generation uint64
	tool       string
	names      []string
	advice     map[string]extension.AccountState
	err        error
}

// pickShowsAccount is whether the box draws the account row: only for a CLI
// that can be launched on a named account, and only while the launch runs on
// its own login, since a provider takes no account.
func (m *Model) pickShowsAccount() bool {
	name := m.agentPickName()
	if name == "" || m.isShell(name) || m.cfg.Tools[name].AccountEnv == "" {
		return false
	}
	return !m.pickShowsProvider() || m.pickRow().target() == ""
}

// pickAccounts are the account row's choices: auto, then the CLI's named
// accounts ranked. Just auto until the listing lands.
func (m *Model) pickAccounts() []string {
	choices := []string{accountAuto}
	if m.agentPick.accountsTool == m.agentPickName() {
		choices = append(choices, m.agentPick.accounts...)
	}
	return choices
}

// pickAccount is the account the box would launch on, "" for auto. An
// account picked for another CLI does not carry over.
func (m *Model) pickAccount() string {
	if !m.pickShowsAccount() || m.agentPick.accountsTool != m.agentPickName() {
		return ""
	}
	return m.agentPick.account
}

// stepPickAccount moves the account row delta choices on, wrapping.
func (m *Model) stepPickAccount(delta int) {
	choices := m.pickAccounts()
	current := m.pickAccount()
	if current == "" {
		current = accountAuto
	}
	i := max(slices.Index(choices, current), 0)
	next := choices[(i+delta+len(choices))%len(choices)]
	if next == accountAuto {
		next = ""
	}
	m.agentPick.account = next
}

// pickAccountsCmd lists the box's CLI's accounts and asks the advisor about
// them, off the event loop: both can take seconds. Each CLI is asked once
// per box.
func (m *Model) pickAccountsCmd() tea.Cmd {
	if m.mode != modeAgentPick || !m.pickShowsAccount() {
		return nil
	}
	toolName := m.agentPickName()
	if m.agentPick.accountsAsked[toolName] {
		return nil
	}
	if m.agentPick.accountsAsked == nil {
		m.agentPick.accountsAsked = map[string]bool{}
	}
	m.agentPick.accountsAsked[toolName] = true
	tool, generation := m.cfg.Tools[toolName], m.agentPick.generation
	return func() tea.Msg {
		msg := pickAccountsMsg{generation: generation, tool: toolName}
		msg.names, msg.err = accounts.ListCached(tool)
		if msg.err != nil || len(msg.names) == 0 {
			return msg
		}
		if advice, ok := accounts.Advise(tool, toolName, msg.names); ok {
			msg.advice = advice.Accounts
		}
		return msg
	}
}

func (m *Model) finishPickAccounts(msg pickAccountsMsg) {
	if m.mode != modeAgentPick || msg.generation != m.agentPick.generation {
		return
	}
	if msg.err != nil {
		m.errBar.text = "listing " + msg.tool + " accounts: " + msg.err.Error()
		return
	}
	names := make([]string, 0, len(msg.names))
	for _, name := range msg.names {
		names = append(names, accounts.Normalize(name))
	}
	rankAccounts(names, msg.advice)
	m.agentPick.accountsTool, m.agentPick.accounts, m.agentPick.advice = msg.tool, names, msg.advice
	if !slices.Contains(names, m.agentPick.account) {
		m.agentPick.account = ""
	}
}

// accountLeft is the share of an account's quota left, in percent: what its
// fullest usage window has left, since that window is the one that refuses
// first. 0 for a spent account; ok is false when the advisor read no window.
func accountLeft(state extension.AccountState) (left float64, ok bool) {
	if state.Spent {
		return 0, true
	}
	if len(state.Windows) == 0 {
		return 0, false
	}
	used := 0.0
	for _, window := range state.Windows {
		used = math.Max(used, window.Used)
	}
	return math.Max(0, 100-used), true
}

// rankAccounts orders names most quota left first. Accounts the advisor read
// no usage for come after those it did, and spent accounts last; ties keep
// the listing's order.
func rankAccounts(names []string, advice map[string]extension.AccountState) {
	tier := func(name string) int {
		state, known := advice[name]
		_, read := accountLeft(state)
		switch {
		case known && state.Spent:
			return 2
		case known && read:
			return 0
		}
		return 1
	}
	slices.SortStableFunc(names, func(a, b string) int {
		if ta, tb := tier(a), tier(b); ta != tb {
			return ta - tb
		}
		la, _ := accountLeft(advice[a])
		lb, _ := accountLeft(advice[b])
		switch {
		case la > lb:
			return -1
		case la < lb:
			return 1
		}
		return 0
	})
}

// describeAccountUsage is one account's reading in a few words: "72% left ·
// five_hour 28% · seven_day 10%", "spent until …", or "usage unread".
func describeAccountUsage(state extension.AccountState, known bool) string {
	if !known {
		return "usage unread"
	}
	if state.Spent {
		return accounts.DescribeSpent(state, time.Now())
	}
	left, ok := accountLeft(state)
	if !ok {
		return "usage unread"
	}
	parts := []string{fmt.Sprintf("%.0f%% left", left)}
	for _, window := range state.Windows {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", window.Name, window.Used))
	}
	return strings.Join(parts, " · ")
}

// viewPickAccount draws the account row and, while it has focus, the ranked
// accounts under it with each one's usage, so the pick is made knowing what
// each has left.
func (m *Model) viewPickAccount(width int) string {
	if !m.pickShowsAccount() {
		return ""
	}
	shown := accountAuto
	if account := m.pickAccount(); account != "" {
		shown = account
	}
	view := subtleStyle.Render("◂ ") + valueStyle.Render(shown) + subtleStyle.Render(" ▸")
	focused := m.agentPick.focus == pickFocusAccount
	if m.agentPick.accountsTool != m.agentPickName() {
		if focused {
			view += "\n" + subtleStyle.Render("listing accounts…")
		}
		return formField("account", view, focused)
	}
	if !focused {
		if state, known := m.agentPick.advice[shown]; known {
			view += "  " + subtleStyle.Render(describeAccountUsage(state, true))
		}
		return formField("account", ansi.Truncate(view, width, "…"), focused)
	}
	for i, name := range m.agentPick.accounts {
		state, known := m.agentPick.advice[name]
		label := mutedStyle.Render(fmt.Sprintf("%d. %s", i+1, name))
		if name == m.pickAccount() {
			label = annotationStyle.Render(fmt.Sprintf("%d. %s", i+1, name))
		}
		view += "\n" + ansi.Truncate(label+"  "+subtleStyle.Render(describeAccountUsage(state, known)), width, "…")
	}
	return formField("account", view, focused)
}

// pickCmds is what a key in the box may need fetched for the rows it now
// shows: the provider's model order and the CLI's accounts.
func (m *Model) pickCmds() tea.Cmd {
	return tea.Batch(m.pickOrderCmd(), m.pickAccountsCmd())
}

// pickRowNames names the rows tab walks to, for the box's hint; "" when
// there are none.
func (m *Model) pickRowNames() string {
	var rows []string
	if m.pickShowsProvider() {
		rows = append(rows, "provider")
		if m.pickModels() != nil {
			rows = append(rows, "model")
		}
	}
	if m.pickShowsAccount() {
		rows = append(rows, "account")
	}
	return strings.Join(rows, ", ")
}
