#!/usr/bin/env bash
# A stand-in Claude Code pane for the fleet cost harness: enough of the
# screen's shape that the board's claude rules read it as a real one.
#
#   fleetagent.sh <mode> <dir>
#
# mode: working  a spinner row redrawn ten times a second over a growing
#                transcript, the way Claude Code's renderer repaints a turn
#       idle     a finished turn and an empty input box; every line typed
#                into it is appended to <dir>/typed.log
#       dialog   a permission dialog waiting on an answer
# dir:  <dir>/fanout.pids gets the idle children's pids, for the test to reap
#
# FLEET_FANOUT=N adds N idle children, for a process tree the size of a real
# agent's (MCP servers, shells, language servers).
set -u
mode=$1 dir=$2

for _ in $(seq 1 "${FLEET_FANOUT:-0}"); do
	sleep 1000000 &
	echo $! >>"$dir/fanout.pids"
done

cols=$(tput cols 2>/dev/null || echo 120)
rule=$(printf '─%.0s' $(seq 1 "$cols"))

box() {
	printf '%s\n' "$rule"
	printf '❯ \n'
	printf '%s\n' "$rule"
	printf '  ? for shortcuts\n'
}

printf '╭───────────────────────────────────────╮\n'
printf '│ ✻ Welcome to Claude Code!             │\n'
printf '╰───────────────────────────────────────╯\n\n'
for i in $(seq 1 20); do
	printf '⏺ Read(src/file_%d.go)\n  ⎿  Read %d lines\n\n' "$i" "$((i * 37))"
done

if [ "$mode" = idle ]; then
	printf '⏺ Done. The change is on the branch.\n\n'
	printf '✻ Cooked for 4m 12s\n\n'
	box
	while IFS= read -r line; do
		printf '%s\n' "$line" >>"$dir/typed.log"
	done
	exec sleep 1000000
fi

if [ "$mode" = dialog ]; then
	printf '⏺ Bash(rm -rf build/)\n\n'
	printf ' Bash command\n\n   rm -rf build/\n\n Do you want to proceed?\n'
	printf ' ❯ 1. Yes\n   2. No, and tell Claude what to do differently (esc)\n\n'
	printf ' Enter to confirm · Esc to cancel\n'
	exec sleep 1000000
fi

glyphs=(✻ ✳ ✶ ✽ ✢ ·)
n=0 secs=0 tick=0
while :; do
	# A new tool line every few seconds scrolls the transcript, and the
	# spinner row repaints in place between them, as Ink does.
	if ((tick % 30 == 0)); then
		n=$((n + 1))
		printf '⏺ Bash(go test ./internal/pkg%d/...)\n  ⎿  ok  \t%d.%03ds\n\n' "$n" "$((n % 9))" "$((n * 7 % 1000))"
	fi
	g=${glyphs[$((tick % ${#glyphs[@]}))]}
	printf '%s Zigzagging… (%ds · ↓ %d.%dk tokens · esc to interrupt)\n\n' "$g" "$secs" "$((tick / 40))" "$((tick % 10))"
	box
	sleep 0.1
	tick=$((tick + 1))
	secs=$((tick / 10))
	# Back up over the spinner, its blank line and the input box.
	printf '\033[6A\033[J'
done
