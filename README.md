<!-- Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE. -->

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/wordmark-dark.svg">
    <img alt="gate-inbox" src="docs/brand/wordmark-light.svg" width="360">
  </picture>
</p>

<p align="center">
  One priority queue for every coding agent waiting on you. Answer one, and the next comes up on its own.
</p>

![Triage handing off questions and finished work, with each answer advancing the queue](docs/demo/triage.gif)

<p align="center"><em><code>ctrl+i</code> opens the queue at its head. Each answer hands that session back to its agent and brings up the next.</em></p>

Gate Inbox turns the coding agents on your machine into one queue. Every session that needs you, whether
it is stopped on a question, finished, or idle, is lined up by priority and state. `ctrl+i` opens
the head of the queue, and answering it advances to the next one, so you work through the queue
without picking the next session or hunting through terminal tabs. Mark a session urgent, high, medium or
low with `ctrl+p` and it moves to that place in the queue.

Claude Code, Codex, OpenCode v2 and Google's Antigravity CLI (`agy`) work out of the box and run
side by side, each in its own tmux session. Any other CLI can be added as a `[tools.<name>]` block in the config.

It is a thin layer over the CLIs you already have. Each session launches your installed tool as-is,
so your login, config files, MCP servers and every feature the tool ships carry over unchanged.
Gate Inbox reads the panes; it does not sit between you and the model.

## Your first 5 minutes

1. **Install.** You need tmux 3.1+, git and at least one agent CLI (Claude Code, Codex,
   OpenCode or Antigravity's `agy`). Then run `go install github.com/usestring/gate-inbox@latest`, or see
   [Install](#install) below.
2. **Start it.** Run `gate-inbox`, inside tmux or outside it. The welcome card lists which of your
   agent CLIs are ready, the five keys that matter, and any agents you already have running in
   tmux. `ctrl+n` on the card starts your first session.
3. **Agents you already had.** Anything you started by hand in tmux shows up on the board as-is,
   and stays where it is: the board never ends your process unasked. `ctrl+alt+a` on its row (or on the
   toast that names a pane started while the board is up) brings it in: once it is idle, it is
   relaunched on the same conversation as a board session. `ctrl+o` leaves it off the board. What a
   pane kept as-is misses is [below](#kept-as-is-or-relaunched); settings (`ctrl+s`) has "outside
   panes" to take them over once idle without asking.
4. **The loop.** `ctrl+n` starts an agent, `ctrl+p` sets its priority, `ctrl+i` works through the queue
   of everything waiting on you, `enter` focuses one session, `ctrl+q` comes back to the list, and
   `ctrl+h` shows every key.
5. **Leaving and coming back.** `ctrl+alt+q` quits and the agents keep running. When you start it again,
   the board offers back only the sessions that *died* (a reboot, tmux restarting, a crash),
   never the ones you ended yourself. [Stop using it](#stop-using-it) covers stopping for good.

### Kept as-is or relaunched?

| An agent pane you started by hand, kept as-is (the default)... | Brought into the board (`ctrl+alt+a`), it... |
|---|---|
| keeps running where it is, in its own window | is ended once idle and resumed on the same conversation as a board session |
| gets the board's MCP tools (spawn, message, tasks) through the relay the board registers in your Claude Code user config (Claude Code only; other CLIs get none) | gets them |
| is reached by other sessions and the CLI from its row (`send`, `read`, `wait`, `kill`, and `answer` from the session that tracks it) | is reached the same way |
| reports status through the hooks the board registers in your Claude Code user settings (Claude Code only) | reports status through the hooks it is launched with |
| lacks the `GATE_INBOX_*` environment, extension settings and a fresh account token | gets all three |
| can't be forked, migrated, restarted or revived without a conversation id | can, on its own conversation |
| gets the back-to-board keys when the board attaches it (`ctrl+a`), not its title and colours | gets them all |
| keeps the flags and `--model` it was started with | is started from your config, so it doesn't keep them |

## Install

Gate Inbox runs on Linux and macOS, and on Windows inside WSL2. It needs **tmux 3.1+** and **git**
on `PATH`, plus at least one agent CLI; on Linux, launching any CLI other than Claude Code also
needs **bubblewrap** (`bwrap`). Building needs **Go 1.27.2+**.

```bash
git clone https://github.com/usestring/gate-inbox.git
cd gate-inbox
go build -o gate-inbox .
```

Or `go install github.com/usestring/gate-inbox@latest`, which puts `gate-inbox` in
`$(go env GOPATH)/bin`. [`docs/install.md`](docs/install.md) covers optional dependencies, WSL and
updating.

## Quick start

```bash
gate-inbox
```

1. `ctrl+n` asks which agent, then starts it in the group under the cursor and focuses it. Type the task.
2. `ctrl+q` goes back to the list. Each row shows its status as the agent works.
3. `ctrl+i` opens the queue at its head: higher priority first, with questions first within each tier.
4. Answer it. The queue advances to the next one on its own.
5. `ctrl+h` shows every key for the current screen, and `ctrl+s` opens settings.

Sessions live in tmux, so quitting the board leaves them running. Start `gate-inbox` again and it
picks them back up.

## The core loop

![Spawning two agents, watching their status, then answering the one that is waiting from the queue](docs/demo/core-loop.gif)

<p align="center"><em>Spawn two agents, watch their status, and answer the one waiting from the queue.</em></p>

**Spawn.** `ctrl+n` asks which agent and starts a session in the selected group. `ctrl+j` is the
quick key: it starts the agent **new session agent** in settings names (last used, default tool or
auto) without asking, and asks only while that setting is on ask. Unset, it is auto where the
build can choose an agent and ask elsewhere. `ctrl+alt+n` opens the full form
(tool, name, directory, first prompt, group). Agents name their own sessions after the task.

**Reuse prompts (experimental).** Enable **Prompt suggestions** under Settings → Experimental
(default off). In the New Session form's prompt field, matching suggestions appear as you type.
`ctrl+n` / `ctrl+p` choose among them and `ctrl+y` inserts the chosen text for editing;
accepting does not launch the session. Suggestions come from the newest 16 MiB of each CLI's
submission log within the past 30 days. A whole prompt or a line in a multi-line prompt must occur
at least four times to qualify. Counting ignores case and repeated whitespace, and each submission
counts once per candidate. The logs are reread in the background every minute. Gate Inbox matches
prompts against history locally. Enable **Auto Suggest** as well to rank those matches with the selected
classifier. The hotkey-only snippet menu is unchanged.

**See status.** Every row shows whether its agent is working, waiting on you, finished or idle,
read from the pane itself. The preview beside the list shows the conversation as **You** and
**Assistant** messages. While a session is working, a bounded **Live output** section also shows
its latest terminal activity, including text the CLI has not saved yet. Older message groups shorten
to four lines; the newest stays full, hovering expands an older group, and F3 toggles the preview's
detail. Focus mode uses the terminal by default; F3 switches between conversation and terminal and
remembers the choice, and the conversation mirrors the prompt and input, so an idle or waiting session
is read, scrolled and answered there with its dialog drawn under the shortened turns. Shell sessions
always show the terminal. `ctrl+w` filters the list
to what needs attention, and `ctrl+f` searches names, titles, groups, statuses and what the sessions have said.

**Work the queue.** `ctrl+i` flattens the group under the cursor into one queue and opens its head.
A higher priority goes ahead of a lower one. By default, within the same tier, a question
goes ahead of a finished session, which goes ahead of an idle one. Sessions still working wait below
everything ready for you. Picking an option in a dialog, or sending a reply, hands that session back to its agent and
advances the queue to the next one. A session that becomes ready while you work joins the queue in
place, and when the group is empty the queue widens to the rest of the board. `ctrl+.` hands a
session over and moves on without answering it; it returns after the rest of the queue. Restarting
triage clears that order. `ctrl+q` is the way out and stops the drain, and `ctrl+\` stops it from
anywhere. `alt+\` puts the list away for full-width work, and `alt+,`
hides the key hints. `triage order` in Settings chooses how to order work within a tier or
limits handoffs to questions. [`docs/usage.md`](docs/usage.md#walking-the-queue) has the full ordering.

**Set priority.** `ctrl+p` steps a session or group through high, low and none, from the
list or from inside the session. `priority tiers` in Settings picks up to three tiers above the
default and up to three below; the default is one above (high) and one below (low). `ctrl+m` mutes a session to keep it out of the queue.

**Switch subscriptions or agents.** Select a session and press `alt+a` to switch its subscription,
or `ctrl+t` to move its conversation to another CLI. When a session hits a usage limit and a
build extension routes its accounts, that extension moves it to another subscription in the
background, whichever session is selected, and the card offers only the other CLIs. Otherwise the selected session's card defaults to
another subscription of the same CLI, then offers the other configured CLIs (Codex, OpenCode and
the rest) and leaving it for later; `[board] offer_cli_on_limit = false` limits it to the
subscription. Each move opens its review card before starting
anything. Dismissing the offer keeps it closed for that limit; the shortcuts remain available. On macOS, `alt` is Option.

**Focus.** `enter` focuses a session in place: keys go to the agent while the list stays beside
it, and `ctrl+q` comes back. `alt+\` hides the list so the pane gets the full width, and
`alt+pgup` / `alt+end` scroll back through its output and return to the live bottom. `ctrl+z`
opens the hotkey menu, which sends one of your snippets to the selected session without focusing it; a
lettered snippet also sends on `option+<key>` in one press, no menu. `ctrl+alt+t` opens a shell tab under the
selected agent for builds and one-off commands.

![Focusing a session full-width, typing a three-line instruction, watching the agent answer, and scrolling back through the reply](docs/demo/focus.gif)

<p align="center"><em>Focus a session, give it the full width, type a multi-line instruction, scroll back through the reply, and <code>ctrl+q</code> out.</em></p>

| Key | Action |
|-----|--------|
| `ctrl+n` / `ctrl+j` / `ctrl+alt+n` | New session: asking which agent, starting the one settings names, or with the full form; also from the Reviews queue |
| `ctrl+]` | Switch between Sessions and Reviews, or move keyboard focus between the queues when both are visible |
| `ctrl+alt+]` | Show the Sessions and Reviews queues together, and triage them as one queue by priority, or return to one queue |
| `ctrl+alt+y` | Approvals: every session waiting on an Approval question, answered together |
| `ctrl+z` | Hotkey menu: send a snippet from the list or a focused session |
| `enter` | Focus the session; `ctrl+q` returns to the list |
| `ctrl+i` | Triage queue; `\` hides the list for a full-width drain |
| `ctrl+w` | Show only what needs attention |
| `ctrl+y` | Show only one CLI's sessions, cycling through the harnesses on the board |
| `ctrl+f` | Fuzzy search; `tab` in the field toggles title-only, `esc` closes the field, deleting the text clears it |
| `ctrl+p` | Priority tier for a session or group; each press steps high → low → none on the default scale (`priority tiers` in Settings allows up to +3 / -3). `ctrl+p` also works from a focused session, and the row flashes its new tier. On a review it sets that pull request's own tier |
| `ctrl+m` | Mute / unmute: keep a session out of triage until unmuted; the row reads `muted` |
| `ctrl+alt+z` | Snooze (experimental; turn on Timed snooze in Settings → Experimental features): mute for 1h, 4h, a day, then off; it comes back then, or sooner if it asks or errors |
| `ctrl+alt+j` / `ctrl+alt+x` | Run now / cancel a session's scheduled follow-up (experimental; turn on Scheduled follow-ups in Settings → Experimental features) |
| `ctrl+t` / `alt+a` | Move the conversation to another CLI / switch its subscription |
| `ctrl+alt+t` | Shell tab under the selected agent |
| `ctrl+x` / `ctrl+r` | Kill a session to free its RAM / revive it on its own conversation |
| `ctrl+k` | Quick actions: type what you want, `enter` runs it, and each row shows its key |
| `ctrl+h` / `ctrl+s` | Key map for the current screen / settings |

Priority defaults to 0 with no marker. Positive levels use green `▲`, `▲▲`, and `▲▲▲`; the negative level (-1) uses a red `▼`. Set a level with `gate-inbox priority <level>` using a number from -1 to 3 or its tier name.

Every binding is a default, and `ctrl+h` is where you rebind one. [`docs/usage.md`](docs/usage.md) is
the complete reference.

## Agents working with agents

Every MCP-capable session launches with the Gate Inbox MCP server, so an agent can list the other
sessions, spawn a child, send it a message, read its screen and wait for it to finish. The same
actions are `gate-inbox` subcommands for a shell inside any session (`gate-inbox help`). A spawned
child is filed under its parent, folded behind the parent's count until the step-in arrow opens it, and its questions go to the parent first.

## Configuration

Config lives in the board's store, `state.db`, in `~/.config/gate-inbox` on Linux and
`~/Library/Application Support/gate-inbox` on macOS. Only the settings you change from the
defaults are kept, so a default a later release changes reaches you, and a value you chose stays
yours. `gate-inbox config set <key> <value>`, `unset`, `get` and `edit` read and change it, and
every change can be undone with `gate-inbox config revert`. `GATE_INBOX_HOME` points the board at
another directory, which then holds the store and the logs.

Releases before this one kept the config in `config.toml`. The first start of this release
imports it, keeping only what differs from the defaults, and writes a report beside it. The file
stays where it is for sessions still running an older build, and this release no longer reads it;
[Where config lives](docs/configuration.md#where-config-lives) covers the move and how to go
back.

Adding a CLI takes a tool block with the patterns its pane shows in each state, which
`gate-inbox config edit` opens your settings in:

```toml
[tools.mytool]
command = "mytool"
default_status = "idle"
rules = [
  { state = "waiting", pattern = "(?m)^\\s*❯\\s+\\d+\\." },
  { state = "working", pattern = "esc to interrupt" },
]
```

Sessions run on tmux's default server as `gi_*` sessions, and the board never changes a
server-global option. Set `tmux_socket` to keep them on a server of their own.
[`docs/configuration.md`](docs/configuration.md) covers every field: status detection, revive and
fork commands, prompts and MCP registration.

## Sessions on other hosts

Configure SSH workers to browse their agent sessions from the local board. Open **Quick actions**
(`ctrl+k`), search for **Remote sessions**, and press Enter on a running session to use its terminal
in the same window. See [Remote hosts](docs/configuration.md#remote-hosts) for setup.

## Optional integrations

They talk only to services you run or already use.

**Pull requests and tickets.** Gate Inbox finds the pull requests and tickets a session is working
on from its branch and its output, and hangs them under the session with their CI and review state.
GitHub goes through your logged-in `gh` CLI; Linear reads `LINEAR_API_KEY` from the environment.
A missing credential is not a failure: without `LINEAR_API_KEY` tickets are still listed, just
without their state. Either source can be turned off outright, which hides its rows:

```toml
[integrations.github]
enabled = false

[integrations.linear]
enabled = false
```

**Try the review queue without GitHub.** `gate-inbox demo reviews` opens the real board on a
scratch home with three synthetic review asks, a canned `gh` and a scripted review CLI. Press
`ctrl+alt+p` to fetch, fill the review batch and prepare its briefings, `enter` to open the selected review's
page (why, brief and diff), `s` for its chat, and `ctrl+k` for its Quick Actions. Nothing reaches GitHub, a model or an account, and the scratch board is deleted
when the demo exits unless `--keep` is passed.

**Run a second board.** `gate-inbox --instance <name>` starts a board beside the main one, with its
own home, tmux server, state and review queue. The first board keeps running. See
[the second-board section](docs/usage.md#a-second-board).

**PR custody for automation.** A confirmed replacement or account migration hands the original
session's recorded pull requests to its successor. The original records remain, and ordinary
restarts keep the same identity. Parallel migrations do not transfer custody until completed.

`gate-inbox pr-owner https://github.com/owner/repo/pull/1 --json` returns `status` as `owned`,
`none`, or `ambiguous`, with a lowercase `url`. An owned result has a flat `session_id`;
an ambiguous result lists `session_ids`. Only recorded creation evidence and explicit handoffs
count. The recipient must be a live, nonarchived agent. Broken lineage and an unavailable board
are errors, never evidence that nobody owns the PR. GitHub owner/repository casing is ignored.

To queue feedback, use `gate-inbox pr-feedback <url> --event-key <key>
--expect-session-id <id> --message-file <path> --json`. Keys contain 1–128 letters, digits,
underscores or hyphens; files contain 1–8000 bytes of UTF-8 text. The response contains `status`
(`accepted` or `duplicate`), a positive integer `message_id`, `session_id`, `url`, and `event_key`.
A new acceptance atomically checks the resolved owner and queues an ordinary noninterrupting
system message. Approval and input guards still govern delivery. It never revives a session.

Retry the same key and exact file after an uncertain response. Reusing a key for different
content or another PR fails. Receipts survive restarts and handoffs; a duplicate reports the
message's current recipient while its inbox row exists, otherwise its original accepted recipient.
Acceptance does not promise delivery. Pending messages follow committed handoffs once; migration
leaves messages already being delivered with the source. Receipts remain in the existing settings
store without expiry so an old retry cannot silently enqueue again. A changed or ambiguous owner
refuses new feedback; callers should defer on errors rather than infer permission to start work.

Pages a session publishes hang under it too, below its pull requests and tickets. The board reads
Claude artifacts from Claude Code's own `Artifact` tool itself, and only those the session's own
publish call returned: a page it merely linked does not count. Pages hosted elsewhere arrive from
an extension, which attaches them when its tool publishes one (see **Extensions**), or from a host
you configure. Either way the page is kept in the state database, so it survives a restart.
Opening the row opens the page.

To have the board read pages a session publishes to a host of your own from its shell, such as a
self-hosted artifact server's CLI, add the host to `config.toml`:

```toml
[[work.artifact_hosts]]
name = "pages"                         # a label; namespaces the id below
publish = 'pagectl (pages )?publish'   # a shell command that publishes
url = 'https://pages\.example\.com/review\?artifact=(?P<id>[A-Za-z0-9_]+)[^\s"]*'
title = '"name":\s*"([^"]+)"'          # optional: the title, in the result
```

A Claude Code Bash call, a Codex shell call or an OpenCode shell call whose command matches
`publish` is a publish. Every address that call's own result prints that matches `url` is a page
the session published. The same address printed by any other command, or written in a message,
is not, nor is a Codex publish whose output only comes back through a later poll. A group named
`id` in `url` is the page's identity, so a new version published at a new address replaces the old
address on the one row. Without it, the address is the identity. The title comes from `title`'s
first group when it matches the result, otherwise from the identity or the address.

When the link you want to open carries nothing stable, such as a per-version content address, set
`id`, a pattern whose first group, read from the same result, is the page's identity. It takes the
place of `url`'s `id` group; a result it does not match falls back to that group, then to the
address:

```toml
[[work.artifact_hosts]]
name = "pages"
publish = 'pagectl (pages )?publish'
url = 'https://[a-z0-9-]+\.content\.example\.com/'   # the per-version link the row opens
id = '/review\?artifact=([A-Za-z0-9_]+)'               # the page, from another link in the result
title = '"name":\s*"([^"]+)"'
```

Each of `publish` and `url` must contain some plain, case-sensitive text that every match contains,
such as the command or host name: the indexer skips transcripts without it unread. A pattern that
does not compile or has no such text stops the config from loading, with the entry and field
named. With no hosts, which is the default, only the two sources above are read. The history
index takes hosts when the board starts.

A page a child session publishes also hangs under the session that spawned it, and under that
one's spawner, up to a session nobody spawned. The page is stored on each of those rows when it is
published, so it stays there after the child is archived, and a migrated or handed-off session
keeps it. It is tagged with the child that published it until the child's row is deleted. A
republish updates the one row on each. A detached spawn's pages stay its own.

**Remote inbox.** `gate-inbox inbox serve` takes a text message over HTTP, such as dictation from
a phone's Shortcut, and starts a router session on the board for it. It binds loopback, and is meant
to be reached only over a private network such as Tailscale serve, with one token per client.
[`docs/remote-inbox.md`](docs/remote-inbox.md) covers setup, security and an iPhone Action button
recipe.

**Extensions.** Extensions are Go code compiled into the binary against the public `extension`
package; the `app` package runs the board with whichever extensions a build carries. This build
carries none, so an `[extensions.artifacts]` section left from an earlier version is ignored. A build
of your own lists its extensions in `app.Options`. A section an extension refuses switches off that
extension alone, and a section no extension in the build owns is ignored; the board's `ctrl+h` key map and
each session's MCP instructions say which and why. A disabled extension that has a say in
which sessions spawn fails closed: every spawn it would have been asked about is refused, with the
reason, until its section is fixed.

An extension whose tool publishes something can put it among the calling session's work rows with
`extension.AttachWork(ctx, session.Host, extension.WorkItem{Kind: extension.WorkArtifact, ID: id,
Title: title, URL: url})`. Attaching the same `ID` again replaces that row's title and address, so
a republish does not add a second one. The sessions tracking the caller get the same row. A Host
that cannot attach work, such as a test fake, returns `extension.ErrWorkUnsupported`.

An extension's tools are served on the `admin` MCP profile, so a child session, which launches with
the `core` profile alone (see [`docs/usage.md`](docs/usage.md#mcp-how-agents-discover-these-commands)),
never sees them. A tool a child needs for its own task, such as one that publishes what it made,
opts in with `extension.AddTool(r, tool, handler, extension.InCoreProfile())`. Then `core` serves it
and `admin` does not, so the two side by side still serve each tool once. It stays deferred like
every extension tool, and the core server's instructions do not name it, so its description has to
say what it is for. Every child pays for its name, so opt in only what a child's task needs.

### Skill priority hook

Claude Code can rank a session from an optional skill frontmatter field:

```yaml
gate-inbox-priority: high
```

The accepted tiers are `urgent`, `high`, `medium`, `low`, `lower` and `lowest`; the board shows a
tier past its configured scale at the scale's edge. The last invoked skill with a tier
wins. The hook reads skills from `$CLAUDE_PROJECT_DIR/skills` first, then
`${CLAUDE_CONFIG_DIR:-$HOME/.claude}/skills`. It runs for the `Skill` tool and a prompt beginning
with `/<skill>`. Skills without a valid tier leave priority unchanged.

The reusable hook lives in [`hooks/skill-gate-inbox-priority.sh`](hooks/skill-gate-inbox-priority.sh).
It needs Bash and `jq`, and a session launched by Gate Inbox (`GATE_INBOX_BIN`, or
`AGENT_MANAGER_BIN` for older launchers). Without a board binary it exits successfully without
changing anything. A launcher that owns the session's tier can set `GATE_INBOX_PRIORITY_LOCKED=1`
to keep skills from replacing it.

To use it in another project, link to your Gate Inbox checkout instead of copying the script.
From that project's root, with Gate Inbox checked out in a sibling directory:

```bash
mkdir -p hooks
ln -s ../../gate-inbox/hooks/skill-gate-inbox-priority.sh hooks/skill-gate-inbox-priority.sh
```

Keep that checkout available at the linked path. Merge these entries into the project's
`.claude/settings.json` hooks, preserving any existing registrations:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Skill",
        "hooks": [{"type": "command", "command": "bash \"$CLAUDE_PROJECT_DIR/hooks/skill-gate-inbox-priority.sh\""}]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [{"type": "command", "command": "bash \"$CLAUDE_PROJECT_DIR/hooks/skill-gate-inbox-priority.sh\""}]
      }
    ]
  }
}
```

Run `bash hooks/skill-gate-inbox-priority.test.sh` from the Gate Inbox checkout to test the hook.

## Experimental features

Gate Inbox uses TypeSafe's Jev as the default classifier for the features below. Add a Jev API
key under Settings → Classifier, then set the features you want under Settings → Experimental.
You can also select Clef as the classifier. The finish check and smart copy ship on and do nothing
without a key; with one, the board says once where session text goes before the finish check
sends any, and smart copy sends only when you press its key.

- **Finish check.** The selected classifier compares a Claude Code session's opening request
  with its end state. It reports high-confidence completions and can resume aligned work blocked
  by missing Chrome access. [Collection mode](docs/configuration.md) saves predicted completions
  locally for verification.
- **Auto Suggest.** Jev ranks earlier prompts from an existing session against the recent
  conversation to suggest a next reply. With **Prompt suggestions** also enabled, Jev ranks
  matching prompts from local history against the draft in the New Session form. You can edit
  the suggestion before sending it.
- **Reply alternatives.** The Respond menu drafts two replies to a finished turn using
  recent conversation and the local Ollama model `gemma3:4b`. Run Ollama on its default
  loopback address with the model installed. Use the displayed Alt shortcuts to insert a
  draft for editing. Triage generates drafts for upcoming turns when time allows.
  **Wait for replies in triage** is on by default and allows a brief wait for drafts
  already generating.
- **Smart copy.** When you press the copy key, Jev identifies commands, links, or values the agent
  left for you in its latest reply. A separate run key lets you run a selected one-line command
  in the session.

See the [usage guide](docs/usage.md#hotkey-menu) for the controls and what text each feature sends
to the classifier.

## Development

```bash
go build -o gate-inbox .
scripts/ci-test.sh       # the test suite exactly as CI runs it
```

[`CONTRIBUTING.md`](CONTRIBUTING.md) covers sending a change, and [`SECURITY.md`](SECURITY.md) how
to report a vulnerability privately. The recordings above come from `tools/demo/record.sh`, which
drives [vhs](https://github.com/charmbracelet/vhs) against a throwaway board whose sessions run a
scripted stand-in CLI, so no model or account is involved.

## License and provenance

[Apache-2.0](LICENSE). Gate Inbox is derived from an Apache-2.0 upstream project, where its
session model, tmux passthrough and TUI began. [`NOTICE`](NOTICE) names that project, its authors
and the commit this fork started from. [`LICENSES/MODIFIED-FILES.txt`](LICENSES/MODIFIED-FILES.txt)
lists the files changed since, and [`LICENSES/THIRD-PARTY.md`](LICENSES/THIRD-PARTY.md) covers
third-party licences.

## Stop using it

**Quit.** `ctrl+alt+q` quits the board. Its agents keep running in tmux as `gi_<id>` sessions and are
picked back up next time.

**Stop every agent.** `gate-inbox park` ends every live agent the board started and records the
set. It runs from any shell, and `--dry-run` prints the plan first. Park reads every session's
state before it stops any of them: a session that was mid-turn, starting, or waiting on a
background shell, and every session tracking one of those up to its root, has work in flight. The
rest (idle, finished, asking you something, stopped on a limit) is dormant. With `hibernate_after`
set, a session that hibernation would already take is hibernated instead of parked: it stays on the
board, marked `◓ hibernating` rather than dead, and wakes on its conversation when a message
arrives for it or you enter it, rather than coming back with the rest. `gate-inbox unpark`
brings every parked session back on its conversation, parents before their children: the work in
flight first, telling only the ones stopped mid-turn to continue, then the dormant ones with nothing
sent, so they cost no tokens. Each relaunch waits its turn in the shared relaunch queue (see
`[relaunch]` in [configuration](docs/configuration.md)), so a reboot's worth of agents comes back
one at a time rather than at once. A board that starts on a host rebooted since the park runs the
unpark by itself after about 20 seconds. Sending to a session still waiting its turn brings it back
straight away and types your message in once it is at its prompt. A single one, from your own shell:
`gate-inbox archive <id>` ends it and files it away with every session it spawned, as the board's
archive key does, and `archive --restore <id>` brings the row back within 7 days.
`gate-inbox sessions --json --conversation-ids` lists the ids from there. Inside a session,
`gate-inbox kill <id>` stops one and keeps its row, with the id from `gate-inbox sessions`.
From inside a managed agent session, `gate-inbox stop` ends that
session and preserves its row and conversation for an explicit revive. It records an intentional
stop, so startup recovery does not offer it as a lost session. `gate-inbox stop --archive` also
files the ended row out of the active list, where `archive --restore` can bring it back for 7 days.
`gate-inbox stop --dry-run` verifies the current pane without ending it. Adopted callers with verified pane process ancestry can also stop themselves. A shared Codex host instead receives a fresh `caller_proof_line` first in JSON output, so the caller's ordinary visible tool output supplies the proof automatically. A shared OpenCode host does the same, resolving the row from the calling pane's adoption marker. If the client collapses that line, relay `Gate Inbox stop proof: <caller_proof>` in the calling conversation. An outside worker verifies the fresh proof in the pinned pane before completing the requested action. A proof response means verification is pending; a missing proof times out without stopping or archiving anything. Never type or send the proof into a target pane through another channel.
Shared-daemon callers whose pane cannot be verified refuse shutdown. Other adopted panes can be stopped by id from
another session or the board.

**Carry on in the plain CLI.** In a focused session, `alt+/` copies the agent's own conversation
id. From that session's working directory:

| CLI | Resume |
|---|---|
| Claude Code | `claude --resume <id>` |
| Codex | `codex resume <id>` |
| OpenCode | `opencode --session <id>` |

Without an id, Claude Code and Codex open their own session picker (`claude --resume`,
`codex resume`) so you choose the conversation, and `opencode --continue` picks up the
directory's most recent one.

**Uninstall.**

1. `gate-inbox park`. In Settings (`ctrl+s`), switch "claude code setup" off so the board takes its
   hooks and MCP relay back out of your Claude Code config, run `gate-inbox codex-hooks
   uninstall` to take its hooks out of your Codex config, run `gate-inbox config set
   opencode.setup false` so it takes its plugin out of your OpenCode config, then quit the board with `ctrl+alt+q`.
2. Remove the binary: `rm "$(command -v gate-inbox)"`.
3. Remove the config and state directory. That's `$GATE_INBOX_HOME` if you set it, otherwise
   `~/.config/gate-inbox` on Linux (`$XDG_CONFIG_HOME/gate-inbox` if that's set) and
   `~/Library/Application Support/gate-inbox` on macOS. It holds `state.db` (with your settings), the
   log, key bindings, snippets, hook and MCP registration files, and a copy of the binary under
   `bin/`.
4. Remove the launch scripts and pasted images it left in your temp directory:
   `rm -f "${TMPDIR:-/tmp}"/gi-launch-*.sh` and `rm -rf "${TMPDIR:-/tmp}/gate-inbox-pastes"`.
5. Undo the tmux key bindings it added (`ctrl+q` and `ctrl+\`, plus `alt+o` from older releases,
   which act only inside `gi_*` sessions and adopted panes the board attached), on each tmux
   server it adopted a pane on:
   `tmux unbind-key -n C-q \; unbind-key -n 'C-\' \; unbind-key -n M-o`, or
   restart tmux. If the board didn't exit cleanly, `tmux kill-session -t gi_poll-anchor` removes
   its helper session. If you gave it a private tmux socket, `tmux -L <name> kill-server` does
   all of this at once.

Gate Inbox hands each session it launches its MCP server and hooks on the command line. The
things it keeps in an agent CLI's own configuration are for panes it adopts: hook entries in
`~/.claude/settings.json`, silent outside an adopted pane, the two deny lists there that keep every
Claude Code session out of Gate Inbox's sealing keys (`permissions.deny` and
`sandbox.filesystem.denyRead`, naming only its own `channel-keys` directory), and an MCP server
named `gate-inbox` in `~/.claude.json`; two hook entries in `~/.codex/config.toml`, silent
outside the board's sessions; and a `gate-inbox-<id>.js` plugin in `~/.config/opencode/plugins`,
silent outside an adopted pane; all added automatically. Step 1 removes them, giving back the
settings file as it was, and so do `[claude_code] setup = false`, `[codex] setup = false` and
`[opencode] setup = false` in `config.toml`. Beyond that, `migrate` leaves a
`*.handover.jsonl` file next to the transcript it moved, under `~/.claude/projects` or
`~/.codex/sessions`.

## Credits

Gate Inbox is derived from [agent-manager](https://github.com/YoanWai/agent-manager), licensed
under Apache-2.0. Thank you to Yoan Wai and the agent-manager contributors for the session model,
tmux passthrough and TUI this project grew from. [`NOTICE`](NOTICE) carries the attribution and
the upstream commit this fork started from.
