package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
)

// Example profiles. The core ships none; these stand in for a build's.
var (
	anthropicProxy = config.Provider{Wire: "anthropic", BaseURL: "https://proxy.example/", KeyEnv: "PROXY_TEST_KEY",
		Models: []string{"claude-opus-5-5", "claude-haiku-5-5"}, Headers: map[string]string{"X-Team": "core"}}
	responsesProxy = config.Provider{Wire: "responses", BaseURL: "https://proxy.example", KeyEnv: "PROXY_TEST_KEY", Models: []string{"gpt-5.5"}}
	chatProxy      = config.Provider{Wire: "chat", BaseURL: "https://glm.example", Models: []string{"glm-5"}}
)

func tools(t *testing.T) map[string]config.Tool {
	t.Helper()
	cfg, err := config.Default()
	if err != nil {
		t.Fatal(err)
	}
	out := maps.Clone(cfg.Tools)
	out["pi"] = config.Tool{Command: "pi", StatusSource: hooks.StatusSourcePi, ModelFlag: "--model"}
	out["omp"] = config.Tool{Command: "omp", StatusSource: hooks.StatusSourcePi, SessionStore: "omp", ModelFlag: "--model"}
	return out
}

func testConfig(t *testing.T) config.Config {
	return config.Config{
		Tools:     tools(t),
		Providers: map[string]config.Provider{"proxy": anthropicProxy, "codex-proxy": responsesProxy, "glm": chatProxy},
	}
}

func TestHarnessNamesTheCoreWiredCLIs(t *testing.T) {
	ts := tools(t)
	for name, want := range map[string]string{"claude": HarnessClaude, "codex": HarnessCodex, "opencode": HarnessOpencode, "pi": HarnessPi, "omp": HarnessOmp, "terminal": "", "antigravity": ""} {
		got, err := Harness(name, ts[name])
		if err != nil || got != want {
			t.Errorf("Harness(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestValidateRefusesWhatTheWiringCannotUse(t *testing.T) {
	good := anthropicProxy
	cases := map[string]struct {
		name string
		p    config.Provider
		want string
	}{
		"upper-case name": {"Proxy", good, "lower case"},
		"none":            {"none", good, "means no provider"},
		"unknown wire":    {"p", config.Provider{Wire: "grpc", BaseURL: good.BaseURL}, "wire"},
		"no url":          {"p", config.Provider{Wire: "chat"}, "base_url"},
		"bad header":      {"p", config.Provider{Wire: "chat", BaseURL: good.BaseURL, Headers: map[string]string{"A: b": "c"}}, "header"},
	}
	for label, tc := range cases {
		if err := Validate(tc.name, tc.p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want an error about %q", label, err, tc.want)
		}
	}
	if err := Validate("proxy", good); err != nil {
		t.Errorf("a good profile: %v", err)
	}
}

func TestCompatibleMatchesTheWireTheCLISpeaks(t *testing.T) {
	cfg := testConfig(t)
	cases := []struct {
		tool, provider string
		ok             bool
	}{
		{"claude", "proxy", true},
		{"claude", "codex-proxy", false},
		{"claude", "glm", false},
		{"codex", "codex-proxy", true},
		{"codex", "proxy", false},
		{"opencode", "glm", true},
		{"pi", "proxy", true},
		{"omp", "codex-proxy", true},
		{"terminal", "proxy", false},
		{"claude", "missing", false},
	}
	for _, tc := range cases {
		_, err := Compatible(cfg, tc.provider, tc.tool, cfg.Tools[tc.tool])
		if (err == nil) != tc.ok {
			t.Errorf("Compatible(%s on %s) = %v, want ok=%v", tc.tool, tc.provider, err, tc.ok)
		}
	}
}

func TestAProviderWithNoModelsIsRefusedWhereTheCLIPicksByModel(t *testing.T) {
	cfg := testConfig(t)
	cfg.Providers["bare"] = config.Provider{Wire: "anthropic", BaseURL: "https://bare.example"}
	if _, err := Compatible(cfg, "bare", "claude", cfg.Tools["claude"]); err != nil {
		t.Errorf("claude needs no model list: %v", err)
	}
	if _, err := Compatible(cfg, "bare", "pi", cfg.Tools["pi"]); err == nil || !strings.Contains(err.Error(), "no models") {
		t.Errorf("pi on a provider with no models = %v", err)
	}
}

type fakeChooser struct {
	name string
	err  error
	got  extension.ProviderRequest
}

func (f *fakeChooser) DefaultProvider(_ context.Context, req extension.ProviderRequest) (string, error) {
	f.got = req
	return f.name, f.err
}

func useChooser(t *testing.T, c extension.DefaultProviderChooser) {
	t.Cleanup(UseChooser(func() (extension.DefaultProviderChooser, error) { return c, nil }))
}

func TestChooseOrder(t *testing.T) {
	cfg := testConfig(t)
	claude := cfg.Tools["claude"]
	chooser := &fakeChooser{name: "proxy"}
	useChooser(t, chooser)

	// Nothing named anywhere: the build's chooser decides, and is told which
	// tool and session it is choosing for.
	got, _, err := Choose(cfg, "claude", claude, "", extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn})
	if err != nil || got != "proxy" {
		t.Fatalf("chooser default = %q, %v", got, err)
	}
	if chooser.got.ToolName != "claude" || chooser.got.SessionID != "s1" {
		t.Errorf("the chooser was asked %+v", chooser.got)
	}
	// The tool block wins over the chooser, and "none" there turns it off.
	claude.Provider = None
	if got, _, _ := Choose(cfg, "claude", claude, "", extension.ProviderRequest{}); got != "" {
		t.Errorf("provider = none on the tool block chose %q", got)
	}
	// An explicit name wins over both; an explicit none is the own login.
	if got, _, _ := Choose(cfg, "claude", claude, "proxy", extension.ProviderRequest{}); got != "proxy" {
		t.Errorf("explicit provider chose %q", got)
	}
	claude.Provider = "proxy"
	if got, _, _ := Choose(cfg, "claude", claude, None, extension.ProviderRequest{}); got != "" {
		t.Errorf("explicit none chose %q", got)
	}
	// Whatever the source, an incompatible answer refuses the launch.
	chooser.name = "codex-proxy"
	if _, _, err := Choose(cfg, "claude", cfg.Tools["claude"], "", extension.ProviderRequest{}); err == nil {
		t.Error("a chooser's incompatible provider was accepted")
	}
	chooser.err = errors.New("flag unreadable")
	if _, _, err := Choose(cfg, "claude", cfg.Tools["claude"], "", extension.ProviderRequest{}); err == nil || !strings.Contains(err.Error(), "flag unreadable") {
		t.Errorf("a chooser error = %v", err)
	}
}

// fallbackChooser is a chooser that says which provider it fell back from.
type fallbackChooser struct {
	fakeChooser
	from string
}

func (f *fallbackChooser) DefaultProviderFallback(ctx context.Context, req extension.ProviderRequest) (string, string, error) {
	name, err := f.DefaultProvider(ctx, req)
	return name, f.from, err
}

// A launch the chooser put on the own login because its provider is down
// carries the provider it fell back from; a launch that chose the own login
// does not.
func TestForLaunchReportsTheProviderTheChooserFellBackFrom(t *testing.T) {
	cfg := testConfig(t)
	claude := cfg.Tools["claude"]
	chooser := &fallbackChooser{from: "proxy"}
	useChooser(t, chooser)
	spawn := extension.ProviderRequest{SessionID: "s1", Reason: extension.LaunchSpawn}

	// A model only the provider lists leaves it, as a relaunch off it does.
	name, model, from, err := ForLaunch(cfg, "claude", claude, "", "claude-opus-5-5", "", spawn, nil)
	if err != nil || name != "" || from != "proxy" || model != OffModel(cfg, "claude", claude, "proxy", "claude-opus-5-5") {
		t.Fatalf("fallen-back launch = %q, %q, %q, %v; want the own login marked from proxy", name, model, from, err)
	}
	if chooser.got.ToolName != "claude" || chooser.got.SessionID != "s1" {
		t.Errorf("the chooser was asked %+v", chooser.got)
	}
	// Provider none, an explicit provider, a model naming its provider, a
	// tool block's provider and a named account never ask the chooser, so
	// they are never marked.
	if _, _, from, err := ForLaunch(cfg, "claude", claude, None, "", "", spawn, nil); err != nil || from != "" {
		t.Errorf("provider none = %q, %v; want no marker", from, err)
	}
	if name, _, from, err := ForLaunch(cfg, "claude", claude, "proxy", "", "", spawn, nil); err != nil || name != "proxy" || from != "" {
		t.Errorf("explicit provider = %q, %q, %v", name, from, err)
	}
	pi := cfg.Tools["pi"]
	if _, _, from, err := ForLaunch(cfg, "pi", pi, "", "anthropic/claude-haiku-4-5", "", spawn, nil); err != nil || from != "" {
		t.Errorf("a model naming another provider = %q, %v; want no marker", from, err)
	}
	blocked := claude
	blocked.Provider = None
	if _, _, from, err := ForLaunch(cfg, "claude", blocked, "", "", "", spawn, nil); err != nil || from != "" {
		t.Errorf("tool block provider none = %q, %v; want no marker", from, err)
	}
	if _, _, from, err := ForLaunch(cfg, "claude", claude, "", "", "ALICE", spawn, nil); err != nil || from != "" {
		t.Errorf("named account = %q, %v; want no marker", from, err)
	}
	// A chooser that names a provider is not falling back, whatever it says.
	chooser.name = "proxy"
	if name, _, from, err := ForLaunch(cfg, "claude", claude, "", "", "", spawn, nil); err != nil || name != "proxy" || from != "" {
		t.Errorf("chooser naming proxy = %q, %q, %v", name, from, err)
	}
	// A fallback from a provider the tool cannot run on, or no configured
	// provider at all, is dropped.
	chooser.name = ""
	for _, bad := range []string{"codex-proxy", "nowhere"} {
		chooser.from = bad
		if _, _, from, err := ForLaunch(cfg, "claude", claude, "", "", "", spawn, nil); err != nil || from != "" {
			t.Errorf("fallback from %s = %q, %v; want it dropped", bad, from, err)
		}
	}
	// A chooser without the companion interface is asked as before.
	useChooser(t, &fakeChooser{})
	if name, _, from, err := ForLaunch(cfg, "claude", claude, "", "", "", spawn, nil); err != nil || name != "" || from != "" {
		t.Errorf("plain chooser = %q, %q, %v", name, from, err)
	}
}

// With no provider configured, named or chosen anywhere, nothing changes.
func TestNoProviderIsTheOwnLogin(t *testing.T) {
	cfg := config.Config{Tools: tools(t)}
	got, model, _, err := ForLaunch(cfg, "claude", cfg.Tools["claude"], "", "opus", "", extension.ProviderRequest{}, nil)
	if err != nil || got != "" || model != "opus" {
		t.Fatalf("ForLaunch = %q, %q, %v", got, model, err)
	}
}

func TestForLaunchKeepsAnExplicitAccountOnTheAccountPath(t *testing.T) {
	cfg := testConfig(t)
	claude := cfg.Tools["claude"]
	claude.Provider = "proxy"
	got, _, _, err := ForLaunch(cfg, "claude", claude, "", "", "ALICE", extension.ProviderRequest{}, nil)
	if err != nil || got != "" {
		t.Errorf("an account with a default provider = %q, %v; want the account path", got, err)
	}
	if _, _, _, err := ForLaunch(cfg, "claude", claude, "proxy", "", "ALICE", extension.ProviderRequest{}, nil); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("provider and account together = %v", err)
	}
}

func TestModelIsSpeltTheWayTheCLINamesAProvidersModel(t *testing.T) {
	cases := []struct {
		harness, model, want string
	}{
		{HarnessClaude, "", "claude-opus-5-5"},
		{HarnessClaude, "claude-haiku-5-5", "claude-haiku-5-5"},
		{HarnessCodex, "gpt-5.5", "gpt-5.5"},
		{HarnessOpencode, "", "proxy/claude-opus-5-5"},
		{HarnessPi, "claude-haiku-5-5", "proxy/claude-haiku-5-5"},
		{HarnessOmp, "proxy/claude-haiku-5-5", "proxy/claude-haiku-5-5"},
	}
	for _, tc := range cases {
		if got := Model(tc.harness, "proxy", anthropicProxy, tc.model); got != tc.want {
			t.Errorf("Model(%s, %q) = %q, want %q", tc.harness, tc.model, got, tc.want)
		}
	}
	if got := Model(HarnessPi, "", anthropicProxy, "opus"); got != "opus" {
		t.Errorf("no provider changed the model to %q", got)
	}
}

func TestCarriedKeepsTheSourcesProviderOnlyWhereTheNewCLIFits(t *testing.T) {
	cfg := testConfig(t)
	got, model, _, err := Carried(cfg, "proxy", "pi", cfg.Tools["pi"], "claude-haiku-5-5", extension.ProviderRequest{}, nil)
	if err != nil || got != "proxy" || model != "proxy/claude-haiku-5-5" {
		t.Errorf("claude to pi on proxy = %q, %q, %v", got, model, err)
	}
	got, model, _, err = Carried(cfg, "proxy", "claude", cfg.Tools["claude"], "proxy/claude-haiku-5-5", extension.ProviderRequest{}, nil)
	if err != nil || got != "proxy" || model != "claude-haiku-5-5" {
		t.Errorf("pi to claude on proxy = %q, %q, %v", got, model, err)
	}
	got, _, _, err = Carried(cfg, "proxy", "codex", cfg.Tools["codex"], "claude-haiku-5-5", extension.ProviderRequest{}, nil)
	if err != nil || got != "" {
		t.Errorf("claude to codex dropped onto %q, %v; want its own login", got, err)
	}
}

// fakeKeeper takes back the providers in drop.
type fakeKeeper struct {
	drop map[string]bool
	got  []extension.ProviderRequest
}

func (f *fakeKeeper) KeepProvider(_ context.Context, req extension.ProviderRequest, provider string) bool {
	f.got = append(f.got, req)
	return !f.drop[provider]
}

func useKeeper(t *testing.T, k extension.ProviderKeeper) {
	t.Cleanup(UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{k} }))
}

func TestAKeeperTakesASavedProviderBack(t *testing.T) {
	keeper := &fakeKeeper{drop: map[string]bool{"proxy": true}}
	useKeeper(t, keeper)
	req := extension.ProviderRequest{SessionID: "s1", ToolName: "claude", Reason: extension.LaunchRelaunch}
	if got := Kept("proxy", req); got != "" {
		t.Errorf("a provider the keeper dropped was kept: %q", got)
	}
	if len(keeper.got) != 1 || keeper.got[0] != req {
		t.Errorf("the keeper was asked %+v", keeper.got)
	}
	if got := Kept("glm", req); got != "glm" {
		t.Errorf("a provider the keeper keeps came back %q", got)
	}
	// A session on no provider asks nothing.
	keeper.got = nil
	if got := Kept("", req); got != "" || len(keeper.got) != 0 {
		t.Errorf("no provider = %q, asked %d times", got, len(keeper.got))
	}
}

func TestCarriedDropsAProviderItsKeeperTookBack(t *testing.T) {
	cfg := testConfig(t)
	useKeeper(t, &fakeKeeper{drop: map[string]bool{"proxy": true}})
	// With the chooser naming nothing, the migration lands on the account
	// path, not on the provider, and leaves it as a relaunch would
	// (OffModel): with a model the own login serves, else on the CLI's
	// default. pi's own login serves none of the proxy's models by name, and
	// claude's serves its own but not a model only the proxy lists.
	useChooser(t, &fakeChooser{})
	req := extension.ProviderRequest{SessionID: "s2", Reason: extension.LaunchMigrate}
	got, model, _, err := Carried(cfg, "proxy", "pi", cfg.Tools["pi"], "proxy/claude-haiku-5-5", req, nil)
	if err != nil || got != "" || model != "" {
		t.Errorf("a released migration to pi = %q, %q, %v; want the own login on its default", got, model, err)
	}
	got, model, _, err = Carried(cfg, "proxy", "claude", cfg.Tools["claude"], "claude-haiku-5-5", req, nil)
	if err != nil || got != "" || model != "claude-haiku-5-5" {
		t.Errorf("a released migration to claude = %q, %q, %v; want the own login on the model", got, model, err)
	}
	glm := cfg.Providers["proxy"]
	glm.Models = append(slices.Clone(glm.Models), "glm-5")
	cfg.Providers["proxy"] = glm
	got, model, _, err = Carried(cfg, "proxy", "claude", cfg.Tools["claude"], "glm-5", req, nil)
	if err != nil || got != "" || model != "" {
		t.Errorf("a released migration on a proxy-only model = %q, %q, %v; want the own login on its default", got, model, err)
	}
}

func TestKeySources(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", " k-env ")
	if got, err := Key("p", config.Provider{KeyEnv: "PROXY_TEST_KEY"}, false); err != nil || got != "k-env" {
		t.Errorf("key_env = %q, %v", got, err)
	}
	restore := runKeyCommand
	t.Cleanup(func() { runKeyCommand = restore })
	ran := ""
	runKeyCommand = func(command string) (string, error) { ran = command; return "k-cmd\n", nil }
	p := config.Provider{KeyEnv: "PROXY_TEST_KEY", KeyCommand: "print-key"}
	if got, err := Key("p", p, false); err != nil || got != "k-cmd" || ran != "print-key" {
		t.Errorf("key_command = %q, %v (ran %q)", got, err, ran)
	}
	ran = ""
	if got, _ := Key("p", p, true); got != DryRunKey || ran != "" {
		t.Errorf("a dry run read %q and ran %q", got, ran)
	}
	runKeyCommand = func(string) (string, error) { return "  \n", nil }
	if _, err := Key("p", p, false); err == nil {
		t.Error("an empty key_command answer was accepted")
	}
	t.Setenv("PROXY_TEST_KEY", "")
	if _, err := Key("p", config.Provider{KeyEnv: "PROXY_TEST_KEY"}, false); err == nil {
		t.Error("an unset key_env was accepted")
	}
	if got, err := Key("p", config.Provider{}, false); err != nil || got != "" {
		t.Errorf("no key source = %q, %v", got, err)
	}
}

// wire runs Wire for one tool on one provider and returns the command and the
// environment it added.
func wire(t *testing.T, toolName, provider, model string) (string, map[string]string) {
	t.Helper()
	cfg := testConfig(t)
	env := map[string]string{hooks.EnvSessionID: "abcd1234"}
	command, err := Wire(Request{
		Name: provider, Provider: cfg.Providers[provider], ToolName: toolName, Tool: cfg.Tools[toolName],
		Command: toolName, Env: env, SessionID: "abcd1234", Model: model, HooksDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Wire(%s on %s): %v", toolName, provider, err)
	}
	delete(env, hooks.EnvSessionID)
	return command, env
}

func TestWireClaude(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	command, env := wire(t, "claude", "proxy", "claude-opus-5-5")
	if command != "claude" {
		t.Errorf("command = %q; claude is wired through its environment only", command)
	}
	want := map[string]string{
		extension.ProviderNameEnv:  "proxy",
		extension.ProviderKeyEnv:   "test-key",
		"ANTHROPIC_BASE_URL":       "https://proxy.example",
		"ANTHROPIC_AUTH_TOKEN":     "test-key",
		"ANTHROPIC_API_KEY":        "",
		"CLAUDE_CODE_OAUTH_TOKEN":  "",
		"ENABLE_PROMPT_CACHING_1H": "1",
		"ANTHROPIC_CUSTOM_HEADERS": "X-Team: core",
	}
	for _, key := range claudeModelTiers {
		want[key] = tmux.Withheld
	}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env = %v\nwant %v", env, want)
	}
}

func TestWireCodex(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	command, env := wire(t, "codex", "codex-proxy", "gpt-5.5")
	want := "codex" +
		` -c 'model_provider="codex-proxy"'` +
		` -c 'model_providers.codex-proxy.name="codex-proxy"'` +
		` -c 'model_providers.codex-proxy.base_url="https://proxy.example/v1"'` +
		` -c 'model_providers.codex-proxy.wire_api="responses"'` +
		` -c 'model_providers.codex-proxy.supports_websockets=false'` +
		` -c 'model_providers.codex-proxy.env_key="GATE_INBOX_PROVIDER_KEY"'` +
		` -c 'model_providers.codex-proxy.env_http_headers={"X-Session-ID"="GATE_INBOX_SESSION_ID"}'`
	if command != want {
		t.Errorf("command =\n%s\nwant\n%s", command, want)
	}
	if env[extension.ProviderKeyEnv] != "test-key" || len(env) != 2 {
		t.Errorf("env = %v; codex reads the key from GATE_INBOX_PROVIDER_KEY and needs nothing else", env)
	}
}

// A codex provider's headers reach codex by variable name: no value is put
// in its argv, which anyone on the box can read.
func TestWireCodexKeepsHeaderValuesOutOfArgv(t *testing.T) {
	cfg := testConfig(t)
	p := cfg.Providers["codex-proxy"]
	p.Headers = map[string]string{"X-Team": "core", "X-Secret": "s3cret"}
	env := map[string]string{}
	command, err := Wire(Request{Name: "codex-proxy", Provider: p, ToolName: "codex", Tool: cfg.Tools["codex"], Command: "codex", Env: env, HooksDir: t.TempDir(), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(command, "s3cret") || strings.Contains(command, "core") {
		t.Errorf("a header value is in argv: %s", command)
	}
	if !strings.Contains(command, `env_http_headers={"X-Secret"="GATE_INBOX_PROVIDER_HEADER_0","X-Session-ID"="GATE_INBOX_SESSION_ID","X-Team"="GATE_INBOX_PROVIDER_HEADER_1"}`) || strings.Count(command, "env_http_headers") != 1 {
		t.Errorf("command names no header variables: %s", command)
	}
	if env["GATE_INBOX_PROVIDER_HEADER_0"] != "s3cret" || env["GATE_INBOX_PROVIDER_HEADER_1"] != "core" {
		t.Errorf("env = %v", env)
	}
	// A profile that sets the session header itself keeps its own value.
	p.Headers = map[string]string{"x-session-id": "fixed"}
	command, err = Wire(Request{Name: "codex-proxy", Provider: p, ToolName: "codex", Tool: cfg.Tools["codex"], Command: "codex", Env: map[string]string{}, HooksDir: t.TempDir(), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, `env_http_headers={"x-session-id"="GATE_INBOX_PROVIDER_HEADER_0"}`) {
		t.Errorf("the profile's own session header was overridden: %s", command)
	}
	// A session launched from this one does not inherit them.
	Unwire(env)
	if env["GATE_INBOX_PROVIDER_HEADER_0"] != tmux.Withheld || env[extension.ProviderNameEnv] != tmux.Withheld {
		t.Errorf("Unwire left %v", env)
	}
}

func TestWireOpencode(t *testing.T) {
	command, env := wire(t, "opencode", "glm", "glm/glm-5")
	if command != "opencode" {
		t.Errorf("command = %q", command)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content); err != nil {
		t.Fatalf("%s is not JSON: %v", OpencodeConfigContentEnv, err)
	}
	want := map[string]any{
		"model": "glm/glm-5",
		"provider": map[string]any{"glm": map[string]any{
			"name": "glm", "npm": "@ai-sdk/openai-compatible",
			"options": map[string]any{"baseURL": "https://glm.example/v1"},
			"models":  map[string]any{"glm-5": map[string]any{}},
		}},
	}
	if !reflect.DeepEqual(content, want) {
		t.Errorf("content = %v\nwant %v", content, want)
	}
	if env[extension.ProviderKeyEnv] != "" {
		t.Errorf("a provider with no key source set a key: %q", env[extension.ProviderKeyEnv])
	}
}

func TestWireOpencodeKeepsAnInheritedInlineConfig(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	cfg := testConfig(t)
	env := map[string]string{OpencodeConfigContentEnv: `{"theme":"dark","provider":{"mine":{"npm":"x"}},"disabled_providers":["opencode","openrouter"]}`}
	if _, err := Wire(Request{Name: "proxy", Provider: cfg.Providers["proxy"], ToolName: "opencode", Tool: cfg.Tools["opencode"],
		Command: "opencode", Env: env, Model: "proxy/claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	var content map[string]any
	_ = json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content)
	providers := content["provider"].(map[string]any)
	if content["theme"] != "dark" || providers["mine"] == nil || providers["proxy"] == nil {
		t.Errorf("merged content = %v", content)
	}
	// A list the operator set is kept exactly as they set it, and none is
	// added: the wiring restricts no provider.
	if got := fmt.Sprint(content["disabled_providers"]); got != "[opencode openrouter]" {
		t.Errorf("disabled_providers = %s", got)
	}
	if _, ok := content["enabled_providers"]; ok {
		t.Errorf("enabled_providers = %v, want none set", content["enabled_providers"])
	}
	options := providers["proxy"].(map[string]any)["options"].(map[string]any)
	if options["apiKey"] != "{env:GATE_INBOX_PROVIDER_KEY}" || options["baseURL"] != "https://proxy.example/v1" {
		t.Errorf("options = %v", options)
	}
	env[OpencodeConfigContentEnv] = "not json"
	if _, err := Wire(Request{Name: "proxy", Provider: cfg.Providers["proxy"], ToolName: "opencode", Tool: cfg.Tools["opencode"], Command: "opencode", Env: env}); err == nil {
		t.Error("an inherited inline config that is not JSON was overwritten silently")
	}
}

// A routed opencode session starts on its provider's model when one is
// named, but the wiring holds it to nothing: even a profile named like one
// of opencode's own providers gets no enabled or disabled list, so the TUI
// picker in the attached pane can select any model opencode reaches.
func TestWireOpencodeRestrictsNoProvider(t *testing.T) {
	cfg := testConfig(t)
	env := map[string]string{}
	if _, err := Wire(Request{Name: "opencode-go", Provider: cfg.Providers["glm"], ToolName: "opencode", Tool: cfg.Tools["opencode"],
		Command: "opencode", Env: env}); err != nil {
		t.Fatal(err)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content); err != nil {
		t.Fatal(err)
	}
	if _, ok := content["enabled_providers"]; ok {
		t.Errorf("enabled_providers = %v, want none set", content["enabled_providers"])
	}
	if _, ok := content["disabled_providers"]; ok {
		t.Errorf("disabled_providers = %v, want none set", content["disabled_providers"])
	}
	if _, ok := content["model"]; ok {
		t.Errorf("model = %v, want none set when the launch named none", content["model"])
	}
}

// pi and omp get the provider through the board's extension, the key named
// in each CLI's own spelling (pi expands "$VAR", omp a bare variable name),
// and every model with the fields pi reads from an extension's model.
func TestWirePiAndOmp(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	for _, tc := range []struct{ tool, provider, base, api, key string }{
		{"pi", "proxy", "https://proxy.example", "anthropic-messages", "$GATE_INBOX_PROVIDER_KEY"},
		{"omp", "codex-proxy", "https://proxy.example/v1", "openai-responses", "GATE_INBOX_PROVIDER_KEY"},
		{"omp", "proxy", "https://proxy.example", "anthropic-messages", "GATE_INBOX_PROVIDER_KEY"},
	} {
		command, env := wire(t, tc.tool, tc.provider, "")
		if command != tc.tool {
			t.Errorf("%s command = %q", tc.tool, command)
		}
		var got struct {
			Name   string         `json:"name"`
			Config map[string]any `json:"config"`
		}
		if err := json.Unmarshal([]byte(env[PiProviderEnv]), &got); err != nil {
			t.Fatalf("%s: %s is not JSON: %v", tc.tool, PiProviderEnv, err)
		}
		if got.Name != tc.provider || got.Config["baseUrl"] != tc.base || got.Config["api"] != tc.api || got.Config["apiKey"] != tc.key {
			t.Errorf("%s registers %+v", tc.tool, got)
		}
		models, _ := got.Config["models"].([]any)
		if len(models) == 0 {
			t.Fatalf("%s registers no models", tc.tool)
		}
		claude := tc.api == "anthropic-messages"
		for _, m := range models {
			model := m.(map[string]any)
			input := fmt.Sprint(model["input"])
			if claude && input != "[text image]" || !claude && input != "[text]" {
				t.Errorf("%s on %s: model %v input %s", tc.tool, tc.api, model["id"], input)
			}
			for _, field := range []string{"id", "name", "reasoning", "cost", "contextWindow", "maxTokens"} {
				if model[field] == nil {
					t.Errorf("%s: model %v has no %s", tc.tool, model["id"], field)
				}
			}
			if window, _ := model["contextWindow"].(float64); window <= 0 {
				t.Errorf("%s: model %v contextWindow %v", tc.tool, model["id"], model["contextWindow"])
			}
		}
	}
}

// wirerDriver is an extension's driver that wires providers.
type wirerDriver struct {
	extension.UnsupportedToolDriver
	got    extension.ProviderLaunch
	wiring extension.ProviderWiring
}

func (d *wirerDriver) Style() string           { return "acme" }
func (d *wirerDriver) ProviderWires() []string { return []string{extension.WireChat} }
func (d *wirerDriver) WireProvider(_ context.Context, req extension.ProviderLaunch) (extension.ProviderWiring, error) {
	d.got = req
	return d.wiring, nil
}

func TestAnExtensionsDriverWiresItsOwnCLI(t *testing.T) {
	driver := &wirerDriver{wiring: extension.ProviderWiring{Command: "acme --endpoint x", Env: map[string]string{"ACME_URL": "https://glm.example"}}}
	t.Cleanup(tooldrivers.Use(func() (map[string]extension.ToolDriver, error) {
		return map[string]extension.ToolDriver{"acme": driver}, nil
	}))
	cfg := testConfig(t)
	acme := config.Tool{Command: "acme", MCP: "acme"}
	if _, err := Compatible(cfg, "glm", "acme", acme); err != nil {
		t.Fatalf("the driver's wire: %v", err)
	}
	if _, err := Compatible(cfg, "proxy", "acme", acme); err == nil {
		t.Fatal("a wire the driver does not speak was accepted")
	}
	env := map[string]string{}
	command, err := Wire(Request{Name: "glm", Provider: cfg.Providers["glm"], ToolName: "acme", Tool: acme, Command: "acme", Env: env, SessionID: "s1", Model: "glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	if command != "acme --endpoint x" || env["ACME_URL"] != "https://glm.example" {
		t.Errorf("command %q, env %v", command, env)
	}
	if driver.got.Provider.BaseURL != "https://glm.example" || driver.got.SessionID != "s1" || driver.got.Model != "glm-5" || driver.got.SessionIDEnv != hooks.EnvSessionID {
		t.Errorf("the driver was asked %+v", driver.got)
	}
	driver.wiring = extension.ProviderWiring{Env: map[string]string{hooks.EnvSessionID: "other"}}
	if _, err := Wire(Request{Name: "glm", Provider: cfg.Providers["glm"], ToolName: "acme", Tool: acme, Command: "acme", Env: map[string]string{}}); err == nil {
		t.Error("a driver redirected the session id")
	}
}

func TestADriverThatWiresNothingRefusesEveryProvider(t *testing.T) {
	t.Cleanup(tooldrivers.Use(func() (map[string]extension.ToolDriver, error) {
		return map[string]extension.ToolDriver{"plain": &plainDriver{}}, nil
	}))
	cfg := testConfig(t)
	if _, err := Compatible(cfg, "glm", "plain", config.Tool{Command: "plain", MCP: "plain"}); err == nil || !strings.Contains(err.Error(), "nothing wires it") {
		t.Errorf("Compatible = %v", err)
	}
}

type plainDriver struct {
	extension.UnsupportedToolDriver
}

func (plainDriver) Style() string { return "plain" }

// Claude Code's background calls ask for a Claude model of each tier; on an
// endpoint serving another model, every tier is pointed at the session's.
func TestWireClaudeOnANonClaudeModelPointsEveryTierAtIt(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	cfg := testConfig(t)
	cfg.Providers["glm-anthropic"] = config.Provider{Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5"}}
	env := map[string]string{}
	if _, err := Wire(Request{Name: "glm-anthropic", Provider: cfg.Providers["glm-anthropic"], ToolName: "claude", Tool: cfg.Tools["claude"],
		Command: "claude", Env: env, Model: "glm-5"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL"} {
		if env[key] != "glm-5" {
			t.Errorf("%s = %q, want glm-5", key, env[key])
		}
	}
	// On a Claude model the operator's own aliases, which name models for
	// their own login, are withheld rather than passed to the endpoint.
	_, claudeEnv := wire(t, "claude", "proxy", "claude-opus-5-5")
	for _, key := range claudeModelTiers {
		if claudeEnv[key] != tmux.Withheld {
			t.Errorf("a Claude model on the endpoint left %s = %q, want it withheld", key, claudeEnv[key])
		}
	}
}

// Claude Code's own aliases are Claude models: they leave the tiers
// withheld, since Claude Code resolves --model sonnet through
// ANTHROPIC_DEFAULT_SONNET_MODEL and a tier set to "sonnet" sends the bare
// alias to the endpoint.
func TestWireClaudeOnAClaudeAliasWithholdsTheTiers(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	for _, model := range []string{"sonnet", "opus", "haiku", "sonnet[1m]", "opus[1m]", "opusplan", "default", "best"} {
		_, env := wire(t, "claude", "proxy", model)
		for _, key := range claudeModelTiers {
			if env[key] != tmux.Withheld {
				t.Errorf("--model %s left %s = %q, want it withheld", model, key, env[key])
			}
		}
	}
}

// Every harness gets the session's id to the endpoint: claude and opencode
// send their own, codex reads the board's from its environment as a
// fallback header, pi's extension adds its conversation id (see piext), and
// omp, which has no hook for that, carries the board's as a static header.
func TestTheSessionIDReachesTheEndpoint(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	command, _ := wire(t, "codex", "codex-proxy", "gpt-5.5")
	if !strings.Contains(command, `env_http_headers={"X-Session-ID"="`+hooks.EnvSessionID+`"}`) {
		t.Errorf("codex sends no session header:\n%s", command)
	}
	headersOf := func(tool string) map[string]any {
		_, env := wire(t, tool, "proxy", "")
		var got struct {
			Config map[string]any `json:"config"`
		}
		if err := json.Unmarshal([]byte(env[PiProviderEnv]), &got); err != nil {
			t.Fatal(err)
		}
		headers, _ := got.Config["headers"].(map[string]any)
		return headers
	}
	if got := headersOf("omp"); got[SessionHeader] != "abcd1234" || got["X-Team"] != "core" {
		t.Errorf("omp headers = %v", got)
	}
	if got := headersOf("pi"); got[SessionHeader] != nil {
		t.Errorf("pi got a static session header %v; its extension sends the conversation's own", got)
	}
	cfg := testConfig(t)
	p := cfg.Providers["proxy"]
	p.Headers = map[string]string{"x-session-id": "pinned"}
	env := map[string]string{}
	if _, err := Wire(Request{Name: "proxy", Provider: p, ToolName: "omp", Tool: cfg.Tools["omp"], Command: "omp", Env: env, SessionID: "abcd1234"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env[PiProviderEnv], "abcd1234") {
		t.Errorf("omp's static header overrode the profile's own: %s", env[PiProviderEnv])
	}
}

// A model that names its provider is a choice of that provider: a default
// steps aside for it, a provider the launch named is refused against it, and
// a migration does not carry the source's provider over it.
func TestAModelThatNamesItsProviderKeepsIt(t *testing.T) {
	cfg := testConfig(t)
	pi := cfg.Tools["pi"]
	pi.Provider = "proxy"
	got, model, _, err := ForLaunch(cfg, "pi", pi, "", "anthropic/claude-haiku-4-5", "", extension.ProviderRequest{}, nil)
	if err != nil || got != "" || model != "anthropic/claude-haiku-4-5" {
		t.Errorf("a default provider over pi's own provider = %q, %q, %v; want pi's own", got, model, err)
	}
	if got, model, _, err := ForLaunch(cfg, "pi", pi, "", "proxy/claude-haiku-5-5", "", extension.ProviderRequest{}, nil); err != nil || got != "proxy" || model != "proxy/claude-haiku-5-5" {
		t.Errorf("the default's own model = %q, %q, %v", got, model, err)
	}
	if got, model, _, err := ForLaunch(cfg, "pi", pi, "", "claude-haiku-5-5", "", extension.ProviderRequest{}, nil); err != nil || got != "proxy" || model != "proxy/claude-haiku-5-5" {
		t.Errorf("a bare model on the default = %q, %q, %v", got, model, err)
	}
	if _, _, _, err := ForLaunch(cfg, "pi", cfg.Tools["pi"], "proxy", "anthropic/claude-haiku-4-5", "", extension.ProviderRequest{}, nil); err == nil || !strings.Contains(err.Error(), `provider "anthropic"`) {
		t.Errorf("an explicit provider against the model's = %v", err)
	}
	// claude and codex spell no provider in a model name.
	claude := cfg.Tools["claude"]
	claude.Provider = "proxy"
	if got, _, _, err := ForLaunch(cfg, "claude", claude, "", "claude-opus-5-5", "", extension.ProviderRequest{}, nil); err != nil || got != "proxy" {
		t.Errorf("claude's default = %q, %v", got, err)
	}
	if got, model, _, err := Carried(cfg, "proxy", "omp", cfg.Tools["omp"], "anthropic/claude-haiku-4-5", extension.ProviderRequest{}, nil); err != nil || got != "" || model != "anthropic/claude-haiku-4-5" {
		t.Errorf("a migration carried proxy over the model's provider: %q, %q, %v", got, model, err)
	}
}

// An org-style model id the provider serves ("zai-org/glm-5") is that
// provider's model, not a provider called zai-org: naming it keeps the
// launch on the provider rather than dropping it to the CLI's own login.
func TestAnOrgStyleModelIdIsTheProvidersModel(t *testing.T) {
	cfg := testConfig(t)
	glm := cfg.Providers["glm"]
	glm.Models = []string{"zai-org/glm-5"}
	cfg.Providers["glm"] = glm
	pi := cfg.Tools["pi"]
	pi.Provider = "glm"
	if got, model, _, err := ForLaunch(cfg, "pi", pi, "", "zai-org/glm-5", "", extension.ProviderRequest{}, nil); err != nil || got != "glm" || model != "glm/zai-org/glm-5" {
		t.Errorf("default glm with its org-style model = %q, %q, %v", got, model, err)
	}
	if got, model, _, err := ForLaunch(cfg, "pi", cfg.Tools["pi"], "glm", "zai-org/glm-5", "", extension.ProviderRequest{}, nil); err != nil || got != "glm" || model != "glm/zai-org/glm-5" {
		t.Errorf("explicit glm with its org-style model = %q, %q, %v", got, model, err)
	}
	// A configured provider's prefix is still that provider.
	if _, _, _, err := ForLaunch(cfg, "pi", cfg.Tools["pi"], "glm", "proxy/claude-opus-5-5", "", extension.ProviderRequest{}, nil); err == nil {
		t.Error("glm accepted proxy's model")
	}
}

// A bare pi or omp model goes to a provider only when the provider lists
// it. A new launch whose default provider does not serve it is refused,
// naming the model and the way to the own login, rather than started on the
// own login, whose own provider for the name may bill per request; provider
// None still chooses the own login. A replacement given a model is refused
// the same way; a migration carries on a session that already ran, so the
// default steps aside for it, said in a warning. An explicit provider refuses the model either way.
func TestABareModelGoesOnlyToAProviderThatServesIt(t *testing.T) {
	cfg := testConfig(t)
	for _, tool := range []string{"pi", "omp"} {
		withDefault := cfg.Tools[tool]
		withDefault.Provider = "proxy"
		for _, reason := range []extension.LaunchReason{"", extension.LaunchSpawn} {
			_, _, _, err := ForLaunch(cfg, tool, withDefault, "", "gpt-5.5", "", extension.ProviderRequest{Reason: reason}, nil)
			if err == nil || !strings.Contains(err.Error(), "proxy does not serve model gpt-5.5") || !strings.Contains(err.Error(), `"none"`) {
				t.Errorf("%s %q launch with default proxy and gpt-5.5: %v, want a refusal naming the model and none", tool, reason, err)
			}
		}
		if got, model, _, err := ForLaunch(cfg, tool, withDefault, None, "gpt-5.5", "", extension.ProviderRequest{Reason: extension.LaunchSpawn}, nil); err != nil || got != "" || model != "gpt-5.5" {
			t.Errorf("%s with provider none and gpt-5.5 = %q, %q, %v; want the CLI's own login", tool, got, model, err)
		}
		// A replacement reaches the default only with a model it was given
		// (sessioncmd's prepareReplace keeps a kept model's provider), so an
		// unserved one is refused as a spawn's is.
		if _, _, _, err := ForLaunch(cfg, tool, withDefault, "", "gpt-5.5", "", extension.ProviderRequest{Reason: extension.LaunchReplace}, nil); err == nil {
			t.Errorf("%s replacement with default proxy and gpt-5.5 launched", tool)
		}
		var warned []string
		warn := func(why string) { warned = append(warned, why) }
		if got, model, _, err := ForLaunch(cfg, tool, withDefault, "", "gpt-5.5", "", extension.ProviderRequest{Reason: extension.LaunchMigrate}, warn); err != nil || got != "" || model != "gpt-5.5" {
			t.Errorf("%s migration with default proxy and gpt-5.5 = %q, %q, %v; want the CLI's own login", tool, got, model, err)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], "proxy") || !strings.Contains(warned[0], "gpt-5.5") {
			t.Errorf("%s: the step aside warned %q", tool, warned)
		}
		if got, model, _, err := ForLaunch(cfg, tool, withDefault, "", "claude-opus-5-5", "", extension.ProviderRequest{Reason: extension.LaunchSpawn}, warn); err != nil || got != "proxy" || model != "proxy/claude-opus-5-5" {
			t.Errorf("%s default proxy with its own model = %q, %q, %v", tool, got, model, err)
		}
		if len(warned) != 1 {
			t.Errorf("%s: a served model warned %q", tool, warned[1:])
		}
		if _, _, _, err := ForLaunch(cfg, tool, cfg.Tools[tool], "proxy", "gpt-5.5", "", extension.ProviderRequest{}, nil); err == nil {
			t.Errorf("%s: an explicit proxy accepted a model it does not serve", tool)
		}
		if got, _, _, err := Carried(cfg, "proxy", tool, cfg.Tools[tool], "gpt-5.5", extension.ProviderRequest{Reason: extension.LaunchMigrate}, nil); err != nil || got != "" {
			t.Errorf("%s migration carried proxy over gpt-5.5: %q, %v", tool, got, err)
		}
	}
}

// keySource is a keeper holding one provider's key.
type keySource struct {
	fakeKeeper
	keys map[string]string
}

func (k *keySource) ProviderKey(_ context.Context, provider string) (string, bool) {
	key, ok := k.keys[provider]
	return key, ok
}

// A key the build's keeper holds is used before the profile's key_command,
// which then never runs; a provider it holds none for reads the profile.
func TestAHeldKeyComesBeforeTheProfile(t *testing.T) {
	useKeeper(t, &keySource{keys: map[string]string{"proxy": " k-held "}})
	restore := runKeyCommand
	t.Cleanup(func() { runKeyCommand = restore })
	ran := 0
	runKeyCommand = func(string) (string, error) { ran++; return "k-cmd", nil }
	p := config.Provider{KeyCommand: "print-key"}
	if got, err := Key("proxy", p, false); err != nil || got != "k-held" || ran != 0 {
		t.Errorf("held key = %q, %v; key_command ran %d times", got, err, ran)
	}
	if got, err := Key("glm", p, false); err != nil || got != "k-cmd" || ran != 1 {
		t.Errorf("unheld key = %q, %v; key_command ran %d times", got, err, ran)
	}
	// A preview asks no one.
	if got, _ := Key("proxy", p, true); got != DryRunKey {
		t.Errorf("a dry run read %q", got)
	}
}

// A session leaving its provider keeps only a model its own login serves:
// claude on a proxy's glm-5 would relaunch on an Anthropic account asking
// for glm-5, and fail, so it gets the CLI's default instead.
func TestOffModelKeepsOnlyAModelTheOwnLoginServes(t *testing.T) {
	cfg := testConfig(t)
	cfg.Providers["glm-anthropic"] = config.Provider{Wire: "anthropic", BaseURL: "https://glm.example", Models: []string{"glm-5", "claude-opus-5-5"}}
	cases := []struct {
		tool, provider, model, want string
	}{
		{"claude", "glm-anthropic", "glm-5", ""},
		{"claude", "glm-anthropic", "claude-opus-5-5", "claude-opus-5-5"},
		{"claude", "proxy", "claude-haiku-5-5", "claude-haiku-5-5"},
		{"codex", "codex-proxy", "gpt-5.5", "gpt-5.5"},
		{"pi", "glm", "glm/glm-5", ""},
		// pi and omp exit on a bare Claude model unless exactly one
		// signed-in provider lists it, so they take their own default.
		{"pi", "proxy", "proxy/claude-opus-5-5", ""},
		{"omp", "proxy", "proxy/claude-haiku-5-5", ""},
		{"opencode", "proxy", "proxy/claude-opus-5-5", ""},
		// A model the provider does not list came from the operator.
		{"claude", "glm-anthropic", "sonnet", "sonnet"},
		{"claude", "glm-anthropic", "", ""},
	}
	for _, tc := range cases {
		if got := OffModel(cfg, tc.tool, cfg.Tools[tc.tool], tc.provider, tc.model); got != tc.want {
			t.Errorf("OffModel(%s on %s, %q) = %q, want %q", tc.tool, tc.provider, tc.model, got, tc.want)
		}
	}
}

// A parent's wiring is withheld from its child, and the marker that says so
// is not a value: an opencode child on a provider must not try to parse it
// as the inline config it would extend.
func TestWiringSeesAWithheldVariableAsUnset(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "k")
	cfg := testConfig(t)
	env := map[string]string{OpencodeConfigContentEnv: tmux.Withheld, extension.ProviderNameEnv: tmux.Withheld}
	_, err := Wire(Request{ToolName: "opencode", Tool: cfg.Tools["opencode"], Name: "proxy", Provider: anthropicProxy, Command: "opencode", Env: env, SessionID: "abcd1234"})
	if err != nil {
		t.Fatalf("an opencode child of a provider parent: %v", err)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(env[OpencodeConfigContentEnv]), &content); err != nil {
		t.Fatalf("the child's inline config %q: %v", env[OpencodeConfigContentEnv], err)
	}
	if provider, _ := content["provider"].(map[string]any); len(provider) != 1 || provider["proxy"] == nil {
		t.Errorf("the child's providers = %v, want only its own", content["provider"])
	}
}

// A launch that names no provider but a model prefixed with a configured
// one runs there, default or not: the model is the choice. A prefix naming
// no configured provider still makes the default step aside.
func TestAModelPrefixedWithAConfiguredProviderSelectsIt(t *testing.T) {
	cfg := testConfig(t)
	req := extension.ProviderRequest{SessionID: "abcd1234"}
	for _, def := range []string{"", "proxy"} {
		tool := cfg.Tools["opencode"]
		tool.Provider = def
		name, model, _, err := ForLaunch(cfg, "opencode", tool, "", "glm/glm-5", "", req, nil)
		if err != nil || name != "glm" || model != "glm/glm-5" {
			t.Errorf("default %q: ForLaunch = %q, %q, %v; want glm", def, name, model, err)
		}
		name, model, _, err = ForLaunch(cfg, "opencode", tool, "", "anthropic/claude-haiku-4-5", "", req, nil)
		if err != nil || name != "" || model != "anthropic/claude-haiku-4-5" {
			t.Errorf("default %q: an unconfigured prefix = %q, %q, %v; want the own login", def, name, model, err)
		}
	}
	// claude spells no model "<provider>/<model>": a slash is its model's.
	if name, _, _, err := ForLaunch(cfg, "claude", cfg.Tools["claude"], "", "proxy/claude-opus-5-5", "", req, nil); err != nil || name != "" {
		t.Errorf("claude took provider %q from a model prefix, %v", name, err)
	}
	// Nor does a prefix take a provider the CLI cannot run on. opencode,
	// pi and omp speak every wire, so the refusal here is a profile listing
	// no models, which they cannot reach: the launch is not refused, it just
	// takes nothing from the prefix.
	cfg.Providers["unlisted"] = config.Provider{Wire: "chat", BaseURL: "https://unlisted.example"}
	if name, model, _, err := ForLaunch(cfg, "opencode", cfg.Tools["opencode"], "", "unlisted/m1", "", req, nil); err != nil || name != "" || model != "unlisted/m1" {
		t.Errorf("opencode took a provider it cannot run on from a prefix: %q, %q, %v", name, model, err)
	}
}

// A chooser previews its default only if it implements the previewer, and
// the preview never asks DefaultProvider, which may do I/O.
func TestPreviewDefaultAsksOnlyAPreviewer(t *testing.T) {
	useChooser(t, noPreview{})
	if got := PreviewDefault("claude"); got != "" {
		t.Errorf("a chooser with no preview previewed %q", got)
	}
	useChooser(t, previewing{noPreview{}, "proxy"})
	if got := PreviewDefault("claude"); got != "proxy" {
		t.Errorf("PreviewDefault = %q, want proxy", got)
	}
}

type noPreview struct{}

func (noPreview) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	panic("the preview asked DefaultProvider")
}

type previewing struct {
	noPreview
	name string
}

func (p previewing) DefaultProviderPreview(string) string { return p.name }

// previewingChooser previews a default and then declines it at launch, as a
// build's chooser does when its provider is down.
type previewingChooser struct{ preview string }

func (previewingChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return "", nil
}

func (c previewingChooser) DefaultProviderPreview(string) string { return c.preview }

// A model picked from the previewed default's list leaves that provider the
// way a session leaving it does when the chooser declines at launch: the
// own login would otherwise start, and be revived from the saved row, on a
// model it cannot run.
func TestADeclinedPreviewedDefaultTakesItsModelOff(t *testing.T) {
	cfg := testConfig(t)
	useChooser(t, previewingChooser{preview: "proxy"})
	cases := []struct{ tool, model, want string }{
		{"claude", "claude-opus-5-5", "claude-opus-5-5"},
		{"opencode", "claude-opus-5-5", ""},
		{"pi", "claude-opus-5-5", ""},
		{"omp", "claude-haiku-5-5", ""},
		// A model the previewed provider does not list came from the operator.
		{"pi", "my-model", "my-model"},
	}
	for _, tc := range cases {
		name, model, _, err := ForLaunch(cfg, tc.tool, cfg.Tools[tc.tool], "", tc.model, "", extension.ProviderRequest{}, nil)
		if err != nil || name != "" || model != tc.want {
			t.Errorf("%s on %q with the default declined = %q, %q, %v; want the own login on %q", tc.tool, tc.model, name, model, err, tc.want)
		}
	}
}

// A tool block pinned to its own login never asks the chooser, so a model
// the operator asked for there stands even when a preview lists it.
func TestAToolPinnedToNoneKeepsItsModelDespiteAPreview(t *testing.T) {
	cfg := testConfig(t)
	useChooser(t, previewingChooser{preview: "proxy"})
	for _, toolName := range []string{"claude", "opencode", "pi", "omp"} {
		tool := cfg.Tools[toolName]
		tool.Provider = None
		name, model, _, err := ForLaunch(cfg, toolName, tool, "", "claude-opus-5-5", "", extension.ProviderRequest{}, nil)
		if err != nil || name != "" || model != "claude-opus-5-5" {
			t.Errorf("%s pinned to none = %q, %q, %v; want its own login on claude-opus-5-5", toolName, name, model, err)
		}
	}
}

// A profile's model_info wins over the wire's guess: a GPT model on
// Responses that reasons and takes images, with its own limits, and a
// non-Claude model on the Anthropic wire that does neither. A field left
// unset keeps the guess.
func TestModelInfoOverridesTheWiresGuess(t *testing.T) {
	t.Setenv("PROXY_TEST_KEY", "test-key")
	yes, no := true, false
	cfg := testConfig(t)
	codex := cfg.Providers["codex-proxy"]
	codex.ModelInfo = map[string]config.ModelInfo{"gpt-5.5": {Reasoning: &yes, Images: &yes, ContextWindow: 400000, MaxTokens: 128000}}
	anthropic := cfg.Providers["proxy"]
	anthropic.Models = []string{"glm-5", "claude-opus-5-5"}
	anthropic.ModelInfo = map[string]config.ModelInfo{"glm-5": {Reasoning: &no, Images: &no}}
	modelsOf := func(name string, p config.Provider) map[string]map[string]any {
		env := map[string]string{}
		if _, err := Wire(Request{Name: name, Provider: p, ToolName: "pi", Tool: cfg.Tools["pi"], Command: "pi", Env: env}); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Config struct {
				Models []map[string]any `json:"models"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(env[PiProviderEnv]), &got); err != nil {
			t.Fatal(err)
		}
		out := map[string]map[string]any{}
		for _, m := range got.Config.Models {
			out[m["id"].(string)] = m
		}
		return out
	}
	gpt := modelsOf("codex-proxy", codex)["gpt-5.5"]
	if gpt["reasoning"] != true || fmt.Sprint(gpt["input"]) != "[text image]" || gpt["contextWindow"] != float64(400000) || gpt["maxTokens"] != float64(128000) {
		t.Errorf("gpt-5.5 = %v", gpt)
	}
	models := modelsOf("proxy", anthropic)
	if glm := models["glm-5"]; glm["reasoning"] != false || fmt.Sprint(glm["input"]) != "[text]" || glm["contextWindow"] != float64(200000) {
		t.Errorf("glm-5 = %v, want the override and the wire's window", glm)
	}
	if opus := models["claude-opus-5-5"]; opus["reasoning"] != true || fmt.Sprint(opus["input"]) != "[text image]" {
		t.Errorf("an unlisted model lost the wire's guess: %v", opus)
	}
}

// A migration whose new CLI's default provider does not serve the model
// steps aside to the own login, as it always has, and says so through warn,
// so the operator learns where the moved session runs.
func TestAMigrationThatStepsAsideSaysSo(t *testing.T) {
	cfg := testConfig(t)
	tool := cfg.Tools["pi"]
	tool.Provider = "proxy"
	var warned []string
	got, model, _, err := Carried(cfg, "", "pi", tool, "gpt-5.5", extension.ProviderRequest{Reason: extension.LaunchMigrate}, func(why string) { warned = append(warned, why) })
	if err != nil || got != "" || model != "gpt-5.5" {
		t.Fatalf("migration onto pi with gpt-5.5 = %q, %q, %v; want the own login", got, model, err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "does not serve model gpt-5.5") {
		t.Fatalf("the step aside warned %q", warned)
	}
}
