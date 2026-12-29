package hooks

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/usestring/gate-inbox/grant"
)

func envOf(t *testing.T, path string) map[string]any {
	t.Helper()
	env, _ := readJSON(t, path)["env"].(map[string]any)
	return env
}

func TestSharedSettingsWrapWideOutput(t *testing.T) {
	m := NewManager(t.TempDir())
	path, err := m.EnsureSettings()
	if err != nil {
		t.Fatal(err)
	}
	if path != m.SettingsPath() {
		t.Fatalf("EnsureSettings wrote %s, SettingsPath says %s", path, m.SettingsPath())
	}
	if got := envOf(t, path)[HorizontalScrollEnv]; got != "0" {
		t.Fatalf("shared file sets %s = %v, want \"0\"", HorizontalScrollEnv, got)
	}
	// Left at the default, a session with no file of its own stays on the
	// shared one, which already carries it.
	if err := m.SetSessionHorizontalScroll("abc12345", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.SessionSettingsPath("abc12345")); !os.IsNotExist(err) {
		t.Fatalf("the default made a file of the session's own: %v", err)
	}
}

func TestSessionSettingsKeepTheScrollDefault(t *testing.T) {
	m := NewManager(t.TempDir())
	path, err := m.WriteSessionSettings("abc12345", []grant.Grant{{Kind: grant.KindDomain, Value: "example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := envOf(t, path)[HorizontalScrollEnv]; got != "0" {
		t.Fatalf("granted session's file sets %s = %v, want \"0\"", HorizontalScrollEnv, got)
	}
	if err := m.SetSessionProviderURL("abc12345", "https://provider.example"); err != nil {
		t.Fatal(err)
	}
	env := envOf(t, path)
	if env[HorizontalScrollEnv] != "0" || env["ANTHROPIC_BASE_URL"] != "https://provider.example" {
		t.Fatalf("provider launch's env = %v, want both the default and the endpoint", env)
	}
	// Taking the grants and the endpoint away leaves nothing of its own.
	if _, err := m.WriteSessionSettings("abc12345", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSessionProviderURL("abc12345", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a file left with only the shared default stayed: %v", err)
	}
}

func TestOptedOutSessionCarriesNoScrollVariable(t *testing.T) {
	m := NewManager(t.TempDir())
	if err := m.SetSessionHorizontalScroll("abc12345", true); err != nil {
		t.Fatal(err)
	}
	path := m.SessionSettingsPath("abc12345")
	if m.LaunchSettingsPath("abc12345") != path {
		t.Fatal("an opted-out session still launches on the shared file")
	}
	settings := readJSON(t, path)
	if _, set := settings["env"]; set {
		t.Fatalf("opted-out file carries an env: %v", settings["env"])
	}
	if settings["permissions"] == nil {
		t.Fatalf("opted-out file lost the shared key-dir denials: %v", settings)
	}
	// A grant written later, as a parent's grant is while the session runs,
	// keeps the opt-out.
	if _, err := m.WriteSessionSettings("abc12345", []grant.Grant{{Kind: grant.KindDomain, Value: "example.com"}}); err != nil {
		t.Fatal(err)
	}
	if _, set := envOf(t, path)[HorizontalScrollEnv]; set {
		t.Fatal("a grant put the default back into an opted-out file")
	}
	// Revoking every grant and the endpoint keeps the file: without it the
	// session would go back to the shared default.
	if err := m.SetSessionProviderURL("abc12345", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.WriteSessionSettings("abc12345", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("an opted-out file was removed: %v", err)
	}
	// Opting back in removes a file that then carries nothing of its own.
	if err := m.SetSessionHorizontalScroll("abc12345", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("opting back in left the file behind: %v", err)
	}
	if m.LaunchSettingsPath("abc12345") != m.SettingsPath() {
		t.Fatal("opted back in, the session does not launch on the shared file")
	}
}

func TestScrollSettingKeepsTheFilesOtherEnv(t *testing.T) {
	m := NewManager(t.TempDir())
	path := m.SessionSettingsPath("abc12345")
	// A file written before the default: its own env, a grant and a window,
	// and no scroll variable.
	old := map[string]any{
		"env":               map[string]any{"ANTHROPIC_BASE_URL": "https://provider.example", OneMillionContextEnv: "0"},
		"permissions":       map[string]any{"allow": []any{"WebFetch(domain:example.com)"}},
		"autoCompactWindow": 400000,
	}
	raw, _ := json.Marshal(old)
	if err := os.MkdirAll(m.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSessionHorizontalScroll("abc12345", false); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, path)
	env := settings["env"].(map[string]any)
	if env[HorizontalScrollEnv] != "0" || env["ANTHROPIC_BASE_URL"] != "https://provider.example" || env[OneMillionContextEnv] != "0" {
		t.Fatalf("env = %v, want the default beside the file's own variables", env)
	}
	if allow := settings["permissions"].(map[string]any)["allow"].([]any); len(allow) != 1 || allow[0] != "WebFetch(domain:example.com)" {
		t.Fatalf("permissions = %v, want the grant kept", settings["permissions"])
	}
	if compactWindow(settings) != 400000 {
		t.Fatalf("window = %v, want it kept", settings[compactWindowKey])
	}
	// Opting out takes only the scroll variable out.
	if err := m.SetSessionHorizontalScroll("abc12345", true); err != nil {
		t.Fatal(err)
	}
	env = envOf(t, path)
	if _, set := env[HorizontalScrollEnv]; set || env["ANTHROPIC_BASE_URL"] != "https://provider.example" || env[OneMillionContextEnv] != "0" {
		t.Fatalf("opted-out env = %v, want only the scroll variable gone", env)
	}
	// And a grant written over it keeps the rest.
	if _, err := m.WriteSessionSettings("abc12345", []grant.Grant{{Kind: grant.KindDomain, Value: "example.org"}}); err != nil {
		t.Fatal(err)
	}
	if env := envOf(t, path); env["ANTHROPIC_BASE_URL"] != "https://provider.example" || env[OneMillionContextEnv] != "0" {
		t.Fatalf("env after a grant = %v, want the file's own variables kept", env)
	}
}
