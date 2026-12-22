package extension

import (
	"context"
	"time"
)

// A provider is a model endpoint a session's CLI can be pointed at instead of
// its own login: a [providers.<name>] profile naming a wire format, a base
// URL, a key and the models it serves. The core resolves which provider a
// launch runs on and wires the CLIs it knows (claude, codex, opencode, pi,
// omp) itself. A build reaches into that in three places only:
//
//   - DefaultProviderChooser picks the provider for a launch that names none
//     and whose tool block sets none, such as a build that routes every
//     session through its proxy unless the operator turns that off.
//   - ProviderWirer, implemented by a ToolDriver, points a CLI the core has
//     no wiring for at a provider.
//   - ModelOrderer orders a provider's models in the new-session form.
//   - ProviderOfferer says which providers the new-session form offers a
//     CLI, and which it shows but cannot run yet.
//
// Everything else -- the profiles themselves, the key, the models -- is
// config, which a build ships as defaults. See docs/providers.md.

// Wire formats a provider can speak.
const (
	WireAnthropic = "anthropic"
	WireResponses = "responses"
	WireChat      = "chat"
)

// ProviderKeyEnv is the variable a session's environment carries the
// provider's key in. Wiring refers to the key through it wherever the CLI can
// read a key from a named variable, so the key is never written to a file.
const ProviderKeyEnv = "GATE_INBOX_PROVIDER_KEY"

// ProviderNameEnv is the variable naming the provider a session runs on,
// empty or absent for the CLI's own login.
const ProviderNameEnv = "GATE_INBOX_PROVIDER"

// DefaultProviderChooser is an extension that names the provider a launch
// runs on when the launch names none and its tool block sets no provider.
// The operator's provider = "none" (or "") on a tool block, and an explicit
// provider on a launch, both win over it.
//
// Like an AccountChooserProvider it is asked only while enabled, and may be
// configured a second time by a process that also serves its MCP tools.
type DefaultProviderChooser interface {
	// DefaultProvider is the provider name for req, "" for the CLI's own
	// login. A name that is not a configured provider, or one the tool cannot
	// speak, refuses the launch. An error refuses it too.
	DefaultProvider(ctx context.Context, req ProviderRequest) (string, error)
}

// DefaultProviderFallback is an optional companion to a
// DefaultProviderChooser that can say why it named no provider. When the
// chooser implements it, the core asks it instead of DefaultProvider.
//
// provider is the answer DefaultProvider would give. fallbackFrom is the
// provider the chooser would have named had it been able to (its endpoint
// down, its key unreadable), and empty when the own login, or provider, is
// what it means. A launch that lands on the own login with fallbackFrom set
// saves it on the new row (SessionInfo.FallbackFrom), exactly as a relaunch
// a ProviderKeeper takes off its provider does, so the session goes back on
// that provider once its keeper keeps it again. The core ignores
// fallbackFrom when provider is not empty, and when it is not a configured
// provider the tool can run on.
type DefaultProviderFallback interface {
	DefaultProviderFallback(ctx context.Context, req ProviderRequest) (provider, fallbackFrom string, err error)
}

// DefaultProviderPreviewer is an optional companion to a
// DefaultProviderChooser: the provider it would most likely name for a
// launch of toolName, "" when it would name none or cannot tell. The board
// asks it while drawing the new-session form, to offer that provider's
// models, so it must do no I/O: no key read, no probe, no network. The
// launch itself still asks DefaultProvider, whose answer, and fallback,
// stand.
type DefaultProviderPreviewer interface {
	DefaultProviderPreview(toolName string) string
}

// ProviderQuota is one row of how much quota a CLI's default route has
// left, as the board's system panel draws it.
type ProviderQuota struct {
	// Label names what the row measures ("5h", "24h"), in five columns.
	Label string
	// Meter draws a bar like the machine meters, filled and coloured by
	// Used. Without it the row is Text alone, dimmed: a quota with nothing
	// to measure against, such as one with no cap.
	Meter bool
	// Used is how full the quota is, from 0 to 100.
	Used float64
	// Text is what the row says beside the bar, the reading itself: the bar
	// carries Used, and no percentage is drawn.
	Text string
	// Ahead is where Used will stand if the route spends nothing more, a
	// while from now (QuotaOutlook.Horizon), on Used's scale. The bar markers it
	// and AheadText says it after the reading: "0.31 in 1h", or for a row
	// over its cap, when it will be back under ("ok in 1h20m"). A row with
	// no AheadText has no marker.
	Ahead     float64
	AheadText string
	// Outlook is what a hover over the row opens beside it, nil for nothing.
	Outlook *QuotaOutlook
}

// QuotaOutlook is how a rolling quota window's spending so far plays out:
// what the window will hold if spending stops now, and what each hour of it
// spent. The board draws it as two graphs under the row.
type QuotaOutlook struct {
	// Unit names the amounts ("sw"). They are drawn to two places.
	Unit string
	// Limit is the cap the window is held to, 0 for none.
	Limit float64
	// Window is how far the quota looks back. The stop-now graph runs that
	// far ahead, when everything spent so far has aged out.
	Window time.Duration
	// Horizon is how far ahead the row's marker looks.
	Horizon time.Duration
	// Stop is what the window will hold if spending stops now, sampled
	// evenly from now (Stop[0], the current use) to Window ahead.
	Stop []float64
	// Hourly is what each clock hour still inside the window spent, oldest
	// first, the oldest for only its part still inside. Leaving is how much
	// of each will have aged out by Horizon, index for index.
	Hourly  []float64
	Leaving []float64
}

// ProviderQuotaReporter is an optional companion to a
// DefaultProviderChooser: how much quota the route it picks for each named
// CLI has left, as rows in the order they are drawn, for the CLIs it can
// say. The board draws each CLI's rows in the system panel as a group of
// its own under the CLI's name, apart from the machine meters, and in place
// of that CLI's ToolQuotaReporter line: a routed CLI's sessions spend the
// route's quota, not their own login's. A CLI with no rows is left out. It
// is asked off the event loop every minute, so it should answer from a
// cache.
type ProviderQuotaReporter interface {
	ProviderQuotas(ctx context.Context, names []string) map[string][]ProviderQuota
}

// ProviderKeeper is an extension that can take back a provider it put
// sessions on. A session saved on a provider relaunches on it (revive,
// restart, migrate) unless KeepProvider says it cannot run there
// now: then it relaunches on the account path, its account chosen as for a
// new launch, and the row is saved there.
//
// Unlike a DefaultProviderChooser it is asked while switched off too, and
// when its config section was refused: turning a build's routing off, or
// breaking its settings, is exactly when the sessions it routed have to come
// off its providers. A keeper whose Configure failed should answer false for
// the providers it hands out.
type ProviderKeeper interface {
	// KeepProvider is whether the session in req may relaunch on provider.
	// It is asked only for a session saved on one, and answers true for a
	// provider it did not hand out.
	KeepProvider(ctx context.Context, req ProviderRequest, provider string) bool
}

// ProviderKeySource is a ProviderKeeper that holds the keys of the providers
// it hands out. The core asks it before the profile's key_command or
// key_env, and puts what it answers in the launching session's environment
// alone, so a key the extension already read is neither read twice nor left
// in the board's own environment for every session to inherit.
type ProviderKeySource interface {
	// ProviderKey is provider's key, ok false for a provider it does not
	// hold a key for, which then falls through to the profile.
	ProviderKey(ctx context.Context, provider string) (key string, ok bool)
}

// ModelOrderer is an extension that may order a provider's models for the
// new-session form: the models it names come first, in its order, and the
// rest of the provider's list after them. The order only arranges the
// choices; it never picks a model. The board asks while the form is open,
// in the background, and gives up after a second, so a slow or failing
// answer leaves the provider's own order. Asked only while enabled; with no
// orderer the form keeps the provider's order.
type ModelOrderer interface {
	// ModelOrder is the models of req.Provider to put first, first first.
	// A name the provider does not list is ignored, as is a repeated one; an
	// empty answer, or an error, keeps the provider's own order.
	ModelOrder(ctx context.Context, req ModelOrderRequest) ([]string, error)
}

// ProviderOfferer is an extension that says how the new-session form offers
// one of its providers to a CLI. The form already leaves out a provider the
// CLI cannot run on; this is for the rest: a provider the CLI could reach but
// the build would rather it reached through another of its profiles, or one
// that is not ready. Asked while the form draws, so it must answer from what
// the extension already knows, without I/O. Asked even while its extension is
// switched off or its section was refused, as ProviderKeeper is: that is when
// a build hides its providers. With none, the form offers every provider the
// CLI can run on.
type ProviderOfferer interface {
	ProviderOffer(req ProviderOfferRequest) ProviderOffer
}

// ProviderOfferRequest is the form asking how to offer one provider to one
// CLI.
type ProviderOfferRequest struct {
	// Provider is the [providers.<name>] profile's name.
	Provider string
	// ToolName is the CLI's name in the config, and Harness the CLI it is
	// (claude, codex, opencode, pi, omp).
	ToolName string
	Harness  string
}

// ProviderOffer is how the form offers a provider to a CLI. The zero value
// offers it as usual.
type ProviderOffer struct {
	// Hidden leaves the provider out of the CLI's choices.
	Hidden bool
	// Unavailable, when set, shows the provider dimmed with this reason, and
	// it cannot be chosen, on the form or on a launch that names it. It is
	// shown whether or not the CLI could run on it, so a provider that is
	// coming can be shown to every CLI it will serve.
	Unavailable string
}

// ModelOrderRequest is the form asking for a provider's model order.
type ModelOrderRequest struct {
	// Provider is the [providers.<name>] profile's name, and Models the
	// models it lists.
	Provider string
	Models   []string
	// ToolName is the CLI's name in the config, and Harness the CLI it is
	// (claude, codex, opencode, pi, omp), whose models may differ.
	ToolName string
	Harness  string
}

// ProviderRequest is one launch asking for its default provider.
type ProviderRequest struct {
	// SessionID is the session being launched; empty for a preview.
	SessionID string
	// ToolName is the CLI's name in the config.
	ToolName string
	Reason   LaunchReason
	// Model is the bare model the launch runs on, so a chooser can name
	// the profile that serves it. For a launch that names none it is the
	// CLI's own configured default where the core can read one (pi's
	// settings.json defaultModel), which the launch then runs on if the
	// chosen provider lists it. Empty when neither is known.
	Model string
}

// ProviderWirer is implemented by a ToolDriver whose CLI can be pointed at a
// provider. A driver that does not implement it refuses every provider: a
// session asked to run on one would otherwise run on the CLI's own login and
// look like it obeyed.
type ProviderWirer interface {
	// ProviderWires lists the wire formats the CLI speaks.
	ProviderWires() []string
	// WireProvider points one launch at req.Provider. With req.DryRun it
	// composes the same answer and writes nothing.
	WireProvider(ctx context.Context, req ProviderLaunch) (ProviderWiring, error)
}

// ProviderSpec is a provider profile as wiring sees it. The key itself is not
// here: it is in the session's environment under ProviderKeyEnv.
type ProviderSpec struct {
	Name string
	// Wire is one of the Wire constants, and one the CLI speaks.
	Wire string
	// BaseURL is the endpoint's root, with no trailing slash and no /v1.
	BaseURL string
	// Models are the names the endpoint serves; the first is the default.
	Models []string
	// ModelPrefix, when set, is what the endpoint routes any model under:
	// a CLI that can name its request's model apart from the model's name
	// asks for ModelPrefix+name (opencode does), and the launch's model need
	// not be in Models.
	ModelPrefix string
	Headers     map[string]string
	// ModelInfo is what the profile says about some of its models, by name,
	// for a CLI that needs more than a name to offer one.
	ModelInfo map[string]ModelInfo
}

// ModelInfo describes one of a provider's models to a CLI that asks how to
// use it (pi and omp). A field left unset is the wiring's guess from the
// provider's wire.
type ModelInfo struct {
	// Reasoning is whether the model takes a reasoning effort.
	Reasoning *bool `toml:"reasoning"`
	// Images is whether it takes images as well as text.
	Images *bool `toml:"images"`
	// ContextWindow and MaxTokens are its context and output limits in
	// tokens; zero is unset.
	ContextWindow int `toml:"context_window"`
	MaxTokens     int `toml:"max_tokens"`
}

// ProviderLaunch is one launch to point at a provider.
type ProviderLaunch struct {
	Provider ProviderSpec
	// SessionID is the Gate Inbox session id, also in the environment under
	// SessionIDEnv. A stable per-session request header can carry it.
	SessionID    string
	SessionIDEnv string
	// Command is the launch command so far.
	Command string
	// Model is the model the session runs on, already qualified the way
	// the CLI names a provider's model.
	Model string
	// HooksDir is the board's directory for generated launch files. A
	// per-session file needs the session id in its name.
	HooksDir string
	// Env is a copy of the environment the session will get.
	Env    map[string]string
	DryRun bool
}

// ProviderWiring is a launch pointed at a provider.
type ProviderWiring struct {
	// Command replaces the launch command; empty keeps it.
	Command string
	// Env is set in the session's environment over what it inherits. An
	// empty value withholds an inherited one. A variable the host sets for
	// its own use cannot be set.
	Env map[string]string
}
