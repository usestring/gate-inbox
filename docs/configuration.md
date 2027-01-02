<!-- Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE. -->

# Configuration

Settings opens with its filter live. Type to narrow the list by a setting's name or current value; `↑`/`↓` move between the matches, `←`/`→` change the selected value, `enter` runs the row's action (or saves and closes), and `esc` clears the filter before closing Settings.

**Hibernation.** Automatic hibernation is enabled with `hibernate_sensitivity = "balanced"` by default. Settings offers `low`, `balanced`, `high`, and `off`; a saved Settings choice overrides the config. The board uses its existing memory readings and live session statuses to trigger a sweep when the running agent count crosses its memory budget or memory usage crosses the sensitivity threshold. A full sweep also runs every ten minutes as a backstop, including while pressure persists. Each sweep hibernates the oldest eligible resting sessions until it reaches the budget, at most eight at a time: ending an agent also ends its MCP servers and hooks, and ending a whole excess at once loads the host as hard as the pressure it answers. While the pressure holds, a sweep that stopped eight is followed by the next 30 seconds later. Wake-on-message checks still run on every board refresh. Balanced reserves half of RAM for other applications and allows one running agent per GiB of the remainder. That count applies only once memory use is within ten points of the sensitivity's threshold (70% on balanced): below it, any number of resting agents stay running, since stopping them frees memory nothing needs. Low allows twice as many agents and starts reacting at 90% memory pressure; high allows half as many and reacts at 70%, versus balanced's 80%. Under pressure, each pass aims to release roughly a quarter of running agents (at least one). Working sessions, sessions with pending messages or background work, newly resting sessions (under five minutes), the session you are in (open in focus mode, or under the header page triage landed on; a row the cursor only rests on in the list is not), and, while triage is on, the next four sessions it will hand you are protected, and so is a waiting session holding a dialog only the operator can answer or a real draft typed at its prompt: a stop takes those with the process, while a question the session asked lives in the transcript and the relaunch on wake draws it again. A stray word left at the prompt is not treated as somebody's writing -- up to 20 characters in at most two words goes with the process, because retyping it costs less than keeping the agent resident. Missing memory readings disable the sweep. Age alone never triggers automatic hibernation. The older `hibernate_after` option remains available for manual parking.

Config lives in the board's store, `state.db`, in your OS user config dir (`~/Library/Application Support/gate-inbox` on macOS, `~/.config/gate-inbox` on Linux, with `XDG_CONFIG_HOME` honored when set, or `$GATE_INBOX_HOME`). The store keeps only the settings you changed from the defaults; every other setting is read from the build each time, so a default a later release changes reaches you, and a value you chose stays yours. The defaults cover the supported CLIs: Claude Code, Codex, OpenCode v2 and Google's Antigravity CLI (`agy`). Any other CLI can be added as its own `[tools.<name>]` block (below); nothing about it is built in, so its block has to say everything the manager needs to know. [Where config lives](#where-config-lives) has the commands that read and change it.

The settings below are written as `config.toml` keys, the form `gate-inbox config edit` opens them in: `[children]` then `dry_run = true` is the setting `children.dry_run`, which `gate-inbox config set children.dry_run true` sets on its own.

**Providers.** `[providers.<name>]` points a session's CLI at a model endpoint (a proxy or gateway) instead of its own login, chosen per launch or as a tool's default with `[tools.<name>] provider`. None are configured by default, and a board without any launches as before. See [Providers](providers.md).

**Launch accounts.** A session that names no account runs on its CLI's own login. A build can carry an extension that chooses the account instead (`extension.AccountChooserProvider`); Settings then offers **launch accounts**, which switches between the CLI's own login and the extension's choice. A migration never takes an account from its caller: it runs on the extension's choice, or the CLI's own login when the build has none. When no account the extension picks can be used (its secret cannot be read), the launch runs on the CLI's own login, and a spawn or migration says why and that it did: in its result line, and for a spawn also as `warning` in `gate-inbox spawn --json` and `create_session`'s structured result, which leave the field out when nothing fell back. A launch on a worker reports it the same way, and on the board's status bar, when the worker runs a build that sends it back. With **new session agent** set to `auto`, `ctrl+j` asks which CLI to start: an extension that decides it (`extension.ToolDecider`, for a build that keeps that decision outside its account chooser) when the build has one, else the same account-choosing extension. Settings offers `auto` only when one of them can answer, and `ctrl+j` starts the default tool, saying why on the status bar, whenever the answer cannot be used.

Top-level: `poll_interval` (default `"2s"`) sets how often panes are polled for status, preview, and stats. `name_sweep_pace` (default `"3s"`) sets how long the name sweep waits between panes when `[naming] ask = true`. By default, the board uses conversation titles, and you can edit a name or derive one from the conversation using the board shortcuts. `[naming] ask` left unset never asks a session to name itself, even when your prompt is only a link (see [Self-naming sessions](usage.md#self-naming-sessions)). The opt-in sweep starts a turn in each session it asks. `stale_status_after` (default `"2h"`) is how long a session may read `working` or `starting` with its screen unchanged before its row is flagged `stale` and offered up by triage (see [Status](usage.md#status)). `editor` is the command Settings opens the snippets and restart-flags files in, arguments included (`editor = "code -n"`, `editor = "open -a 'Visual Studio Code'"`); it is run directly rather than through a shell, and quotes group an argument carrying a space. Left unset, Gate Inbox falls back to `$GATE_INBOX_EDITOR`, then a GUI editor on `PATH`, then `$VISUAL` / `$EDITOR`, and last a terminal editor on `PATH` (see [Opening the snippets file](usage.md#opening-the-snippets-file)). Nothing here has to be set for the file to open.

`outbox_probe_targets` sets the HTTP endpoints used to detect an outage. By default the board tries `https://api.anthropic.com` and `https://api.openai.com`; any HTTP response from either counts as connected. For a custom provider, replace these with URLs that test connectivity to that provider. A local endpoint such as `http://127.0.0.1:11434` also works. Set `outbox_probe_targets = []` for local-only tools to disable network-based holds, or use `GATE_INBOX_OUTBOX=off`. This setting applies to the whole board; choose targets that represent the tools you run.

`[children]` controls what the board does with sessions an agent spawned. `auto_archive_after` (default `"30m"`) is how long a child whose pane has exited stays on the list when it never reported back, or when its pane went in the middle of a turn (a reboot or a crash), since a message it sent before then may have been an interim update; a child that reported and came to rest before it exited is archived as soon as the report lands. `finished_grace` (default `"10m"`) is how long a *finished* child stays once its spawner has taken the finish in -- the rest notice reached the spawner's prompt, or the spawner ran `read_session` or `wait_for_session` on it after it finished -- before the board archives it through the same teardown as `ctrl+x`, so the archived view (quick actions) finds it and `u` restores it for the 7-day retention window. A finished child that hibernation stopped is archived on the same terms. A child that is waiting, working, errored, dead without having finished, adopted, spawned with `keep`, or still has live children of its own is never archived by this rule, and neither is a Claude Code child with background work still running or a session-only timer still armed (see the usage guide), and archiving a parent takes its descendants with it. `keep_finished = true` turns the finished-child cleanup off board-wide. `quiet_background_rest` (default `false`, opt-in) stops a Claude Code child's "ended its turn with background work still running" notice from waking its spawner on its own: the notice waits in the spawner's queue and goes in with the next message delivered there (see `[delivery]`), and a later finished, errored or dead notice from that child replaces it and still wakes the spawner at once; an enabled child-dialog relay still goes in on its own. The cost is that a spawner idle with no other mail does not hear of the background rest until the child's work ends, which is why it is off by default. It needs `[delivery] coalesce` on; with coalescing off the notice is not sent. Set `quiet_background_rest = true` to opt in.

<a id="close-command"></a>`close_command` (default unset) is a shell command the board runs after it closes a session for good: `kill_session`, a stop, an archive from the board or `archive_session` (each descendant filed with it included), and a child the `[children]` sweep files away. A hibernate, restart or migration is not a close and never runs it, and neither does restoring a row. The board ends an agent by killing its tmux window, so the agent's own session-end hooks (Claude Code's `SessionEnd`) never run for a session the board closed; this is where that work goes instead. It runs through `/bin/sh -c` in the session's working directory, detached, so the close never waits on it, and its output is appended to `logs/close-command.log` in the config directory. Stdin carries one JSON object shaped like Claude Code's `SessionEnd` hook input: `session_id` is the agent's own conversation id (Codex's thread id), with `cwd`, `hook_event_name = "SessionEnd"`, `reason` (`gate_inbox_killed` or `gate_inbox_archived`), `gate_inbox_session_id` and `tool`; the same ids are in `GATE_INBOX_CLOSED_SESSION_ID`, `GATE_INBOX_CLOSED_AGENT_SESSION_ID` and `GATE_INBOX_CLOSE_REASON`. The command does not inherit the closing process's own `CLAUDE_CODE_SESSION_ID`, `CODEX_THREAD_ID`, `TMUX_PANE` or `GATE_INBOX_SESSION_ID`, so a script that falls back to those cannot act on the session that did the closing. Terminals, sessions with no conversation id, and sessions whose directory is gone are skipped. A session that died on its own and is then archived runs it too, since a crash skips its hooks as well; a script named here should therefore tolerate running for a session whose hooks already ran.

```toml
close_command = "root=$(git rev-parse --show-toplevel) && exec \"$root/scripts/session-end.sh\""
```

<a id="agent-nice"></a>`agent_nice` (default `10`) is how far below the tmux server's own CPU priority every agent the board launches runs, on Linux and macOS. The pane starts through `nice -n <agent_nice>`, so the agent and every build, test or browser it spawns inherit the lower priority, and on a loaded machine they yield to the board, its tmux server and your own shells. With the server at the usual nice 0, agents run at nice 10. `0` turns this off; values are held to `0`..`19`, so an agent never runs above the server. Terminals keep the server's priority, and so does a session already running when you change the value. `spawn` and `create_session` read the new value on their next launch; sessions the board launches, restarts or revives itself take it once the board restarts. An unprivileged process cannot lower its nice again, so the shell a pane drops to after its agent exits stays at the agent's level.

```toml
agent_nice = 5   # or 0 to launch agents at the server's priority
```

Set `dry_run = true` under `[children]` in `config.toml` and restart the board to review automatic child archives. Both live and already-exited children stay on the board. Gate Inbox appends each proposed archive to `child-closure-plans.jsonl` in the configuration directory. Each record includes the time, session and conversation IDs, the reason, and any other rows the archive would include. A proposal is recorded once while it remains eligible during a board run.

The optional Finish check eval includes reviewed closure scenarios. Run just those scenarios from the repository root with the current prompt and its normal transcript window.

```sh
JEV_FINISH_EVAL=/tmp/finish-check-eval JEV_EVAL_REVIEWED_ONLY=1 \
  JEV_EVAL_QUESTIONS=current JEV_EVAL_TURNS=4 JEV_EVAL_CHARS=1500 \
  go test ./internal/ui -run '^TestJevFinishEval$' -v
```

The eval calls JEV with the synthetic scenarios and writes `cases.jsonl`, `scores.jsonl`, and `summary.tsv`. Set `JEV_EVAL_CONFIG` to your configuration directory if the JEV key is saved there.

<a id="delivery"></a>`[delivery]` controls how queued messages reach a session. `coalesce` (default `true`) types every message waiting for a session into the one turn the first of them starts, oldest first, each led by a "message i of N" line and closed by its own seal, so the recipient's hook checks each part on its own. Nothing is held back to make a batch: the first message goes in exactly when it would alone, and the rest go in with it instead of at the rests after. The operator's own messages, `--interrupt` messages, relayed child dialogs and their clearing, messages carrying a relay attestation, a spawner's messages to its own child, and board and extension notices are never batched; each still goes in on its own turn, and a batch stops at the first of them. A batch holds at most ten messages and 48 KiB of message text. Set `coalesce = false` to go back to one message per turn.

Gate Inbox also sends some updates between agent sessions automatically. Set any of these
options in the same `[delivery]` table and restart the board. They all default to `true`.

| Option | What it turns off when set to `false` |
| --- | --- |
| `automatic_agent_messages` | All four automatic updates below. |
| `child_dialogs` | Relaying a child's questions and approvals to its parent, including hook reminders, interrupts, and notices when a dialog clears. Waiting dialogs stay visible on the board. When off, you answer them there, and the parent is told not to ask you the same question. |
| `child_rests` | Telling a parent when a child finishes a turn, goes to background, errors, or exits. A finish the parent already took in with `read_session` or `wait_for_session` is not told again: its queued notice is dropped rather than typed in, and the child's row on the board still shows the finish. |
| `task_completions` | Telling a task's creator when another session finishes it. |
| `delivery_failures` | Telling senders when a session ends before their messages arrive. Message receipts still show the drop. |

On restart the board discards queued notices of disabled types that it has yet to claim for
delivery. Explicit sends, dialog answers, and tools such as `read_session` and
`wait_for_session` stay available.

`idle_compactions` (default `true`, in the same table) types one continuation into a Claude
session that Claude Code compacted while it rested on background tasks or live child sessions; see
[Usage](usage.md). It is not an agent message, so `automatic_agent_messages = false` leaves it on.

<a id="claude-code-setup"></a>`[claude_code]` covers your own Claude Code config. `setup` (default on) has the board keep its hooks in `~/.claude/settings.json` and its MCP relay, a server named `gate-inbox`, in `~/.claude.json` (the files under `CLAUDE_CONFIG_DIR` when that is set), which is how a `claude` you started outside the board reports status and gets the board's tools once it is adopted (see [Status](usage.md#status)). There is no command to run: the board registers them when it starts and checks them every few minutes while it runs. `setup = false` makes the board remove them instead; the "claude code setup" setting does the same on one machine without editing this file. Named accounts need nothing more: they swap the token a session runs on, not the Claude Code config directory, so one registration covers them all.

```toml
[claude_code]
setup = false
```

<a id="shared-mcp"></a>`shared_mcp` (default off) points every `claude` the board launches at one shared Gate Inbox MCP server, `gate-inbox mcp-serve`, instead of starting a server process per session. The board starts it on loopback when it starts, and restarts it within 5 seconds if it stops; the server tells sessions its tool list never changes, so they hold no stream open to it, and a session's next call after a restart reaches the new server. Each session's launch writes the server's address, the session id and its caller token into an MCP config in `channel-keys/` (see [Parent channel](parent-channel.md)), so the server holds nothing per session. The server's health check proves it holds the config dir's key, so a launch never points a session at another process that took its port. Each session's config also raises Claude Code's 60-second limit on a call to an HTTP server to 150 seconds, so a `wait_for_session` of up to two minutes returns its answer. When the installed binary is replaced, a new server takes over the same address and the old one finishes its calls before it exits. A launch that finds no server answering within a second, or `shared_mcp` off, gives the session its own stdio server. Codex and OpenCode sessions, and `claude` panes the board adopted, keep a server each. It is off by default until extensions read each call's caller (`SessionContext.Caller`) rather than the session they were registered for.

```toml
[claude_code]
shared_mcp = true
```

<a id="codex-setup"></a>`[codex]` covers your own Codex config. `setup` (default on) has the board keep two hook entries, `UserPromptSubmit` and `Stop`, in Codex's `config.toml` (under `CODEX_HOME`, or `~/.codex`), on a machine with `codex` installed. That is how a `codex` you started outside the board reports status and hears the board's steering once it is adopted (see [Adopted panes](usage.md#adopted-codex)). The board registers them when it starts and checks them every few minutes, and touches nothing else in the file: comments, your own hooks and Codex's trust records stay byte for byte. Codex asks once to trust new hooks ("Hooks need review"; pick "Trust all and continue"), and the entries' text stays the same across Gate Inbox upgrades, so it does not ask again. `setup = false` makes the board remove them, and so does `gate-inbox codex-hooks uninstall`, which also keeps them out until `gate-inbox codex-hooks install`.

```toml
[codex]
setup = false
```

<a id="opencode-setup"></a>`[opencode]` covers your own OpenCode config. `setup` (default on) has the board keep one plugin file, `gate-inbox-<id>.js`, in OpenCode's global plugins directory (`~/.config/opencode/plugins`, or the one under `OPENCODE_CONFIG_DIR` or `XDG_CONFIG_HOME`), which is how an `opencode` you started outside the board speaks as its row, binds to its conversation and gets the board's steering once it is adopted (see [Panes started outside the board](usage.md#panes-started-outside-the-board)). The same plugin tells the board when a session, launched or adopted, switches model or provider in OpenCode's picker, so without it a relaunch goes back to the model the session was launched on. Nothing else in that directory or in your `opencode.json` is touched. The board writes it when it starts, only on a machine with opencode installed, and checks it every few minutes while it runs; `setup = false` makes the board remove it instead.

```toml
[opencode]
setup = false
```

**OpenCode standby server** (Settings → Experimental features, on by default) keeps one private OpenCode server warmed for the next session launched on the default provider, started only when the machine has spare CPU. That session attaches to the warmed server instead of cold-starting its own, so its TUI opens on a provider that has already loaded; the server ends with the session, and another is warmed when the machine is spare again. The warmed server carries the provider's key for the session it starts, so a session with a tracked workload (`track_usage_as`), a profile restriction, or skip-permissions on never takes it and cold-starts as before. An untaken standby gives up after 30 minutes rather than holding its memory indefinitely. The board warms one only while sessions that could take it are being launched: each such launch or revive records itself, and once three hours pass without one the board warms nothing and retires the standby it has waiting (a session already on one keeps it). A quiet board's only cost is one file check every 20 seconds, and the first launch after a quiet spell cold-starts. A session another agent launches and tracks runs on the board's restricted tool profile, so it is one of the launches that never takes the standby and does not keep it warm.

**Ready agent** (Settings → Experimental features, on by default) keeps one Claude Code and one Codex agent started in a hidden tmux session, so the next New Session launch of that CLI opens on an agent that has already loaded. The board starts one only while all of these hold: that CLI was launched from the New Session form in the last three hours, memory use is under the limit, macOS reports no memory pressure, and the CPU is spare. It keeps at most one per CLI. It ends the waiting agent within about ten seconds of memory passing the limit, after 30 minutes unused, when the CLI has gone unlaunched for three hours, or when the setting is turned off. Each waiting agent holds roughly 250 to 350 MB.

A launch takes the waiting agent only when everything the agent was started with matches exactly: directory, tool, model, effort, account or provider key, permissions, MCP config, settings, hooks, usage tracking, the instruction and settings files it read, and the repository's checked-out state. Anything else cold-starts as before, with no difference in what the session shows. So do shell sessions, child sessions, sessions on a non-default provider, and revived, migrated or agent-created sessions. The waiting agent is started under the board id and Claude Code session id its launch will use, so hooks see the right identity. Until a launch takes it, it is not on the board, in counts or in search history, and no conversation is saved. A board that starts ends any waiting agents a previous board left.

```toml
[ready_agent]
enabled = true     # false turns it off; a choice saved in Settings overrides this
memory_limit = 0   # percent of memory in use; 0 picks 5 below where hibernation starts trimming
```

With `memory_limit` unset, the limit sits 5 points below the memory use at which hibernation starts trimming idle sessions for the chosen sensitivity: 65% at balanced, 55% at high, 75% at low or off. So a waiting agent is always gone before hibernation would end a real session. A configured value is held to that same ceiling.

`[merge_gate]` is the standing merge authority the merge-gate mod enforces in the Claude Code sessions the board launches. Claude Code's auto-mode classifier refuses `gh pr merge` in a child as "Merge Without Review" even after the user approved that exact merge, so one approved merge becomes two or three questions. The mod rides the board's Claude Code plugin, which every claude session the board starts loads; with this section set, the mod's `tool.check` allows exactly one covered merge after checking the pull request itself with `gh`, and everything else stays on the classifier's flow:

```toml
[merge_gate]
owners = ["usestring"]
authors = ["merge-author"]
exclude_repos = ["usestring/partiful"]
# Optional: cover only these repositories rather than everything the owners hold.
# repos = ["usestring/gate-inbox"]
```

Covered is one `gh pr merge <n> --squash` with nothing but `--delete-branch`, `--repo` and `--match-head-commit` beside it (a leading `cd <dir> &&`, a trailing `2>&1` and one `| tail` or `| head` are tolerated); never `--admin`. The repository's owner must be in `owners`, the repository must not be in `exclude_repos`, and when `repos` is set it must be one of them; a repository created later then stays out until it is listed. The pull request must be open, not a draft, authored by one of `authors`, and targeting the repository's default branch, which must not be a `deploy-*` branch. GitHub must report it CLEAN with every check green. Anything else, and any error reaching GitHub, refuses, which leaves the merge to the normal permission flow. An empty `owners` or `authors` turns the gate off, and the mod is not loaded then.

### Pi operation rules

Gate Inbox checks these rules before asking the model about a Pi tool call. Reads inside the working directory and MCP tools marked read-only are covered by default. The read-only fast path also covers a `sed -n` print of files inside the working directory (printing scripts only: no `-i`, and no `w` or `e` script command), a `git` read behind `-C <dir>` or a color `-c` setting, and those reads behind `timeout`, `time` or `nice`. Configure absolute paths to operator-managed create wrappers and name each repository that opts in to branch pushes.

```toml
[pi_operation_rules]
linear_issue_create = "/opt/local/agent-tools/linear-create.sh"
pull_request_create = "/opt/local/agent-tools/gh-pr-create.sh"
push_repositories = ["example/project"]
```

Use tools you control outside agent-writable checkouts. The Linear wrapper takes `--team`, `--title`, and `--body`. The GitHub wrapper takes `--title` and `--body` or `--body-file` and must enforce the repository's publication and disclosure policy. A call names the configured executable by its absolute path, by a path starting with `~/`, `$HOME` or `${HOME}`, or by a relative path from its working directory, and passes literal arguments. It may start with `cd <dir> &&` steps to absolute directories (`~/` and `$HOME` count) and end with `2>&1` and one `| tail` or `| head` with at most a line count; the push checks then read the repository in the last of those directories. The path has to match the configured one exactly, with no `..` and no symlink resolved. Either create setting also takes an array of paths, for a wrapper agents reach by more than one spelling, such as through a symlinked directory, and a call may name any of them. An empty path or array disables that create rule, and an empty repository list disables the push rule.

Pi's sandbox keeps each configured wrapper unwritable. It protects the path as configured, the links along it, and the whole git checkout the file resolves into, since a wrapper usually runs other scripts beside it. If that checkout contains a directory the session can write to, protecting all of it would block that directory too, so only the wrapper's own directory is protected. Such a directory is the session's working or temporary directory, or one your Claude `allowWrite` opens. A wrapper path that does not exist yet is protected from its first missing directory, so nothing can be created there.

For an opted-in repository, the rule can cover the PR wrapper's `--push` to publish the current feature branch. For a private repository, it can also cover a standalone `git push origin` of the current branch when the outgoing commits carry signatures. The refspec is `<current-branch>`, `HEAD:refs/heads/<current-branch>` or `<full-head-sha>:refs/heads/<current-branch>`, and `-u` or `--set-upstream` may come before `origin`. A bare branch name is refused when `remote.origin.push` is set, or when `push.default` is `upstream` and the branch tracks a differently named branch, since git would then push it somewhere else. A `HEAD` refspec is refused while a ref named `HEAD` exists under `refs/`, which git would push in its place. Gate Inbox checks the GitHub destination and the current default branch. Default branches, deployment branches, extra refs, `--no-verify`, and force pushes are outside this rule. A rule match lets the call run and creates no follow-up prompt.

Run `gate-inbox pi-rule-counts` for cumulative counts on this board. A checked PR call with `--push` increments both counters. Counts measure permissions granted by these rules, so the operation can still fail after it starts.

### Pi gate proposals

<a id="pi-gate-proposals"></a>A trial, off by default: when Pi's gate keeps blocking calls of one shape, the board asks a model once what to change and shows the answer for you to approve or reject (see [Pi gate proposals](usage.md#pi-gate-proposals)). Nothing is recorded while it is off, and nothing is applied without your approval.

```toml
[pi_gate_proposals]
enabled = true
threshold = 3                # blocks of one shape that start a proposal (at least 2)
window = "168h"              # within this long
daily_cap = 5                # model calls in one local day, failed ones included (at most 100)
model = "openai/gpt-6-luna"  # the OpenRouter model asked
```

The values shown are the defaults. A threshold of 1 reads as 2, and a cap over 100 reads as 100. A negative `daily_cap` records blocks and makes no calls. The model is asked with the OpenRouter key pi's auto mode uses (Settings → Classifier, or `OPENROUTER_API_KEY` in the board's environment). While the trial is on, the board also keeps a private log of the calls the gate blocks and what you did next, which `gate-inbox pi-proposals export` turns into eval cases (see [the block log](usage.md#pi-gate-block-log)).

### Pi auto mode

`[pi_auto_mode]` tells the pi gate's classifier about your own machines. The danger list refuses every `ssh`, `scp`, `sftp` and `mosh` call, except one to a host named in `own_hosts`.

```toml
[pi_auto_mode]
own_hosts = ["devbox", "deploy@buildbox"]
```

Name each host as the call names it: a host name, an alias from your ssh config, or `user@host` to cover only that login. Matching ignores case and does not resolve names, so list every spelling your sessions use. A call to a listed host still goes through the danger list and then the classifier. The classifier is told the host is yours and judges what the call runs there. A call stays on the danger list, even to a listed host, when it:

- opens a tunnel, forwards your agent or keys, or names a jump host, a proxy command, another config file or another host name;
- runs no command, so that it opens an interactive shell, or runs a shell or interpreter that reads its script from input;
- runs a command that the list refuses locally. A deletion there counts as outside the working directory.

The same host list applies to an `ssh` line typed into a managed terminal with `send_terminal`. The setting is read on every call, so a change applies with no restart. See [Status](usage.md#status) for the rest of the pi gate.

`warn` adds patterns of your own to the gate's [warn list](usage.md#pi-warn-list): calls that no wildcard allow rule settles, even one that covers them. Write each pattern in the settings' rule syntax, for any tool:

```toml
[pi_auto_mode]
warn = ["Bash(make seed:*)", "Bash(docker compose down:*)"]
```

A call a pattern matches runs only on a board grant or dialog approval that names it exactly, an operation rule, or the classifier's verdict, and without a verdict it asks. The patterns add to the built-in list; they cannot take anything off it or off the danger list. They are read on every call too.

<a id="resource-hogs"></a>`[hogs]` sets when the board tells a session its processes are holding the machine (see [Resource hogs](usage.md#status)). It reads `/proc` on Linux (WSL2 included) and libproc on macOS; elsewhere it is off. `enabled` (default on) switches it off with `false`. `sample_every` (default `"10s"`) is how often the trees are read, `reset_after` (default `"2m"`) is how long every rule of a kind must stay below before its episode ends -- a shorter dip keeps each rule's window open -- and `cooldown` (default `"30m"`) is the least time between two notices of the same tier to one session. Each tier of `[hogs.cpu]` and `[hogs.memory]` is a list of alternative rules; any one held for its `for` puts the session at that tier (`for` left out means the first sample that finds it). A CPU rule sets `percent`, summed over the tree, 100 being one full core. A memory rule sets `gib` (the tree's PSS on Linux, its summed `phys_footprint` on macOS), `growth_gib_per_min` (its growth over the last minute) and `available_below` (the host's `MemAvailable` as a percentage of RAM), and every one it sets must hold. A tier left out takes the built-in rules below; `stop = []` switches that tier off.

| Kind | Tier | Built-in rules (any one) |
| --- | --- | --- |
| cpu | `notice` | `{ percent = 100, for = "10m" }` |
| cpu | `warn` | `{ percent = 200, for = "5m" }`, `{ percent = 100, for = "30m" }` |
| cpu | `stop` | `{ percent = 400, for = "5m" }`, `{ percent = 200, for = "20m" }` |
| memory | `notice` | `{ gib = 8, for = "10m" }`, `{ gib = 4, available_below = 25 }` |
| memory | `warn` | `{ gib = 16, for = "5m" }`, `{ growth_gib_per_min = 1, for = "5m" }`, `{ gib = 4, available_below = 15 }` |
| memory | `stop` | `{ gib = 32 }`, `{ gib = 4, available_below = 10, for = "2m" }` |

```toml
[hogs]
cooldown = "1h"

[hogs.cpu]
notice = [{ percent = 150, for = "15m" }]
```

<a id="session-cost"></a>`[cost]` sets the spend the details panel shows for the selected session (see [What a session has spent](usage.md#what-a-session-has-spent)). `enabled` (default on) switches it off with `false`. `seat_week_usd` sets, for each model family it names (`opus`, `fable`, `sonnet`, `haiku`, `other`), the dollars at API list price that fill one Claude seat's 7-day quota; a family left out keeps the built-in estimate. A seat on another plan, or a value you have measured, goes here.

```toml
[cost]
seat_week_usd = { opus = 2950, fable = 1500, sonnet = 2400, haiku = 2400, other = 1500 }
```

`[relaunch]` paces relaunches of sessions already on the board: an extension's account switch, a stale-sandbox restart, a grant restart, a revive or unpark, and triage starting a hibernated session ahead of you. Every relaunch runs the CLI's startup hooks before it reaches its prompt, so by default routine relaunches start one at a time (`max_in_flight`, default `1`), wait for the last to reach its prompt or for `settle` (default `"90s"`) before the next, and leave at least `min_gap` (default `"5s"`) between starts. While the one-minute load average per CPU is above `load_per_cpu` (default `2.0`) the gap grows in proportion, up to `max_gap` (default `"1m"`). When the host has room the queue goes faster: if its CPUs were less than half busy over the last few seconds and macOS reports no memory pressure, up to 4 relaunches may be starting at once, 1s apart (the gap still stretches with the load average). The CPU reading is taken again every few seconds, so once launches fill the CPUs the next one waits at the default pace. Setting `max_in_flight` or `min_gap` yourself keeps that value whether or not the host has room. The queue is shared by the board, the CLI and every session's MCP server. An extension's switch retries when the queue is busy. Triage can pre-warm sleepers among the next four handoffs while up to four total launches are in flight. Pre-warms follow the same launch gap, yield to queued account moves that have priority, and start only while memory use is below 90% whatever the hibernation sensitivity (any time with hibernation off or no memory reading). On macOS they also wait while the kernel reports memory pressure. A warm above the sensitivity's threshold is not stopped again: the sweep holds the next four handoffs and stops other resting sessions in their place. One session you bring back on the board starts at once, though it still counts as one in flight. A key that brings back several (revive all, restore all, wake all, a revive or restore of a group or of a session with its children, or the reopen of sessions that died while the board was closed) starts them in turn through the queue. The status card shows the run's progress, a countdown to the next launch and what it waits for (the gap between starts, a busy host, launches still reaching their prompts, or memory pressure), on the list and in focus; each row still waiting reads `queued #n`. Another such key while a run goes adds its sessions to the end of that run rather than starting a second. `esc` on the list twice within 3 seconds stops the ones not yet started; a single `esc` only says how. A launch that fails leaves the rest to go, and the run's summary names each failure. When the key would bring back more than `confirm_above` sessions (default `3`) it asks first, and only `y` answers yes: `enter` or any other key cancels, so text typed while the board has the keys cannot start them.

```toml
[relaunch]
max_in_flight = 1
min_gap = "5s"
max_gap = "1m"
settle = "90s"
load_per_cpu = 2.0
confirm_above = 3
```

On macOS, with the **Memory guard** experiment on (Settings → Experimental, off by default), the shared queue also refuses relaunches while the kernel reports warning or critical memory pressure. This check happens before the running agent is stopped, and returns immediately even for commands that normally wait for a slot. Automatic repairs can try again on their next pass; retry an explicit command after freeing memory. If the pressure reading is unavailable, normal pacing applies. This guard covers queued account switches, stale-sandbox repairs, grant restarts, CLI/MCP revives, unpark and the board's runs of several relaunches, which hold until the pressure passes. New sessions, and a single revive or restart you ask for on the board, bypass the queue; existing sessions keep running.

`[auto_group] presets` lists group names the Auto group experiment may start when a session fits one and no group exists for it yet (`presets = ["feeds", "infra"]`). They are hints: existing groups and one-off project groups are offered alongside them. See [Auto group](usage.md).

`[inbox]` configures `gate-inbox inbox serve`, the remote inbox that turns a posted message into a router session: its listen address, the group, directory and tool routers start with, a brief template, its clients and the sources each may post as, and origin notes per source. Tokens never go in this file; they come from `GATE_INBOX_INBOX_TOKEN_<CLIENT>` or a `0600` `inbox-tokens` file. [Remote inbox](remote-inbox.md) covers every key.

`[board]` holds the frame's layout. `sidebar` (default `"right"`) is the side the sessions list sits on, `"right"` or `"left"`; the session's pane takes the other side. Any other value stops the board at startup with an error naming the key. Settings (`ctrl+alt+s`) → **sidebar** can pick the other side on one machine, which outranks this file there; picking the file's side in Settings again goes back to following it (see [The board layout](usage.md#the-board-layout)). `offer_cli_on_limit` (default `true`) has the usage-limit card offer to continue the conversation on another configured CLI, such as Codex or OpenCode, as well as on another subscription of the same one; the subscription stays the card's default. When that chooser is routing launches (Settings → **launch accounts**: chosen by extension), the extension makes the subscription move and the card offers only the other CLIs. Set to `false`, a limit never offers another CLI, and when the build's account chooser is routing launches (Settings → **launch accounts**: chosen by extension) no card opens at all, because that extension moves the session.

The generated file also carries a `[tools.terminal]` block. That one is the shell `T` opens, not an agent CLI: an empty `command` leaves the pane on `$SHELL`, and setting one opens a different shell. `shell = true` is what marks it — never the name — so the tool pickers skip it and the keys that write into a pane refuse it (see [Terminal tabs](usage.md#terminal-tabs)). Any block can carry the flag, and a `[tools.terminal]` block already in your own config keeps whatever it already means.

Wide tables and code blocks in a Claude Code session wrap in fullscreen rather than scroll sideways. Every Claude launch (new, resume, revive, fork, a child, with or without a provider) carries `CLAUDE_CODE_HORIZONTAL_SCROLL=0` (Claude Code 2.1.354 or later) in the `env` block of its `--settings` file, the shared one or the session's own. That file outranks your `~/.claude/settings.json`, the project's settings files and your shell's environment; only managed settings beat it. To keep sideways scrolling, set `horizontal_scroll = true` in the tool's block, or run `gate-inbox config set tools.claude.horizontal_scroll true`:

```toml
[tools.claude]
horizontal_scroll = true
```

Each session then launches on a settings file of its own that leaves the variable out, so Claude Code's own default and your own settings decide. The setting applies from a session's next launch; a running session keeps what it started with until you revive or restart it. Other CLIs never get the variable.

Add any CLI tool as a `[tools.<name>]` block:

```toml
[tools.mytool]
command = "mytool"
default_status = "idle"
rules = [
  { state = "working", pattern = "esc to interrupt" },
  { state = "errored", pattern = "(?im)^\\s*error:" },
]
```

Rules match top-down against the visible pane text; first match wins, and `default_status` applies when nothing matches.

**Status detection.** Optional per-tool fields refine it: `activity_cutoff` (regex locating the tool's input box, everything above it is turn content), `turn_end` (a turn-summary line marking the turn as over), `busy_line` (background work still pending after the turn: Claude Code's own wait line for background agents and dynamic workflows, plus the "still running" tail on the turn-end summary naming shells, monitors, MCP tasks and background tasks), `limit_line` (a usage or rate-limit banner; the session is `errored`. The defaults cover each CLI's own limit wording: Claude Code's "You've hit your … limit", "You've reached your … limit", out of usage credits or extra usage, an organization out of usage or paused, an allocation disabled by an admin, a model that requires usage credits, each only under the tool-result marker at Claude Code's own indent, and its "Usage limit reached · wrapping up" footer, only right below the input box; Codex's usage-limit, out-of-credits and spend-cap errors and its workspace credit-limit popup; OpenCode's usage, free, Go and spend limits), `limit_menu` (what the tool draws for a limit when no banner of the current turn is on screen, such as Claude Code's "Stop and wait for limit to reset" menu, which it opens with no new banner when a turn is submitted to an already spent account, and its "continuing automatically" wait line, re-armed or not; the session is `errored` too, so the menu is not relayed as a question and the account pool can move the session. The menu counts only with its own "Enter to confirm" legend below its options, and the wait line only as a whole row ending in "esc to cancel", so a reply listing or quoting them does not), `error_line` (a banner that ends the newest turn on an error that is not a usage limit, placed the way `limit_line` is; the session is `errored`, but no limit card is offered and no account move follows. Claude Code's default covers the sign-in family, "Not logged in · Please run /login", "OAuth token revoked · Please run /login", "Please run /login · API Error: 401 …", "Automatic continue stopped · your login changed or ended", and capacity errors it prints only once its own retries are spent, "API Error: Repeated 529 Overloaded errors" and "API Error: Server is temporarily limiting requests (not your usage limit)". Codex needs none: the newest "■" failure row, such as "exceeded retry limit" or "stream disconnected", is already `errored`, and OpenCode's "⚠ Retrying in Ns" banner leaves the turn `working`), `retry_line` (the row that opens the tool's own retry banner; a `limit_line` match in the same paragraph is the error being retried, not a limit, so OpenCode's banner wrapped in a narrow pane stays `working`), `chrome_line`, `input_between_rules` (the composer is the rows between the last two `chrome_line` rules on screen, for a tool that draws no prompt marker, such as pi; it is what lets Left leave an empty composer), `blocked_line`, `trailing_note`, `idle_compaction_line` (the notice a tool draws once it has compacted a conversation left idle after its turn, such as Claude Code's "Compacted while idle"; the rows it redraws above the notice are not a newer turn), and `scrolled_line` (the affordance a tool draws while its own viewport is parked above the live bottom, such as Claude Code's "Jump to bottom (ctrl+End)"; the visible screen is history then, so status holds until the viewport comes back). `rename_command` is the slash command `r` types into the pane to have the agent name its own session (`/rename` for Claude Code, whose command directory this repo installs into, and for OpenCode, where the manager registers it per session through the generated `OPENCODE_CONFIG`); left unset, `r` asks for the same thing in prose, so a tool with nowhere to install a command is still asked rather than guessed at. `skip_rename_directive` leaves a launch's first prompt untouched — no directive prepended, none queued behind it — for a tool whose sessions are named from the outside instead (OpenCode sets it: naming comes from its own `session.title`, on demand with `/rename`, and silently through the steering the same generated config has its MCP server carry). `interrupt_keys` are what stop a running turn, for the operator's undo and for a message sent with `interrupt` (Claude Code: `Escape`; OpenCode: `Escape` twice, since its first press only arms the interrupt). Keys in a sequence are sent one at a time, 150 ms apart, so two Escapes are read as two presses rather than alt+Escape; a tool without them refuses interrupting sends. `type_ahead` lets a queued message be typed into the session mid-turn, for a tool that keeps what it is handed and reads it once the running step ends (Claude Code and Codex set it); a dialog or an undrawn input line still holds it. A draft left in a composer holds queued messages until nobody has touched it for two minutes; then `stash_input_keys` set it aside inside the tool, which hands it back once the message is submitted (Claude Code: `C-s`, with `stashed_line` naming the row it draws while its single stash is already taken), or, without them or with the stash taken, `clear_input_keys` empty the composer and the board types the draft back after the message (Claude Code: `C-e` and enough `C-u` for a draft thirteen rows tall). A draft those keys cannot take whole, or the screen does not show whole, waits for the stash instead: one taller than thirteen rows, one with lines under the caret, or one taller than the composer shows at once. A tool with neither keeps the hold. A message the board typed itself is not a draft when the tool hands it back unsent, as Claude Code does when a turn is stopped before its first output: `clear_input_keys` take it at once, pressed again while part of it is left, and it is not typed back. A command an extension types into a session is held by a draft the same way and gets past it through `stash_input_keys` alone; it never clears somebody's draft to type it back, since the command may have opened a dialog by then. `status_source = "claude-hooks"` switches status to Claude Code hook events (see [Status](usage.md#status)); `status_source = "pi-hooks"` switches it to the events the board's pi extension reports. On a `pi-hooks` tool, a call no rule, grant or gate settled is decided as Claude Code's auto mode decides it: the board's danger list denies the obvious cases, a production change such as a push or a PR comment asks, plain reads and local builds run, and a classifier (Perplexity's Decider with `perplexity.key` in the board's key directory or `PERPLEXITY_API_KEY` in its environment, else GPT-6 Luna through OpenRouter with `openrouter.key` or `OPENROUTER_API_KEY`, else JEV with the TypeSafe key) answers allow or deny for the rest. A denial goes back to the agent as the tool's error, not to you as a dialog. A call the classifier gives no verdict on (no key, auto mode off, a failure, a timeout or a pause) asks. `gate = "ask"` puts each denial to you as a dialog instead; an unknown `gate` reads as `"ask"`. `auto_mode = "off"` stops the tool's calls going to the classifier at all, so every call nothing else settled asks (see [What runs by default](usage.md#status)). That extension also replaces pi's bash tool with one that runs each command in `@anthropic-ai/sandbox-runtime`, the runtime Claude Code's sandbox uses, configured from your Claude Code `sandbox` settings (write and read lists, allowed domains, the hosts your `WebFetch(domain:…)` permission rules allow or deny (Claude's sandbox honors those too, and git over SSH often depends on one), `allowUnsandboxedCommands`, and `enableWeakerNetworkIsolation`, which Go tools such as `gh` need on macOS to verify TLS) plus the board's key directory. A command the model asks to run outside it goes to auto mode, with the classifier told it is not contained, and asks you when there is no verdict, unless `sandbox.excludedCommands` lists every command on it, in which case your rules decide it as they would in the sandbox, and an allowed line then runs outside the sandbox as it does in Claude Code, whether or not the model asked for that (see [Status](usage.md#status)); every command when the sandbox cannot start (no `bwrap` or `socat` on Linux) asks you first; `sandbox = "off"` in the pi tool's block runs pi's bash unsandboxed without asking. Pi has no skip-permissions flag; a session launched with permissions skipped gets `GATE_INBOX_SKIP_PERMISSIONS=1` instead, and the extension then asks nothing, while the sandbox and the key-directory confinement stay on. The same extension runs in omp (oh-my-pi), pi's fork, on a tool block with `status_source = "pi-hooks"`. omp raises fewer events than pi, so the extension reports a run as settled when it ends, and reports its own dialogs and omp's approval prompt itself. It turns off three of omp's own tools in those sessions: `ask`, whose question the board cannot read (`AskUserQuestion` takes its place), and `eval` and `task`, which run code outside the sandbox. omp's own bash gives way to the sandboxed one, which takes only `command` and `timeout`. Launch omp with `--approval-mode yolo` so the board's gate is the only one that asks. omp has no way for an extension to register an MCP server. So an omp launch (a tool named `omp`, or one with `session_store = "omp"`) also gets `--plugin-dir` with a plugin written beside the session's MCP config. The plugin holds the board's server and links the board's skills. omp offers the server's tools as `xd://mcp__gate_inbox_board_<tool>` devices. In an omp session the gate lets a read or write of the bare device through (a path with anything after the tool's name is decided as a file path, and pi sessions get no such exemption) and decides the call, which arrives under that tool's name, as `mcp__gate-inbox__<tool>`. Every other MCP server's tools are decided under their Claude Code names too, so your `mcp__<server>__<tool>`, `mcp__<server>__*` and `mcp__<server>` rules apply to them. omp's own name, `mcp__<server>_<tool>`, cannot be split back, so the extension passes the server and tool omp registered the tool under. A plugin's server, which omp calls `<plugin>:<server>`, is decided as Claude Code names plugin tools, `mcp__plugin_<plugin>_<server>__<tool>`. A call with no registered server and tool keeps omp's name, which no Claude rule matches, so it asks. A pi or omp session also gets your own Claude Code MCP servers, the ones a Claude Code session in the same directory would connect to: the user-scope `mcpServers` in `~/.claude.json`, the local-scope ones under its `projects` entry for that directory's repository (a linked worktree's main repository), and an approved project `.mcp.json` (approved by `enableAllProjectMcpServers` or `enabledMcpjsonServers`, and never one in `disabledMcpjsonServers`). A name in several scopes takes the local entry, then the user one, then the project one, as `claude mcp get` reports it. Servers turned off with `/mcp` (`disabledMcpServers`) and the board's own `gate-inbox` entry are left out, and `${VAR}` and `${VAR:-default}` are expanded as Claude Code expands them. The pane reads them before the CLI starts and writes them to a file in the board's key directory (mode 0600), which the sandboxed bash and the gate keep the model out of, so a server's `Authorization` header never reaches the pane's environment, the command line or the transcript. Pi's extension registers each with `registerMcpServer`, its tools deferred behind pi's `tool_search` as Claude Code defers MCP tools behind its own: the model gets a tool's schema once a search loads it, so a server with hundreds of tools does not fill the context window on every request; omp loads the same directory as a second `--plugin-dir`, plugin `gate-inbox-claude-mcp`, whose tools are decided under the server's own Claude Code name (`mcp__<server>__<tool>`) rather than as plugin tools, so your existing rules apply in both. `mcp_servers = "off"` in a pi or omp tool block gives its sessions the board's server only. The generated config's `claude` and `opencode` blocks show all of them in use.

**Revive.** `resume_by_id_command` resumes one exact conversation, with `{id}` replaced by the session's captured agent id. That id comes either from launching under an id the manager mints (`session_id_flag`, e.g. `--session-id`) or from reading back an id the tool minted itself (`session_store = "codex" | "opencode" | "antigravity"`, or the style of a tool driver an extension in your build supplies). `resume_picker_command` is what `v` runs when no id is available: the tool's own session picker, so you choose the conversation rather than resuming the directory's newest one blind (Claude Code: `claude --resume`; Codex: `codex resume`). `revive_command` is the last fallback, for a tool with neither, e.g. `opencode --continue`. Gate Inbox shell-quotes `{id}`, as it does for a fork, so write the placeholder bare: `codex resume {id}`.

**Forks.** `fork_command` creates a conversation from an existing session. Gate Inbox replaces and shell-quotes these placeholders:

- `{id}`: The source conversation ID.
- `{new_id}`: A new UUID that Gate Inbox records for exact revival.
- `{name}`: The new Gate Inbox session name.
- `{session_file}`: The file on disk holding the source conversation, for a CLI that forks by loading a file. Only a tool driver can find one, so it needs `session_store` to name a driver that supports it.

A `fork_command` references its source through `{id}` or `{session_file}`, so one of the two is required. Claude Code and Codex include default fork commands. OpenCode needs none: it forks through its own API and launches the copy with `resume_by_id_command`. A custom tool can omit `{new_id}` when its `session_store` captures the generated ID.

`fork_dialog_option` and `fork_dialog_keys` answer a dialog the fork's own resume raises before the conversation loads. Claude Code offers to resume a large conversation from a summary and preselects that option, so the quickest answer forks a summary rather than the responses the fork was made for; the `claude` block therefore ships `fork_dialog_option = "Resume full session as-is"` with `fork_dialog_keys = ["Down", "Enter"]`, and the manager picks that option itself. The option is matched against the pane as plain text, so nothing is ever typed at a pane that is not showing it, and both fields are needed for either to act. Left unset — every other tool — a fork that raises a dialog waits for you to answer it. The answer is armed for five minutes after the fork and dropped once sent.

**Prompts.** `prompt_flag` controls how the new-session form's optional prompt is embedded into the launch command. Tools that take the prompt as a positional argument (Claude Code: `claude 'the prompt'`) leave it empty; tools whose positional argument means something else declare the flag (OpenCode: `prompt_flag = "--prompt"`, since its positional argument is the project path). `prompt_mode = "send"` handles a persistent CLI that accepts no startup prompt: Gate Inbox waits until `activity_cutoff` finds its input box, then submits the prompt there (OpenCode uses this). `typed_prompt_prefixes` does the same for one prompt at a time: a CLI that reads a leading `@` as a file to attach or a leading `-` as an option lists those openings (`typed_prompt_prefixes = ["@", "-"]`), and a prompt that starts with one is typed in rather than passed as an argument. The prompt setting only affects a new launch; revive (`v`) uses the revive commands untouched.

**Extra directory.** An agent spawned into a directory outside its caller's tree has its pane opened in the caller's directory instead, to get past the CLI's first-run trust dialog, and is told to change into the requested one as its first step. A tool with `trust_store` set opens in place when that CLI has already accepted the trust dialog for the requested directory, a directory between it and the root of its git working tree, or, for a linked worktree, the main checkout it was added from (where Claude Code itself looks; a bare repository's worktree borrows nothing), so that repository's project settings and MCP servers load (Claude Code: `trust_store = "claude"`, read from `projects` in `~/.claude.json` or under `CLAUDE_CONFIG_DIR`). When the requested directory is not trusted but a directory above it in the same git working trees is -- a submodule of a fresh worktree, which Claude Code asks about again while trusting the worktree around it through its main checkout -- the pane opens in that directory instead, carries no `add_dir_flag` (the requested directory is already inside it), and is told to change into the requested one. A group pin does not move such a launch back to the pin when it lies in a worktree of the pinned repository. `trust_flag` names a flag that settles the CLI's project-trust question for one run (pi: `--approve`). A spawn carries it, and opens where it was asked, when the spawning session vouches for the directory: it lies in the caller's own tree (not in a repository nested there), or it is a worktree of the caller's repository, such as the checkout a manager makes for its child. Any other spawn of that tool gets the dialog, which reads as waiting and is relayed to the spawner. pi also sets `launch_in_place`, because its dialog defaults to Trust and never exits. A CLI that scopes its permissions to the directory it started in would still deny, or ask about, the first write it makes there. `add_dir_flag` names the CLI's flag for granting one more directory, and such a launch then carries it with the requested directory, last on the command line (Claude Code and Codex: `add_dir_flag = "--add-dir"`). A tool without it — OpenCode, which has no such flag — gets only the change-directory step, and no launch that opens where it was asked carries the flag.

**Skipping permissions.** The new-session card has two toggles, both off by default. `perms` launches the session with its CLI's permission prompts off and carries that default to sessions it spawns. `children` gives spawned sessions that default while the parent keeps its own prompts. The default travels through the spawned tree. A `create_session` call can set `skip_permissions: false` to keep one child's prompts on. Both are kept on the row, so a revive, restart, fork, replacement or migration comes back the same way, and a row running without prompts is marked `!` in the errored tint. `skip_permissions_flag` names the CLI's flag (Claude Code: `--dangerously-skip-permissions`; Codex: `--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust`, the second so a launch is not stopped on "Hooks need review": it runs every enabled hook for that launch without asking and writes no trust record). A Claude Code session launched this way carries `skipDangerousModePermissionPrompt` in its own `--settings` file, so Claude Code skips its Bypass Permissions warning for that launch; nothing is written to your own settings. Codex's "Trust this folder?" screen is not settled by either of its flags, so a Codex block with `skip_permissions_trusts_dir = true` (the default) launches such a session with `-c 'projects={"<dir>"={trust_level="trusted"}}'` for its directory, its git root and a linked worktree's main checkout: trust for that launch only, nothing saved to `config.toml`, and your other projects' records out of sight for that launch. OpenCode needs none: its skip rides the config Gate Inbox generates for it (`mcp = "opencode"`), which then loads a plugin answering opencode's permission `evaluate` hook with allow. The hook runs in the session's own server after every configured rule, so it also covers what a project's `opencode.json` or an agent asks about and every subagent the session starts; an explicit `deny` stays final. OpenCode's own `--auto` is not used because it approves only the session on screen, leaving a subagent's request waiting. Claude Code's skip flag does not answer its startup workspace-trust dialog, and it has no per-launch flag that does, so `skip_permissions_trust_option` names the choice such a session takes there (`Yes, I trust this folder`): a spawn with prompts off opens in the directory it asked for, and the board picks that choice when the dialog appears within five minutes of the launch, revive or restart, names that session's own directory, and is still on screen when the board reads the pane again just before keying. Claude Code then records trust for that directory only, as it would for you. The board also accepts Claude Code's mid-session Add Directory trust dialog and selects `Yes, for this session` on its workspace confirmation. Sessions with prompts on still get those dialogs relayed. A tool with neither the flag nor that config refuses a launch that asks for it; a migration onto such a tool brings the prompts back instead. The fork and migrate cards carry the same two toggles, opened on the source's settings, and `migrate_session` takes `skip_permissions` and `children_skip_permissions` the same way: omitted, the source's settings carry over; an agent may turn either off, but on only for a session it spawned while its own `children` toggle is on.

For pi, the **Pi permissions** row in Settings → **JEV & permissions** skips permissions for every pi session at once, those already running included; see "Pi permissions skipped" under [Status](usage.md#status). It is stored as `pi_skip_permissions` in `state.db`.

**Undoing.** `interrupt_keys` is the sequence of exact tmux key names `ctrl+z` sends to stop the latest submission, such as `["C-c"]`. An omitted sequence sends `Escape`.

**MCP.** `mcp = "claude" | "codex" | "opencode" | "antigravity" | "none"` picks how the Gate Inbox MCP server is registered into the tool's sessions (see [MCP](usage.md#mcp-how-agents-discover-these-commands)). An empty value uses the tool's config key when it names a known style.

**Tool drivers.** A build can carry extensions that teach it CLIs the core has no code for. Such a driver registers the MCP server, reads back the conversation id, finds a conversation's file and hands one over for a migration. A driver has a style name, and a tool block uses it the way it uses a built-in: `mcp = "<style>"`, `session_store = "<style>"`, or a `[tools.<style>]` key. An `mcp` or `session_store` value that neither the core nor a driver in this build implements stops the board at startup and refuses a launch, naming the styles this build does have. It is not treated as `none`. When the CLI itself is missing, the spawn stops and a dialog shows the same install hint as a missing tmux or git.

**Your config wins.** A field you left out is filled from the built-in defaults on every launch, and a tool missing from the file is added whole, so an older config picks up new capabilities. A field you do have is yours and stays: a `[tools.opencode]` block that already carries a `rules = [...]` array keeps that array even after a release ships better rules for OpenCode. That is what you want for a block you tuned, and it is the first thing to check when a tool the manager supports reads its status wrong.

**When a status looks wrong.** Delete the `rules` array from that tool's block (or the whole `[tools.<name>]` block) and relaunch: the block comes back on the current built-in rules. To see what the rules are being matched against, read the pane the way the poller does — `tmux capture-pane -p -t gi_<id>` — and compare it with the patterns in your block. A CLI that changed its output in a new version is worth [an issue](https://github.com/usestring/gate-inbox/issues/new/choose) with that pane text and the CLI's version, since the built-in rules then need updating for everyone.

State is stored next to the config in `state.db` (SQLite). Its schema is versioned and snapshotted before each upgrade; see [state-db-migrations.md](state-db-migrations.md).

## Where config lives

Every change to a setting goes through `gate-inbox config`, and is one entry in its history that can be undone:

| Command | What it does |
| --- | --- |
| `gate-inbox config get <key>` | The value the board uses for a setting, or for every setting under a table, and whether it is yours or a default. |
| `gate-inbox config set <key> <value>` | Sets one setting. The key is its dotted `config.toml` name (`tools.claude.compact_window.high`); the value is TOML (`3`, `true`, `"text"`, `["a", "b"]`, `{high = 400000}`), and a bare word is a string. A value the board would refuse is refused, with the same reason, and so is a value in an `[extensions.<id>]` section that the extension itself would refuse. Taking a value out is never refused, so a bad one already stored can always be unset. |
| `gate-inbox config unset <key>` | Drops your value, or every value under a table, so the setting follows the default again. |
| `gate-inbox config list` | The settings you changed, with where each came from. |
| `gate-inbox config edit` | Opens your settings as a `config.toml` in `$VISUAL` or `$EDITOR`, with the built-in defaults after them as comments, and applies what you save as one change once it checks. A file that does not check changes nothing and is kept for another try. |
| `gate-inbox config export` | Prints the same file. `--no-defaults` leaves the comments out. |
| `gate-inbox config import <file>` | Makes a `config.toml` your settings, as one change; `--merge` lays it over them instead. |
| `gate-inbox config history` | The changes, newest first, with each key's value before and after. |
| `gate-inbox config revert <change>` | Undoes one change, as a new change. It refuses one a later change built on unless `--force`. |
| `gate-inbox config status` | Where the config lives, what was imported, and whether a `config.toml` is lying unread beside it. |

The Settings screen keeps its own choices as before. A process that has read the config keeps it until the next change, which every board, MCP server and command sees on its next read.

### Moving from config.toml

Releases before this one kept the config in `config.toml` and wrote a full copy of the defaults there on the first run, so every default in that file stayed as it was on that day. The board's first start on this release imports the file into the store:

- Only settings that differ from the defaults are kept. A value equal to its default is left out, so it follows the default from then on, and so is a value the board already replaced on reading (an older release's built-in pattern), a key no setting reads, and the retired `[supervisor]` section. The board's config is the same the day after as the day before: the import refuses, and the board goes on reading the file, rather than change any setting.
- `config-import-<UTC time>.txt`, beside the file, lists every key kept and every key left out, with the reason.
- The store is snapshotted just before, and the report names the snapshot.
- `config.toml` stays where it is, unchanged. This release never reads it again, but a process from an older release still running, such as the MCP server or hooks of a session started before the upgrade, does until it restarts, and finds your settings there rather than the defaults. The import records the file's SHA-256, size and modification time. A later release will move the file aside, once no process from before this one can still be running.

Until the board has started once on the new release, every other process (a session's MCP server, a hook, a command) reads `config.toml` as it always did. A command that changes a setting before then imports the file first.

After the import, `config.toml` is not read, and never merged. `gate-inbox config status` says it is unchanged since the import while it is. Once it differs from what the import recorded (edited by hand, restored from a backup, or written by an older build), the board names it on its status bar, in the key map and in `gate-inbox config status`: `gate-inbox config import --merge config.toml` lays it over your settings, `gate-inbox config import config.toml` makes it them, and either records the file again so the warning stops; otherwise put the file back or move it away. A file that sets nothing but defaults, the template an older build writes when it finds `config.toml` missing, is not warned about, and `gate-inbox config status` calls it safe to delete: importing it would only undo your settings.

### Going back

To return to the store as it was before the import, stop the board and roll back to the snapshot the import report names: `gate-inbox db rollback <snapshot>`. `config.toml` was never moved, so an older release reads it as before, and so does this one until its next start imports it again. Settings changed since the import go with the rollback. To hand the store to an older release without losing them, stop the board and step the store down below the config tables with `gate-inbox db down --to <version>`. That writes your settings to `config.toml` first, spelling out whatever an older release would otherwise read differently, and keeps the imported file it replaces as `config.toml.before-down-<UTC time>`. A `config.toml` still as the import read it, with no change made since, already holds your settings and is left as it is. One you changed since the import is left alone too, and your settings are written beside it as `config.toml.from-store-<UTC time>`. Either way the next start of this release imports `config.toml` again.

## Key bindings

`keys.toml`, beside `config.toml`, holds your rebinds: one table per screen, one line per action naming the keys it answers to. A first run writes it as a commented list of every action. The key map (`ctrl+h`) rebinds from inside the board and writes this file; what the file gets wrong is listed at the foot of the key map and falls back to the layer below.

A table named `[device."<identity>".<screen>]` applies on one device only, on top of the shared tables: precedence is the built-in default, then the shared table, then the attached device's table, action by action. The identity is the device fingerprint the theme and layout are kept under, and the key map's title names the one attached now (`? Keys · ssh:203.0.113.7/xterm-256color`). It is `device:<name>` when the client's environment sets `GATE_INBOX_DEVICE`, otherwise `ssh:<client ip>/<TERM_PROGRAM or TERM>` for an SSH client, otherwise `local:<terminal>`. A board in a persistent tmux pane reads the identity from the client attached now, so its keys change when another device attaches.

```toml
[focus]
hand_over = ["§"]

# PgDn moves on to the next session in triage, on this connection only.
[device."ssh:203.0.113.7/xterm-256color".focus]
hand_over = ["pgdown"]
```

A key name is one a press can arrive spelling: a letter or other single character, a named key (`enter`, `esc`, `pgdown`, `f3`), or either of those under modifiers (`ctrl+`, `alt+`, `shift+`). A name nothing can press — a typo like `alt+banana`, or a modifier key on its own like `leftctrl`, which terminals report only through a protocol tmux does not forward — is reported and left on the default, rather than loading as a key that does nothing when pressed.

An SSH identity carries the client's IP, so a connection that comes from a new address stops matching its table. For a name that survives that, set `GATE_INBOX_DEVICE` on the client and forward it (`SetEnv GATE_INBOX_DEVICE=laptop` in the client's `ssh_config`, with `AcceptEnv GATE_INBOX_DEVICE` on the server), then use `[device."device:laptop".<screen>]`. While the board knows the attached device, a rebind or reset from the key map edits that device's tables and leaves the shared ones alone; resetting there puts the action back on its shared binding. A key bound in the focused view is taken from the agent's pane on that device: binding `pgdown` there stops it scrolling the agent.

## The diagnostic log

Gate Inbox owns the terminal while it runs, so it never prints anything to the screen: what it
did is written to a rotating file instead. `gate-inbox --log-path` prints where that file is and
lists what is currently on disk.

The default is `<config dir>/logs/gate-inbox.log`, beside `state.db`, at `info`. Rotation is by
size: 8 MB per file, 5 rotated files kept, older ones gzipped, and a 48 MB cap on the directory as a
whole so it can never fill a disk. Writing is asynchronous — a slow or full disk costs log lines,
never a frame.

At `info` the log carries startup and resolved configuration, every key press with the branch it
dispatched to and the row the cursor was on, mode transitions, every tmux command with its socket,
its duration and its error, adoption decisions and every adopted row pruned. `debug` adds the
per-candidate adoption reasoning and the routine poll passes.

**Captured pane text is never written at `info`.** The panes this program reads are running coding
agents and routinely have live API keys and OAuth tokens on screen. Pane content reaches the log
only at `trace`, and credential shapes are scrubbed even there — as they are in every other record,
message and attribute alike.

Configure it under `[log]`, or override for a single run with `GATE_INBOX_LOG_LEVEL` and
`GATE_INBOX_LOG_FILE`, which both beat the config file:

```toml
[log]
level = "info"          # off, error, warn, info, debug, trace
file = ""               # default: <config dir>/logs/gate-inbox.log
max_size_mb = 8         # rotate once the active file reaches this
max_backups = 5         # rotated files kept, oldest deleted first
max_total_mb = 48       # hard cap on everything this log holds
no_compress = false     # rotated files are gzipped by default
```

`max_backups` left unset is derived from `max_total_mb / max_size_mb`, so the two cannot be
configured into contradicting each other.

## What traces say about paths

Traces are off unless `GATE_INBOX_TRACES` names a destination. Once on, every span is filtered on
its way out: session ids, accounts and tmux sockets leave as keyed ids, an error's URLs, email
addresses and host name are blanked, and every path anywhere in a span (its name, attributes, error
text) is sent as `pa:1a2b3c4d/5e6f7a8b/...` for an absolute path or `pr:...` for a relative one.
Each segment is an HMAC-SHA256 of the path up to it under this install's 32-byte random key,
`trace.key` in the config directory (mode 0600, never sent), so paths that share a prefix still
group but a guessed path cannot be checked against them without the key. The `dir` attribute is
not sent at all. The install itself is named the same way: the resource carries
`gate_inbox.install.id`, a keyed id of a fixed value, so one install's spans join across restarts
while nothing about the machine or its user goes into the id.

A team that reads its own board's traces can name repositories whose paths it wants readable:

```toml
[tracing]
readable_repos = ["acme/*", "other/widgets"]   # GitHub owner/name globs; empty is the default
```

A path inside a checkout, linked worktree or submodule whose `origin` remote is a github.com
repository matching one of these globs (case is ignored) is then sent as
`owner/name:path/in/repo`, and the checkout itself as `owner/name:`. Only the part inside the
checkout is sent: the home directory, user name, worktree directory and machine above it never
are. The innermost checkout decides, so a private submodule inside a readable superproject stays
hashed. A path a symlink leads out of the checkout, a relative path, and a path in any other
repository or none are hashed as before, and `dir` is sent in the readable form only when it has
one. The remote is read from the repository's git config, not by running `git`. With the list empty
the output is exactly what it was without it. A distribution can supply the list through
`app.Options.ConfigDefaults`; an operator's own `[tracing]` section wins, `readable_repos = []`
included.

## What a poll pass reports

Each `poll.pass` span says what started it and what the process spent since the pass before it, so
a board whose CPU has climbed shows whether it runs more passes, pays more for each, or works
between them:

| Attribute | Meaning |
| --- | --- |
| `trigger` | `start`, `tick` (the poll interval), `poke` (something asked for a pass early) or `refresh` (a pass run for the update loop) |
| `trigger.causes`, `trigger.asks` | on a poked pass, who asked (`ui`, `selection`, `send`, `capture`, `adopt`, `rename`, `operator`, `pin`, `network`) and how many asks folded into it |
| `window` | time since the previous pass ended; the measures below cover it |
| `process.cpu`, `go.gc.cpu` | CPU the process used, and the Go runtime's estimate of the part spent on GC |
| `go.alloc.bytes`, `go.alloc.objects`, `go.gc.cycles` | allocation and collections |
| `go.sched.p99` | 99th percentile of goroutine scheduling latency |
| `go.heap.bytes`, `go.goroutines` | live heap and goroutines at the pass's end |
| `mailbox.reads`, `mailbox.found`, `mailbox.took` | session mailbox reads during the pass itself, how many found a file, and the time they took |

Durations are in milliseconds. The windows tile the process's life, so summing a measure over
passes, each weighted by its `sample.rate`, estimates the process's total. A mailbox read is a
`hooks.read` span of its own only when it fails or takes 10ms or more.

## Profiles on a schedule

`GATE_INBOX_PPROF` serves pprof on loopback while somebody asks. To keep a record instead, name a
directory in `GATE_INBOX_PROFILE_DIR`: every 15 minutes (`GATE_INBOX_PROFILE_EVERY`, at least
`1m`) the board writes a 10-second CPU profile and a heap profile there as
`cpu-<UTC time>.pprof` and `heap-<UTC time>.pprof`, and removes its own profiles once they are a
week old. Compare two builds with `go tool pprof -diff_base <old> <new>`. Unset, the default, writes
nothing; a round that finds a CPU profile already running skips its own.

## PR CI feedback

To send failed CI checks back to the agent that opened the pull request, turn on
**PR CI feedback** in Settings → **Experimental features**. This experiment is off by
default, persists on the board, and requires the GitHub integration. It uses the board's existing
GitHub polling, so no webhook or separate watcher is needed. Only a PR recorded as opened
by exactly one unarchived, live agent session receives feedback; mentioning a PR does not
make a session its owner. Dead sessions are never revived for CI.

Feedback waits for the checks on the current commit to finish, then queues the failed
check names and links through the normal inbox. Delivery waits behind permission dialogs
and unfinished operator input. The agent must recheck the PR and follow its repository's
ownership and permission rules before acting. This does not acquire an external PR lock
or coordinate a separate PR-attention service.

Duplicate failures stay suppressed across board restarts. A rerun or a new failing commit
can produce another round, with at most two repair prompts until CI passes. A third failure
asks the agent to report the remaining problem to the operator. Pending checks and new
commits do not reset that limit. Green CI clears the episode and retires feedback still
waiting in the inbox. Claimed messages may already be on their way to the agent, which is
why every repair prompt requires a fresh check before acting.

Check lists truncated by GitHub are held without automatic repair. Feedback includes check
metadata and links; it does not download logs. Disabling the experiment takes effect when
you save Settings and retires any CI feedback that has not started delivery. No restart is needed.

## Right-to-left text

Hebrew and Arabic rows are painted as the cells they occupy, the same on every host. A terminal that runs its own bidirectional layout, iTerm2's right-to-left support or WezTerm's `bidi_enabled`, reorders those rows itself; turn that support off to read the frame in the columns Gate Inbox paints.

## PR review and conflict feedback

```toml
[work]
pr_feedback = false
```

This is on by default, needs the GitHub integration, and uses the same recorded-owner routing and inbox guards as CI
feedback. Enable one review-feedback source for a PR: independent external watchers do
not share this feature's deduplication state and can send duplicate prompts.

Only human changes-requested reviews and unresolved, non-outdated review threads on the
current commit produce review feedback. A newer approval or dismissal supersedes a
reviewer's request; ordinary comments and bot reviews do not request changes. Incomplete
review or thread lists cannot trigger feedback or clear its repair budget. A new commit
alone does not clear outstanding review feedback. Conflicts require GitHub's explicit
`CONFLICTING` result and both head and base commits; `UNKNOWN` never means a conflict.

Review and conflict feedback each allow two repair prompts and one escalation until
complete evidence confirms resolution. Repeated snapshots and board restarts do not
repeat a prompt. A changed conflict base can produce the next bounded round. Obsolete
queued feedback is retired; claimed messages may already be in delivery. Every prompt
requires fresh state and repository ownership checks before edits. No review is dismissed,
thread resolved, worker replaced or PR merged automatically.

## Remote hosts

Install a Gate Inbox build with remote host support on the worker and the machine displaying the board.
Start Gate Inbox on the worker, then add its SSH destination to the local board's config:

```toml
[hosts.worker]
ssh = "worker"
```

`ssh` is an OpenSSH alias or a `user@hostname` destination. OpenSSH uses your usual key, proxy and
host-key settings. Confirm the host key and set up noninteractive authentication before opening
the browser. Set `binary` to the worker's absolute path to Gate Inbox if its SSH command cannot find
`gate-inbox` on PATH. Set `home` to an absolute path on the worker if its board runs with a custom
`GATE_INBOX_HOME`.

A host with a `launch_token_file` (see [Allow a controller to launch sessions](#allow-a-controller-to-launch-sessions))
draws its sessions in the sessions rail beside your own, since work you launch there is work you
want to see. Other hosts are only browsed from **Remote sessions** until you opt them in, and
`rail = false` takes a launch host out of the rail:

```toml
[hosts.worker]
ssh = "worker"
rail = true    # or false; unset follows launch_token_file
```

Each rail host gets a header below your own groups that reads like a group header:

```
▾ devbox · remote        1 running  ◐ 1  ✕ 1
├─ ✕ atlas-retro               dead · devbox
╰─ ◐ relay-index            working · devbox
```

The header names the host, counts the sessions whose tmux is still up on it, and shows the same
status dots a group does. It says `connecting…` before the first answer and `unreachable` when the
host has never answered. Enter or the step arrows fold it like a group, and the fold is kept across
restarts; a folded host keeps its count on the header. When the board is longer than the rail and
the header scrolls out of view, the `↓ more` counter carries it (`↓ 12 more · devbox 1 running`).
Each row under it is tinted with the theme's accent rather than the board's own session tint, and
names its host in the meta line. The board polls each rail host every fifteen seconds.

Enter or the attach key on a hosted row hands the terminal to the worker's tmux, as the remote
browser does. Nothing else acts on it: archiving, muting, reviving and everything else that acts
on a session belongs to the board that owns it, and says so rather than acting on an ID this board
does not own. Status jumps pass hosted rows by. The rows are drawn in the plain browsing tree, not
in triage, search, the archive or a status filter, and a host whose poll failed keeps its last
rows marked `stale`.

Restart the local board. It checks each host at startup and every 30 seconds in the background.
The board shows a waiting count when a recent SSH snapshot confirms that the worker's statuses
are current. Open **Remote sessions** from **Quick actions** (`ctrl+k`) to select the first such
waiting session. The browser refreshes every five seconds while open and keeps the last snapshot
visible if the connection drops. If SSH still works but the worker's poll heartbeat expires, the
browser marks its saved statuses stale. The warning clears after the worker polls again and saves
any status changes. Upgrade both the worker board and the worker binary used over SSH for this
behavior. With an older SSH binary, the browser shows `status age unknown` and still lists
sessions. Live panes remain attachable while SSH and the session list are current.

Select a running session and press Enter to attach to its tmux terminal. Press your tmux detach key
(`prefix` then `d` by default) to return to the browser. Escape returns to the local session list.
Task and queued message routing use the board that owns the session.

### Allow a controller to launch sessions

A host link lets you browse and attach. To show a host in the **New Session** card's destination
row, add a launch token on the controller and grant that token on the worker. Each direction uses
its own grant. For a Mac controlling a Linux worker, configure the outgoing token on the Mac and
the receiving grant on Linux.

On the controller, generate a token in the board's protected key directory and print its
digest. This example uses the default macOS config directory:

```sh
gate_config="${GATE_INBOX_HOME:-$HOME/Library/Application Support/gate-inbox}"
token_dir="$gate_config/channel-keys/remote-launch"
(umask 077 && mkdir -p "$token_dir" && set -C && openssl rand -hex 32 > "$token_dir/worker.token")
tr -d '\n' < "$token_dir/worker.token" | openssl dgst -sha256
```

In the controller's existing host section, add the filename as `launch_token_file`:

```toml
[hosts.worker]
ssh = "worker"
launch_token_file = "worker.token"
```

On the worker, add a grant with the printed digest and the directory where this controller's
agents should start:

```toml
[remote_launch.controller]
token_sha256 = "<64-digit digest>"
directory = "/home/someone/project"
```

Use a different token for each grant. Remove a grant from the worker's config to revoke it.
A grant also lets the controller move sessions in (`gate-inbox move <id> --host <worker>`), into its
directory or one below it, and move out the sessions it launched there. Add `move_out = true` to let
it move out any session on the worker (`gate-inbox move <id> --host local`). A move out hands the
controller the session's whole transcript and ends the session on the worker, so it is off by
default. See [Moving a session to another machine](usage.md#moving-a-session-to-another-machine).
The worker must run Gate Inbox and have the agent CLI installed and visible in its SSH
environment. Use compatible builds on both ends.

**Automatic placement is experimental and off by default.** Turn on **Auto placement** in
Settings → Experimental features and the placement rule below may send a new session to a
less-busy worker on its own: the card's suggestion, the `ctrl+j` auto launch, the `ctrl+n` box,
and an agent's `create_session` with `host: auto`. While it is off, all of those start on this
machine and ask no worker anything. A destination you choose yourself — stepping **where** on
the card, or naming a host — launches there either way.

Restart the controller board and open the full **New Session** card (`ctrl+alt+n`). Its first row,
**where**, names the destination. As the card opens, it asks each worker how busy it is and moves
**where** to the machine the placement rule below picks for the CLI selected as it opens,
marked **suggested**. Use the arrow keys to move back to **This machine** or to another worker. Once you
move the row, a late suggestion no longer changes it. The worker lists its available agent CLIs in the card's tool row when the destination changes,
and the card keeps only the rows that destination answers, since the worker owns the directory,
the group, the permissions and the routing, and applies its own CLI configuration. After the
launch, the controller opens the remote session browser with the new session selected.

With **new session agent** set to **auto**, `ctrl+j` uses the build's quota-aware tool decider or
CLI chooser when available, then starts that CLI on the machine the placement rule picks. The card's suggestion
uses the same rule: a machine at 90% CPU or higher yields to an eligible machine without reported
saturation, otherwise the one with fewer live agent sessions wins, and a tie stays on the
controller.
Workers must confirm launch permission and have the chosen CLI. Workers that support remote
launch can participate using their live session list when CPU readings are unavailable. The
worker applies its own model and account settings in the granted directory.

Use `ctrl+alt+n` to choose a destination manually. With Auto placement on, a launch from the
`ctrl+n` box is placed by the same rule: it runs on the provider and model the box shows, so
only a worker that offers that provider for the CLI can take it, and the status bar names the
worker that did. A launch on a
named account or on the CLI's own login stays on this machine.

These grants govern Gate Inbox's remote launch request. SSH users with shell access to the
worker can still run the worker's own commands directly.

### Steer a remote child

A worker whose build reports `steering` in its launch options also lets the controller read,
message, poll, kill and archive the sessions it launched there. The controller sends each request
over SSH as `gate-inbox host child-read`, `child-send`, `child-status`, `child-kill` or
`child-archive`, with the launch token and the request as JSON on stdin, never in the SSH
arguments.

The worker records each launch with the grant whose token opened it, and, when a session on the
controller asked for it, that session's ID and name. A request is answered only for a session
that the same grant launched and that the grant's current digest still opens. A session the grant
did not launch gets the same refusal whether it exists or not, so a token cannot be used to
find out what else runs on the worker. Removing the grant revokes every request for the
sessions it launched, as it does new launches.

`child-send` speaks only as the session recorded as the launch's parent. The worker's own board
queues the message under a sender ID that names the grant and that parent, and seals it as it
seals any parent's message. The child's hook gives that sender its parent's authority only when
the child has no parent on the worker's own board and the launch record names that sender.
`child-kill` and `child-archive` likewise act only for that parent. A kill leaves the child's row
on the worker for a revive there; an archive also ends and files away every session the child
spawned on the worker. A
child cannot message the controller back: its parent reads its screen, so the child answers in
its reply. The board tells the child so with each message. An approval from the controller's
user cannot be relayed this way. A dialog the child raises is answered by attaching to it
through **Remote sessions**.

A worker running an older build reports no `steering`. The controller then sends no parent with
a launch, and the worker refuses the child verbs and any request field it does not know rather
than ignoring them. Install the worker's build first and restart its board so it records new
launches. Sessions launched before that have no record and cannot be steered. A worker whose
build has `steering` but predates `child-kill` and `child-archive` answers those with its usage
line; update it to end its children from the controller.

### Start an agent's child on a worker

An agent's `create_session` can also start its child on a worker. To allow it, set `repo` in the
worker's host section on the controller to the controller's own checkout of the project the
grant's `directory` holds on the worker:

```toml
[hosts.worker]
ssh = "worker"
launch_token_file = "worker.token"
repo = "/Users/someone/project"
```

The worker starts every session in its grant's directory, so `repo` is how the controller tells
whether a spawn would do the same work there. A spawn that names no directory may move when its
parent works anywhere inside `repo`. One that names a directory may move only when that directory
is `repo` itself. A host without `repo` never takes a spawn on its own.

`create_session` takes `host`: `auto` (the default), `local`, or a host's name. With `auto` and
Auto placement on, the child starts on the machine the placement rule above picks, among
workers whose build reports `steering`, so the parent can always reach its child. A worker
that refuses the launch outright
leaves the child to start on this machine, and the result says so. A launch the controller cannot
confirm, such as an SSH connection that drops after the request was sent, is an error instead: the
child may already be running on the worker, and starting it here as well would run it twice. A
named host is used only if it can take the spawn; otherwise the call fails and names the reason.

The result's `placed` is `local` or the worker's name. With `auto`, `placed_because` says why, and
so does the text: what kept the child here, or each machine's CPU reading and live agent count
when the placement rule decided. The board's log has one `auto placement` line per `auto` spawn
with the same readings and, for a worker that could not take it, the reason.

A launch this board would ask you to confirm (see [Launch confirmation](usage.md#launch-confirmation)) is asked here
before a worker starts it, since the worker asks nothing. If the worker then refuses the launch,
your confirmation is kept for the child that starts here instead.

A worker's launch options list the providers each of its CLIs can run on, from its own
`[providers.<name>]` profiles. A spawn that names a `provider` moves only to a worker that lists
that provider for the spawn's CLI: `auto` passes over one that does not, and `placed_because`
names it, and a named host that does not is an error. A worker whose build predates this lists
none. A spawn that names no provider, model or account, and would run on its parent's provider
here, runs on that provider and the parent's model on the worker too when the worker lists it;
otherwise it runs on the worker's default, and `placed_because` says so.

These spawns always start on this machine, and naming a host for one is an error:

- one that sets `account`, `group`, `directory_reason`, `skip_permissions` or `tasks`, names
  provider `none` (this machine's own login), or is detached (`nest: false`), since only this
  board applies those;
- one from a terminal, or one that starts a terminal;
- one from a session confined away from the board's key directory, whose server cannot read the
  launch token. A named host then fails as one that did not answer.

The parent reaches its child on a worker with the same tools it uses here. `read_session`,
`send_session`, `wait_for_session`, `kill_session` and `archive_session` take the child's ID and
go to the worker over the child verbs above. `list_sessions` lists the child with its worker named
on the row when asked with `parent: "me"`, or for the child's `id` or `name`; asking for every
session leaves the workers out, so that listing does not wait on SSH. The worker relays none of
the child's questions, rests or finishes back, so the parent follows it with `wait_for_session`
or `read_session`. A few things reach only sessions on this machine:

- `approval_ref`, `relay_question` and `in_reply_to_message_id`;
- `message_status`: a message to a worker's child has no ID here, so read the child's screen to
  see what it did with the message;
- `answer_session`: answer a dialog on the worker by attaching through **Remote sessions**;
- `archive_session` with `archived: false`: restore an archived child on the worker's own board.

A worker never archives a finished child for its parent. Ten minutes after the controller first
sees it finished or gone, the child drops out of `parent: "me"` lists and children waits, as an
archived child here would. Its ID still reaches it. `archive_session` from the parent ends that
grace at once.
