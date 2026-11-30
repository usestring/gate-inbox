package ui

import (
	"context"
	"fmt"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/internal/launch"
	"github.com/usestring/gate-inbox/internal/logging"
	"github.com/usestring/gate-inbox/internal/providers"
)

// formRankingMsg is a provider's ranking arriving for the card: fetched,
// or given up on, which the cache records as no ranking.
type formRankingMsg struct{ provider, harness string }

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

// formRanking is the target provider's ranking for the selected CLI, as far
// as the card knows without asking: the zero Ranking until a fetch lands,
// and for a provider that does not rank its models.
func (m *Model) formRanking() providers.Ranking {
	target := m.formTargetProvider()
	if target == "" || !providers.RanksModels(m.cfg, target) {
		return providers.Ranking{}
	}
	ranking, _ := providers.CachedRanking(target, m.formHarness())
	return ranking
}

// formDefault is what the card preselects for its CLI on its target.
func (m *Model) formDefault() providers.Default {
	name := m.selectedToolName()
	if !m.formTakesModel() {
		return providers.Default{}
	}
	return providers.DefaultFor(m.cfg, name, m.cfg.Tools[name], m.formTargetProvider(), m.formRanking())
}

// applyFormDefaults puts the default model and effort in the rows the
// operator has not touched. It runs whenever the default can change: the
// card opening, another CLI or provider, a ranking landing. A row the
// operator set keeps what they set.
func (m *Model) applyFormDefaults() {
	d := m.formDefault()
	if !m.form.modelSet {
		m.form.model.SetValue(d.Model)
		m.form.model.CursorEnd()
	}
	if !m.form.effortSet {
		m.form.effort = d.Effort
	}
}

// formRankingCmd asks the target provider for its ranking in the background,
// when it ranks its models and the cache has nothing fresh. The card never
// waits on it: it opens on the fallback and moves to the ranking if the
// answer lands while the rows are still untouched.
func (m *Model) formRankingCmd() tea.Cmd {
	if m.mode != modeForm {
		return nil
	}
	target, harness := m.formTargetProvider(), m.formHarness()
	if target == "" || harness == "" || !providers.RanksModels(m.cfg, target) {
		return nil
	}
	if _, fresh := providers.CachedRanking(target, harness); fresh {
		return nil
	}
	key := target + "\x00" + harness
	if m.form.rankingAsked[key] {
		return nil
	}
	if m.form.rankingAsked == nil {
		m.form.rankingAsked = map[string]bool{}
	}
	m.form.rankingAsked[key] = true
	cfg := m.cfg
	return func() tea.Msg {
		if _, err := providers.FetchRanking(context.Background(), cfg, target, harness); err != nil {
			logging.Debug("no model ranking", "provider", target, "harness", harness, "err", err)
		}
		return formRankingMsg{provider: target, harness: harness}
	}
}

// finishFormRanking applies a ranking that landed while the card is still
// on the provider and CLI it was asked for.
func (m *Model) finishFormRanking(msg formRankingMsg) {
	delete(m.form.rankingAsked, msg.provider+"\x00"+msg.harness)
	if m.mode != modeForm || m.formTargetProvider() != msg.provider || m.formHarness() != msg.harness {
		return
	}
	m.applyFormDefaults()
}

// rankedFirst orders models most used first by ranking, the rest after in
// the order they were listed.
func rankedFirst(models []string, ranking providers.Ranking) []string {
	out := make([]string, 0, len(models))
	for _, ranked := range ranking.Data {
		if slices.Contains(models, ranked.ID) {
			out = append(out, ranked.ID)
		}
	}
	for _, model := range models {
		if !slices.Contains(out, model) {
			out = append(out, model)
		}
	}
	return out
}

// formEffortOptions are the effort row's choices: "" (the CLI's own), then
// the levels the CLI takes. Nil for a CLI the board cannot set one on,
// which hides the row.
func (m *Model) formEffortOptions() []string {
	levels := providers.EffortLevels(m.formHarness())
	if len(levels) == 0 || !m.formTakesModel() {
		return nil
	}
	return append([]string{""}, levels...)
}

func (m *Model) formShowsEffort() bool { return len(m.formEffortOptions()) > 0 }

// formEffort is the effort the card asks for, "" for the CLI's own.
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

// defaultSourceHint is the quiet word naming where a preselected value came
// from.
func defaultSourceHint(source string) string {
	switch source {
	case "config":
		return "your default"
	case "popular":
		return "most used"
	case "fallback":
		return "default"
	}
	return ""
}

func (m *Model) viewEffortField() string {
	label := m.formEffort()
	if label == "" {
		label = "default"
	}
	view := subtleStyle.Render("◂ ") + valueStyle.Render(label) + subtleStyle.Render(" ▸")
	if d := m.formDefault(); !m.form.effortSet && d.Effort != "" && d.Effort == m.formEffort() {
		view += subtleStyle.Render(fmt.Sprintf("  %s", defaultSourceHint(d.EffortSource)))
	}
	return view
}
