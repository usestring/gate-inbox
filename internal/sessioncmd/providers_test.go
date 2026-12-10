package sessioncmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/priority"
	"github.com/usestring/gate-inbox/internal/providers"
)

// providerConfig adds two codex-style CLIs and two providers to the
// session tests' config. "cat" stands in for codex: the launch is what is
// under test, not the CLI.
const providerConfig = sessionConfig + `
[tools.coder]
command = "cat"
mcp = "codex"
model_flag = "--model"
default_status = "idle"

[tools.routed]
command = "cat"
mcp = "codex"
model_flag = "--model"
default_status = "idle"
provider = "proxy"

[providers.proxy]
description = "the team's proxy"
wire = "responses"
base_url = "https://proxy.example"
models = ["gpt-5.5", "gpt-5.5-mini"]

[providers.claude-only]
wire = "anthropic"
base_url = "https://proxy.example"
`

// goConfig adds an opencode-style CLI whose provider it reaches only through
// its model list, the kind a model can be refused against.
const goConfig = providerConfig + `
[tools.oc]
command = "cat"
mcp = "opencode"
default_status = "idle"
provider = "go-proxy"

[providers.go-proxy]
wire = "chat"
base_url = "https://proxy.example"
models = ["glm-5", "glm-5-flash"]
`

// glmConfig adds an Anthropic-wire provider serving only a model no
// Anthropic account serves.
const glmConfig = providerConfig + `
[providers.glm-claude]
wire = "anthropic"
base_url = "https://glm.example"
models = ["glm-5"]
`

// These set the process's default-provider chooser, so none is parallel.

func TestCreateOnANamedProviderRecordsItAndItsDefaultModel(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "on-proxy", Tool: "coder", Provider: "proxy"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	row, err := h.store.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Provider != "proxy" || created.Provider != "proxy" || row.Model != "gpt-5.5" || row.Account != "" {
		t.Fatalf("row provider %q model %q account %q; result provider %q", row.Provider, row.Model, row.Account, created.Provider)
	}
	if !strings.Contains(FormatSession(created), "on proxy") {
		t.Errorf("the result does not say where it runs: %s", FormatSession(created))
	}
}

func TestCreateTakesTheToolsProviderUnlessToldNone(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	routed, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "routed", Tool: "routed"})
	if err != nil || routed.Provider != "proxy" {
		t.Fatalf("default: %+v, %v", routed, err)
	}
	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "routed", Provider: providers.None})
	if err != nil || own.Provider != "" || own.Model != "" {
		t.Fatalf("none: %+v, %v", own, err)
	}
	plain, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "plain", Tool: "coder"})
	if err != nil || plain.Provider != "" {
		t.Fatalf("a tool with no provider: %+v, %v", plain, err)
	}
}

type namedChooser string

func (c namedChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return string(c), nil
}

func TestCreateAsksTheBuildForADefaultProvider(t *testing.T) {
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("proxy"), nil }))
	h := newSessionHarnessWithConfig(t, providerConfig)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "chosen", Tool: "coder"})
	if err != nil || created.Provider != "proxy" {
		t.Fatalf("chooser default: %+v, %v", created, err)
	}
}

// fallingBackChooser names no provider, saying it fell back from one.
type fallingBackChooser string

func (c fallingBackChooser) DefaultProvider(context.Context, extension.ProviderRequest) (string, error) {
	return "", nil
}

func (c fallingBackChooser) DefaultProviderFallback(context.Context, extension.ProviderRequest) (string, string, error) {
	return "", string(c), nil
}

func TestDetachedSpawnUsesSourceRouteAndPrefersTheChooser(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	source, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "claude", Account: "ALICE1"})
	if err != nil {
		t.Fatal(err)
	}
	detached := false
	opts := CreateSessionOptions{RouteFrom: source.ID, Directory: h.caller.Cwd, Nest: &detached, Priority: "high"}

	native, err := h.sessions.Create("", opts)
	if err != nil || native.Tool != "claude" || native.Account != "ALICE1" || native.Provider != "" {
		t.Fatalf("native source: %+v, %v", native, err)
	}

	if row, err := h.store.Get(native.ID); err != nil || row.Priority != priority.High {
		t.Fatalf("worker priority = %q, %v", row.Priority, err)
	}
	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "claude", Provider: providers.None})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAccount(own.ID, ""); err != nil {
		t.Fatal(err)
	}
	ownOpts := opts
	ownOpts.RouteFrom = own.ID
	worker, err := h.sessions.Create("", ownOpts)
	if err != nil || worker.Account != "" || worker.Provider != "" {
		t.Fatalf("own login: %+v, %v", worker, err)
	}

	restore := providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return namedChooser("glm-claude"), nil
	})
	proxy, err := h.sessions.Create("", opts)
	restore()
	if err != nil || proxy.Tool != "claude" || proxy.Provider != "glm-claude" || proxy.Model != "glm-5" || proxy.Account != "" {
		t.Fatalf("proxy route: %+v, %v", proxy, err)
	}

	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) {
		return fallingBackChooser("glm-claude"), nil
	}))
	if held, err := h.sessions.Create("", opts); !errors.Is(err, ErrRouteUnavailable) || held.ID != "" {
		t.Fatalf("proxy outage should hold the worker: %+v, %v", held, err)
	}
}

func TestRoutedSpawnInheritsSavedProviderWithNoChooser(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	source, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Tool: "claude", Provider: "glm-claude", Model: "glm-5"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{RouteFrom: source.ID})
	if err != nil || worker.Tool != "claude" || worker.Provider != "glm-claude" || worker.Model != "glm-5" {
		t.Fatalf("saved provider: %+v, %v", worker, err)
	}
	if _, err = h.sessions.Create(h.caller.ID, CreateSessionOptions{RouteFrom: source.ID, Tool: "coder"}); err == nil {
		t.Fatal("route-from and a different tool must be refused")
	}
}

// A session created while the build's default provider is down starts on
// its own login marked with that provider, and the first relaunch once the
// chooser's provider is up puts it on it. One created on the own login on
// purpose (provider none) is not marked and never moves.
func TestCreateWhileTheDefaultProviderIsDownMarksTheSession(t *testing.T) {
	restore := providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return fallingBackChooser("proxy"), nil })
	t.Cleanup(restore)
	h := newSessionHarnessWithConfig(t, providerConfig)
	fell, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "fell", Tool: "coder"})
	if err != nil || fell.Provider != "" || fell.FallbackFrom != "proxy" {
		t.Fatalf("Create while down: %+v, %v", fell, err)
	}
	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "coder", Provider: providers.None})
	if err != nil || own.FallbackFrom != "" {
		t.Fatalf("Create on the own login: %+v, %v", own, err)
	}
	if row, err := h.store.Get(fell.ID); err != nil || row.Provider != "" || row.FallbackFrom != "proxy" {
		t.Fatalf("the row is on %q marked %q, %v", row.Provider, row.FallbackFrom, err)
	}

	restore()
	for _, id := range []string{fell.ID, own.ID} {
		if _, err := h.sessions.Kill(h.caller.ID, id, extension.KillByCLI); err != nil {
			t.Fatalf("Kill %s: %v", id, err)
		}
		if revived, err := h.sessions.Revive(h.caller.ID, id); err != nil || !revived.Running {
			t.Fatalf("Revive %s: %+v, %v", id, revived, err)
		}
	}
	if row, err := h.store.Get(fell.ID); err != nil || row.Provider != "proxy" || row.Model != "gpt-5.5" || row.FallbackFrom != "" {
		t.Fatalf("back: the row is on %q with model %q marked %q, %v", row.Provider, row.Model, row.FallbackFrom, err)
	}
	if row, err := h.store.Get(own.ID); err != nil || row.Provider != "" || row.FallbackFrom != "" {
		t.Fatalf("the own-login session moved onto %q marked %q, %v", row.Provider, row.FallbackFrom, err)
	}
}

func TestCreateRefusesWhatAProviderCannotDo(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	for label, opts := range map[string]CreateSessionOptions{
		"wrong wire":   {Name: "x", Tool: "coder", Provider: "claude-only"},
		"unknown":      {Name: "x", Tool: "coder", Provider: "nobody"},
		"with account": {Name: "x", Tool: "coder", Provider: "proxy", Account: "alice1"},
		"no wiring":    {Name: "x", Tool: "echoer", Provider: "proxy"},
	} {
		if _, err := h.sessions.Create(h.caller.ID, opts); err == nil {
			t.Errorf("%s: launched", label)
		}
	}
}

func TestListProviders(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(providerConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := ListProviders(dir, "routed")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Providers) != 2 || len(list.Tools) != 1 {
		t.Fatalf("list = %+v", list)
	}
	routed := list.Tools[0]
	if routed.Default != "proxy" || len(routed.Compatible) != 1 || routed.Compatible[0] != "proxy" {
		t.Fatalf("routed = %+v", routed)
	}
	text := FormatProviders(list)
	for _, want := range []string{"proxy (responses wire, https://proxy.example): the team's proxy", "routed: can run on proxy; default proxy"} {
		if !strings.Contains(text, want) {
			t.Errorf("listing lacks %q:\n%s", want, text)
		}
	}
	echoer, err := ListProviders(dir, "echoer")
	if err != nil || len(echoer.Tools) != 1 || echoer.Tools[0].Problem == "" {
		t.Fatalf("a tool nothing wires says why: %+v, %v", echoer, err)
	}
	if _, err := ListProviders(dir, "nope"); err == nil {
		t.Error("an unknown tool was listed")
	}
	empty := t.TempDir()
	none, err := ListProviders(empty, "")
	if err != nil || !strings.Contains(FormatProviders(none), "no providers are configured") {
		t.Fatalf("no providers: %+v, %v", none, err)
	}
}

type droppingKeeper struct{}

func (droppingKeeper) KeepProvider(context.Context, extension.ProviderRequest, string) bool {
	return false
}

// A session whose provider no longer keeps it (the build's routing off, its
// key unreadable) revives on the account path rather than failing, and its
// row says where it now runs.
func TestReviveMovesASessionItsProviderNoLongerKeepsOffIt(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "on-proxy", Tool: "coder", Provider: "proxy"})
	if err != nil || created.Provider != "proxy" {
		t.Fatalf("Create: %+v, %v", created, err)
	}
	if _, err := h.sessions.Kill(h.caller.ID, created.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	t.Cleanup(providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{droppingKeeper{}} }))
	revived, err := h.sessions.Revive(h.caller.ID, created.ID)
	if err != nil || !revived.Running {
		t.Fatalf("Revive: %+v, %v", revived, err)
	}
	row, err := h.store.Get(created.ID)
	if err != nil || row.Provider != "" || row.Model != "gpt-5.5" {
		t.Fatalf("the revived row is on %q with model %q, %v", row.Provider, row.Model, err)
	}

	// A model only the provider serves does not follow the session onto its
	// own login: claude would relaunch on an Anthropic account asking for
	// glm-5. It gets the CLI's default.
	glm, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "on-glm", Tool: "claude", Provider: "glm-claude", Model: "glm-5"})
	if err != nil || glm.Provider != "glm-claude" {
		t.Fatalf("Create on glm: %+v, %v", glm, err)
	}
	if _, err := h.sessions.Kill(h.caller.ID, glm.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if revived, err := h.sessions.Revive(h.caller.ID, glm.ID); err != nil || !revived.Running {
		t.Fatalf("Revive on glm: %+v, %v", revived, err)
	}
	if row, err := h.store.Get(glm.ID); err != nil || row.Provider != "" || row.Model != "" {
		t.Fatalf("the revived glm row is on %q with model %q, %v", row.Provider, row.Model, err)
	}
}

// A session that fell off its provider while the provider was down goes
// back on it at the first relaunch after the provider keeps it again, and
// stays on its own login on every relaunch before that. A session the
// operator launched on its own login (provider none) is never moved.
func TestReviveRestoresASessionThatFellOffItsProvider(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "on-proxy", Tool: "coder", Provider: "proxy"})
	if err != nil || created.Provider != "proxy" {
		t.Fatalf("Create: %+v, %v", created, err)
	}
	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "coder", Provider: providers.None})
	if err != nil || own.Provider != "" {
		t.Fatalf("Create on the own login: %+v, %v", own, err)
	}
	cycle := func(id string) {
		t.Helper()
		if _, err := h.sessions.Kill(h.caller.ID, id, extension.KillByCLI); err != nil {
			t.Fatalf("Kill %s: %v", id, err)
		}
		if revived, err := h.sessions.Revive(h.caller.ID, id); err != nil || !revived.Running {
			t.Fatalf("Revive %s: %+v, %v", id, revived, err)
		}
	}

	down := providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{droppingKeeper{}} })
	cycle(created.ID)
	if row, err := h.store.Get(created.ID); err != nil || row.Provider != "" || row.FallbackFrom != "proxy" {
		t.Fatalf("down: the row is on %q marked %q, %v", row.Provider, row.FallbackFrom, err)
	}
	cycle(created.ID)
	if row, err := h.store.Get(created.ID); err != nil || row.Provider != "" || row.FallbackFrom != "proxy" {
		t.Fatalf("still down: the row is on %q marked %q, %v", row.Provider, row.FallbackFrom, err)
	}
	down()

	cycle(created.ID)
	cycle(own.ID)
	if row, err := h.store.Get(created.ID); err != nil || row.Provider != "proxy" || row.Model != "gpt-5.5" || row.FallbackFrom != "" {
		t.Fatalf("back: the row is on %q with model %q marked %q, %v", row.Provider, row.Model, row.FallbackFrom, err)
	}
	if row, err := h.store.Get(own.ID); err != nil || row.Provider != "" {
		t.Fatalf("the own-login session moved onto %q, %v", row.Provider, err)
	}
}

// Switching the account of a session on a provider takes it off the
// provider, live or dead: it runs on one or the other, and the switch is
// the operator choosing the account. Left on both, every relaunch would be
// refused.
func TestSwitchingAccountTakesASessionOffItsProvider(t *testing.T) {
	h := newSessionHarnessWithConfig(t, glmConfig)
	live, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "live-proxy", Tool: "claude", Provider: "claude-only"})
	if err != nil || live.Provider != "claude-only" {
		t.Fatalf("Create: %+v, %v", live, err)
	}
	switched, err := h.sessions.SwitchAccount(h.caller.ID, live.ID, "alice1")
	if err != nil || !switched.Running {
		t.Fatalf("SwitchAccount live: %+v, %v", switched, err)
	}
	if row, _ := h.store.Get(live.ID); row.Provider != "" || row.Account != "ALICE1" {
		t.Errorf("live row on provider %q, account %q", row.Provider, row.Account)
	}

	dead, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "dead-proxy", Tool: "claude", Provider: "claude-only"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := h.sessions.Kill(h.caller.ID, dead.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if _, err := h.sessions.SwitchAccount(h.caller.ID, dead.ID, "alice1"); err != nil {
		t.Fatalf("SwitchAccount dead: %v", err)
	}
	if row, _ := h.store.Get(dead.ID); row.Provider != "" || row.Account != "ALICE1" {
		t.Errorf("dead row on provider %q, account %q", row.Provider, row.Account)
	}
	if revived, err := h.sessions.Revive(h.caller.ID, dead.ID); err != nil || !revived.Running {
		t.Fatalf("Revive after the switch: %+v, %v", revived, err)
	}

	// Back to the own login is account "", which a session on a provider
	// also has: the switch still takes it off the provider, live or dead,
	// rather than answering as if it were already there.
	for _, kill := range []bool{false, true} {
		own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own-proxy", Tool: "claude", Provider: "claude-only"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if kill {
			if _, err := h.sessions.Kill(h.caller.ID, own.ID, extension.KillByCLI); err != nil {
				t.Fatalf("Kill: %v", err)
			}
		}
		// The answer is the row after the switch, so the caller sees the
		// session left its provider rather than concluding it failed.
		got, err := h.sessions.SwitchAccount(h.caller.ID, own.ID, "")
		if err != nil {
			t.Fatalf("SwitchAccount to the own login (dead %v): %v", kill, err)
		}
		if got.Provider != "" || got.Account != "" {
			t.Errorf("switch_account to the own login (dead %v) answered provider %q, account %q", kill, got.Provider, got.Account)
		}
		if row, _ := h.store.Get(own.ID); row.Provider != "" || row.Account != "" {
			t.Errorf("switched to the own login (dead %v), the row is on provider %q, account %q", kill, row.Provider, row.Account)
		}
	}

	glm, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "glm-proxy", Tool: "claude", Provider: "glm-claude", Model: "glm-5"})
	if err != nil {
		t.Fatalf("Create on glm: %v", err)
	}
	if _, err := h.sessions.SwitchAccount(h.caller.ID, glm.ID, "alice1"); err != nil {
		t.Fatalf("SwitchAccount glm: %v", err)
	}
	if row, _ := h.store.Get(glm.ID); row.Provider != "" || row.Model != "" {
		t.Errorf("a glm-5 session switched to an account kept provider %q, model %q", row.Provider, row.Model)
	}
}

// A session whose row names an account its CLI no longer takes (the config
// dropped the CLI's account settings) revives where a new launch would go:
// on the default provider when one takes it, else on the own login, and
// the stale account leaves the row either way. Left there, it would sit on
// the row while every relaunch ran on the own login.
func TestReviveMovesAStaleAccountToWhereANewLaunchGoes(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	revive := func(chooser string) string {
		t.Helper()
		created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "stale-" + chooser, Tool: "coder", Provider: providers.None})
		if err != nil || created.Provider != "" {
			t.Fatalf("Create: %+v, %v", created, err)
		}
		if err := h.store.SetAccount(created.ID, "POOL1"); err != nil {
			t.Fatal(err)
		}
		before, err := h.store.Get(created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.sessions.Kill(h.caller.ID, created.ID, extension.KillByCLI); err != nil {
			t.Fatalf("Kill: %v", err)
		}
		t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser(chooser), nil }))
		revived, err := h.sessions.Revive(h.caller.ID, created.ID)
		if err != nil || !revived.Running {
			t.Fatalf("Revive: %+v, %v", revived, err)
		}
		row, err := h.store.Get(created.ID)
		if err != nil || row.Account != "" {
			t.Fatalf("the revived row kept account %q, %v", row.Account, err)
		}
		if row.AgentSessionID != before.AgentSessionID {
			t.Errorf("the revive changed the conversation from %q to %q", before.AgentSessionID, row.AgentSessionID)
		}
		if revived.Provider != row.Provider || revived.Account != "" {
			t.Errorf("revive reported provider %q account %q; the row says %q and no account", revived.Provider, revived.Account, row.Provider)
		}
		return row.Provider
	}
	if got := revive("proxy"); got != "proxy" {
		t.Errorf("with a default provider the stale session revived on provider %q, want proxy", got)
	}
	if got := revive(""); got != "" {
		t.Errorf("with no default provider the stale session revived on provider %q, want the own login", got)
	}
}

// A CLI that still takes accounts keeps the account its row names, an
// operator's explicit pin included, through a revive, even with a default
// provider that would take a new launch: only an account the CLI can no
// longer use gives way.
func TestReviveKeepsAnAccountItsCLIStillTakes(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	created, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "pinned", Tool: "claude", Account: "ALICE1"})
	if err != nil || created.Account != "ALICE1" || created.Provider != "" {
		t.Fatalf("Create: %+v, %v", created, err)
	}
	if _, err := h.sessions.Kill(h.caller.ID, created.ID, extension.KillByCLI); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("claude-only"), nil }))
	revived, err := h.sessions.Revive(h.caller.ID, created.ID)
	if err != nil || !revived.Running {
		t.Fatalf("Revive: %+v, %v", revived, err)
	}
	row, err := h.store.Get(created.ID)
	if err != nil || row.Account != "ALICE1" || row.Provider != "" || revived.Account != "ALICE1" {
		t.Fatalf("the pinned session revived on provider %q account %q (reported %q), %v", row.Provider, row.Account, revived.Account, err)
	}
}

// A replacement that keeps its tool and names no model is the same session
// carried on, so it keeps the provider the old one ran on instead of being
// resolved afresh against the default, which could land it on the CLI's own
// login; one that ran on the own login stays there even when a default now
// exists. A replacement given a model the default does not serve is refused,
// and the old session goes on running.
func TestBoardReplaceKeepsTheOldSessionsProvider(t *testing.T) {
	h := newSessionHarnessWithConfig(t, goConfig)
	onProxy, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "on-proxy", Tool: "coder", Provider: "proxy"})
	if err != nil || onProxy.Provider != "proxy" {
		t.Fatalf("Create on proxy: %+v, %v", onProxy, err)
	}
	fresh, err := h.sessions.BoardReplace(onProxy.ID, "ext1/", BoardLaunchOptions{}, false)
	if err != nil {
		t.Fatalf("BoardReplace: %v", err)
	}
	if row, err := h.store.Get(fresh.ID); err != nil || row.Provider != "proxy" || row.Model != "gpt-5.5" {
		t.Fatalf("the replacement runs on %q with model %q, %v; want the old session's proxy and model", row.Provider, row.Model, err)
	}

	// A provider its keeper releases (its endpoint down) is not carried:
	// the replacement takes the default, here coder's own login, as a
	// relaunch would.
	released, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "released", Tool: "coder", Provider: "proxy"})
	if err != nil || released.Provider != "proxy" {
		t.Fatalf("Create released: %+v, %v", released, err)
	}
	restore := providers.UseKeepers(func() []extension.ProviderKeeper { return []extension.ProviderKeeper{droppingKeeper{}} })
	fresh, err = h.sessions.BoardReplace(released.ID, "ext1/", BoardLaunchOptions{}, false)
	restore()
	if err != nil {
		t.Fatalf("BoardReplace released: %v", err)
	}
	if row, err := h.store.Get(fresh.ID); err != nil || row.Provider != "" {
		t.Fatalf("a replacement whose provider was released runs on %q, %v; want the default, the own login", row.Provider, err)
	}

	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "coder"})
	if err != nil || own.Provider != "" {
		t.Fatalf("Create on the own login: %+v, %v", own, err)
	}
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("proxy"), nil }))
	fresh, err = h.sessions.BoardReplace(own.ID, "ext1/", BoardLaunchOptions{}, false)
	if err != nil {
		t.Fatalf("BoardReplace own: %v", err)
	}
	if row, err := h.store.Get(fresh.ID); err != nil || row.Provider != "" {
		t.Fatalf("an own-login session's replacement moved to %q, %v", row.Provider, err)
	}

	routed, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "routed", Tool: "oc"})
	if err != nil || routed.Provider != "go-proxy" {
		t.Fatalf("Create routed: %+v, %v", routed, err)
	}
	if _, err := h.sessions.BoardReplace(routed.ID, "ext1/", BoardLaunchOptions{Model: "gpt-9"}, false); err == nil || !strings.Contains(err.Error(), "does not serve model gpt-9") {
		t.Fatalf("a replacement on a model the default does not serve: %v, want it refused", err)
	}
	if !h.driver.Exists(routed.ID) {
		t.Fatal("a refused replacement ended the old session")
	}
}

// A child that names no provider, model or account runs where its caller
// runs: the caller's provider and bare model, or the caller's own login.
// Naming any of them, or another CLI, leaves the default to decide.
func TestCreateInheritsTheCallersProviderAndModel(t *testing.T) {
	t.Cleanup(providers.UseChooser(func() (extension.DefaultProviderChooser, error) { return namedChooser("proxy"), nil }))
	h := newSessionHarnessWithConfig(t, providerConfig)
	parent, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "parent", Tool: "coder", Provider: "proxy", Model: "gpt-5.5-mini"})
	if err != nil {
		t.Fatalf("Create parent: %v", err)
	}
	child, err := h.sessions.Create(parent.ID, CreateSessionOptions{Name: "child"})
	if err != nil {
		t.Fatalf("Create child: %v", err)
	}
	if row, err := h.store.Get(child.ID); err != nil || row.Provider != "proxy" || row.Model != "gpt-5.5-mini" {
		t.Fatalf("child on %q with model %q, %v; want the parent's proxy and gpt-5.5-mini", row.Provider, row.Model, err)
	}
	named, err := h.sessions.Create(parent.ID, CreateSessionOptions{Name: "named", Model: "gpt-5.5"})
	if err != nil || named.Provider != "proxy" || named.Model != "gpt-5.5" {
		t.Fatalf("a child naming its model = %+v, %v", named, err)
	}

	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "coder", Provider: providers.None, Model: "gpt-local"})
	if err != nil {
		t.Fatalf("Create own-login parent: %v", err)
	}
	ownChild, err := h.sessions.Create(own.ID, CreateSessionOptions{Name: "own-child"})
	if err != nil || ownChild.Provider != "" || ownChild.Model != "gpt-local" {
		t.Fatalf("child of an own-login parent = %+v, %v; want the own login on gpt-local", ownChild, err)
	}
	// Another CLI takes the default: the parent's model names a coder model.
	other, err := h.sessions.Create(parent.ID, CreateSessionOptions{Name: "other", Tool: "routed"})
	if err != nil || other.Provider != "proxy" || other.Model != "gpt-5.5" {
		t.Fatalf("a child on another CLI = %+v, %v; want its own default", other, err)
	}
}

// A spawn placed on a worker carries the provider and model it would
// inherit here, so the worker can start it on the same ones; the own login
// is this machine's, so it is not carried.
func TestPlanRemoteSpawnCarriesTheInheritedProvider(t *testing.T) {
	h := newSessionHarnessWithConfig(t, providerConfig)
	parent, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "parent", Tool: "coder", Provider: "proxy", Model: "gpt-5.5-mini"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := h.sessions.Create(h.caller.ID, CreateSessionOptions{Name: "own", Tool: "coder", Provider: providers.None, Model: "gpt-local"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, caller            string
		opts                    CreateSessionOptions
		wantProvider, wantModel string
	}{
		{"inherits", parent.ID, CreateSessionOptions{}, "proxy", "gpt-5.5-mini"},
		{"names a model", parent.ID, CreateSessionOptions{Model: "gpt-5.5"}, "", ""},
		{"names a provider", parent.ID, CreateSessionOptions{Provider: "proxy"}, "", ""},
		{"another CLI", parent.ID, CreateSessionOptions{Tool: "routed"}, "", ""},
		{"own login", own.ID, CreateSessionOptions{}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := h.sessions.PlanRemoteSpawn(tc.caller, tc.opts)
			if err != nil || plan.Provider != tc.wantProvider || plan.Model != tc.wantModel {
				t.Fatalf("plan = %+v, %v; want provider %q model %q", plan, err, tc.wantProvider, tc.wantModel)
			}
		})
	}
}
