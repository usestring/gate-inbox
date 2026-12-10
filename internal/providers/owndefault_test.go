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

func TestOpencodeDefaultModelReadsItsConfig(t *testing.T) {
	dir := t.TempDir()
	if got := opencodeDefaultModel(dir); got != "" {
		t.Errorf("no config file = %q", got)
	}
	if got := opencodeDefaultModel(""); got != "" {
		t.Errorf("no config dir = %q", got)
	}
	// The config is JSONC: comments and a trailing comma are opencode's own
	// spelling, and the model is taken as written.
	settings := `{
		// the operator's choice
		"model": "opencode/muse-ember-1.1-free",
		"theme": "x", // a trailing comma, with a comment after it
	}
	`
	if err := os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := opencodeDefaultModel(dir); got != "opencode/muse-ember-1.1-free" {
		t.Errorf("opencodeDefaultModel = %q, want the config's model as written", got)
	}
	// A plain .json takes the jsonc's place when there is no jsonc.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(`{"model": "anthropic/claude-x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := opencodeDefaultModel(dir); got != "anthropic/claude-x" {
		t.Errorf("opencode.json = %q", got)
	}
	t.Setenv("OPENCODE_CONFIG_DIR", dir)
	if got := opencodeConfigDir(); got != dir {
		t.Errorf("opencodeConfigDir = %q, want OPENCODE_CONFIG_DIR", got)
	}
}

// An opencode launch the chooser routes, with no model, runs on opencode's
// own default where the chosen provider lists the bare model; where it
// names a model on opencode's own login instead, the launch steps aside to
// that login with no model pinned, so opencode reads its own config -- it
// does not run on the provider's first model, which nobody chose. A launch
// that names a provider or a tool block does, as before.
func TestAnOpencodeLaunchOnItsOwnDefault(t *testing.T) {
	cfg := testConfig(t)
	cfg.Providers["go"] = config.Provider{Wire: "chat", BaseURL: "https://go.example", Models: []string{"glm-4", "glm-5"}}
	opencode := cfg.Tools["opencode"]
	spawn := extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn}

	chooser := &fakeChooser{name: "go"}
	useChooser(t, chooser)
	useOwnDefault(t, map[string]string{HarnessOpencode: "opencode/muse-ember-1.1-free"})
	name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil)
	if err != nil || name != "" || model != "" {
		t.Fatalf("opencode's own default unserved = %q, %q, %v; want the own login with no model pinned", name, model, err)
	}
	if chooser.got.Model != "muse-ember-1.1-free" {
		t.Errorf("the chooser was told model %q, want opencode's bare default", chooser.got.Model)
	}

	// The provider lists it: the launch runs there on it.
	useOwnDefault(t, map[string]string{HarnessOpencode: "opencode-go/glm-5"})
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil); err != nil || name != "go" || model != "go/glm-5" {
		t.Errorf("opencode's default served = %q, %q, %v; want go/glm-5", name, model, err)
	}
	// Its own default naming a configured provider runs on that one.
	useOwnDefault(t, map[string]string{HarnessOpencode: "go/glm-5"})
	chooser.name = "proxy"
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil); err != nil || name != "go" || model != "go/glm-5" {
		t.Errorf("opencode's default on go = %q, %q, %v; want go/glm-5", name, model, err)
	}
	// An explicit provider, or one the tool block names, is the operator's
	// choice of model list: its first stands.
	chooser.name = "go"
	useOwnDefault(t, map[string]string{HarnessOpencode: "opencode/muse-ember-1.1-free"})
	if _, model, _, err := ForLaunch(cfg, "opencode", opencode, "go", "", "", spawn, nil); err != nil || model != "go/glm-4" {
		t.Errorf("explicit provider go = %q, %v; want its first", model, err)
	}
	blocked := opencode
	blocked.Provider = "go"
	if _, model, _, err := ForLaunch(cfg, "opencode", blocked, "", "", "", spawn, nil); err != nil || model != "go/glm-4" {
		t.Errorf("tool block provider go = %q, %v; want its first", model, err)
	}
	// No own default named: the provider's first, as before.
	useOwnDefault(t, map[string]string{})
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil); err != nil || name != "go" || model != "go/glm-4" {
		t.Errorf("no own default = %q, %q, %v; want go/glm-4", name, model, err)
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
