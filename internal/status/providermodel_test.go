package status

import (
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/internal/config"
)

// Frames of opencode 2.0.3's composer as a session on a provider opens,
// captured from the live TUI. It draws the box before it has a model, then
// for a moment the last model it used (model.json), and only then the one the
// session was launched with.
var (
	opencodeNoModelYet = strings.Join([]string{
		"  ┃",
		`  ┃  Ask anything… "Fix broken tests"`,
		"  ┃",
		"  ┃",
		"  ╹▀▀▀▀▀▀▀▀▀▀",
	}, "\n")
	opencodeLastUsedModel = strings.Join([]string{
		"  ┃",
		`  ┃  Ask anything… "Fix broken tests"`,
		"  ┃",
		"  ┃  Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high",
		"  ╹▀▀▀▀▀▀▀▀▀▀",
	}, "\n")
	opencodeOnItsModel = strings.Join([]string{
		"  ┃",
		`  ┃  Ask anything… "Fix broken tests"`,
		"  ┃",
		"  ┃  Build auto · glm-5.3-flash my-proxy",
		"  ╹▀▀▀▀▀▀▀▀▀▀",
	}, "\n")
)

func TestOpencodeIsOnItsProviderModelOnlyOnceItsRowNamesIt(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		what, pane, provider, model string
		want                        bool
	}{
		{"no model row yet", opencodeNoModelYet, "my-proxy", "glm-5.3-flash", false},
		{"the last model it used", opencodeLastUsedModel, "my-proxy", "glm-5.3-flash", false},
		{"its model", opencodeOnItsModel, "my-proxy", "glm-5.3-flash", true},
		{"its model with a variant", strings.Replace(opencodeOnItsModel, "my-proxy", "my-proxy · high", 1), "my-proxy", "glm-5.3-flash", true},
		{"its model beside the sidebar", strings.Replace(opencodeOnItsModel, "my-proxy", "my-proxy                    MCP", 1), "my-proxy", "glm-5.3-flash", true},
		{"another model on its provider", opencodeOnItsModel, "my-proxy", "glm-5.3", false},
		{"its model on another provider", opencodeOnItsModel, "other-proxy", "glm-5.3-flash", false},
		{"a provider name that is a pattern", opencodeOnItsModel, "my.proxy", "glm-5.3-flash", false},
		{"no provider", opencodeNoModelYet, "", "glm-5.3-flash", true},
		{"no model", opencodeNoModelYet, "my-proxy", "", true},
	} {
		if got := engine.OnProviderModel("opencode", tc.pane, tc.provider, tc.model); got != tc.want {
			t.Errorf("%s: OnProviderModel = %v, want %v", tc.what, got, tc.want)
		}
	}
	// A tool that draws no such row is on its model as soon as it is up.
	if !engine.OnProviderModel("claude", opencodeNoModelYet, "my-proxy", "glm-5.3-flash") {
		t.Error("a tool with no provider_model_line was held")
	}
}

func TestABadProviderModelLineIsRefused(t *testing.T) {
	_, err := NewEngine(config.Config{Tools: map[string]config.Tool{
		"opencode": {ProviderModelLine: "┃ · {model} ("},
	}})
	if err == nil || !strings.Contains(err.Error(), "provider_model_line") {
		t.Fatalf("NewEngine = %v, want a provider_model_line error", err)
	}
}

// Only the composer's model row counts, and only drawn in full. A narrow
// pane draws less of it (frames from opencode 2.0.3 at 60, 38 and 30
// columns): with no provider name, or the name cut short, the row cannot
// tell the session's model from the same id elsewhere or a cut-off sibling,
// so it holds, and the launch waits out the hold rather than typing on the
// wrong model.
func TestOnlyTheComposersFullModelRowCounts(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	composer := func(draft, row string) string {
		return "  ┃\n  ┃  " + draft + "\n  ┃\n  " + row + "\n  ╹▀▀▀▀▀▀▀▀"
	}
	const ask = `Ask anything… "Fix broken tests"`
	for _, tc := range []struct {
		what, pane string
		want       bool
	}{
		{"wide", composer(ask, "┃  Build auto · glm-5.3-flash my-proxy"), true},
		{"wide, beside the sidebar", composer(ask, "┃  Build auto · glm-5.3-flash my-proxy        MCP"), true},
		{"wide, with a variant", composer(ask, "┃  Build auto · glm-5.3-flash my-proxy · high"), true},
		{"60 columns, no provider", composer(ask, "┃  Build · glm-5.3-flash"), false},
		{"38 columns, no separator", composer(ask, "┃  auto glm-5.3-flash"), false},
		{"the name cut short", composer(ask, "┃  glm-5.3-fl…"), false},
		{"a cut-off sibling", composer(ask, "┃  Build · glm-5.…"), false},
		{"a longer id cut at the model's length", composer(ask, "┃  glm-5.3-flash…"), false},
		{"a longer id", composer(ask, "┃  Build auto · glm-5.3-flash-pro my-proxy"), false},
		{"its model on another provider", composer(ask, "┃  Build auto · glm-5.3-flash youcom"), false},
		{"its provider cut short", composer(ask, "┃  Build auto · glm-5.3-flash my-pro…"), false},
		{"the last-used model", composer(ask, "┃  Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high"), false},
		{"no model row yet", composer(ask, "┃"), false},
		{"the model typed into the composer", composer("please use · glm-5.3-flash my-proxy", "┃  Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high"), false},
		{"the model in the transcript", "  ┃  Build auto · glm-5.3-flash my-proxy\n\n" + composer(ask, "┃  Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high"), false},
	} {
		if got := engine.OnProviderModel("opencode", tc.pane, "my-proxy", "glm-5.3-flash"); got != tc.want {
			t.Errorf("%s: OnProviderModel = %v, want %v", tc.what, got, tc.want)
		}
	}
}

// A model routed under a provider's model_prefix is drawn prettified, by
// title-cased tokens under the prefix's name (a frame captured from the
// live TUI): the row never holds the raw ids the launch named, so matching
// only those held every such launch's first prompt for the full hold.
func TestOpencodePrettyModelRowCounts(t *testing.T) {
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Providers = map[string]config.Provider{
		"cli-proxy-opencode-go": {ModelPrefix: "opencode-go/"},
	}
	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pretty := strings.Join([]string{
		"  ┃",
		`  ┃  Ask anything… "What is the tech stack of this project?"`,
		"  ┃",
		"  ┃  Build · Muse Ember 1.1 OpenCode Go · max",
		"  ╹▀▀▀▀▀▀▀▀▀▀",
	}, "\n")
	for _, tc := range []struct {
		what, provider, model string
		want                  bool
	}{
		{"its pretty row", "cli-proxy-opencode-go", "muse-ember-1.1", true},
		{"another model, pretty", "cli-proxy-opencode-go", "deepseek-v4.1-flash", false},
		{"its pretty row under a profile with no prefix", "some-proxy", "muse-ember-1.1", false},
	} {
		if got := engine.OnProviderModel("opencode", pretty, tc.provider, tc.model); got != tc.want {
			t.Errorf("%s: OnProviderModel = %v, want %v", tc.what, got, tc.want)
		}
	}
	cut := strings.Replace(pretty, "Muse Ember 1.1", "Muse Ember 1.…", 1)
	if engine.OnProviderModel("opencode", cut, "cli-proxy-opencode-go", "muse-ember-1.1") {
		t.Error("a cut-off pretty model passed for the whole id")
	}
}
