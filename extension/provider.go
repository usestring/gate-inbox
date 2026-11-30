package extension

import "context"

// A provider is a model endpoint a session's CLI can be pointed at instead of
// its own login: a [providers.<name>] profile naming a wire format, a base
// URL, a key and the models it serves. The core resolves which provider a
// launch runs on and wires the CLIs it knows (claude, codex, opencode, pi,
// omp) itself. A build reaches into that in two places only:
//
//   - DefaultProviderChooser picks the provider for a launch that names none
//     and whose tool block sets none, such as a build that routes every
//     session through its proxy unless the operator turns that off.
//   - ProviderWirer, implemented by a ToolDriver, points a CLI the core has
//     no wiring for at a provider.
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

// ProviderRequest is one launch asking for its default provider.
type ProviderRequest struct {
	// SessionID is the session being launched; empty for a preview.
	SessionID string
	// ToolName is the CLI's name in the config.
	ToolName string
	Reason   LaunchReason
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
	Models  []string
	Headers map[string]string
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
