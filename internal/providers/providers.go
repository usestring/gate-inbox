// Package providers points a session's agent CLI at a model endpoint -- a
// [providers.<name>] profile -- instead of the CLI's own login. It decides
// which provider a launch runs on (Choose), reads its key (Key), and wires
// the CLI to it (Wire): each CLI the core knows has wiring here, and a CLI an
// extension's ToolDriver adds is wired by that driver (extension.ProviderWirer).
//
// A launch with no provider is untouched: none of this runs, and the session
// launches exactly as it did before providers existed.
package providers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/config"
	"github.com/usestring/gate-inbox/internal/convo"
	"github.com/usestring/gate-inbox/internal/hooks"
	"github.com/usestring/gate-inbox/internal/mcpreg"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/tooldrivers"
)

// None, as a launch's or a tool block's provider, is the CLI's own login.
const None = "none"

// The CLIs the core wires itself, by the name Harness gives them.
const (
	HarnessClaude   = "claude"
	HarnessCodex    = "codex"
	HarnessOpencode = "opencode"
	HarnessPi       = "pi"
	HarnessOmp      = "omp"
)

// builtinWires is what each core-wired CLI speaks. Claude Code speaks only
// the Messages API and codex only Responses (its chat wire is deprecated);
// opencode, pi and omp speak all three.
var builtinWires = map[string][]string{
	HarnessClaude:   {extension.WireAnthropic},
	HarnessCodex:    {extension.WireResponses},
	HarnessOpencode: {extension.WireAnthropic, extension.WireResponses, extension.WireChat},
	HarnessPi:       {extension.WireAnthropic, extension.WireResponses, extension.WireChat},
	HarnessOmp:      {extension.WireAnthropic, extension.WireResponses, extension.WireChat},
}

// namePattern is what a provider's name may be: it becomes a TOML key in
// codex's overrides and a provider id in opencode's and pi's configs.
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var (
	chooserMu      sync.Mutex
	resolveChooser = func() (extension.DefaultProviderChooser, error) { return nil, nil }
)

// UseChooser sets how this process finds the build's default-provider
// chooser. It returns a func restoring the previous one, for tests.
func UseChooser(resolve func() (extension.DefaultProviderChooser, error)) (restore func()) {
	chooserMu.Lock()
	defer chooserMu.Unlock()
	previous := resolveChooser
	resolveChooser = resolve
	return func() {
		chooserMu.Lock()
		defer chooserMu.Unlock()
		resolveChooser = previous
	}
}

func chooser() (extension.DefaultProviderChooser, error) {
	chooserMu.Lock()
	resolve := resolveChooser
	chooserMu.Unlock()
	return resolve()
}

// PreviewDefault is the provider the build's chooser previews for toolName
// (extension.DefaultProviderPreviewer), "" when it has none or previews
// nothing. It does no I/O, so a form may ask it as it draws.
func PreviewDefault(toolName string) string {
	c, err := chooser()
	if err != nil || c == nil {
		return ""
	}
	if p, ok := c.(extension.DefaultProviderPreviewer); ok {
		return strings.TrimSpace(p.DefaultProviderPreview(toolName))
	}
	return ""
}

// QuotaReporter is the build's chooser when it reports its routes' quota
// (extension.ProviderQuotaReporter), nil when it has none or does not.
func QuotaReporter() extension.ProviderQuotaReporter {
	c, err := chooser()
	if err != nil || c == nil {
		return nil
	}
	r, _ := c.(extension.ProviderQuotaReporter)
	return r
}

var resolveKeepers = func() []extension.ProviderKeeper { return nil }

// UseKeepers sets how this process finds the build's ProviderKeepers. It
// returns a func restoring the previous one, for tests.
func UseKeepers(resolve func() []extension.ProviderKeeper) (restore func()) {
	chooserMu.Lock()
	defer chooserMu.Unlock()
	previous := resolveKeepers
	resolveKeepers = resolve
	return func() {
		chooserMu.Lock()
		defer chooserMu.Unlock()
		resolveKeepers = previous
	}
}

// heldKey is name's key as a ProviderKeeper holds it in memory, so a key an
// extension has already read is handed to the session alone rather than
// through the board's environment, which every session inherits.
func heldKey(name string) (string, bool) {
	chooserMu.Lock()
	resolve := resolveKeepers
	chooserMu.Unlock()
	for _, k := range resolve() {
		source, ok := k.(extension.ProviderKeySource)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), keyTimeout)
		key, ok := source.ProviderKey(ctx, name)
		cancel()
		if key = strings.TrimSpace(key); ok && key != "" {
			return key, true
		}
	}
	return "", false
}

// Kept is the provider a relaunch of a session saved on saved runs on:
// saved, or "" when a ProviderKeeper takes it back, and the session then
// goes back on the account path.
func Kept(saved string, req extension.ProviderRequest) string {
	if saved == "" || saved == None {
		return saved
	}
	chooserMu.Lock()
	resolve := resolveKeepers
	chooserMu.Unlock()
	for _, k := range resolve() {
		ctx, cancel := context.WithTimeout(context.Background(), tooldrivers.Timeout)
		keep := k.KeepProvider(ctx, req, saved)
		cancel()
		if !keep {
			return ""
		}
	}
	return saved
}

// Harness is the wiring a tool's sessions take: one of the Harness constants
// for a CLI the core wires, the style of an extension's driver, or "" for a
// tool nothing can point at a provider (a terminal, a style of none, or a
// core style such as antigravity that registers the board's server but has
// no provider wiring).
func Harness(toolName string, tool config.Tool) (string, error) {
	if tool.StatusSource == hooks.StatusSourcePi {
		if store, _ := convo.PiStoreFor(toolName, tool.SessionStore); store.Tool == convo.OmpTool {
			return HarnessOmp, nil
		}
		return HarnessPi, nil
	}
	style, err := mcpreg.Resolve(toolName, tool.MCP)
	if err != nil {
		return "", err
	}
	if _, wired := builtinWires[style]; !wired && slices.Contains(tooldrivers.Builtin, style) {
		return "", nil
	}
	return style, nil
}

// Wires lists the wire formats harness speaks; nil for one that can be
// pointed at no provider.
func Wires(harness string) ([]string, error) {
	if wires, ok := builtinWires[harness]; ok {
		return wires, nil
	}
	if harness == "" {
		return nil, nil
	}
	wirer, err := driverWirer(harness)
	if err != nil || wirer == nil {
		return nil, err
	}
	return wirer.ProviderWires(), nil
}

func driverWirer(style string) (extension.ProviderWirer, error) {
	driver, ok, err := tooldrivers.Lookup(style)
	if err != nil || !ok {
		return nil, err
	}
	wirer, _ := driver.(extension.ProviderWirer)
	return wirer, nil
}

// Validate checks one profile on its own: a name the wiring can use, a wire
// format, and an endpoint.
func Validate(name string, p config.Provider) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("provider %q: a name must be lower case, start with a letter, and hold only letters, digits, '-' and '_'", name)
	}
	if name == None {
		return fmt.Errorf("provider %q: that name means no provider", name)
	}
	switch p.Wire {
	case extension.WireAnthropic, extension.WireResponses, extension.WireChat:
	default:
		return fmt.Errorf("provider %q: wire is %q; it must be anthropic, responses or chat", name, p.Wire)
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("provider %q: base_url %q is not an http(s) URL", name, p.BaseURL)
	}
	for key := range p.Headers {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, ":\r\n ") {
			return fmt.Errorf("provider %q: %q is not a header name", name, key)
		}
	}
	return nil
}

// Compatible refuses a provider the tool cannot be pointed at: an unknown
// name, a bad profile, a tool with no wiring, or a wire the tool does not
// speak. It is the one check every launch path and listing goes through.
func Compatible(cfg config.Config, name, toolName string, tool config.Tool) (config.Provider, error) {
	p, ok := cfg.Providers[name]
	if !ok {
		return config.Provider{}, fmt.Errorf("no provider is named %q; call list_providers for the configured ones", name)
	}
	if err := Validate(name, p); err != nil {
		return config.Provider{}, err
	}
	harness, err := Harness(toolName, tool)
	if err != nil {
		return config.Provider{}, err
	}
	wires, err := Wires(harness)
	if err != nil {
		return config.Provider{}, err
	}
	if len(wires) == 0 {
		return config.Provider{}, fmt.Errorf("%s cannot be pointed at a provider: nothing wires it, so it would run on its own login instead; leave provider empty", toolName)
	}
	if !slices.Contains(wires, p.Wire) {
		return config.Provider{}, fmt.Errorf("%s cannot run on provider %q: it speaks %s, and the provider speaks %s", toolName, name, strings.Join(wires, ", "), p.Wire)
	}
	if len(p.Models) == 0 && needsModels(harness) {
		return config.Provider{}, fmt.Errorf("%s cannot run on provider %q: it lists no models, and %s only reaches a provider through one of its models", toolName, name, toolName)
	}
	return p, nil
}

// Runnable lists, by name, the providers a launch of toolName may name: the
// ones Choose would take, which the tool can be pointed at and the build
// does not hold back. The launch still checks its model against the one it
// names.
func Runnable(cfg config.Config, toolName string, tool config.Tool) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		if unavailableErr(name, toolName, tool) != nil {
			continue
		}
		if _, err := Compatible(cfg, name, toolName, tool); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// needsModels is whether a harness can only select a provider through one
// of its models (opencode's, pi's and omp's "<provider>/<model>").
func needsModels(harness string) bool {
	return harness == HarnessOpencode || harness == HarnessPi || harness == HarnessOmp
}

// Choose is the provider a launch runs on, "" for the CLI's own login.
// requested is what the launch asked for: a name, None, or "" for the
// default, which is the tool block's provider and then the build's
// DefaultProviderChooser. Whatever the answer, it is checked against the tool
// before anything launches.
//
// fallbackFrom is set only when that chooser put the launch on the own login
// because the provider it would have named cannot take it now
// (extension.DefaultProviderFallback), and names a provider the tool can run
// on. An explicit provider, None, and a tool block's provider never set it.
func Choose(cfg config.Config, toolName string, tool config.Tool, requested string, req extension.ProviderRequest) (name, fallbackFrom string, err error) {
	name = strings.TrimSpace(requested)
	if name == "" {
		name = strings.TrimSpace(tool.Provider)
	}
	if name == "" {
		if name, fallbackFrom, err = askChooser(toolName, req); err != nil {
			return "", "", err
		}
		if name != "" {
			fallbackFrom = ""
		} else if fallbackFrom != "" {
			if _, err := Compatible(cfg, fallbackFrom, toolName, tool); err != nil {
				fallbackFrom = ""
			}
		}
	}
	if name == "" || name == None {
		return "", fallbackFrom, nil
	}
	if err := unavailableErr(name, toolName, tool); err != nil {
		return "", "", err
	}
	if _, err := Compatible(cfg, name, toolName, tool); err != nil {
		return "", "", err
	}
	return name, "", nil
}

// chooseTimeout bounds one default-provider question, which a launch
// waits on. The chooser's own answer normally arrives with its cached
// routes; a question that cannot answer in this long is refused to the
// launch (its caller decides fallback), not waited out at the driver
// timeout the relaunch keepers use.
const chooseTimeout = 10 * time.Second

// askChooser is the build's DefaultProviderChooser's answer for a launch of
// toolName, with the provider it fell back from when it says so.
func askChooser(toolName string, req extension.ProviderRequest) (name, fallbackFrom string, err error) {
	c, err := chooser()
	if err != nil || c == nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), chooseTimeout)
	defer cancel()
	req.ToolName = toolName
	if f, ok := c.(extension.DefaultProviderFallback); ok {
		name, fallbackFrom, err = f.DefaultProviderFallback(ctx, req)
	} else {
		name, err = c.DefaultProvider(ctx, req)
	}
	if err != nil {
		return "", "", fmt.Errorf("default provider: %w", err)
	}
	return strings.TrimSpace(name), strings.TrimSpace(fallbackFrom), nil
}

// Model is the model name a session on provider runs with, as the harness
// spells a provider's model: opencode, pi and omp take "<provider>/<model>",
// claude and codex the bare name. A launch that names no model gets the
// provider's first (ForLaunch keeps the CLI's own default ahead of this
// where its settings name one). An empty provider leaves model as it is.
func Model(harness, name string, p config.Provider, model string) string {
	model = strings.TrimSpace(model)
	if name == "" {
		return model
	}
	if model == "" && len(p.Models) > 0 {
		model = p.Models[0]
	}
	if openModels(harness, p) {
		model = strings.TrimPrefix(model, strings.TrimSpace(p.ModelPrefix))
	}
	if model == "" || !needsModels(harness) || strings.HasPrefix(model, name+"/") {
		return model
	}
	return name + "/" + model
}

// openModels is whether provider p takes any model on harness, not only the
// ones it lists: opencode on a profile with a model_prefix, which asks the
// endpoint for every model under that prefix and leaves refusing a name to
// the endpoint.
func openModels(harness string, p config.Provider) bool {
	return harness == HarnessOpencode && strings.TrimSpace(p.ModelPrefix) != ""
}

// prefixedFor is whether model is spelt with open provider p's model_prefix
// ("opencode-go/glm-5"), which makes it p's own model rather than a choice
// of the provider the prefix names.
func prefixedFor(harness string, p config.Provider, model string) bool {
	return openModels(harness, p) && strings.HasPrefix(strings.TrimSpace(model), strings.TrimSpace(p.ModelPrefix))
}

// OffModel is the model a session leaving provider name relaunches with on
// its own login: the bare name, or "" (the CLI's default) for a model the
// provider lists and the CLI's own login does not serve. A claude session on
// a proxy's glm-5 would otherwise relaunch on an Anthropic account with
// --model glm-5, and fail.
func OffModel(cfg config.Config, toolName string, tool config.Tool, name, model string) string {
	bare := strings.TrimPrefix(strings.TrimSpace(model), name+"/")
	harness, _ := Harness(toolName, tool)
	// On a profile open to any model, a bare name it does not list is still
	// its model, which the own login does not serve under that name.
	open := openModels(harness, cfg.Providers[name]) && !strings.Contains(bare, "/")
	if bare == "" || !open && !slices.Contains(cfg.Providers[name].Models, bare) {
		return bare
	}
	if ownLoginServes(harness, bare) {
		return bare
	}
	return ""
}

// BackOn is the model a session that fell off provider name (a
// ProviderKeeper took it back) relaunches with on going back on it: model as
// that provider spells it, or the provider's first for a model OffModel
// cleared. It fails when the provider can no longer take the session at all
// (dropped from the config, incompatible with the tool, not serving the
// model the session now runs), which no outage ending will change.
func BackOn(cfg config.Config, toolName string, tool config.Tool, name, model string) (string, error) {
	p, err := Compatible(cfg, name, toolName, tool)
	if err != nil {
		return "", err
	}
	harness, err := Harness(toolName, tool)
	if err != nil {
		return "", err
	}
	if !serves(cfg, harness, name, model) {
		return "", fmt.Errorf("provider %q does not serve model %q", name, strings.TrimSpace(model))
	}
	return Model(harness, name, p, model), nil
}

// KeepsModel is whether model, which a running session of toolName on
// provider name ("" for the CLI's own login) moved to, is one a later launch
// can name: a model the launch cannot start on would leave the session dead
// at its next restart or wake. On a provider that lists its models it must
// be one of them. Otherwise a claude session keeps a Claude model or alias,
// which its own login and a proxy's Claude aliases serve, and a codex session
// a model its own login serves or, on a provider, any model the provider's
// own list offered it. An opencode session keeps any model of a provider open
// to more than it lists; its own logins' models are the caller's to judge, as
// they name their login. Other CLIs keep none.
func KeepsModel(cfg config.Config, toolName string, tool config.Tool, name, model string) bool {
	model = strings.TrimSpace(model)
	harness, err := Harness(toolName, tool)
	if err != nil || model == "" {
		return false
	}
	if name != "" {
		p, ok := cfg.Providers[name]
		if !ok {
			return false
		}
		if len(p.Models) > 0 && !openModels(harness, p) {
			return slices.Contains(p.Models, strings.TrimPrefix(model, name+"/"))
		}
	}
	switch harness {
	case HarnessClaude:
		return isClaudeModel(model)
	case HarnessCodex:
		return name != "" || ownLoginServes(harness, model)
	case HarnessOpencode:
		return name != ""
	}
	return false
}

// reasoningModel is OpenAI's o-series names: o3, o4-mini.
var reasoningModel = regexp.MustCompile(`^o[0-9]`)

// ownLoginServes is whether harness's own login serves model, by the names
// its vendor gives its models. opencode spells a login's model
// "<provider>/<model>", so a bare provider model is never one of its own.
// pi and omp resolve a bare name only when exactly one signed-in provider
// lists it, and exit when none or several do; a Claude model is listed by
// several of their built-in providers, so no bare provider model is safe
// there either, and the CLI's own default always starts.
func ownLoginServes(harness, model string) bool {
	switch harness {
	case HarnessClaude:
		return strings.HasPrefix(model, "claude-")
	case HarnessCodex:
		return strings.HasPrefix(model, "gpt-") || strings.HasPrefix(model, "codex-") || reasoningModel.MatchString(model)
	}
	return false
}

// keyTimeout bounds a key_command: it runs while a launch waits on it.
const keyTimeout = 20 * time.Second

// runKeyCommand runs a key_command, replaced in tests.
var runKeyCommand = func(command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keyTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", command).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", err
	}
	return string(out), nil
}

// DryRunKey stands in for the key in a launch composed without side
// effects: a preview runs no key command.
const DryRunKey = "<provider key>"

// Key reads name's key: from a ProviderKeeper that holds it
// (extension.ProviderKeySource), else fresh from key_command when it is set,
// else from the board's own key_env. "" with no error is a provider that
// takes no key.
func Key(name string, p config.Provider, dryRun bool) (string, error) {
	if dryRun && strings.TrimSpace(p.KeyCommand) != "" {
		return DryRunKey, nil
	}
	if key, ok := heldKey(name); ok {
		return key, nil
	}
	switch {
	case strings.TrimSpace(p.KeyCommand) != "":
		if dryRun {
			return DryRunKey, nil
		}
		out, err := runKeyCommand(p.KeyCommand)
		if err != nil {
			return "", fmt.Errorf("provider %q: key_command: %w", name, err)
		}
		key := strings.TrimSpace(out)
		if key == "" {
			return "", fmt.Errorf("provider %q: key_command printed no key", name)
		}
		return key, nil
	case strings.TrimSpace(p.KeyEnv) != "":
		key := strings.TrimSpace(os.Getenv(p.KeyEnv))
		if key == "" {
			if dryRun {
				return DryRunKey, nil
			}
			return "", fmt.Errorf("provider %q: %s is not set in the board's environment", name, p.KeyEnv)
		}
		return key, nil
	}
	return "", nil
}

// Request is one launch to point at a provider.
type Request struct {
	Name     string
	Provider config.Provider
	ToolName string
	Tool     config.Tool
	// Command is the launch command so far, and Env the environment the
	// session gets so far. Wire adds to Env in place.
	Command   string
	Env       map[string]string
	SessionID string
	Model     string
	HooksDir  string
	DryRun    bool
}

// hostOwned are the variables the launch sets for its own use; no wiring
// sets them.
var hostOwned = []string{hooks.EnvSessionID, hooks.EnvExecutable, hooks.EnvExitFile, hooks.EnvStatusFile, config.HomeEnv}

// Wire points req's launch at its provider: it reads the key, sets the
// provider's name and key in the environment, and applies the harness's
// wiring. It returns the command to launch.
func Wire(req Request) (string, error) {
	harness, err := Harness(req.ToolName, req.Tool)
	if err != nil {
		return "", err
	}
	key, err := Key(req.Name, req.Provider, req.DryRun)
	if err != nil {
		return "", err
	}
	req.Env[extension.ProviderNameEnv] = req.Name
	req.Env[extension.ProviderKeyEnv] = key
	launch := extension.ProviderLaunch{
		Provider: extension.ProviderSpec{
			Name:        req.Name,
			Wire:        req.Provider.Wire,
			BaseURL:     strings.TrimRight(strings.TrimSpace(req.Provider.BaseURL), "/"),
			Models:      slices.Clone(req.Provider.Models),
			ModelPrefix: strings.TrimSpace(req.Provider.ModelPrefix),
			Headers:     maps.Clone(req.Provider.Headers),
			ModelInfo:   maps.Clone(req.Provider.ModelInfo),
		},
		SessionID:    req.SessionID,
		SessionIDEnv: hooks.EnvSessionID,
		Command:      req.Command,
		Model:        req.Model,
		HooksDir:     req.HooksDir,
		// What the session will see: a parent's withheld wiring is unset,
		// not a value a wiring or a driver should parse.
		Env:    tmux.Visible(req.Env),
		DryRun: req.DryRun,
	}
	var wiring extension.ProviderWiring
	if wire, ok := builtin[harness]; ok {
		wiring, err = wire(launch)
	} else {
		wiring, err = wireDriver(harness, launch)
	}
	if err != nil {
		return "", fmt.Errorf("%s on provider %q: %w", req.ToolName, req.Name, err)
	}
	for key, value := range wiring.Env {
		if slices.Contains(hostOwned, key) {
			return "", fmt.Errorf("%s on provider %q: its wiring set %s, which the launch sets itself", req.ToolName, req.Name, key)
		}
		req.Env[key] = value
	}
	if wiring.Command != "" {
		return wiring.Command, nil
	}
	return req.Command, nil
}

func wireDriver(style string, launch extension.ProviderLaunch) (extension.ProviderWiring, error) {
	wirer, err := driverWirer(style)
	if err != nil {
		return extension.ProviderWiring{}, err
	}
	if wirer == nil {
		return extension.ProviderWiring{}, fmt.Errorf("its driver %q wires no provider", style)
	}
	ctx, cancel := tooldrivers.Context()
	defer cancel()
	return wirer.WireProvider(ctx, launch)
}

// builtin is the wiring for each CLI the core knows.
var builtin = map[string]func(extension.ProviderLaunch) (extension.ProviderWiring, error){
	HarnessClaude:   wireClaude,
	HarnessCodex:    wireCodex,
	HarnessOpencode: wireOpencode,
	HarnessPi:       wirePi,
	HarnessOmp:      wireOmp,
}

// ForLaunch is a new launch's provider and the model it runs on. requested
// and model are what the launch asked for; account is the named account it
// asked for, if any. An explicit account keeps the launch on the account
// path: it takes no default provider, and naming both is refused. With no
// provider, model comes back as it was asked for.
//
// A model that names its provider ("anthropic/claude-x" to opencode, pi or
// omp) is an explicit choice of that provider too. On a launch that names
// none, a configured provider the CLI can run on is taken
// ("my-proxy/<model>" runs on my-proxy), and any other prefix makes a
// default provider step aside, so turning a default on never moves a launch
// that picked its model. A provider the launch named is refused against it
// rather than qualified into "<provider>/anthropic/claude-x".
//
// A launch left to the chooser with no model runs on the CLI's own
// configured default where the core can read one (pi's settings, opencode's
// config) and the chosen provider lists it. On opencode an own default that
// names a model on its own login and that the chosen provider does not list
// steps the launch aside to that login with no model pinned, so opencode
// runs on the default its config names instead of the provider's first
// model; a configured provider the own default names is taken instead.
//
// A new launch whose bare model the default provider does not list is
// refused, naming the model: stepping aside would start the CLI on its own
// login, whose own provider for that name may bill per request (pi resolved
// gpt-5.5 to a pay-as-you-go provider and failed on its balance). Provider
// None, or a model prefixed with another provider, chooses the own login
// explicitly. A migration or a replacement carries on a session that already
// ran, so for those the default steps aside as before, and warn, if not nil,
// hears one line saying so.
func ForLaunch(cfg config.Config, toolName string, tool config.Tool, requested, model, account string, req extension.ProviderRequest, warn func(string)) (name, qualified, fallbackFrom string, err error) {
	requested = strings.TrimSpace(requested)
	if strings.TrimSpace(account) != "" {
		if requested != "" && requested != None {
			return "", "", "", fmt.Errorf("a session runs on a provider or on a named account, not both: it asked for provider %q and account %q", requested, account)
		}
		return "", strings.TrimSpace(model), "", nil
	}
	if requested == "" {
		requested = prefixProvider(cfg, toolName, tool, model)
	}
	// A launch left to the build's chooser with no model runs on the CLI's
	// own default where its settings name one and the chosen provider lists
	// it, rather than on the provider's first model. The chooser is told the
	// bare model either way, so it can name the profile that serves it. On
	// opencode, whose own default names its model on its own login
	// ("opencode/<model>"), a chooser's provider that does not list it steps
	// aside below instead of pinning its first model over the operator's
	// choice: the launch runs on the own login with no model, and opencode
	// reads its own config as it would have without the board.
	own := ""
	chooserDefault := strings.TrimSpace(model) == "" && requested == "" && strings.TrimSpace(tool.Provider) == ""
	if chooserDefault {
		if harness, err := Harness(toolName, tool); err == nil {
			own = ownDefaultModel(harness)
		}
		if own != "" {
			// An own default naming a configured provider is that
			// provider's, as a model typed into the launch would be.
			if p := prefixProvider(cfg, toolName, tool, own); p != "" {
				requested, model = p, bareModel(own)
			}
		}
	}
	req.Model = bareModel(own)
	if m := strings.TrimSpace(model); m != "" {
		req.Model = m
		if requested != "" && requested != None {
			req.Model = strings.TrimPrefix(m, requested+"/")
		}
	}
	if name, fallbackFrom, err = Choose(cfg, toolName, tool, requested, req); err != nil || name == "" {
		if err == nil && fallbackFrom != "" && !otherProvidersModel(cfg, toolName, tool, model, fallbackFrom) {
			// The chooser fell back from a provider it would have named:
			// the model leaves that provider as below, and the row keeps
			// it so the session goes back on it once it is up again. A
			// model naming another provider would have stepped that
			// provider aside anyway, so such a launch is not marked.
			return "", OffModel(cfg, toolName, tool, fallbackFrom, model), fallbackFrom, nil
		}
		if err == nil && requested == "" && strings.TrimSpace(tool.Provider) == "" {
			// The form offers the previewed default's models. When the
			// chooser then declines (its provider down, its key unreadable),
			// a model only that provider lists must leave it the way a
			// session leaving the provider does, or the own login is
			// launched, and relaunched from the saved row, on a model it
			// cannot run. A tool block that names a provider, "none"
			// included, was never the chooser's, so its model stands.
			if p := PreviewDefault(toolName); p != "" {
				return "", OffModel(cfg, toolName, tool, p, model), "", nil
			}
		}
		return "", strings.TrimSpace(model), "", err
	}
	harness, err := Harness(toolName, tool)
	if err != nil {
		return "", "", "", err
	}
	ownServed := own != "" && (slices.Contains(cfg.Providers[name].Models, bareModel(own)) || prefixedFor(harness, cfg.Providers[name], own))
	if ownServed {
		model = bareModel(own)
	} else if chooserDefault && harness == HarnessOpencode && own != "" {
		if prefix, _, qualified := strings.Cut(own, "/"); qualified && prefix != name {
			if _, configured := cfg.Providers[prefix]; !configured {
				// The CLI's own default is a model on its own login
				// and the chooser's provider does not serve it:
				// step aside with no model pinned, so the CLI
				// runs on the default its own config names
				// rather than on the provider's first model,
				// which nobody chose. A launch that named a
				// provider or a model never reaches here, and
				// pi keeps its first-model fallback above.
				return "", "", "", nil
			}
		}
	}
	if other := modelProvider(cfg, harness, model, name); other != "" && other != name {
		if requested == "" {
			return "", strings.TrimSpace(model), "", nil
		}
		return "", "", "", fmt.Errorf("model %q is provider %q's, but the launch asked for provider %q: name one of %q's models, or no provider", strings.TrimSpace(model), other, name, name)
	}
	if !serves(cfg, harness, name, model) {
		if requested == "" && !newLaunch(req.Reason) {
			if warn != nil {
				warn(fmt.Sprintf("default provider %s does not serve model %s; launched on the own login", name, strings.TrimSpace(model)))
			}
			return "", strings.TrimSpace(model), "", nil
		}
		if requested == "" {
			return "", "", "", fmt.Errorf("default provider %s does not serve model %s: pick one of its models %q, or provider %q to run on the CLI's own login", name, strings.TrimSpace(model), cfg.Providers[name].Models, None)
		}
		return "", "", "", fmt.Errorf("provider %q does not serve model %q: name one of %q, or no provider", name, strings.TrimSpace(model), cfg.Providers[name].Models)
	}
	return name, Model(harness, name, cfg.Providers[name], model), "", nil
}

// otherProvidersModel is whether model names a provider other than name,
// which makes a default provider step aside (ForLaunch).
func otherProvidersModel(cfg config.Config, toolName string, tool config.Tool, model, name string) bool {
	harness, err := Harness(toolName, tool)
	if err != nil {
		return false
	}
	other := modelProvider(cfg, harness, model, name)
	return other != "" && other != name
}

// newLaunch says reason starts a session on a model the launch chose (a
// spawn, a replacement, or a caller that names none), as opposed to carrying
// one on. A replacement that keeps its model keeps its provider too
// (sessioncmd's prepareReplace), so it reaches the default only with a model
// it was given, and an unserved one is refused like a spawn's; the session
// being replaced is left running.
func newLaunch(reason extension.LaunchReason) bool {
	return reason == "" || reason == extension.LaunchSpawn || reason == extension.LaunchReplace
}

// serves reports whether provider name can take model on a harness that
// spells models "<provider>/<model>": a bare name it does not list would
// otherwise be sent to it qualified ("my-proxy/gpt-5.5") and refused
// there. A provider with no model list, a model already qualified with its
// name, or no model at all is taken as served.
func serves(cfg config.Config, harness, name, model string) bool {
	model = strings.TrimSpace(model)
	models := cfg.Providers[name].Models
	if !needsModels(harness) || model == "" || len(models) == 0 || strings.HasPrefix(model, name+"/") || openModels(harness, cfg.Providers[name]) {
		return true
	}
	return slices.Contains(models, model)
}

// modelProvider is the provider a model names for a harness that spells
// models "<provider>/<model>", "" for a bare name or a harness that does not.
// A prefix is a provider when it is a configured one, or when the whole
// name is not one of chosen's models: an org-style id that chosen serves
// ("zai-org/glm-5") is its model, not a provider called zai-org.
func modelProvider(cfg config.Config, harness, model, chosen string) string {
	if !needsModels(harness) {
		return ""
	}
	model = strings.TrimSpace(model)
	provider, _, ok := strings.Cut(model, "/")
	if !ok {
		return ""
	}
	if _, configured := cfg.Providers[provider]; configured {
		return provider
	}
	if chosen != "" && (slices.Contains(cfg.Providers[chosen].Models, model) || prefixedFor(harness, cfg.Providers[chosen], model)) {
		return ""
	}
	return provider
}

// prefixProvider is the configured provider model names by its prefix, if
// the CLI spells models "<provider>/<model>" and can run on it; "" otherwise.
func prefixProvider(cfg config.Config, toolName string, tool config.Tool, model string) string {
	harness, err := Harness(toolName, tool)
	if err != nil || !needsModels(harness) {
		return ""
	}
	provider, _, ok := strings.Cut(strings.TrimSpace(model), "/")
	if !ok {
		return ""
	}
	if _, err := Compatible(cfg, provider, toolName, tool); err != nil {
		return ""
	}
	return provider
}

// Carried is the provider a migration's new session runs on: the source's,
// when the new tool can run on it and no ProviderKeeper takes it back, else
// the new tool's default. warn, if not nil, hears the line ForLaunch says
// when that default steps aside for a model it does not serve, so a
// migration that lands on the own login says so. fallbackFrom is
// ForLaunch's.
//
// A new session that lands on no provider leaves the source's with a model
// its login serves (OffModel), as a relaunch off a provider does: a claude
// session on a proxy's glm-5 would otherwise start on an Anthropic login
// asking for glm-5, and fail.
func Carried(cfg config.Config, source, toolName string, tool config.Tool, model string, req extension.ProviderRequest, warn func(string)) (name, qualified, fallbackFrom string, err error) {
	requested := ""
	if source != "" && Kept(source, extension.ProviderRequest{SessionID: req.SessionID, ToolName: toolName, Reason: req.Reason}) != "" {
		if _, err := Compatible(cfg, source, toolName, tool); err == nil {
			requested = source
		}
	}
	// The source's model was qualified for the source's CLI; the new one
	// takes the bare name.
	if i := strings.Index(model, "/"); source != "" && i >= 0 && model[:i] == source {
		model = model[i+1:]
	}
	// A model that still names a provider is that provider's: the source's
	// is not carried over it.
	if harness, err := Harness(toolName, tool); err == nil && (modelProvider(cfg, harness, model, requested) != "" || !serves(cfg, harness, requested, model)) {
		requested = ""
	}
	name, qualified, fallbackFrom, err = ForLaunch(cfg, toolName, tool, requested, model, "", req, warn)
	if err == nil && name == "" && source != "" {
		qualified = OffModel(cfg, toolName, tool, source, qualified)
	}
	return name, qualified, fallbackFrom, err
}
