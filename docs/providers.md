# Providers

A provider is a model endpoint a session's agent CLI talks to instead of its
own login: a proxy, a gateway, or any API that speaks one of the wire formats
below. A board with no providers configured launches every session exactly as
before.

## Configure one

```toml
[providers.proxy]
description = "the team's model proxy"
wire = "anthropic"                 # anthropic | responses | chat
base_url = "https://models.example.com"   # the root, without /v1
key_command = "my-proxy-key"       # prints the key; or key_env = "PROXY_KEY"
models = ["claude-opus-5-5", "claude-sonnet-5-5"]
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
- `models` are the names the endpoint serves. A launch that names no model
  runs on the first.
- `popular_models = true` says the endpoint ranks its models by use, for the
  new-session form's default (below).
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

The form's model row offers the models of the provider the session will run
on (the row's choice, or the tool block's `provider` on the default): left and
right step through them after the provider's default, its first. A name typed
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

### The form's default model and effort

The new-session form preselects a model, and for a CLI that takes a reasoning
level an effort, in this order:

1. what the operator picks or types in the row;
2. the tool block's own `default_model` and `default_effort`;
3. the provider's most used model and its usual effort, when the provider
   ranks its models (below);
4. a fallback: `claude-opus-5-5` at `medium` for claude, and for every other
   CLI no model or effort at all, so it runs on its own default.

A default the session's target does not serve is passed over for the next:
on a provider that lists models it must be one of them, and on the own login
the fallback must be one that login serves (the same rule as leaving a
provider, below). The tool block's own `default_model` is taken on the own
login as written, aliases included. An effort the CLI has no level for is
dropped. So a default can never be what stops a launch. A tool block with no
`model_flag` (and no generated config to carry one) gets no default and no
effort row. A quiet word under the row names where a preselected value came
from: `your default`, `most used` or `default`.

```toml
[tools.claude]
default_model = "claude-sonnet-5-5"
default_effort = "high"
```

| CLI | effort levels | how it is passed |
|---|---|---|
| claude | low, medium, high, xhigh, max | `--effort <level>` |
| codex | minimal, low, medium, high, xhigh | `-c model_reasoning_effort="<level>"` |
| pi, omp | off, minimal, low, medium, high, xhigh, max | `--thinking <level>` |
| opencode | none | its effort is a per-model variant, not a level |

The effort is passed on the launch the form makes. The session row keeps no
copy, so a revive runs at the CLI's own level.

A provider with `popular_models = true` is asked, when the form targets it,
for `GET <base_url>/v1/models/popular?harness=<cli>` with its key and headers.
The answer is
`{"window": "7d", "source": "tenant", "data": [{"id": "...", "effort": "medium", "share": 0.42}]}`,
most used first. The form keeps the models the profile lists, in that order:
the model row steps through them most used first, and the top one is the
default. The request runs in the background with a budget under a second, so
the card opens on the fallback at once and moves to the ranking if it lands
before the operator touches the row. A ranking, or the failure to get one, is
reused for five minutes per provider and CLI.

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
it.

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
| opencode | all three | a `provider.<name>` block in `OPENCODE_CONFIG_CONTENT` (merged into one the operator exports), with the AI SDK package for the wire, `baseURL=<root>/v1`, `apiKey={env:GATE_INBOX_PROVIDER_KEY}`, and `model=<name>/<model>`. The session gets an opencode server of its own, since the shared one never sees a session's environment. opencode sends its own session id |
| pi, omp | all three | the board's pi extension calls `pi.registerProvider` with a models.json-shaped entry from `GATE_INBOX_PI_PROVIDER` (`apiKey` `$GATE_INBOX_PROVIDER_KEY`), and the launch runs `--model <name>/<model>`. The operator's own `models.json`, logins and settings are untouched. pi sends no session id on the Anthropic wire, so the extension adds the conversation's id as `x-session-id` (`before_provider_headers`); omp has no such hook, so its provider carries the board's session id as a static `X-Session-ID` |

Every session on a provider also carries `GATE_INBOX_PROVIDER` (the
provider's name) and `GATE_INBOX_PROVIDER_KEY` (its key).

A session on a provider that launches another (`create_session`, `gate-inbox
spawn`) passes none of this on: the child gets its own provider's wiring, or
none. A claude child with no provider of a claude parent on one also starts
without an `ANTHROPIC_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN` the operator's
shell exported, since the parent's wiring withheld both; it uses Claude Code's
stored login instead.

## For a build: the extension API

Three optional interfaces, all in the public `extension` package
(`extension/provider.go`):

- **`DefaultProviderChooser`**, implemented by an extension:
  `DefaultProvider(ctx, ProviderRequest) (string, error)` names the provider
  for a launch that names none, when its tool block sets none. Return `""` for
  the CLI's own login. Two enabled choosers are refused. Use it when the
  default depends on something only the extension knows, such as its own
  on/off setting; a fixed default is just `provider = "..."` in the build's
  config defaults.
- **`ProviderKeeper`**, implemented by an extension:
  `KeepProvider(ctx, ProviderRequest, provider) bool` says whether a session
  saved on `provider` may relaunch there (revive, restart, migrate; a
  replacement chooses its provider afresh, as a new launch does).
  Return `false` when the session cannot run there now: the build's routing is
  off, its key cannot be read, its endpoint is down. Return `true` for a
  provider the extension did not hand out. It is asked even while its
  extension is switched off or its config section was refused, because that
  is when its sessions have to come off its providers; one whose `Configure`
  failed should answer `false` for its own. A keeper that also implements **`ProviderKeySource`**
  (`ProviderKey(ctx, provider) (string, bool)`) hands over the keys it already
  holds. The core asks it before the profile's `key_command` or `key_env` and
  puts the key only in the launching session's environment, never the
  board's.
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
