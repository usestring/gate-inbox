package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/providers"
)

// A board with no providers keeps the card it had: no provider row, and
// tabbing from the model goes straight to the permission toggles.
func TestTheFormHasNoProviderRowWithoutProviders(t *testing.T) {
	m := buildModel(t)
	m.openForm()
	if strings.Contains(ansi.Strip(m.viewForm()), "provider") {
		t.Fatalf("the card shows a provider row with none configured:\n%s", ansi.Strip(m.viewForm()))
	}
	focusFormField(t, m, fieldModel, "fieldModel")
	m.formFocus(1)
	if m.form.focus != fieldSkip {
		t.Fatalf("focus after model = %d, want the skip toggle", m.form.focus)
	}
	m.formFocus(-1)
	if m.form.focus != fieldModel {
		t.Fatalf("focus back from skip = %d, want the model", m.form.focus)
	}
	if m.formProvider() != "" {
		t.Fatalf("formProvider = %q", m.formProvider())
	}
}

// With a provider the selected CLI can run on, the row offers its default,
// its own login and the provider, and cycles through them.
func TestTheFormOffersTheProvidersTheCLICanRunOn(t *testing.T) {
	m := buildModel(t)
	m.cfg.Providers = map[string]config.Provider{
		"proxy":  {Wire: "anthropic", BaseURL: "https://proxy.example", Models: []string{"claude-opus-5-5"}},
		"glm":    {Wire: "chat", BaseURL: "https://glm.example", Models: []string{"glm-5"}},
		"broken": {Wire: "grpc", BaseURL: "https://x.example"},
	}
	m.openForm()
	m.selectTool("claude")
	options := m.formProviderOptions()
	if strings.Join(options, ",") != ","+providers.None+",proxy" {
		t.Fatalf("claude's options = %q", options)
	}
	// Nothing names a default, so the row shows where the launch runs: the
	// own login.
	focusFormField(t, m, fieldProvider, "fieldProvider")
	if !strings.Contains(ansi.Strip(m.viewForm()), "\u25c2 own login \u25b8") {
		t.Fatalf("the row does not start on the own login:\n%s", ansi.Strip(m.viewForm()))
	}
	m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.formProvider() != "proxy" || !strings.Contains(ansi.Strip(m.viewForm()), "\u25c2 proxy \u25b8") {
		t.Fatalf("one right = %q", m.formProvider())
	}
	// Back on what the default resolves to, the row is on the default again.
	m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.formProvider() != "" {
		t.Fatalf("the row did not wrap back to the default: %q", m.formProvider())
	}
	// A choice the next CLI cannot run on reads as its default rather than
	// landing on some other provider.
	m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.formProvider() != "proxy" {
		t.Fatalf("left from the default = %q", m.formProvider())
	}
	m.selectTool("quietchat")
	if m.formProvider() != "" || m.formShowsProvider() {
		t.Fatalf("quietchat took claude's provider %q", m.formProvider())
	}
	m.selectTool("claude")
	if m.formProvider() != "proxy" {
		t.Fatalf("back on claude the choice is %q", m.formProvider())
	}
}

// Typing on the form's provider row finds the provider by label or name,
// as the box's row does, instead of stepping through every choice.
func TestTypingOnTheFormProviderRowFindsTheProvider(t *testing.T) {
	m := buildModel(t)
	labelledProviders(t, m)
	m.openForm()
	m.selectTool("opencode")
	focusFormField(t, m, fieldProvider, "fieldProvider")
	for _, r := range "open" {
		m.handleFormKey(key(string(r)))
	}
	if got := m.formTargetProvider(); got != "proxy-go" {
		t.Fatalf("typing open landed on %q, want OpenCode Go", got)
	}
	for range 4 {
		m.handleFormKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for _, r := range "own" {
		m.handleFormKey(key(string(r)))
	}
	// Nothing names a default here, so the own login is the default, and
	// searching to it leaves the row on the default.
	if got := m.formProvider(); got != "" {
		t.Fatalf("typing own landed on %q, want the default (the own login)", got)
	}
}
