#!/usr/bin/env bash
# Record the real gate-inbox TUI running a scenario, into a GIF, a WebM and
# PNG stills laid out for skills/ship-ui-feature/scripts/post-to-pr.ts.
#
#   tools/capture/capture.sh --scenario tools/capture/scenarios/board-tour.tape
#   tools/capture/capture.sh --scenario <tape> --config <toml appended to the scratch config>
#   tools/capture/capture.sh --scenario <tape> --keys <keys.toml for the scratch board>
#   tools/capture/capture.sh --scenario <tape> --leave-stopped-unmarked
#
# The board runs against a scratch GATE_INBOX_HOME, a scratch HOME and a private
# tmux server, in a fixture project, so a capture never sees, moves or kills a
# session on the operator's live board and never records a real name or path.
# It refuses to start if any of those would be the operator's own.
# Exit 2 means a tool this needs is missing and nothing was changed.
# It also writes media/<run>/capture.json (manifest.sh): the scratch state the
# run used and the hash of every file, which the uploader requires before it
# publishes a capture. Never commit a recording.
set -euo pipefail

here="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$here/../.." && pwd)"

scenario="$here/scenarios/board-tour.tape"
out=""
width=""
height=""
cols=""
rows=""
# The terminal is sized in cells, so the font size is the whole resolution
# knob: pixels are cells times cell size. 20 keeps the GIF legible at the
# width GitHub renders a PR body in.
font_size=20
keep_home=0
# OLED by default: pure black is what a capture reads cleanest in on both
# GitHub themes. --theme current records whatever the operator runs instead.
theme="oled"
# The terminal's own background before the board starts, when a capture has to
# show that the board covers every cell rather than sitting on a terminal that
# already matches it. Empty takes the theme's.
terminal_bg=""
# Which canned transcript each seeded tool plays, in the order the tools are
# found. A scenario about a particular pane shape names its own transcript for
# the row it looks at. Without one, each tool plays a transcript in its own
# pane shape: the board reads a pane with that tool's rules, so a claude-shaped
# transcript in a codex or opencode pane reads as idle whatever it shows.
transcripts=()
default_transcript() {
  case "$1" in
    claude) printf 'waiting' ;;
    codex) printf 'codex-working' ;;
    opencode) printf 'opencode-finished' ;;
  esac
}
# Panes the manager did not start: each --foreign opens a window on the
# board's own tmux server, before the board comes up, running the demo agent
# on the named transcript. The adoption scan takes it, which is how a
# scenario about adopted panes gets some. --no-seed skips the spawned trio,
# for a scenario whose board is those panes alone.
foreign=()
no_seed=0
codex_question=""
# --reviews turns the review queue on and seeds fixture asks, since a capture
# cannot run the GitHub ingest that would fill it.
reviews=0
leave_stopped_unmarked=0

die() { printf 'capture: %s\n' "$1" >&2; exit 1; }
missing() { printf 'capture: %s\n' "$1" >&2; exit 2; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --scenario) scenario="${2:?}"; shift 2 ;;
    --out) out="${2:?}"; shift 2 ;;
    --width) width="${2:?}"; shift 2 ;;
    --height) height="${2:?}"; shift 2 ;;
    --font-size) font_size="${2:?}"; shift 2 ;;
    --cols) cols="${2:?}"; shift 2 ;;
    --rows) rows="${2:?}"; shift 2 ;;
    --keep-home) keep_home=1; shift ;;
    --theme) theme="${2:?}"; shift 2 ;;
    --terminal-bg) terminal_bg="${2:?}"; shift 2 ;;
    --config) extra_config="${2:?}"; shift 2 ;;
    --keys) extra_keys="${2:?}"; shift 2 ;;
    --transcripts) IFS=, read -r -a transcripts <<<"${2:?}"; shift 2 ;;
    --foreign) foreign+=("${2:?}"); shift 2 ;;
    --no-seed) no_seed=1; shift ;;
    --codex-question) codex_question="${2:?}"; shift 2 ;;
    --reviews) reviews=1; shift ;;
    --leave-stopped-unmarked) leave_stopped_unmarked=1; shift ;;
    -h|--help) sed -n '2,10p' "${BASH_SOURCE[0]}"; exit 0 ;;
    *) die "unknown flag $1" ;;
  esac
done

[[ -r "$scenario" ]] || die "no scenario at $scenario"
[[ -z "${extra_config:-}" || -r "$extra_config" ]] || die "no config at $extra_config"
[[ -z "${extra_keys:-}" || -r "$extra_keys" ]] || die "no keys at $extra_keys"

command -v vhs >/dev/null || missing "vhs is not on PATH — go install github.com/charmbracelet/vhs@latest"
command -v ttyd >/dev/null || missing "ttyd is not on PATH — apt-get install ttyd (vhs drives it)"
command -v ffmpeg >/dev/null || missing "ffmpeg is not on PATH — apt-get install ffmpeg (vhs encodes with it)"
command -v tmux >/dev/null || missing "tmux is not on PATH"

# vhs screenshots the terminal through headless Chromium. Point it at a browser
# already on this machine rather than letting it download one, and wrap that in
# --no-sandbox: Chromium's own sandbox needs unprivileged user namespaces, which
# this box (and every container like it) does not hand out.
#
# A candidate has to start, not merely be executable. Homebrew's chromium cask
# leaves /opt/homebrew/bin/chromium on PATH as a wrapper around an app bundle
# the uninstall took with it, so an -x test picks a browser that dies the
# instant vhs launches it -- surfacing a minute into the run as "browser exited
# unexpectedly before its debugging endpoint was ready" rather than as the
# missing browser it is.
usable_chrome() { [[ -n "$1" && -x "$1" ]] && "$1" --version >/dev/null 2>&1; }
find_chrome() {
  local c
  for c in "$(command -v chrome || true)" "$(command -v google-chrome || true)" \
           "$(command -v chromium || true)" "$(command -v chromium-browser || true)" \
           "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
           "/Applications/Chromium.app/Contents/MacOS/Chromium" \
           "$HOME"/Library/Caches/ms-playwright/chromium-*/chrome-mac*/*.app/Contents/MacOS/* \
           "$HOME"/.cache/ms-playwright/chromium-*/chrome-linux*/chrome \
           "$HOME"/.cache/rod/browser/chromium-*/chrome; do
    usable_chrome "$c" && { printf '%s' "$c"; return 0; }
  done
  return 1
}
chrome="$(find_chrome)" || missing "no working Chromium found — install one, or run 'bunx playwright install chromium'"

case "$(uname -s)" in
  Darwin) capture_lock=(lockf -s -t); capture_timeout=gtimeout ;;
  *) capture_lock=(flock -w); capture_timeout=timeout ;;
esac
command -v "${capture_lock[0]}" >/dev/null || missing "${capture_lock[0]} is not on PATH"
command -v "$capture_timeout" >/dev/null || missing "$capture_timeout is not on PATH — install GNU coreutils"

# Worktrees and output directories share one slot because their encoders use the same RAM.
capture_wait=120
lock_dir="/tmp/gate-inbox-capture-$(id -u)"
mkdir -m 700 "$lock_dir" 2>/dev/null ||
  [[ -d "$lock_dir" && -O "$lock_dir" && ! -L "$lock_dir" ]] ||
  die "could not prepare the capture lock directory"
exec 9>>"$lock_dir/capture.lock" || die "could not open the capture lock"
if ! "${capture_lock[@]}" 0 9; then
  printf 'capture: waiting for another Gate Inbox capture to finish\n' >&2
  "${capture_lock[@]}" "$capture_wait" 9 || die "could not acquire the capture lock within ${capture_wait}s"
fi

capture_limit=180
capture_deadline=$((SECONDS + capture_limit))
run_with_capture_deadline() {
  local remaining=$((capture_deadline - SECONDS)) status=0
  ((remaining > 0)) || die "capture exceeded its ${capture_limit}s runtime limit"
  # VHS starts the encoder as a child. Stop the group before releasing its slot.
  "$capture_timeout" --signal=KILL "${remaining}s" "$@" || status=$?
  [[ $status -ne 137 ]] || die "capture exceeded its ${capture_limit}s runtime limit"
  return "$status"
}

run_id="$(date -u +%Y%m%d-%H%M%S)"
if [[ -z "$out" ]]; then
  branch="$(git -C "$root" rev-parse --abbrev-ref HEAD 2>/dev/null || echo capture)"
  out="/tmp/claude/gate-capture/${branch//\//-}"
fi
# vhs's tape parser rejects an absolute path after Output/Screenshot, so every
# media path in the tape is relative and vhs runs with $out as its directory.
rel_media="media/$run_id"
rel_video="test-results/$run_id"
media="$out/$rel_media"
video_dir="$out/$rel_video"
work="$out/work"
mkdir -p "$media" "$video_dir" "$work/bin"

shim="$work/bin/chrome"
# Quoted: a macOS browser lives inside an .app bundle, and every one of those
# paths has a space in it.
printf '#!/bin/sh\nexec "%s" --no-sandbox --disable-dev-shm-usage "$@"\n' "$chrome" >"$shim"
chmod +x "$shim"

# The board's tmux children connect over a unix socket, and a socket path is
# capped near 108 bytes — a scratch directory under the run output is long
# enough to blow that, and tmux reports it as "File name too long".
sock="$(mktemp -d /tmp/gib-cap.XXXXXX)"
# A run that fails or is interrupted before the teardown below would otherwise
# leave the board's tmux server running, and with it every demo-agent.sh pane,
# which loops until its server goes away.
trap 'tmux -S "$sock/tmux-$(id -u)/default" kill-server >/dev/null 2>&1 || true; rm -rf "$sock"' EXIT
home="$work/board"
mkdir -p "$home"
rm -f "$home/state.db" "$home/state.db-shm" "$home/state.db-wal"

# A HOME of its own, so nothing the board reads from home -- agent transcripts,
# hooks, the gh login, opencode's store -- is the operator's, and a fixture
# project under it, so the session's dir is a scratch path rather than this
# checkout's real one. Neither this nor the board's home is named home: paths
# under the system home root, drawn as the rail's dir or written into the run
# tape, fail the public evidence check as a user's home directory.
fake_home="$sock/fixture"
project="$fake_home/demo-project"
mkdir -p "$project"
printf '# demo-project\n' >"$project/README.md"
git -C "$project" init -q -b main 2>/dev/null || git -C "$project" init -q

# Refuse rather than record anything of the operator's: each scratch path must
# be new, and none may be the live board's home, the real HOME, or the tmux
# server the operator's sessions are on.
live_home="${GATE_INBOX_HOME:-}"
if [[ -z "$live_home" ]]; then
  case "$(uname -s)" in
    Darwin) live_home="$HOME/Library/Application Support/gate-inbox" ;;
    *) live_home="${XDG_CONFIG_HOME:-$HOME/.config}/gate-inbox" ;;
  esac
fi
real() { (cd -- "$1" 2>/dev/null && pwd -P) || printf '%s' "$1"; }
live_tmux="${TMUX_TMPDIR:-/tmp}"
for scratch in "$home" "$fake_home" "$sock"; do
  for operator in "$live_home" "$HOME" "$live_tmux"; do
    [[ "$(real "$scratch")" != "$(real "$operator")" ]] ||
      die "refusing to capture: scratch path $scratch is the operator's $operator"
  done
done
[[ -z "$(ls -A "$home" 2>/dev/null)" ]] || die "refusing to capture: $home is not empty"

# Demo tools, not the operator's: every session a scenario opens runs the
# canned transcript player, so a capture spawns no real agent and spends no
# tokens. Only a CLI actually installed here can be picked — the board's
# agent picker lists nothing else — so the seeded set is whichever of these
# this machine has, and each one draws a different state on the board.
tools=()
for candidate in claude codex opencode; do
  command -v "$candidate" >/dev/null || continue
  tools+=("$candidate")
  [[ ${#tools[@]} -eq 3 ]] && break
done
[[ ${#tools[@]} -gt 0 ]] || missing "no agent CLI on PATH — the board can only spawn one it can find"

{
  printf 'poll_interval = "1s"\n'
  # The resume commands are overridden too, because the defaults for a real
  # tool are that tool's own binary: a revive or a takeover in a scenario
  # would otherwise launch the real CLI. The conversation id a revive
  # carries is the transcript to replay, which is what the sidecars below
  # hand a foreign pane.
  # The account commands are overridden for the same reason: a session
  # launched on a named account reads that account's token, and a capture
  # must reach no real secret store and put no real token in its work dir.
  for i in "${!tools[@]}"; do
    if [[ ${#transcripts[@]} -gt 0 ]]; then
      transcript="${transcripts[$i % ${#transcripts[@]}]}"
    else
      transcript="$(default_transcript "${tools[$i]}")"
    fi
    printf '\n[tools.%s]\ncommand = "%s/demo-agent.sh %s"\nresume_by_id_command = "%s/demo-agent.sh {id}"\nrevive_command = "%s/demo-agent.sh %s"\n' \
      "${tools[$i]}" "$here" "$transcript" "$here" "$here" "$transcript"
    printf 'account_env = "GATE_INBOX_DEMO_ACCOUNT"\n'
    printf 'account_secret = "demo-{account}"\n'
    printf 'account_command = "echo demo-token"\naccounts_command = "printf '"'"'%%s\\\\n'"'"' demo-EXAMPLE1 demo-EXAMPLE2"\n'
  done
  # A scenario's own settings go last, so a run can shorten a window the
  # board measures in days to one a recording can wait out.
  if [[ -n "${extra_config:-}" ]]; then printf '\n'; cat "$extra_config"; fi
} >"$home/config.toml"
# Bound before launch rather than typed in by the tape: a relaunch line
# carries the scratch home, which the uploader refuses to publish.
if [[ -n "${extra_keys:-}" ]]; then cp "$extra_keys" "$home/keys.toml"; fi

binary="$work/bin/gate-inbox"
# Stamp the commit the recording was made from. This is the one build of the
# board this repository controls -- an operator's own launcher typically runs `go run .`
# from a shell function, and Go stamps nothing under `go run` -- so a capture is
# also the only board whose spans can name a commit without being asked to.
# A tree with no git available still builds; the stamp is simply empty.
revision="$(cd "$root" && git rev-parse HEAD 2>/dev/null || true)"
# The footer identifies the build as a fixture throughout the recording.
(cd "$root" && GOWORK=off run_with_capture_deadline go build \
  -ldflags "-X main.version=0.0.0-capture -X github.com/usestring/gate-inbox/internal/tracing.Revision=$revision" \
  -o "$binary" .) || die "build failed"

# A foreign pane is a session on the board's server that is not gi_*: the
# scan lists that server, and a session by any other name is somebody
# else's. Opened before the board so its transcript has played out by the
# first poll, which is what leaves it reading as idle rather than working.
#
# Each gets the session file Claude Code writes for a live process, in a
# scratch CLAUDE_CONFIG_DIR the board is pointed at: that file is how a
# takeover reads the conversation off the pane, and the id it names is the
# transcript the relaunch replays.
claude_dir="$home/claude"
mkdir -p "$claude_dir/sessions"

# Codex reads its conversations out of CODEX_HOME, and without one pointed at
# the scratch tree the board would bind a seeded codex row to whichever of the
# operator's own rollouts last touched this cwd -- and then read that real
# conversation's questions and history. Scratch, like everything else here.
codex_dir="$home/codex"
mkdir -p "$codex_dir/sessions"

# --codex-question seeds a rollout holding one question in the given state, so
# a capture can show what the board does about a codex question nobody
# answered. The records are the ones taken off the live probe on 2026-09-09:
# the ask, and the {"answers":{}} its auto-resolution timer returned 123.2s
# later. "expired" is that pair; "open" is the ask with nothing back yet.
if [[ -n "$codex_question" ]]; then
  case "$codex_question" in
    expired|open) ;;
    *) die "--codex-question takes expired or open, not $codex_question" ;;
  esac
  cq_id="01a0846e-b46b-7482-8e6d-33ad3d8e09fe"
  cq_dir="$codex_dir/sessions/2026/09/09"
  mkdir -p "$cq_dir"
  {
    printf '{"type":"session_meta","payload":{"session_id":"%s","cwd":"%s","source":"cli","originator":"codex-tui"}}\n' \
      "$cq_id" "$project"
    head -1 "$root/internal/codexq/testdata/expired-blocking.jsonl"
    [[ "$codex_question" == "expired" ]] && sed -n '2p' "$root/internal/codexq/testdata/expired-blocking.jsonl"
  } >"$cq_dir/rollout-2026-09-09T04-30-42-$cq_id.jsonl"
  # Id capture only considers a rollout whose modtime is no more than
  # clockSlack (10s) older than the session's launch, and the seeding
  # keystrokes do not reach the board for the best part of a minute after
  # this file is written. A modtime in the future clears that window however
  # long the run takes to get there.
  touch -d '+1 hour' "$cq_dir/rollout-2026-09-09T04-30-42-$cq_id.jsonl"
  printf 'capture: seeded a %s codex question\n' "$codex_question"
fi
for i in "${!foreign[@]}"; do
	if [[ -r "$here/demo/${foreign[$i]}.jsonl" ]]; then
		project_dir="$(printf '%s' "$project" | sed 's/[^a-zA-Z0-9]/-/g')"
		mkdir -p "$claude_dir/projects/$project_dir"
		cp "$here/demo/${foreign[$i]}.jsonl" "$claude_dir/projects/$project_dir/${foreign[$i]}.jsonl"
	fi
  name="operator-$((i + 1))"
  # The scratch server outlives this client and must not inherit the capture lock.
  env -u TMUX -u TMUX_PANE TMUX_TMPDIR="$sock" tmux -L default new-session -d \
    -s "$name" -c "$project" -x "${cols:-120}" -y "${rows:-40}" \
    "$here/demo-agent.sh ${foreign[$i]}" 9>&- || die "foreign pane ${foreign[$i]} failed"
  pid="$(TMUX_TMPDIR="$sock" tmux -L default list-panes -t "$name" -F '#{pane_pid}')"
  printf '{"pid":%s,"sessionId":"%s","cwd":"%s","startedAt":%s,"kind":"cli"}\n' \
    "$pid" "${foreign[$i]}" "$project" "$(($(date +%s) * 1000))" >"$claude_dir/sessions/$pid.json"
done

# The theme is a settings row in the board's store, so seed the scratch one
# with the palette this capture should record in. Only that row is touched —
# never a session.
themeseed="$work/bin/themeseed"
(cd "$root" && GOWORK=off run_with_capture_deadline go build -o "$themeseed" ./tools/capture/themeseed) || die "themeseed build failed"
if [[ "$theme" == "current" ]]; then
  seeded="$(run_with_capture_deadline "$themeseed" --from "${GATE_INBOX_HOME:-}" --to "$home")"
else
  seeded="$theme"
  run_with_capture_deadline "$themeseed" --to "$home" --set "$theme" >/dev/null
fi
printf 'capture: theme %s\n' "${seeded:-default}"
if [[ $reviews -eq 1 ]]; then
  run_with_capture_deadline "$themeseed" --to "$home" --reviews >/dev/null || die "review seeding failed"
  printf 'capture: seeded the review queue\n'
fi
if [[ $leave_stopped_unmarked -eq 1 ]]; then
  run_with_capture_deadline "$themeseed" --to "$home" --leave-stopped-unmarked || die "reopen setting seeding failed"
fi

# The margin around the board and the board's own background are painted by
# different things, so a mismatch reads as a rendering bug. OLED gets a black
# terminal spelled out, since vhs ships no theme by that name; anything else
# takes the vhs theme of the same name when there is one.
vhs_theme=""
vhs_theme_json=""
if [[ "$seeded" == "oled" ]]; then
  vhs_theme_json='{ "name": "oled", "background": "#000000", "foreground": "#e6e6e6", "selection": "#303030", "cursor": "#e6e6e6", "black": "#000000", "red": "#ff5f5f", "green": "#5fd75f", "yellow": "#d7d75f", "blue": "#5f87ff", "magenta": "#d787d7", "cyan": "#5fd7d7", "white": "#e6e6e6", "brightBlack": "#5f5f5f", "brightRed": "#ff8787", "brightGreen": "#87ff87", "brightYellow": "#ffff87", "brightBlue": "#87afff", "brightMagenta": "#ffafff", "brightCyan": "#87ffff", "brightWhite": "#ffffff" }'
elif [[ -n "$seeded" ]]; then
  vhs_theme="$(run_with_capture_deadline vhs themes 2>/dev/null | grep -ixF "$seeded" | head -1 || true)"
fi
if [[ -n "$terminal_bg" ]]; then
  [[ "$terminal_bg" =~ ^#[0-9a-fA-F]{6}$ ]] || die "--terminal-bg wants #rrggbb, got $terminal_bg"
  vhs_theme=""
  vhs_theme_json='{ "name": "terminal", "background": "'"$terminal_bg"'", "foreground": "#e6e6e6", "selection": "#303030", "cursor": "#e6e6e6", "black": "#000000", "red": "#ff5f5f", "green": "#5fd75f", "yellow": "#d7d75f", "blue": "#5f87ff", "magenta": "#d787d7", "cyan": "#5fd7d7", "white": "#e6e6e6", "brightBlack": "#5f5f5f", "brightRed": "#ff8787", "brightGreen": "#87ff87", "brightYellow": "#ffff87", "brightBlue": "#87afff", "brightMagenta": "#ffafff", "brightCyan": "#87ffff", "brightWhite": "#ffffff" }'
fi

# Default to the terminal the operator is actually looking at, so a capture is
# the board at the size they run it rather than an arbitrary window.
if [[ -z "$cols" || -z "$rows" ]]; then
  read -r detected_cols detected_rows <<<"$(tmux display-message -p '#{client_width} #{client_height}' 2>/dev/null || true)"
  [[ "${detected_cols:-0}" -gt 20 ]] || detected_cols="$(tput cols 2>/dev/null || echo 0)"
  [[ "${detected_rows:-0}" -gt 10 ]] || detected_rows="$(tput lines 2>/dev/null || echo 0)"
  [[ "${detected_cols:-0}" -gt 20 ]] || detected_cols=160
  [[ "${detected_rows:-0}" -gt 10 ]] || detected_rows=45
  cols="${cols:-$detected_cols}"
  rows="${rows:-$detected_rows}"
fi

# vhs sizes its terminal in pixels and the board in cells, and nothing reports
# the cell size for a font at a given size — so measure it. Two probes at known
# pixel sizes separate the cell from the padding, which one probe cannot, and
# the result is cached per font size because it never moves for a given vhs.
cell_cache="$work/cell-$font_size.txt"
probe_cells() { # $1 width, $2 height -> "<cols> <rows>"
  local w="$1" h="$2" tape="$work/probe.tape"
  rm -f "$work/probe.txt"
  {
    printf 'Output work/probe.gif\n'
    printf 'Set Width %s\nSet Height %s\nSet FontSize %s\n' "$w" "$h" "$font_size"
    printf 'Type "echo ${COLUMNS} ${LINES} > work/probe.txt"\nEnter\nSleep 1500ms\n'
  } >"$tape"
  (cd "$out" && PATH="$work/bin:$PATH" run_with_capture_deadline vhs "$tape" >/dev/null 2>&1)
  cat "$work/probe.txt" 2>/dev/null
}
if [[ -z "$width" || -z "$height" ]]; then
  if [[ ! -r "$cell_cache" ]]; then
    printf 'capture: measuring the terminal cell at font size %s\n' "$font_size"
    read -r c1 r1 <<<"$(probe_cells 1400 800)"
    read -r c2 r2 <<<"$(probe_cells 2000 1000)"
    [[ "${c2:-0}" -gt "${c1:-0}" && "${r2:-0}" -gt "${r1:-0}" ]] || die "cell probe failed (got '${c1:-} ${r1:-}' then '${c2:-} ${r2:-}')"
    awk -v c1="$c1" -v r1="$r1" -v c2="$c2" -v r2="$r2" \
      'BEGIN { cw = 600 / (c2 - c1); ch = 200 / (r2 - r1); printf "%f %f %f %f\n", cw, 1400 - c1 * cw, ch, 800 - r1 * ch }' \
      >"$cell_cache"
  fi
  read -r cell_w pad_x cell_h pad_y <"$cell_cache"
  # Round up: a capture a cell wider than the terminal is invisible, a cell
  # narrower silently truncates the board's rightmost column.
  width="${width:-$(awk -v n="$cols" -v c="$cell_w" -v p="$pad_x" 'BEGIN { printf "%d", int(n * c + p + 0.999) }')}"
  height="${height:-$(awk -v n="$rows" -v c="$cell_h" -v p="$pad_y" 'BEGIN { printf "%d", int(n * c + p + 0.999) }')}"
fi
printf 'capture: %sx%s cells at font size %s = %sx%s px\n' "$cols" "$rows" "$font_size" "$width" "$height"

# Every credential and home the board could read is withheld or scratch, and
# the device label is a fixed name rather than whatever SSH_CONNECTION says,
# since Settings prints it. The launcher lives in the scratch tmux directory,
# outside the run output, so the absolute paths it holds never sit beside the
# recording the uploader scans; the tape only names it. See runtape.sh.
launcher_dir="$sock/bin"
mkdir -p "$launcher_dir"
{
  printf '#!/usr/bin/env bash\n'
  printf 'exec 9>&-\n'
  printf 'cd %q || exit 1\n' "$project"
  printf 'exec env -u TMUX -u TMUX_PANE -u GATE_INBOX_SESSION_ID'
  printf ' -u LINEAR_API_KEY -u GITHUB_TOKEN -u GH_TOKEN -u OPENCODE_DB'
  printf ' -u TYPESAFE_API_KEY -u WORKERS_API_KEY -u WORKERS_AI_URL'
  printf ' -u SSH_CONNECTION -u SSH_CLIENT -u SSH_TTY GATE_INBOX_DEVICE=capture'
  printf ' HOME=%q XDG_CONFIG_HOME=%q XDG_DATA_HOME=%q' "$fake_home" "$fake_home/.config" "$fake_home/.local/share"
  printf ' XDG_STATE_HOME=%q XDG_CACHE_HOME=%q' "$fake_home/.local/state" "$fake_home/.cache"
  printf ' GATE_INBOX_HOME=%q CLAUDE_CONFIG_DIR=%q CODEX_HOME=%q' "$home" "$claude_dir" "$codex_dir"
  printf ' TMUX_TMPDIR=%q %q "$@"\n' "$sock" "$binary"
} >"$launcher_dir/gib-cap-launch"
chmod +x "$launcher_dir/gib-cap-launch"

tape="$work/run-$run_id.tape"
[[ $no_seed -eq 1 ]] && tools=()
CAP_WIDTH="$width" CAP_HEIGHT="$height" CAP_FONT_SIZE="$font_size" \
  CAP_VHS_THEME="$vhs_theme" CAP_VHS_THEME_JSON="$vhs_theme_json" \
  "$here/runtape.sh" "$scenario" "$rel_media" "$rel_video" ${tools[@]+"${tools[@]}"} >"$tape"

(cd "$out" && PATH="$launcher_dir:$work/bin:$PATH" GIB_CAP_HOME="$home" \
  GIB_CAP_TMUX="$sock/tmux-$(id -u)/default" run_with_capture_deadline vhs "$tape")

printf '%s' "$run_id" >"$out/media/.latest-run"
tmux -S "$sock/tmux-$(id -u)/default" kill-server >/dev/null 2>&1 || true
rm -rf "$sock"
[[ $keep_home -eq 1 ]] || rm -rf "$home"

# vhs can drive a whole tape, print "Creating board.gif...", exit 0 and write
# none of it -- 0.12.0 does exactly that (it cancels the context its ffmpeg
# runs under before rendering; 0.12.1 fixed it), and nothing earlier in the run
# notices: the cell probe passes because it reads a file the recorded shell
# wrote, not one vhs encoded. Unchecked, a capture ends by printing three paths
# that do not exist and post-to-pr.ts is the first thing to find out.
for artefact in "$media/board.gif" "$video_dir/video.webm" "$media/zz-final.png"; do
  [[ -s "$artefact" ]] && continue
  die "$(run_with_capture_deadline vhs --version 2>/dev/null || echo vhs) exited 0 without writing $artefact.
  0.12.0 records nothing at all; upgrade to 0.12.1 or later:
  brew upgrade vhs  (or: go install github.com/charmbracelet/vhs@latest)"
done

# Last line of defence in the driver itself: the operator's home path or login
# anywhere in the recorded screen text means the scratch setup leaked.
if [[ -s "$media/board.txt" ]] && grep -qiF -e "$HOME/" -e "$(id -un)@" "$media/board.txt"; then
  rm -rf "$media" "$video_dir"
  die "the recording shows the operator's home or login; deleted it -- fix the leak before recording again"
fi

# Provenance for the uploader, which publishes nothing without it: the scratch
# tmux server, board home and HOME this run used, and the hash of every file it
# wrote, so a frame from anywhere else cannot ride along under this run's name.
"$here/manifest.sh" "$media/capture.json" "$run_id" "$sock" "$home" "$fake_home" \
  "$media"/*.png "$media"/*.gif "$video_dir/video.webm" || die "could not write the provenance manifest"

printf '\ncapture %s\n  stills : %s\n  video  : %s\n  gif    : %s\n  proof  : %s\n\n' \
  "$run_id" "$media" "$video_dir/video.webm" "$media/board.gif" "$media/capture.json"
printf 'the uploader checks capture.json and scans every frame before anything is published.\n'
