package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/keymap"
	"github.com/usestring/gate-inbox/internal/providers"
	"github.com/usestring/gate-inbox/internal/status"
	"github.com/usestring/gate-inbox/internal/store"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// forkReleasingKeeper takes every provider back, as a build whose routing
// is off does.
type forkReleasingKeeper struct{}

func (forkReleasingKeeper) KeepProvider(context.Context, extension.ProviderRequest, string) bool {
	return false
}

// forkProviderFixture is a claude source with a captured conversation on
// provider and model ("" for its own login), and a fork_command that writes
// the provider endpoint its pane sees and its arguments to the returned file.
func forkProviderFixture(t *testing.T, provider, model string) (*Model, store.Session, string) {
	t.Helper()
	m := buildModel(t)
	setForkProxy(t, m, "anthropic")
	createSession(t, m, "source", t.TempDir(), "")
	m.selectSessionRow(t, "source")
	source := m.rows[m.cursor].sess
	if source.Tool != "claude" {
		t.Skipf("the first tool is %s, not claude", source.Tool)
	}
	if err := m.store.SetAgentSessionID(source.ID, "source-conversation"); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetLaunchTarget(source.ID, provider, "", model); err != nil {
		t.Fatal(err)
	}
	for i := range m.sessions {
		if m.sessions[i].ID == source.ID {
			m.sessions[i].AgentSessionID, m.sessions[i].Provider, m.sessions[i].Model = "source-conversation", provider, model
		}
	}
	m.rebuildRows()
	m.selectSessionRow(t, "source")

	out := filepath.Join(t.TempDir(), "fork-launch")
	tool := m.cfg.Tools["claude"]
	tool.ModelFlag = "--model"
	tool.ForkCommand = `sh -c 'printf "%s\n" "base=$ANTHROPIC_BASE_URL" "$@" > ` + tmux.ShellQuote(out) + `; cat' fork {id}`
	m.cfg.Tools["claude"] = tool
	return m, source, out
}

// setForkProxy configures provider proxy on wire, on the model and in the
// board's own config file, which the launch reads it from.
func setForkProxy(t *testing.T, m *Model, wire string) {
	t.Helper()
	m.cfg.Providers = map[string]config.Provider{
		"proxy": {Wire: wire, BaseURL: "https://proxy.example", Models: []string{"glm-5"}},
	}
	profile := "[providers.proxy]\nwire = \"" + wire + "\"\nbase_url = \"https://proxy.example\"\nmodels = [\"glm-5\"]\n"
	if err := os.WriteFile(filepath.Join(m.hooks.ConfigDir(), "config.toml"), []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
}

// launchedWith fails unless the fork's pane started with want: the
// provider endpoint it saw, then its first arguments. What the board
// appends after those (its MCP config, its prompt file) is not compared,
// but no model may ride in among it when want names none.
func launchedWith(t *testing.T, lines []string, want ...string) {
	t.Helper()
	if len(lines) < len(want) || strings.Join(lines[:len(want)], "|") != strings.Join(want, "|") {
		t.Fatalf("fork pane saw %q, want it to start with %q", lines, want)
	}
	if slices.Contains(lines[len(want):], "--model") {
		t.Fatalf("fork pane saw %q: a model after %q", lines, want)
	}
}

// forkNamed forks the selected row under name and returns the fork's row
// and the lines its fork_command wrote, once they include conversation; with
// no out, only the row.
func forkNamed(t *testing.T, m *Model, name, out, conversation string) (store.Session, []string) {
	t.Helper()
	bindTestKey(t, m, keymap.Fork, "f")
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: 'f', Text: "f"})
	m = updated.(*Model)
	if m.mode != modeFork {
		t.Fatalf("fork card did not open: mode %v, bar %q", m.mode, m.errBar.text)
	}
	m.fork.name.SetValue(name)
	updated, cmd := m.handleForkKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	m.applyCmd(t, cmd)
	if m.mode != modeFocus {
		t.Fatalf("fork refused: mode %v, bar %q", m.mode, m.errBar.text)
	}
	m.leaveFocusForFixture(t)
	var forked store.Session
	for _, sess := range m.sessionRows() {
		if sess.Name == name {
			stored, err := m.store.Get(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			forked = stored
		}
	}
	if forked.ID == "" {
		t.Fatalf("fork %q not found", name)
	}
	if out == "" {
		return forked, nil
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(out)
		if err == nil && strings.Contains(string(raw), conversation) {
			return forked, strings.Split(strings.TrimSpace(string(raw)), "\n")
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fork's pane never ran its fork_command: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A fork of a session on a provider runs on that provider and model: it
// was started on the CLI's own login, which a proxy session never had, and
// died asking for a login.
func TestForkOfAProviderSessionRunsOnItsProviderAndModel(t *testing.T) {
	m, _, out := forkProviderFixture(t, "proxy", "glm-5")
	forked, lines := forkNamed(t, m, "proxied fork", out, "source-conversation")
	if forked.Provider != "proxy" || forked.Model != "glm-5" || forked.Account != "" {
		t.Fatalf("fork row on provider %q model %q account %q; want the source's proxy and glm-5, no account", forked.Provider, forked.Model, forked.Account)
	}
	launchedWith(t, lines, "base=https://proxy.example", "source-conversation", "--model", "glm-5")
}

// A source on its own login forks onto its own login, with its model, even
// when the build's chooser would put a new launch on a provider.
func TestForkOfAnOwnLoginSessionStaysOnItsOwnLogin(t *testing.T) {
	m, _, out := forkProviderFixture(t, "", "claude-opus-5-5")
	asked := 0
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return previewChooser{preview: "proxy", asked: &asked}, nil
	}))
	forked, lines := forkNamed(t, m, "own fork", out, "source-conversation")
	if forked.Provider != "" || forked.Model != "claude-opus-5-5" {
		t.Fatalf("fork row on provider %q model %q; want the own login and the source's model", forked.Provider, forked.Model)
	}
	launchedWith(t, lines, "base=", "source-conversation", "--model", "claude-opus-5-5")
	if asked != 0 {
		t.Fatalf("the default-provider chooser was asked %d times for an own-login fork", asked)
	}
}

// A provider that no longer keeps the source is not carried: the fork goes
// where a new launch would, here the own login, on a model that login
// serves rather than one only the provider lists.
func TestForkOfASessionItsProviderReleasedLeavesTheProvider(t *testing.T) {
	m, _, out := forkProviderFixture(t, "proxy", "glm-5")
	t.Cleanup(providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{forkReleasingKeeper{}} }))
	forked, lines := forkNamed(t, m, "released fork", out, "source-conversation")
	if forked.Provider != "" || forked.Model != "" {
		t.Fatalf("fork row on provider %q model %q; want the own login on its default model", forked.Provider, forked.Model)
	}
	launchedWith(t, lines, "base=", "source-conversation")
}

// A provider the CLI cannot be pointed at is not carried either.
func TestForkOfASessionOnAnIncompatibleProviderLeavesTheProvider(t *testing.T) {
	m, _, out := forkProviderFixture(t, "proxy", "glm-5")
	setForkProxy(t, m, "responses")
	forked, lines := forkNamed(t, m, "incompatible fork", out, "source-conversation")
	if forked.Provider != "" || forked.Model != "" {
		t.Fatalf("fork row on provider %q model %q; want the own login on its default model", forked.Provider, forked.Model)
	}
	launchedWith(t, lines, "base=", "source-conversation")
}

// opencode forks by copying the conversation and resuming the copy, and the
// copy runs on the source's provider and model too: opencode takes both from
// the inline config the provider's wiring puts in its environment. Its pane
// starts through the board's opencode-attach step, which a test binary does
// not stand in for, so the environment is read from the launch the fork's
// row builds, as launchNewSession builds it.
func TestForkOfAnOpencodeSessionOnAProviderRunsOnIt(t *testing.T) {
	stubOpencodeFork(t, func(string, string) (string, error) { return "ses_copy", nil })
	m := buildModel(t)
	setForkProxy(t, m, "chat")
	source := store.Session{ID: "source-oc", Name: "source", Tool: "opencode", Cwd: t.TempDir(), Status: status.Idle, AgentSessionID: "ses_src"}
	if err := m.store.CreateSession(source); err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetLaunchTarget(source.ID, "proxy", "", "proxy/glm-5"); err != nil {
		t.Fatal(err)
	}
	loadStoredRows(t, m)
	m.selectSessionRow(t, "source")
	tool := opencodeForkTool()
	tool.MCP = "opencode"
	m.cfg.Tools["opencode"] = tool

	forked, _ := forkNamed(t, m, "oc fork", "", "")
	if forked.Provider != "proxy" || forked.Model != "proxy/glm-5" || forked.Account != "" || forked.AgentSessionID != "ses_copy" {
		t.Fatalf("fork row on provider %q model %q account %q conversation %q; want the source's proxy and model on the copy",
			forked.Provider, forked.Model, forked.Account, forked.AgentSessionID)
	}
	_, env, err := m.buildLaunch(forked.Tool, tool, tool.ResumeByIDCommand, forked.Cwd, forked.ID, forked.Model, forked.Effort, forked.Account, forked.Provider, forked.SkipPermissions, nil)
	if err != nil {
		t.Fatalf("the fork's launch: %v", err)
	}
	var inline struct {
		Model    string         `json:"model"`
		Provider map[string]any `json:"provider"`
	}
	if raw := env[providers.OpencodeConfigContentEnv]; json.Unmarshal([]byte(raw), &inline) != nil || inline.Model != "proxy/glm-5" || inline.Provider["proxy"] == nil {
		t.Fatalf("the fork's inline config = %q; want the proxy provider and proxy/glm-5", raw)
	}
}
