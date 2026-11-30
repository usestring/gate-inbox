package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// rankedForm is a card on a claude that takes a model, with my-proxy a
// provider that ranks its models at srv, not yet asked.
func rankedForm(t *testing.T, body string, status int) (*Model, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(providers.ForgetRankings)
	m := buildModel(t)
	claude := m.cfg.Tools["claude"]
	claude.ModelFlag = "--model"
	m.cfg.Tools["claude"] = claude
	m.cfg.Providers = map[string]config.Provider{
		"my-proxy": {Wire: "anthropic", BaseURL: srv.URL, PopularModels: true,
			Models: []string{"claude-opus-5-5", "claude-sonnet-5-5", "glm-5"}},
	}
	return m, &hits
}

// openRanked opens the card on claude with my-proxy picked, returning the
// command that would fetch the ranking.
func openRanked(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	m.openForm()
	m.selectTool("claude")
	m.form.provider = "my-proxy"
	m.applyFormDefaults()
	return m.formRankingCmd()
}

// land runs a ranking fetch the way the runtime would and hands its answer
// to the card.
func land(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("the card asked for no ranking")
	}
	updated, _ := m.Update(cmd())
	*m = *updated.(*Model)
}

const popularBody = `{"window":"7d","source":"tenant","data":[
	{"id":"glm-5","effort":null,"share":0.5},
	{"id":"unlisted-model","effort":"high","share":0.3},
	{"id":"claude-sonnet-5-5","effort":"high","share":0.2}]}`

// The ranking orders the model row, most used first, without picking a
// model: the card still opens on the CLI's default, and a model the
// provider does not list is not among the choices. Opening the card never
// waits on the request.
func TestTheFormOrdersModelsMostUsedFirst(t *testing.T) {
	m, hits := rankedForm(t, popularBody, http.StatusOK)
	cmd := openRanked(t, m)
	if hits.Load() != 0 {
		t.Fatal("opening the card waited on the ranking")
	}
	if got := strings.Join(m.formModelOptions(), ","); got != ",claude-opus-5-5,claude-sonnet-5-5,glm-5" {
		t.Fatalf("options before the ranking = %q", got)
	}
	land(t, m, cmd)
	if got := strings.Join(m.formModelOptions(), ","); got != ",glm-5,claude-sonnet-5-5,claude-opus-5-5" {
		t.Fatalf("options after the ranking = %q", got)
	}
	if m.formModel() != "" || m.formEffort() != "" {
		t.Fatalf("the ranking picked %q at %q", m.formModel(), m.formEffort())
	}
	if view := ansi.Strip(m.viewForm()); !strings.Contains(view, "most used first") {
		t.Fatalf("the card does not say the order is by use:\n%s", view)
	}
	focusFormField(t, m, fieldModel, "fieldModel")
	arrowKey(m, tea.KeyRight)
	if m.formModel() != "glm-5" {
		t.Fatalf("right from the default = %q, want the most used", m.formModel())
	}
	if again := m.formRankingCmd(); again != nil {
		t.Error("a fresh ranking was asked for again")
	}
}

// The tool block's default model and effort are preselected and named as
// the operator's, whatever the ranking says, and a row the operator set
// keeps what they set.
func TestTheToolBlocksDefaultIsPreselected(t *testing.T) {
	m, _ := rankedForm(t, popularBody, http.StatusOK)
	claude := m.cfg.Tools["claude"]
	claude.DefaultModel, claude.DefaultEffort = "claude-sonnet-5-5", "low"
	m.cfg.Tools["claude"] = claude
	land(t, m, openRanked(t, m))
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

// An endpoint that errors leaves the list's own order, and is not asked
// again while its failure is cached.
func TestADownRankingKeepsTheListOrder(t *testing.T) {
	m, hits := rankedForm(t, "oops", http.StatusBadGateway)
	land(t, m, openRanked(t, m))
	if got := strings.Join(m.formModelOptions(), ","); got != ",claude-opus-5-5,claude-sonnet-5-5,glm-5" {
		t.Fatalf("options without a ranking = %q", got)
	}
	if strings.Contains(ansi.Strip(m.viewForm()), "most used") {
		t.Fatal("the card claims an order it does not have")
	}
	if m.formRankingCmd() != nil || hits.Load() != 1 {
		t.Fatalf("a failed ranking was asked again (hits %d)", hits.Load())
	}
}

// The effort row is drawn only for a CLI that takes a level, and steps
// through that CLI's levels after its own default.
func TestTheEffortRowFollowsTheCLI(t *testing.T) {
	m, _ := rankedForm(t, popularBody, http.StatusOK)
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
