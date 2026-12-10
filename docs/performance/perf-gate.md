# Performance regression gate

The perf gate holds a scratch board over a synthetic board shaped like an operator's, measures one
window of it, and checks the result against budgets. It exists because the Nov 30, 2026 livelock
(#520: one queued message to a working Claude pane ran poll passes back to back) multiplied the
board's CPU by about 20 and nothing failed. A change that touches the poll pass, delivery, the
tmux driver, board listings, rendering or the search index should show its numbers from this gate,
on its base and on its head, in its pull request.

It is three pieces:

| Piece | What it does |
|---|---|
| `app/perfgate_e2e_test.go` (`TestPerfGateE2E`) | Builds the board, seeds the load, measures one window, writes `summary.json`, fails over budget |
| `scripts/perf-gate.sh` | Runs the test against one build (`run`) or two (`compare`), N times, and prints JSON |
| `tools/perfgate` | Reduces runs to medians and spread, and judges base against head |

## Running it

Run it outside any sandbox that refuses unix-socket connects: the test drives its own tmux
servers. Every run is isolated (its own `TMUX_TMPDIR`, tmux sockets, `GATE_INBOX_HOME` and `HOME`),
so it never reaches the tmux server or the board you work in.

```bash
# One build, once, with the budgets enforced: what the Perf gate workflow runs.
scripts/perf-gate.sh run

# Any revision or tree, three times, medians and spread.
scripts/perf-gate.sh run --rev origin/main --runs 3

# Base against head: three runs each, alternating, a verdict per metric.
# Exits 1 when a headline metric is worse beyond noise.
scripts/perf-gate.sh compare --base origin/main --head . --runs 3

# The test alone.
GATE_INBOX_PERF_GATE=1 go test ./app -run '^TestPerfGateE2E$' -count=1 -timeout 15m -v
```

A build is a git revision (exported with `git archive`, so the checkout is untouched) or the
directory of a gate-inbox tree, such as another worktree. The load and the measuring always come
from the checkout the script runs in, so base and head are measured by the same test.

One run takes about two and a half minutes: about a minute to seed and settle, a 60 s window and
teardown. `compare --runs 3` takes about fifteen.

Output goes to `--out` (default `$TMPDIR/perf-gate-<time>`): `report.json`, and per run
`summary.json`, `board.pprof` (a CPU profile of the window), `board-allocs.pprof` (what the window
allocated, a delta), `board-heap.pprof` (the live heap at the end of the window, after a
collection), `tmux-counts.json`, `trace.jsonl`, `board.log`, `board-screen.txt`, `busy-pane.txt`
and `test.log`. `go tool pprof -top -sample_index=alloc_space board-allocs.pprof` ranks the
allocation sites; `-sample_index=alloc_objects` ranks them by count.

## The load

Everything is seeded before the board starts, from `app/testdata/fleetagent.sh` stand-ins and the
store. The defaults follow the paths the December 2026 profiles found hot on a live board.

| Part | Default | Why |
|---|---|---|
| Live stand-in Claude panes | 50 (`GATE_INBOX_PERF_PANES`) | The size of the board the research harness used |
| ↳ busy pane with a queued message | 1 | Today's working footer, `⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt`, as the last line, caret parked in an empty composer. Claude types ahead, so the pass delivers to it while it works: the path #520 broke |
| ↳ working spinners | ~10 | Repaint ten times a second; one of them is open in the board's focus view, which captures it on the focus cadence |
| ↳ resting panes with a queued message | ~20 | The delivery path; each message must be typed in |
| ↳ permission dialogs | ~10 | Must read waiting |
| ↳ adopted panes | a sixth (8) | On a tmux server of their own, registered by pane id. Every board listing asks tmux for each one's directory, a fork per pane per listing |
| Dead rows | 150 (`GATE_INBOX_PERF_DEAD`) | Rows an operator's board keeps; every listing reads them |
| Archived rows | 300 (`GATE_INBOX_PERF_ARCHIVED`) | Filed rows; the store scans past them |
| Claude transcripts | 256 KiB per live row, a quarter that per dead row, a sixteenth per archived row (`GATE_INBOX_PERF_TRANSCRIPT_KB`) | The search index reads them; it is most of a live board's heap |
| Whole-board listings per pass | 6 (`GATE_INBOX_PERF_LISTS`) | `app/testdata/perfboard`'s `passlister` extension lists the board from `OnPass` the way the measured board's extensions did: one supervising long-running work three times a pass, and three others once each |
| Hook status files | one per live pane | As Claude Code's hooks write them; `status_source = "claude-hooks"` |

The board under test is `app/testdata/perfboard`: this module's board plus `passlister`. It imports
only the public `app` and `extension` packages, so the same source builds against any tree,
older ones included. `GATE_INBOX_PERF_BIN` and `GATE_INBOX_PERF_CONFIG` measure a board built
elsewhere, such as a distribution's build with its own extensions enabled; set
`GATE_INBOX_PERF_LISTS=0` then, so `passlister`'s section is left out.

The board's network probe is pointed at a loopback server, and its HTTP proxy at a port that
refuses every connection, so nothing leaves the machine. Without the loopback probe the board would
call itself offline within a minute and hold every queued message, and the delivery paths would go
quiet.

## The metrics

Each run's `summary.json`. Rates are per second over the window; CPU is percent of one core.

| Metric | Source | Headline |
|---|---|---|
| `poll_passes_per_s`, `poll_pass_p50_ms` | `poll.pass` spans in the trace file | ✓ |
| `poll_back_to_back_pct` | the share of those passes that started within 100 ms of the previous pass's end | |
| `tmux_exec_per_s`, `tmux_exec_by_verb` | `/debug/tmux` (forked tmux commands, by subcommand) | ✓ |
| `board_list_per_s`, `board_list_p50_ms` | `sessioncmd.board.list` spans | ✓ |
| `board_cpu_pct` | the board's own `utime+stime` | ✓ |
| `heap_inuse_bytes`, `allocs_per_s`, `alloc_bytes_per_s`, `gc_per_s` | `runtime.MemStats` from `/debug/pprof/heap?debug=1` | heap, allocs ✓ |
| `rss_bytes`, `rss_peak_bytes` | `/proc/<pid>/status` `VmRSS`, `VmHWM` | RSS ✓ |
| `children_cpu_pct` | CPU of the tmux commands the board forked and reaped | |
| `tmux_server_cpu_pct`, `adopt_server_cpu_pct` | the agents' and the adopted panes' tmux servers | |
| `tmux_control_per_s` | commands sent down the board's control-mode clients | |
| `tmux_direct_per_s`, `tmux_direct_by_verb` | reads the board's in-process client carried without a fork (`/debug/tmux` `direct`) | |
| `read_mb_per_s`, `goroutines` | `/proc/<pid>/io` `rchar`; the goroutine profile | |

`behaviour` records what the board made of the stand-ins after the window: working panes read
working, dialogs read waiting, every resting pane's message was typed in, adopted panes stayed live,
and the focus view opened. Any miss is a test failure, so a change cannot pass the budgets by
reading panes wrong or by not delivering. Whether the busy pane's type-ahead message landed
(`type_ahead_delivered`) is reported but not judged: it is the thing a fix may change on purpose.

The run is traced to a file with every span kept (`GATE_INBOX_TRACE_SAMPLE=1`), because the pass
and listing rates come from the spans. That costs CPU, more than a board's default sampled tracing,
and it is the same on both sides of a compare. A change to tracing itself shows up in the board's
CPU here; to measure without it, set `GATE_INBOX_PERF_TRACES=0`, which reports the two span rates
as `null`.

## Budgets

The test fails a run over any of these. They are deliberately loose: they catch a step change on a
slow or shared runner without flaking on noise. `compare` is the tool for small changes.

| Budget | Default | Override |
|---|---|---|
| Poll passes/s | 1 | `GATE_INBOX_PERF_MAX_PASSES` |
| Back-to-back poll passes | 50% | `GATE_INBOX_PERF_MAX_BACK_TO_BACK` |
| tmux execs/s | 80 | `GATE_INBOX_PERF_MAX_EXECS` |
| `board.list`/s | 8 | `GATE_INBOX_PERF_MAX_LISTS` |
| Board CPU % | none | `GATE_INBOX_PERF_MAX_CPU` |

`GATE_INBOX_PERF_BUDGETS=off` reports without judging; `compare` sets it.

A healthy board's pass waits for the next two-second tick, or for an event such as a delivery, so
its pass rate stays near 0.5/s and few of its passes start as the last one ends. Its tmux commands
follow timers too. The focus view captures a repainting pane at most 25 times a second, and each
listing asks every tmux server for its panes once (#1051; before it, a listing also asked for each
adopted pane's directory, 24 `display-message` a second at 8 panes and 3 listings a second). That
holds a healthy board near 28 tmux execs/s however fast the machine, and near 50/s before #1051. A
machine short of CPU reads lower, because the focus view falls behind its cadence.

The Nov 30 livelock started each pass a few milliseconds after the last. On a machine with CPU to
spare that runs passes several times a second and multiplies the tmux commands and listings with
them. On a machine short of CPU the livelocked board slows down with everything else and can come
in under the rate budgets, but nearly every pass still starts back to back, so the back-to-back
budget catches it there.

The budgets were set from two base/head pairs on a 16-core machine at a load average of about 115,
with the board built from `main` before the livelock fix (#948) and with the fix. One more run of
each, on the same machine at a load average of 25 to 46, checked them:

| Metric | Livelock, load ~115 | Fixed, load ~115 | Livelock, load 25–46 | Fixed, load 25–46 | Budget |
|---|---|---|---|---|---|
| Poll passes/s | 1.48, 1.57 | 0.47, 0.50 | 6.57 | 0.50 | 1 |
| Back-to-back passes | 93%, 94% | 8%, 18% | 97% | 0% | 50% |
| tmux execs/s | 33.3, 37.8 | 25.7, 30.1 | 103 | 50.5 | 80 |
| `board.list`/s | 2.6, 3.0 | 2.3, 2.6 | 7.6 | 3.0 | 8 |
| Board CPU % | 24.8, 25.6 | 17.1, 19.4 | 57.5 | 19.8 | |
| Heap in use | 65, 76 MB | 68, 69 MB | 101 MB | 61 MB | |
| RSS | 147, 148 MB | 143, 145 MB | 157 MB | 144 MB | |

The busy pane's type-ahead message stayed queued on every livelocked run and was delivered on every
fixed one.

On a GitHub-hosted runner (`ubuntu-24.04`, which the workflow uses), the margin either side of the
budgets is wider than on the loaded machine:

| Metric | Livelock (base before #948) | Fixed (`main` with #948 and #1051) | Budget |
|---|---|---|---|
| Poll passes/s | 42.0 | 0.50 | 1 |
| Back-to-back passes | 100% | 0% | 50% |
| tmux execs/s | 530 | 28.2 | 80 |
| `board.list`/s | 40.0 | 3.0 | 8 |
| Board CPU % | 142 | 10.2 | |
| Heap in use | 81 MB | 81 MB | |
| RSS | 153 MB | 138 MB | |

The fixed board delivered the type-ahead message and passed every behaviour check.

## Compare: medians and the noise band

A single run on a shared machine says little: another process can cost a run several points of
CPU. `compare` runs base and head alternately, N times each, and for every metric reports each
side's median, range and spread (half the range as a percentage of the median), then:

- `noise_band_pct` is the larger of the two spreads, and never less than 5%;
- `worse` means the head's median is above the base's by more than the band **and** every head run
  is above every base run; `better` is the mirror; anything else is `same`;
- the script exits 1 when a headline metric is `worse`.

`poll_back_to_back_pct` gets a verdict but is not a headline metric: a healthy board's share is a
few percent or none, where one more event-driven pass is a large relative change. The test's budget
judges it.

With three runs a side, the no-overlap rule is what keeps one unlucky run from failing a change. On
a loaded machine, prefer `--runs 5`.

## Showing the numbers in a pull request

Run `compare` with the base your branch targets and your branch, at least three runs each, on one
machine with nothing else of yours running, and paste the medians and the noise band for poll
passes/s, tmux execs/s, board CPU, heap in use and RSS. Say what else was running on the machine.

## In CI

`.github/workflows/perf-gate.yml` runs `scripts/perf-gate.sh run` on a GitHub-hosted runner of its
own. It is not part of the `CI` workflow and does not run on every pull request. It runs on a pull
request that changes non-test code under `internal/ui`, `internal/dialog`, `internal/tmux`,
`internal/tmuxguard` or `internal/sessioncmd`, where the poll pass, delivery, pane reading, the tmux
driver and board listings live, or that changes the gate itself. Any other branch can ask for a run:

```bash
gh workflow run perf-gate.yml --ref <branch>
```

A run holds the runner for about two minutes and twenty seconds: about ten seconds to check out and
set up Go, then the gate's own two minutes (building the test and the board, a minute of seeding
and settling, the 60 s window). The filter still matches most pull requests, because most work
lands in `internal/ui`: of the 150 commits on `main` from December 2 to 8, 2026, 93 changed
non-test code under those directories.

If CI cost matters more than an automatic catch, delete the workflow. Nothing depends on it, and the
test stays a local tool. `TestPerfGateE2E`'s comment lists what else to delete to drop the gate
altogether.

## Knobs

| Variable | Default | |
|---|---|---|
| `GATE_INBOX_PERF_GATE` | unset | Must be set for the test to run |
| `GATE_INBOX_PERF_BIN` | built | A board binary to measure; built from `GATE_INBOX_PERF_TREE` otherwise |
| `GATE_INBOX_PERF_TREE` | this module | The gate-inbox tree to build the perf board against |
| `GATE_INBOX_PERF_OUT` | a temp dir | Where `summary.json` and the rest go |
| `GATE_INBOX_PERF_LABEL` | | A label carried into `summary.json` |
| `GATE_INBOX_PERF_CONFIG` | | A file appended to the board's config |
| `GATE_INBOX_PERF_SETTLE` | `30s` | Time between the board's start and the window; the focus view opens halfway through |
| `GATE_INBOX_PERF_WINDOW` | `60s` | The measured window |
| `GATE_INBOX_PERF_PANES`, `_DEAD`, `_ARCHIVED`, `_LISTS`, `_TRANSCRIPT_KB` | see the load | The load's size |
| `GATE_INBOX_PERF_FOCUS`, `_TYPEAHEAD`, `_TRACES` | `true` | Turn one part of the load, or tracing, off |
| `GATE_INBOX_PERF_BUDGETS` | on | `off` reports without failing on a budget |
| `GATE_INBOX_PERF_MAX_PASSES`, `_BACK_TO_BACK`, `_EXECS`, `_LISTS`, `_CPU` | see budgets | Budget overrides; 0 is none |
