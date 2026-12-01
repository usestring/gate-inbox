package launch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// providerManager is a board whose config names one provider of each wire.
func providerManager(t *testing.T) *hooks.Manager {
	t.Helper()
	dir := t.TempDir()
	cfg := `[providers.proxy]
wire = "anthropic"
base_url = "https://proxy.example"
key_env = "GI_TEST_PROXY_KEY"
models = ["claude-opus-5-5"]

[providers.codex-proxy]
wire = "responses"
base_url = "https://proxy.example"
key_env = "GI_TEST_PROXY_KEY"
models = ["gpt-5.5"]
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return hooks.NewManager(dir)
}

// A claude session on a provider gets the endpoint and key over whatever
// the operator's shell exports, and neither credential that would win over
// them; without a provider it gets the environment it always got.
func TestALaunchOnAProviderIsPointedAtIt(t *testing.T) {
	manager := providerManager(t)
	t.Setenv("GI_TEST_PROXY_KEY", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", "https://operator.example")
	t.Setenv("ANTHROPIC_API_KEY", "sk-operator")
	tool := config.Tool{Command: "cat", MCP: "claude"}

	_, env, err := Compose(manager, "claude", tool, tool.Command, "abcd1234", "claude-opus-5-5", "", "proxy", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"ANTHROPIC_BASE_URL":       "https://proxy.example",
		"ANTHROPIC_AUTH_TOKEN":     "test-key",
		"ANTHROPIC_API_KEY":        "",
		"ENABLE_PROMPT_CACHING_1H": "1",
		extension.ProviderNameEnv:  "proxy",
		hooks.EnvSessionID:         "abcd1234",
		"CLAUDE_CODE_OAUTH_TOKEN":  "",
		extension.ProviderKeyEnv:   "test-key",
	} {
		if got := env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	_, plain, err := Compose(manager, "claude", tool, tool.Command, "abcd1234", "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain["ANTHROPIC_BASE_URL"] != "https://operator.example" || plain["ANTHROPIC_API_KEY"] != "sk-operator" {
		t.Errorf("a launch with no provider changed the operator's own variables: %q %q", plain["ANTHROPIC_BASE_URL"], plain["ANTHROPIC_API_KEY"])
	}
	for _, key := range []string{extension.ProviderNameEnv, extension.ProviderKeyEnv, "ENABLE_PROMPT_CACHING_1H", "ANTHROPIC_AUTH_TOKEN"} {
		if _, set := plain[key]; set {
			t.Errorf("a launch with no provider set %s", key)
		}
	}
}

func TestClaudeProviderEndpointInLaunchSettings(t *testing.T) {
	manager := providerManager(t)
	t.Setenv("GI_TEST_PROXY_KEY", "test-key")
	t.Setenv(extension.ProviderNameEnv, "parent-proxy")
	t.Setenv("ANTHROPIC_BASE_URL", "https://parent.example")
	tool := config.Tool{Command: "cat", MCP: "claude", StatusSource: hooks.StatusSourceClaude}
	const id = "abcd1234"
	if err := manager.SetSessionCompactWindow(id, 250000); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"proxy", ""} {
		command, _, err := Environment(manager, "claude", tool, tool.Command, id, "", "", provider, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		path := manager.SessionSettingsPath(id)
		if !strings.Contains(command, path) {
			t.Fatalf("settings file missing from %s", command)
		}
		if _, err := manager.WriteSessionSettings(id, nil); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var settings struct {
			Env               map[string]string
			AutoCompactWindow int
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatal(err)
		}
		want := ""
		if provider == "proxy" {
			want = "https://proxy.example"
		}
		if settings.Env["ANTHROPIC_BASE_URL"] != want || settings.AutoCompactWindow != 250000 || strings.Contains(string(raw), "test-key") {
			t.Fatalf("unexpected launch settings for provider %q: %s", provider, raw)
		}
	}
}

// A session on a provider that launches another (create_session and
// `gate-inbox spawn` run in its own process) passes none of its wiring on: a
// child with no provider runs on its own login, and a child on another
// provider gets only that one's.
func TestAChildDoesNotInheritItsParentsProvider(t *testing.T) {
	manager := providerManager(t)
	t.Setenv("GI_TEST_PROXY_KEY", "child-key")
	parent := map[string]string{
		extension.ProviderNameEnv:  "parent-proxy",
		extension.ProviderKeyEnv:   "parent-key",
		"ANTHROPIC_BASE_URL":       "https://parent.example",
		"ANTHROPIC_AUTH_TOKEN":     "parent-key",
		"ANTHROPIC_CUSTOM_HEADERS": "X-Parent: 1",
		"ENABLE_PROMPT_CACHING_1H": "1",
		"OPENCODE_CONFIG_CONTENT":  `{"provider":{"parent-proxy":{}}}`,
		"GATE_INBOX_PI_PROVIDER":   `{"name":"parent-proxy"}`,
		// A parent on a non-Claude model points every tier at it.
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   "glm-5",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": "glm-5",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "glm-5",
		"ANTHROPIC_SMALL_FAST_MODEL":     "glm-5",
	}
	for key, value := range parent {
		t.Setenv(key, value)
	}
	claude := config.Tool{Command: "cat", MCP: "claude"}
	codex := config.Tool{Command: "cat", MCP: "codex"}
	for label, tool := range map[string]config.Tool{"claude": claude, "codex": codex} {
		_, env, err := Compose(manager, label, tool, tool.Command, "abcd1234", "", "", "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		for key := range parent {
			if env[key] != tmux.Withheld {
				t.Errorf("%s with no provider inherited %s = %q, want it unset", label, key, env[key])
			}
		}
	}
	// opencode reads two of the withheld variables itself: the inline config
	// it extends, and the provider name that keeps it off the shared server.
	opencode := config.Tool{Command: "cat", MCP: "opencode"}
	command, env, err := Compose(manager, "opencode", opencode, opencode.Command, "abcd1234", "", "", "", false, nil)
	if err != nil {
		t.Fatalf("an opencode child with no provider: %v", err)
	}
	if !strings.Contains(command, "--server-config") {
		t.Errorf("an opencode child with no provider lost the shared server: %s", command)
	}
	if _, env, err = Compose(manager, "opencode", opencode, opencode.Command, "abcd1234", "", "", "proxy", false, nil); err != nil {
		t.Fatalf("an opencode child on its own provider: %v", err)
	}
	if content := env["OPENCODE_CONFIG_CONTENT"]; strings.Contains(content, "parent-proxy") || !strings.Contains(content, `"proxy"`) {
		t.Errorf("an opencode child on its own provider got the inline config %q", content)
	}
	_, env, err = Compose(manager, "claude", claude, claude.Command, "abcd1234", "claude-opus-5-5", "", "proxy", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// On a Claude model the child's wiring sets no tier, so the parent's
	// glm-5 aliases must not survive into it.
	for _, key := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL"} {
		if env[key] != tmux.Withheld {
			t.Errorf("a claude-opus-5-5 child on its own provider kept %s = %q, want it unset", key, env[key])
		}
	}
	if env["ANTHROPIC_BASE_URL"] != "https://proxy.example" || env["ANTHROPIC_AUTH_TOKEN"] != "child-key" || env["ANTHROPIC_CUSTOM_HEADERS"] != tmux.Withheld || env[extension.ProviderNameEnv] != "proxy" {
		t.Errorf("a child on its own provider got %q %q %q %q", env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_AUTH_TOKEN"], env["ANTHROPIC_CUSTOM_HEADERS"], env[extension.ProviderNameEnv])
	}
}

// A dry run runs no key command: the plan shows a placeholder where the key
// would go.
func TestAComposedLaunchRunsNoKeyCommand(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	cfg := "[providers.proxy]\nwire = \"anthropic\"\nbase_url = \"https://proxy.example\"\nkey_command = \"touch " + marker + "; echo k\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := config.Tool{Command: "cat", MCP: "claude"}
	_, env, err := Compose(hooks.NewManager(dir), "claude", tool, tool.Command, "abcd1234", "", "", "proxy", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("composing a launch ran the key command")
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != "<provider key>" {
		t.Errorf("the plan's key = %q", env["ANTHROPIC_AUTH_TOKEN"])
	}
}

func TestALaunchRefusesAProviderAndAnAccountTogether(t *testing.T) {
	manager := providerManager(t)
	stubAccount(t, func(config.Tool, string) (string, error) { return "tok", nil })
	tool := accountTool
	tool.MCP = "claude"
	_, _, err := Compose(manager, "claude", tool, tool.Command, "abcd1234", "", "alice1", "proxy", false, nil)
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("provider and account = %v", err)
	}
}

func TestALaunchRefusesAProviderItsCLICannotSpeak(t *testing.T) {
	manager := providerManager(t)
	tool := config.Tool{Command: "cat", MCP: "claude"}
	if _, _, err := Compose(manager, "claude", tool, tool.Command, "abcd1234", "", "", "codex-proxy", false, nil); err == nil {
		t.Fatal("claude launched on a Responses provider")
	}
	if _, _, err := Compose(manager, "claude", tool, tool.Command, "abcd1234", "", "", "missing", false, nil); err == nil {
		t.Fatal("claude launched on a provider nobody configured")
	}
}

// codex's provider overrides ride the command line ahead of the board's own
// MCP overrides.
func TestACodexLaunchOnAProviderCarriesItsOverrides(t *testing.T) {
	manager := providerManager(t)
	t.Setenv("GI_TEST_PROXY_KEY", "test-key")
	tool := config.Tool{Command: "cat", MCP: "codex"}
	command, env, err := Compose(manager, "codex", tool, tool.Command, "abcd1234", "", "", "codex-proxy", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model_provider="codex-proxy"`, `model_providers.codex-proxy.base_url="https://proxy.example/v1"`, `supports_websockets=false`} {
		if !strings.Contains(command, want) {
			t.Errorf("command lacks %s:\n%s", want, command)
		}
	}
	if strings.Index(command, "model_provider=") > strings.Index(command, "mcp_servers.") {
		t.Errorf("the provider overrides come after the MCP ones:\n%s", command)
	}
	if env[extension.ProviderKeyEnv] != "test-key" {
		t.Errorf("key env = %q", env[extension.ProviderKeyEnv])
	}
	// The session header codex sends names the variable; the launch is what
	// puts this session's id in it.
	if !strings.Contains(command, `env_http_headers={"X-Session-ID"="GATE_INBOX_SESSION_ID"}`) || env[hooks.EnvSessionID] != "abcd1234" {
		t.Errorf("the session id does not reach codex's header: %q\n%s", env[hooks.EnvSessionID], command)
	}
}

// An opencode session on a provider keeps a server of its own: the shared
// one would never see the provider's inline config or key.
func TestAnOpencodeLaunchOnAProviderKeepsAPrivateServer(t *testing.T) {
	dir := t.TempDir()
	cfg := "[providers.proxy]\nwire = \"anthropic\"\nbase_url = \"https://proxy.example\"\nmodels = [\"claude-opus-5-5\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	manager := hooks.NewManager(dir)
	tool := config.Tool{Command: "cat", MCP: "opencode"}
	shared, _, err := Compose(manager, "opencode", tool, tool.Command, "abcd1234", "", "", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shared, "--server-config") {
		t.Fatalf("an opencode launch with no provider no longer offers the shared server:\n%s", shared)
	}
	private, env, err := Compose(manager, "opencode", tool, tool.Command, "abcd1234", "proxy/claude-opus-5-5", "", "proxy", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(private, "--server-config") || !strings.Contains(private, mcpreg.OpencodeAttachVerb) {
		t.Errorf("an opencode launch on a provider was offered the shared server:\n%s", private)
	}
	if !strings.Contains(env["OPENCODE_CONFIG_CONTENT"], `"proxy"`) {
		t.Errorf("OPENCODE_CONFIG_CONTENT = %q", env["OPENCODE_CONFIG_CONTENT"])
	}
}
