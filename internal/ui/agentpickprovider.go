package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
)

// The new-session box asks up to four things: the agent, then, for a CLI
// that can run on a provider, where it runs and on which model, and for a
// launch on the CLI's own login, which account (agentpickaccount.go). Enter
// starts whatever the rows show, so the common launch is still one key; tab
// walks the rows.
const (
	pickFocusAgent = iota
	pickFocusProvider
	pickFocusModel
	pickFocusAccount
)

// pickRow is the box's provider row for the CLI it is on.
func (m *Model) pickRow() providerRow {
	return m.providerRow(m.agentPickName(), m.agentPick.defaults, &m.agentPick.provider, &m.agentPick.piProvider)
}

// pickShowsProvider is whether the box draws the provider and model rows:
// only for a CLI that can run on a configured provider, so a board with none
// keeps the box it had.
func (m *Model) pickShowsProvider() bool { return len(m.pickRow().options()) > 0 }

// pickModels are the model row's choices: "" for the provider's default,
// then its models. Nil on the own login, where the row is not drawn.
func (m *Model) pickModels() []string {
	models := m.pickRow().models()
	if len(models) == 0 {
		return nil
	}
	return append([]string{""}, models...)
}

// pickModel is the model the box would launch with: the one arrowed to,
// else the tool block's default on the target, else "" for the provider's.
func (m *Model) pickModel() string {
	if m.agentPick.modelSet {
		return m.agentPick.model
	}
	name := m.agentPickName()
	if name == "" || m.isShell(name) || !launch.TakesModel(name, m.cfg.Tools[name]) {
		return ""
	}
	d := providers.DefaultFor(m.cfg, name, m.cfg.Tools[name], m.pickRow().target())
	if models := m.pickModels(); models != nil && !slices.Contains(models, d.Model) {
		return ""
	}
	return d.Model
}

// refitPick drops an arrowed model the box's new target does not list, as
// the form does when its provider or CLI changes.
func (m *Model) refitPick() {
	if !m.agentPick.modelSet {
		return
	}
	if !slices.Contains(m.pickModels(), m.agentPick.model) {
		m.agentPick.model, m.agentPick.modelSet = "", false
	}
}

// movePickFocus walks the rows the box draws, wrapping. Leaving a row
// behind clears what was typed into it.
func (m *Model) movePickFocus(delta int) {
	m.agentPick.rowSearch = ""
	rows := []int{pickFocusAgent}
	if m.pickShowsProvider() {
		rows = append(rows, pickFocusProvider)
		if m.pickModels() != nil {
			rows = append(rows, pickFocusModel)
		}
	}
	if m.pickShowsAccount() {
		rows = append(rows, pickFocusAccount)
	}
	i := max(slices.Index(rows, m.agentPick.focus), 0)
	m.agentPick.focus = rows[(i+delta+len(rows))%len(rows)]
}

// handlePickRowKey takes a key while the provider or model row has focus,
// reporting whether it did. Typing on either row searches that row --
// providers and models run to dozens, and stepping to each is the slow way
// to one -- while any other key goes back to the agent row, whose box takes
// it as a filter.
func (m *Model) handlePickRowKey(msg tea.KeyPressMsg) bool {
	if m.agentPick.focus == pickFocusAgent {
		return false
	}
	delta := 0
	switch msg.String() {
	case "tab", "down":
		m.movePickFocus(1)
		return true
	case "shift+tab", "up":
		m.movePickFocus(-1)
		return true
	case "right":
		delta = 1
	case "left":
		delta = -1
	default:
		switch m.agentPick.focus {
		case pickFocusProvider:
			if m.searchPickProvider(msg) {
				return true
			}
		case pickFocusModel:
			if m.searchPickModel(msg) {
				return true
			}
		}
		m.agentPick.focus = pickFocusAgent
		return false
	}
	m.agentPick.rowSearch = ""
	switch m.agentPick.focus {
	case pickFocusProvider:
		row := m.pickRow()
		if next, ok := row.step(delta); ok {
			*row.chosen = next
			m.refitPick()
		}
	case pickFocusModel:
		models := m.pickModels()
		if len(models) > 0 {
			i := max(slices.Index(models, m.pickModel()), 0)
			m.agentPick.model = models[(i+delta+len(models))%len(models)]
			m.agentPick.modelSet = true
		}
	case pickFocusAccount:
		m.stepPickAccount(delta)
	}
	return true
}

// searchPickProvider folds one typed key into the provider row's search
// and steps the row to the choice it matches, reporting whether the key
// was search text at all.
func (m *Model) searchPickProvider(msg tea.KeyPressMsg) bool {
	buf, ok := rowSearchKey(m.agentPick.rowSearch, msg)
	if !ok {
		return false
	}
	m.agentPick.rowSearch = buf
	if buf == "" {
		return true
	}
	row := m.pickRow()
	if next, ok := row.search(buf); ok {
		*row.chosen = next
		m.refitPick()
	}
	return true
}

// searchPickModel is searchPickProvider for the model row: the typed text
// matches a model by prefix, then by substring, and "default" lands back on
// the row's empty choice.
func (m *Model) searchPickModel(msg tea.KeyPressMsg) bool {
	buf, ok := rowSearchKey(m.agentPick.rowSearch, msg)
	if !ok {
		return false
	}
	m.agentPick.rowSearch = buf
	query := squashSearch(buf)
	if query == "" {
		return true
	}
	models := m.pickModels()
	named := func(prefix bool) (string, bool) {
		for _, model := range models {
			name := model
			if name == "" {
				name = "default"
			}
			if prefix && strings.HasPrefix(squashSearch(name), query) || !prefix && strings.Contains(squashSearch(name), query) {
				return model, true
			}
		}
		return "", false
	}
	if model, ok := named(true); ok {
		m.agentPick.model, m.agentPick.modelSet = model, true
	} else if model, ok := named(false); ok {
		m.agentPick.model, m.agentPick.modelSet = model, true
	}
	return true
}

// viewPickRows draws the provider and model rows under the agents.
func (m *Model) viewPickRows() string {
	if !m.pickShowsProvider() {
		return ""
	}
	row := m.pickRow()
	out := formField("provider", row.view(), m.agentPick.focus == pickFocusProvider)
	models := m.pickModels()
	if models == nil {
		return out
	}
	model := m.pickModel()
	shown := model
	if shown == "" {
		// The default is the CLI's own, picked up from its settings at
		// launch; naming the provider's first model here would put a
		// model nobody chose on the row. Only a provider picked on the
		// row itself still defaults to its first model, and says so.
		shown = "default"
		if row.provider() != "" && len(models) > 1 {
			shown = "default (" + models[1] + ")"
		}
	}
	hint := fmt.Sprintf("%d from %s", len(models)-1, row.label(row.target()))
	if order, _ := providers.CachedOrder(row.target(), m.pickHarness()); len(order) > 0 {
		hint += ", suggested first"
	}
	view := subtleStyle.Render("◂ ") + valueStyle.Render(shown) + subtleStyle.Render(" ▸") + "\n" + subtleStyle.Render(hint)
	return out + formField("model", view, m.agentPick.focus == pickFocusModel)
}

func (m *Model) pickHarness() string {
	name := m.agentPickName()
	harness, _ := providers.Harness(name, m.cfg.Tools[name])
	return harness
}

// pickOrderCmd asks, in the background, for the order of the box's target
// provider's models, as formOrderCmd does for the form.
func (m *Model) pickOrderCmd() tea.Cmd {
	if m.mode != modeAgentPick || !m.pickShowsProvider() {
		return nil
	}
	target, harness := m.pickRow().target(), m.pickHarness()
	if target == "" || harness == "" || !providers.OrdersModels() {
		return nil
	}
	if _, fresh := providers.CachedOrder(target, harness); fresh {
		return nil
	}
	key := target + "\x00" + harness
	if m.agentPick.orderAsked[key] {
		return nil
	}
	if m.agentPick.orderAsked == nil {
		m.agentPick.orderAsked = map[string]bool{}
	}
	m.agentPick.orderAsked[key] = true
	cfg, toolName := m.cfg, m.agentPickName()
	return func() tea.Msg {
		if _, err := providers.FetchOrder(context.Background(), cfg, target, toolName, harness); err != nil {
			logging.Debug("no model order", "provider", target, "harness", harness, "err", err)
		}
		return formOrderMsg{provider: target, harness: harness}
	}
}
