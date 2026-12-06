package providers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
)

func useOwnDefault(t *testing.T, models map[string]string) {
	t.Helper()
	saved := ownDefaultModel
	ownDefaultModel = func(harness string) string { return models[harness] }
	t.Cleanup(func() { ownDefaultModel = saved })
}

func TestPiDefaultModelReadsPiSettings(t *testing.T) {
	dir := t.TempDir()
	if got := piDefaultModel(dir); got != "" {
		t.Errorf("no settings file = %q", got)
	}
	settings := `{"defaultProvider": "opencode-go", "defaultModel": " glm-5 "}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := piDefaultModel(dir); got != "glm-5" {
		t.Errorf("piDefaultModel = %q, want glm-5", got)
	}
	t.Setenv("PI_CODING_AGENT_DIR", dir)
	if got := piAgentDir(); got != dir {
		t.Errorf("piAgentDir = %q, want PI_CODING_AGENT_DIR", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := piDefaultModel(dir); got != "" {
		t.Errorf("unreadable settings = %q", got)
	}
}

// A pi launch the chooser routes, with no model, runs on pi's own default
// when the chosen provider lists it, and the chooser hears that model; one
// the provider does not list leaves the provider's first, as before.
func TestAChosenProviderRunsPisOwnDefaultModel(t *testing.T) {
	cfg := testConfig(t)
	cfg.Providers["go"] = config.Provider{Wire: "chat", BaseURL: "https://go.example", Models: []string{"glm-4", "glm-5"}}
	pi := cfg.Tools["pi"]
	spawn := extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn}
	useOwnDefault(t, map[string]string{HarnessPi: "glm-5"})

	chooser := &fakeChooser{name: "go"}
	useChooser(t, chooser)
	name, model, _, err := ForLaunch(cfg, "pi", pi, "", "", "", spawn, nil)
	if err != nil || name != "go" || model != "go/glm-5" {
		t.Fatalf("pi on its own default = %q, %q, %v; want go/glm-5", name, model, err)
	}
	if chooser.got.Model != "glm-5" {
		t.Errorf("the chooser was told model %q, want pi's default", chooser.got.Model)
	}

	// A chosen provider that does not list it: its first, unchanged.
	chooser.name = "proxy"
	if name, model, _, err := ForLaunch(cfg, "pi", pi, "", "", "", spawn, nil); err != nil || name != "proxy" || model != "proxy/claude-opus-5-5" {
		t.Errorf("pi's default on a provider without it = %q, %q, %v", name, model, err)
	}
	// A model the launch names wins, and is what the chooser hears.
	chooser.name = "go"
	if _, model, _, err := ForLaunch(cfg, "pi", pi, "", "glm-4", "", spawn, nil); err != nil || model != "go/glm-4" || chooser.got.Model != "glm-4" {
		t.Errorf("explicit glm-4 = %q, %v, chooser heard %q", model, err, chooser.got.Model)
	}
	// An explicit provider, or one the tool block names, is the operator's
	// choice of model list: its first stands.
	if _, model, _, err := ForLaunch(cfg, "pi", pi, "go", "", "", spawn, nil); err != nil || model != "go/glm-4" {
		t.Errorf("explicit provider go = %q, %v; want its first", model, err)
	}
	blocked := pi
	blocked.Provider = "go"
	if _, model, _, err := ForLaunch(cfg, "pi", blocked, "", "", "", spawn, nil); err != nil || model != "go/glm-4" {
		t.Errorf("tool block provider go = %q, %v; want its first", model, err)
	}
	// On the own login the model is left to pi, which reads its settings.
	chooser.name = ""
	if name, model, _, err := ForLaunch(cfg, "pi", pi, "", "", "", spawn, nil); err != nil || name != "" || model != "" {
		t.Errorf("own login = %q, %q, %v; want no model", name, model, err)
	}
}
