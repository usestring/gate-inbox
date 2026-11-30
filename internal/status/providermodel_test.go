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
