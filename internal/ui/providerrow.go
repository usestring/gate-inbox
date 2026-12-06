package ui

import (
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
)

// ownLoginLabel names the CLI's own login on a provider row.
const ownLoginLabel = "own login"

const lastPiProviderSetting = "last_pi_provider"

func isPiTool(name string, tool config.Tool) bool {
	harness, _ := providers.Harness(name, tool)
	return harness == providers.HarnessPi
}

func (m *Model) lastPiProvider() string {
	if m.store == nil || len(m.cfg.Providers) == 0 {
		return ""
	}
	provider, err := m.store.Setting(lastPiProviderSetting)
	if err != nil {
		logging.Warn("reading the last Pi provider", logging.Err(err))
	}
	return provider
}

// rememberPiProvider keeps the row's request, not what it resolved to: a
// default ("") must reach the chooser again, fallback included, and a launch
// that fell back from a named provider retries that provider.
func (m *Model) rememberPiProvider(provider string) {
	if err := m.store.SetSetting(lastPiProviderSetting, provider); err != nil {
		logging.Warn("remembering the last Pi provider", logging.Err(err))
	}
}

// providerRow is where one CLI's launch will run, as the new-session form
// and the new-session box both offer it: the provider choices, the one
// chosen, and what the default resolves to.
type providerRow struct {
	m    *Model
	tool string
	// defaults are the build chooser's previewed defaults by CLI
	// (previewDefaults).
	defaults map[string]string
	// chosen is the row's value: a provider, providers.None, or "" for the
	// CLI's default.
	chosen *string
}

func (m *Model) providerRow(tool string, defaults map[string]string, chosen, piChosen *string) providerRow {
	if isPiTool(tool, m.cfg.Tools[tool]) {
		chosen = piChosen
	}
	return providerRow{m: m, tool: tool, defaults: defaults, chosen: chosen}
}

// previewDefaults records, for each CLI whose tool block names no provider,
// the one the build's chooser previews as its default
// (providers.PreviewDefault), so a row can show where the default runs and
// offer that provider's models while it stays on the default. Only a
// preview: the launch still asks the chooser, whose answer and fallback
// stand, and the preview does no I/O, so the card opens on it at once.
func (m *Model) previewDefaults(names []string) map[string]string {
	if len(m.cfg.Providers) == 0 {
		return nil
	}
	var defaults map[string]string
	for _, name := range names {
		tool, ok := m.cfg.Tools[name]
		if !ok || m.isShell(name) || strings.TrimSpace(tool.Provider) != "" {
			continue
		}
		if preview := providers.PreviewDefault(name); preview != "" {
			if defaults == nil {
				defaults = map[string]string{}
			}
			defaults[name] = preview
		}
	}
	return defaults
}

// choices are the row's providers for the CLI, one per label
// (providers.Choices); nil when it can run on none, which hides the row.
func (r providerRow) choices() []providers.Choice {
	if r.tool == "" || len(r.m.cfg.Providers) == 0 || r.m.isShell(r.tool) {
		return nil
	}
	return providers.Choices(r.m.cfg, r.tool, r.m.cfg.Tools[r.tool], r.defaultProvider())
}

// defaultProvider is what the CLI's default names: the tool block's
// provider, else the build chooser's preview. Unchecked.
func (r providerRow) defaultProvider() string {
	if resolved := strings.TrimSpace(r.m.cfg.Tools[r.tool].Provider); resolved != "" {
		return resolved
	}
	return r.defaults[r.tool]
}

// options are the values the row can hold: "" (the default),
// providers.None (the own login), then each choice the CLI can run on. Nil
// when it can run on none.
func (r providerRow) options() []string {
	choices := r.choices()
	if len(choices) == 0 {
		return nil
	}
	options := []string{"", providers.None}
	for _, c := range choices {
		if c.Unavailable == "" {
			options = append(options, c.Name)
		}
	}
	return options
}

// provider is the row's value, "" when it is not one the CLI can take.
func (r providerRow) provider() string {
	if chosen := *r.chosen; chosen != "" && slices.Contains(r.options(), chosen) {
		return chosen
	}
	return ""
}

// defaultTarget is the provider the default resolves to, when the CLI can
// run on it; "" for the own login.
func (r providerRow) defaultTarget() string {
	resolved := r.defaultProvider()
	if resolved == providers.None || !slices.Contains(r.options(), resolved) {
		return ""
	}
	return resolved
}

// target is the provider the launch would run on, "" for the own login.
func (r providerRow) target() string {
	switch provider := r.provider(); provider {
	case providers.None:
		return ""
	case "":
		return r.defaultTarget()
	default:
		return provider
	}
}

// step is the row's value delta choices on: through the choices, then the
// own login. The row shows where the launch will run, so the default is not
// a step of its own; arriving back on what it resolves to gives "", which
// keeps the build's fallback for a launch that names nothing. ok is false
// when there is nothing to step through.
func (r providerRow) step(delta int) (string, bool) {
	var steps []string
	for _, c := range r.choices() {
		if c.Unavailable == "" {
			steps = append(steps, c.Name)
		}
	}
	if len(steps) == 0 {
		return *r.chosen, false
	}
	steps = append(steps, providers.None)
	at := func(target string) string {
		if target == "" {
			return providers.None
		}
		return target
	}
	i := max(slices.Index(steps, at(r.target())), 0)
	next := steps[(i+delta+len(steps))%len(steps)]
	if next == at(r.defaultTarget()) {
		return "", true
	}
	return next, true
}

// label is what a row shows for target.
func (r providerRow) label(target string) string {
	if target == "" {
		return ownLoginLabel
	}
	return providers.Label(r.m.cfg, target)
}

// view draws where the launch will run between the arrows that change it
// and, under it, every choice: the ones it steps through, then the ones the
// build shows but cannot run yet, with why.
func (r providerRow) view() string {
	view := subtleStyle.Render("◂ ") + valueStyle.Render(r.label(r.target())) + subtleStyle.Render(" ▸")
	var names, later []string
	for _, c := range r.choices() {
		if c.Unavailable != "" {
			later = append(later, c.Label+": "+c.Unavailable)
			continue
		}
		names = append(names, c.Label)
	}
	names = append(names, ownLoginLabel)
	var lines []string
	for _, line := range wrapItems(append(names, later...), " · ", r.m.formValueWidth()) {
		lines = append(lines, subtleStyle.Render(line))
	}
	return view + "\n" + strings.Join(lines, "\n")
}

// wrapItems joins items with sep into lines no wider than width, breaking
// only between items, so a reason is never cut short.
func wrapItems(items []string, sep string, width int) []string {
	var lines []string
	line := ""
	for _, item := range items {
		switch {
		case line == "":
			line = item
		case width > 0 && lipgloss.Width(line+sep+item) > width:
			lines = append(lines, line)
			line = item
		default:
			line += sep + item
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// models are the target's models in the order an extension suggests, nil on
// the own login or a provider that lists none.
func (r providerRow) models() []string {
	target := r.target()
	models := r.m.cfg.Providers[target].Models
	if len(models) == 0 {
		return nil
	}
	harness, _ := providers.Harness(r.tool, r.m.cfg.Tools[r.tool])
	order, _ := providers.CachedOrder(target, harness)
	return orderedFirst(models, order)
}
