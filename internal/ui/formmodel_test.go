package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// modelPickerForm is a card on claude with two providers it can run on: one
// serving non-Claude models, one serving a Claude model.
func modelPickerForm(t *testing.T) *Model {
	t.Helper()
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"glm":   {Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5", "glm-4.7"}},
		"proxy": {Wire: "anthropic", BaseURL: "https://proxy.example", Models: []string{"claude-opus-5-5"}},
	}
	m.openForm()
	m.selectTool("claude")
	return m
}

func arrowKey(m *Model, code rune) { m.handleFormKey(tea.KeyPressMsg{Code: code}) }

// On a provider that lists models, the model row steps through them like the
// provider row does, after the provider's default, and wraps.
func TestTheModelRowOffersTheProvidersModels(t *testing.T) {
	m := modelPickerForm(t)
	m.form.provider = "glm"
	focusFormField(t, m, fieldModel, "fieldModel")
	if !strings.Contains(ansi.Strip(m.viewForm()), "2 from glm") {
		t.Fatalf("the model row does not offer glm's models:\n%s", ansi.Strip(m.viewForm()))
	}
	for _, want := range []string{"glm-5", "glm-4.7", ""} {
		arrowKey(m, tea.KeyRight)
		if m.formModel() != want {
			t.Fatalf("right stepped to %q, want %q", m.formModel(), want)
		}
	}
	arrowKey(m, tea.KeyLeft)
	if m.formModel() != "glm-4.7" {
		t.Fatalf("left from the default = %q", m.formModel())
	}
}

// A name typed by hand is still taken, and the arrows edit it rather than
// replace it.
func TestTheModelRowKeepsATypedName(t *testing.T) {
	m := modelPickerForm(t)
	m.form.provider = "glm"
	focusFormField(t, m, fieldModel, "fieldModel")
	m.form.model.SetValue("glm-5-air")
	arrowKey(m, tea.KeyLeft)
	if m.formModel() != "glm-5-air" {
		t.Fatalf("an arrow replaced the typed name with %q", m.formModel())
	}
	if strings.Contains(ansi.Strip(m.viewForm()), "from glm") {
		t.Fatalf("a typed name still shows the arrows:\n%s", ansi.Strip(m.viewForm()))
	}
}

// With no provider, or one that lists no models, the row is free text.
func TestTheModelRowIsFreeTextWithoutAProvidersModels(t *testing.T) {
	m := modelPickerForm(t)
	for _, provider := range []string{"", providers.None} {
		m.form.provider = provider
		if options := m.formModelOptions(); options != nil {
			t.Errorf("provider %q offers %q", provider, options)
		}
	}
	m.cfg.Providers["bare"] = config.Provider{Wire: "anthropic", BaseURL: "https://bare.example"}
	m.form.provider = "bare"
	if options := m.formModelOptions(); options != nil {
		t.Errorf("a provider listing no models offers %q", options)
	}
}

// The default reads the tool block's provider, so a CLI pointed at one
// offers its models without the operator picking it.
func TestTheDefaultProvidersModelsAreOffered(t *testing.T) {
	m := modelPickerForm(t)
	tool := m.cfg.Tools["claude"]
	tool.Provider = "glm"
	m.cfg.Tools["claude"] = tool
	if got := strings.Join(m.formModelOptions(), ","); got != ",glm-5,glm-4.7" {
		t.Fatalf("the default's models = %q", got)
	}
}

// Changing the provider clears a model the old one listed when the new
// target does not serve it, and keeps one it does or one typed by hand.
func TestSwitchingProviderResetsAModelTheNewOneDoesNotServe(t *testing.T) {
	m := modelPickerForm(t)
	// The row's choices are "", none, glm, proxy.
	m.form.provider = "glm"
	m.form.model.SetValue("glm-5")
	focusFormField(t, m, fieldProvider, "fieldProvider")
	arrowKey(m, tea.KeyRight)
	if m.formProvider() != "proxy" || m.formModel() != "" {
		t.Fatalf("glm -> %q kept model %q", m.formProvider(), m.formModel())
	}

	// A Claude model leaving for the own login stays: the login serves it.
	m.form.model.SetValue("claude-opus-5-5")
	arrowKey(m, tea.KeyRight)
	arrowKey(m, tea.KeyRight)
	if m.formProvider() != providers.None || m.formModel() != "claude-opus-5-5" {
		t.Fatalf("proxy -> %q left model %q", m.formProvider(), m.formModel())
	}

	// glm-5 leaving for the own login goes: no Anthropic account serves it.
	m.form.provider = "glm"
	m.form.model.SetValue("glm-5")
	arrowKey(m, tea.KeyLeft)
	arrowKey(m, tea.KeyLeft)
	if m.formProvider() != "" || m.formModel() != "" {
		t.Fatalf("glm -> %q kept model %q", m.formProvider(), m.formModel())
	}

	m.form.provider = "glm"
	m.form.model.SetValue("my-own-model")
	arrowKey(m, tea.KeyRight)
	if m.formModel() != "my-own-model" {
		t.Fatalf("a typed model was cleared to %q", m.formModel())
	}
}

// fixedChooser is a build's DefaultProviderChooser answering one provider,
// or an error.
type fixedChooser struct {
	provider string
	err      error
}

func (c fixedChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return c.provider, c.err
}

// formDefaults runs the commands the card opened with and hands it every
// default the chooser answered, as the event loop would.
func formDefaults(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, inner := range msg {
			formDefaults(t, m, inner)
		}
	case formDefaultMsg:
		m.finishFormDefault(msg)
	}
}

// A CLI whose default only the build's chooser knows is resolved off the
// event loop: the row says so meanwhile, then offers the provider's models
// and names it on the provider row.
func TestTheFormResolvesTheChoosersDefaultInTheBackground(t *testing.T) {
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return fixedChooser{provider: "glm"}, nil }))
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"glm": {Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5", "glm-4.7"}},
	}
	cmd := m.openForm()
	m.selectTool("claude")
	if options := m.formModelOptions(); options != nil {
		t.Fatalf("models offered before the chooser answered: %q", options)
	}
	if !strings.Contains(ansi.Strip(m.viewForm()), "resolving the default provider") {
		t.Fatalf("the row does not say it is resolving:\n%s", ansi.Strip(m.viewForm()))
	}
	// Typing is not held up while it resolves.
	focusFormField(t, m, fieldModel, "fieldModel")
	m.handleFormKey(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if m.formModel() != "g" {
		t.Fatalf("typing while resolving gave %q", m.formModel())
	}
	m.form.model.SetValue("")
	formDefaults(t, m, cmd)
	if got := strings.Join(m.formModelOptions(), ","); got != ",glm-5,glm-4.7" {
		t.Fatalf("after the chooser answered the models are %q", got)
	}
	view := ansi.Strip(m.viewForm())
	if strings.Contains(view, "resolving") || !strings.Contains(view, "default (glm)") {
		t.Fatalf("the card after resolving:\n%s", view)
	}
}

// A chooser that errs, or an answer meant for a card since closed, leaves
// the row free text and resolving nothing.
func TestAFailedOrStaleDefaultLeavesTheRowFreeText(t *testing.T) {
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return fixedChooser{err: errors.New("proxy down")}, nil
	}))
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"glm": {Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5"}},
	}
	formDefaults(t, m, m.openForm())
	m.selectTool("claude")
	if m.formDefaultResolving() || m.formModelOptions() != nil {
		t.Fatalf("a failed chooser left resolving %v, options %q", m.formDefaultResolving(), m.formModelOptions())
	}

	stale := formDefaultMsg{formGen: m.form.prompt.gen, tool: "claude", provider: "glm"}
	m.openForm()
	m.finishFormDefault(stale)
	if m.form.defaults["claude"] != "" {
		t.Fatalf("a closed card's answer landed on the new one: %q", m.form.defaults["claude"])
	}
}
