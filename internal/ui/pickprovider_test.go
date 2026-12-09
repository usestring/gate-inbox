package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
)

// holdBack is a build's ProviderOfferer that shows a provider it cannot run
// yet, with why.
type holdBack map[string]string

func (h holdBack) ProviderOffer(req extension.ProviderOfferRequest) extension.ProviderOffer {
	return extension.ProviderOffer{Unavailable: h[req.Provider]}
}

// labelledProviders is one endpoint behind two labels, plus a third label it
// cannot serve yet, and opencode set up to run on them.
func labelledProviders(t *testing.T, m *Model) {
	t.Helper()
	m.cfg.Providers = map[string]config.Provider{
		"proxy-claude": {Label: "Claude", Wire: "anthropic", BaseURL: "https://m.example", Models: []string{"claude-opus-5-5", "claude-haiku-5-5"}},
		"proxy-go":     {Label: "OpenCode Go", Wire: "chat", BaseURL: "https://m.example", Models: []string{"glm-5"}},
		"proxy-codex":  {Label: "Codex", Wire: "responses", BaseURL: "https://m.example"},
	}
	m.cfg.Tools["opencode"] = config.Tool{Command: "cat", DefaultStatus: status.Idle}
	// The launch reads the providers from the board's own config file.
	profiles := `
[providers.proxy-claude]
label = "Claude"
wire = "anthropic"
base_url = "https://m.example"
models = ["claude-opus-5-5", "claude-haiku-5-5"]

[providers.proxy-go]
label = "OpenCode Go"
wire = "chat"
base_url = "https://m.example"
models = ["glm-5"]

[providers.proxy-codex]
label = "Codex"
wire = "responses"
base_url = "https://m.example"
`
	if err := os.WriteFile(filepath.Join(m.hooks.ConfigDir(), "config.toml"), []byte(profiles), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(providers.UseOfferers(func() []extension.ProviderOfferer {
		return []extension.ProviderOfferer{holdBack{"proxy-codex": "not available yet"}}
	}))
}

// The new-session box asks where the session runs and on which model, by
// the providers' labels, and starts it there on enter.
func TestTheNewSessionBoxPicksTheProviderAndModel(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	pressKey(t, m, instantKey())
	if m.mode != modeAgentPick {
		t.Fatalf("ctrl+n opened %v", m.mode)
	}
	m.setAgentPick("opencode")
	frame := ansi.Strip(m.viewAgentPick())
	for _, want := range []string{"\u25c2 own login \u25b8", "Claude \u00b7 OpenCode Go \u00b7 own login", "Codex: not available yet"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("the box does not show %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "proxy-claude") || strings.Contains(frame, "proxy-go") {
		t.Fatalf("the box shows a profile's name rather than its label:\n%s", frame)
	}

	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	frame = ansi.Strip(m.viewAgentPick())
	if !strings.Contains(frame, "\u25c2 Claude \u25b8") || !strings.Contains(frame, "default (claude-opus-5-5)") || !strings.Contains(frame, "2 from Claude") {
		t.Fatalf("right on the provider row:\n%s", frame)
	}
	// Codex cannot be stepped onto: Claude, OpenCode Go, own login, Claude.
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if got := m.pickRow().target(); got != "proxy-claude" {
		t.Fatalf("three more rights landed on %q", got)
	}

	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.pickModel() != "claude-haiku-5-5" {
		t.Fatalf("two rights on the model row = %q", m.pickModel())
	}
	pressKey(t, m, enterKey())
	m.leaveFocusForFixture(t)
	rows := m.sessionRows()
	if len(rows) != 1 {
		t.Fatalf("sessions = %d (err %q)", len(rows), m.errBar.text)
	}
	stored, err := m.store.Get(rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Provider != "proxy-claude" || !strings.HasSuffix(stored.Model, "claude-haiku-5-5") {
		t.Fatalf("started on %q / %q", stored.Provider, stored.Model)
	}
}

// Typing on a row searches that row, so a provider or a model dozens of
// steps away is a few keys away; typing on the agent row still filters the
// CLIs as it always did. A model picked on one provider goes when the next
// does not list it.
func TestTypingOnTheRowsSearchesThem(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	pressKey(t, m, instantKey())
	m.setAgentPick("opencode")
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.pickModel() != "claude-opus-5-5" {
		t.Fatalf("model = %q", m.pickModel())
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.pickRow().target() != "proxy-go" || m.pickModel() != "" {
		t.Fatalf("on %q the model stayed %q", m.pickRow().target(), m.pickModel())
	}
	pressKey(t, m, key("c"))
	if m.agentPick.focus != pickFocusProvider || m.pickRow().target() != "proxy-claude" {
		t.Fatalf("typing on the provider row went to focus %d on %q, want a search landing on Claude", m.agentPick.focus, m.pickRow().target())
	}
	// The agent row still takes typed text as its filter.
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, key("c"))
	if m.agentPick.focus != pickFocusAgent || m.agentPick.input.Value() != "c" {
		t.Fatalf("typing went to focus %d, box %q", m.agentPick.focus, m.agentPick.input.Value())
	}
}

// The provider row is searched as the text grows, backspace and all, and
// the model row likewise. Neither needs the arrows stepped through every
// choice to reach the one wanted.
func TestTypingFindsTheProviderAndModel(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	pressKey(t, m, instantKey())
	m.setAgentPick("opencode")
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "open" {
		pressKey(t, m, key(string(r)))
	}
	if got := m.pickRow().target(); got != "proxy-go" {
		t.Fatalf("typing open landed on %q, want OpenCode Go", got)
	}
	pressKey(t, m, key("x"))
	if got := m.pickRow().target(); got != "proxy-go" {
		t.Fatalf("typing openx moved off OpenCode Go to %q", got)
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "glm" {
		pressKey(t, m, key(string(r)))
	}
	if got := m.pickModel(); got != "glm-5" {
		t.Fatalf("typing glm picked %q", got)
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "cl" {
		pressKey(t, m, key(string(r)))
	}
	if got := m.pickRow().target(); got != "proxy-claude" {
		t.Fatalf("typing cl landed on %q, want Claude", got)
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "haiku" {
		pressKey(t, m, key(string(r)))
	}
	if got := m.pickModel(); got != "claude-haiku-5-5" {
		t.Fatalf("typing haiku picked %q", got)
	}
}

// A provider the row still owes to the default shows its model row on
// "default" alone: the first model is the provider's to name at launch for
// a provider picked on the row, not a choice on the row before that.
func TestTheBoxShowsNoFirstModelForTheDefault(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	tool := m.cfg.Tools["opencode"]
	tool.Provider = "proxy-claude"
	m.cfg.Tools["opencode"] = tool
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	pressKey(t, m, instantKey())
	m.setAgentPick("opencode")
	frame := ansi.Strip(m.viewAgentPick())
	if !strings.Contains(frame, "default") || strings.Contains(frame, "default (claude-opus-5-5)") {
		t.Fatalf("the default's model row:\n%s", frame)
	}
}

// A CLI that runs on no provider keeps the box it had: no rows, and tab
// still steps the agents.
func TestTheBoxHasNoProviderRowsWithoutProviders(t *testing.T) {
	m := buildModel(t)
	groupAt(t, m, "proj", filepath.Join(t.TempDir(), "repo"))
	pressKey(t, m, instantKey())
	before := m.agentPickName()
	if strings.Contains(ansi.Strip(m.viewAgentPick()), "provider") {
		t.Fatalf("a board without providers draws the row:\n%s", ansi.Strip(m.viewAgentPick()))
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.agentPickName() == before {
		t.Fatalf("tab did not step the agents from %q", before)
	}
}

// The form shows the same labels, with the provider above the model.
func TestTheFormShowsProvidersByLabelAboveTheModel(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	m.openForm()
	m.selectTool("opencode")
	frame := ansi.Strip(m.viewForm())
	provider, model := strings.Index(frame, "provider"), strings.Index(frame, "model")
	if provider < 0 || model < 0 || provider > model {
		t.Fatalf("the provider row is not above the model row:\n%s", frame)
	}
	if !strings.Contains(frame, "Codex: not available yet") || strings.Contains(frame, "proxy-go") {
		t.Fatalf("the form's provider row:\n%s", frame)
	}
	focusFormField(t, m, fieldProvider, "fieldProvider")
	m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyRight})
	m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.formTargetProvider() != "proxy-go" || !strings.Contains(ansi.Strip(m.viewForm()), "\u25c2 OpenCode Go \u25b8") {
		t.Fatalf("two rights = %q:\n%s", m.formTargetProvider(), ansi.Strip(m.viewForm()))
	}
}

func TestNewSessionRemembersTheLastPiProvider(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	m.cfg.Tools["pi"] = config.Tool{
		Command: "sh -c 'cat > /dev/null'", StatusSource: hooks.StatusSourcePi, ModelFlag: "--model",
		Provider: "proxy-claude", DefaultStatus: status.Idle, AutoMode: "off", MCPServers: "off",
	}

	pressKey(t, m, instantKey())
	m.setAgentPick("pi")
	if got := m.pickRow().target(); got != "proxy-claude" {
		t.Fatalf("first Pi launch opened on %q, want proxy-claude", got)
	}
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	pressKey(t, m, enterKey())
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 || rows[0].Provider != "proxy-go" {
		t.Fatalf("expected one launch on proxy-go, got %v (launch error %q)", rows, m.errBar.text)
	}

	pressKey(t, m, instantKey())
	if got := m.pickRow().target(); got != "proxy-go" {
		t.Fatalf("next Pi launch opened on %q, want proxy-go", got)
	}
	m.setAgentPick("opencode")
	if got := m.pickRow().target(); got != "" {
		t.Fatalf("OpenCode picked up Pi's provider %q", got)
	}

	m.openFormFor("", "pi")
	if got := m.formTargetProvider(); got != "proxy-go" {
		t.Fatalf("Pi form opened on %q, want proxy-go", got)
	}
	delete(m.cfg.Providers, "proxy-go")
	m.openFormFor("", "pi")
	if got := m.formTargetProvider(); got != "proxy-claude" {
		t.Fatalf("Pi form opened on %q after removal, want proxy-claude", got)
	}
}

// A Pi launch on the default row is remembered as the default, not as the
// provider it resolved to, so the next launch still goes through the chooser.
func TestADefaultPiLaunchIsRememberedAsTheDefault(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	m.cfg.Tools["pi"] = config.Tool{
		Command: "sh -c 'cat > /dev/null'", StatusSource: hooks.StatusSourcePi, ModelFlag: "--model",
		Provider: "proxy-claude", DefaultStatus: status.Idle, AutoMode: "off", MCPServers: "off",
	}

	pressKey(t, m, instantKey())
	m.setAgentPick("pi")
	pressKey(t, m, enterKey())
	m.leaveFocusForFixture(t)
	if rows := m.sessionRows(); len(rows) != 1 || rows[0].Provider != "proxy-claude" {
		t.Fatalf("expected one launch on proxy-claude, got %v (launch error %q)", rows, m.errBar.text)
	}
	if got := m.lastPiProvider(); got != "" {
		t.Fatalf("a default launch was remembered as %q, want the default", got)
	}
}
