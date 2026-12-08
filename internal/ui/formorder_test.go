package ui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// orderer answers the form with order, or err, counting its asks.
type orderer struct {
	order []string
	err   error
	asks  atomic.Int32
}

func (o *orderer) ModelOrder(context.Context, extension.ModelOrderRequest) ([]string, error) {
	o.asks.Add(1)
	return o.order, o.err
}

// orderedForm is a card on a claude that takes a model, with my-proxy a
// provider an extension orders the models of, not yet asked.
func orderedForm(t *testing.T, order []string, err error) (*Model, *orderer) {
	t.Helper()
	o := &orderer{order: order, err: err}
	t.Cleanup(providers.UseOrderers(func() []extension.ModelOrderer { return []extension.ModelOrderer{o} }))
	m := buildModel(t)
	claude := m.cfg.Tools["claude"]
	claude.ModelFlag = "--model"
	m.cfg.Tools["claude"] = claude
	m.cfg.Providers = map[string]config.Provider{
		"my-proxy": {Wire: "anthropic", BaseURL: "https://models.example.com",
			Models: []string{"claude-opus-5-5", "claude-sonnet-5-5", "glm-5"}},
	}
	return m, o
}

// openOrdered opens the card on claude with my-proxy picked, returning the
// command that would ask for the order.
func openOrdered(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	m.openForm()
	m.selectTool("claude")
	m.form.provider = "my-proxy"
	m.applyFormDefaults()
	return m.formOrderCmd()
}

// land runs an order ask the way the runtime would and hands its answer to
// the card.
func land(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("the card asked for no order")
	}
	updated, _ := m.Update(cmd())
	*m = *updated.(*Model)
}

var suggested = []string{"glm-5", "unlisted-model", "claude-sonnet-5-5"}

// An extension's order arranges the model row without picking a model: the
// card still opens on the CLI's default, and a model the provider does not
// list is not among the choices. Opening the card never waits on the ask.
func TestTheFormListsModelsInTheSuggestedOrder(t *testing.T) {
	m, o := orderedForm(t, suggested, nil)
	cmd := openOrdered(t, m)
	if o.asks.Load() != 0 {
		t.Fatal("opening the card waited on the order")
	}
	if got := strings.Join(m.formModelOptions(), ","); got != ",claude-opus-5-5,claude-sonnet-5-5,glm-5" {
		t.Fatalf("options before the order = %q", got)
	}
	land(t, m, cmd)
	if got := strings.Join(m.formModelOptions(), ","); got != ",glm-5,claude-sonnet-5-5,claude-opus-5-5" {
		t.Fatalf("options after the order = %q", got)
	}
	if m.formModel() != "" || m.formEffort() != "" {
		t.Fatalf("the order picked %q at %q", m.formModel(), m.formEffort())
	}
	if view := ansi.Strip(m.viewForm()); !strings.Contains(view, "suggested first") {
		t.Fatalf("the card does not say the order is suggested:\n%s", view)
	}
	focusFormField(t, m, fieldModel, "fieldModel")
	arrowKey(m, tea.KeyRight)
	if m.formModel() != "glm-5" {
		t.Fatalf("right from the default = %q, want the first suggested", m.formModel())
	}
	if again := m.formOrderCmd(); again != nil {
		t.Error("a fresh order was asked for again")
	}
}

// The tool block's default model and effort are preselected and named as
// the operator's, whatever the order says, and a row the operator set
// keeps what they set.
func TestTheToolBlocksDefaultIsPreselected(t *testing.T) {
	m, _ := orderedForm(t, suggested, nil)
	claude := m.cfg.Tools["claude"]
	claude.DefaultModel, claude.DefaultEffort = "claude-sonnet-5-5", "low"
	m.cfg.Tools["claude"] = claude
	land(t, m, openOrdered(t, m))
	if m.formModel() != "claude-sonnet-5-5" || m.formEffort() != "low" {
		t.Fatalf("config default: %q at %q", m.formModel(), m.formEffort())
	}
	if !strings.Contains(ansi.Strip(m.viewForm()), "your default") {
		t.Fatalf("the card does not name the config default:\n%s", ansi.Strip(m.viewForm()))
	}
	focusFormField(t, m, fieldModel, "fieldModel")
	arrowKey(m, tea.KeyLeft)
	picked := m.formModel()
	m.form.provider = providers.None
	m.applyFormDefaults()
	if m.formModel() != picked {
		t.Fatalf("a new default replaced the operator's %q with %q", picked, m.formModel())
	}
	// A default the provider does not list is dropped, not launched there.
	claude.DefaultModel = "unlisted-model"
	m.cfg.Tools["claude"] = claude
	m.openForm()
	m.selectTool("claude")
	m.form.provider = "my-proxy"
	m.applyFormDefaults()
	if m.formModel() != "" {
		t.Fatalf("an unlisted default was preselected on my-proxy: %q", m.formModel())
	}
}

// An orderer that errors leaves the list's own order, and is not asked
// again while its failure is cached. A build with no orderer never asks.
func TestAFailedOrderKeepsTheListOrder(t *testing.T) {
	m, o := orderedForm(t, nil, errors.New("down"))
	land(t, m, openOrdered(t, m))
	if got := strings.Join(m.formModelOptions(), ","); got != ",claude-opus-5-5,claude-sonnet-5-5,glm-5" {
		t.Fatalf("options without an order = %q", got)
	}
	if strings.Contains(ansi.Strip(m.viewForm()), "suggested") {
		t.Fatal("the card claims an order it does not have")
	}
	if m.formOrderCmd() != nil || o.asks.Load() != 1 {
		t.Fatalf("a failed order was asked again (asks %d)", o.asks.Load())
	}
	providers.UseOrderers(func() []extension.ModelOrderer { return nil })
	if openOrdered(t, m) != nil {
		t.Error("a build with no orderer asked for an order")
	}
}

// The effort row is drawn only for a CLI that takes a level, and steps
// through that CLI's levels after its own default.
func TestTheEffortRowFollowsTheCLI(t *testing.T) {
	m, _ := orderedForm(t, suggested, nil)
	m.openForm()
	m.selectTool("claude")
	if !strings.Contains(ansi.Strip(m.viewForm()), "effort") {
		t.Fatalf("claude has no effort row:\n%s", ansi.Strip(m.viewForm()))
	}
	focusFormField(t, m, fieldEffort, "fieldEffort")
	for _, want := range []string{"low", "medium", "high", "xhigh", "max", ""} {
		arrowKey(m, tea.KeyRight)
		if m.formEffort() != want {
			t.Fatalf("right stepped to %q, want %q", m.formEffort(), want)
		}
	}
	// A tool block with no model flag is launched as written: no default,
	// no effort row.
	plain := m.cfg.Tools["claude"]
	plain.ModelFlag, plain.DefaultModel = "", "claude-opus-5-5"
	m.cfg.Tools["claude"] = plain
	m.openForm()
	m.selectTool("claude")
	if m.formShowsEffort() || m.formModel() != "" {
		t.Fatalf("a tool with no model flag got %q and an effort row", m.formModel())
	}
}

// The level picked on the card is kept on the session's row, which every
// later launch of it reads, so a revive or a wake comes back at that level
// rather than at the default.
func TestTheCardsEffortIsKeptOnTheSession(t *testing.T) {
	m, _ := orderedForm(t, nil, nil)
	m.openForm()
	m.selectTool("claude")
	m.form.name.SetValue("picked-low")
	m.form.dir.SetValue(t.TempDir())
	pickGroup(t, m, "")
	focusFormField(t, m, fieldEffort, "fieldEffort")
	arrowKey(m, tea.KeyRight)
	if m.formEffort() != "low" {
		t.Fatalf("right picked %q", m.formEffort())
	}
	updated, _ := m.submitForm()
	*m = *updated.(*Model)
	if m.errBar.text != "" {
		t.Fatalf("spawn refused: %s", m.errBar.text)
	}
	sessions, err := m.store.ListSessions(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, sess := range sessions {
		if sess.Name == "picked-low" {
			if sess.Effort != "low" {
				t.Fatalf("the row keeps effort %q, want the card's low", sess.Effort)
			}
			return
		}
	}
	t.Fatalf("no row for the spawn among %d", len(sessions))
}
