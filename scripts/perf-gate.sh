#!/usr/bin/env bash
# Run the performance regression gate (app.TestPerfGateE2E) and print what
# it measured as JSON. docs/performance/perf-gate.md explains the load, the
# metrics and every knob.
#
#   scripts/perf-gate.sh run [--rev REV | --tree DIR | --bin BIN] [--runs N] [--out DIR]
#   scripts/perf-gate.sh compare --base REV|DIR --head REV|DIR [--runs N] [--out DIR]
#
# run measures one build N times (default 1) and prints the median and spread
# of every metric; with the default budgets it fails when a run is over one.
# compare measures two builds N times each (default 3), alternating base and
# head so a change in the machine's load lands on both, and prints a verdict
# per metric; it exits 1 when a headline metric got worse beyond the runs'
# own noise.
#
# A build is a git revision of this repository (exported with git archive,
# so the checkout is never touched) or the directory of a gate-inbox tree,
# such as another worktree. The load and the measuring always come from this
# checkout: base and head are measured by the same test, against the same
# synthetic board.
#
# Every run is isolated: its own TMUX_TMPDIR and tmux servers, a scratch
# GATE_INBOX_HOME and HOME, and nothing reachable from the tmux server or the
# board you are working in. On a machine whose sandbox refuses unix-socket
# connects, run this outside it.
set -euo pipefail

usage() {
	sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
}

root=$(cd "$(dirname "$0")/.." && pwd)
mode=${1:-}
[ -n "$mode" ] || usage
shift
runs="" out="" rev="" tree="" bin="" base="" head=""
while [ $# -gt 0 ]; do
	case "$1" in
	--runs) runs=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--rev) rev=$2; shift 2 ;;
	--tree) tree=$2; shift 2 ;;
	--bin) bin=$2; shift 2 ;;
	--base) base=$2; shift 2 ;;
	--head) head=$2; shift 2 ;;
	-h | --help) usage ;;
	*) echo "perf-gate: unknown argument $1" >&2; usage ;;
	esac
done

out=${out:-${TMPDIR:-/tmp}/perf-gate-$(date +%Y%m%d-%H%M%S)}
work=$out/.work
mkdir -p "$work"
log() { printf 'perf-gate: %s\n' "$*" >&2; }

# resolve prints the tree a build names: a directory as given, or a revision
# exported into the work directory.
resolve() {
	local spec=$1 name=$2
	if [ -d "$spec" ]; then
		[ -f "$spec/go.mod" ] || { log "$spec is not a gate-inbox tree (no go.mod)"; exit 2; }
		(cd "$spec" && pwd)
		return
	fi
	local dir
	dir=$(mktemp -d "$work/tree-$name.XXXXXX")
	git -C "$root" archive "$spec" | tar -x -C "$dir"
	log "$name: exported $(git -C "$root" rev-parse --short "$spec^{commit}") ($spec) to $dir"
	echo "$dir"
}

# replaces prints the replace directives of the go.mod in a tree, single-line
# and block form alike, as one single-line directive per line. go applies
# them only in the main module, so the board's module has to carry them for
# the board to build against the dependencies the tree pins.
replaces() {
	awk '
		block && /^[ \t]*\)/ { block = 0; next }
		!block && /^replace[ \t]*\(/ { block = 1; next }
		!block && !/^replace[ \t]/ { next }
		{
			spec = $0
			if (!block) sub(/^replace/, "", spec)
			sub(/^[ \t]+/, "", spec)
			if (spec != "" && spec !~ /^\/\//) print "replace " spec
		}
	' "$1/go.mod"
}

# build makes the perf board from app/testdata/perfboard against a tree, the
# way app.buildModuleAt does: a module of its own that requires the tree
# through a replace and carries the tree's replaces, so the same load
# extension builds against any tree.
build() {
	local tree=$1 bin=$2 module
	module=$(mktemp -d "$work/module.XXXXXX")
	cp "$root/app/testdata/perfboard/main.go" "$module/main.go"
	cp "$tree/go.sum" "$module/go.sum"
	{
		echo "module example.test/perfboard"
		echo
		grep -m1 '^go ' "$tree/go.mod"
		echo
		echo "require github.com/usestring/gate-inbox v0.0.0"
		echo
		# Quoted, because go.mod reads an unquoted // as a comment, and the
		# default out under macOS's TMPDIR (which ends in /) puts one here.
		echo "replace github.com/usestring/gate-inbox => \"$tree\""
		replaces "$tree"
	} >"$module/go.mod"
	(cd "$module" && GOWORK=off GOFLAGS=-mod=mod CGO_ENABLED=0 go build -buildvcs=false -o "$bin" .)
}

# measure runs the gate once against bin, into dir.
measure() {
	local bin=$1 dir=$2 label=$3 budgets=$4
	mkdir -p "$dir"
	local tmux_dir status=0
	tmux_dir=$(mktemp -d "$work/tmux.XXXXXX")
	log "measuring $label -> $dir"
	(
		cd "$root/app"
		env -u TMUX -u TMUX_PANE TMUX_TMPDIR="$tmux_dir" LANG=C.UTF-8 LC_ALL=C.UTF-8 TERM=xterm-256color \
			GATE_INBOX_PERF_GATE=1 GATE_INBOX_PERF_BIN="$bin" GATE_INBOX_PERF_OUT="$dir" \
			GATE_INBOX_PERF_LABEL="$label" GATE_INBOX_PERF_BUDGETS="$budgets" \
			"$work/app.test" -test.run '^TestPerfGateE2E$' -test.count=1 -test.v -test.timeout 30m
	) >"$dir/test.log" 2>&1 || status=$?
	if [ ! -f "$dir/summary.json" ]; then
		log "$label wrote no summary (exit $status); see $dir/test.log"
		tail -20 "$dir/test.log" >&2
		exit 2
	fi
	return "$status"
}

log "building the gate test from $root"
(cd "$root" && CGO_ENABLED=0 go test -c -o "$work/app.test" ./app)
(cd "$root" && CGO_ENABLED=0 go build -o "$work/perfgate" ./tools/perfgate)

case "$mode" in
run)
	runs=${runs:-1}
	if [ -z "$bin" ]; then
		if [ -n "$tree" ]; then
			tree=$(resolve "$tree" run)
		elif [ -n "$rev" ]; then
			tree=$(resolve "$rev" run)
		else
			tree=$root
		fi
		bin=$work/board-run
		build "$tree" "$bin"
	fi
	failed=0
	for i in $(seq 1 "$runs"); do
		measure "$bin" "$out/run/run-$i" "run-$i" "${GATE_INBOX_PERF_BUDGETS:-on}" || failed=1
	done
	"$work/perfgate" summarize "$out/run" | tee "$out/report.json"
	log "report: $out/report.json"
	[ "$failed" -eq 0 ] || log "a run was over budget or its behaviour check failed; see $out/run/*/test.log"
	exit "$failed"
	;;
compare)
	if [ -z "$base" ] || [ -z "$head" ]; then usage; fi
	runs=${runs:-3}
	base_tree=$(resolve "$base" base)
	head_tree=$(resolve "$head" head)
	build "$base_tree" "$work/board-base"
	build "$head_tree" "$work/board-head"
	for i in $(seq 1 "$runs"); do
		measure "$work/board-base" "$out/base/run-$i" "base-$i" off || true
		measure "$work/board-head" "$out/head/run-$i" "head-$i" off || true
	done
	status=0
	"$work/perfgate" compare -base "$out/base" -head "$out/head" | tee "$out/report.json" || status=$?
	log "report: $out/report.json"
	exit "$status"
	;;
*)
	usage
	;;
esac
