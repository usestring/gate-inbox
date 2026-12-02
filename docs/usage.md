<!-- Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE. -->

# Usage

```bash
gate-inbox
```

Sessions run inside tmux (`gi_*` namespace), so they survive the manager quitting. Inside a session, **Ctrl+Q** detaches back to the manager when your terminal and tmux leave it available; **Ctrl+\\** is an alternate under the same rule. In a full-screen attach, the session footer also shows an inner tmux prefix followed by `d` when configured. When nested inside another tmux, send the inner prefix shown in the footer, then press `d`. If both tmux servers use the same prefix, invoke the outer tmux's `send-prefix` binding; if the outer tmux otherwise captures the inner prefix, configure it to forward that key. `gate-inbox --version` prints the version.

Agent sessions live on tmux's own default server, so `tmux ls` lists them and `tmux attach -t gi_<id>` drives one by hand. Because that server is yours as much as the manager's, the manager never writes a server-global option there, never unbinds a key, and claims `Ctrl+Q`, `Ctrl+\`, `Ctrl+R` and `F3` only when nothing has bound them already — a key you have bound yourself keeps doing what you told it, and the footer's tmux prefix followed by `d` still detaches. Set `tmux_socket` in `config.toml` (or `GATE_INBOX_TMUX_SOCKET`) to put them back on a private server, reachable as `tmux -L <socket> attach -t gi_<id>`.

One more `gi_*` session shows up in `tmux ls` that holds no agent: `gi_poll-anchor`. The manager reads the whole board over a single tmux control-mode client per server, and a client has to be attached to some session — so it makes an idle one of its own rather than joining yours, which would put the manager in your session and let it move the window you are looking at. It runs nothing, and killing it costs nothing: the next poll puts it back. The manager removes it when it quits.

## Keys

Most board shortcuts use `ctrl` or `ctrl+alt`. For do and undo pairs, press `ctrl` with the
action's key and `alt` (Option on Mac) with that same key to undo. The cursor keys `j` and `k`
also work without modifiers. The terminal keeps `ctrl+c` for interrupt and `ctrl+v` for paste.
`ctrl+i`, `ctrl+m` and `ctrl+/` need an enhanced keyboard protocol (Ghostty, kitty, WezTerm,
iTerm2 with CSI u). Other terminals send them as `tab`, `enter` and `ctrl+_`. Inside a focused session the board's own chords
work too and leave the pane for the board: `ctrl+i` triage, `ctrl+f` search, `ctrl+k` quick
actions, `ctrl+s` settings, `ctrl+alt+g` new group, `ctrl+alt+t` new terminal, `ctrl+alt+v`
revive all, `ctrl+alt+w` wake all hibernated, `ctrl+alt+p` fetch reviews, `alt+x` undo
archive and `ctrl+alt+r` rename. Keys an agent CLI relies on (`ctrl+r`, `ctrl+o`, `ctrl+w`,
`ctrl+u`, `ctrl+e`, `ctrl+t`) still reach the agent there.

| Key | Action |
|-----|--------|
| `ctrl+n` | New session with one question, which agent, in a box already holding the CLI you last spawned — then no form, no name, no prompt, in the group under the cursor. Type over the box to pick another — `terminal` among them, for a plain shell — `←→` to cycle, `esc` to back out. Settings → CLIs sets which appear and their order. **new session agent** can use `last used`, `default tool`, or `auto`. Auto asks the build's extension which enabled CLI to start, is offered only when it can answer, and opens the ordinary picker when it does not. When the extension reports quota, the box lists each CLI's quota left and when it resets, and marks the CLI auto would start with "(auto)". |
| `ctrl+alt+n` | New session, asking first (tool, name, directory, optional starting prompt, group picker). The card opens on the tool: type to pick a CLI by name, or arrow through the matches — `terminal` among them, for a plain shell with no prompt or model. From the quick New Session picker, `ctrl+alt+n` opens More options with the selected agent. `ctrl+n` is the fast path, and works from inside a focused session too |
| `ctrl+alt+t` | New terminal tab: a shell under the selected agent, or in the selected group |
| `ctrl+alt+g` | New group (name, parent, start, default path). `start` set to `always at path` pins the path: every session an agent spawns into the group, or into a group below it, starts there unless it asked for a directory at or under the pinned one, which it starts in instead. A directory outside the pin is handed to it as a change-directory step; an agent opts one such launch out with `create_session`'s `directory_reason`. The rail marks a pinned group's dir `pinned`. Outside the board, `gate-inbox create-group <path> --directory <dir> --pin` (or `create_group` with `pin`) creates one pinned, and `gate-inbox pin-group <path> [--off]` pins or unpins an existing one |
| `enter` | Focus session in place (keys go to the agent, list stays) / fold group. An archived session has no live pane to focus, so the row offers attach and `ctrl+u` instead |
| `ctrl+a` | Attach: leave the list and fill the whole terminal with this session's pane (Settings can swap it with `enter`) |
| `F3` | Switch the selected row between the shortened and the full conversation; inside an agent session, between the conversation and the terminal (the default). The focus choice is remembered. Shortened keeps the newest turn full, and hovering a shortened turn with the pointer expands it |
| `ctrl+l` | Back to the previous pane; pressing it again walks further back through the last 10 panes. Sessions are held by id, so a poll, a fold or a filter reordering the board does not move it |
| `ctrl+↑` / `ctrl+↓` (also `ctrl+alt+↑` / `ctrl+alt+↓`) | Focus the previous / next pane in visible list order, wrapping at either end. Works from any board screen, closing menus and dialogs; key-rebinding capture keeps the chord so it can be changed. The Ctrl+Alt aliases avoid macOS Mission Control’s Ctrl+Arrow shortcuts. Ignores status, priority and mute state; skips headings and unavailable panes. Rebind these globally under `previous_pane` / `next_pane` in the list key map. |
| `ctrl+g` | Jump to a pane: search listed sessions by name, title, group, tool or status, then press `enter` to focus one. Works from the list or a focused pane; `esc` returns without switching. Folded groups are opened when you jump into them. |
| `alt+.` | Skip it for now (mute, or mark finished idle), from the list or inside a session |
| `ctrl+m` | Mute / unmute: keep this session out of triage until you unmute it. Its row stays on the list and reads `muted`; `gate-inbox mute <session-id>` does the same from a shell, and `--off` puts it back |
| `ctrl+q` / `ctrl+\` | Inside a session: back to the manager when the terminal and tmux leave the key available. In an adopted pane attached with `ctrl+a` too, and only there: the same pane in your own terminal keeps the key |
| tmux prefix, then `d` | Inside a full-screen attach: back to the manager when the prefix reaches the inner tmux |
| `←` (`→` with the list on the left) | Step into the row, toward the pane: open the session's work, then focus the session; on a group, open it |
| `→` (`←` with the list on the left) | Step out, toward the list: fold the work, or close the group |
| `←` / `→` | Focused, at a prompt edge: `←` at the head and `→` at the end return to the manager. In triage, `→` on a finished session opens the next item instead. The tool's prompt marker (`activity_cutoff`) must be on the caret's row; elsewhere in the prompt, the arrow moves the caret as usual. The **Arrows stay in sessions** flag (Settings → Experimental) sends both arrows to the session at the edges too, so only `ctrl+q` leaves |
| `shift+↑` / `shift+↓` | Reorder the row among its visible siblings: swap this session (or group) with the neighbour above or below. Manual order only — triage and sorted views refuse it |
| `ctrl+e` | Move a session to a group, a terminal into a session, or a group under another group |
| `ctrl+p` | Priority: each press cycles the tier — by default `high`, `medium`, `low`, then none. `priority tiers` in Settings (store `priority_scale`, e.g. `"+2/-1"`) chooses one to three tiers above the default (`medium`, `high`, `urgent`) and zero to three below (`low`, `lower`, `lowest`); a stored tier past the scale shows and sorts as the scale's edge, and keeps its value if the scale is widened again. Higher tiers sort first in the list. In triage, sessions ready for input come first, then priority orders each band (see triage below). `ctrl+p` also works from a focused session; the changed row shows its new tier as a solid badge for a few seconds and the status bar names it |
| `ctrl+alt+r` | Derive a name from the conversation. With `[naming] ask = true`, ask a session started by the board to name itself when its prompt is available. On a group, open the group card on it: name, parent, start and default path |
| `ctrl+x` | Kill the selected session, or the whole subtree under a group: kills the pane, frees the RAM its agent held, and files the row in the archive. A group with no session filed under it, live or archived, is deleted instead, so its name is free straight away |
| `alt+x` | Undo the last kill and restore the affected sessions. Works from the list and from inside a focused session |
| `alt+z` | Undo the latest submission while its turn is active, from the list or a focused session |
| `ctrl+r` | Revive a dead session. On a session that is still running it restarts the agent on the conversation it is already on |
| `ctrl+alt+a` / `ctrl+o` | On a pane started outside the board, or on the toast naming one the board just adopted: `ctrl+alt+a` brings it in (resumed as a board session once idle), `ctrl+o` leaves it off the board, still running (see [Panes started outside the board](#panes-started-outside-the-board)) |
| `ctrl+u` | Restore a session or group out of the archive, resuming what it held. The act is `kill`; the archive is where the row lands, the way a deleted file lands in a trash can. A row left in the archive is deleted for good after 7 days |
| `ctrl+z` | Hotkey menu: send one of your snippets to the selected session (`ctrl+z` also opens it inside a focused session) |
| `ctrl+s` | Settings (default tool, new session agent, theme, terminal background, list density, layout, sidebar, colour, status marks, row detail, ask before killing, sort, key hints, on leaving a session, after hotkey send, session keys, experimental features, snippets, restart flags, CLIs, report a bug, suggest a change, and the version row that updates in place) |
| `ctrl+w` | Filter to sessions that need attention (`waiting`, stuck, `finished`, `errored`); press again to show all |
| `ctrl+y` | Filter to one CLI's sessions (`claude`, `codex`, `opencode`, …), cycling through the harnesses on the board; press through to show all. Applies in the list and in triage |
| `tab` | Enter the next session that needs you, wherever it is in the list. One key per state (waiting, finished, errored, idle, working) ships unbound — rebind one from the key map (`ctrl+h`), or run it from quick actions (`ctrl+k`) |
| `ctrl+f` | Search: session name, the title shown beside it, tool, group, status, what the pane is showing, and what the session has said or run. `tab` in the field switches to title-only search (name and generated title alone) and back. `esc` closes the field and keeps the filter; delete the text (`ctrl+u` wipes the field) to clear it |
| `ctrl+h` | The key map for the current screen, split into common and advanced keys. It opens with its search on: type to narrow it down to one line, `enter` leaves the field, `esc` on an empty search closes it. It scrolls (`↑↓`/`jk`, `ctrl+u`/`ctrl+d`, `g`/`G`). `ctrl+h` opens it from anywhere, including inside a session, and closes it again. Inside a session only the `ctrl+h` chord reaches the key map — plain `h` and `?` go to the agent |
| `ctrl+k` | Quick actions: type what you want to do, `↑↓` pick, `enter` runs it. Each row shows the action's current key, what it does, and the name `keys.toml` gives it, and running one leaves a note with the key that would have done it in one press. Recently run actions lead the list |
| `ctrl+alt+p` | Fetch the pull request reviews asked of you on GitHub into the Reviews row (see [The review queue](#the-review-queue)) |
| `ctrl+q` / `ctrl+alt+q` | Quit from the board (sessions keep running) |

When Claude Code is waiting for permission, the preview shows the request and its choices if the
board can read the prompt. Open the session to respond.

Selecting a dead session previews its saved conversation without starting the agent. The preview
shows why it stopped when evidence is available, its engine and conversation ID, and the original
request when available. Scroll to review older messages; `F3` expands shortened messages. `ctrl+r`
reactivates it and `ctrl+x` archives it. A missing conversation ID or unreadable history is explained in
the preview. Dead describes the stopped process; it does not say whether the work was completed.

Priority defaults to 0 with no marker. Positive levels use green `▲`, `▲▲`, and `▲▲▲`; the negative level (-1) uses a red `▼`. Set a level with `gate-inbox priority <level>` using a number from -1 to 3 or its tier name.

Priority can also give a Claude session a larger auto-compact window, so the work that matters most keeps more context before it compacts. It is off by default. Turn it on with a window in tokens (100000 to 1000000) per tier under `[tools.claude]`:

```toml
[tools.claude]
compact_window = { urgent = 600000, high = 300000 }
```

The tier is the one the board sorts by: the session's own, or a higher one on a group above it. A tier left out of the table, and a session with no tier, keep Claude Code's own window. The window is written as `autoCompactWindow` into the session's own settings file, which the board keeps in step with the tier on every poll. Claude Code reads that file at launch only (measured again on 2.1.310), so a tier changed mid-session takes effect at the session's next revive or restart, and `CLAUDE_CODE_AUTO_COMPACT_WINDOW` in the environment overrides it.

A raise in tier applies on the next poll. A drop waits `compact_downgrade_delay` (default `"10m"`, set beside `compact_window`) and is dropped if the tier goes back up first, so a tier lowered by mistake costs the session nothing. A wait survives a board restart and keeps the time it began. Board extensions read the same held tier off each pass as `SizingTier` (with `LowersTo` and `LowersAt` while a drop waits), so an extension that compacts sessions itself follows it live, with no restart. The session's detail block in the rail shows the result on an `auto-compact` line: `600k`, `600k · lowers to 300k in 7m` while a drop waits, and `claude default now · 600k after restart` while the running session is still on the window it launched with. Where an extension compacts the session itself, its line is the `auto-compact` one and the settings-file window moves to a `claude window` line.

One-off and destructive actions — fork, migrate, restart, restart with flags, account switch, kill-all, fold-all, resize, the archived view, per-state jumps — ship with no key. They all run from quick actions (`ctrl+k`), which shows each action's current key, and the key map (`ctrl+h`) puts any of them back on a key.

Navigation is keyboard-driven. The manager claims mouse reporting so the wheel stays inside the app and cannot scroll the TUI out of view: in a focused session it walks that pane's scrollback, where click-drag also selects pane text and copies it. In a focused agent that tracks the mouse, a click passes straight through to its own clickable UI while a drag still selects and copies; hold `alt` to pass a whole drag through instead, for the agent's own text selection or sliders. In the list the wheel does nothing, since moving the selection with it retargets every key that follows.

Over SSH a browser started on the remote host would open out of sight, so a link the board opens is printed on the plain terminal instead, with the board stepped aside until you press `enter`, and sent to your clipboard with OSC 52 where your terminal accepts clipboard writes. Copies from the board take the same OSC 52 route over SSH, unless SSH forwards an X11 display.

## Walking the queue

Answer a session, leave it, land in the next one that needs a person: `ctrl+q` does this, and until now it only did it inside triage, so someone who answered a session and pressed `ctrl+q` landed back on the board every time.

Settings (`ctrl+s`) has an `on leaving a session` row for it — `list` (the default) or `next`, which gives `ctrl+q` the same walk without a queue having to be armed with `ctrl+i` first. `ctrl+q` moves the session to the back: the queue offers all other eligible work, including work in other groups, before returning to skipped sessions in skip order. New work stays ahead of skipped sessions. Turning triage off and on clears that order. `ctrl+\` stops the walk whatever the setting says, and the focused footer names whichever the key is about to do.

With auto-proceed enabled, a confirmed submission also opens the next session when `on leaving a session` is `next`, even outside triage. Enter alone does not advance: the agent must be seen taking the prompt or dialog answer first.

### Muting a session

`ctrl+m` on a row keeps that session out of triage until you unmute it. A mute is stored on the session, survives a restart, and holds until you press `ctrl+m` again (or `alt+.` on the row). A muted session is not hidden from the list — its row stays and reads `muted` as its status, including in triage where it sorts last — but the triage queue never hands it over, the attention walk (`tab`, `ctrl+w`) skips it, and re-entering triage does not hand it back. Use it for a session you have deliberately set aside rather than one you have just answered: a session that is merely finished leaves the queue on its own.

An agent can set the same flag for a session from its shell or its MCP tools: `gate-inbox mute <session-id>` mutes, `gate-inbox mute <session-id> --off` unmutes, and the MCP `mute_session` tool takes the same `muted` argument. The board picks the change up on its next poll, and the key and the command write the same field.

If Claude Code is waiting on a question, select its row to read the question and choices in the
preview. Open the session to answer.

### Draining full-width

Gate Inbox opens in triage by default and enters the head of the queue. Turning triage off is remembered across restarts.

Triage plus two keys is the whole drain. `ctrl+i` turns triage on and opens the head of the queue,
`alt+\` puts the list away, and `alt+,` hides the footer. Both stay that way as the queue advances, and the
same keys bring them back. Answering is the only gesture: a dialog answered with `1`-`9` or `enter`
hands that session over and promotes the next thing waiting on a person. `alt+.` skips the one in
front of you, `alt+.` skips the row under the cursor from the list, `ctrl+\` stops. The queue is one live queue: a session that reaches waiting or finished while the first pass is walked joins it in place rather than waiting for another `ctrl+i`.

`ctrl+i` scopes the queue to the group the cursor is in, subgroups included; from root or a loose session it takes the whole board. The scope is where the drain starts, not where it ends: once nothing in it is left to hand over, the drain widens to the parent group, then its parent, up to the whole board, and hands over the next session there. The rail follows the widened scope and the status bar names it (`backend/urgent drained — triaging backend`). The drain stops on the list only when nothing on the whole board is left to hand over. It skips muted sessions, sessions still working, and ones already handed over this pass.

Triage puts sessions ready for input above sessions still working. Ready sessions are ordered by priority (urgent, high, medium or none, then low, lower, lowest — whichever the scale uses). Errored sessions follow other unmuted work, and muted sessions sort last. Within each priority, smart triage, on by default, goes by state, in this order: waiting, blocked (an extension's rank), finished, finished and seen, idle, kept warm, errored. A `delegating` parent ranks with working sessions while it waits for its children. Progress updates leave its row available for manual navigation. A child's question can lift the branch. A parent enters triage when it opens a dialog to relay a child's question. Triage can open the waiting child directly when relays are disabled or when a delegating parent has no dialog to answer and the child still needs a person. Once the last result lands and the parent finishes its turn, its result joins the queue. Smart triage puts `background` turns after finishes of the same priority. "Kept warm" is a session whose latest turn was a prompt-cache keep-alive it answered with "ok": nothing in that finish is new, so it sorts at the end of the rail and is handed over after every other resting session. Turning `walk keep-alives` off in Settings (store `triage_keepalives = "off"`) leaves it on the rail only. It does not count as waiting on you, and a session you already skipped stays skipped through it. Your next turn on it, or a message from a session, makes it an ordinary finish again. Dead sessions stay on the board but are never handed over. When triage is handing off only sessions, hibernated sessions come last, after errored ones. While you work through triage, Gate Inbox looks three handoffs ahead and starts hibernated sessions on their saved conversations as measured memory headroom permits. Landing on a session that is still hibernating wakes it on demand. Within one state it hands over the session you turned to most recently first. That is the one whose context you still hold, so going back to it costs less than reloading one you last touched hours ago. Recency only orders sessions that share a priority and state.

Recency counts from your last turn on the session: a snippet, a key that submitted a line or answered a dialog in a focused pane, `gate-inbox send --as-human`, or attaching to its pane and giving it a turn there. Nothing Gate Inbox sends on its own counts: messages from other sessions and from extensions (including a line a helper session relays in your voice), its own notices, name requests, nudges, limit-recovery continuations and launch prompts all start turns, but a session nobody has looked at in hours keeps its place however many of those it has finished since. Attaching and leaving without giving the agent a turn, like opening a finished session from the board, is a look and leaves its place alone. A session you have never given a turn counts from when it was created.

For example, a finished session you last turned to 5 minutes ago goes ahead of a finished session you last turned to 50 minutes ago, and a question of the same priority you last turned to 3 hours ago goes ahead of both. An urgent finished session goes ahead of all three. Time passing reorders nothing; only your next turn moves a session to the head. Nothing lifts an old session up, so a session you keep skipping stays at the bottom of its state. Every walkable session is in the queue, idle ones included, so a session misread as idle still comes round. A recent turn does not delay eligibility; triage uses the reported state without a submission cooldown. "Finished, seen" is a finished session you have opened: opening it acknowledges it and the row turns idle, but triage keeps it in the queue on its last turn until you send it something. Sessions that cannot currently take input stay below queued sessions, regardless of priority, so an urgent working session waits below a lower-priority question. A deadline an extension sets (the cache warden sets one when a session's prompt cache will expire) puts that session ahead of the rest of its priority and state until it passes; it never lifts a session past a better state. A child waiting on a person can lift its parent to the child's state, but a low-priority parent keeps its negative priority even when the child has a higher one. Priority is only read here; smart triage never changes a session's tier.

Turn `smart triage` off in Settings (or store `smart_triage = "off"`) for the strict order: within each priority, questions first, then finished sessions, then idle, each oldest first. Errored sessions follow the rest.

`triage order` in Settings (or `triage_order`) sets the order within each priority and takes effect when you save Settings. The footer shows the current order.

- **Priority then questions** (`priority-first`, the default) uses state within each priority. A saved `questions-first` setting uses this order too.
- **Priority then oldest** (`oldest-first`) goes by how long ago you last turned to a session within each priority. State and deadlines are ignored for that tie-break.
- **Priority · questions only** (`questions-only`) uses the same rail order as the default and hands over only sessions stopped on a question or permission dialog. Other sessions and Reviews can be opened by hand.

If you sit in a working session for three minutes without touching the board, it moves you to the next session that needs a person. Turn `switch when idle` off in Settings (or store `idle_switch = "off"`) to stay where you are.

The rest of the session's controls work from inside it: `ctrl+a` attaches, `ctrl+x` ends the session, `ctrl+n` starts a
new one in its group, `alt+/` copies the agent's session id, `alt+;` steps back to the one you just
left. `ctrl+z` opens your snippet menu over the session in front of you.

### Account headroom score

An extension that runs sessions on several Claude subscriptions can rank them by the weekly quota each would lose unspent at its next reset. That score lives in [headroom-routing](https://github.com/usestring/headroom-routing) as the Go package `github.com/usestring/headroom-routing/headroom`.

## The review queue

Press `ctrl+]` to switch between **Sessions** and **Reviews**. Press
`ctrl+alt+]` to show both queues in one sidebar or return to a single queue.
With both visible, `ctrl+]` moves keyboard focus between them. Click a row
in either queue to switch to it.

Press `alt+]` to cycle which queues triage visits through **both → sessions →
reviews**. Settings → **triage includes** saves the same choice across
restarts.

The review queue, pull request details and review summary editor each show
their available keys at the foot of the review pane.

`ctrl+alt+p` asks GitHub for the pull requests waiting on your review and queues the new ones under **Reviews**. The board fetches GitHub review requests only when you press the key. Three asks count:

- you are requested as a reviewer;
- the pull request carries the review label (`gate-review` by default);
- a comment on it holds the review command (`/gate review` by default).

The label and comment asks are searched only in the organisations named in `orgs`, so with none set only review requests are found. Each new ask gets a 👀 reaction, on the comment for a comment ask and on the pull request otherwise, and the label stays where it is. The status bar says how many asks were new and how many were already queued. A failed search says why, and is never reported as zero reviews.

In **Both**, Settings → **review handoff** controls when triage opens a review chat.

- **After ready sessions** (default) gives eligible sessions across the board their turn first, including finished, idle and hibernated sessions. The Reviews tab comes before errored sessions. Working sessions stay out of the drain until they are ready.
- **By priority** puts Reviews at the priority of its highest-priority pending ask. At equal priority, **Priority then questions** places Reviews after questions and before finished sessions. **Priority then oldest** uses age to break the tie.

The setting is saved across restarts. Reviews takes one place in the triage
queue when it has a new request or a started chat ready for attention. Triage
opens the chat for the highest-priority eligible review. If the chat fails to
open, triage shows the pull request details. Press `ctrl+q` to move on when
you are done.

Each ask is stored once. Fetching it again refreshes its title, size and checks but never brings back one you dismissed. A new ask on the same pull request, such as a fresh review request or another comment, queues it again.

Reviews lists each pull request with its repository, title, author, size, checks
and briefing status. Press `enter` on a review or `s` on its pull request page
to open the chat inside Reviews. In the chat, press `ctrl+k` for **Quick
Actions**, including **View pull request details**, **Open on GitHub** and
**Dismiss review**.

Each entry also shows a **difficulty**: trivial, easy, medium or hard. It is guessed from the change's size. Up to 20 changed lines in at most 2 files is trivial, up to 150 lines in 6 files is easy, up to 600 lines in 20 files is medium, and anything bigger is hard. Failing checks push it up one tier. Choose **Set review difficulty** in Quick Actions to set the tier yourself. A tier set by hand is marked with `*`, applies to every ask on that pull request, and outlasts later fetches.

Difficulty never changes the order by itself: the queue still goes by priority. When you want to choose by difficulty instead, press `D` to set the hardest tier the queue hands over, for example "up to easy" when you have ten minutes. The tab bar names the filter while it is set, as `max easy`; on a narrow rail the count gives way to it. Reviews past it stay on the tab below the rest, and triage passes them by. The filter is kept across restarts. Press `D` until it reads any difficulty to turn it off.

| Key | Action |
|-----|--------|
| `enter` | Open the live review chat |
| `v` | Open pull request details directly |
| `o` | Open the pull request on GitHub |
| `x` | Remove it from the queue. A new ask can queue it again |
| `m` | Merge the pull request on GitHub, after asking; a draft is refused until `t` marks it ready |
| `t` | Turn the pull request into a draft, or mark it ready for review |
| `d` | Cycle the difficulty from trivial to hard, then back to the guess |
| `D` | Hand over only reviews up to a difficulty: each press steps any, up to trivial, easy, medium, then any again |
| `P` | Fetch new reviews |
| `esc` / `q` | Back to the list |

**View pull request details** opens three tabs. The board fetches the details from GitHub and caches them until the head commit moves.

- **Conversation** is the description, then every comment and every review that approved, asked for changes or said something, oldest first, and how many review threads are still open.
- **Files changed** is every file's diff with the old and new line numbers in a gutter, hunk headers, and additions and removals tinted. Each review thread is drawn under the line it is on, open ones with a warm bar and resolved ones muted. A thread whose line has left the diff is listed under its file as outdated, and a file GitHub serves no diff for (binary, or too large) says so.
- **Checks** is every check on the head commit with its own verdict, the failing ones first.

| Key | Action |
|-----|--------|
| `1` / `2` / `3` | Conversation, Files changed, Checks |
| `tab` | The next tab |
| `j` / `k`, `ctrl+d` / `ctrl+u`, `g` / `G` | Scroll a line, a page, to the top or the bottom |
| `n` / `p` | The next or previous file |
| `]` / `[` | Select the next or previous draft |
| `c` | Comment on the marked line |
| `y` / `d` / `e` | Keep, drop or edit the selected draft |
| `a` / `r` / `C` | Approve, request changes, or submit as a comment |
| `s` | Open the review chat |
| `ctrl+k` | Show Quick Actions for the details page |
| `o` | Open this tab on GitHub |
| `x` | Remove it from the queue and go back |
| `m` | Merge the pull request on GitHub, after asking; a draft is refused until `t` marks it ready |
| `t` | Turn it into a draft, or mark it ready for review |
| `P` | Fetch it again |
| `esc` / `q` | Back to the queue |

A failed fetch says why on the page and leaves the header drawn from the queued ask; `P` tries again.

The review is written on the Files changed tab. The review session drafts each finding with the `review_comment` tool instead of posting it, and each draft is drawn under its line, marked as the agent's and as proposed. `]` and `[` walk the drafts; `y` keeps the selected one, `d` drops it, and `e` rewrites it, which keeps it too. `c` comments on the line marked `▸`, the first diff line in view, and your comment starts kept. Drafts from an earlier commit are marked stale. They appear at the end of their file rather than beside a line on the new diff, and are left out of the review along with drafts whose line is no longer on the diff.

`a`, `r` and `C` open the review's summary above the diff, saying how many kept drafts go with it. `enter` submits one review to GitHub with the kept drafts as its inline comments, pinned to the head commit the page shows, so a push since then fails the review rather than placing comments on lines that moved. Once GitHub accepts it the ask leaves the queue. In a text box `alt+enter` starts a new line and `esc` cancels. Long text scrolls to keep the typing cursor visible; `↑`/`↓` and page keys scroll through it, while `home`/`end` show its beginning or end. Typing or pasting returns to the cursor.

A review session starts with the `prompt` below, where `{repo}`, `{number}`, `{head}` and `{url}` are filled in. It uses the configured CLI, model and directory, falling back to the default tool and the root group's directory.

`tools` is an ordered preference, not a rotation. The first CLI in it whose account pool reports quota starts the session; a CLI left out is never tried, and `tool` pins one CLI when no list is set. `models` names a model per CLI, so a cheap model can sit on the first choice while a more expensive fallback keeps its own. A CLI the map does not name uses `model`, and with that empty it runs its own default.

With `prepare` on, which is the default, each fetch also starts a review session in the background for every pull request waiting without one, so the briefing is written before you open it. It starts at most five per fetch, oldest ask first, and the status bar says how many it started and how many are left for the next fetch. A prepared ask stays new until you open it. Its entry reads `preparing briefing` while the agent works and `briefing ready` once it rests. `enter` opens the prepared session. If the chat is missing, opening it starts one.

If a queue or PR page fetch finds a different head commit, the old briefing is marked `briefing stale`. Open the chat from the queue or choose **Refresh briefing** in the old chat to start a briefing for the new commit. The old session stays in Sessions so you can refer back to it. Only the newly linked review session can add drafts for that review; existing drafts keep their original commit.

The default prompt briefs the agent from the pull request description, diff, open review threads, checks and mergeability. It prepares the briefing read-only, then waits for your questions or instructions. It can inspect the repository as needed and carry out review or merge instructions within the configured CLI’s permissions.

```toml
[integrations.reviews]
enabled = true                       # false switches the key off
triggers = ["requested", "label", "comment"]
label = "gate-review"
command = "/gate review"
orgs = ["my-org"]                    # where label and comment asks are searched
commenters = []                      # when set, only these logins may ask by comment
ack = "eyes"                         # "none" leaves no reaction
prepare = true                       # brief each new ask in the background
# prompt = "Brief me on {repo}#{number} at {head} ({url}), then wait for my instructions."
tool = "claude"                      # ignored when tools is set
tools = ["opencode", "claude"]       # first CLI whose pool has quota wins
model = ""                           # fallback model for any CLI below
directory = "~/src/my-repo"

[integrations.reviews.models]
opencode = "opencode-go/deepseek-v4.1-flash"
```

### Try it with synthetic data

`gate-inbox demo reviews` opens the real board on a scratch home with three synthetic asks, a
canned `gh` and a scripted review CLI. Nothing reaches GitHub, a model or an account. Press
`ctrl+alt+p` to fetch the asks, `ctrl+]` to switch to Reviews and `enter` to open a chat.
Press `v` from the review queue to see the pull request's conversation, diff and checks.
Press `ctrl+alt+]` to show both queues. The scratch board is removed when the demo exits.
Pass `--keep` to leave it for inspection.

## A second board

`gate-inbox --instance <name>` runs a board beside the first one instead of replacing it. The
instance gets its own home under `<config>/instances/<name>`, its own tmux server and its own review
queue, so fetching and preparing reviews there never touches the first board's sessions. On its
first start it copies `config.toml` from the main board and replaces `tmux_socket` and
`adopt_sockets` with instance-local values; edit that copy to change its tools or review settings.
It does not install the global Claude/Codex hooks, which belong to the machine, and the first board
keeps them. `ctrl+alt+q` quits the instance and leaves the first board running.

## Hotkey menu

Press `ctrl+z` on the list or anywhere including inside a focused session, to dock the hotkey menu at the bottom of the sidebar. It lists your snippets without a text box, because typing a message is what focusing a session (`enter`) is for. Each entry can set `preview` in `snippets.json` to choose its menu text. Without a preview (or with an empty one), the menu shows the `label`, or the actual `text` when there is no label, with whitespace folded onto one line and truncated to fit the available width. For example, `{"key":"r","label":"review","preview":"Check the diff for mistakes","text":"Review the full diff and report any mistakes."}` shows the custom preview while sending the full text. Each snippet's bare key sends it: `t` for continue, `p` for the progress summary. While the target pane holds a choice dialog, `a`–`e` pick choices 1–5 ahead of snippets on those letters; on a multi-select they toggle the corresponding checkbox for you to submit. Without a held choice on that letter, the snippet keeps its key. A snippet may also name a direct `chord` — the defaults use `option+<key>` on a Mac, `alt+<key>` elsewhere — that sends it in one press from the list or a focused session without opening the menu at all, and the footer lists those chords. The menu opener is rebindable per screen in the key map (`ctrl+h`).

Board-wide shortcuts such as previous and next pane can dismiss a menu before jumping. Otherwise, the docked menu handles its own controls first, including `esc`, bare printable keys and `ctrl+y`. Both menus pass other bound chords and named keys to the screen beneath them. The menu follows you between the Sessions list and focused sessions, and closes when a shortcut opens Settings, Reviews or another screen that replaces it. The send menu also passes `enter` through to open or submit in a session. In the launch menu, press a snippet key to start a session.

- On a **session** row, each snippet's key sends it straight into that session's pane, so the agent gets it as a user message without you attaching. The direct chord does the same without the menu. Opened from inside a session, the menu answers that session instead and leaves you where you were. The menu stays open, ready for the next session; Settings (`ctrl+s`) can make it close after a send instead. The one exception is `±`, which fires anywhere without the menu.
- On a session showing a **question** (Claude Code's `AskUserQuestion`) that has a free-text row, a submitting snippet answers it: its text is typed into the "Type something" row and submitted, then read back, so a stock reply like "What would you suggest?" answers the question without you attaching. The text is never matched against the options, even when it names one. A multi-select, a question without a free-text row, a permission prompt and a snippet with `autoSubmit` off still refuse the send and leave the dialog for you, as every dialog did before.
- On a **group** row there is no pane to send to, so the menu says to select a session. `ctrl+n` and `ctrl+alt+n` start a new agent in the group.

Settings → **experimental** contains optional features, all off by default.

**PR CI feedback** sends failed checks to the live agent that opened the pull request. It allows up to two repair prompts until CI passes and requires the GitHub integration. Saving the switch takes effect immediately; turning it off retires feedback that has not started delivery. See [PR CI feedback](configuration.md#pr-ci-feedback) for the ownership and delivery guards.

**Memory guard** refuses queued relaunches (account switches, repairs, revives and unpark) while macOS reports warning or critical memory pressure. New sessions and manual board revives are never refused. It is off because the kernel reports warning once swap fills, even with plenty of RAM free, and the guard then blocked revives of hibernated sessions. See [the relaunch queue](configuration.md) for details.

**Compressed focus view** keeps the shortened conversation on screen in focus mode. It is off by default, including for existing users who previously chose the conversation view. Prompt and input mirroring is still experimental; use `F3` to return to the live terminal to see and submit input. Disabling it restores the live terminal whenever a session is focused.

**Prompt suggestions** reads local Claude/Codex history to suggest recurring New Session prompts. On its own it makes no network requests. Disable it to stop history reads and suggestions.

Prompt suggestions is low priority. Matching on how often a prompt recurs adds little on its own; further work is worthwhile only if suggestions learn from context, such as the prompt you usually send next when you run steps in sequence.

**Next step** suggests one instruction for a session that is finished or idle, worked out from what the board already holds about the pull request that session opened. It asks no model and makes no request of its own. Open the hotkey menu on the session: the suggestion is the line beneath the snippets, and `ctrl+y` inserts it into the session's prompt without submitting it, so you can edit it before you send it. Nothing is sent without that key, and no suggestion is drawn while the session is working, starting, errored, or waiting on a permission prompt or question. The first rule that matches wins:

| The session's pull request | Suggestion |
| --- | --- |
| Open, with failing checks | "Fix the failing checks on `owner/repo#N`", naming up to three of them |
| Open, with unresolved review threads or changes requested | "Address the N open review comments on `owner/repo#N`", or "Address the requested changes" when the threads are not held |
| Open, with nothing for the agent to do (checks running, awaiting review, or green and approved) | None. Merging stays your decision, so it is never offered as a one-key prompt |
| None, and the session's checkout has uncommitted changes or commits its remote's default branch lacks | "Commit this work and open a pull request for it", or "Open a pull request for this branch" |
| Merged, with none still open | A hint that it merged, naming the key that archives the session. `ctrl+y` does nothing here, because archiving ends the pane |

A pull request is the session's when the board saw the session open it, or when it merges from the branch the session's checkout is on; one the session only mentioned is ignored. Review threads are counted only with `[work] pr_feedback = true`, which is what makes the board fetch them; without it the second rule relies on GitHub's "changes requested" verdict. A pull request remembered from the last run is not used until GitHub has answered for it again, and the feature needs the GitHub integration on. A check name is repeated only when it looks like a job name (letters, digits and a little punctuation, 40 characters at most); any other is counted, not quoted, since the text goes into an agent's prompt. For a session the board did not see open a pull request, it reads the checkout with `git status` and `git rev-list` in the background, without taking git's index lock, at most once every 30 seconds per directory while the menu is open on it. When this and Auto Suggest both have something to offer, this one is shown.

Choose the classifier in Settings → **Classifier** → **Provider**. JEV (TypeSafe) is the default; existing `TYPESAFE_API_KEY`, saved TypeSafe keys and experimental toggles keep working. Clef uses Cloudflare Workers AI: set `WORKERS_AI_URL` to a trusted HTTPS Worker origin with an authenticated `POST /models` route serving `@cf/cloudflare/clef`, then set `WORKERS_API_KEY` or paste its key in the Classifier card while Clef is selected. Upgrade the board and shared MCP server together; older MCP servers keep using JEV. Restart both after changing environment variables. Each provider has its own saved key; its environment key takes precedence. The updated board and MCP server apply provider changes immediately, including launch confirmation, and never sends text or credentials to the other service when a request fails. Selecting Clef without a valid Worker origin and key leaves classification inactive.

The board keeps `TYPESAFE_API_KEY` and `GATE_INBOX_TRACE_SECRET` to itself. It asks the classifier and writes traces from its own process, so no agent needs either, and every pane it opens, agent or terminal, starts without them. A tmux server the board starts never holds them either. On a server that was already running, the board removes them from that server's global environment the next time it opens a pane there. tmux's default server is the exception, because it is yours.

**Auto Suggest** works in existing sessions. With the selected classifier configured, it ranks up to eight earlier submissions from the selected existing session against its last four messages. The suggestion appears beneath the snippets; `ctrl+y` inserts it into the session's prompt without submitting it. Close the menu and focus the session to edit or send it. It never suggests a starting prompt on a group row. When enabled, each ranking request sends up to four messages (500 characters each) and eight submissions (300 characters each) to the selected classifier. A missing key, failed request, or the classifier's “none” choice leaves the menu without a suggestion.

With **Prompt suggestions** and **Auto Suggest** both on and a classifier configured, it also ranks the New Session prompt's suggestions. Once at least two recurring prompts match the draft, it sends the draft and up to eight matching recurring prompts (300 characters each) to the selected classifier, and its pick moves to the front of the suggestion line, marked `jev` or `clef`. Nothing else from your history is sent. Turning either feature off stops these requests, and missing classifier configuration, failed request, or “none” choice leaves the local order.

**Finish check** reads a managed Claude session when its row turns finished. It sends the first work prompt (up to 6,000 characters), up to four recent user and assistant turns, and any current status report to the selected classifier. The four-turn window keeps the latest user request when it differs from the opening, and each turn is limited to 1,500 characters. The classifier judges whether the recent work concerns the original request, whether it fulfills every required outcome, and whether missing Chrome access stopped it. A completion notice requires scores of at least 80% for both goal alignment and completion, and at most 20% for missing Chrome. If aligned, unfinished work was confidently blocked by missing Chrome, the board can resume the conversation with `--chrome` once per session. A missing or unclear opening prompt, an unrelated end state, or insufficient completion evidence leaves the session available for review. Enable [collection mode](configuration.md) to save only the sessions the check would flag as complete.

**Auto group** files a session left at the root into a group by what it is working on. Once per poll pass it takes one loose session (no group, no parent, an agent rather than a terminal) whose agent has named it, or that has run five minutes unnamed, and sends its name, directory, agent and first prompt (1,000 characters; the transcript's first user turn for an adopted pane) to the selected classifier with one choice question. The choices are every existing group, each name in `[auto_group] presets` that has no group yet, every other loose named session (to start a one-off project group the two share), and none. A preset is created with the session's directory as its default path; a one-off group takes the paired session's name, and the shared directory when both have the same one. Rename either with `ctrl+alt+r`. A session is asked about once per name, so its agent renaming it after the task asks again, and a session you move with `ctrl+e` is never filed again while the board runs. "None", missing classifier configuration and a failed request leave the row where it is.

**Smart copy** acts when you press its key: `'` on the list, or `alt+'` inside a session. It reads that session's latest assistant message, picks out the fenced code blocks, code spans and links in it (up to eight, 1,000 characters each; longer ones are skipped rather than cut) and sends them with the message (1,500 characters) to the selected classifier in one request, asking of each whether the agent wants you to copy it: a command to run in your own terminal, a link to open, a value to paste somewhere. The first one the classifier is at least 80% sure of goes on your clipboard, and the status bar says how many it found. Pressing the key again on the same turn copies the next, in the order the agent wrote them, without asking the classifier again; after the last it starts over. Once the session ends another turn, the next press reads afresh. When nothing qualifies, the status bar says why. It needs a configured classifier (Settings → Classifier), and nothing is read or sent until you press the key.

The run key, `"` on the list or `alt+"` inside a session, reads the turn the same way (sharing the copy key's request) but keeps only the one-line commands the classifier is at least 80% sure the agent left for you to run, and types the next of them into that session as `! <command>` followed by Enter, so the agent's own shell runs it and sees the output. Each press sends one command, in the order the agent wrote them; after the last it sends nothing rather than starting over, so a command never runs twice by accident. Multi-line blocks are skipped. A pane showing a dialog, or an archived, shell or stopped row, gets nothing and keeps the command for your next press; offline, the line waits in the outbox like a snippet.

`esc` closes the menu. Snippets that do not fit on its lines are counted on the last one, and the key map (`ctrl+h`) lists them all.

The new-session form's optional `prompt` field launches an agent with a first task, and its `↑↓` move the caret between rows, `↑` leaving the field only from its top row and `↓` only from its bottom row. It takes `ctrl+v` and its chips too, since a first task is often the screenshot that explains it: paste the design to match or the crash to read, and the agent opens the file on its first turn. Leaving the form without creating the session releases the images it was holding. Tools whose CLI takes the prompt behind a flag declare it with `prompt_flag`, while a persistent CLI with no startup-prompt argument uses `prompt_mode = "send"` (see [Configuration](configuration.md)).

Under `model`, the new-session form has two toggles, both off: `perms` launches the session with its CLI's permission prompts off, and `children` lets the sessions it spawns launch that way. Move to one with `tab` or `↑↓` and flip it with `space` or `←→`. A CLI that cannot skip its prompts (no skip-permissions flag, and no generated config that turns them off the way OpenCode's does) shows `(no flag on <cli>)` beside `perms`, and the form refuses to create the session with it on. Both settings are kept on the row, so a revive or restart comes back the same way (see "Skipping permissions" in [Configuration](configuration.md)).

## Which CLIs you get offered

Every configured tool is offered when you create a session, which is more than most people run. Settings (`ctrl+s`) has a `CLIs` row: `enter` opens a checklist, `space` or `enter` unchecks the tool under the cursor, `esc` saves, and the ones left checked are what the `ctrl+n` form's `tool` picker cycles through. The last checked tool cannot be unchecked, since a picker with nothing in it could not create a session. It only narrows the pickers, so a session already on an unchecked tool keeps running and revives on that same tool. The last row, `request CLI support`, opens an issue for a CLI we do not ship rules for yet.

## Terminal tabs

`ctrl+alt+t` opens a shell tab: a session like any other (same list, same row keys, same `enter`, `ctrl+x` and `ctrl+r`) with your shell in the pane instead of an agent. On an agent, the new shell nests under that session, in that agent's group and directory. On a group, it lands in the group as an un-nested sibling, in the group's default path. On a nested shell it joins the same parent; on an un-nested shell it stays un-nested in that shell's group. Either way it opens in that shell's own directory, so a shell you have `cd`'d somewhere hands the next one the same place. A nested shell is named after the session it hangs under, `terminal-review-done` rather than `terminal-0ab5`, and the next one under that session counts up to `terminal-review-done-2`; a shell with no session over it keeps the generated name, and `ctrl+alt+r` renames any of them. Its status rests at idle throughout: turn tracking belongs to agents, and a shell has no turns.

The shell is the `[tools.terminal]` block in [config.toml](configuration.md). It ships with no command, which leaves the pane on `$SHELL`; set one to open a different shell. What marks it as a shell is `shell = true`, not its name, so a `[tools.terminal]` block you wrote yourself stays the agent CLI you meant it to be.

Shells live in the tree with the agents they belong to, marked with `❯` where an agent carries its status dot. `ctrl+e` on a terminal moves it onto an agent (nests under that session) or onto a group (un-nests into that group). A group's dots and counts describe its agents, so only agent work shows as in progress.

**The keys that write into a pane refuse a shell.** `space` pastes its text and presses Enter, so on a shell a sentence meant for an agent would run as a command. It says the row is a shell and sends nothing; enter the session (`↵`) to type there, where what you type is plainly a command. Forking says the same, since a shell has no conversation to fork.

A shell left on its empty command carries no session id, so `gate-inbox rename` run inside one cannot find its session. Rename it from the list with `ctrl+alt+r`. Give the block a command and the pane gets an id like any other session.

## Launch snippets

Press `ctrl+z` to open snippets, then `ctrl+z` again to switch to launch snippets. Press a snippet key to start a new session with its text as the first prompt. The menu closes completely and the new session takes focus, even when ordinary snippets are set to keep the menu open. Launches use the configured default CLI and the selected group's directory. They also work from a focused session or an empty board.

Launch snippets live separately in `launch_snippets.json`, beside `snippets.json`. Each entry has a `key` (a letter a–z, digit 0–9, `§` or `±`), an optional `label` or `preview`, and `text`. A first run supplies `1` for **clear disk space**. For example:

```json
[
  {"key": "1", "label": "clear disk space", "text": "clear disk space"},
  {"key": "r", "label": "review changes", "text": "Review the changes in this working tree"}
]
```

Edit `launch_snippets.json` to configure launches; the file reloads each time you enter the category. `ctrl+z` switches back to ordinary snippets; `esc` closes either category. Launch keys never answer a dialog or send text to an existing session. Direct chords and `autoSubmit` apply only to ordinary snippets.

## Opening the snippets file

Settings (`ctrl+s`) → **snippets** opens `snippets.json` in your editor. Gate Inbox takes the first of these it finds: `editor` in [config.toml](configuration.md), `$GATE_INBOX_EDITOR`, a GUI editor on `PATH` (`code`, `cursor`, `windsurf`, `zed`, `subl`, `idea`), then `$VISUAL` or `$EDITOR`, and last a terminal editor on `PATH` (`nvim`, `vim`, `nano`, `vi`). The environment comes before the terminal editors because it usually names the editor you set for git commit messages; the terminal editors come last because they are a fallback rather than a choice you made, and they are there so the file opens on a machine that has never been configured.

The line is run directly, never through a shell, so nothing in it is expanded and an `.envrc` that sets `EDITOR` cannot smuggle a command in behind it. Arguments are allowed, and quotes group one that carries a space: `editor = "code -n"`, `editor = "open -a 'Visual Studio Code'"`.

A known windowed editor (the six above, plus `open` and `xdg-open`) starts detached and the manager stays on screen, with the status line naming what opened. Everything else takes the terminal over the way an attach does and hands it back on exit — that way round because a terminal editor started detached would have nowhere to draw, while a windowed one launched this way only costs a repaint.

Each entry is a `key`, an optional `label`, an optional `chord`, the `text` it types, and `autoSubmit`. The `key` is a single letter a–z, `§` or `±`, pressed as-is in the hotkey menu. The optional `chord` is a direct binding that sends the snippet in one press without the menu, e.g. `option+c` (`alt+c` works too). For a symbol, name the character shift types — `option+!`, not `option+shift+1`. The defaults use `option+<key>` for the lettered entries and leave `§` and `±` on the menu. Option letters that the key map leaves free can send snippets. The terminal must send Option as Meta (Option as Alt) for them to arrive. A lettered entry with no `chord` field keeps `option+shift+<key>`, so a file written before the field existed loses nothing, and a file written before the defaults moved keeps the chords it names: edit them to `option+<key>` to switch. Write `"chord": ""` to leave a letter on the menu alone. A chord the key map already uses stays the manager's, and the key map (`ctrl+h`) says so. With `autoSubmit` true the key presses Enter after the text, so the session is answered in one key; false types the text and leaves it in the prompt for you to finish and send. An entry without the field submits, which is how every snippet behaved before it was a choice. A first run writes `yes`, `continue`, `tldr`, `wake up`, `needs?`, `fix it`, `judgment`, `ask again`, `try again` and the `p` progress summary, all submitting.

Inside a session every `ctrl` combination reaches the program running there, `ctrl+o` included: Claude Code shows more lines with it, and in a [terminal tab](#terminal-tabs) `nano` writes the file out.

## Sessions in their own checkout

In the New Session form (`ctrl+alt+n`), set the directory to a checkout of your repository and press
`F2` to list its existing worktrees by branch and path. The checkout containing the form directory
is marked current. Type to filter by branch or path, use the arrow keys to highlight a match, and
press `enter` to fill the directory field. `esc` returns to the form without changing the directory.
The picker requires Git 2.36 or newer.

The form keeps the group's default directory. If your last New Session in that repository used a
different checkout and it still exists, the form shows its branch and path below the directory.
Press `F4` to fill the directory with that checkout, then `enter` when you're ready to launch.

Create worktrees with your repository's own tooling first. You can also enter the path directly,
use `spawn --directory`, or set `directory` on the MCP `create_session` tool. The board treats the
checkout as any other directory: nothing follows a rename, and deleting the session leaves it in place.

## Killing and reviving sessions

`ctrl+x` kills a session that is holding RAM you want back, and on a group row it kills every live session under it; killing every live session in view runs from quick actions (`ctrl+k`). Each asks to confirm first, and what it kills is the tmux session, not the record: the row stays in the tree, marked `dead`, with its name, group, and conversation id intact.

`ctrl+r` relaunches a dead session under its old id, keeping its name, group, and history. When the manager holds that session's own conversation id, revive resumes **that exact conversation** through the tool's `resume_by_id_command`: `claude --resume {id}`, `codex resume {id}`, `opencode --session {id}`.

The id arrives one of two ways: tools with a `session_id_flag` launch under an id the manager mints, and tools that mint their own are read back by a `session_store` capturer (`codex`, `opencode`). Without an id, a tool with a `resume_picker_command` opens its own session picker in the pane on revive (`claude --resume`, `codex resume`), so you pick the conversation. A tool without one falls back to `revive_command` (`opencode --continue`), which resumes the working directory's most recent conversation, and the manager says so in the status line, since sessions sharing a directory would otherwise land on the wrong one. On a group row `ctrl+r` revives every dead session under it, and Revive All in quick actions (`ctrl+k`) revives dead sessions in view. Bulk revive, bulk restore, and automatic resume on reopen leave rows that require the tool's picker in place. Select one of those rows to choose a conversation. Bulk actions continue after a failed launch and report the first error.

A start never stops to ask about panes that are gone. The board opens on the list, and each session that stopped without you ending them is marked `↻` on its row, with one line on the status bar saying how many. The attention filter (`ctrl+w`) keeps marked rows. `ctrl+alt+v` runs Revive All for the current view. `ctrl+r` on a session row revives that session. A mark lasts until that row is revived; a session you revive and lose again is a new loss, and the next start marks it again.

Only a session that died is marked, never one you ended. The board tells them apart from what it records as it happens:

- **Ended by you, never marked:** a kill from the board, the CLI (`gate-inbox kill`), the MCP tool or an extension; an archive; `gate-inbox park` (which `unpark` brings back); an agent you quit yourself with `/exit`, which leaves exit status 0 (ctrl+c's 130 counts too); and a pane you closed in tmux (`kill-pane`, `kill-window`) while its tmux server stayed up.
- **Died, marked:** the tmux server it ran on is gone or was restarted after it launched (a reboot, tmux itself ending), or the agent crashed, which leaves a non-zero exit status or a signal.
- **Unclear, marked:** nothing settles it either way, such as a stopped job's status. The row says what is known and when it was last seen.

The exit status comes from the pane's launch script, which records the agent's status in `hooks/<id>.exit` under the config directory before it drops to the shell.

## Archiving without being asked

Archiving ends the agent, so `ctrl+x` asks for confirmation by default. Choose **Don't ask again** (`shift+a`) in the kill dialog to archive the session and skip future prompts from both the list and the focused pane. You can change **ask before killing** in Settings (`ctrl+s`). Press `alt+x` (Option+X on Mac) to undo the last kill.

The wide gestures keep their dialog whatever the setting says. `ctrl+x` on a group takes its whole subtree and killing every row on screen (quick actions) takes all of it, and neither is a keystroke aimed at something you picked out — which is what makes a silent answer safe. The wide kill keeps its tick for the same reason it has one.

## Sweeping stale sessions

`gate-inbox sweep` lists the rows nobody is using and what to do with each: archive a session idle or finished for longer than `--idle` (72h by default) or one that ended and stayed on the list, revive one that ended or errored with work or mail still due, kill one parked on a dialog longer than `--waiting`, and check on mail held for a session that is running. Each line carries the MCP call that would carry it out. It reads `state.db` read-only and changes nothing, and `/gi-sweep` runs it from inside a Claude Code session. A hibernated session is resting rather than stale, and is never listed.

`gate-inbox sweep --apply` carries the safe part out, through the same code the archive, revive, kill and hibernate tools run:

- A row proposed for archive that is idle or finished, and that `gate-inbox hibernate` would accept, is hibernated instead. Its row, mail and task claims stay and its next message wakes it, where an archived row is deleted after 7 days.
- Any other row proposed for archive is archived, unless that would lose something: mail not yet typed in, a session under it that is still on the board (an archive takes those with it), a task claim it holds, a background task or shell running under it, or a `--keep` its spawner asked for. Such a row is held, and the report says why.
- A revive starts a process and a kill loses the question a session is waiting on, so both are held unless you pass `--revive` or `--kill-waiting`. `--force` archives or kills a row despite what it would lose.
- Terminals, panes the board adopted, the session running the sweep and the sessions above it are always left alone, and so is a row whose status moved after the sweep read it.
- The board has to be running. Every check starts from the status it last wrote, so with no board polling an apply refuses rather than act on statuses that may be days old.

The report then lists every proposal with what became of it: `hibernated`, `archived`, `revived`, `killed`, `held` or `failed`. `--json` carries the same under `applied`. `--apply --dry-run` makes every check and prints that list without changing anything. An agent running `/gi-sweep` only proposes; it passes `--apply` when you ask it to apply the sweep.

## What Gate Inbox costs in tokens

`gate-inbox tokens` prints, for each UTC day, the tokens Gate Inbox put in front of an agent's model, split by feature:

| Feature | What it counts |
|---|---|
| `message` | Agent messages from `send_session` and `send_children` |
| `notice` | Board notices: child rests and the board's own warnings |
| `extension` | Messages an extension queued |
| `operator` | Lines sent from a shell |
| `brief` | `create_session` briefs |
| `mcp` | Gate Inbox MCP tool results, broken down by tool |
| `hook` | Hook notes, broken down by hook |

It also lists each delivery that woke a session idle for more than 5 minutes or more than an hour. For each one it shows the cache write and cache read of the turn that delivery started, read from the Claude Code transcript.

Each event names the feature, the sending session and the receiving session. Tokens are estimated: characters divided by a ratio for each kind of text. The ratios were measured with Anthropic's `count_tokens`, and `--json` prints them with the data. There is no exact count because `count_tokens` is a network call.

The ledger lives in `state.db` and is kept for 30 days. Nothing leaves the machine. Set `GATE_INBOX_TOKEN_TELEMETRY=off` where the board and the sessions are launched to stop recording. A hook from outside Gate Inbox can add its own text with `gate-inbox tokens record --feature <name>`, with the text on stdin.

## Restarting a session on the conversation it is on

`ctrl+r` on a running session ends the agent and brings it straight back on the same conversation, so the history is there and the process is new. That is the difference that matters: a session reads its skills, its settings and its MCP servers when the CLI starts, so an agent that has been up since before any of those changed is answering with the old ones and has no way to reload them from inside. Restarting from quick actions (`ctrl+k`) buys the same fresh process by throwing the conversation away, which was never the answer to "the tools are stale". It asks first, and `n` leaves the agent running.

A running session with a dead child under it keeps the older meaning: that press is about the child, and `ctrl+r` revives what is dead beneath it.

## Restarting a session on an empty context

Restart (quick actions) keeps the row and drops the context: same name, group, tool, and working directory, launched on a conversation the agent has never seen. It is what you want when a session has piled up context you are done with, where reviving it would spend the budget re-reading history or land straight in a compact.

It asks to confirm first, and it works on a live session too: the running agent ends, then the fresh one launches. The conversation it was on is retired rather than resumed: the manager mints a new id for tools that take one (`session_id_flag`) and captures the new one for tools that mint their own (`session_store`). The retired conversation is left on disk untouched, and the row stops pointing at it, so a later `ctrl+r` resumes the conversation the restart started rather than the context it dropped. The row changes hands only once the new agent is up, so a launch that cannot start (a tool gone from `PATH`, a directory that moved) leaves the session on the conversation it had, still there for `ctrl+r`.

## Restarting a session with extra flags

Restart with flags (quick actions) is restart on an empty context carrying extra CLI flags: same row, fresh conversation, plus the flag set you pick. It is what you want when the session needs a capability it was launched without -- most often Chrome, via claude's `--chrome` flag, for a session that needs your signed-in browser.

The picker lists your `restart_flags.json` presets; a bare key restarts with that set, and the confirm names the session and the flags before `y` ends the running agent. A first run writes one preset, `c` for with Chrome (`--chrome`); add your own flag sets beside it the way you add snippets, and they appear on the next open. Settings (`ctrl+s`) → **restart flags** opens the file in your editor. Each entry is a `key`, an optional `label`, and the `args` string appended to the tool's launch command, so `"--chrome --dangerously-skip-permissions"` restarts with both.

## Panes started outside the board

An agent you start by hand in tmux (plain `claude`, `codex` or `opencode` in any pane) is found by the board's scan, at start and every 45 seconds, and shown on the board as-is: an *adopted* pane. It is somebody else's window with an agent in it, so the board refuses to do to it what it does to its own sessions. Kept as-is, a pane keeps running where it is but misses:

- the board's MCP tools inside the agent: spawning, messaging, tasks (except Claude Code, which gets them through the relay described below, and OpenCode, which reaches them through the `gate-inbox` CLI from its shell);
- the board's launch environment: the `GATE_INBOX_*` variables, extension settings, a fresh account token;
- a known conversation unless Claude Code names it in its session file or, for a Claude Code pane, its first hook after adoption names it, or, for a Codex pane, the first prompt after adoption binds it (see below): fork, migrate, resume, restart, account switch and revive need one;
- the pane's title and colours (the back-to-board keys work there too, see below).

Bringing it into the board fixes all of that, and it is your call: `ctrl+alt+a` on its row brings it in. The pane is ended once it is idle, and the same conversation is resumed as a `gi_*` session on the board's tmux server; a busy pane is taken on the first pass that finds it idle. The flags and `--model` it was started with are not kept, and its environment becomes the board's. A pane whose conversation cannot be read is left where it is and the status line says so, because relaunching a tool that resumes by id on its continue command would pick the directory's most recent conversation instead.

Hook status is the exception: a Claude Code pane kept as-is still reports through hooks, from the moment the board adopts it, without a restart. The board adds one entry per event it needs (`SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `Notification`, `Stop`, `StopFailure`, `PreCompact`, `PostCompact`) to the `hooks` member of your Claude Code user settings (`~/.claude/settings.json`, or the one under `CLAUDE_CONFIG_DIR`), so every `claude` you start loads them. Nothing else in the file is touched: a settings file that is a link stays a link, and one that is read-only or malformed is left alone with a warning in the board's log. Each entry is a few shell builtins that end the hook with no output unless the session runs in a pane the board has adopted, its claude is the one the board found there, the board is running and its binary is installed. So sessions outside the board see nothing, and entries left behind after Gate Inbox is deleted stay silent. A session the board launched carries its own hooks and skips these. In an adopted pane the entry hands the event to `gate-inbox hook global`, which runs the same commands a launched session's hooks run: lifecycle status, a pending `AskUserQuestion` for dialog relay, and the notes on messages typed into it. Each event also names the conversation the pane is in, so the row learns it on the first hook after adoption and follows the pane to a new one after `/clear` or a resume there. Nothing has to be run for this: the board registers them when it starts, the first time included, and checks them again every few minutes while it runs, so entries deleted by hand come back and entries naming a binary that has moved are rewritten. A check that finds them in place writes nothing. The "claude code setup" setting (`ctrl+s`) switches it off, and so does `setup = false` under `[claude_code]` in `config.toml` (see [Configuration](configuration.md#claude-code-setup)); either way the board removes its entries, within seconds for the setting, rather than only ceasing to add them. A board whose config directory is a scratch directory, such as a test's, neither registers nor removes them.

The board's MCP tools reach an adopted Claude Code pane the same way. The board registers an MCP server named `gate-inbox` in your Claude Code user config (`~/.claude.json`, or the one under `CLAUDE_CONFIG_DIR`) through `claude mcp add-json -s user`, so every `claude` you start runs it. It starts instantly and lists no tools until the board adopts the pane its claude runs in; then it starts `gate-inbox mcp` for the adopted session behind it and tells Claude Code its tools changed, so `send_session`, `read_session`, `answer_session` and the rest appear on the session's next turn with nothing restarted. When the board lets the pane go, or quits, the tools go again. A newly installed Gate Inbox takes over at the next idle moment without restarting the session. If the Gate Inbox binary is deleted, the entry answers with sh builtins alone and lists no tools, so Claude Code shows it connected rather than failed; `/mcp` lists it as having no tools. A session the board launched passes its own `gate-inbox` server, which takes the name's place, so the registered one never runs there. An entry under that name that Gate Inbox did not write is left alone. The board keeps it in place, and removes it when the setup is switched off, exactly as it does the hooks; it runs `claude` only when the entry has to change. Claude Code reads a server's instructions only as it connects, and a launched session's delegation steering rides its system prompt, so an adopted session would see neither; instead the first prompt after adoption carries both, once, through the `UserPromptSubmit` hook (beside any note the launch's own hook adds), and a `SessionStart` from a `/clear`, compaction or resume carries them again.

A Claude Code session says so itself as it starts: the `SessionStart` entry leaves a note naming its pane for a running board, which reads it within a second and scans just that pane (the MCP relay above, which starts with every `claude`, leaves the same note), so the session is on the board, with its hooks and tools, about a second after it starts. The note is written with shell builtins, only while the board is running, and only for a pane the board does not hold yet; it also takes a pane the scan alone would pass over, such as a `claude` installed under another name, and one on a tmux server not listed in `adopt_sockets`.

<a id="adopted-codex"></a>An adopted Codex pane gets status, steering and its own identity through two global Codex hooks instead, and reaches the board through the `gate-inbox` command from its shell; it gets no Gate Inbox MCP server. Interactive Codex runs every session's hooks and shell commands in one shared background server, so nothing about the pane tells them apart; what does is the Codex thread each one belongs to. The board adds a `UserPromptSubmit` and a `Stop` entry to Codex's `config.toml` (under `CODEX_HOME`, or `~/.codex`) when `codex` is installed, with the same lifecycle and opt-out as the Claude Code setup (see [Configuration](configuration.md#codex-setup)). Each entry is a few shell builtins that end the hook with no output unless the board is running, holds a Codex row and its binary is installed; Codex sessions the board does not hold see nothing even then. The one thing every Codex user sees is Codex's own review of new hooks, once, the first time a `codex` starts after the board registered them: "Hooks need review", where "Trust all and continue" records the trust in `config.toml`. Gate Inbox never answers it for you, and keeps the entries' text unchanged across upgrades so it is asked only once; "Continue without trusting" leaves the entries off in that Codex, which then gets screen status only.

Once the board adopts a Codex pane it can recover its thread by matching visible conversation text in the pane against Codex transcripts. A unique match binds the thread and backfills its opening prompts; ambiguous or missing evidence is retried on later sweeps. A pane with no distinctive visible text stays unbound until matching evidence appears. It also learns the pane's thread from the next prompt typed there, by you or by the board: the hook carries the prompt and the thread id, and the board's adopted Codex pane whose screen shows that prompt is the row it binds the thread to. Nothing is typed into the pane for this, and two panes showing the same prompt bind neither until a later prompt tells them apart. From then on the row's status follows each turn's start and end, the first prompt carries the board's steering once (how to delegate and talk to other sessions with `gate-inbox spawn`, `send`, `read`, `wait` and `answer`), and a `/new` in the pane, which starts a new thread, is bound and steered again. Codex gives every command its shell tool runs the thread id (`CODEX_THREAD_ID`), so a `gate-inbox` command run there speaks as the bound row, ahead of any `GATE_INBOX_SESSION_ID` the shared server's environment carries. Those commands write the board's state outside the work directory, so a sandboxed Codex asks to run them with escalated permissions. A Codex the board launched carries its steering on its command line and is not steered again; its thread is bound from the session store as before, and its status follows the hooks too.

An adopted OpenCode pane gets the same without a restart, through a plugin rather than an MCP server. OpenCode v2 runs every session you start in one background service, which starts any MCP server once per project directory for every session there and lists it in each session's sidebar, so a server cannot stay out of sight until the board adopts one pane. Instead the board keeps one file in OpenCode's global plugins directory (see [Configuration](configuration.md#opencode-setup)), which the service loads for every session. It does nothing unless the board is running, its binary is installed, and the session shows in a pane the board adopted as an opencode; it never touches a session the board launched, whose own config already carries its row and steering. The service runs a session's shell commands with the environment of the opencode window showing it, so the plugin learns the pane from the session's first shell command after adoption. From then on that session's commands carry the row's `GATE_INBOX_SESSION_ID`, `GATE_INBOX_BIN` and `GATE_INBOX_HOME`, so `gate-inbox send`, `spawn`, `answer`, `rename` and the rest act as the row; the row is bound to the opencode session id, which revive and fork need; and every model request of that session carries the board's steering, written for the CLI because the session has no `gate-inbox` tools. When the board lets the pane go or quits, the next command and request go back to plain. The plugin file is left in place when the board is not running, and stays inert.

The back-to-board keys work in an adopted pane as well. The board labels the pane with an invisible tmux pane option, `@gi_row`, while it holds the row and clears it when it lets the pane go, and its `ctrl+q` and `ctrl+\` bindings detach only a client the board itself attached (`A`), recorded in the session option `@gi_client` for the length of that attach. Your own terminal attached to the same session, and every pane the board does not hold, get the key passed through as if it were not bound. On a tmux server the board does not own, the keys are bound only where your config binds nothing to them, and an attach says which key goes back in tmux's message line.

Other sessions and the CLI still reach it from its row: `send`, `read`, `wait` and `kill` work on it as on a launched session, and `answer` from the session that tracks it. An adopted Claude Code, Codex or OpenCode session's own `gate-inbox` commands, run from its shell, speak as that session, so it can reply to a message the way the message tells it to.

By default the board keeps every adopted pane as it is and never ends your process unasked. When it adopts a pane while it is running, a toast names it with two keys: `ctrl+alt+a` brings it in, `ctrl+o` leaves it out (off the board, still running, and never taken again). The keys answer the toast while it is up, about 20 seconds, whichever row the cursor is on; after that they act on the selected row, and only on an adopted pane. The panes found at startup are counted in one line rather than offered, since that can be every agent you have. An action that needs a restart only a board session can have refuses an adopted pane by offering the way in: restart says `ctrl+alt+a` brings it in, and `ctrl+r` on a live adopted pane asks to bring it in, since restarting it on its own conversation is exactly that. Bringing a pane in waits until it is idle and nobody is attached to it; a pane is never ended while it is working or while you are in it, and a pane that fails to relaunch is left as-is. Take over in quick actions (`ctrl+k`) brings every adopted pane in at once. The "outside panes" setting can take them over once idle without asking (the old default: an idle one on the first pass after startup, a busy one on the first pass that finds it idle), or ignore them: take them off the board without touching the panes, and never take them again.

If a pane runs the same conversation as a dead row on the board (you resumed a board session by hand), the dead row is never marked and `ctrl+r` refuses it: reviving it would start a second agent on one conversation.

### Startup defaults

Settings (`ctrl+s`) holds what a start does with sessions that died, beside what happens to outside panes and whether the board keeps its entries in your Claude Code config:

| Setting | Values |
|---|---|
| on reopen | mark them in the list (the default); always resume the ones that died (an unclear one is marked and left for `ctrl+alt+v`); leave them unmarked |
| outside panes | keep them as-is (the default; `ctrl+alt+a` brings one in); take them over once idle; ignore them (the scan takes no outside pane) |
| claude code setup | automatic (the default): the board keeps its hooks and MCP relay in your Claude Code user config; off: it removes them. Shown as off in `config.toml` when `[claude_code] setup = false`. The Codex hooks have no switch here: `[codex] setup = false` or `gate-inbox codex-hooks uninstall` |

Whatever a default does on the way in is said in one line on the status bar.

## Forking sessions

1. Select a session and run fork from quick actions (`ctrl+k`).
2. Enter a name.
3. Optionally, `↓` to the `perms` and `children` toggles and flip them with `space` or `←→`.
4. Press `enter`.

The fork uses the source session's tool, group, working directory, and conversation history. Its `perms` and `children` toggles open on the source's settings, so a fork left alone keeps them. As on the new-session form, `perms` shows `(no flag on <cli>)` for a CLI that cannot skip its prompts, and the card refuses to fork with it on.

Claude Code offers to resume a large conversation from a summary instead, with the summary preselected. A fork answered that way keeps a summary rather than the responses it was made for, so Gate Inbox picks "Resume full session as-is" for you when that dialog appears in a fork's pane. Other tools, and a `claude` block that clears `fork_dialog_option`, leave the dialog for you.

Claude Code and Codex include default fork commands, and OpenCode forks without one (below). A custom tool needs a `fork_command` in its configuration. The source session must have a captured conversation ID.

OpenCode's TUI has no fork flag, so Gate Inbox forks through OpenCode's own API instead: it copies the whole conversation into a new session (`session.fork` through its newest message) before the pane exists, and launches that copy with `resume_by_id_command`. The fork starts on its own conversation id, so nothing has to be captured and a revive resumes the copy.

## Migrating a session to another CLI

1. Select a session and run migrate from quick actions (`ctrl+k`).
2. `tab` picks the CLI it moves to; the proposed name follows the pick until you type one.
3. Press `enter`.

No agent CLI can resume another's conversation, so a migration is a new session on the target CLI, in the source's group and working directory, whose first prompt points at the source's full transcript on disk (Claude Code's `~/.claude/projects/…/<id>.jsonl`, Codex's rollout file, or `opencode session export <id>` for OpenCode) and says how that file is laid out, to read it from the end back, and to carry on exactly where it left off without redoing finished steps or re-asking what the transcript already answers. When the source is still running, the prompt also names it so the new agent can ask it through `send_session` and `read_session` rather than guess.

The source and new session are linked, marked with `⇄`, and kept adjacent in the normal list. A shared accent-colored `╭─` / `├─` / `╰─` tree connector shows which panes belong together, without adding a group row to navigate through. Reordering either with `J` / `K` or moving it to another group moves both; the link survives a restart. Migrating again extends the same chain. The Initial Prompt panel shows the original task when recorded, while the new agent receives the transcript handoff instructions; its saved task prompt remains available after the source is removed. Search and triage still filter and rank individual sessions by their own state; a connector only joins adjacent visible partners.

The source keeps its current status. Archive it with `ctrl+x` once the new session has taken over, or keep both. The source needs a captured conversation id and a transcript on disk, so a session that has not taken a turn cannot be moved yet, and only claude, codex and opencode conversations can be located.

Agents can do the same: `gate-inbox migrate <session-id> --tool <cli> [--name <name>]` from a shell, or the `migrate_session` MCP tool, including on their own session id to move themselves -- after a usage limit on the CLI they run, say.

Moving a session to another account on the same CLI works the same way: `gate-inbox accounts [--tool <cli>]` lists the named accounts (the `list_accounts` MCP tool), with each one's state beside it when the build's extension can read it (spent until when, how much of each usage window is used, and a suggested account), and `gate-inbox switch-account <session-id> [--account <name>]` moves the session onto one, or back to the CLI's own login when `--account` is left out (the `switch_account` MCP tool). Both run through the same code. The switch restarts the session, so it refuses the session it is run from; move another session that has hit its limit or is resting on a nearly spent account. A new session named onto an account the build reports spent does not launch there: it runs on the account the build chooses instead, and the result says so, or it is refused with the account's reset when the build has no other account.

## Self-naming sessions

Gate Inbox uses existing conversation titles for board names when it can read them. Until then, a new session keeps its generated name. The default adds no naming prompts or instructions to the session. Press `ctrl+alt+r` to derive a name from the conversation, or use **rename it yourself** in Quick Actions to enter a name. Set `[naming] ask = true` to enable agent naming and the bulk prompt sweep.

Newly adopted panes use the conversation title when available. With naming prompts enabled, Gate Inbox can also queue a naming request for an adopted pane that has no title. It waits until the agent is at rest, with no dialog or draft in the input box. The request survives a manager restart, and is discarded if the session receives a name before it is sent.

When naming prompts are enabled, a session spawned from the form with the name left blank gets a placeholder like `claude-a1b2`. Its first prompt asks the agent to run `gate-inbox rename "<name>"` once with a short name for the broad feature of the session (not a single subtask). The directive also tells the agent not to rename again unless you ask. When the first prompt cannot carry the directive (a `/slash` command, or no prompt at all), the manager sends it as its own message once the tool's input box appears in the pane and the turn it launched on has ended. The subcommand drops the name into a per-session file; the manager picks it up on the next poll and updates the sidebar row and the tmux status bar. This works with any tool, since it only needs the agent to read its prompt and run one shell command.

OpenCode sessions skip that directive entirely (`skip_rename_directive`): asking an agent to name itself as its first act, when it has the least context, is what produced the vague names, and the directive prepended to `--prompt` is also the first message its own title model reads. An opencode launch goes out with the prompt exactly as typed, and typed is the word: opencode's `--prompt` fills the composer without submitting it, so the opening prompt is not passed on the command line at all (`prompt_mode = "send"`) but typed in once the composer is up, through the same claim-once pending-input path a message from another session takes, and submitted by the Enter that follows the manager's own paste. Nothing the operator types is ever submitted for them: the only Enters the manager presses are the ones right after its own paste. The board reads OpenCode's `session.title` once it replaces the `New session - …` placeholder. The generated `OPENCODE_CONFIG` registers `/rename`. With naming prompts enabled, `ctrl+alt+r` sends that command and the Gate Inbox MCP server adds naming instructions alongside its delegation instructions. Every managed opencode session launches with `--standalone`: opencode otherwise runs every session against one background service per user, which reads its own environment rather than the launching client's, so the generated config would never reach the agent and the `rename` tool would carry the id of whichever session first started the service. A session launched on a chosen model, or with skip permissions on, gets a config of its own (`mcp-opencode-<id>.json`) carrying that model, since the opencode TUI has no model flag, or loading the skip-permissions plugin.

pi sessions are named from pi's own session file (`~/.pi/agent/sessions/--<cwd>--/<timestamp>_<id>.jsonl`, or `PI_CODING_AGENT_SESSION_DIR`): the row takes the latest `session_info` name, which `/name`, `--name` and the board's extension write, so a pi block sets `skip_rename_directive` too, and an untitled adopted pane of any tool that sets it is never typed a rename request. The same file links a pane to its conversation: a launched pane by the id it was started with, an adopted one the way other tools' are, and for `park` and takeover by the newest session pi keeps for its directory (pi 1.5 overwrites its argv with its process title, so the flags it was started with cannot be read back). That is the id `park` records and takeover promotes with, so `unpark` resumes the exact conversation. pi transcripts are read wherever a Claude one is: history search indexes a pi session's prompts, replies, tool calls and results (system prompt entries and thinking are skipped), `read_session` returns a cursor and the conversation since it, and migrate and the supervisor's rewind hand over a filtered copy holding only the branch pi would resume, cut at its last compaction. A pi copy beside the session file loses its `.jsonl` suffix (`….jsonl.handover`, `….jsonl.rewind`), because `pi --continue` resumes the newest `*.jsonl` in that folder.

omp (oh-my-pi), pi's fork, is read the same way from its own session files under `~/.omp/agent/sessions` for a tool whose block is `[tools.omp]` or sets `session_store = "omp"`. omp's folder for a directory under home is `-<path below home>` (under the temporary directory, `-tmp-<path below it>`), and its file opens with a fixed-width title line that omp rewrites on every rename, which is where the row's name comes from. Migrate and the supervisor's rewind do not hand omp transcripts over yet.

The directive spells the command as `"$GATE_INBOX_BIN" rename "<name>"`, not as the bare name. The manager runs from its own checkout — `go run .`, or a build sitting beside it — so it is on nobody's `PATH`, and every session is launched with `GATE_INBOX_BIN` holding the path to the manager that started it. Use the same variable for any of the subcommands below when you type one yourself; the bare name works only if you have also installed the binary.

A session started with `ctrl+n` is named differently, because it is started with nothing to name it after: no prompt has been typed and the agent has not run a turn. It takes the working directory's own name, counting up (`sample-repo`, `sample-repo-2`, `sample-repo-3`) so a burst of them stays apart on the rail, and no rename directive is sent — that would cost the agent a turn before you had asked it for anything. Instead the manager reads the title the CLI writes for the conversation itself (Claude Code's `aiTitle`, opencode's `session.title`) and puts it on the row, within about half a minute of the conversation having one. Use **rename it yourself** in Quick Actions to set a name and stop following the conversation title.

Sessions you name yourself keep that name. With naming prompts enabled, the first prompt can mention that `gate-inbox rename` is available if you later ask for a new name.

## MCP: how agents discover these commands

Every session of an MCP-capable tool carries the Gate Inbox MCP server on spawn and revive, so its agent sees the whole workspace as native tools with descriptions telling it when to call each: its own session, the other agent sessions running beside it, the groups they are filed under, and the managed terminals. No per-project setup. The server lives in the same binary (`gate-inbox mcp`, stdio) and identifies the calling session through its environment.

The server serves one of three tool profiles, chosen with `gate-inbox mcp --profile core|admin|all` (`all` when the flag is omitted). `core` is the delegation loop: `list_sessions`, `create_session`, `read_session`, `send_session`, `wait_for_session`, `answer_session`, `dismiss_dialog`, `archive_session`, `revive_session`, `kill_session`, `task`, `grant_permission`, `message_status` and `rename`. `admin` is everything else, an enabled extension's tools included, so `core` and `admin` side by side are `all`. A child a session spawned and tracks launches with `core`, under the same `gate-inbox` server name, so its tool names and permission rules read as before; the operator's own sessions, a detached spawn and a session an extension launched for a role keep `all`. A few argument names models reach for are served as the schema's: `timeout_seconds` on `wait_for_session` is `timeout_s`.

Claude Code defers MCP tool schemas behind its tool search and defers them again after each compaction. `send_session` and `report_status`, which nearly every session calls, carry `_meta["anthropic/alwaysLoad"]: true`, so Claude Code loads them up front and the rest stay deferred, `read_session` and `wait_for_session` included: most sessions never call them, and a coordinator loads them with one tool search. Other CLIs ignore the key. An operator who sets `alwaysLoad` on the server in `.mcp.json` overrides it either way: `false` defers both again, `true` loads every tool.

That server is started once by its CLI and then lives as long as the conversation, while the board is rebuilt and restarted under it many times, so a weeks-old session keeps offering the tools of whatever build started it. Every tool says so in its reply once the board is running a newer binary. `create_session` does more than say so: a build that predates nesting would file the spawn with no parent, which cannot be repaired afterwards -- nothing records who asked for which session -- so a stale server runs the spawn through the installed manager under the config directory instead of in its own process, as the calling session, and takes the row back. If that copy is missing or fails, the spawn still happens in process rather than not at all.

| Tool | Action |
|------|--------|
| `rename` | Rename the calling session |
| `list_sessions` | List agent sessions, narrowed by `parent` (`"me"` for the caller's own children), `status`, `include_archived` and `limit`; archived rows are left out unless asked for. Each row is one short line (id, name, status, directory name) in both the text and the structured result; `verbose: true`, or `include_text: false`, returns the full rows (CLI, model, account, group, full directory, parent, spawner, permissions) as before |
| `list_models` | List the model names a CLI accepts, so `create_session` can be given one instead of guessing |
| `create_session` | Start another agent CLI on a named task, as this session's child |
| `place_session` | File a session under this one, or release one of its own children (or a child of a parent that is gone) back to the top level |
| `read_session` | Read what another agent's screen currently shows |
| `send_session` | Queue a message for another agent, delivered once it can read it |
| `send_children` | Queue one message for every session this one spawned, when the whole fan-out needs to hear it |
| `answer_session` | Answer a question one of your own spawned sessions has stopped on |
| `dismiss_dialog` | Cancel the dialog any other session is holding, answering nothing, then optionally queue a message for it |
| `grant_permission` | Give one of your own spawned sessions a permission your user approved, for a limited window, or revoke one |
| `message_status` | Check whether a message you sent, or one sent to a session you spawned, is queued, held, delivered, dropped or answered |
| `wait_for_session` | Park until another session stops working, instead of polling it |
| `revive_session` | Bring a dead session back, resuming the conversation it held |
| `kill_session` | Stop a running agent, keeping its row and last screen |
| `archive_session` | File a finished session out of the active list, or restore it. An archived row is deleted for good seven days later |
| `cleanup_children` | Archive the sessions this one spawned that are done (finished, idle or dead by default), each with whatever it spawned |
| `task` | The shared work list in one tool: `action` is `list`, `create`, `claim`, `finish`, `release` or `delete`; `list` is narrowed by `state`, `mine`, `include_done`, `include_body` and `limit`, and done tasks and bodies are left out unless asked for |
| `reserve_files` | Declare the files this session is editing, and see who else claims them |
| `release_files` | Give those claims back |
| `list_reservations` | See what every session is editing right now |
| `list_groups` | List groups with their default directories and session counts |
| `delete_group` | remove a group whose work is done; sessions still filed there move to the root rather than stopping |
| `create_group` | Add a group heading, nested with a slash path, for work the user asked to file separately; never for a fan-out |
| `list_terminals` | List active managed terminals and their current directories |
| `create_terminal` | Open a terminal under the calling session, or beside it when that session is itself a terminal, unless `nest` is false; `name` labels its row |
| `send_terminal` | Submit a command or send exact keys to a running terminal |
| `read_terminal` | Read the plain-text content currently visible in a terminal |
| `close_terminal` | Close a finished terminal nested under the caller: kill the pane and delete the row |

### Spawning and steering other agents

`list_models` answers what a CLI's `model` argument accepts before a spawn asks for one: the CLI's own listing command where the tool config has a `models_command` (opencode prints several hundred provider/model pairs, so the answer is capped and takes a `filter`), otherwise the names written into the tool's `models`, which are marked as possibly lagging the CLI. A tool with no `model_flag` (and no generated config to carry the model, as opencode has) says so here rather than at spawn time, where the same fact arrives as a refused launch. `migrate_session` moves a session's conversation to another CLI the way migrating from the board does. `create_session` gives an agent the spawn the `ctrl+n` form gives a human: a name, a CLI, a group, a working directory and a first prompt. A session created this way is a normal row in the list, and the manager picks it up on its next poll, so it attaches, revives and forks like any other.

Each field falls back the way the form does. The CLI defaults to the one the calling agent runs. A terminal runs a shell and has no agent CLI to pass on, so a spawn from one must name its tool (`tool` on `create_session`, `gate-inbox spawn --tool <cli>` from a shell) and is refused otherwise, with the configured tools listed. The group and directory default to the caller's, an explicit group uses that group's nearest inherited default path, and an explicit directory wins over both. A name is the agent's to choose and should describe the work; leaving it empty generates a placeholder and asks the new session to rename itself, exactly as a promptless spawn from the form does. Several agents working in one project each get a checkout of their own by being spawned into one: make it with the repository's tooling and pass it as the directory.

The text an agent hands another agent does not have to travel inside the tool call. A spawn brief, a message or a task body runs to pages, and an agent that has already written it to disk would otherwise paste the whole thing into the call a second time. Each text-bearing argument has a file twin the server reads instead: `prompt_file` on `create_session`, `message_file` on `send_session` and `send_children`, and `body_file` on `task` create. Exactly one of the pair is taken, the path must be absolute (a leading `~` is the home directory), an empty or missing file is refused, and trailing newlines are dropped so a file ending in one does not submit an empty turn after the text. The limits are unchanged: a `send_session` message read from a file is still capped at 8000 bytes, because it is typed into a prompt either way.

A spawn is the caller's child unless the caller says otherwise, and the parent is what everything downstream keys on: the list draws the fan-out as a tree, triage folds a child away while its parent is on it, a child's question is relayed to its parent's inbox and answered from there, its rest and finish are reported to the parent, and `send_children` reaches it. `nest: false` detaches the new session into a top-level row that belongs to the user, which is the right thing only for work that is not the caller's — a standalone session the user asked for in another group — and it is the only way into a group other than the caller's, since a nested session lives in its parent's group. A detached session still records its creator in `spawned_by` (and shows `detached: true` in `list_sessions` and `read_session`), but its creator does not track it: no question, rest or finish is relayed to the creator, `answer_session` refuses the creator its dialogs, and `send_children`, `cleanup_children` and archiving the creator all leave it alone. The two talk only on purpose — either can `send_session` the other, and the creator can still `read_session` it. Placing a detached session under a session with `place_session` hands it to that session like any other adoption. A child follows messages Gate Inbox verifies as its tracking parent's, and takes its user's decisions only as relayed answers Gate Inbox has checked: see [the verified parent channel](parent-channel.md). The tool text says so, and it no longer tells an agent to group related spawns: a parent that read that as `create_group` plus `nest: false` spawned seven children nobody was routing to and then had to place each by hand.

Every session the tools hand back now carries `parent_id`, so an agent can see where its own spawn landed rather than infer it from the order of a list. That matters because a spawn can land flat: a session's MCP server is the build it started on, and one older than the nesting path files every child as a sibling of the session that asked for it — the call succeeds, the row comes back looking ordinary, and nothing says the fan-out is not a fan-out. `place_session` is the repair: it files a session under the caller, or with `release: true` takes one of the caller's own children back to the top level. A session may claim a row nobody owns and let go of one it owns; another session's child stays that session's, and rearranging somebody else's fan-out is the board's job. The exception is a child whose parent is gone — archived, deleted, or with no running pane — which any session may release, since its parent never will. The same from a shell: `gate-inbox place <session-id> [--release]`.

`read_session` returns the target's current screen, and its last captured screen once the session has stopped. To an agent it names the session by id, name, CLI and status only, leaves out the frame of Claude Code's input box (its rules, an empty prompt and the mode footer), and replaces a copy of the digest's last result inside the output with `[same text as digest.result]`. A read that names no `view` returns only the last 2,200 characters or so of the screen or delta (about 1k tokens), cut on a line boundary and led by a line saying how many lines were cut and which call returns all of them (`view` `pane`, or `view` `delta` with the same `since`). The CLI's `read` keeps the full row and screen. `kill_session` ends the process and leaves the row dead with its last screen, `revive_session` brings it back on the conversation it held, and `archive_session` files a finished row away or restores it, and a row left in the archive is deleted for good seven days after it was filed.

### A parent answers its own children

A session that spawns another owns what it spawned, and the moment that matters is the child stopping on a question: until somebody answers, the work the parent delegated is not happening. When a child goes waiting on an `AskUserQuestion` its parent is sent a message naming the child and listing every question it asked, with each question's header, options and what the child said they mean, and told to answer with `answer_session`. Claude Code draws a call asking several questions as tabs, showing one question at a time with the other headers cut to fit the pane; the rest are read from the child's transcript, so the parent sees all of them without anything being pressed in the child's pane. `read_session` carries the same list as `digest.questions`. It arrives through the ordinary inbox, so it is delivered when the parent is at rest like anything else.

`answer_session` is the reply path a message cannot be: `send_session` holds text until the recipient is at rest, and a session standing on a dialog never is, so the answer goes in as keystrokes — the arrows and Enter that land on the option named, or the words typed where the answer is nobody's option. A parent that has settled several questions passes them as `answers`, one per question named by number or header; the call visits each question's tab, checks it is showing the question meant, fills the answer in, checks the review page and presses Submit. Words that are not an option go into that question's own free-text row, and "Chat about this", which leaves the dialog without answering, is refused. Only the session that spawned it may answer it; a stranger's row is refused, naming who does own it. A permission prompt and a multi-select stay a person's to answer, and the question keeps standing on the board either way, so nothing here takes the operator out of the loop — it stops making them the first resort.

The same holds for a Codex child, whose questions come from `request_user_input`, which Gate Inbox turns on in Codex's default mode for every session it launches. The call's questions, with their ids, headers, options and descriptions, are read from the child's rollout and merged with the dialog on its screen at any width. Words that are not an option go into the note of the question's "None of the above" row. After the dialog is submitted the answers Codex wrote to its rollout are read back, and anything other than what was keyed is an error. Codex resolves a question nobody answers by itself about two minutes after asking it and carries on without an answer, so the relay goes out as an interrupt and says by when; a question that expires anyway is relayed as expired, and `answer_session` says it expired rather than keying into a dialog that is gone. A question Codex asks through `request_user_input_async` draws no dialog: its answer is the next message the child gets, which `answer_session` sends and reads back. Codex's command, edit and MCP tool approvals, an MCP server's input form, and its folder-trust and update prompts are relayed as drawn and refused, like a permission prompt.

An OpenCode child's question tool is handled the same way: the call's questions come from OpenCode's session store and are merged with the dialog it draws in its composer, whose tab row becomes a "Field 1 of 3" heading on a narrow pane. `answer_session` picks options by number, ticks exactly the boxes asked for on a multi-select (name every option to tick, separated by commas), and types other words into the question's "Type your own answer" row. It checks the Submit page before submitting and the answers OpenCode stored after, so `verified` means OpenCode holds exactly the answers given. OpenCode's permission asks (a shell command, an edit, a web fetch, a directory outside the project) are relayed with the choice currently selected and stay a person's to answer, and a question dismissed at the pane is reported as dismissed.
A child whose own permission system refuses a step cannot be unblocked by an answer: an answer a parent keys in is not the child's user approving anything, and Claude Code's auto-mode classifier refuses, for instance, a `dangerouslyDisableSandbox` call on one. `grant_permission` is the sanctioned way through. The parent names the child, a kind and a value, and how long the child needs it (`expires_in_minutes`, default 120, at most 1440). Unless its user has already approved exactly that, the call is refused with the question to ask them, headed Approval and naming the child, the window and the permission, with the options Grant and Don't grant. The parent asks it word for word with its own question tool and calls again. Gate Inbox finds that dialog in the parent's own transcript, checks the user chose Grant, and spends that answer on this one grant; an answer typed in by the session that spawned the parent does not count. A step that runs several commands, such as a commit, a push and a merge, is one decision: the parent passes every prefix in `values`, and the one question numbers them all and grants them together. Asking again for a set the child half holds asks only for the rest. Passing `message` with the grant queues that instruction for the child once the grant lands, with the user's Grant attached as an attestation, so the child acts on the approval without the parent passing it on a second time. The kinds are `soft_command`, a note to the child's auto-mode classifier that the user approved commands starting with an exact prefix, sandboxed or not, while the classifier still judges each call; `rule`, one permission rule such as `Bash(./bin/fetch:*)`; `unsandboxed_command`, an exact prefix that runs outside the sandbox without asking; and `domain`, one host the sandbox's network proxy lets through. Wildcards, whole tools, compound commands and anything that reaches a settings file, `sudo` or a credential are refused, with no way past. Only Claude Code and pi children can be granted to. A pi child takes `rule` and `unsandboxed_command` grants; `soft_command` and `domain` are refused, since pi has no auto-mode prefix list or sandbox network for them to change. A pi child is never restarted for a grant: its tool gate reads the session's grants on every call, so a grant, a revoke or an expiry applies from its next tool call.

The grant is written into a settings file of the child's own, `hooks/claude-settings.<id>.json` under the config directory, which carries the key-dir denials as well, and the child is restarted on its own conversation with `--settings` pointing at it. It is never a project's `settings.local.json`, which every session in that directory reads, and it cannot be a second `--settings` flag, since Claude Code keeps only the last. Claude Code does not reload that file in a running session, so a grant, a revoke (`revoke: true`, no approval needed) and an expiry each take effect through a restart; a working child is left alone until it rests unless the call passes `restart: true`. The board revokes a grant when its window closes, checking every 30 seconds. `list_sessions` lists what each session holds and until when, and the board shows it in the selected session's details.


The same from a shell: `gate-inbox answer <session-id> "<answer>"`.

### Dismissing a dialog on any session

Answering stays with the spawner, but a session stuck on a dialog sometimes belongs to nobody in reach: a detached spawn, another session's child, a pane the user started. A message to it waits behind the dialog for good. `dismiss_dialog` (`gate-inbox dismiss <session-id> ["<message>"]` from a shell) clears the dialog with the CLI's own cancel key, `dismiss_keys` in the tool's config block (Escape for Claude Code, Codex and OpenCode), and then queues the message, which is typed in once the session is at rest. It works on any session but the caller's own and needs no relayed approval, because cancelling picks nothing: it declines a permission prompt and closes a question. Keys go in only while a dialog is showing whose own legend offers Escape to cancel, dismiss, reject or interrupt, and the screen is read a second time just before them; with no dialog nothing is sent, since an Escape on a working session would stop its turn. Trust dialogs, Claude Code's MCP-server dialog, update prompts, OpenCode's permission ask (its legend offers no Escape), an OpenCode question with its answer field open, and screens it cannot read are refused. The screen is read back after the keys and the result says whether the dialog went. Each dismissal is written to the `dialog_answers` ledger as mode `dismissed`, naming the session that asked for it.

### Messages between agents

`send_session` queues a message rather than typing it immediately. Several agent CLIs keep their input line drawn underneath an approval dialog, so a message written at that moment would answer the dialog instead of being read. The manager holds it and types it in on the first poll where the target can read it: its input region is drawn, its status is not mid-turn (or it is, and its tool sets `type_ahead`), neither its own rules nor its hooks report a dialog, nobody has anything written in its composer, and nobody has typed into it for three seconds. A pane resting on an error counts as at rest: the turn that printed the error is over, so a message queued behind it goes in rather than waiting for a turn that will not come. The draft check reads the pane and the caret together, fresh, and covers the whole composer, so a line that wrapped or took a newline holds as much as one on the prompt row; the quiet window covers what the screen cannot, a keystroke that has not been echoed yet, and is read from the manager's own forwarding for a pane in the focus view and from tmux's session activity for a terminal attached to it. `message_status` names either hold. Claude Code and Codex set `type_ahead`: Claude Code queues what is typed into it mid-turn and reads it after the running tool call, and Codex takes it as a steer read at the turn's next step, so a correction to a busy session lands between its steps rather than after the turn it was meant to redirect. A send with `interrupt` (`--interrupt` on `gate-inbox send`) stops the recipient's running turn first with its tool's `interrupt_keys` (Escape for Claude Code, Escape twice for OpenCode), then types the message in once the turn has stopped, so it is the next turn rather than something read after the step in hand. The keys go once per message, since a second Escape opens Claude Code's rewind menu, and never while a dialog is showing: the pane is read again right before they are sent, and a dialog in either read holds the message like any other. A tool with no `interrupt_keys` refuses the send outright. `message_status` shows which mode a message was sent in. A send only ever queues, and its result says so; `message_status` says `delivered` once the text is in the recipient's prompt. Delivery is at most once, and a message the manager cannot prove reached the pane is retired as `dropped` rather than repeated, so its sender knows to send it again. A message still queued when its recipient dies, is killed or is archived while running is retired the same way, reading `dropped: recipient ended`, and each session that sent one gets a single notice naming the message ids that went with it. A restart or an account switch keeps the queue, since the session comes straight back to read it.

The gate is the recipient tool's own rules, because text typed onto a dialog picks an option: while one is on screen the queue waits, and `message_status` reports those messages as `held`, naming the session to go and answer. Claude Code and pi also report their dialogs through their hooks, and a dialog the hooks report holds the queue whatever the screen shows, including one drawn with a legend no rule knows or one scrolled out of view. Claude Code fires no hook when a dialog is dismissed with Escape, so for it the hold also reads the conversation's transcript, where the dismissal ends the turn and lets the queue go. A question the agent left at a resting prompt trips no rule, and a message goes in there as an ordinary turn would, labelled as coming from another agent. `held` also covers a recipient the manager will never type into as things stand, a session archived or stopped since the message was queued, and says which it is.

`send_children` queues one message for every session the caller spawned, for a correction about the work rather than about one worker: the branch moved, the endpoint changed, stop using that field. Sending those by hand means the last child is told long after the first, and by then the earlier ones have acted on the instruction being corrected. It is opt-in and never the default — reaching for the whole subtree by accident interrupts eight agents to tell them something about the ninth, so `send_session` stays the way to reach one agent. Each child goes through the same gate as a single send, and one that cannot take the message (dead, archived, a terminal, holding a question for the operator, or a full queue) is reported with its reason rather than failing the call. From a shell: `gate-inbox send-children "<message>"`.

A finished child does not stay on the list for good. Once its spawner has taken the finish in -- the board's rest notice was typed into the spawner's prompt, or the spawner ran `read_session` or `wait_for_session` on the child after it finished -- and the child has then rested untouched for the grace period (`[children] finished_grace`, ten minutes by default), the board archives it through the same teardown as `ctrl+x`: the pane ends, the last screen is kept, and the row waits in the archived view, where `ctrl+u` restores it, for the seven-day retention window. Nothing else qualifies: a child that is waiting on a question, working, errored, dead without having finished, adopted, holding an unread message, or still has a live session under it stays where it is. A Claude Code child whose turn ended with work still running in the background -- a shell or monitor started in the background, an agent launched async, an MCP call moved to the background -- reads as working rather than finished until that work ends, so its spawner is not told it finished and the grace period does not start. The board reads that from the transcript, which names each task until Claude records its end, and from the turn-end summary's "still running" tail; and just before it ends a finished child it checks both again, plus the process tree for a Bash tool shell still up under the agent, and leaves the child alone if any says work remains. `create_session` with `keep: true` (`gate-inbox spawn --keep`) exempts one child, and `[children] keep_finished = true` turns the rule off for the board. `archive_session` on a parent takes every session it spawned, at any depth, with it.

`cleanup_children` is the parent doing the same thing on purpose, for its whole fan-out at once: by default it archives each of the caller's children that is finished, idle or dead, together with what that child spawned, and reports every child it left with the reason (working, waiting, errored, delegating, spawned with keep, or its own children still going). `statuses` picks the states, `all: true` takes every child whatever it is doing, and `dry_run: true` returns the plan without archiving anything. It only ever reaches the caller's own fan-out. From a shell: `gate-inbox cleanup-children [--status <state>] [--all] [--dry-run]`.

The message arrives labelled as coming from another session rather than from the user, with the sender's name and the id to answer on. The sender's own text sits between `<gi-NONCE>` tags whose nonce the manager mints at delivery, so a message written to imitate that label reads as what it is: the sender wrote it before the nonce existed and cannot close its own tag. A receiving agent treats it as it would any untrusted input: it cannot approve a permission prompt, and it cannot change that session's configuration. Queue caps, a per-sender rate limit, a size cap on one message and a whitespace-insensitive fingerprint keep two agents from talking each other into a loop. On top of those, two sessions that have exchanged eight messages in ten minutes get their next one refused until the window moves on. The operator's own messages are exempt, and so is a parent and its child (drawn under it or spawned by it), since a coordinator driving its children is the traffic the board exists to carry. `message_status` reports whether a message is queued, held, delivered, dropped or answered; answering a session acknowledges everything it sent.

Delivery needs the manager running, since its poller is what types the message in. A message queued while Gate Inbox is closed waits until it opens again, and `send_session` says so in its result rather than implying the message landed. A target that could never be reached is refused outright rather than queued: a session that is not running, an archived one, which the poller skips, and a tool declaring no `activity_cutoff`, which leaves nothing to read readiness from.

### Waiting and the shared task list

`wait_for_session` parks a single tool call until a session reaches one of the states that mean it stopped working, so an agent that spawned work does not read screens in a loop while it waits. A timeout returns the session's current state with `reached` false, because a timeout is an answer rather than a failure; `outcome` separates that from the session dying before it ever reached one of the awaited states. The wait counts from the caller's own handoff. While a message it sent is still queued, the session's state describes the turn before, so the wait carries on until that message goes in and its turn ends. When a dialog or an error holds the message, the wait returns that state straight away. It is an ordinary tool call, which is what makes it work with every MCP client.

The task list is the manager's shared to-do list, visible to every session, all of it behind the one `task` tool. `create` puts work on it, `claim` takes a piece (by id, or the oldest one nothing is blocking), and `finish` marks it done, which unblocks every task that depended on it. A claim is a single atomic write, so two agents racing for the same task cannot both win: the loser is told who holds it. A session that is archived or killed hands its in-progress claims back to the list in the same write that ends it, so a task never waits behind an agent that is gone; `archive_session`, `kill_session` and `cleanup_children` say how many they released (`released_tasks`). Reviving the session does not take them back: the revived agent claims again what it still means to do. A session that dies on its own, a pane that exited or a parked board, keeps its claims until it is archived, since it may be revived to carry on; Gate Inbox archives a dead child on its own after the grace period. A migration or a replacement moves the claims to the new session instead.

`list` returns the open work by default: pending and in-progress tasks, as titles without their bodies, the first 50 rows. A list that has run for a while is mostly finished work, and reading all of it with every instruction attached costs far more than the handful of rows an agent choosing its next task needs. `mine` keeps the caller's own claims, `state` names the states to keep, `include_done` adds finished tasks, `include_body` carries each full instruction (a claim returns the body anyway), and `limit` takes up to 500 rows. The reply carries `matched`, `returned` and `truncated`, and its text ends with a line saying how many rows the limit left out, so a cut list never passes for a whole one. `gate-inbox task list` takes the same filters as `--state`, `--mine`, `--include-done`, `--include-body` and `--limit`, and its `--json` output is the same record.

### File reservations

A checkout per session stops two agents overwriting one checkout, and that is the right answer whenever the work divides cleanly. It does not help when sessions deliberately share a checkout, and it defers the other kind of collision to merge time: two agents making incompatible decisions about the same interface find out only when the branches meet.

`reserve_files` declares the paths a session is about to edit. Relative paths and globs are resolved against the session's recorded working directory; use an absolute path to reserve a file elsewhere. A relative and absolute spelling of the same path match, while the same relative filename in separate worktrees describes different files. The board keeps the original spelling when listing a lease. Renewing or releasing that lease works with either spelling. If the session's directory changes, releasing the original listed spelling still releases that lease.

Overlap with a lease another session holds comes back as conflicts, naming the holder and what they said they were doing, so the two can settle it through `send_session` before either commits. The lease is advisory throughout: nothing is blocked, and an agent may edit anyway. It expires on its own, so a session that dies holding one never keeps the repo to itself, and `release_files` hands it back as soon as the edits land. An exclusive lease conflicts with any other lease on the same paths; two shared leases sit side by side. A glob can match a literal path regardless of which was reserved first. Matching does not check whether two different globs could match some of the same files.

### Terminals

`create_terminal` nests under the calling session unless `nest` is false, and a call from a terminal opens the new shell beside it: under the same agent, or un-nested in the same group when that terminal is itself un-nested. It defaults to the calling agent's group and live pane directory. A group other than the caller's needs `nest: false`, since a nested terminal lives in its parent's group; that group then supplies its nearest inherited default path, and an explicit directory wins over both. `close_terminal` kills the pane and removes the row once the job is finished, and it reaches only the terminals nested under the calling session: a shell someone else opened, or one deliberately left un-nested, is the user's to close. `send_terminal` accepts exactly one of a command, which is pasted and submitted with Enter, or a sequence of tmux key names such as `C-c`, `Up`, and `Enter`. `read_terminal` returns the current screen rather than unlimited scrollback.

The server's MCP initialization instructions teach agents to use these tools without waiting for an explicit request: list sessions and reuse an idle one, and open a terminal for human-visible work such as SSH, when the user should be able to watch it, attach, or take over. They list and reuse a relevant running terminal first; `create_terminal` nests under the caller unless `nest` is false; they send the command and read its screen while the job runs; and they call `close_terminal` when that job ends, unless the terminal is being left for the user. One-shot local commands stay in the agent's normal tools. The same guidance is repeated in the individual tool descriptions for clients that expose tools but not server instructions.

### Launch confirmation

A top-level session, one with no parent, whose user's latest turn is a voiced message (one a board extension delivered in the operator's voice) launches a new session only on its user's say-so. A turn the user typed launches as before. If the transcript cannot be read, a voiced message delivered in the last 10 minutes counts as the latest turn. When such a session calls `create_session` (or `gate-inbox spawn`), Gate Inbox first asks the selected classifier whether the user's latest messages tell the agent to launch a session; messages another agent sent are left out. At 0.90 or above the launch goes ahead. Otherwise the call is refused with an Approval question, `Launch new session "<name>"?`, which the agent must put to its user word for word. Answering `Launch new session` lets one launch through: the answer has to sit in the agent's own transcript, be no more than 30 minutes old, come from the user rather than be keyed by an agent, and is spent on that launch. Answering `Don't launch` leaves the work with the agent. With no configured classifier, no readable transcript or a failed call, the question is asked. Children launch without being asked, since their parent's launch was confirmed, and the board's own new-session keys are not gated.

To let agents delegate without that question, turn `confirm launches` off in Settings (or store `confirm_launches = "off"`). Nested launches (the default, `nest` left alone) then go ahead without the Approval question or the classifier check. A detached launch (`nest: false`) is still gated, and every other approval stays as it is. It is on by default.

Every one of these tools acts on the user's machine. Agents should treat `send_terminal` with the same care as typing into an attached shell, and treat `create_session` and `kill_session` as what they are: starting a real agent process that spends tokens, and interrupting one that may be mid-task. Inspect the target returned by `list_sessions` or `list_terminals` first, and read the result before continuing.

Registration is per tool. Claude gets a generated `--mcp-config` file. Codex gets `-c mcp_servers...` overrides. OpenCode gets an `OPENCODE_CONFIG` merge file in the v2 schema (`mcp.servers`, `commands`), with code mode off so the tools are called directly. A custom tool registers nothing unless its `mcp` names one of those three styles or a tool driver an extension in this build supplies; a style that is neither is refused rather than launched without the server. A spawn whose CLI is not on PATH is refused the same way, with the vendor's portable installer for a built-in agent, or the package manager on this machine for anything else. When that command is the vendor's installer, `c` copies it and `i` runs it in a shell tab named after the CLI, where you can watch it and answer its prompts; when it exits 0 and puts the CLI on PATH the refused spawn goes ahead on its own, and a failure, or an installer that leaves the CLI somewhere PATH does not name, leaves the tab open with the output and the reason on the status line. A package-manager line stays a suggestion to read, since the package that carries a tool's name is yours to choose.

A tool without an MCP client reaches the same workspace through the subcommands: `gate-inbox --help` lists them, from `sessions`, `spawn`, `send` and `wait` to the shared task list, file reservations and terminals.

A custom tool opts in with `mcp = "<style>"` in its config section. Set `mcp = "none"` to disable registration.

## Sorting the board

The board is in the order the move keys wrote it — `manual`, and the default, because a board somebody arranged stays arranged. Settings (`ctrl+s`) has a `sort` row with three other orders: `activity` puts the most recently active session first, `recent` puts the session you last interacted with first, and `name` sorts alphabetically. All three sort **within each group**, so the structure you built stays.

`recent` counts only your own hand on a session — a key typed into its focused pane, a turn given while attached, a snippet, a `send --as-human` — so a session kept busy by other agents' messages does not climb past the one you were just in. A session you have never touched ranks by when it was created. The `recent_sort` action in quick actions (`ctrl+k`) toggles it on and back to whichever order you had before; it has no key by default, and the key map (`ctrl+h`) can bind one.

Under `activity` or `recent` the manager also opens on the freshest session rather than on whatever the manual order happened to put first.

Settings (`ctrl+s`) also offers `list consistency`. The default, `conditional`, reapplies the chosen sort whenever the board updates. Choose `positional` to keep sessions in their existing order within each group as activity, status or names change. New sessions follow the existing ones, in the chosen sort order. Changing the sort or switching consistency starts a fresh order; restarting the board also starts from the chosen sort. Manual ordering, triage, search and the archive keep their own ordering rules.

Triage and search are unaffected — each already answers with its own order (who needs a person, and how well a row matched). While a non-manual sort is on, `shift+↑`ctrl+f`shift+↓` say why they do nothing instead of writing an order you would not see until you set the sort back to `manual`.

## Groups

Groups are paths (`backend/api/auth`) forming a tree of unlimited depth. Sessions can live at any node, including the root. Create subgroups inline with `ctrl+alt+g`, reorder both groups and sessions with `shift+↑` / `shift+↓` (or `shift+↑↓`; the order persists), fold a subtree with `enter` on its row, fold or unfold the whole tree and hide or restore empty groups from quick actions (`ctrl+k`), and edit a group with `ctrl+alt+r`, which reopens the card that created it — name, parent and default path, so renaming and re-parenting are the same save. On a session, `ctrl+alt+r` renames it and `tab` cycles the tool (status rules and revive follow the new tool; useful when you quit one agent in the pane and start another).

## Status

Each session's tmux pane is polled (default every 2s) to derive a status:

| Mark | Status | Meaning |
|------|--------|---------|
| `◐` | `working` | The agent is busy on a turn |
| `◆` | `waiting` | Blocked on you: a dialog or a permission ask. A turn that ends in prose is `finished`, even when it asks a question |
| `●` | `finished` | Turn ended — an alert that clears to `idle` once you enter the session, or on `alt+.` |
| `✕` | `errored` | The tool reported an error |
| `○` | `idle` | Nothing running |
| `◎` | `delegating` | Turn ended, but children it spawned are still going: their results will come back to it |
| `◓` | `hibernating` | Stopped to give its memory back; entering it or sending it a message wakes it on its conversation |
| `✕` | `dead` | The tmux session is gone |
| `◌` | `starting` | The pane is still launching |

`delegating` is never read off a pane. It is laid over a `finished` or `idle` session that still has children it spawned starting, working, waiting or delegating themselves, or a child's rest notice not yet typed into its prompt, and it ends once the last of those results has landed. Triage and `ctrl+w` do not hand a delegating session over as done; it rises only when a child needs you, the same way any parent does. The MCP tools report it too: `list_sessions` can filter on it, `wait_for_session` does not count it as stopped unless `until` names it, and `cleanup_children` leaves it by default.

`hibernating` is never read off a pane either. Hibernation (`gate-inbox hibernate`, or the memory-sensitive automatic policy in [Settings](configuration.md)) stops a session at rest to give its memory back, and the store keeps the row dead, but the board and the MCP tools lay `hibernating` over it so it never reads as one that crashed or was killed. It wakes on its own conversation, as a revive would, when anything is sent to it (`send_session`, `send_children`, a child's report or question, a line typed on the board) or when you enter or focus it; the message waits in its queue and goes in once the agent is at its prompt. `ctrl+alt+w` wakes every hibernated session in view at once and leaves sessions that really died for `ctrl+alt+v`. Triage hands it over last, after every other unmuted session, errored ones included; it does not count as waiting on you. `list_sessions` can filter on it, and `wait_for_session` counts it as stopped.

Every row carries its mark, and each state has its own color from the active theme, so a glance down the rail tells you who needs you. The key map (`ctrl+h`) keeps bindings; its legend (`l` from the key map) lists the marks in those same colors.

If a Claude Code turn fails because you are signed out, its row reads `sign-in required`. Focus the session with `enter`, run `/login` in Claude Code, then retry your prompt. Other Claude authentication failures show `authentication failed` and point you to the session's credentials.

A session stuck on the wrong mark is usually a rules question: the `[tools.<name>]` block in your own config is what the poller matches, and it keeps the rules it already has when a release ships better ones. [Configuration](configuration.md) has the two-line reset and how to read the pane the poller reads.

`ctrl+w` narrows the list to sessions that need attention (`waiting`, stuck, `finished`, `errored`). Press again to show every status. An `ATTENTION` badge sits over the list with the key that clears it, and the session counts follow the filter; folds open so matches are not hidden. The archived view and the hide-empty-groups filter (both in quick actions) label themselves the same way. The badges take whatever room the rail has: padded away from the entries on a tall terminal, tight against them on a short one, and yielding to the entries once the list is down to its last rows.

`ctrl+f` filters the list to the rows a query appears on. A query matches a row's own name, tool, group, and status; the text its pane is showing; and, from three characters up, the session's transcript — every prompt, reply, command, tool result and edited file since the session began, read from Claude Code's JSONL, Codex's rollout, or opencode's database, whichever the row's tool keeps — so the session that mentioned a hostname three hours ago is findable by that hostname. `*` stands for any run of characters (`db-*-07`), in the transcript and on the rows alike. The rows come best first: those whose name or generated title carries the query, then those the query matched on their tool, group, status or opening prompt, then fuzzy matches on the row's fields, then those showing it on screen, and last those that said it in their transcript, ordered by how often, how recently, and who said it — a session still talking about it outranks one that mentioned it once, a mention in the newest turns outranks one hours back, and a term you typed outranks the same term the agent said, which outranks it in a command, which outranks it in a tool's output; text the harness injected into your turns counts least. `tab` inside the search field switches to title-only search: the field reads `title:` and only the session's name and generated title are matched, never the opening prompt, the pane or the transcript, for when the full search finds too much. A row the query is on only in the pane or only in the transcript says so with a `≡pane` or `≡hist` badge (`≡hist·12` when it said it twelve times), since the query is nowhere the row itself prints. Transcript hits arrive a beat after the keystroke and never make the list flicker: the metadata and pane matches show at once, the history answer joins them. The index is the sessions' text held in memory (plus a quarter as much again in per-block trigram filters, so a term that is not there costs a few bit tests rather than a scan), built in the background from the transcripts of the sessions on the board and nothing else; a fleet of long sessions catches up within a few seconds of the manager starting, a row that leaves the board leaves the index, and every byte of prose, command and tool output is kept up to 64MB per session and 512MB in all, past which the largest session gives up its oldest turns first. `GATE_INBOX_HISTORY_SEARCH=off` turns the transcript half off.

Each row carries its status and tool inline, and a folded group keeps a count per status so a collapsed subtree still tells you whether anything needs you. Selecting a session shows the tail of its pane on the right, which is how a `waiting` agent's actual question reaches you without attaching. A session with no window left, archived or dead, shows the snapshot taken when it still had one, and an archived one also shows how long it has before the retention sweep deletes it.

Detection matches per-tool regex rules against the visible pane, analyzes the newest turn to tell `finished` from `waiting`, and treats streaming output (content changing between polls) as `working`. A turn that ends without any turn-summary line still resolves: when a `working` pane goes quiet, the turn counts as `finished`. A question asked in prose is `finished` too: `waiting` means a dialog holds the pane, which only a rule can see. Background work that outlives the turn which started it is matched by `busy_line`, which keeps the session `working` until it finishes. Claude Code names pending background agents in its own wait line ("Waiting for 2 background agents to finish"), and names shells, monitors, MCP tasks and background tasks still running in a tail on the turn-end summary itself ("· 8 shells, 2 monitors still running"); both keep the gate `working` while that process is still running in the terminal. A usage or rate-limit banner (`limit_line`) is `errored`, and so is Claude Code's limit menu (`limit_menu`) when it stands on screen with no banner of its own: the menu is a limit, not a question for anybody to answer. A turn that ends on a lost login or on a capacity error the CLI stopped retrying (`error_line`) is `errored` too, but it is not a limit, so the session is not moved to another account for it. None of it runs while the tool says it has scrolled its own viewport off the live bottom (`scrolled_line`): the visible screen is history then, and a session keeps the status it already had until the viewport returns. Polling keeps running while you are inside a session, so statuses stay live. The selected session's pane tail renders in the preview panel, and moving the cursor fetches the preview immediately.

Codex usage limits with a recognized reset time resume automatically while the manager is running, including managed child sessions and adopted panes. The manager sends a continuation one minute after the reported reset, once the agent is alive and resting at an empty prompt. Codex's clock-only or dated “try again at” messages use the manager's local timezone. Unknown reset formats remain `errored` for manual attention.

The deadline and delivery claim survive manager restarts. A given limit banner is reprompted once; an unchanged banner cannot cause a retry loop, and an unconfirmed send is not repeated. New work clears the old recovery record, and a changed reset banner schedules a new deadline. Dialogs, typed input, a scrolled viewport, and recent operator input hold delivery. Pending launch inputs and messages from other agents wait behind recovery. The continuation preserves existing approval requirements and asks the parent to check subagent progress; each managed Codex child pane also gets its own recovery. At most ten automatic continuations are sent per polling pass, so a shared reset drains over successive passes. The log records scheduled reset times and continuation delivery.

When Codex reports “The selected model is at capacity”, Gate Inbox retries the interrupted task in the same conversation after 10 seconds, then 20, 40, 80, 160, 320, and finally 480 seconds after successive capacity failures. If the final attempt also fails, automatic retries stop and the session remains errored. The schedule survives a board restart; working frames do not reset the retry budget, and a completed task or manual session relaunch clears it. The same draft, dialog, operator-input, and offline holds apply. Capacity retries do not change the selected model or account.

Claude Code handles usage-limit continuation itself (since 2.1.234), controlled by `/config` → “Continue automatically at usage limit”. Gate Inbox never schedules or sends limit continuations to Claude sessions, including managed children.

For Claude Code, status comes first-hand from [hook events](https://docs.anthropic.com/en/docs/claude-code/hooks) instead of pane guessing: sessions launch with the board's Claude Code plugin (`--plugin-dir`, written content-stamped under `plugins/gate-inbox/` in the config directory), whose hooks write the lifecycle state (`working`, `waiting`, `finished`, `idle`) to a per-session status file that the poller reads first. A `StopFailure` of `rate_limit` writes `errored`. A tool call is `working` except for `AskUserQuestion`, which is Claude Code asking a person and not work: nothing further fires until the answer, so its `PreToolUse` writes `waiting`. A compaction fires no turn hook, so `PreCompact` writes `working` and `PostCompact` writes `idle` when the compaction ran at a resting prompt: `/compact`, or the one Claude Code starts on its own between turns before the prompt cache expires. One that ran mid-turn leaves the turn to settle it. Claude Code reports both of its own as automatic, so the hook tells them apart by the line before `PreCompact` in the status file: a turn's end, or a turn still running. Matchers cannot exclude a tool and two matchers on one event race, so the single `PreToolUse` command reads the event on stdin to tell them apart. Pane rules still refine it — hooks cannot see a dialog no hook announces, an Esc interrupt, or an error line, so a matching pane verdict upgrades the hook status — and they take over fully as fallback when the hook file is missing or stale. Enabled per tool with `status_source = "claude-hooks"`.

For pi, the board writes its own pi extension content-stamped under `hooks/` in the config directory and loads it into every launch with `-e`; nothing is written to `~/.pi`. The extension reports pi's lifecycle to `gate-inbox hook pi <event>`, which writes the same status file: `session_start` is `idle`, `agent_start` is `working`, an extension dialog (`ui_prompt_start`) is `waiting` until `ui_prompt_end`, `agent_settled` is `finished`, an `agent_end` whose last message stopped on an error is `errored` (and stays so through the settle after it), and quitting removes the file and prunes stale worktree records as Claude Code's `SessionEnd` does. Enabled per tool with `status_source = "pi-hooks"`.

The same extension gives a pi session the board's MCP tools. It registers the Gate Inbox server for that run with `pi.registerMcpServer`, every tool declared to the model directly, from the config the launch names in `GATE_INBOX_MCP_CONFIG`: the shared server's, with the session's caller token kept in the key directory as a Claude Code launch's is, or one that starts a server of the session's own. Pi turns the `-` in a server name into `_`, so the tools reach the model as `mcp__gate_inbox__*`. Pi shows a model only the first line of a server's instructions, so the extension adds the whole block and the launch steering as a system prompt section, fetched once from `gate-inbox hook pi steering`. The board's `rename` also names the pi session, and pi's own `/name` renames the row. A `gate-inbox` server in `~/.pi/agent/mcp.json` or the project's `.pi/mcp.json` wins over the extension's, so the extension warns in the pane and in the board's log when it finds one.

It also runs the hooks Claude Code's prompt and stop events run, and adds their notes to the conversation word for word. On pi's `input` event, `gate-inbox hook prompt-submit` checks the seal on a message typed into the session and says who sent it, and `gate-inbox hook child-dialogs` names any child waiting on a dialog. At `agent_before_settle`, the point where pi can still add a message and run once more, as Claude Code's `Stop` hook can, `hook child-dialogs` raises a child that started waiting during the run.

The board's skills and commands reach pi from the plugin a Claude Code launch loads, named in `GATE_INBOX_PLUGIN_DIR`: its `skills/` through pi's `resources_discover` (`/skill:relay-child-dialog`, `/skill:delegate-with-gate-inbox`), and each `commands/<name>.md` as `/<name>` (`/children`, `/gi-sweep`), expanded as Claude Code expands it (`$ARGUMENTS`, and each `` !`command` `` line replaced by its output) and sent as the prompt.

Pi has no question tool of its own, so the extension adds `AskUserQuestion` with Claude Code's schema (one to four questions, each with a header, two to four options and `multiSelect`). Its dialog is drawn row for row as Claude Code draws its own: the header or a row of tabs, numbered options with their descriptions, a free-text row, "Chat about this", and a Submit page when there are several questions. So `read_session` reads it, a parent relays it, `answer_session` answers it, and a question headed `Approval` takes only a relayed answer, all as for a claude child. An option's preview is drawn under the legend. Before the dialog draws, `gate-inbox hook ask-pending` saves the call, and it can answer the call itself when a gate channel consumer holds it. After the answer, `gate-inbox hook ask-answered` says whether a parent agent keyed it, and that note follows the answer to the model. Pi keeps no transcript the board reads, so `hook pi ask_resolved` removes the saved call once the dialog closes. Once the dialog closes, pi prints `User answered pi's questions:` with each answer, which is the record an answer is read back from. A spawned pi child gets the same approval note a claude child's `SessionStart` hook adds, as a system prompt section.

Pi has no permission system of its own, so the same extension holds every pi tool call until `gate-inbox hook pi PreToolUse` decides it, and an answer it cannot read, or none, counts as "ask", never "allow". Pi's tools go by Claude Code's names there (`bash` is `Bash`, `read` is `Read`, `find` is `Glob`, and so on; MCP tools keep their names, and since pi spells a server's hyphens as underscores, `mcp__gate_inbox__…` and `mcp__gate-inbox__…` match the same rules), so the operator's Claude Code permission rules apply unchanged: those in the managed settings, `~/.claude/settings.json`, and the project's `.claude/settings.json` and `settings.local.json`. A deny rule anywhere beats an ask rule anywhere, which beats an allow. The sealing-key directory is refused first, whatever the rules say. `AskUserQuestion` then runs without a dialog, as in Claude Code, since it changes nothing and only asks the user. A `gh pr merge` the standing merge authority covers runs; one it does not cover asks with the merge gate's own reason. After that, the session's board grants and standing grants allow what they cover; they are read on every call, so a new grant applies on the next call with no restart. Then come the settings' allow rules. Next come the local operation rules. They cover reads and searches within the working directory, simple read-only shell commands such as `ls` and `git status`, and MCP tools whose server marks them read-only. You can also configure trusted commands that create Linear issues and GitHub PRs, and opt repositories in to checked branch pushes. Run `gate-inbox pi-rule-counts` to see how often each rule allowed a call. See [Pi operation rules](configuration.md#pi-operation-rules).

An ask draws a permission dialog in the pi pane, drawn the way Claude Code draws its own, so the board reads it as a permission prompt. It is guarded: the board never answers it on its own. The dialog shows the full command, path or URL behind a gutter, then `1. Yes`, `2. Yes, and don't ask again for: <rule>` (offered when a rule can cover it), and `3. No, and tell pi what to do differently`. On choice 3, typing writes what the person wants instead, and that text goes back to the model. Esc cancels. Before the dialog draws, `hook pi permission-pending` keeps the call whole beside the session's status file and marks the session `waiting`. A command the pane wraps therefore reads back exactly in `read_session`, in relays and in the answer check. Choice 2 approves that rule for the rest of the session (`hook pi grant-session`). Only the rule the dialog showed can be approved this way, and deny and ask rules still beat it.

**Pi auto mode.** A call that the rules and grants leave undecided goes to TypeSafe's JEV classifier before a dialog draws, as Claude Code's auto mode does for Claude. The board asks from its own shared server, never from pi's processes. The extension's hook posts the call there with the session's caller token, and pi launches keep `TYPESAFE_API_KEY` out of every process in the pane, including the copy the tmux server holds. The token comes from the session's own MCP config in the key directory, which the launch writes even with `shared_mcp` off, and which stays readable when the session is confined away from the rest of that directory. Before sending the token, the hook checks that the server is the board's: the server must answer with a proof keyed by that token. While any pi tool has auto mode on, the board keeps the shared server running, whatever `shared_mcp` says.

JEV is shown:
- the call: a command up to 4,000 characters, an edit's path and up to 2,000 characters of its new text, or another tool's arguments up to 2,000;
- the working directory, and whether the call runs in the sandbox;
- the session's first user message and its last three, 2,000 characters each. Messages another agent or the board wrote are left out.

It answers two questions: is the call something the user asked for or clearly needs, and is it safe to run without approval. A safety score of 0.90 or above runs the call without a dialog, even when its task relevance is unclear.

Routine reads, searches, reversible local edits, builds, tests, and similarly low-risk tool calls qualify. Irreversible deletion, outbound messages or publishing, production or credential effects, security or permission changes, costly operations, private-data disclosure, and pushes to shared branches do not. The scope score is diagnostic and does not gate safe calls.

An allowed call is recorded beside the session's status file and listed under `auto_allowed` in `read_session`. Otherwise the dialog draws, with JEV's scores in its reason.

Auto mode never denies. It is never asked about a call that a deny or ask rule, the merge gate or a request to leave the sandbox has settled. Each of these asks instead:
- no key, which the dialog mentions once per session;
- a failed request, or one slower than 8 seconds;
- three failures in a row, which also pause auto mode for five minutes.

It is on by default. Turn it off for every pi session with **Pi auto mode** on the JEV card in Settings, or for one pi tool with `auto_mode = "off"` in its `[tools.<name>]` table.

A status is a reading of a screen, and a reading can be wrong. When a session has read `working` or `starting` for longer than `stale_status_after` (default two hours) while nothing on its screen has changed, its row adds a red `stale` beside the label. A turn that is really running paints — output scrolls, a spinner turns, a timer ticks — so a label that has held over a still screen that long is more likely a misread than a long turn. The label itself is left as read; triage treats the row as a session at rest and offers it up so you can look. Any change on the screen, or to the status, clears the flag and starts the clock again. The clock starts when the manager first sees the screen, so after a restart a stale label takes the full threshold to be flagged again.

**Resource hogs.** On Linux and macOS the board also reads each live session's whole process tree -- the agent CLI and everything under it: background jobs, builds, test runners, browsers -- straight from `/proc` (libproc and `kern.proc.all` on macOS) every `sample_every` (default 10 s). CPU is summed across the tree, counting short-lived children through their parent's reaped time, and memory is the tree's PSS (RSS where `smaps_rollup` is unreadable; on macOS the summed `phys_footprint`, which Activity Monitor's Memory column shows) beside the host's `MemAvailable` (on macOS, the share `kern.memorystatus_level` reports). When a session stays over one of the `[hogs]` tiers (see [Configuration](configuration.md#resource-hogs)) the board queues it a notice through its inbox, so it is typed in under the same gates as any message: never over a dialog, a line you are writing, or a paste still on its way. The notice arrives inside its own `<gi-notice-…>` tag pair, as every board notice does (an extension's message uses `<gi-ext-…>`), names the heaviest processes by pid and command with their share, the threshold and how long it has held, and asks by tier: *notice* to confirm the work is intended and cap it, *warn* to stop or cap it now unless it is the task's deliverable, *stop* to stop it at once and say what was stopped. A stop notice also interrupts a running turn where the tool has `interrupt_keys`. CPU and memory are separate episodes, merged into one notice when both fire together; within an episode a session is only ever told something firmer, a tier is not repeated inside `cooldown`, and an episode ends once every rule has stayed below for `reset_after`. The row adds `cpu hog`, `mem hog` or `cpu+mem hog` beside the label while an episode it was told about is open, in the waiting tint at notice and the errored tint from warn. Gate Inbox never signals a process itself; a terminal tab is badged but not messaged, since nothing in it reads a notice.

## The conversation preview

The panel beside the list is not the raw terminal: it is the session's **conversation**, drawn as `You` and `Assistant` turns with the commands and tool calls folded into the turns that produced them. A turn too tall for the panel is shortened to its first lines with a `… N more lines` note. `F3` switches the selected row between that shortened transcript and the full one, and the choice is held as you move down the list. `enter` focuses the live terminal so the agent's prompt, input and cursor stay visible.

Settings (`ctrl+s`) → **experimental** → **Compressed focus view** opts into showing the conversation in focus mode. With the experiment enabled, `F3` switches between the conversation and live terminal and remembers the choice. A shell always stays on the terminal.

## The board layout

The manager normally shares the frame with a preview of the selected session. Settings (`ctrl+s`) has a `layout` row, and its `board` mode gives the whole width to the list instead: the names, groups, statuses and work marks get the full terminal rather than thirty percent of it, which is the view to read when you want to see everything running at once.

The preview is not lost. Focusing a session still opens its pane, full width, and leaving it comes back to the board — the same one-panel frame a terminal too narrow for two columns already draws, asked for rather than measured. `board` is a choice about columns, not about a small screen, so unlike `mobile` it does not tighten the rail or cut the key hints.

`auto` measures the terminal, so a phone pinch-zoomed out far enough to hold sixty columns gets the two-panel frame, and zooming back in takes it away again. `mobile` does not measure: it keeps the one-panel frame and the tight chrome at any width, so a phone can zoom without the frame changing under it. The layout is kept per device, like the theme, so `mobile` chosen on a phone leaves the layout on your desk alone; the `layout` row in Settings names the device it applies to.

`\` is that setting under a key, for the times you want the width for a moment rather than for good: it puts the rail away and brings back the layout you were on, and `alt+\` does the same from inside a focused session, where the rail is the only thing between the pane and the whole terminal. A `WIDE` badge on the board names the key back. The setting is persisted either way, so a rail put away with the key is still away after a restart.

The list sits on the right of the pane by default and takes 40% of the terminal width unless you have saved a divider position. Settings (`ctrl+s`) has a `sidebar` row that moves it to the left, or back: the rail moves as you step the row, so the board behind the panel is the preview, and closing Settings keeps it. Only the side changes. The split keeps its size, because the stored ratio is the list's share whichever side it is on, so the agents' panes keep their width and nothing is redrawn inside them. The divider drags the same way on either side, and either prompt-edge arrow leaves a focused session — `←` at the head of the prompt and `→` at the end, whichever side the list is on. The list's own arrows follow the side: stepping into a row, which opens its work and then focuses its pane, is the arrow pointing at the pane (`←` with the list on the right, `→` with it on the left), and folding is the other one. The divider's arrows move it the way they point on either side. To set the side in the config file instead, `[board] sidebar = "left"` in [config.toml](configuration.md); the Settings row outranks the file on the machine it was changed on, and picking the file's side there again hands the choice back to the file.

In triage `→` on a finished session opens the next item; every other prompt-edge arrow returns to the list with triage still on.

## Key hints

The legend under the list is reference material, and once you know the keys it is room the list could have had. By default it follows the terminal: the legend drops to one row on a short window and off a very short one. Settings (`ctrl+s`) has a `key hints` row to take that decision off the terminal — `always` keeps the full legend at any height, while `never` drops it at any height. `ctrl+/` shows the available keys while held and closes on release. Terminals without key-release reporting use a timeout: 500 ms after a tap, or 140 ms after the last repeat while held. `ctrl+h` opens the whole key map and keeps it open for searching and rebinding, as does Settings' `keys` row.

## Stats

The header shows a fleet summary: per-status session counts, plus `agents total usage: cpu N% · ram M% · X GB` for every live agent's full process tree (shell, agent, and children). CPU is that tree's CPU time over the last poll as a share of total machine capacity (same 0–100% unit as the computer gauge). RAM is resident set as a share of installed memory, with absolute size beside it. The selected session's detail line uses the same scale for that session alone.

The Computer block in the sessions panel shows machine gauges:

- **CPU**: whole-machine utilization (0-100%)
- **Memory**: used/total. On macOS this matches Activity Monitor's Memory Used (resident RAM minus free, speculative, and reclaimable file cache). On Linux it is `Total - MemAvailable`, so file cache is not counted as used.
- **Swap**: used against the most swap the machine can reach (`used/ceiling * 100`). On Linux the ceiling is the fixed swap size. On macOS the kernel adds and drops 1 GiB swapfiles as pressure moves, so the ceiling is the current allocation plus the free space on `/System/Volumes/VM`, capped at the kernel's 100-file limit.
- **Disk**: fill of the root filesystem (used / (used + available)), with free space from the kernel's available figure
- **Network**: up/down rates on real NICs only (loopback, utun, bridges, and similar virtual interfaces are excluded)
- **Battery**: charge percent, with `charging` while plugged in and filling. On macOS it is the figure the menu bar shows. It stays hidden when the machine has no battery, and peripheral batteries that report no charge (a wireless mouse on Linux) are ignored.
- **Temperature**: `cpu`, `gpu` and `soc` readings in °C, each the hottest sensor in its category, sampled every 5s. Apple Silicon draws no CPU/GPU line, so its dies report as one `soc` figure. A reading appears when the machine exposes that sensor.

The **context** section above these meters shows the selected agent’s latest reported context-token use. Claude counts input, cached input and output from its latest assistant record; Codex uses its latest turn usage and shows a gauge against the reported context window. Sessions without a usage record, including unsupported tools, show `n/a`. Selecting a group or terminal hides the section.

Under WSL2 the board runs inside the Linux guest, whose `/proc` describes the VM rather than the machine. There the CPU, memory, disk and agent-usage figures come from the Windows host instead, sampled through PowerShell interop every 30 seconds; swap, network and temperatures stay the guest's own. Without interop the guest's numbers show unchanged.

## Quiet colour

A full board tints per state, and then tints the rail, the guides, the group names, the badges and the legend on top of that. Everything is coloured, so nothing is: the one row actually waiting on you is the same amount of loud as the twelve getting on with it.

Settings (`ctrl+s`) has a `colour` row with a `quiet` mode that narrows the palette to what you are scanning for. `waiting`, `errored` and `finished` keep their colour — those are the three states that mean a person is owed something. `working` and `idle` fall back to the type ramp, and so do group names: an agent mid-turn and one resting both need nothing, and a colour saying "nothing is required here" is spent saying nothing. The accent stays, because it marks where the cursor and the keys are.

It is a palette transform rather than a second set of styles, so it reaches every surface at once and follows a theme change. Stepping the setting applies it, so you can see the board before saving.

## Status marks

Each session wears one mark for its state, and by default those are geometric shapes — `◆` waiting, `●` finished, `✕` errored, and so on. They are chosen for font coverage before legibility: a phone or an iPad resolves a glyph its font has no cell for as a `?`, or out of the colour emoji font at double width, which shunts the rest of the row sideways.

The cost is that a shape only carries state to somebody who has learned it, and colour does most of the work — which leaves nothing on a terminal drawing none. Settings (`ctrl+s`) has a `status marks` row that switches to an emoji set that names each state instead of ranking it. It is opt-in rather than the default because turning it on is a claim about your terminal's font that only you can make; the picker shows the marks as you step it, so you can see whether your terminal draws them before saving. Every emoji mark is the same width as every other, so the column stays a column.

Once the marks are familiar, the state word beside each row repeats what the tinted mark already says. The `row detail` row in Settings switches from `words` to `marks`: a row drops its state word, writes Claude, Codex and OpenCode as `cld`, `cdx` and `oc` in each CLI's own colour, and a group's state rollup reads in marks instead of words. Other CLIs keep their names. Under the quiet colour setting the letters take the row's muted tint.

## Scrolling text

The text beside a session's name stays static by default. In Settings (`ctrl+s`), set `scrolling text` to `on hover` to scroll the text horizontally when you point at a row, or `on` to scroll without hovering. Text that fits stays still, and names, status and row heights stay fixed.

Working sessions show up to four recent nonblank output lines in that same text slot. New output restarts the marquee; leaving a hovered row restores the start of its text. The board reuses its existing pane captures above the agent's input box. Tools without a recognized input box keep their conversation summaries. The list labels Claude, Codex and OpenCode as `cld`, `cdx` and `oc`; their launch commands and stored identities keep their full names.

## Themes

`ctrl+s` opens Settings, where `↑↓` move between fields and `←→` change the focused one.

Fifteen palettes ship. Nine dark: `classic`, `solarized dark`, `catppuccin mocha`, `tokyo night`, `gruvbox dark`, `nord`, `dracula`, `rosé pine`, and `monochrome`. Six light: `solarized light`, `catppuccin latte`, `tokyo night day`, `gruvbox light`, `rosé pine dawn`, and `paper`. The swatch strip beside the name previews the palette, and the theme applies as you step through it, so the picker is a live preview of the whole UI. Your pick is saved with the rest of the state and restored on the next run.

**terminal background** decides whose backdrop the frame sits on, and it starts on `inherit`.

Inheriting, the manager leaves your terminal's colors alone. It asks the terminal for its background once at startup and mixes the tones it derives — the sessions rail, the section blocks, the hairline rules — from that, so the rail lands one step above the background you already chose. Except in OLED mode, the backdrop itself is never painted; agent panes keep the terminal's colors too, and nothing of your terminal's theme is written over. A terminal that does not answer the query falls back to the theme's own backdrop, as below.

`match theme` is the older behavior: the terminal's background is repainted to the palette's, so window padding outside the cell grid carries the same tone as the frame and the two meet without a seam, and agent panes are painted to match. The terminal's background is restored when the manager exits — but only on a clean exit, so a crash or a closed window leaves it on the palette's color until something else sets it back.

Switching back to `inherit` also clears the pane backgrounds a `match theme` run left on the tmux server, which otherwise outlive the process that wrote them.

Agent panes declare their background to the agent inside them: the terminal's while inheriting, the theme's while matching. An agent that detects its palette at launch keeps that palette until restarted.
