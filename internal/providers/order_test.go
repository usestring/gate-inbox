package providers

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
)

// fakeOrderer answers with order, after delay, counting its asks and
// keeping the last request.
type fakeOrderer struct {
	order []string
	err   error
	delay time.Duration
	asks  atomic.Int32
	last  extension.ModelOrderRequest
}

func (f *fakeOrderer) ModelOrder(_ context.Context, req extension.ModelOrderRequest) ([]string, error) {
	f.asks.Add(1)
	f.last = req
	time.Sleep(f.delay)
	return f.order, f.err
}

func useOrderers(t *testing.T, orderers ...extension.ModelOrderer) {
	t.Helper()
	t.Cleanup(UseOrderers(func() []extension.ModelOrderer { return orderers }))
}

func orderConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Providers["my-proxy"] = config.Provider{Wire: "anthropic", BaseURL: "https://models.example.com",
		Models: []string{"claude-opus-5-5", "claude-sonnet-5-5", "glm-5"}}
	return cfg
}

// The order keeps the orderer's sequence, drops a model the provider does
// not list and one it repeats, and is asked with the provider's name, models
// and CLI.
func TestFetchOrderKeepsTheOrderOfListedModels(t *testing.T) {
	f := &fakeOrderer{order: []string{"glm-5", "not-listed", " claude-sonnet-5-5 ", "glm-5"}}
	useOrderers(t, f)
	cfg := orderConfig(t)
	got, err := FetchOrder(context.Background(), cfg, "my-proxy", "claude", HarnessClaude)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "glm-5,claude-sonnet-5-5" {
		t.Fatalf("order = %v", got)
	}
	if f.last.Provider != "my-proxy" || f.last.Harness != HarnessClaude || f.last.ToolName != "claude" || len(f.last.Models) != 3 {
		t.Errorf("asked %+v", f.last)
	}
	if cached, ok := CachedOrder("my-proxy", HarnessClaude); !ok || strings.Join(cached, ",") != "glm-5,claude-sonnet-5-5" {
		t.Errorf("cached %v %v", cached, ok)
	}
}

// A slow, failing or empty orderer is no order, cached so the card's next
// move does not ask again, and an ask never runs past its budget. A build
// with no orderer never asks at all.
func TestAnOrderThatCannotBeHadIsEmptyAndCached(t *testing.T) {
	defer func(d time.Duration) { orderTimeout = d }(orderTimeout)
	orderTimeout = 100 * time.Millisecond
	cfg := orderConfig(t)
	slow := &fakeOrderer{order: []string{"glm-5"}, delay: time.Second}
	useOrderers(t, slow)
	started := time.Now()
	if got, err := FetchOrder(context.Background(), cfg, "my-proxy", "claude", HarnessClaude); err == nil || len(got) != 0 {
		t.Fatalf("a slow orderer gave %v, %v", got, err)
	}
	if took := time.Since(started); took > 500*time.Millisecond {
		t.Fatalf("the ask waited %s on a slow orderer", took)
	}
	if cached, ok := CachedOrder("my-proxy", HarnessClaude); !ok || len(cached) != 0 {
		t.Fatalf("the failure was not cached: %v %v", cached, ok)
	}
	for label, f := range map[string]*fakeOrderer{"failing": {err: errors.New("down")}, "empty": {}} {
		useOrderers(t, f)
		if got, _ := FetchOrder(context.Background(), cfg, "my-proxy", "claude", HarnessClaude); len(got) != 0 {
			t.Errorf("%s: order %v", label, got)
		}
	}
	// A second orderer answers where the first has nothing.
	useOrderers(t, &fakeOrderer{}, &fakeOrderer{order: []string{"claude-sonnet-5-5"}})
	if got, _ := FetchOrder(context.Background(), cfg, "my-proxy", "claude", HarnessClaude); strings.Join(got, ",") != "claude-sonnet-5-5" {
		t.Errorf("second orderer: %v", got)
	}
	useOrderers(t)
	if OrdersModels() {
		t.Error("a build with no orderer orders models")
	}
}

// The form's default is the tool block's alone: no order or fallback
// picks a model, an effort the CLI lacks is dropped, and a model the
// target does not serve is dropped so it can never stop a launch.
func TestDefaultForIsTheToolBlocksOwn(t *testing.T) {
	cfg := orderConfig(t)
	claude := cfg.Tools["claude"]
	cfg.Providers["open-proxy"] = config.Provider{Wire: "anthropic", BaseURL: "https://open.example.com"}
	cases := []struct {
		label    string
		toolName string
		tool     config.Tool
		target   string
		want     Default
	}{
		{"nothing configured", "claude", claude, "my-proxy", Default{}},
		{"nothing configured, own login", "claude", claude, "", Default{}},
		{"a listed model and a level", "claude", withDefaults(claude, "glm-5", "high"), "my-proxy", Default{"glm-5", "high"}},
		{"an unlisted model is dropped", "claude", withDefaults(claude, "unlisted-model", "high"), "my-proxy", Default{"", "high"}},
		{"a provider listing none takes it", "claude", withDefaults(claude, "unlisted-model", ""), "open-proxy", Default{"unlisted-model", ""}},
		{"the own login keeps an alias", "claude", withDefaults(claude, "opus", "max"), "", Default{"opus", "max"}},
		{"an effort codex lacks is dropped", "codex", withDefaults(cfg.Tools["codex"], "", "max"), "", Default{}},
		{"opencode takes no effort", "opencode", withDefaults(cfg.Tools["opencode"], "glm-5", "high"), "my-proxy", Default{"glm-5", ""}},
		{"pi's level", "pi", withDefaults(cfg.Tools["pi"], "", "minimal"), "my-proxy", Default{"", "minimal"}},
		{"agy's level on its own login", "antigravity", withDefaults(cfg.Tools["antigravity"], "gemini-4-neon-high", "xhigh"), "", Default{"gemini-4-neon-high", "xhigh"}},
		{"an effort agy lacks is dropped", "antigravity", withDefaults(cfg.Tools["antigravity"], "", "minimal"), "", Default{}},
	}
	for _, tc := range cases {
		if got := DefaultFor(cfg, tc.toolName, tc.tool, tc.target); got != tc.want {
			t.Errorf("%s: DefaultFor = %+v, want %+v", tc.label, got, tc.want)
		}
	}
	// Whatever the default, the launch it makes goes through.
	for _, target := range []string{"", "my-proxy"} {
		d := DefaultFor(cfg, "claude", withDefaults(claude, "unlisted-model", ""), target)
		if _, _, _, err := ForLaunch(cfg, "claude", claude, target, d.Model, "", extension.ProviderRequest{}, nil); err != nil {
			t.Errorf("a default launch on %q: %v", target, err)
		}
	}
}

func TestWithEffortSpellsEachCLIsLevel(t *testing.T) {
	cases := map[string]string{
		HarnessClaude:   "claude --effort 'medium'",
		HarnessCodex:    `codex -c 'model_reasoning_effort="medium"'`,
		HarnessPi:       "pi --thinking 'medium'",
		HarnessOmp:      "omp --thinking 'medium'",
		HarnessOpencode: "opencode",
		CLIAntigravity:  "agy --effort 'medium'",
	}
	for harness, want := range cases {
		command := strings.SplitN(want, " ", 2)[0]
		if got := WithEffort(harness, command, "medium"); got != want {
			t.Errorf("%s: %q, want %q", harness, got, want)
		}
	}
	if got := WithEffort(HarnessCodex, "codex", "max"); got != "codex" {
		t.Errorf("a level codex lacks: %q", got)
	}
}

// agy has no harness, so its levels are keyed by the CLI its command runs,
// whatever its block is named.
func TestEffortCLIKeysAgyByItsBinary(t *testing.T) {
	cfg := orderConfig(t)
	for name, want := range map[string]string{
		"claude":      HarnessClaude,
		"opencode":    HarnessOpencode,
		"antigravity": CLIAntigravity,
		"terminal":    "",
	} {
		if got := EffortCLI(name, cfg.Tools[name]); got != want {
			t.Errorf("EffortCLI(%s) = %q, want %q", name, got, want)
		}
	}
	if got := EffortCLI("my-agy", config.Tool{Command: "/home/me/.local/bin/agy --sandbox"}); got != CLIAntigravity {
		t.Errorf("a second block running agy: %q", got)
	}
}

func withDefaults(tool config.Tool, model, effort string) config.Tool {
	tool.DefaultModel, tool.DefaultEffort = model, effort
	return tool
}
