package providers

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
)

// fakeOfferer hides and holds back providers by name, for every CLI or for
// the ones listed.
type fakeOfferer struct {
	hidden      map[string][]string // provider -> CLIs ("" for all)
	unavailable map[string]string   // provider -> reason
	asked       []extension.ProviderOfferRequest
}

func (f *fakeOfferer) ProviderOffer(req extension.ProviderOfferRequest) extension.ProviderOffer {
	f.asked = append(f.asked, req)
	var offer extension.ProviderOffer
	for _, tool := range f.hidden[req.Provider] {
		if tool == "" || tool == req.ToolName {
			offer.Hidden = true
		}
	}
	offer.Unavailable = f.unavailable[req.Provider]
	return offer
}

func useOfferers(t *testing.T, offerers ...extension.ProviderOfferer) {
	t.Helper()
	t.Cleanup(UseOfferers(func() []extension.ProviderOfferer { return offerers }))
}

// One endpoint split into a profile per wire: two labelled "Claude", one
// "Open", one "Later" whose models nothing serves yet, and one unlabelled.
func labelConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Providers = map[string]config.Provider{
		"proxy-a":     {Label: "Claude", Wire: "anthropic", BaseURL: "https://m.example", Models: []string{"claude-opus-5-5"}},
		"proxy-b":     {Label: "Claude", Wire: "chat", BaseURL: "https://m.example", Models: []string{"claude-opus-5-5"}},
		"proxy-open":  {Label: "Open", Wire: "chat", BaseURL: "https://m.example", Models: []string{"glm-5"}},
		"proxy-later": {Label: "Later", Wire: "responses", BaseURL: "https://m.example"},
		"plain":       {Wire: "anthropic", BaseURL: "https://p.example", Models: []string{"x"}},
	}
	return cfg
}

func choiceNames(choices []Choice) string {
	var out []string
	for _, c := range choices {
		s := c.Label + "=" + c.Name
		if c.Unavailable != "" {
			s += "(" + c.Unavailable + ")"
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// Profiles sharing a label are one choice, the one the CLI can run on; an
// unlabelled profile shows by name; a label the CLI reaches through no
// profile is not offered.
func TestChoicesAreOnePerLabelTheCLICanRunOn(t *testing.T) {
	cfg := labelConfig(t)
	if got := choiceNames(Choices(cfg, "claude", cfg.Tools["claude"], "")); got != "Claude=proxy-a,plain=plain" {
		t.Fatalf("claude's choices = %s", got)
	}
	// opencode speaks every wire: the first of the two Claude profiles by
	// name, unless the CLI's default is the other.
	if got := choiceNames(Choices(cfg, "opencode", cfg.Tools["opencode"], "")); got != "Claude=proxy-a,Open=proxy-open,plain=plain" {
		t.Fatalf("opencode's choices = %s", got)
	}
	if got := choiceNames(Choices(cfg, "opencode", cfg.Tools["opencode"], "proxy-b")); got != "Claude=proxy-b,Open=proxy-open,plain=plain" {
		t.Fatalf("opencode's choices preferring its default = %s", got)
	}
	if Label(cfg, "plain") != "plain" || Label(cfg, "proxy-b") != "Claude" {
		t.Fatalf("labels = %q, %q", Label(cfg, "plain"), Label(cfg, "proxy-b"))
	}
}

// An offerer hides a profile from a CLI, and holds one back with a reason:
// that one is shown to every CLI that can be pointed at a provider, after
// the ones it can run on, and refused when a launch names it.
func TestAnOffererHidesAndHoldsBackProviders(t *testing.T) {
	cfg := labelConfig(t)
	f := &fakeOfferer{
		hidden:      map[string][]string{"plain": {""}, "proxy-a": {"opencode"}},
		unavailable: map[string]string{"proxy-later": "not available yet"},
	}
	useOfferers(t, f)
	if got := choiceNames(Choices(cfg, "claude", cfg.Tools["claude"], "")); got != "Claude=proxy-a,Later=proxy-later(not available yet)" {
		t.Fatalf("claude's choices = %s", got)
	}
	if got := choiceNames(Choices(cfg, "opencode", cfg.Tools["opencode"], "")); got != "Claude=proxy-b,Open=proxy-open,Later=proxy-later(not available yet)" {
		t.Fatalf("opencode's choices = %s", got)
	}
	if req := f.asked[len(f.asked)-1]; req.ToolName != "opencode" || req.Harness != HarnessOpencode {
		t.Fatalf("asked %+v", req)
	}
	if _, _, err := Choose(cfg, "claude", cfg.Tools["claude"], "proxy-later", extension.ProviderRequest{}); err == nil || !strings.Contains(err.Error(), "not available yet") {
		t.Fatalf("a launch on a held-back provider: %v", err)
	}
	if name, _, err := Choose(cfg, "claude", cfg.Tools["claude"], "proxy-a", extension.ProviderRequest{}); err != nil || name != "proxy-a" {
		t.Fatalf("a launch on an offered provider = %q, %v", name, err)
	}
}

// A held-back profile shares its label with one the CLI can run on: the one
// it can run on is the choice.
func TestARunnableProfileWinsItsLabelOverAHeldBackOne(t *testing.T) {
	cfg := labelConfig(t)
	useOfferers(t, &fakeOfferer{unavailable: map[string]string{"proxy-b": "not yet"}})
	if got := choiceNames(Choices(cfg, "opencode", cfg.Tools["opencode"], "")); got != "Claude=proxy-a,Open=proxy-open,plain=plain" {
		t.Fatalf("opencode's choices = %s", got)
	}
}

// Nothing to choose between leaves no choices: no providers, a CLI that
// cannot be pointed at one, or only held-back ones.
func TestNoRunnableProviderIsNoChoices(t *testing.T) {
	cfg := labelConfig(t)
	useOfferers(t, &fakeOfferer{unavailable: map[string]string{"proxy-later": "not yet"}, hidden: map[string][]string{"proxy-a": {""}, "plain": {""}}})
	if got := Choices(cfg, "claude", cfg.Tools["claude"], ""); got != nil {
		t.Fatalf("claude with only a held-back provider: %s", choiceNames(got))
	}
	if got := Choices(cfg, "terminal", cfg.Tools["terminal"], ""); got != nil {
		t.Fatalf("a shell's choices: %s", choiceNames(got))
	}
	empty := testConfig(t)
	empty.Providers = nil
	if got := Choices(empty, "claude", empty.Tools["claude"], ""); got != nil {
		t.Fatalf("no providers: %s", choiceNames(got))
	}
}
