package providers

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/usestring/gate-inbox/extension"
	"github.com/usestring/gate-inbox/internal/tmux"
	"github.com/usestring/gate-inbox/internal/trackusage"
)

// v1 is the path the OpenAI-style clients, and the AI SDK's Anthropic one,
// expect under a provider's root. Claude Code and pi's Anthropic client add
// it themselves.
func v1(base string) string { return base + "/v1" }

// keyOf is the provider key the launch carries, "" for none.
func keyOf(l extension.ProviderLaunch) string { return l.Env[extension.ProviderKeyEnv] }

func sortedHeaders(headers map[string]string) []string {
	return slices.Sorted(maps.Keys(headers))
}

// tracked is the workload and run the launch is tracked under, both ""
// for an untracked one. They ride the launch's environment (package
// trackusage), where the board puts the session's declared workload and its
// own id.
func tracked(l extension.ProviderLaunch) (workload, run string) {
	workload = strings.TrimSpace(tmux.Lookup(l.Env, trackusage.Env))
	if workload == "" {
		return "", ""
	}
	return workload, strings.TrimSpace(tmux.Lookup(l.Env, trackusage.RunEnv))
}

// withTracking is a provider's headers with the launch's workload headers
// added, as a copy, or the profile's own map untouched for an untracked
// launch. The declared workload replaces a header of the same name the
// profile sets: it is the session's own opt-in, and the proxy reads one.
func withTracking(headers map[string]string, l extension.ProviderLaunch) map[string]string {
	workload, run := tracked(l)
	if workload == "" {
		return headers
	}
	out := make(map[string]string, len(headers)+2)
	for key, value := range headers {
		if !strings.EqualFold(key, trackusage.Header) && !strings.EqualFold(key, trackusage.RunHeader) {
			out[key] = value
		}
	}
	out[trackusage.Header] = workload
	if run != "" {
		out[trackusage.RunHeader] = run
	}
	return out
}

// wireClaude points Claude Code at the provider through its environment. The
// key goes in ANTHROPIC_AUTH_TOKEN, sent as a bearer token, and both other
// credentials are withheld so neither a subscription token nor an API key
// the operator's shell exports can win over it. ENABLE_PROMPT_CACHING_1H
// keeps the one-hour prompt cache: Claude Code asks for it on its own only
// on a subscription login, and behind a key falls back to five minutes.
func wireClaude(l extension.ProviderLaunch) (extension.ProviderWiring, error) {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":       l.Provider.BaseURL,
		"ANTHROPIC_AUTH_TOKEN":     keyOf(l),
		"ANTHROPIC_API_KEY":        "",
		"CLAUDE_CODE_OAUTH_TOKEN":  "",
		"ENABLE_PROMPT_CACHING_1H": "1",
	}
	// Claude Code asks for a Claude model in its background calls (titles,
	// summaries, the fast model). On an endpoint whose model is not a Claude
	// one, every tier is pointed at the session's model so none of them asks
	// for a model the endpoint does not serve.
	// On a Claude model, one of Claude Code's own aliases (sonnet, opus[1m]),
	// or the CLI's default, the tiers are withheld: an alias the operator's
	// shell exports names a model for their own login, which the endpoint may
	// not serve. An alias must not fill the tiers either: Claude Code resolves
	// --model sonnet through ANTHROPIC_DEFAULT_SONNET_MODEL, so a tier holding
	// "sonnet" sends the bare alias, which no endpoint knows.
	tier := tmux.Withheld
	if l.Model != "" && !isClaudeModel(l.Model) {
		tier = l.Model
	}
	for _, key := range claudeModelTiers {
		env[key] = tier
	}
	if headers := withTracking(l.Provider.Headers, l); len(headers) > 0 {
		lines := make([]string, 0, len(headers))
		for _, key := range sortedHeaders(headers) {
			lines = append(lines, key+": "+headers[key])
		}
		env["ANTHROPIC_CUSTOM_HEADERS"] = strings.Join(lines, "\n")
	}
	return extension.ProviderWiring{Env: env}, nil
}

// isClaudeModel says model names a Claude model: a full ID (claude-…) or one
// of Claude Code's aliases, with or without its [1m] context suffix.
func isClaudeModel(model string) bool {
	if strings.HasPrefix(model, "claude-") {
		return true
	}
	switch strings.ToLower(strings.TrimSuffix(model, "[1m]")) {
	case "sonnet", "opus", "haiku", "best", "default", "opusplan":
		return true
	}
	return false
}

// claudeModelTiers are Claude Code's model aliases, one per tier.
var claudeModelTiers = []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL"}

// wireCodex points codex at the provider with -c overrides, the way the
// board already registers its MCP server: a model provider named after the
// profile, speaking Responses, reading its key from the launch's
// environment. Websockets stay off: the streaming Responses socket is not
// something every endpoint serves, and plain HTTP is.
func wireCodex(l extension.ProviderLaunch) (extension.ProviderWiring, error) {
	name := l.Provider.Name
	prefix := "model_providers." + name + "."
	overrides := []string{
		"model_provider=" + strconv.Quote(name),
		prefix + "name=" + strconv.Quote(name),
		prefix + "base_url=" + strconv.Quote(v1(l.Provider.BaseURL)),
		prefix + `wire_api="responses"`,
		prefix + "supports_websockets=false",
	}
	if keyOf(l) != "" {
		overrides = append(overrides, prefix+"env_key="+strconv.Quote(extension.ProviderKeyEnv))
	}
	// Headers go by name through env_http_headers, values in the session's
	// environment: a header can carry a credential, and argv is readable by
	// anyone on the box. It is one table, since a second -c for the same key
	// would replace the first.
	var env map[string]string
	names := map[string]string{}
	workload, run := tracked(l)
	for i, header := range sortedHeaders(l.Provider.Headers) {
		if workload != "" && (strings.EqualFold(header, trackusage.Header) || strings.EqualFold(header, trackusage.RunHeader)) {
			continue
		}
		if env == nil {
			env = map[string]string{}
		}
		variable := headerEnvPrefix + strconv.Itoa(i)
		env[variable] = l.Provider.Headers[header]
		names[header] = variable
	}
	// The workload headers read the variables the session already carries
	// them in (package trackusage), so a tracked codex sends what the row
	// says without a second copy of either.
	if workload != "" {
		names[trackusage.Header] = trackusage.Env
		if run != "" {
			names[trackusage.RunHeader] = trackusage.RunEnv
		}
	}
	// The board's session id, read from the session's environment, as a
	// fallback session key. codex sends its own conversation id as
	// session-id, which an endpoint reads first; this one holds when that
	// is missing and stays the same across a codex /new in the same pane.
	// A profile that sets the header itself keeps its own value.
	if !hasHeader(l.Provider.Headers, SessionHeader) {
		names[SessionHeader] = l.SessionIDEnv
	}
	overrides = append(overrides, prefix+"env_http_headers="+tomlInlineTable(names))
	command := l.Command
	for _, override := range overrides {
		command += " -c " + tmux.ShellQuote(override)
	}
	return extension.ProviderWiring{Command: command, Env: env}, nil
}

// headerEnvPrefix names the variables codex reads a provider's headers from.
const headerEnvPrefix = "GATE_INBOX_PROVIDER_HEADER_"

// tomlInlineTable writes string pairs as a TOML inline table, sorted so a
// launch command is the same every time.
func tomlInlineTable(pairs map[string]string) string {
	entries := make([]string, 0, len(pairs))
	for _, key := range sortedHeaders(pairs) {
		entries = append(entries, strconv.Quote(key)+"="+strconv.Quote(pairs[key]))
	}
	return "{" + strings.Join(entries, ",") + "}"
}

// opencodePackages are the AI SDK packages opencode speaks each wire with.
var opencodePackages = map[string]string{
	extension.WireAnthropic: "@ai-sdk/anthropic",
	extension.WireResponses: "@ai-sdk/openai",
	extension.WireChat:      "@ai-sdk/openai-compatible",
}

// OpencodeConfigContentEnv is opencode's inline config, merged over every
// config file it reads.
const OpencodeConfigContentEnv = "OPENCODE_CONFIG_CONTENT"

// wireOpencode adds the provider to opencode's inline config, which opencode
// merges over every config file, the board's generated one included. An
// inline config the operator's shell already exports is kept, with the
// provider added to it. The key stays in the environment ({env:...}). The
// model is set here too, as "<provider>/<model>", since the inline config
// outranks the generated file a chosen model is otherwise written to.
//
// Nothing restricts which providers the session can use: no
// enabled_providers or disabled_providers is added or extended, so a list
// the operator set stands as they set it and opencode's own providers stay
// available. The configured model is the session's starting model, and the
// operator can switch to any other model opencode reaches in the attached
// TUI's picker mid-session, instead of the board maintaining an allowlist
// of providers every new opencode provider would have to be added to.
func wireOpencode(l extension.ProviderLaunch) (extension.ProviderWiring, error) {
	content := map[string]any{}
	if inherited := strings.TrimSpace(l.Env[OpencodeConfigContentEnv]); inherited != "" {
		if err := json.Unmarshal([]byte(inherited), &content); err != nil {
			return extension.ProviderWiring{}, fmt.Errorf("the inherited %s is not a JSON object: %w", OpencodeConfigContentEnv, err)
		}
	}
	options := map[string]any{"baseURL": v1(l.Provider.BaseURL)}
	if keyOf(l) != "" {
		options["apiKey"] = "{env:" + extension.ProviderKeyEnv + "}"
	}
	if headers := withTracking(l.Provider.Headers, l); len(headers) > 0 {
		options["headers"] = maps.Clone(headers)
	}
	// A profile with a model prefix takes any model under it: each model
	// asks the endpoint for prefix+name (opencode's per-model id), and the
	// launch's model is added when the profile does not list it, since
	// opencode starts only on a model its provider block names.
	prefix := l.Provider.ModelPrefix
	entry := func(model string) map[string]any {
		if prefix == "" {
			return map[string]any{}
		}
		return map[string]any{"id": prefix + model}
	}
	models := map[string]any{}
	for _, model := range l.Provider.Models {
		models[model] = entry(model)
	}
	if bare, ok := strings.CutPrefix(l.Model, l.Provider.Name+"/"); ok && prefix != "" && bare != "" {
		if _, listed := models[bare]; !listed {
			models[bare] = entry(bare)
		}
	}
	provider, _ := content["provider"].(map[string]any)
	if provider == nil {
		provider = map[string]any{}
	}
	provider[l.Provider.Name] = map[string]any{
		"name":    l.Provider.Name,
		"npm":     opencodePackages[l.Provider.Wire],
		"options": options,
		"models":  models,
	}
	content["provider"] = provider
	if l.Model != "" {
		content["model"] = l.Model
	}
	data, err := json.Marshal(content)
	if err != nil {
		return extension.ProviderWiring{}, err
	}
	return extension.ProviderWiring{Env: map[string]string{OpencodeConfigContentEnv: string(data)}}, nil
}

// PiProviderEnv carries, to the board's pi extension (package piext), the
// provider it registers with pi.registerProvider: {"name": ..., "config":
// ...}, config in the shape of a models.json provider entry. pi and omp
// both load that extension into every session the board launches, and
// registering there leaves the operator's own models.json, logins and
// settings untouched.
const PiProviderEnv = "GATE_INBOX_PI_PROVIDER"

// wiredEnv are the variables the core's wiring puts in a session on a
// provider, besides the claude credentials it withholds (which it leaves
// empty, so there is nothing to pass on).
var wiredEnv = append([]string{
	extension.ProviderNameEnv, extension.ProviderKeyEnv,
	"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS", "ENABLE_PROMPT_CACHING_1H",
	OpencodeConfigContentEnv, PiProviderEnv,
}, claudeModelTiers...)

// Unwire withholds from a launch's environment the wiring it inherited from
// a session on a provider: a session that launches another (create_session
// and `gate-inbox spawn` run in its own process) would otherwise hand it
// its provider's endpoint and key, and the child would run there while its
// row says otherwise. env is the inherited environment; the child's own
// provider, if it has one, is wired over it afterwards. The variables are
// unset rather than emptied: an empty ANTHROPIC_BASE_URL or model alias is
// not the same to a CLI as none.
func Unwire(env map[string]string) {
	if strings.TrimSpace(env[extension.ProviderNameEnv]) == "" {
		return
	}
	for _, key := range wiredEnv {
		env[key] = tmux.Withheld
	}
	for key := range env {
		if strings.HasPrefix(key, headerEnvPrefix) {
			env[key] = tmux.Withheld
		}
	}
}

// piAPIs are pi's names for each wire.
var piAPIs = map[string]string{
	extension.WireAnthropic: "anthropic-messages",
	extension.WireResponses: "openai-responses",
	extension.WireChat:      "openai-completions",
}

// SessionHeader is the request header a session's id rides in where the CLI
// sends none of its own.
const SessionHeader = "X-Session-ID"

func hasHeader(headers map[string]string, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func wirePi(l extension.ProviderLaunch) (extension.ProviderWiring, error) {
	return wirePiFamily(l, false)
}

func wireOmp(l extension.ProviderLaunch) (extension.ProviderWiring, error) {
	return wirePiFamily(l, true)
}

// wirePiFamily registers the provider in pi or omp through the board's
// extension. The model rides the command line as "<provider>/<model>"
// (--model), which the launch has already put there.
//
// A model registered by an extension is taken as written, with none of the
// defaults models.json gets, so each carries every field pi reads (pi 1.5
// fails on a model with no input list). The key is named the way each CLI
// expands it: pi reads "$VAR", omp an environment variable's bare name; each
// sends the other's spelling to the endpoint as the key itself.
func wirePiFamily(l extension.ProviderLaunch, omp bool) (extension.ProviderWiring, error) {
	base := l.Provider.BaseURL
	if l.Provider.Wire != extension.WireAnthropic {
		// pi's Anthropic client adds /v1 itself; its OpenAI ones do not.
		base = v1(base)
	}
	models := make([]map[string]any, 0, len(l.Provider.Models))
	for _, model := range l.Provider.Models {
		models = append(models, piModel(model, l.Provider.Wire, l.Provider.ModelInfo[model]))
	}
	cfg := map[string]any{
		"name":    l.Provider.Name,
		"baseUrl": base,
		"api":     piAPIs[l.Provider.Wire],
		"models":  models,
	}
	if keyOf(l) != "" {
		cfg["apiKey"] = "$" + extension.ProviderKeyEnv
		if omp {
			cfg["apiKey"] = extension.ProviderKeyEnv
		}
	}
	headers := maps.Clone(withTracking(l.Provider.Headers, l))
	if omp && l.SessionID != "" && !hasHeader(headers, SessionHeader) {
		// omp has no before_provider_headers for the extension to send the
		// conversation's id from, and sends none of its own on the Responses
		// wire, so the board's session id goes in as a static header.
		if headers == nil {
			headers = map[string]string{}
		}
		headers[SessionHeader] = l.SessionID
	}
	if len(headers) > 0 {
		cfg["headers"] = headers
	}
	data, err := json.Marshal(map[string]any{"name": l.Provider.Name, "config": cfg})
	if err != nil {
		return extension.ProviderWiring{}, err
	}
	return extension.ProviderWiring{Env: map[string]string{PiProviderEnv: string(data)}}, nil
}

// piModel is a model entry as pi and omp read one from an extension. What
// the profile's model_info says about the model wins; the rest is what the
// wire implies: the Anthropic wire carries Claude models, which take images,
// think and hold 200k tokens; another wire's models get pi's own defaults
// for a custom model, text only. A guess is wrong for some models (a GPT
// model on Responses reasons), which is what model_info is for.
func piModel(id, wire string, info extension.ModelInfo) map[string]any {
	model := map[string]any{
		"id":            id,
		"name":          id,
		"reasoning":     false,
		"input":         []string{"text"},
		"cost":          map[string]float64{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
		"contextWindow": 128000,
		"maxTokens":     16384,
	}
	if wire == extension.WireAnthropic {
		model["reasoning"] = true
		model["input"] = []string{"text", "image"}
		model["contextWindow"] = 200000
		model["maxTokens"] = 32000
	}
	if info.Reasoning != nil {
		model["reasoning"] = *info.Reasoning
	}
	if info.Images != nil {
		model["input"] = []string{"text"}
		if *info.Images {
			model["input"] = []string{"text", "image"}
		}
	}
	if info.ContextWindow > 0 {
		model["contextWindow"] = info.ContextWindow
	}
	if info.MaxTokens > 0 {
		model["maxTokens"] = info.MaxTokens
	}
	return model
}
