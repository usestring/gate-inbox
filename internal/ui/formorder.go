package ui

import (
	"context"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
)

// formOrderMsg is an extension's order of a provider's models arriving for
// the card: fetched, or given up on, which the cache records as no order.
type formOrderMsg struct{ provider, harness string }

// formHarness is the selected CLI's harness, "" for one the board does not
// wire.
func (m *Model) formHarness() string {
	name := m.selectedToolName()
	harness, _ := providers.Harness(name, m.cfg.Tools[name])
	return harness
}

// formTakesModel reports whether the selected CLI is one the board can hand
// a model: a tool block with no model flag (a hand-rolled agent, a shell)
// is launched as written, with no default and no effort added to it.
func (m *Model) formTakesModel() bool {
	name := m.selectedToolName()
	return name != "" && !m.isShell(name) && launch.TakesModel(name, m.cfg.Tools[name])
}

// formOrder is the extension's order of the target provider's models for
// the selected CLI, as far as the card knows without asking: nil until an
// answer lands, and on the own login.
func (m *Model) formOrder() []string {
	target := m.formTargetProvider()
	if target == "" {
		return nil
	}
	order, _ := providers.CachedOrder(target, m.formHarness())
	return order
}

// formDefault is what the card preselects for its CLI on its target.
func (m *Model) formDefault() providers.Default {
	name := m.selectedToolName()
	if !m.formTakesModel() {
		return providers.Default{}
	}
	return providers.DefaultFor(m.cfg, name, m.cfg.Tools[name], m.formTargetProvider())
}

// applyFormDefaults puts the tool block's default model and effort in the
// rows the operator has not touched. It runs whenever the default can
// change: the card opening, another CLI or provider. A row the operator set
// keeps what they set.
func (m *Model) applyFormDefaults() {
	// A worker routes and defaults its own CLIs, so this board's defaults
	// would only be a name guessed at a machine that never asked for it.
	if !m.formLocal() {
		return
	}
	d := m.formDefault()
	if !m.form.modelSet {
		m.form.model.SetValue(d.Model)
		m.form.model.CursorEnd()
	}
	if !m.form.effortSet {
		m.form.effort = d.Effort
	}
}

// formOrderCmd asks the build's extensions, in the background, for the
// order of the target provider's models, when one may order them and the
// cache has nothing fresh. The card never waits on it: it opens in the
// list's own order and reorders the model row when the answer lands.
func (m *Model) formOrderCmd() tea.Cmd {
	if m.mode != modeForm {
		return nil
	}
	target, harness := m.formTargetProvider(), m.formHarness()
	if target == "" || harness == "" || !providers.OrdersModels() {
		return nil
	}
	if _, fresh := providers.CachedOrder(target, harness); fresh {
		return nil
	}
	key := target + "\x00" + harness
	if m.form.orderAsked[key] {
		return nil
	}
	if m.form.orderAsked == nil {
		m.form.orderAsked = map[string]bool{}
	}
	m.form.orderAsked[key] = true
	cfg, toolName := m.cfg, m.selectedToolName()
	return func() tea.Msg {
		if _, err := providers.FetchOrder(context.Background(), cfg, target, toolName, harness); err != nil {
			logging.Debug("no model order", "provider", target, "harness", harness, "err", err)
		}
		return formOrderMsg{provider: target, harness: harness}
	}
}

// finishFormOrder clears the in-flight mark of an order that landed; the
// model row reads the cache, so the next frame draws the new order.
func (m *Model) finishFormOrder(msg formOrderMsg) {
	delete(m.form.orderAsked, msg.provider+"\x00"+msg.harness)
}

// orderedFirst lists the models order names first, in its order, then the
// rest in the order they were listed.
func orderedFirst(models, order []string) []string {
	out := make([]string, 0, len(models))
	for _, model := range order {
		if slices.Contains(models, model) && !slices.Contains(out, model) {
			out = append(out, model)
		}
	}
	for _, model := range models {
		if !slices.Contains(out, model) {
			out = append(out, model)
		}
	}
	return out
}

// formEffortOptions are the effort row's choices: "" (the tool block's
// default_effort, or the CLI's own without one), then the levels the CLI
// takes. Nil for a CLI the board cannot set one on, which hides the row.
func (m *Model) formEffortOptions() []string {
	name := m.selectedToolName()
	levels := providers.EffortLevels(providers.EffortCLI(name, m.cfg.Tools[name]))
	if len(levels) == 0 || !m.formTakesModel() {
		return nil
	}
	return append([]string{""}, levels...)
}

func (m *Model) formShowsEffort() bool { return len(m.formEffortOptions()) > 0 }

// formEffort is the effort the card asks for, "" for the default.
func (m *Model) formEffort() string {
	if !slices.Contains(m.formEffortOptions(), m.form.effort) {
		return ""
	}
	return m.form.effort
}

// cycleEffort steps the effort row through its levels, if it is focused.
func (m *Model) cycleEffort(delta int) bool {
	if m.form.focus != fieldEffort {
		return false
	}
	options := m.formEffortOptions()
	if len(options) == 0 {
		return false
	}
	i := max(slices.Index(options, m.formEffort()), 0)
	m.form.effort = options[(i+delta+len(options))%len(options)]
	m.form.effortSet = true
	return true
}

func (m *Model) viewEffortField() string {
	label := m.formEffort()
	if label == "" {
		label = "default"
	}
	view := subtleStyle.Render("◂ ") + valueStyle.Render(label) + subtleStyle.Render(" ▸")
	if d := m.formDefault(); !m.form.effortSet && d.Effort != "" && d.Effort == m.formEffort() {
		view += subtleStyle.Render("  your default")
	}
	return view
}
