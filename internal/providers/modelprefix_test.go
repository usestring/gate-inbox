package providers

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
)

// goProxy routes any OpenCode Go model as opencode-go/<id>; it lists two.
var goProxy = config.Provider{Wire: "chat", BaseURL: "https://go.example", Models: []string{"glm-5", "kimi-k3"}, ModelPrefix: "opencode-go/"}

func prefixConfig(t *testing.T) config.Config {
	cfg := testConfig(t)
	cfg.Providers["go-proxy"] = goProxy
	return cfg
}

// An opencode launch of any model, listed or not, bare or spelt with the
// profile's prefix, runs on a profile with a model_prefix, whether the
// chooser or the launch picked it.
func TestAModelPrefixProfileTakesAnyOpencodeModel(t *testing.T) {
	cfg := prefixConfig(t)
	opencode := cfg.Tools["opencode"]
	spawn := extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn}
	useChooser(t, &fakeChooser{name: "go-proxy"})
	useOwnDefault(t, map[string]string{})

	for _, tc := range []struct{ requested, model, want string }{
		{"", "glm-5", "go-proxy/glm-5"},
		{"", "muse-ember-1.1-free", "go-proxy/muse-ember-1.1-free"},
		{"", "opencode-go/muse-ember-1.1-free", "go-proxy/muse-ember-1.1-free"},
		{"", "opencode-go/glm-5", "go-proxy/glm-5"},
		{"go-proxy", "muse-ember-1.1-free", "go-proxy/muse-ember-1.1-free"},
		{"go-proxy", "opencode-go/muse-ember-1.1-free", "go-proxy/muse-ember-1.1-free"},
		{"go-proxy", "go-proxy/muse-ember-1.1-free", "go-proxy/muse-ember-1.1-free"},
	} {
		name, model, _, err := ForLaunch(cfg, "opencode", opencode, tc.requested, tc.model, "", spawn, nil)
		if err != nil || name != "go-proxy" || model != tc.want {
			t.Errorf("provider %q model %q = %q, %q, %v; want go-proxy, %q", tc.requested, tc.model, name, model, err, tc.want)
		}
	}

	// Another provider's prefix still steps the default aside, and is
	// refused by the profile when the launch names it.
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "opencode/claude-x", "", spawn, nil); err != nil || name != "" || model != "opencode/claude-x" {
		t.Errorf("another provider's model = %q, %q, %v; want the own login", name, model, err)
	}
	if _, _, _, err := ForLaunch(cfg, "opencode", opencode, "go-proxy", "opencode/claude-x", "", spawn, nil); err == nil {
		t.Error("go-proxy took another provider's model")
	}
	// Provider none is still the own login.
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, None, "opencode-go/muse-ember-1.1-free", "", spawn, nil); err != nil || name != "" || model != "opencode-go/muse-ember-1.1-free" {
		t.Errorf("provider none = %q, %q, %v; want the own login", name, model, err)
	}
	// pi has no per-model request id, so it still needs the model listed.
	if _, _, _, err := ForLaunch(cfg, "pi", cfg.Tools["pi"], "go-proxy", "muse-ember-1.1-free", "", spawn, nil); err == nil {
		t.Error("pi took a model go-proxy does not list")
	}
}

// opencode's own default spelt with the profile's prefix runs on the
// profile when the chooser names it, listed or not; one on another of its
// providers steps aside as before.
func TestAnOpencodeOwnDefaultUnderTheModelPrefix(t *testing.T) {
	cfg := prefixConfig(t)
	opencode := cfg.Tools["opencode"]
	spawn := extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn}
	useChooser(t, &fakeChooser{name: "go-proxy"})

	useOwnDefault(t, map[string]string{HarnessOpencode: "opencode-go/muse-ember-1.1-free"})
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil); err != nil || name != "go-proxy" || model != "go-proxy/muse-ember-1.1-free" {
		t.Errorf("own default under the prefix = %q, %q, %v; want go-proxy/muse-ember-1.1-free", name, model, err)
	}
	useOwnDefault(t, map[string]string{HarnessOpencode: "opencode/muse-ember-1.1-free"})
	if name, model, _, err := ForLaunch(cfg, "opencode", opencode, "", "", "", spawn, nil); err != nil || name != "" || model != "" {
		t.Errorf("own default on another provider = %q, %q, %v; want the own login with no model", name, model, err)
	}
}

// Off the profile, an unlisted model it took is its own as much as a listed
// one: the own login runs its default rather than a bare name it lacks.
// Back on, it is the profile's again.
func TestOffAndBackOnAModelPrefixProfile(t *testing.T) {
	cfg := prefixConfig(t)
	opencode := cfg.Tools["opencode"]
	if got := OffModel(cfg, "opencode", opencode, "go-proxy", "go-proxy/muse-ember-1.1-free"); got != "" {
		t.Errorf("OffModel = %q, want the CLI's default", got)
	}
	for _, model := range []string{"muse-ember-1.1-free", "opencode-go/muse-ember-1.1-free"} {
		if got, err := BackOn(cfg, "opencode", opencode, "go-proxy", model); err != nil || got != "go-proxy/muse-ember-1.1-free" {
			t.Errorf("BackOn(%q) = %q, %v", model, got, err)
		}
	}
}

// opencode asks the endpoint for every model under the prefix, and its
// provider block names the launch's model when the profile does not list it.
func TestWireOpencodeUnderAModelPrefix(t *testing.T) {
	cfg := prefixConfig(t)
	env := map[string]string{hooks.EnvSessionID: "abcd1234"}
	if _, err := Wire(Request{
		Name: "go-proxy", Provider: cfg.Providers["go-proxy"], ToolName: "opencode", Tool: cfg.Tools["opencode"],
		Command: "opencode", Env: env, SessionID: "abcd1234", Model: "go-proxy/muse-ember-1.1-free", HooksDir: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}
	var content struct {
		Model    string `json:"model"`
		Provider map[string]struct {
			Models map[string]map[string]any `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]any{
		"glm-5":               {"id": "opencode-go/glm-5"},
		"kimi-k3":             {"id": "opencode-go/kimi-k3"},
		"muse-ember-1.1-free": {"id": "opencode-go/muse-ember-1.1-free"},
	}
	if got := content.Provider["go-proxy"].Models; !reflect.DeepEqual(got, want) || content.Model != "go-proxy/muse-ember-1.1-free" {
		t.Errorf("model %q, models %v\nwant %v", content.Model, got, want)
	}
}
