package ui

import (
	"context"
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

// pickModel puts a model in the row as the operator would, typed or arrowed.
func pickModel(m *Model, model string) {
	m.form.model.SetValue(model)
	m.form.modelSet = true
}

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
	pickModel(m, "glm-5-air")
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
	// The row steps glm, proxy, then the own login.
	m.form.provider = "glm"
	pickModel(m, "glm-5")
	focusFormField(t, m, fieldProvider, "fieldProvider")
	arrowKey(m, tea.KeyRight)
	if m.formProvider() != "proxy" || m.formModel() != "" {
		t.Fatalf("glm -> %q kept model %q", m.formProvider(), m.formModel())
	}

	// A Claude model leaving for the own login stays: the login serves it.
	// Nothing names a default here, so the own login is the default, and
	// stepping onto it puts the row back on the default.
	pickModel(m, "claude-opus-5-5")
	arrowKey(m, tea.KeyRight)
	if m.formProvider() != "" || m.formTargetProvider() != "" || m.formModel() != "claude-opus-5-5" {
		t.Fatalf("proxy -> %q left model %q", m.formProvider(), m.formModel())
	}

	// glm-5 leaving for the own login goes: no Anthropic account serves it.
	m.form.provider = "glm"
	pickModel(m, "glm-5")
	arrowKey(m, tea.KeyLeft)
	if m.formTargetProvider() != "" || m.formModel() != "" {
		t.Fatalf("glm -> %q kept model %q", m.formProvider(), m.formModel())
	}

	m.form.provider = "glm"
	pickModel(m, "my-own-model")
	arrowKey(m, tea.KeyRight)
	if m.formModel() != "my-own-model" {
		t.Fatalf("a typed model was cleared to %q", m.formModel())
	}
}

// previewChooser is a build's DefaultProviderChooser that also previews
// its default without I/O, and counts the launches that asked it.
type previewChooser struct {
	preview string
	asked   *int
}

func (c previewChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	*c.asked++
	return c.preview, nil
}

func (c previewChooser) DefaultProviderPreview(string) string { return c.preview }

// A CLI whose default only the build's chooser knows shows that provider's
// models from its preview, with the provider row left on the default, so
// the launch still goes through the chooser and keeps its fallback. Opening
// the card never asks the chooser itself.
func TestTheFormOffersTheChoosersPreviewedDefaultsModels(t *testing.T) {
	asked := 0
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return previewChooser{preview: "glm", asked: &asked}, nil
	}))
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"glm": {Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5", "glm-4.7"}},
	}
	m.openForm()
	m.selectTool("claude")
	if got := strings.Join(m.formModelOptions(), ","); got != ",glm-5,glm-4.7" {
		t.Fatalf("the previewed default's models = %q", got)
	}
	if m.formProvider() != "" || !strings.Contains(ansi.Strip(m.viewForm()), "\u25c2 glm \u25b8") {
		t.Fatalf("the provider row left the default: %q\n%s", m.formProvider(), ansi.Strip(m.viewForm()))
	}
	if asked != 0 {
		t.Fatalf("opening the card asked the chooser %d times", asked)
	}
}

// A chooser that previews nothing, or no chooser, leaves the row free text.
func TestAChooserWithoutAPreviewLeavesTheRowFreeText(t *testing.T) {
	asked := 0
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return previewChooser{asked: &asked}, nil
	}))
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"glm": {Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5"}},
	}
	m.openForm()
	m.selectTool("claude")
	if options := m.formModelOptions(); options != nil {
		t.Fatalf("an empty preview offered %q", options)
	}
}
