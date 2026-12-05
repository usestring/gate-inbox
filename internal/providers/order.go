package providers

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/tmux"
)

// orderTimeout bounds one ask of the build's orderers. The form asks in the
// background and never waits on it; an answer that misses it is no order.
var orderTimeout = time.Second

// orderTTL is how long an order, or the lack of one, is reused for a
// provider and CLI, so moving the card's target back and forth does not ask
// again on every keystroke.
var orderTTL = time.Minute

type orderKey struct{ provider, harness string }

type cachedOrder struct {
	models []string
	at     time.Time
}

var (
	ordersMu sync.Mutex
	orders   = map[orderKey]cachedOrder{}

	resolveOrderers = func() []extension.ModelOrderer { return nil }
)

// UseOrderers sets how this process finds the build's ModelOrderers. It
// returns a func restoring the previous one, for tests.
func UseOrderers(resolve func() []extension.ModelOrderer) (restore func()) {
	ordersMu.Lock()
	defer ordersMu.Unlock()
	previous := resolveOrderers
	resolveOrderers = resolve
	clear(orders)
	return func() {
		ordersMu.Lock()
		defer ordersMu.Unlock()
		resolveOrderers = previous
		clear(orders)
	}
}

func orderers() []extension.ModelOrderer {
	ordersMu.Lock()
	resolve := resolveOrderers
	ordersMu.Unlock()
	return resolve()
}

// OrdersModels reports whether the build has an extension that may order a
// provider's models; without one the form never asks.
func OrdersModels() bool { return len(orderers()) > 0 }

// CachedOrder is the order last found for name on harness while it is
// fresh, and false when there is none to use without asking.
func CachedOrder(name, harness string) ([]string, bool) {
	ordersMu.Lock()
	defer ordersMu.Unlock()
	cached, ok := orders[orderKey{name, harness}]
	if !ok || time.Since(cached.at) > orderTTL {
		return nil, false
	}
	return cached.models, true
}

// FetchOrder asks the build's orderers for provider name's models on
// toolName, within orderTimeout each, and caches the answer: the first
// orderer's non-empty answer, kept to models the provider lists, in its
// order, each once. No orderer, an error, a timeout or an empty answer is
// cached as no order, which keeps the provider's own; the last error is
// returned for logging.
func FetchOrder(ctx context.Context, cfg config.Config, name, toolName, harness string) ([]string, error) {
	p := cfg.Providers[name]
	req := extension.ModelOrderRequest{Provider: name, Models: slices.Clone(p.Models), ToolName: toolName, Harness: harness}
	var models []string
	var lastErr error
	for _, o := range orderers() {
		got, err := askOrder(ctx, o, req)
		if err != nil {
			lastErr = err
			continue
		}
		if models = keepListed(got, p.Models); len(models) > 0 {
			break
		}
	}
	ordersMu.Lock()
	orders[orderKey{name, harness}] = cachedOrder{models: models, at: time.Now()}
	ordersMu.Unlock()
	return models, lastErr
}

// askOrder runs one orderer where orderTimeout can walk away from it: an
// extension that ignores its context does not hold the form's goroutine.
func askOrder(ctx context.Context, o extension.ModelOrderer, req extension.ModelOrderRequest) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, orderTimeout)
	defer cancel()
	type answer struct {
		models []string
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		models, err := o.ModelOrder(ctx, req)
		done <- answer{models, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case got := <-done:
		return got.models, got.err
	}
}

// keepListed is order cut to the models listed, each once; a provider that
// lists none takes any.
func keepListed(order, listed []string) []string {
	var kept []string
	for _, model := range order {
		model = strings.TrimSpace(model)
		if model == "" || (len(listed) > 0 && !slices.Contains(listed, model)) || slices.Contains(kept, model) {
			continue
		}
		kept = append(kept, model)
	}
	return kept
}

// ForgetOrders empties the cache, for tests.
func ForgetOrders() {
	ordersMu.Lock()
	clear(orders)
	ordersMu.Unlock()
}

// CLIAntigravity is the effort key of Google's Antigravity CLI (agy). It is
// not a harness: agy runs on its own Google login and nothing points it at a
// provider, but it does take a reasoning level.
const CLIAntigravity = "antigravity"

// effortLevels are the reasoning levels each CLI takes, in the order the
// form steps through them; a CLI not here takes none the board can set.
// opencode is missing on purpose: its effort is a per-model variant
// ("provider/model#high"), named by each model's own config, not a level.
var effortLevels = map[string][]string{
	HarnessClaude:  {"low", "medium", "high", "xhigh", "max"},
	HarnessCodex:   {"minimal", "low", "medium", "high", "xhigh"},
	HarnessPi:      {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	HarnessOmp:     {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	CLIAntigravity: {"low", "medium", "high", "xhigh", "max"},
}

// EffortCLI is the key a tool's effort levels sit under: its harness, or,
// for a CLI no provider wires, the CLI its command runs. Keying agy by its
// binary rather than its block name gives a second block running agy the
// same levels, as history search does.
func EffortCLI(toolName string, tool config.Tool) string {
	harness, err := Harness(toolName, tool)
	if err != nil {
		return ""
	}
	if harness != "" {
		return harness
	}
	if fields := strings.Fields(tool.Command); len(fields) > 0 && filepath.Base(fields[0]) == "agy" {
		return CLIAntigravity
	}
	return ""
}

// EffortLevels are the reasoning levels the CLI keyed cli (see EffortCLI)
// takes, nil when the board cannot set one on it.
func EffortLevels(cli string) []string { return effortLevels[cli] }

// WithEffort puts a reasoning level on a CLI's command line, cli being its
// EffortCLI key. A level the CLI does not take, or none, leaves the command
// as it was, so an effort can never stop a launch.
func WithEffort(cli, command, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" || !slices.Contains(EffortLevels(cli), effort) {
		return command
	}
	switch cli {
	case HarnessClaude, CLIAntigravity:
		return command + " --effort " + tmux.ShellQuote(effort)
	case HarnessCodex:
		return command + " -c " + tmux.ShellQuote(`model_reasoning_effort="`+effort+`"`)
	case HarnessPi, HarnessOmp:
		return command + " --thinking " + tmux.ShellQuote(effort)
	}
	return command
}

// Default is what the new-session form preselects for a CLI: the tool
// block's default_model and default_effort, as far as the session's target
// can take them. An empty Model or Effort leaves that to the CLI. An
// extension's order arranges the model row's choices (formModelOptions) but
// never picks one: the preselection is the operator's to set.
type Default struct {
	Model, Effort string
}

// DefaultFor is the form's default for toolName on target (a provider's
// name, or "" for the CLI's own login). A default_model the target does
// not serve is dropped, so it can never be what stops a launch: on a
// provider that lists models it must be one of them. On the own login it
// is the operator's word, aliases included, and kept as written. A
// default_effort the CLI has no level for is dropped.
func DefaultFor(cfg config.Config, toolName string, tool config.Tool, target string) Default {
	cli := EffortCLI(toolName, tool)
	var d Default
	if model := strings.TrimSpace(tool.DefaultModel); model != "" {
		models := cfg.Providers[target].Models
		if target == "" || len(models) == 0 || slices.Contains(models, model) {
			d.Model = model
		}
	}
	if effort := strings.TrimSpace(tool.DefaultEffort); slices.Contains(EffortLevels(cli), effort) {
		d.Effort = effort
	}
	return d
}
