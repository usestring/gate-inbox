# Providers

A provider is a model endpoint a session's agent CLI talks to instead of its
own login: a proxy, a gateway, or any API that speaks one of the wire formats
below. A board with no providers configured launches every session exactly as
before.

## Configure one

```toml
[providers.proxy]
description = "the team's model proxy"
label = "Team proxy"               # what the new-session box shows
wire = "anthropic"                 # anthropic | responses | chat
base_url = "https://models.example.com"   # the root, without /v1
key_command = "my-proxy-key"       # prints the key; or key_env = "PROXY_KEY"
models = ["claude-opus-5-6", "claude-sonnet-5-5"]
headers = { "X-Team" = "platform" }

[tools.claude]
provider = "proxy"                 # the default for claude sessions
```

- `wire` is the protocol the CLI speaks to the endpoint: `anthropic` (the
  Messages API), `responses` (OpenAI Responses) or `chat` (OpenAI Chat
  Completions).
- `base_url` is the endpoint's root. Each CLI's wiring adds the path its client
  expects (`/v1` for codex, opencode and pi's OpenAI clients).
- The key is read fresh at every launch, from `key_command` when set, else
  from the board's own `key_env`. It goes into the session's environment and is
  never written to a row or a file. With neither, the session gets no key.
- `label` is the name the new-session box and form show for the provider,
  its `[providers.<name>]` name when unset. Profiles that share a label are
  one choice: each CLI is offered the one it can run on. One endpoint split
  into a profile per wire (an Anthropic-wire profile for claude, a
  chat-wire one for opencode) then reads as the one thing it is.
- `models` are the names the endpoint serves. A launch that names no model
  runs on the first, except a launch left to the build's chooser: that one
  runs on the CLI's own configured default where the core can read one --
  `defaultModel` from pi's own `settings.json` (under
  `PI_CODING_AGENT_DIR`, else `~/.pi/agent`), or the `model` in opencode's
  global config (`opencode.jsonc`, else `opencode.json`, under
  `OPENCODE_CONFIG_DIR`, else `$XDG_CONFIG_HOME/opencode`, else
  `~/.config/opencode`) -- when the chosen provider lists it. On opencode,
  an own default naming a model on its own login that the chosen provider
  does not list steps the launch aside to that login with no model pinned,
  so opencode runs on the default its config names rather than on the
  provider's first model; an own default naming a configured provider runs
  on that provider. A provider the launch picks itself still defaults to
  its first model.
- `model_prefix` (opencode only) is a prefix under which the endpoint routes
  any model, such as `"opencode-go/"` for a proxy that forwards every
  `opencode-go/<id>`. With it, an opencode session on the profile runs any
  model, not only those in `models`: opencode asks the endpoint for each one
  as `<model_prefix><model>` (the model's `id` in its provider block), the
  launch's model is added to that block when `models` leaves it out, and the
  endpoint refuses a name it does not serve. `models` is then only what the
  form offers. A model spelt with the prefix (`opencode-go/glm-5`) is the
  profile's `glm-5`, so it runs there rather than making the default step
  aside, and an opencode own default spelt that way runs there too. pi and omp
  still need the model listed.
- `[providers.<name>.model_info."<model>"]` describes a model to the CLIs
  that need more than its name (pi and omp): `reasoning` and `images`
  (booleans), `context_window` and `max_tokens` (tokens). Each field left out
  is guessed from the wire (below).
- The core ships no providers. A build adds its own in its config defaults,
  and an operator writes `provider = "none"` on a tool block in their own file
  to turn off a default the build set, whether the build set it in config or
  through its `DefaultProviderChooser`.

## Choosing one

`create_session`, `gate-inbox spawn --provider` and the board's new-session
form take a provider next to the CLI. The provider a launch runs on is, in
order:

1. the one the launch names; `none` means the CLI's own login;
2. the tool block's `provider` (`none` turns it off; `""` falls through to
   the next step);
3. the build's `DefaultProviderChooser` extension, if it has one;
4. otherwise none: the CLI's own login.

The new-session box (the CLI picker) and the form both ask where a session
runs, for a CLI that can run on a configured provider. The provider row shows
where the launch will run, by label, and the choices under it: each label the
CLI can run on, then `own login`, then any provider the build shows but cannot
run yet, with why. Left and right step through them, and typing on the row
finds one by label or name instead -- providers run to dozens on some
CLIs, and stepping to each is the slow way to one. The default is not a step
of its own: the row opens on what it resolves to, and stepping back onto that
leaves the launch on the default, so the build's chooser still decides and
keeps its fallback. The model row under it offers that provider's models,
its empty choice shown as the default alone -- the CLI's own default, picked
up from its settings at launch, not its first model named on the row; a
provider picked on the row by name still defaults to its first model and
says so. Typing on the model row finds a model the same way. In the box,
tab moves between the agent, provider and model rows, and enter starts what
the rows show. A board with no providers, or a CLI that cannot run on one,
keeps the box and form it had.

The form's model row offers the models of the provider the session will run
on (the row's choice, or the tool block's `provider` on the default): left and
right step through them after the default the launch resolves. A name typed
by hand is still taken. Picking another provider, or another CLI, clears a
model the old provider listed that the new one does not serve (on the own
login, one that login does not serve, as when leaving a provider below). A
default that only the build's chooser settles is shown when the chooser also
implements `extension.DefaultProviderPreviewer`, an I/O-free guess at its
answer: the row offers that provider's models while the provider row stays on
the default, so the launch still asks the chooser and keeps its fallback.
Without a preview the row is free text. Picking the provider by name just to
see its models is not needed, and would give up that fallback.
`list_providers` shows each provider's models.

A chooser that also implements `extension.ProviderQuotaReporter` says how much
quota the route it picks for each CLI has left, as rows (one per window, say).
The system panel shows each CLI's rows as a group of its own after a blank
line, headed by the CLI's name. Each row has a bar drawn and coloured like the
machine meters, or just its words, dimmed, when the row has nothing to
measure. That CLI then drops out of the `subscription` block, since its
sessions spend the route's quota rather than their own login's. A CLI with no
rows keeps its `subscription` line. The board asks every minute, off the event
loop, so the chooser should answer from a cache.

### Default model and effort

The new-session form preselects the tool block's own `default_model` and,
for a CLI that takes a reasoning level, `default_effort`. Without them it
preselects nothing, and the CLI runs on its own default. A row the operator
types into or arrows keeps what they set.

```toml
[tools.claude]
default_model = "claude-sonnet-5-5"
default_effort = "high"
```

A `default_model` the session's provider does not list is dropped, so it can
never be what stops a launch; on the own login it is taken as written,
aliases included. A `default_effort` the CLI has no level for is dropped. A
tool block with no `model_flag` (and no generated config to carry one) gets
no default and no effort row. While a row holds the tool block's default,
the card says `your default` under it.

| CLI | effort levels | how it is passed |
|---|---|---|
| claude | low, medium, high, xhigh, max | `--effort <level>` |
| codex | minimal, low, medium, high, xhigh | `-c model_reasoning_effort="<level>"` |
| pi, omp | off, minimal, low, medium, high, xhigh, max | `--thinking <level>` |
| opencode | none | its effort is a per-model variant, not a level |
| antigravity (agy) | low, medium, high, xhigh, max | `--effort <level>` |

The session keeps the effort picked on the form, and every launch of it
passes that level again, so a revive, a restart, a wake from hibernation and
a fork come back at it. A session nobody picked a level for (the form's row
left on `default`, or a spawn from an agent or the command line) runs at
`default_effort` on every launch, or at the CLI's own level without one. A
level the CLI does not take gives way to `default_effort`, so a migration to
another CLI keeps the level only where that CLI has it.

A level changed inside a session is kept the same way, as if it had been
picked on the form. In Claude Code, `/effort <level>` is kept at once; the
bare `/effort` picker and the effort slider in the bare `/model` picker are
kept once the next turn starts at the new level, so a picker change made
just before the session is stopped, with no turn after it, is not seen.
`/effort auto` drops the kept level, and the session follows
`default_effort` again. A skill's own level, a turn opened by a typed skill,
a subagent's level and a level `CLAUDE_CODE_EFFORT_LEVEL` sets are never
kept, and neither is a session that never changed its level: it keeps
following `default_effort`. This works with `hold_effort = false` too. In
Codex, a level changed with its `/model` picker is kept when the first turn
at the new level ends; Plan mode's own level is not kept. Other CLIs keep a
level changed inside the session only until it is next launched.

A model a session switches to inside itself is kept on it too, and every
later launch comes back on it. In Claude Code that is `/model <name>` or a
pick in the `/model` picker, kept at once as it was asked for, so an alias
such as `opus[1m]` keeps its meaning; picking the default drops the kept
model, and the session follows the CLI's default again. A model Claude Code
fell back to by itself, the model a subagent or a skill runs on, and a
switch while the session waits to go back on a provider it fell off are
never kept. In Codex, a model changed with its `/model` picker is kept when
the first turn on it ends; Plan mode's model is not kept. In OpenCode, a
model picked in its TUI is kept once the next turn starts on it, together
with its provider: a model of a configured profile puts the session on that
profile, and one of OpenCode's own logins (`opencode/...`, `anthropic/...`)
takes it off its profile onto the own login, for good, so no relaunch puts it
back. The profile's key is then no longer read for it, and a subagent's model
is never kept. The first model of a session that was launched with none may
be OpenCode's own default, so it is not kept; a later switch is. This needs
the board's OpenCode plugin (`[opencode] setup`, on by default), and a session
on a server of its own has to have been launched by a board that has this. A
session spawned from it that names no provider, model or account runs where
it now does. A model is kept only when the next launch can start on it: on a
provider that lists its models, one of them; otherwise a Claude model or alias
for Claude Code, and for Codex on its own login a model OpenAI names. A session
that never switched keeps following the default.

The level is put after a launch's extra arguments and restart flags, so an
`--effort` among them gives way to it. Set a session's level on the form, or
every session's with `default_effort`.

A Claude Code skill can name an effort in its frontmatter (`effort: low`),
and Claude Code then runs the rest of the turn that loads it at that level,
even below the one the session runs at. The board's plugin holds every
request of a Claude Code turn at or above the level the turn began at, so a
session keeps the level you picked through the skills it loads. A skill that
names a higher level still raises its turn, and `/effort` still changes the
level later turns begin at. A turn opened by a typed skill (`/name`) is held
at the session's level from the turns before it; a skill typed as a
session's very first prompt sets that first turn's level. To let skills
lower a turn again, turn the hold off in the tool block. A session reads
the setting when it is launched.

```toml
[tools.claude]
hold_effort = false
```

### Model order

A build's extension may order a provider's models for the form
(`extension.ModelOrderer`). The model row then steps through the ones it
names first, in its order, the rest of the profile's list after them, and
says `suggested first`. The order arranges the choices only; it never picks
the model. The board asks in the background and gives up after a second, so
the card opens in the list's own order at once; an extension that is slow,
fails or answers nothing leaves that order, and a build with none never
asks. An answer, or the lack of one, is reused for a minute per provider and
CLI.

When a default provider steps aside for a bare model it does not list, the
launch says so in one line naming the provider and the model: on the board's
status line, in `create_session`'s result, or in the log for a launch an
extension asked for.

On opencode, pi and omp a model that names its provider
(`anthropic/claude-haiku-4-5`) is a choice of that provider. A launch that
names no provider runs on it when it is a configured one the CLI can run on
(`my-proxy/<model>` runs on a profile named `my-proxy`); for any other prefix a
default provider steps aside. So a profile named after one of opencode's own
login providers (`anthropic`, `openai`, `opencode`) takes every launch whose
model carries that prefix; name profiles so they do not collide. A provider
the launch names is refused
against it rather than spelt `<provider>/anthropic/claude-haiku-4-5`. A bare
model the provider does not list in `models` is not sent to it either: a
default provider steps aside for it, and a provider the launch names refuses
it. A profile with a `model_prefix` takes any model on opencode (above).

A session runs on a provider or on a named account, never both. Naming both is
refused, and an explicit account keeps a launch on the account path even when
the tool has a default provider. Switching a session's account
(`switch_account`, the board's account picker) takes it off its provider. A
session keeps its provider across revives and restarts, and a migration keeps
it when the new CLI can run on it, unless the build's `ProviderKeeper` takes
the provider back (below). The session then comes back on the account path, on
the account a new launch would get, and its row is saved there. On the way off, it
keeps the bare model name only when the CLI's own login serves it (a
`claude-` model for claude; `gpt-`, `codex-` or an o-series model for codex).
Any other model only the provider lists, such as a proxy's `glm-5`, is
cleared, and the session runs on the CLI's default. That includes every such
model on opencode, pi and omp: opencode spells its own models
`<provider>/<model>`, and pi and omp resolve a bare name only when exactly one
signed-in provider lists it and exit otherwise, which a `claude-` model, listed
by several of their built-in providers, usually fails. The same holds when the
form offered the models of a default the build's chooser previewed and the
chooser then declines at launch: a model only that provider lists is taken off
it this way. A provider that lists no models says nothing about the name,
so the bare name is kept: an alias such as `opus` is the CLI's own to
resolve.

`list_providers` (`gate-inbox providers`) shows the configured providers,
which ones each CLI can run on, and each CLI's default. A provider whose wire
the CLI does not speak is refused at launch rather than ignored.

## What each CLI gets

| CLI | Wires | Wiring |
|---|---|---|
| claude | anthropic | `ANTHROPIC_BASE_URL`, the key in `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_API_KEY` and `CLAUDE_CODE_OAUTH_TOKEN` withheld, `ENABLE_PROMPT_CACHING_1H=1` (Claude Code asks for the 1-hour cache on its own only on a subscription login), headers in `ANTHROPIC_CUSTOM_HEADERS`. On a model that is not a Claude one, `ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL` and `ANTHROPIC_SMALL_FAST_MODEL` are set to it so background calls ask for nothing the endpoint lacks. Claude Code sends its own session id |
| codex | responses | `-c` overrides: `model_provider=<name>` and a `model_providers.<name>` table with `base_url=<root>/v1`, `wire_api="responses"`, `supports_websockets=false`, `env_key="GATE_INBOX_PROVIDER_KEY"`, and one `env_http_headers` table: the profile's headers by `GATE_INBOX_PROVIDER_HEADER_<n>` variables that hold their values, so no value is in argv, and the board's session id as `X-Session-ID` unless the profile sets that header (codex's own `session-id` comes first where an endpoint reads both) |
| opencode | all three | a `provider.<name>` block in `OPENCODE_CONFIG_CONTENT` (merged into one the operator exports), with the AI SDK package for the wire, `baseURL=<root>/v1`, `apiKey={env:GATE_INBOX_PROVIDER_KEY}`, and `model=<name>/<model>`, the session's starting model. No `enabled_providers` or `disabled_providers` is added, so the attached TUI's model picker offers every model opencode can reach and the operator can switch away from the routed provider mid-session. The session gets an opencode server of its own, since the shared one never sees a session's environment. opencode sends its own session id |
| pi, omp | all three | the board's pi extension calls `pi.registerProvider` with a models.json-shaped entry from `GATE_INBOX_PI_PROVIDER`, and the launch runs `--model <name>/<model>`. The operator's own `models.json`, logins and settings are untouched. pi sends no session id on the Anthropic wire, so the extension adds the conversation's id as `x-session-id` (`before_provider_headers`); omp has no such hook, so its provider carries the board's session id as a static `X-Session-ID`. The key is named the way each CLI expands it: `apiKey` `$GATE_INBOX_PROVIDER_KEY` for pi, the bare `GATE_INBOX_PROVIDER_KEY` for omp. An extension's models get none of models.json's defaults, so each carries `input`, `reasoning`, `cost`, `contextWindow` and `maxTokens`: the profile's `model_info` for the model where it says, and otherwise a guess from the wire: on the Anthropic wire, text and images, reasoning, 200k context and 32k output; on the others, text only at pi's custom-model defaults (128k, 16k) |
| antigravity (agy) | none | nothing: it runs on its own Google login, below |

Every session on a provider also carries `GATE_INBOX_PROVIDER` (the
provider's name) and `GATE_INBOX_PROVIDER_KEY` (its key).

Google's Antigravity CLI (`agy`) gets none of this. It runs on its own
Google login only: it has no harness, so no provider profile can carry it,
and neither a default provider nor a build's proxy or gateway ever takes its
launches. Its effort row still works (`--effort`), keyed by the CLI its
command runs rather than by a harness.

A session on a provider that launches another (`create_session`, `gate-inbox
spawn`) passes none of this on: the child gets its own provider's wiring, or
none. A claude child with no provider of a claude parent on one also starts
without an `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` the operator's
shell exported, since the parent's wiring withheld both; it uses Claude Code's
stored login instead.

### Tracking usage by workload

Nothing about a session is tracked by name unless its launch opts in.
`create_session` takes `track_usage_as` and `gate-inbox spawn` takes
`--track-usage-as`:

> Track this run's CLI Proxy usage under `<id>`. Sends `<id>` in the
> `X-Workload` header; tokens, cost and model are recorded per workload and
> shown on the Usage dashboard under your proxy user, as `<user>-<id>`.
> Without this flag usage is not tracked by workload (session names are only
> hashed).

The name is the recurring job (`raf-every-6h`, `review-pr`), not one run of
it: it is trimmed and lowercased and must match `^[a-z0-9][a-z0-9._-]{0,31}$`,
may not start with `gh-` or look like an email address, and may not be
`other`, `unset` or `invalid`. A name that fails is refused at launch. The
proxy adds the sending key's owner in front of it, so a client never names
whose usage it is.

The value is kept on the session, so a restart, revive, replacement, migration,
fork or move stays tracked under it, and the row wears a `tracked: <id>` badge.
A session launched without the option takes its launching session's workload
(a launch from outside any session takes the `GATE_INBOX_TRACK_USAGE_AS` of the
process that runs it); an empty value drops it. Nothing is ever taken from the
session's name, prompt or skill. A child that would carry a workload starts on
this machine rather than on a worker.

A tracked session carries `GATE_INBOX_TRACK_USAGE_AS` (the workload) and
`GATE_INBOX_TRACK_USAGE_RUN` (the board's session id, which is the run). On a
provider, its CLI sends them as `X-Workload` and `X-Workload-Run` beside the
profile's headers, replacing either if the profile sets it: in
`ANTHROPIC_CUSTOM_HEADERS` for claude, by those two variables' names in
`env_http_headers` for codex, and in the provider's headers for opencode, pi
and omp. An untracked session withholds both variables, so it never passes on
a value from the process that launched it.

## For a build: the extension API

Four optional interfaces, all in the public `extension` package
(`extension/provider.go`):

- **`DefaultProviderChooser`**, implemented by an extension:
  `DefaultProvider(ctx, ProviderRequest) (string, error)` names the provider
  for a launch that names none, when its tool block sets none. Return `""` for
  the CLI's own login. `ProviderRequest.Model` is the bare model the launch
  asked for or, for one that names none, the CLI's own configured default
  where the core reads one (pi's `defaultModel`, opencode's global-config
  `model` with its provider prefix taken off), so a chooser can name the
  profile that serves it. Two enabled choosers are refused. Use it when the
  default depends on something only the extension knows, such as its own
  on/off setting; a fixed default is just `provider = "..."` in the build's
  config defaults. A chooser that also implements
  **`DefaultProviderFallback`**
  (`DefaultProviderFallback(ctx, ProviderRequest) (provider, fallbackFrom string, err error)`)
  is asked that instead, and can say which provider it would have named
  when it returns `""` only because that provider cannot take the launch now
  (its endpoint down, its key unreadable). The new session starts on its own
  login, with a model that login serves, and its row keeps `fallbackFrom` as
  `SessionInfo.FallbackFrom`, exactly as for a session a `ProviderKeeper`
  takes off its provider (below), so it goes back on that provider the same
  way. `fallbackFrom` is ignored when `provider` is not `""`, when it is not
  a configured provider the CLI can run on, and when the launch's model names
  another provider. A launch that names a provider, provider `none`, or a
  named account, or whose tool block sets a provider, never asks the chooser
  and is never marked.
- **`ProviderKeeper`**, implemented by an extension:
  `KeepProvider(ctx, ProviderRequest, provider) bool` says whether a session
  saved on `provider` may relaunch there (revive, restart, migrate; a
  replacement chooses its provider afresh, as a new launch does).
  Return `false` when the session cannot run there now: the build's routing is
  off, its key cannot be read, its endpoint is down. Return `true` for a
  provider the extension did not hand out. It is asked even while its
  extension is switched off or its config section was refused, because that
  is when its sessions have to come off its providers; one whose `Configure`
  failed should answer `false` for its own. A session a keeper takes off its
  provider this way keeps that provider on its row (`SessionInfo.FallbackFrom`),
  and every later relaunch asks the keeper again and puts the session back on
  it once the keeper answers `true`. An extension that learns its provider is
  back can `Relaunch` such sessions at rest to move them sooner. A session the
  operator put on its own login (provider `none`, an account switch) carries no
  marker and is never moved. A keeper that also implements **`ProviderKeySource`**
  (`ProviderKey(ctx, provider) (string, bool)`) hands over the keys it already
  holds. The core asks it before the profile's `key_command` or `key_env` and
  puts the key only in the launching session's environment, never the
  board's.
- **`ProviderOfferer`**, implemented by an extension:
  `ProviderOffer(ProviderOfferRequest) ProviderOffer` says how the box and
  the form offer one of its providers to one CLI. `Hidden` leaves it out, for
  a profile the CLI could reach but should reach through another of the
  build's profiles. `Unavailable` shows it dimmed with that reason, whether or
  not the CLI could run on it, and refuses a launch that names it, for a
  provider that is not ready. It is asked while the form draws, so it answers
  from what the extension already knows, with no I/O. Like
  `ProviderKeeper` it is asked even while its extension is switched off or
  its section was refused, which is when a build hides its providers.
- **`ProviderWirer`**, implemented by a `ToolDriver`: `ProviderWires()` lists
  the wires its CLI speaks, and `WireProvider(ctx, ProviderLaunch)` returns
  the command and environment that point one launch at a provider. A driver
  without it refuses every provider. The key is not passed: it is in the
  session's environment under `extension.ProviderKeyEnv`, and the wiring
  should refer to it there. The wiring may not set the variables the launch
  owns (the session id, the board's executable and home, status and exit
  files).

Provider profiles, keys and model lists are config, not extension code: a
build ships them in its config defaults.
